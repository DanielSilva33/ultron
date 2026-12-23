package lane

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	dlane "github.com/DanielSilva33/ultron/internal/domain/lane"
	"github.com/DanielSilva33/ultron/internal/infra/gaterun"
)

// Board is what the executor asks of the brain. Claim and Block are an
// agent's verbs; Head, Reviews and Refuse need the edge token.
type Board interface {
	Items(ctx context.Context, project string) ([]api.Item, error)
	Item(ctx context.Context, id string) (api.ItemDetail, error)
	Head(ctx context.Context, id string) (api.GateHead, error)
	// Reviews is every verdict on one commit, the oldest first; not known from
	// a brain older than the question.
	Claim(ctx context.Context, id string, gen int64, holder string) error
	Block(ctx context.Context, id string, gen int64, kind, reason string) error
	Refuse(ctx context.Context, id, sha, by string) error // a changes verdict
}

// Plan is the governor's side of a decision. Missing says why it cannot be
// read: then no session starts, but a head that waits is still gated.
type Plan struct {
	Halt           bool
	Agents, Cap    int
	Meter          dlane.Meter
	Hold5h, Hold7d float64
	Missing        string
}

// Runner is one project's executor.
type Runner struct {
	Project string
	Dir     string // the project's folder under the lane's root
	Repo    Repo
	Board   Board
	Plan    func(now time.Time) Plan
	Gate    Gate
	Land    func(ctx context.Context, id, sha, by string, seen int64) error // as Lander.Land, with Executor and Seen
	// Fence is the command line that runs argv in dir as role.
	Fence   func(role, dir string, npmCI bool, argv ...string) []string
	Env     []string
	Publish *Publisher    // sends what landed; nil: nothing leaves this Mac
	Awake   []string      // runs beside each step, with this process's pid as its last word
	OnPower []string      // the same for a longer pause: it holds only on power
	Stale   func() string // why another executor must take over, "" for not; nil: never

	Model, Reviewer  string // the two roles' models
	FirstPort, Ports int
	Research         Research
	Planner          Planner
	Wall, ReviewWall time.Duration
	Idle             time.Duration
	Grace            time.Duration
	Now              func() time.Time
	Out              io.Writer

	waits map[string]wait      // items whose last step failed
	said  map[string]time.Time // waiting lines, so a tick does not repeat them
	pause *pause
}

// wait keeps an item back after a step of it failed.
type wait struct {
	until time.Time
	why   string
	long  bool // it may be tried for hours
}

const (
	fresh      = 15 * time.Minute
	maxTurns   = 150
	fenceNoRun = 125 // the fence's own code when nothing was started
	fenceGate  = "gate"
	leaseSpare = 5 * time.Minute // of a claim, for what follows the session
	stopLook   = 500 * time.Millisecond
	sayAgain   = time.Hour
)

var (
	writerTools   = []string{"Read", "Edit", "Write", "Glob", "Grep", "Bash"}
	reviewerTools = []string{"Read", "Glob", "Grep", "Bash"}

	errStopped = errors.New("the lane was stopped")
)

// unsaid stands for a reason the brain refuses: an id in it reads like a secret.
const unsaid = "the brain does not take its reason, for an id or a key in it. `ultron lane status` shows it on the lane's Mac"

// Once takes the project as far as one session goes, then says what waits.
func (r Runner) Once(ctx context.Context) error {
	return r.locked(ctx, func(r Runner) error { return r.pass(ctx, true) })
}

// Loop takes item after item until ctx ends. What fails is said and tried
// again; what must wait is looked at every tick.
func (r Runner) Loop(ctx context.Context, tick time.Duration) error {
	return r.locked(ctx, func(r Runner) error {
		es, err := r.journal().Read()
		if err != nil {
			return err
		}
		maps.Copy(r.waits, pauses(es, r.Now()))
		defer r.wake()
		for {
			if err := r.pass(ctx, false); r.ends(err) {
				return nil
			} else if err != nil && ctx.Err() == nil {
				r.idle("waits: %v", err)
			}
			r.rest()
			select {
			case <-ctx.Done():
				r.say("%s: the executor ends", r.Project)
				return nil
			case <-time.After(tick):
			}
		}
	})
}

// locked runs do as the project's one executor, after what a dead one left
// behind is gone.
func (r Runner) locked(ctx context.Context, do func(Runner) error) error {
	for _, d := range []string{"work", "log"} {
		if err := os.MkdirAll(filepath.Join(r.Dir, d), 0o700); err != nil {
			return err
		}
	}
	lock, err := os.OpenFile(LockPath(r.Dir), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	defer unlock(lock)
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("another executor runs %s", r.Project)
	}
	r.waits, r.said, r.pause = map[string]wait{}, map[string]time.Time{}, &pause{}
	if err := r.recover(ctx); err != nil {
		return err
	}
	if err := r.journal().Append(Entry{At: r.Now(), Kind: EntryExecutor, PID: os.Getpid(), Born: Born(os.Getpid())}); err != nil {
		return err
	}
	return do(r)
}

// unlock gives a lock back at once. Close alone leaves it with a child this
// process is starting at that moment, until the child runs its program.
func unlock(f *os.File) {
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	_ = f.Close()
}

