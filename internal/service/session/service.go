package session

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"syscall"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/repository/sessionfile"
)

// BrainTimeout bounds every brain read of one brief: past it the brain
// counts as down.
const BrainTimeout = time.Second

const (
	maxStateFile = 256 << 10
	maxFlight    = 3 // runs whose detail is read; the rest are "+N more"
)

// The four sources a brief answers. A fork is a copy of a session, not
// the orchestrator, and an unknown source gets nothing.
var sources = map[string]bool{"startup": true, "resume": true, "clear": true, "compact": true}

// Brain is what the brief reads from the brain.
type Brain interface {
	// LiveRuns are the open runs seen inside the brain's live window, of a
	// project or (project "") of one session.
	LiveRuns(ctx context.Context, project, session string) ([]api.AgentRun, error)
	Run(ctx context.Context, id string) (api.RunDetail, error)
	Limits(ctx context.Context) (api.Limits, error)
	// Answers is what the human told project's board over the last day.
	Answers(ctx context.Context, project string) ([]api.Answer, error)
}

// Project is a registered orchestrator project.
type Project struct {
	Slug       string
	Dir        string // the project folder
	StateFile  string // relative to Dir
	Production []string
}

// Service answers the lifecycle hooks of one host.
type Service struct {
	Brain Brain // nil: no token or URL, the brain counts as down
	Store sessionfile.Store
	Now   func() time.Time
	// Timeout overrides BrainTimeout (tests).
	Timeout time.Duration
}

func (s Service) timeout() time.Duration {
	if s.Timeout > 0 {
		return s.Timeout
	}
	return BrainTimeout
}

// Start is a SessionStart of a main session in a registered project.
type Start struct {
	Project Project
	Session string
	Source  string
	Mode    string
	// Rel is the session's cwd relative to the project folder. Only a
	// session started at the root can be the orchestrator: one started in a
	// worktree or a subfolder is somebody's item work.
	Rel string
}

// SessionStart returns what the hook prints, "" for nothing, and whether a
// whole brief was given. The brief goes to one session per project: the
// holder, the session the last brief went to, keeps the role while the
// brain lists its main run as live (open and seen inside the brain's live
// window) and this host has not seen its SessionEnd. Any other session then
// gets nothing. With the brain down the role cannot be checked: a session
// that could not be the holder's successor gets nothing, the others get
// two lines that carry no state.
func (s Service) SessionStart(ctx context.Context, in Start) (out string, whole bool) {
	if !sources[in.Source] || in.Session == "" {
		return "", false
	}
	if h, ok := s.Store.Halted(); ok {
		return HaltLine(h), false
	}
	if in.Rel != "" {
		return "", false
	}
	st, err := s.Store.Load(in.Project.Slug)
	if err != nil {
		// Silence here would be for good: every later start reads the same file.
		return s.unavailable(in.Project.Slug, "is unreadable"), false
	}
	// An end seen before this start is a resume. One that lands while this
	// start reads the brain is the session closing: it must stay recorded.
	resumed := st.HasEnded(in.Session)
	st.Revive(in.Session)
	contested := st.Holder != "" && st.Holder != in.Session && !st.HasEnded(st.Holder)
	ctx, cancel := context.WithTimeout(ctx, s.timeout())
	defer cancel()
	holder := ""
	if contested {
		holder = st.Holder
	}
	b, err := s.read(ctx, in.Project.Slug, in.Session, holder)
	now := s.Now()
	switch {
	case err != nil && contested:
		return "", false
	case err != nil:
		return s.degraded(in.Project.Slug, st, now), false
	case b.holderLive:
		return "", false
	}
	// The brain read ran unlocked. Under the lock the record is read again:
	// if another start took the brief meanwhile this one gets nothing, and
	// an end recorded meanwhile is kept.
	err = s.Store.Update(in.Project.Slug, func(cur *sessionfile.State) error {
		if cur.Gen != st.Gen || cur.Holder != st.Holder || cur.HasEnded(in.Session) && !resumed {
			return errRoleTaken
		}
		cur.Revive(in.Session)
		cur.Gen, cur.Holder, cur.Rendered = st.Gen+1, in.Session, now
		input := s.input(in.Project, *cur, b, now)
		input.Session, input.Source, input.Mode = in.Session, in.Source, in.Mode
		if cur.Summary != nil && cur.Summary.Session == in.Session {
			input.Summary = cur.Summary.Reason
		}
		out = Render(input)
		// The record is what makes the next start exclusive: no record, no brief.
		return s.Store.SaveBrief(in.Project.Slug, out)
	})
	switch {
	case errors.Is(err, errRoleTaken):
		return "", false
	case errors.Is(err, sessionfile.ErrBusy):
		return s.unavailable(in.Project.Slug, "is locked by another process"), false
	case err != nil:
		// Silence here would leave the one session that should have the
		// brief with nothing at all.
		return s.unavailable(in.Project.Slug, "could not be updated"), false
	}
	return out, true
}

func (s Service) unavailable(slug, why string) string {
	return fmt.Sprintf("ULTRON BRIEF unavailable · %s · project %s: the session record %s %s, so this host cannot tell which session holds the orchestrator role. Start no new work on this alone; tell the human.\n",
		s.Now().UTC().Format("2006-01-02T15:04Z"), slug, s.Store.RecordPath(slug), why)
}

var errRoleTaken = errors.New("another session took the brief")

