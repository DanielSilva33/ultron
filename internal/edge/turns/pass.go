package turns

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/edge/discover"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
)

// ErrBusy: another pass holds the lock. Not a failure.
var ErrBusy = errors.New("turns: a pass is already running")

type Sender interface {
	SendTurns(ctx context.Context, req api.TurnsRequest) (api.TurnsResponse, error)
}

// Gate names the project a cwd belongs to and its tier; ok false means no row.
type Gate func(cwd string) (project string, tier domain.Tier, ok bool)

// NewGate asks the rule discovery asks (denylist, tier, ignore file) of
// every folder on the path, so what the index leaves out is left out here
// too, wherever a session reached it. A cwd outside every
// project root has no project and yields nothing, whatever tiers says, and
// neither does a project at a tier not in tiers.
func NewGate(in discover.Input, tiers []domain.Tier) (Gate, error) {
	excluded, err := discover.Excluder(in)
	if err != nil {
		return nil, err
	}
	roots := edge.ExpandRoots(in.Roots)
	type res struct {
		slug string
		tier domain.Tier
		ok   bool
	}
	seen := map[string]res{}
	return func(cwd string) (string, domain.Tier, bool) {
		r, hit := seen[cwd]
		if !hit {
			pr := edge.ResolveProject(cwd, roots, in.Policy)
			r = res{strings.ToLower(pr.Slug), pr.Tier, cwd != "" && pr.Dir != "" && !strings.EqualFold(pr.Slug, domain.OtherProject) &&
				pr.Tier != domain.TierOff && slices.Contains(tiers, pr.Tier) && !excluded(cwd)}
			seen[cwd] = r
		}
		return r.slug, r.tier, r.ok
	}, nil
}

type Pass struct {
	Root   string // the transcripts folder
	Dir    string // state and lock, 0700
	Off    string // the turns folder, where the hook marks ULTRON_OFF=1 sessions; "" for none
	Client Sender // nil with Dry
	Gate   func() (Gate, error)
	Dry    bool          // count, send nothing, keep the watermarks
	Pace   time.Duration // rest after each file that was read; the backfill's
	Since  time.Time     // turns said earlier are left alone; zero takes all
	Idle   time.Duration // a file untouched this long is closed; zero means 2 min
	Now    func() time.Time
	// Typed keeps only what a person typed in a main session and the agent's
	// words right before it (typed.go): what may go to a model.
	Typed bool
	// Workers is every final answer the lane's journals hold; nil for none.
	Workers func() ([]Words, error)
}

func (p *Pass) idle() time.Duration { return orDur(p.Idle, 2*time.Minute) }

// Stats holds counts only, never text or a path.
type Stats struct {
	Files       int            `json:"files"`
	Changed     int            `json:"changed"`
	Unread      int            `json:"unread,omitempty"`  // files that failed to open or read; tried again
	Refused     int            `json:"refused,omitempty"` // files the brain refused, tried again after a day
	Sent        int            `json:"sent"`
	Accepted    int            `json:"accepted"`
	Duplicate   int            `json:"duplicate"`
	Quarantined int            `json:"quarantined"`
	Bytes       int64          `json:"bytes"`    // text bytes that passed every rule
	Redacted    int            `json:"redacted"` // lines taken out of kept turns
	Dropped     map[string]int `json:"dropped"`  // by reason
	Projects    map[string]int `json:"projects"` // turns per project

	Tiers map[string]domain.Tier `json:"-"` // of each project counted

	// Dry runs only: what became of the human texts that start with a tag, by
	// the tag's name, and the sidechain lines that name no agent.
	Leading   map[string]TagCount `json:"leading,omitempty"`
	Sidechain int                 `json:"sidechain,omitempty"`
	// Every line by its type, and the queued messages and the user lines by
	// who sent them.
	Lines  map[string]int      `json:"lines,omitempty"`
	Queued map[string]TagCount `json:"queued,omitempty"`
	Users  map[string]TagCount `json:"users,omitempty"`
}