func (r Runner) recover(ctx context.Context) error {
	open, err := r.journal().Recover(r.Now(), r.Grace)
	if err != nil {
		return err
	}
	if open != nil {
		r.say("%s: its last session was interrupted; what was left of it is gone", open.Item)
	}
	return r.sweep(ctx)
}

// pass decides and acts until something must wait. With once it ends after
// one session, or with the first step that failed.
func (r Runner) pass(ctx context.Context, once bool) error {
	acted, ran := map[string]bool{}, false
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := r.stale(once); err != nil {
			return err
		}
		r.publish(ctx) // first: what is decided below must not wait on it
		r.live(ctx)
		v, err := r.snapshot(ctx)
		if err != nil {
			return err
		}
		a := dlane.Next(v.snap)
		r.pause.until, r.pause.long, r.pause.halt = a.Until, v.snap.Outages > outagesAwake, v.snap.Halt
		session := a.Kind == dlane.Start || a.Kind == dlane.Review || a.Kind == dlane.Research || a.Kind == dlane.Plan
		switch {
		case a.Kind == dlane.Idle:
			r.idle("nothing to do in %s%s", r.Project, v.answers(" until you answer "))
			return nil
		case a.Kind == dlane.Hold:
			r.idle("%s waits: %s%s", or(a.Item, r.Project), a.Why, v.answers(". Others wait until you answer "))
			return nil
		case a.Kind == dlane.Stop:
			if err := r.stopItself(a); err != nil {
				return err
			}
			return fmt.Errorf("%s stopped itself: %s", r.Project, a.Why)
		case session && ran && once:
			r.say("%s goes on at the next run", a.Item)
			return nil
		case session && v.missing != "":
			r.idle("%s waits: %s%s", a.Item, v.missing, v.answers(". Others wait until you answer "))
			return nil
		case session:
			ran = true
			clear(acted)
			if a.Why != "" {
				r.say("%s: %s", a.Item, a.Why)
			}
		}
		step := string(a.Kind) + " " + a.Item
		if acted[step] {
			err = fmt.Errorf("it asks for a second %s with nothing done in between", a.Kind)
		} else {
			acted[step] = true
			sctx, done := r.untilStopped(ctx)
			sleep := r.awake(r.Awake)
			err = r.act(sctx, a, v)
			sleep()
			stopped := context.Cause(sctx) == errStopped
			if done(); stopped {
				continue // Next reads the stop file
			}
		}
		if err == nil {
			continue
		}
		n := r.failed(ctx, a, v.tally.Items[a.Item], &err)
		if err = fmt.Errorf("%s: %w", or(a.Item, r.Project), err); once || a.Item == "" || ctx.Err() != nil {
			return err
		}
		r.say("%v", err)
		r.waits[a.Item] = failedWait(r.Now(), n, err.Error())
	}
}

// failed journals a step that did not come to its end, so that it is a
// question some day, and says how many of the item's have failed in a row.
func (r Runner) failed(ctx context.Context, a dlane.Action, it ItemTally, err *error) int {
	kind, n := "", 1
	switch a.Kind {
	case dlane.Start, dlane.Review, dlane.Research, dlane.Plan: // one that had its session is reset by its start
		kind, n = EntryNotStarted, it.NotStarts+1
	case dlane.Links: // of the next writer's start
		if kind, n = EntryNotStarted, it.NotStarts+1; errors.Is(*err, errOffline) { // it is in the journal, and has a day
			kind, n = "", it.Sources.Offlines+1
		}
	case dlane.Gate, dlane.Land, dlane.Report, dlane.File:
		n = it.NotRuns + 1
		if nr := (*NotRunError)(nil); !errors.As(*err, &nr) { // that one is in the journal, with its commit
			kind = EntryNotRun
		}
	}
	if kind != "" && ctx.Err() == nil {
		*err = errors.Join(*err, r.journal().Append(Entry{At: r.Now(), Kind: kind, Item: a.Item, Why: clip(untemp((*err).Error()))}))
	}
	return n
}

func (r Runner) act(ctx context.Context, a dlane.Action, v view) error {
	switch a.Kind {
	case dlane.Start:
		return r.start(ctx, a, v)
	case dlane.Review:
		return r.review(ctx, a, v)
	case dlane.Research:
		return r.research(ctx, a, v)
	case dlane.Plan:
		return r.plan(ctx, a, v)
	case dlane.File:
		return r.fileCards(ctx, a.Item, v)
	case dlane.Links:
		return r.links(ctx, a.Item, v)
	case dlane.Gate:
		return r.gate(ctx, a.Item, v)
	case dlane.Land:
		return r.land(ctx, a.Item, v)
	case dlane.Report:
		return r.report(ctx, a.Item, v)
	case dlane.Recover:
		return r.recover(ctx)
	case dlane.Block:
		it, err := r.claimed(ctx, v.items[a.Item])
		if err != nil {
			return err
		}
		return r.ask(ctx, it, a.BlockKind, question{full: inRunes(a.Why, 400+len(dlane.WriterAsks)), short: unsaid})
	}
	return fmt.Errorf("no way to %s here", a.Kind)
}