// Brief renders a preview for the CLI: it reaches no session, so it takes
// no role and moves no generation. A dead brain is an error here.
func (s Service) Brief(ctx context.Context, p Project, section string) (string, error) {
	if h, ok := s.Store.Halted(); ok {
		return HaltLine(h), nil
	}
	st, err := s.Store.Load(p.Slug)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*s.timeout())
	defer cancel()
	b, err := s.read(ctx, p.Slug, "", "")
	if err != nil {
		return "", fmt.Errorf("brain: %w", err)
	}
	input := s.input(p, st, b, s.Now())
	input.Preview, input.Section = true, section
	return Render(input), nil
}

// SessionEnd records the end on this host, so the session that follows a
// /clear is not taken for a second one while the brain still catches up.
func (s Service) SessionEnd(p Project, session string) {
	if session == "" {
		return
	}
	_ = s.Store.Update(p.Slug, func(st *sessionfile.State) error {
		st.End(session)
		return nil
	})
}

func (s Service) degraded(slug string, st sessionfile.State, now time.Time) string {
	last := "Last brief given to a session: none."
	if !st.Rendered.IsZero() {
		last = fmt.Sprintf("Last brief given to a session: %s (gen %d, age %s). It is stale state and grants nothing.",
			s.Store.BriefPath(slug), st.Gen, age(now.Sub(st.Rendered)))
	}
	return fmt.Sprintf("ULTRON BRIEF degraded · %s · project %s: the brain did not answer within %s, so no state was read. Start no new work on this alone; tell the human.\n%s\n",
		now.UTC().Format("2006-01-02T15:04Z"), slug, s.timeout(), last)
}

type brainRead struct {
	runs       []Run
	limits     api.Limits
	answers    []api.Answer
	holderLive bool
}

// read asks the brain for everything at once; any failure fails the read.
func (s Service) read(ctx context.Context, project, self, holder string) (brainRead, error) {
	var out brainRead
	if s.Brain == nil {
		return out, errors.New("no brain configured")
	}
	var wg sync.WaitGroup
	var errRuns, errLimits, errAnswers, errHolder error
	var live []api.AgentRun
	wg.Add(3)
	go func() { defer wg.Done(); live, errRuns = s.Brain.LiveRuns(ctx, project, "") }()
	go func() { defer wg.Done(); out.limits, errLimits = s.Brain.Limits(ctx) }()
	go func() { defer wg.Done(); out.answers, errAnswers = s.Brain.Answers(ctx, project) }()
	if holder != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var rs []api.AgentRun
			rs, errHolder = s.Brain.LiveRuns(ctx, "", holder)
			for _, r := range rs {
				out.holderLive = out.holderLive || r.Kind == "main" && r.SessionID == holder
			}
		}()
	}
	wg.Wait()
	if err := errors.Join(errRuns, errLimits, errAnswers, errHolder); err != nil {
		return out, err
	}
	var ids []string
	for _, r := range live {
		if r.Kind == "main" && r.SessionID == self {
			continue
		}
		out.runs = append(out.runs, Run{Item: deref(r.Item), Agent: r.Agent, Model: deref(r.Model), Status: r.Status, LastSeen: r.LastSeen})
		ids = append(ids, r.ID)
	}
	// Mark and worktree of the lines that print; a failed detail costs
	// only those two fields.
	for i := 0; i < len(out.runs) && i < maxFlight; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d, err := s.Brain.Run(ctx, ids[i])
			if err != nil {
				return
			}
			out.runs[i].Worktree = deref(d.RunCwd)
			if out.runs[i].Worktree == "" {
				out.runs[i].Worktree = deref(d.BashCwd)
			}
			if d.LastMark != nil {
				out.runs[i].Mark, out.runs[i].MarkAt = d.LastMark.Text, d.LastMark.TS
			}
		}()
	}
	wg.Wait()
	return out, ctx.Err()
}

func (s Service) input(p Project, st sessionfile.State, b brainRead, now time.Time) Input {
	in := Input{Now: now, Gen: st.Gen, Project: p.Slug, Production: p.Production, Limits: &b.limits, Runs: b.runs, Answers: b.answers}
	text, mod, err := readState(p)
	if err != nil {
		in.StateErr = err.Error()
	} else {
		in.State, in.StateAge = text, now.Sub(mod)
	}
	return in
}

// readState opens the state file through the project folder as a root, so
// a symlink cannot lead the lift outside it. Errors never carry a path.
func readState(p Project) (string, time.Time, error) {
	if p.StateFile == "" || p.Dir == "" {
		return "", time.Time{}, errors.New("no state file configured")
	}
	root, err := os.OpenRoot(p.Dir)
	if err != nil {
		return "", time.Time{}, errors.New("project folder unreadable")
	}
	defer root.Close()
	// Non-blocking: opening a FIFO for reading waits for a writer otherwise.
	f, err := root.OpenFile(p.StateFile, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", time.Time{}, errors.New("missing or outside the project folder")
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return "", time.Time{}, errors.New("not a regular file")
	}
	// One byte past the cap tells a file that is too big from one that fits:
	// a cut file would lose its last sections without a word.
	b, err := io.ReadAll(io.LimitReader(f, maxStateFile+1))
	if err != nil {
		return "", time.Time{}, errors.New("unreadable")
	}
	if len(b) > maxStateFile {
		return "", time.Time{}, errors.New("larger than 256 KiB")
	}
	return string(b), fi.ModTime(), nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