// TagCount: a kept text may have lost the tag's own block.
type TagCount struct {
	Kept    int `json:"kept"`
	Dropped int `json:"dropped"`
}

// count does nothing without a map: outside a dry run.
func count(m map[string]TagCount, name string, kept bool) {
	if m == nil {
		return
	}
	n := m[name]
	if kept {
		n.Kept++
	} else {
		n.Dropped++
	}
	m[name] = n
}

// sender counts who wrote a message, by the form it came in.
func (s *Stats) sender(c cand, kept bool) {
	if c.queued != "" {
		count(s.Queued, c.queued, kept)
	}
	if c.sender != "" {
		count(s.Users, c.sender, kept)
	}
}

func newStats(dry bool) Stats {
	s := Stats{Dropped: map[string]int{}, Projects: map[string]int{}, Tiers: map[string]domain.Tier{}}
	if dry {
		s.Leading, s.Lines, s.Queued, s.Users = map[string]TagCount{}, map[string]int{}, map[string]TagCount{}, map[string]TagCount{}
	}
	return s
}

// add sums the events. Files, Unread and Refused are a state: the last pass's stand.
func (s *Stats) add(o Stats) {
	s.Changed += o.Changed
	s.Sent += o.Sent
	s.Accepted += o.Accepted
	s.Duplicate += o.Duplicate
	s.Quarantined += o.Quarantined
	s.Bytes += o.Bytes
	s.Redacted += o.Redacted
	s.Sidechain += o.Sidechain
	sum := func(n, m int) int { return n + m }
	merge(&s.Dropped, o.Dropped, sum)
	merge(&s.Projects, o.Projects, sum)
	merge(&s.Lines, o.Lines, sum)
	merge(&s.Tiers, o.Tiers, func(_, t domain.Tier) domain.Tier { return t })
	tags := func(n, m TagCount) TagCount { return TagCount{n.Kept + m.Kept, n.Dropped + m.Dropped} }
	merge(&s.Leading, o.Leading, tags)
	merge(&s.Queued, o.Queued, tags)
	merge(&s.Users, o.Users, tags)
}

func merge[V any](to *map[string]V, from map[string]V, sum func(V, V) V) {
	if *to == nil && from != nil {
		*to = map[string]V{}
	}
	for k, v := range from {
		(*to)[k] = sum((*to)[k], v)
	}
}

// maxBatchBytes bounds a batch as encoded, under api.MaxRequestBody: JSON
// writes "<" in six bytes, and a refused batch would come back every pass.
const maxBatchBytes = 900 << 10

// refusals are the answers to what a batch holds, not to who sends it or
// when: the same batch would get the same one, and every file after it wait.
var refusals = []int{http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity}

const refusedFor = 24 * time.Hour

// saveEvery bounds what a killed run reads again.
const saveEvery = 50

func key(path string) string {
	h := sha256.Sum256([]byte(path))
	return hex.EncodeToString(h[:])
}