// ask blocks an item under a claim of ours with a question to the operator.
func (r Runner) ask(ctx context.Context, it api.ItemDetail, kind string, q question) error {
	e := Entry{At: r.Now(), Kind: EntryAsk, Item: it.ID, Asked: []string{textID(q.full), textID(q.short)}}
	if q.short == unsaid { // the board may have only that, and the next session needs the question
		e.Why = q.full
	}
	if err := r.journal().Append(e); err != nil {
		return err
	}
	filed, err := q.file(func(q string) error { return r.Board.Block(ctx, it.ID, it.ClaimGen, kind, q) })
	if err != nil {
		return err
	}
	r.say("%s asks you: %s", it.ID, filed)
	return nil
}

// untilStopped ends the context when the project's stop file appears.
func (r Runner) untilStopped(ctx context.Context) (context.Context, func()) {
	return untilStopped(ctx, func() bool { return exists(stopPath(r.Dir)) })
}

func untilStopped(ctx context.Context, stopped func() bool) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	go func() {
		for t := time.NewTicker(stopLook); ; {
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
				if stopped() {
					cancel(errStopped)
				}
			}
		}
	}()
	return ctx, func() { cancel(nil) }
}

func stopPath(dir string) string { return filepath.Join(dir, "stop") }

// LockPath is the lock the executor of the project's folder dir holds.
func LockPath(dir string) string { return dir + ".lock" }

// WriteStop stops the project whose folder is dir: its executor ends what
// runs and starts nothing until the file is gone.
func WriteStop(dir, why string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(stopPath(dir), os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	_, err = io.WriteString(f, oneLine(why, 200)+"\n")
	return errors.Join(err, f.Close())
}

// Stopped is the reason in dir's stop file, "" without one.
func Stopped(dir string) (string, error) {
	b, err := os.ReadFile(stopPath(dir))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return or(oneLine(string(b), 200), "no reason given"), err
}

func (r Runner) journal() Journal { return journalOf(r.Dir) }
func (r Runner) clone(item string) string {
	return filepath.Join(r.Dir, "work", item)
}
func (r Runner) say(format string, args ...any) {
	fmt.Fprintln(r.Out, "lane:", told(fmt.Sprintf(format, args...)))
}

// idle is say for a line that every tick would repeat.
func (r Runner) idle(format string, args ...any) {
	l, now := fmt.Sprintf(format, args...), r.Now()
	maps.DeleteFunc(r.said, func(_ string, at time.Time) bool { return now.Sub(at) >= sayAgain })
	if _, ok := r.said[l]; !ok {
		r.said[l] = now
		r.say("%s", l)
	}
}

func (r Runner) sweep(ctx context.Context) error {
	n, err := Sweep(ctx, r.Dir)
	if n > 0 {
		r.say("killed %d processes left in %s", n, r.Dir)
	}
	return err
}

// view is one look at the project: the snapshot Next reads, and what the
// step it names needs.
type view struct {
	snap    dlane.Snapshot
	items   map[string]api.ItemDetail
	heads   map[string]api.GateHead
	tally   Tally
	leases  map[string]time.Time // of the items that run
	missing string
}

// blocked are the items the operator gave to the lane that wait for his answer. ended
// are those whose ok ran out meanwhile: they need it again too.
func (v view) blocked() (ids, ended []string) {
	for _, it := range v.snap.Items {
		if it.State != string(domain.ItemBlocked) || it.Ok.IsZero() {
			continue
		}
		if ids = append(ids, it.ID); !v.snap.Now.Before(it.Ok) {
			ended = append(ended, it.ID)
		}
	}
	return ids, ended
}

// answers names what waits for the operator's word, after says, "" for nothing.
func (v view) answers(says string) string {
	ids, ended := v.blocked()
	if len(ids) == 0 {
		return ""
	}
	s := says + strings.Join(ids, ", ") + " (ultron item unblock ID --answer TEXT)"
	if len(ended) > 0 {
		s += fmt.Sprintf(". Your ok on %s ended: ultron lane approve %s", strings.Join(ended, ", "), strings.Join(ended, " "))
	}
	return s
}

// snapshot is everything the decision reads. Only an item under the operator's live ok
// costs a second request.
func (r Runner) snapshot(ctx context.Context) (v view, err error) {
	now := r.Now()
	es, err := r.journal().Read()
	if err != nil {
		return v, err
	}
	t := Fold(es, now)
	p := r.Plan(now)
	v = view{items: map[string]api.ItemDetail{}, heads: map[string]api.GateHead{}, leases: map[string]time.Time{}, tally: t, missing: p.Missing}
	s := dlane.Snapshot{Project: r.Project, Now: now, Halt: p.Halt, Open: t.Open != nil, Agents: p.Agents, Cap: p.Cap, Meter: p.Meter,
		Hold5h: p.Hold5h, Hold7d: p.Hold7d, Fresh: fresh, Interrupted: t.Interrupted, Cut: t.Cut, CutWhy: t.CutWhy, DeadCrashes: t.DeadCrashes, Limited: t.Limited, BlindLimits: t.BlindLimits(p.Hold5h, p.Hold7d), PaidFails: t.PaidFails, NoLogin: t.NoLogin, Unavailable: t.Unavailable, Outages: t.Outages}
	if t.Meter.At.After(p.Meter.At) {
		s.Meter = t.Meter
	}
	s.BlindStarts, s.LastStart = t.Blind(s.Meter.At), t.LastStart()
	if p.Missing != "" { // the reason below holds the start, not a cap of 0
		s.Cap = s.Agents + 1
	}
	if s.Stopped, err = Stopped(r.Dir); err != nil {
		return v, err
	}
	list, err := r.Board.Items(ctx, r.Project)
	if err != nil {
		return v, err
	}
	for _, it := range list {
		li := dlane.Item{ID: it.ID, State: it.State, MaxAttempts: it.MaxAttempts, Touches: it.Touches, Idea: it.Kind == domain.ItemIdea}
		if it.LaneUntil != nil {
			li.Ok = *it.LaneUntil
		}
		if now.Before(li.Ok) {
			d, err := r.Board.Item(ctx, it.ID)
			if err != nil {
				return v, err
			}
			v.items[it.ID] = d
			tally := t.Items[it.ID]
			holder, unblocked, _ := marks(d.Events)
			if unblocked.After(tally.At) && !tally.At.IsZero() {
				if err := r.journal().Append(Entry{At: now, Kind: EntryReset, Item: it.ID}); err != nil {
					return v, err
				}
				tally.reset(now)
				t.Items[it.ID] = tally
			}
			li.State, li.Mine = d.State, t.Claims[holder]
			li.Attempts, li.Tokens, li.Last, li.LastWhy, li.Pending = tally.Attempts, tally.Tokens, tally.Last, tally.LastWhy, tally.Pending
			li.NotRuns, li.NotRunWhy, li.ReviewFails = tally.NotRuns, tally.NotRunWhy, tally.ReviewFails
			li.Conflicts, li.ConflictWhy = tally.Conflicts, tally.Conflict.Why
			li.Ended, li.EndedWhy = tally.Ended, tally.EndedWhy
			li.NotStarts, li.NotStartWhy = tally.NotStarts, tally.NotStartWhy
			li.Sources = r.needs(d, tally.Sources, now)
			if w := r.waits[it.ID]; now.Before(w.until) {
				li.Wait = w.why
			}
			if d.BudgetTokens != nil {
				li.Budget = *d.BudgetTokens
			}
			if li.Mine && d.State == dlane.StateRunning && !d.UpdatedAt.IsZero() {
				li.Lease, li.Ends = leaseEnd(d.Item), d.LeaseUntil != nil
				if tally.Gated.After(d.UpdatedAt) { // the brain renews it once more for that
					li.Lease = li.Lease.Add(li.Lease.Sub(d.UpdatedAt))
				}
			}
			if li.Mine && (d.State == dlane.StateReview || d.State == dlane.StateLanding) {
				h, err := r.Board.Head(ctx, it.ID)
				if err != nil {
					return v, err
				}
				if h.ApprovedSHA == "" && h.Verdict == "" {
					// Its merge is gated after an approved head, which only a request for changes ends.
					made, err := r.Repo.mergeOf(ctx, it.ID, h.SHA)
					if err != nil {
						return v, err
					}
					if made != "" {
						h.SHA, h.Verdict = made, dlane.VerdictChanges
					}
				}
				if tally.unheard(h) {
					h.Verdict = dlane.VerdictChanges
				}
				v.heads[it.ID] = h
				li.Green, li.Verdict, li.Approved = h.Outcome == string(domain.GateGreen), h.Verdict, h.ApprovedSHA != "" || tally.late(h)
				if tally.Judged.SHA != "" && tally.Judged.SHA == h.SHA {
					li.Judged = tally.Judged.Verdict
				}
			}
		}
		v.leases[it.ID] = li.Lease
		s.Items = append(s.Items, li)
	}
	v.snap = s
	return v, nil
}

// leaseEnd is when the brain may end the claim of a running item. One that
// does not say so is older: it is taken to hold the built-in time.
func leaseEnd(it api.Item) time.Time {
	if it.LeaseUntil != nil {
		return *it.LeaseUntil
	}
	return it.UpdatedAt.Add(domain.DefaultItemLease)
}

// marks reads an item's journal: who claimed it last, and the operator's last answer.
func marks(evs []api.ItemEvent) (holder string, unblocked time.Time, answer string) {
	for _, ev := range evs {
		d, _ := ev.Data.(map[string]any)
		switch domain.ItemOp(ev.Op) {
		case domain.OpClaim:
			holder, _ = d["holder"].(string)
		case domain.OpUnblock:
			if ev.By == string(domain.PrincipalOperator) {
				unblocked = ev.At
				answer, _ = d["answer"].(string)
			}
		}
	}
	return holder, unblocked, answer
}

// claim takes a ready item under a name only this lane mints.
func (r Runner) claim(ctx context.Context, it api.ItemDetail, id string) error {
	holder := domain.LaneHolder(id)
	if err := r.journal().Append(Entry{At: r.Now(), Kind: EntryClaim, Item: it.ID, Session: holder}); err != nil {
		return err
	}
	if err := r.Board.Claim(ctx, it.ID, it.ClaimGen, holder); err != nil {
		return fmt.Errorf("claim: %w", err)
	}
	return nil
}

// claimed is it under a claim of ours: one whose lease ran out is ready
// again, and the brain gates and blocks only an item somebody works on.
func (r Runner) claimed(ctx context.Context, it api.ItemDetail) (api.ItemDetail, error) {
	if it.State != dlane.StateReady {
		return it, nil
	}
	if err := r.claim(ctx, it, newID()); err != nil {
		return it, err
	}
	return r.Board.Item(ctx, it.ID)
}

// start runs one writer session on the item. A ready one is claimed last:
// its lease then pays for the session, not for the clone and npm ci.
func (r Runner) start(ctx context.Context, a dlane.Action, v view) error {
	id, it := newID(), v.items[a.Item]
	dir, noModules, lock, err := r.prepare(ctx, it, v.tally.Items[it.ID])
	if err != nil {
		return err
	}
	check, err := r.Repo.Check(ctx)
	if err != nil {
		return err
	}
	if ok, err := r.still(ctx, a); !ok {
		return err
	}
	if lock != nil {
		if it, err = r.claimed(ctx, it); err != nil {
			return err
		}
		return r.ask(ctx, it, dlane.BlockNeedsInput, *lock)
	}
	links, err := r.linkList(it, dlane.RoleWriter)
	if err != nil {
		return err
	}
	t := v.tally.Items[it.ID]
	limit := it.MaxAttempts
	if limit <= 0 {
		limit = dlane.DefaultAttempts
	}
	es := exchanges(it.Events, t.questions)
	for i, e := range es {
		es[i].question, es[i].answer = inClone(e.question, t.names), inClone(e.answer, t.names)
	}
	asked := askedText(es)
	found := slices.Clone(t.Findings)
	for i, f := range found {
		found[i].Defect, found[i].Evidence, found[i].Fix = inClone(f.Defect, t.names), inClone(f.Evidence, t.names), inClone(f.Fix, t.names)
	}
	var no api.GateRefusal
	if his := v.heads[it.ID].Refused; his != nil {
		no = api.GateRefusal{SHA: inClone(his.SHA, t.names), By: his.By, Why: inClone(his.Why, t.names)}
	}
	var landed []string
	if t.Conflict.SHA != "" {
		if landed, err = r.Repo.Landed(ctx, t.Conflict.SHA); err != nil { // git may have dropped a head that old
			r.say("%s: its brief does not name what landed since: %v", it.ID, err)
		}
		if t.Last == dlane.ExitConflict {
			t.LastWhy = ""
		}
	}
	idea, err := r.ideaOf(ctx, it)
	if err != nil {
		return err
	}
	brief := Brief{Idea: idea, Item: it.ID, Project: r.Project, Round: a.Round, Rounds: limit, Title: it.Title, Goal: it.Body.Goal, Accept: it.Body.Accept,
		Context: it.Body.Context, OutOfScope: it.Body.OutOfScope, LastExit: string(t.Last), LastWhy: inClone(t.LastWhy, t.names), Asked: asked,
		Check: check, Repo: r.Repo.Path, Main: r.Repo.Main, NoModules: noModules, FirstPort: r.FirstPort, PortsCount: r.Ports, Findings: found, Public: r.Repo.Public != nil,
		Conflict: t.Conflict.Why, Landed: landed, No: no}.Text() + links
	if err := briefFits(dlane.RoleWriter, brief, asked+idea); err != nil {
		return err
	}
	wall, err := r.underClaim(ctx, it, id, v.leases[it.ID], r.Wall)
	if err != nil {
		return err
	}
	return r.session(ctx, v.snap, work{
		item: it.ID, role: dlane.RoleWriter, round: a.Round, id: id, dir: dir, model: r.Model, tools: writerTools, schema: ResultSchema, wall: wall,
		brief: brief, seq: lastSeq(it.Events),
	})
}

// still looks at everything again, the last thing before a session: what let
// a start may have ended while it was prepared. The next pass says why.
func (r Runner) still(ctx context.Context, a dlane.Action) (bool, error) {
	v, err := r.snapshot(ctx)
	if err != nil {
		return false, err
	}
	now := dlane.Next(v.snap)
	return now.Kind == a.Kind && now.Item == a.Item && v.missing == "", nil
}

// prepare makes the item's clone and installs its packages, or returns the
// question that must be answered first. A clone cut short never has its name.
func (r Runner) prepare(ctx context.Context, it api.ItemDetail, t ItemTally) (dir, noModules string, lock *question, err error) {
	id := it.ID
	dir = r.clone(id)
	if fi, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		part := dir + ".part"
		if err := os.RemoveAll(part); err != nil {
			return "", "", nil, err
		}
		if err := r.Repo.Clone(ctx, id, part); err != nil {
			return "", "", nil, err
		}
		if t.base, err = run(ctx, part, nil, "rev-parse", "--verify", "-q", "HEAD^{commit}"); err != nil {
			return "", "", nil, err
		}
		if err := r.journal().Append(Entry{At: r.Now(), Kind: EntryClone, Item: id, Base: t.base}); err != nil {
			return "", "", nil, err
		}
		if err := os.Rename(part, dir); err != nil {
			return "", "", nil, err
		}
	} else if err != nil {
		return "", "", nil, err
	} else if !fi.IsDir() {
		return "", "", nil, fmt.Errorf("%s is not a folder: a session replaced its clone", dir)
	}
	noModules, lock, err = r.install(ctx, it, dir, t)
	return dir, noModules, lock, err
}