// Run reads what changed since the last pass. A file's watermark moves only
// after the brain took its turns, so a crash resends and the brain's uid
// drops the repeat.
func (p *Pass) Run(ctx context.Context) (Stats, error) {
	st := newStats(p.Dry)
	if err := os.MkdirAll(p.Dir, 0o700); err != nil {
		return st, pathless(err)
	}
	lock, err := os.OpenFile(filepath.Join(p.Dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return st, pathless(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return st, ErrBusy
	}
	gate, err := p.Gate()
	if err != nil {
		return st, pathless(err)
	}
	now := time.Now
	if p.Now != nil {
		now = p.Now
	}
	statePath := filepath.Join(p.Dir, "state.json")
	state := map[string]fileState{}
	if b, err := os.ReadFile(statePath); err == nil {
		// An unreadable state starts over: the brain drops every repeat.
		_ = json.Unmarshal(b, &state)
	}
	var files []string
	whole := true
	_ = filepath.WalkDir(p.Root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			whole = false
			return nil
		}
		if d.Type().IsRegular() && strings.HasSuffix(path, ".jsonl") {
			files = append(files, path)
		}
		return nil
	})
	if p.Typed {
		files = slices.DeleteFunc(files, agentFile)
	}
	// A session's own file before its subagents': their turns ask about it.
	slices.SortStableFunc(files, func(a, b string) int { return cmp.Compare(btoi(agentFile(a)), btoi(agentFile(b))) })
	ss := sessions{root: p.Root, off: p.Off, files: map[string][]string{}, state: map[string]fileState{}, gate: gate}
	for _, path := range files {
		if !agentFile(path) {
			id := strings.TrimSuffix(filepath.Base(path), ".jsonl")
			ss.files[id] = append(ss.files[id], path)
		}
	}
	dirty := false
	keep := func() error {
		if !dirty || p.Dry {
			return nil
		}
		return pathless(saveJSON(statePath, state, false)) // lost, it only costs a reread
	}
	live := map[string]bool{}
	for _, path := range files {
		if ctx.Err() != nil {
			return st, errors.Join(ctx.Err(), keep())
		}
		k := key(path)
		live[k] = true
		fi, err := os.Stat(path)
		if err != nil {
			continue
		}
		st.Files++
		var ino uint64
		if sys, ok := fi.Sys().(*syscall.Stat_t); ok {
			ino = uint64(sys.Ino)
		}
		ws, known := state[k]
		ss.state[path] = ws
		if now().Sub(ws.Refused) < refusedFor {
			st.Refused++
			continue
		}
		if !known && fi.ModTime().Before(p.Since) {
			continue // nothing in it was said since
		}
		if ws.Ino != ino || fi.Size() < ws.Off {
			ws = ws.restart() // replaced or truncated
		}
		closed := now().Sub(fi.ModTime()) >= p.idle()
		if fi.Size() == ws.Size && fi.ModTime().UnixNano() == ws.Mtime && !(ws.Pending && closed) {
			continue
		}
		next, err := p.file(ctx, path, ws, closed, gate, ss, now().Add(24*time.Hour), &st)
		var pe *fs.PathError
		se, _ := errors.AsType[*brainclient.StatusError](err)
		switch {
		case se != nil && slices.Contains(refusals, se.Status):
			s := state[k] // the watermark stays: nothing of the file is lost
			s.Refused = now()
			state[k], dirty = s, true
			st.Refused++
			continue
		case errors.As(err, &pe):
			st.Unread++ // one bad file must not hold up the others
			continue
		case err != nil:
			return st, errors.Join(err, keep())
		}
		st.Changed++
		next.Size, next.Mtime, next.Ino, next.Refused = fi.Size(), fi.ModTime().UnixNano(), ino, time.Time{}
		state[k], dirty = next, true
		ss.state[path] = next
		if st.Changed%saveEvery == 0 {
			if err := keep(); err != nil {
				return st, err
			}
		}
		if p.Pace > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(p.Pace):
			}
		}
	}
	if whole {
		for k := range state {
			if !live[k] {
				delete(state, k)
				dirty = true
			}
		}
	}
	return st, errors.Join(keep(), p.workers(ctx, gate, now().Add(24*time.Hour), &st))
}