// install runs npm ci when node_modules is not what the lock file says: the
// mark, outside the clone, has the blob id of the last one that installed, and
// says that NotInstalled looked: one of an older ultron does not. Its
// writer picks what a changed lock file installs, and those packages run in
// the next session: the operator is asked first, and without his yes to these bytes the
// session starts with why. So it does when npm refuses the files. Any other
// failure of npm says nothing about them, and no session starts.
func (r Runner) install(ctx context.Context, it api.ItemDetail, dir string, t ItemTally) (why string, ask *question, err error) {
	l := readLock(dir)
	if !exists(filepath.Join(dir, l.file)) {
		return "", nil, nil
	}
	mark, done := filepath.Join(r.Dir, "log", it.ID+".installed"), "proved "+l.blob
	if old, _ := os.ReadFile(mark); string(old) == done && l.blob != "" && exists(filepath.Join(dir, "node_modules")) {
		return "", nil, nil
	}
	if why, ask, err = r.npmrcOn(ctx, dir, t.base, it.Events, t.asked); err != nil || ask != nil || why != "" {
		return why, ask, err
	}
	mains, why, ask, err := r.Repo.allowed(ctx, l, t.base, it.Events, t.asked)
	if ask != nil {
		err = r.Repo.keep(ctx, l)
	}
	if err != nil || ask != nil || why != "" {
		return why, ask, err
	}
	if err := os.Remove(mark); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", nil, err
	}
	code, said, err := r.fenced(ctx, io.Discard, fenceGate, dir, true, "/usr/bin/true")
	refused := err == nil && code != 0 // by npm: the command itself cannot fail
	if refused {
		err = fmt.Errorf("npm ci ended with %d: %s", code, said)
	}
	if ctx.Err() != nil {
		return "", nil, ctx.Err()
	}
	if serr := r.sweep(ctx); serr != nil {
		return "", nil, errors.Join(err, serr)
	}
	// A process the sweep does not see could write the file under npm.
	if now := readLock(dir); now.blob != l.blob || now.pkg.blob != l.pkg.blob {
		return "", nil, errors.Join(fmt.Errorf("%s or %s changed while npm ci ran: nothing of that install is kept", l.file, packageJSON), os.RemoveAll(filepath.Join(dir, "node_modules")))
	}
	if err == nil {
		return "", nil, os.WriteFile(mark, []byte(done), 0o600)
	}
	if !mains && refused {
		return gaterun.Line(err.Error()), nil, nil
	}
	return "", nil, fmt.Errorf("no session starts without node_modules: %w", err)
}

// work is one session to run: whose, where, and what it may answer.
type work struct {
	item, role string // the role of the fence too
	round      int
	id, dir    string
	model      string
	tools      []string
	schema     string
	wall       time.Duration
	brief      string
	seq        int64 // Entry.Seq
	judge      func(out []byte) (dlane.Exit, string)
	note       func(*Entry) // adds to the exit's line
}

// session runs w behind the fence and journals its start and its end.
func (r Runner) session(ctx context.Context, snap dlane.Snapshot, w work) error {
	log := logPath(r.Dir, w.item, w.id)
	if err := os.WriteFile(log+".brief.md", []byte(w.brief), 0o600); err != nil {
		return err
	}
	stream, err := os.OpenFile(log+".jsonl", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer stream.Close()
	e := Entry{Kind: EntryStart, Item: w.item, Role: w.role, Round: w.round, Session: w.id, Seq: w.seq}
	o, err := Session{Argv: r.Fence(w.role, w.dir, false, claudeArgs(w.model, w.id, w.tools, w.schema)...), Env: r.Env, Dir: w.dir, Brief: w.brief,
		ID: w.id, Tools: w.tools, Mode: sessionMode, Wall: w.wall, Idle: r.Idle, MaxTurns: maxTurns, Limit5h: snap.Hold5h, Limit7d: snap.Hold7d,
		Stream: stream, Now: r.Now, Grace: r.Grace, Judge: w.judge,
		Started: func(pid int, born string) error {
			s := e
			s.At, s.PID, s.Born = r.Now(), pid, born
			return r.journal().Append(s)
		}}.Run(ctx)
	if err != nil {
		return err
	}
	if o.Exit == dlane.ExitCrash && (ctx.Err() != nil || exists(stopPath(r.Dir)) || r.Plan(r.Now()).Halt) {
		o.Exit, o.Why = dlane.ExitInterrupted, "ended by a halt or a stop" // killed from outside, before the executor was
	}
	e.At, e.Kind, e.Exit, e.Why, e.Events, e.Turns, e.Tokens, e.Cost, e.Denials = r.Now(), EntryExit, o.Exit, clip(o.Why), o.Events, o.Turns, o.Tokens, o.Cost, o.Denials
	e.Unsure = o.Unsure
	if !o.Meter.At.IsZero() {
		e.Meter = &o.Meter
	}
	if w.note != nil {
		w.note(&e)
	}
	if err := r.journal().Append(e); err != nil {
		return err
	}
	r.say("%s %s session ended %s after %d turns %s", w.item, w.role, o.Exit, o.Turns, gaterun.Line(clip(o.Why)))
	return r.sweep(context.WithoutCancel(ctx))
}

// awake keeps the Mac from sleeping until sleep is called, or this process
// dies: a gate and an npm ci take as long as a session may.
func (r Runner) awake(line []string) (sleep func()) {
	if len(line) == 0 {
		return func() {}
	}
	cmd := exec.Command(line[0], append(slices.Clone(line[1:]), strconv.Itoa(os.Getpid()))...)
	if err := cmd.Start(); err != nil {
		r.say("the Mac may sleep under this step: %v", err)
		return func() {}
	}
	return func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
}

// sessionMode is the only mode claude gives while it hides the login from the
// session's commands (CLAUDE_CODE_SUBPROCESS_ENV_SCRUB). In it a tool runs
// only when the allow list names it.
const sessionMode = "default"

func claudeArgs(model, id string, tools []string, schema string) []string {
	return []string{"claude", "-p", "--model", model, "--restricted", "--tools", strings.Join(tools, ","), "--disallowed-tools", "Agent",
		"--strict-mcp-config", "--disable-slash-commands", "--permission-mode", sessionMode, "--allowed-tools", strings.Join(tools, ","), "--permission-prompts", "none",
		"--session-id", id, "--json-schema", schema, "--output-format", "stream-json", "--verbose",
		"--settings", `{"attribution":{"commit":"","pr":""},"includeCoAuthoredBy":false}`}
}

// gate takes the head out of the clone and runs the project's check on it.
// A head that cannot leave the clone is the worker's failure, like a red one.
func (r Runner) gate(ctx context.Context, id string, v view) error {
	it, h := v.items[id], v.heads[id]
	if err := r.sweep(ctx); err != nil {
		return err
	}
	it, err := r.claimed(ctx, it)
	if err != nil {
		return err
	}
	if v.tally.Items[id].deaf(h) {
		return r.unread(id, Entry{}, h.Refused.By)
	}
	taken, red, err := r.take(ctx, id)
	if err != nil {
		return r.notRun(ctx, id, err)
	}
	head := taken.Head // the lane's own writing of what the clone stands on
	if red == "" {
		var ask *question
		if red, ask, err = r.lockOf(ctx, it, head, v.tally.Items[id]); err != nil {
			return r.notRun(ctx, id, err)
		}
		if ask != nil {
			return r.ask(ctx, it, dlane.BlockNeedsInput, *ask)
		}
	}
	if no := h.Refused; red == "" && no != nil && no.SHA == head {
		red = fmt.Sprintf("no new commit: the branch is still at %.12s, which %s refused by hand", head, name(no.By))
	}
	posted := false
	if red == "" && (head == v.tally.Items[id].Refused || head == h.SHA && h.Verdict == dlane.VerdictChanges) {
		// The gate would only repeat what it said of this commit.
		red = fmt.Sprintf("no new commit: the branch is still at %.12s, which was sent back", head)
	}
	if red == "" {
		if red, err = r.strayLinks(ctx, it, head); err != nil {
			return r.notRun(ctx, id, &NotRunError{SHA: head, Why: "its links could not be read: " + err.Error()})
		}
	}
	if red == "" {
		said, err := r.Gate(ctx, id, head)
		if err != nil {
			return r.notRun(ctx, id, err)
		}
		posted = true
		if said == "" { // a claim that ended meanwhile keeps a green head out of review
			if it, err = r.Board.Item(ctx, id); err != nil {
				return err
			}
			if it.State == dlane.StateReady {
				if _, err := r.claimed(ctx, it); err != nil {
					return err
				}
				if said, err = r.Gate(ctx, id, head); err != nil { // its verdict stands: no second run
					return r.notRun(ctx, id, err)
				}
			}
		}
		if said != "" {
			red = fmt.Sprintf("the gate is red at %.12s, its last output: %s", head, end(said, 340))
		}
	}
	e := Entry{At: r.Now(), Kind: EntryGate, Item: id, Head: head, From: taken.From, Names: taken.Names, Posted: posted}
	if h.Verdict == dlane.VerdictChanges && h.By != laneBy {
		e.By = h.By
	}
	if red != "" {
		if h.SHA != "" { // it took its time, and the operator may have spoken: a green head is asked about in the next look
			if h, err = r.Board.Head(ctx, id); err != nil {
				return err
			}
			if v.tally.Items[id].deaf(h) {
				return r.unread(id, e, h.Refused.By)
			}
		}
		e.Exit, e.Why = dlane.ExitGateRed, clip(red)
	}
	r.say("%s %s", id, or(red, fmt.Sprintf("is green at %.12s", head)))
	return r.journal().Append(e)
}

// unread ends a hand-in whose writer had not heard the operator: no attempt.
func (r Runner) unread(id string, e Entry, by string) error {
	e.At, e.Kind, e.Item = r.Now(), EntryEnded, id
	e.Why = fmt.Sprintf("%s asked for changes after its writer had started: the next one starts with those words", name(by))
	r.say("%s: %s", id, e.Why)
	return r.journal().Append(e)
}

// lockOf says why the gate may not install what head's lock file names, or
// run with its .npmrc, or asks the operator. A lock its writer hid is his fault; one git cannot read is a gate
// that did not run, never a head without a lock.
func (r Runner) lockOf(ctx context.Context, it api.ItemDetail, head string, t ItemTally) (red string, ask *question, err error) {
	l, ok, err := r.Repo.lockAt(ctx, head)
	if bad := (*RefusedError)(nil); errors.As(err, &bad) {
		return "the head was refused: " + bad.Why, nil, nil
	}
	why, base := "", ""
	if err == nil {
		base, err = r.Repo.stillOn(ctx, t.base, head)
	}
	var has map[string]entry
	if err == nil { // with no lock file too: the check may use npm run
		has, err = r.Repo.npmrcs(ctx, head)
	}
	if err == nil {
		why, ask, err = r.Repo.npmrcAllowed(ctx, has, base, it.Events, t.asked)
	}
	if err == nil && why != "" {
		return "the gate does not run with it: " + why, nil, nil
	}
	if err == nil && ask == nil && ok {
		_, why, ask, err = r.Repo.allowed(ctx, l, base, it.Events, t.asked)
	}
	if err != nil {
		return "", nil, &NotRunError{SHA: head, Why: "its lock file could not be read: " + err.Error()}
	}
	if why != "" {
		red = "the gate installs nothing it was not allowed to: " + why
	}
	return red, ask, nil
}

// take bundles the item's branch inside the fence, because the clone's git
// config is the worker's, and reads it outside. The bundle comes through a
// pipe: no path the worker can write is opened here.
func (r Runner) take(ctx context.Context, id string) (t Taken, red string, err error) {
	tmp, err := os.MkdirTemp("", "ultron-bundle-")
	if err != nil {
		return t, "", err
	}
	defer os.RemoveAll(tmp)
	file := filepath.Join(tmp, "out.bundle")
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return t, "", err
	}
	out := &capped{w: f, left: bundleMax}
	code, said, err := r.fenced(ctx, out, dlane.RoleWriter, r.clone(id), false,
		"git", "bundle", "create", "-q", "-", branchOf(id), "^"+r.Repo.Main)
	err = errors.Join(err, f.Close())
	if out.left < 0 {
		return t, fmt.Sprintf("the head was refused: its bundle is over %d MB", bundleMax>>20), r.sweep(ctx)
	}
	if err != nil {
		return t, "", fmt.Errorf("bundle: %w", err)
	}
	if err := r.sweep(ctx); err != nil {
		return t, "", err
	}
	switch {
	case code == 0:
	case strings.Contains(said, "empty bundle"):
		return t, "the branch " + branchOf(id) + " holds no new commit to take", nil
	case strings.Contains(said, "bad revision"), strings.Contains(said, "unknown revision"):
		return t, fmt.Sprintf("the clone has no branch %s, or no %s", branchOf(id), r.Repo.Main), nil
	default:
		return t, "", &NotRunError{Why: fmt.Sprintf("git bundle ended with %d: %s", code, said)}
	}
	known, err := r.listed(id)
	if err != nil {
		return t, "", &NotRunError{Why: "its links could not be read: " + err.Error()}
	}
	got, err := r.Repo.Take(ctx, id, file, known...)
	if ctx.Err() != nil {
		return t, "", ctx.Err()
	}
	if bad := (*RefusedError)(nil); errors.As(err, &bad) {
		return t, "the head was refused: " + bad.Why, nil
	}
	if err != nil {
		return t, "", &NotRunError{Why: "the head could not be taken: " + err.Error()}
	}
	return got, "", nil
}