// file reads one transcript and sends its turns. What it counts reaches total
// after the last send, or each retry would count the same turns again; only
// what was sent and stored is counted batch by batch.
func (p *Pass) file(ctx context.Context, path string, ws fileState, closed bool, gate Gate, ss sessions, maxTS time.Time, total *Stats) (fileState, error) {
	st := newStats(p.Dry)
	f, err := os.Open(path)
	if err != nil {
		return ws, err
	}
	defer f.Close()
	if ws.Off > 0 && mark(f, ws.Off) != ws.Mark {
		ws = ws.restart()
	}
	o := readOpts{maxLine: edge.MaxTranscriptLine, agent: agentFile(path), closed: closed, idle: p.idle(), allowed: ss.allowed}
	if p.Dry {
		o.tally = &tally{st.Lines}
	}
	cands, next, err := read(f, ws, o)
	if err != nil {
		return ws, err
	}
	next.Mark = mark(f, next.Off)
	if !p.Since.IsZero() {
		cands = slices.DeleteFunc(cands, func(c cand) bool {
			ts, err := time.Parse(time.RFC3339Nano, c.ts)
			return err == nil && ts.Before(p.Since)
		})
	}
	// Asked after the read: a main line said before one of these is on disk.
	for i, c := range cands {
		if !c.denied {
			if cands[i].denied, err = ss.denied(path, c); err != nil {
				return ws, err
			}
		}
	}
	var rows []api.TurnRow
	size, withheld := 0, 0
	send := func() error {
		if len(rows) == 0 || p.Dry {
			rows, size, withheld = nil, 0, 0
			return nil
		}
		res, err := p.Client.SendTurns(ctx, api.TurnsRequest{Turns: rows})
		if err != nil {
			return err
		}
		total.Sent += len(rows) - withheld
		total.Accepted += res.Accepted
		total.Duplicate += res.Duplicate
		if n := len(res.Rejected); n > 0 {
			st.Dropped["brain"] += n
		}
		rows, size, withheld = nil, 0, 0
		return nil
	}
	for _, c := range cands {
		project, tier, ok := gate(c.cwd)
		if c.denied || !ok {
			if !c.sidechain {
				st.Dropped["denied"]++
			}
			st.sender(c, false)
			continue
		}
		if c.drop != "" {
			st.Dropped[c.drop]++
			st.sender(c, false)
			continue
		}
		if c.sidechain {
			if p.Dry {
				st.Sidechain++
			}
			continue
		}
		clean := build
		if p.Typed {
			clean = buildTyped
		}
		row, t, redacted, reason := clean(c, project, maxTS)
		if reason == "" && c.role == domain.TurnHuman && next.repeat(heard{SHA: t.SHA, TS: t.TS, Queued: c.queued != ""}) {
			reason = "repeat"
		}
		if c.role == domain.TurnHuman {
			if tag := leading(c.text); tag != "" {
				count(st.Leading, tag, reason == "")
			}
			st.sender(c, reason == "")
		}
		if reason != "" {
			st.Dropped[reason]++
			if row.Withheld != "" { // in its place in the talk
				rows, withheld = append(rows, row), withheld+1
			}
			continue
		}
		st.Redacted += redacted
		if t.Status == domain.TurnQuarantined {
			st.Quarantined++
		}
		st.Projects[project]++
		st.Tiers[project] = tier
		st.Bytes += int64(len(row.Text))
		enc, err := json.Marshal(row)
		if err != nil {
			return ws, err
		}
		if len(rows) >= api.MaxTurns || size+len(enc)+1 > maxBatchBytes {
			if err := send(); err != nil {
				return ws, err
			}
		}
		rows, size = append(rows, row), size+len(enc)+1
	}
	if err := send(); err != nil {
		return ws, err
	}
	total.add(st)
	return next, nil
}

func mark(f *os.File, off int64) string {
	b := make([]byte, min(off, 256))
	if _, err := f.ReadAt(b, off-int64(len(b))); err != nil {
		return ""
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:8])
}

// saveJSON replaces path. A file that is not durable may be empty after a
// power loss.
func saveJSON(path string, v any, durable bool) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "state-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if durable {
		if err := tmp.Sync(); err != nil {
			tmp.Close()
			return err
		}
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// pathless keeps a file error's cause and drops its path.
func pathless(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return fmt.Errorf("turns: %s: %w", pe.Op, pe.Err)
	}
	return err
}