// fenced runs argv behind the fence and waits. The error is for a command
// that never ran or was stopped; an exit code is the command's own, and said
// is the end of its stderr.
func (r Runner) fenced(ctx context.Context, out io.Writer, role, dir string, npmCI bool, argv ...string) (code int, said string, err error) {
	most := 15 * time.Minute
	if role == fenceLive {
		most = checkWait
	}
	ctx, cancel := context.WithTimeout(ctx, most)
	defer cancel()
	line := r.Fence(role, dir, npmCI, argv...)
	cmd := exec.CommandContext(ctx, line[0], line[1:]...)
	var errs tail
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = dir, r.Env, out, &errs
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) } // the fence passes it on
	cmd.WaitDelay = 5 * time.Second
	err = cmd.Run()
	if ctx.Err() != nil {
		return 0, "", ctx.Err()
	}
	ee := (*exec.ExitError)(nil)
	switch {
	case errors.As(err, &ee) && ee.ExitCode() == fenceNoRun:
		return 0, "", errors.New("nothing was started: " + errs.String())
	case errors.As(err, &ee):
		return ee.ExitCode(), errs.String(), nil
	}
	return 0, "", err
}

type capped struct {
	w    io.Writer
	left int64
}

func (c *capped) Write(p []byte) (int, error) {
	if c.left -= int64(len(p)); c.left < 0 {
		return 0, fmt.Errorf("over %d MB", bundleMax>>20)
	}
	return c.w.Write(p)
}

func exists(path string) bool { _, err := os.Lstat(path); return err == nil }

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// end is the last max bytes of s or less: a check fails at its end.
func end(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return strings.ToValidUTF8(s[len(s)-max:], "")
}

// clip bounds a reason that goes to the board: one line of 400 characters, as
// a session's schema counts them, so a question that passed it stays whole.
func clip(s string) string { return inRunes(s, 400) }

// newID is a random UUID: --session-id takes nothing else.
func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}
