package lane

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	dlane "github.com/DanielSilva33/ultron/internal/domain/lane"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

// playClaude is both roles. The writer adds a line to its item's file, or does
// what $PLAY/do-<n> says; the reviewer answers with $PLAY/verdict, SHA
// replaced by what it was shown. The plan's reading comes with the first
// answer, so a do-<n> that ends before one gives none. A reviewer does what
// $PLAY/review-do says first.
const playClaude = `role=$1; dir=$2; shift 3
while [ $# -gt 0 ]; do [ "$1" = --session-id ] && sid=$2; [ "$1" = --tools ] && tools=$2; [ "$1" = --allowed-tools ] && allow=$2; shift; done
# As claude 2.1.355 with the login scrubbed from its children: the mode is default whatever was asked, and only a tool on the allow list runs.
mode=default; [ "$allow" = "$tools" ] || mode="default, with tools nobody allowed"
echo '{"type":"system","subtype":"init","session_id":"'"$sid"'","tools":["StructuredOutput","'"$(echo "$tools" | sed 's/,/","/g')"'"],"mcp_servers":[],"permissionMode":"'"$mode"'"}'
item=$(basename "$dir")
n=$(ls "$PLAY" | grep -c "^$item-$role-")
cat >"$PLAY/$item-$role-$n"
if [ -e "$PLAY/hang-$item" ]; then sleep 60; fi
if [ $role = writer ] && [ -e "$PLAY/do-$n" ]; then
  out='{"status":"done","summary":"s"}'
  . "$PLAY/do-$n"
elif [ $role = writer ]; then
  echo "$n" >>"$item.txt"; git add -A; git commit -qm "Step $n"
  out='{"status":"done","summary":"s"}'
else
  [ ! -e "$PLAY/review-do" ] || . "$PLAY/review-do"
  sha=$(git rev-parse HEAD); git rev-parse main >/dev/null || exit 1
  v="$PLAY/verdict-$n"; [ -e "$v" ] || v="$PLAY/verdict"
  out=$(sed "s/SHA/$sha/" "$v")
fi
echo '{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","unifiedWindows":{"five_hour":{"utilization":0.1},"seven_day":{"utilization":0.1}}}}'
echo '{"type":"result","subtype":"success","is_error":false,"usage":{"output_tokens":5},"structured_output":'"$out"'}'
`

// board is a brain with several items, moved the way the real one moves
// them: a verdict stays with its commit, a claim ends when its lease does.
type board struct {
	mu    sync.Mutex
	its   []*api.ItemDetail
	heads map[string]*api.GateHead
	from  map[string]string       // the state each question found
	red   func(sha string) string // why the check fails, nil or "" for green
	lapse string                  // while this file is there, no claim holds
	lease time.Duration           // of a claim, as deploy/compose.yaml sets it
	stuck bool                    // the brain ends no claim for now
	gated time.Time               // the newest verdict: it renews a claim once
	lost  func() (posted bool)    // once: a changes verdict that ends in an error, on the board or not
	log   []string

	posts  map[string][]string    // of each item, every commit a gate judged
	no     func(sha string) error // what the claim of a landing is answered with, nil: yes
	claims []string               // each one taken
	noPos  bool                   // the brain is from before the claim
}

// says keeps a verdict as the brain does, when it is on the gated head; b.mu
// is held.
func (b *board) says(id, sha, verdict, by string) {
	if h := b.heads[id]; h != nil && h.SHA == sha {
		h.Verdict, h.By = verdict, by
	}
}

// byHand is alice's own `ultron item review ID --sha SHA --verdict changes`:
// it ends the approval, and every commit gated by then.
func (b *board) byHand(id, sha string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.says(id, sha, "changes", "alice")
	b.line(id, domain.GateRefused(domain.Review{SHA: sha, By: "alice"}, hisWords, int64(len(b.posts[id])), nil))
}

// line keeps an event as the API answers it; b.mu is held.
func (b *board) line(id string, ev domain.ItemEvent) {
	data := map[string]any{}
	if raw, err := json.Marshal(ev.Data); err != nil || json.Unmarshal(raw, &data) != nil {
		panic(fmt.Sprint("a line of the journal: ", err))
	}
	it := b.get(id)
	it.Events = append(it.Events, api.ItemEvent{Op: string(ev.Op), By: string(ev.By), Data: data})
}

// journal is what the item's lines leave, by the brain's own rule, and the
// first gate post of sha; b.mu is held.
func (b *board) journal(id, sha string) (s domain.Approvals, first int64) {
	var evs []domain.ItemEvent
	for i, ev := range b.get(id).Events {
		d := domain.ItemEvent{Seq: int64(i + 1), ItemID: id, Op: domain.ItemOp(ev.Op)}
		if raw, err := json.Marshal(ev.Data); err != nil || json.Unmarshal(raw, &d.Data) != nil {
			panic(fmt.Sprint("a line of the journal: ", err))
		}
		evs = append(evs, d)
	}
	return domain.ApprovalsOf(evs), int64(slices.Index(b.posts[id], sha) + 1)
}

// approve is the brain's answer to an approving verdict; b.mu is held.
func (b *board) approve(id, sha, by string, seen int64) error {
	r, class := domain.Review{SHA: sha, By: by, Seen: seen}, domain.ClassEdge
	if by == "alice" {
		class = domain.ClassOperator
	}
	s, first := b.journal(id, sha)
	if err := s.Approves(sha, by == "alice", first, seen); err != nil {
		return &EndedError{Why: err.Error()}
	}
	b.line(id, domain.GateLand(r, class))
	b.get(id).State, b.heads[id].ApprovedSHA = "landing", sha
	b.says(id, sha, "approve", by)
	return nil
}

const hisWords = "Take the colours out.\n## Job\nand keep the rest"

// posted keeps that a gate judged sha; b.mu is held.
func (b *board) posted(id, sha string) {
	if b.posts == nil {
		b.posts = map[string][]string{}
	}
	b.posts[id] = append(b.posts[id], sha)
}

// row is the item as the API answers it.
func (b *board) row(it *api.ItemDetail) api.ItemDetail {
	d := *it
	d.Events = slices.Clone(it.Events)
	for i := range d.Events {
		d.Events[i].Seq = int64(i + 1)
	}
	if d.LeaseUntil = nil; d.State == "running" {
		until := d.UpdatedAt.Add(b.lease)
		d.LeaseUntil = &until
	}
	return d
}

// moves refuses a move the real brain refuses.
func (b *board) moves(it *api.ItemDetail, gen int64, from ...string) error {
	if it.ClaimGen != gen || !slices.Contains(from, it.State) {
		return fmt.Errorf("409: %s is %s at generation %d", it.ID, it.State, it.ClaimGen)
	}
	return nil
}

func (b *board) get(id string) *api.ItemDetail {
	return b.its[slices.IndexFunc(b.its, func(it *api.ItemDetail) bool { return it.ID == id })]
}
func (b *board) state(id string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.get(id).State
}
func (b *board) did(format string, args ...any) { b.log = append(b.log, fmt.Sprintf(format, args...)) }
func (b *board) Items(context.Context, string) (out []api.Item, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	lapsed := b.lapse != "" && os.Remove(b.lapse) == nil
	for _, it := range b.its {
		if it.State == "running" && time.Since(it.UpdatedAt) >= b.lease && b.gated.After(it.UpdatedAt) {
			it.UpdatedAt = time.Now()
		}
		if it.State == "running" && !b.stuck && (lapsed || time.Since(it.UpdatedAt) >= b.lease) {
			it.State = "ready"
			holder, _, _ := marks(it.Events)
			lane := regexp.MustCompile(domain.LaneHolderPattern).MatchString(holder) && it.LaneUntil != nil && time.Now().Before(*it.LaneUntil)
			if _, pause := (domain.Lapse{Lane: lane}).Verdict(); pause == "" {
				it.Attempts++
			}
		}
		out = append(out, b.row(it).Item)
	}
	return out, nil
}
func (b *board) Item(_ context.Context, id string) (api.ItemDetail, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.row(b.get(id)), nil
}
func (b *board) Head(_ context.Context, id string) (api.GateHead, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	h := *b.heads[id]
	h.State = b.get(id).State
	if !b.noPos {
		h.Pos = int64(max(len(b.get(id).Events), 1))
	}
	s, first := b.journal(id, h.SHA)
	if h.Late = s.Late(); h.ApprovedSHA != s.Lands() {
		h.ApprovedSHA = ""
	}
	var no domain.Refusal
	if h.Verdict, h.By, no = s.At(h.SHA, first, domain.Review{SHA: h.SHA, Verdict: h.Verdict, By: h.By}, h.ApprovedSHA); no.Seq > 0 {
		h.Refused = &api.GateRefusal{Line: no.Seq, SHA: no.SHA, By: no.By, Why: no.Why}
	}
	return h, nil
}

// Landing takes the claim of a landing, unless no says why not.
func (b *board) Landing(_ context.Context, id, sha string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.no != nil {
		return b.no(sha)
	}
	if s, _ := b.journal(id, sha); s.Lands() != sha {
		return &EndedError{Why: fmt.Sprint("the claim is refused: ", s.Ended(sha))}
	}
	b.line(id, domain.GateClaim(id, sha, time.Now(), nil))
	b.claims = append(b.claims, id+" "+sha)
	return nil
}
func (b *board) Claim(_ context.Context, id string, gen int64, holder string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.get(id)
	if err := b.moves(it, gen, "ready"); err != nil {
		return err
	}
	it.State, it.UpdatedAt = "running", time.Now()
	it.ClaimGen++
	it.Events = append(it.Events, api.ItemEvent{Op: "claim", Data: map[string]any{"holder": holder}})
	return nil
}
func (b *board) Block(_ context.Context, id string, gen int64, kind, reason string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.get(id)
	if err := b.moves(it, gen, "running", "review", "landing"); err != nil {
		return err
	}
	if scanner.Suspicious(reason) { // the item service's own rule
		return fmt.Errorf("block: %w", &brainclient.StatusError{Status: http.StatusUnprocessableEntity})
	}
	if b.from == nil {
		b.from = map[string]string{}
	}
	b.from[id], it.State = it.State, "blocked"
	it.Events = append(it.Events, api.ItemEvent{Op: "block", By: "agent", Data: map[string]any{"reason": reason}})
	b.did("block %s %s %s", id, kind, reason)
	return nil
}
func (b *board) Refuse(_ context.Context, id, sha, by string) (err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if lost := b.lost; lost != nil {
		if b.lost = nil; !lost() {
			return errors.New("the brain is gone")
		}
		defer func() { err = errors.New("the answer is lost") }()
	}
	b.heads[id].ApprovedSHA = ""
	b.says(id, sha, "changes", by)
	b.did("changes %s %s", id, by)
	return nil
}
func (b *board) gate(_ context.Context, id, sha string) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.gated = time.Now()
	if b.red != nil {
		if why := b.red(sha); why != "" {
			b.did("red %s", id)
			return why, nil
		}
	}
	if b.get(id).State == "running" { // no other state goes to review
		b.get(id).State = "review"
		b.line(id, domain.GateReview(domain.GateResult{SHA: sha}))
	}
	b.posted(id, sha)
	if old := b.heads[id]; old == nil || old.SHA != sha {
		b.heads[id] = &api.GateHead{SHA: sha, Outcome: "green"}
	}
	b.did("green %s", id)
	return "", nil
}
func (b *board) land(_ context.Context, id, sha, by string, _ int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.get(id).State = "done"
	b.did("land %s %v %s", id, sha == b.heads[id].SHA, by)
	return nil
}

func (b *board) said() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.Join(b.log, "\n")
}

type lockedOut struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedOut) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedOut) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

const approves = `{"sha":"SHA","verdict":"approve","findings":[],"summary":"fine"}`

// looper is an executor over a real repository with a fake claude.
func looper(t *testing.T, ids ...string) (Runner, *board, *lockedOut, string) {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("the sweep's lsof is macOS's")
	}
	repo, _ := project(t)
	base := t.TempDir()
	play := filepath.Join(base, "play")
	write(t, play, "claude.sh", playClaude)
	write(t, play, "verdict", approves)
	b, out := &board{heads: map[string]*api.GateHead{}, lapse: filepath.Join(play, "lapse"), lease: 2 * time.Hour}, &lockedOut{}
	until := time.Now().Add(time.Hour)
	read := time.Time{} // the governor's one reading ages: nobody works beside the lane
	for _, id := range ids {
		b.its = append(b.its, &api.ItemDetail{Item: api.Item{ID: id, State: "ready", LaneUntil: &until}})
	}
	r := Runner{Project: "demo-app", Dir: filepath.Join(base, "lane", "demo-app"), Repo: repo, Board: b, Out: out, Now: time.Now, Model: "opus", Reviewer: "opus",
		Plan: func(now time.Time) Plan {
			if read.IsZero() {
				read = now
			}
			return Plan{Cap: 3, Hold5h: 95, Hold7d: 55, Meter: dlane.Meter{FiveHour: 10, SevenDay: 10, At: read}}
		}, Wall: 30 * time.Second, ReviewWall: 30 * time.Second, Idle: 20 * time.Second, Grace: 300 * time.Millisecond,
		Gate: b.gate, Land: b.land,
		Env: []string{"PATH=/usr/bin:/bin", "HOME=" + os.Getenv("HOME"), "PLAY=" + play},
		Fence: func(role, dir string, _ bool, argv ...string) []string {
			if argv[0] != "claude" {
				return argv
			}
			return slices.Concat([]string{"/bin/sh", filepath.Join(play, "claude.sh"), role, dir}, argv)
		}}
	return r, b, out, play
}

// loop runs r until want holds, then ends it and waits.
func loop(t *testing.T, r Runner, want func() bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Loop(ctx, 50*time.Millisecond) }()
	ok := false
	for end := time.Now().Add(60 * time.Second); !ok && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		ok = want()
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("the loop ended with %v", err)
	}
	if !ok {
		t.Fatalf("it never came to that:\n%s", r.Out)
	}
}

func entries(t *testing.T, r Runner) []Entry {
	t.Helper()
	es, err := r.journal().Read()
	if err != nil {
		t.Fatal(err)
	}
	return es
}

// TestLoopTakesItemAfterItem: a review sends the first head back, its
// findings reach the next writer, and both items land with no hand on it.
func TestLoopTakesItemAfterItem(t *testing.T) {
	t.Parallel()
	r, b, out, play := looper(t, "DEMO-1", "DEMO-2")
	write(t, play, "verdict-0", `{"sha":"SHA","verdict":"approve","findings":[{"severity":"M","file":"DEMO-1.txt","line":1,"defect":"off by one","evidence":"it says 0","fix":"say 1"}],"summary":"one defect"}`)
	awake := filepath.Join(play, "awake.sh")
	write(t, play, "awake.sh", `echo "$1 $$" >>`+filepath.Join(play, "awake")+"\nexec sleep 60")
	r.Awake = []string{"/bin/sh", awake}
	r.Gate = func(ctx context.Context, id, sha string) (string, error) {
		n := strings.Count(b.said(), "green")
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			got, _ := os.ReadFile(filepath.Join(play, "awake"))
			if f := strings.Fields(string(got)); len(f) > 0 {
				if pid, _ := strconv.Atoi(f[len(f)-1]); Born(pid) != "" {
					return b.gate(ctx, id, sha)
				}
			}
		}
		t.Errorf("gate %d runs with nothing that keeps the Mac awake", n)
		return b.gate(ctx, id, sha)
	}
	ticks := 0 // several, so that an idle line said twice would show
	loop(t, r, func() bool {
		if b.state("DEMO-2") == "done" && strings.Contains(out.String(), "nothing to do") {
			ticks++
		}
		return ticks > 20
	})

	var by []string
	for _, e := range entries(t, r) {
		if e.Kind == EntryExit && e.Role == dlane.RoleReviewer {
			by = append(by, e.By)
			if e.By != "review-"+e.Session[:8] {
				t.Errorf("reviewer %q of session %s", e.By, e.Session)
			}
		}
	}
	// DEMO-2's first reviewer reads verdict-0 as well.
	want := fmt.Sprintf("green DEMO-1\nchanges DEMO-1 %s\ngreen DEMO-1\nland DEMO-1 true %s\ngreen DEMO-2\nchanges DEMO-2 %s\ngreen DEMO-2\nland DEMO-2 true %s", by[0], by[1], by[2], by[3])
	if got := b.said(); got != want {
		t.Errorf("the board saw\n%s\nwant\n%s", got, want)
	}
	brief, _ := os.ReadFile(filepath.Join(play, "DEMO-1-writer-1"))
	if !strings.Contains(string(brief), "session 2 of 3") || !strings.Contains(string(brief), "last session ended: changes") || !strings.Contains(string(brief), "finding: M DEMO-1.txt:1 off by one | evidence: it says 0 | fix: say 1") {
		t.Errorf("the second writer's brief:\n%s", brief)
	}
	if exists(filepath.Join(r.Dir, "review")) {
		t.Error("the reviewer's checkout is still there")
	}
	got, _ := os.ReadFile(filepath.Join(play, "awake"))
	for _, l := range strings.Split(strings.TrimSpace(string(got)), "\n") {
		_, pid, _ := strings.Cut(l, " ")
		if p, _ := strconv.Atoi(pid); !strings.HasPrefix(l, fmt.Sprint(os.Getpid(), " ")) || !gone(p) {
			t.Errorf("%q: want this process's pid, and its own gone after the step", l)
		}
	}
	if n := strings.Count(out.String(), "nothing to do"); n != 1 {
		t.Errorf("the idle line is there %d times", n)
	}
}

// TestLoopGoesPastAnItemThatFails: main is busy for one, the next one works.
func TestLoopGoesPastAnItemThatFails(t *testing.T) {
	t.Parallel()
	r, b, out, _ := looper(t, "DEMO-1", "DEMO-2")
	r.Land = func(ctx context.Context, id, sha, by string, seen int64) error {
		if id == "DEMO-1" {
			return ErrBusy
		}
		return b.land(ctx, id, sha, by, seen)
	}
	loop(t, r, func() bool {
		return b.state("DEMO-2") == "done" && strings.Contains(out.String(), "DEMO-1 waits: its last step failed")
	})
	if b.state("DEMO-1") != "review" || strings.Count(b.said(), "green DEMO-1") != 1 {
		t.Errorf("DEMO-1 is %s:\n%s", b.state("DEMO-1"), b.said())
	}
	// A new executor, once the pause is over, lands the verdict it has: no
	// second review is paid.
	r.Land, r.Now = b.land, func() time.Time { return time.Now().Add(dlane.Backoff(1)) }
	loop(t, r, func() bool { return b.state("DEMO-1") == "done" })
	n := 0
	for _, e := range entries(t, r) {
		if e.Kind == EntryStart && e.Item == "DEMO-1" {
			n++
		}
	}
	if n != 2 {
		t.Errorf("DEMO-1 took %d sessions, want a writer and a reviewer", n)
	}
}

// TestStopEndsARunningSession: the stop file is enough, and no attempt is lost.
func TestStopEndsARunningSession(t *testing.T) {
	t.Parallel()
	r, b, _, play := looper(t, "DEMO-1")
	write(t, play, "hang-DEMO-1", "")
	stopped := time.Time{}
	loop(t, r, func() bool {
		es, _ := r.journal().Read()
		tally := Fold(es, time.Now())
		if tally.Open != nil && stopped.IsZero() && exists(filepath.Join(play, "DEMO-1-writer-0")) {
			stopped = time.Now()
			if err := WriteStop(r.Dir, "his word"); err != nil {
				t.Error(err)
			}
		}
		return !stopped.IsZero() && tally.Open == nil
	})
	if took := time.Since(stopped); took > 4*time.Second {
		t.Errorf("it took %s", took)
	}
	es := entries(t, r)
	last := es[len(es)-1]
	if it := Fold(es, time.Now()).Items["DEMO-1"]; last.Exit != dlane.ExitInterrupted || it.Attempts != 0 || b.state("DEMO-1") != "running" {
		t.Errorf("last entry %+v, tally %+v", last, it)
	}
}

// TestGatesThatDidNotRunAskHim: five are tried again, six are a question,
// and his answer starts the count anew.
func TestGatesThatDidNotRunAskHim(t *testing.T) {
	t.Parallel()
	r, b, _, _ := looper(t, "DEMO-1")
	r.Gate = func(_ context.Context, _, sha string) (string, error) {
		return "", &NotRunError{SHA: sha, Why: "no node"}
	}
	for i := range dlane.MaxNotRuns {
		if err := r.Once(context.Background()); err == nil || !strings.Contains(err.Error(), "did not run: no node") {
			t.Fatalf("gate %d: %v", i, err)
		}
		if b.said() != "" {
			t.Fatalf("after %d: %s", i+1, b.said())
		}
	}
	if err := r.Once(context.Background()); err != nil || !strings.Contains(b.said(), "block DEMO-1 needs_input the gate or the landing did not run 6 times on one commit: no node") {
		t.Fatalf("%v: %s", err, b.said())
	}
	b.unblock("DEMO-1", "fixed")
	r.Gate = b.gate
	if err := r.Once(context.Background()); err != nil || !strings.Contains(b.said(), "green DEMO-1") {
		t.Errorf("after his answer: %v: %s", err, b.said())
	}
}

// TestFailedStartsAreBounded: no session, so no exit and no attempt: without a
// count of its own the item would try until his ok ends. The count outlives
// the executor, a start that worked ends it, and so does his answer.
func TestFailedStartsAreBounded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, b, out, _ := looper(t, "DEMO-1")
	commit(t, r.Repo.Path, "package-lock.json", "{}\n", "Lock")
	plain, npm := r.Fence, "echo no such version >&2; exit 1"
	r.Fence = func(role, dir string, npmCI bool, argv ...string) []string {
		if npmCI {
			return []string{"/bin/sh", "-c", npm}
		}
		return plain(role, dir, npmCI, argv...)
	}
	for i := range dlane.MaxNotStarts {
		if err := r.Once(ctx); err == nil || !strings.Contains(err.Error(), "npm ci ended with 1: no such version") || b.said() != "" {
			t.Fatalf("start %d: %v, the board saw %q", i, err, b.said())
		}
	}
	if err := r.Once(ctx); err != nil || sessions(t, r, dlane.RoleWriter) != 0 ||
		!strings.HasPrefix(b.said(), "block DEMO-1 needs_input 6 starts in a row failed before their session. Fix the cause, then ultron item unblock DEMO-1 --answer TEXT. The last one: ") || !strings.Contains(b.said(), "no such version") {
		t.Fatalf("%v, the board saw %q\n%s", err, b.said(), out)
	}
	if lines, err := Status("demo-app", r.Dir, time.Now()); err != nil || !strings.Contains(strings.Join(lines, "\n"), "6 starts failed before their session: ") {
		t.Errorf("the status: %q %v", lines, err)
	}
	b.unblock("DEMO-1", "fixed")
	npm = "mkdir -p node_modules"
	if err := r.Once(ctx); err != nil || sessions(t, r, dlane.RoleWriter) != 1 || b.state("DEMO-1") != "review" {
		t.Errorf("after his answer: %v, %s\n%s", err, b.state("DEMO-1"), out)
	}

	not, start := Entry{Kind: EntryNotStarted, Item: "DEMO-1", Why: "w"}, Entry{Kind: EntryStart, Item: "DEMO-1"}
	if got := Fold([]Entry{not, not, start, not}, time.Now()).Items["DEMO-1"]; got.NotStarts != 1 || got.Attempts != 0 {
		t.Errorf("a start that worked between them: %+v", got)
	}
	ctx, cancel := context.WithCancel(ctx)
	r, _, _, _ = looper(t, "DEMO-1")
	commit(t, r.Repo.Path, "package-lock.json", "{}\n", "Lock")
	r.Fence = func(string, string, bool, ...string) []string { cancel(); return []string{"/bin/sleep", "5"} }
	if err := r.Once(ctx); err == nil || Fold(entries(t, r), time.Now()).Items["DEMO-1"].NotStarts != 0 {
		t.Errorf("an executor told to stop: %v, %+v", err, entries(t, r))
	}
}

// TestNoSessionOnABriefThatDoesNotFit: the item is not claimed for it, no
// session starts, and nothing is cut.
func TestNoSessionOnABriefThatDoesNotFit(t *testing.T) {
	t.Parallel()
	r, b, out, _ := looper(t, "DEMO-1")
	b.its[0].Body.Goal = strings.Repeat("x", BriefMax)
	if err := r.Once(context.Background()); err == nil || !strings.Contains(err.Error(), "DEMO-1: the writer's brief has 1") || sessions(t, r, dlane.RoleWriter) != 0 || b.state("DEMO-1") != "ready" {
		t.Fatalf("the writer: %v, %d sessions, %s\n%s", err, sessions(t, r, dlane.RoleWriter), b.state("DEMO-1"), out)
	}
	b.its[0].Body.Goal = "small"
	if err := r.Once(context.Background()); err != nil || b.state("DEMO-1") != "review" {
		t.Errorf("anchor: %v, %s\n%s", err, b.state("DEMO-1"), out)
	}
}

// TestTooManyHeldPathsGoBack: no reviewer reads a list that does not fit, and
// the same head would fail for ever, so its writer is told and undoes it.
func TestTooManyHeldPathsGoBack(t *testing.T) {
	t.Parallel()
	r, b, out, play := looper(t, "DEMO-1")
	write(t, play, "do-0", `mkdir -p scripts/gen; for i in $(seq 1000 1999); do : >"scripts/gen/`+strings.Repeat("x", 120)+`-$i.sh"; done; git add -A; git commit -qm "Generate"`)
	write(t, play, "do-1", `git rm -rq scripts/gen; echo 1 >DEMO-1.txt; git add -A; git commit -qm "Undo"`)
	loop(t, r, func() bool {
		return b.state("DEMO-1") == "done" || strings.Contains(out.String(), "its last step failed")
	})
	if got := b.said(); !strings.HasPrefix(got, "green DEMO-1\nchanges DEMO-1 lane\ngreen DEMO-1\nland DEMO-1 true ") {
		t.Fatalf("the board saw\n%s\n%s", got, out)
	}
	brief, _ := os.ReadFile(filepath.Join(play, "DEMO-1-writer-1"))
	for _, want := range []string{"last session ended: changes\n", "why: the change touches 1000 paths the operator is asked about: the reviewer's brief has 1", "must be smaller. The first is \"scripts/gen/xx"} {
		if !strings.Contains(string(brief), want) {
			t.Errorf("no %q in the second writer's brief:\n%s", want, brief)
		}
	}
	if n := sessions(t, r, dlane.RoleReviewer); n != 1 {
		t.Errorf("%d reviewer sessions, want the second head's alone", n)
	}
}

// TestReviewerWithNoVerdictIsBounded: a verdict for another commit counts as
// none, costs the writer nothing, and the third asks him.
func TestReviewerWithNoVerdictIsBounded(t *testing.T) {
	t.Parallel()
	r, b, _, play := looper(t, "DEMO-1")
	write(t, play, "verdict", strings.Replace(approves, "SHA", strings.Repeat("a", 40), 1))
	loop(t, r, func() bool { return b.state("DEMO-1") == "blocked" })
	if got := b.said(); got != "green DEMO-1\nblock DEMO-1 capability 3 reviewer sessions ended with no verdict" {
		t.Errorf("the board saw\n%s", got)
	}
	it := Fold(entries(t, r), time.Now()).Items["DEMO-1"]
	if it.Attempts != 0 || it.ReviewFails != 3 || it.Judged != (Judged{}) {
		t.Errorf("tally %+v", it)
	}
}

// TestConflictCostsNoReview: a head main moved away from goes back at once.
func TestConflictCostsNoReview(t *testing.T) {
	t.Parallel()
	r, b, _, play := looper(t, "DEMO-1")
	if err := r.Once(context.Background()); err != nil {
		t.Fatal(err)
	}
	commit(t, r.Repo.Path, "DEMO-1.txt", "mine\n", "Mine")
	if err := r.Once(context.Background()); err != nil || !strings.HasSuffix(b.said(), "changes DEMO-1 lane") {
		t.Fatalf("%v: %s", err, b.said())
	}
	if exists(filepath.Join(play, "DEMO-1-reviewer-0")) {
		t.Error("a reviewer was started")
	}
	if it := Fold(entries(t, r), time.Now()).Items["DEMO-1"]; it.Attempts != 0 || it.Conflicts != 1 || !strings.Contains(it.LastWhy, "rebase on main") {
		t.Errorf("tally %+v", it)
	}
}

func TestLandingEndings(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		err      error
		attempts int
		landed   bool
		fails    bool
	}{
		"landed":     {nil, 0, true, false},
		"asks him":   {&StopError{Why: "held, the item asks: hold @a", Question: "hold @a", Asks: true}, 0, false, false},
		"sent back":  {fmt.Errorf("lane land: %w", &StopError{Why: "the merge is red"}), 1, false, false},
		"main moved": {fmt.Errorf("lane land: %w", &StopError{Why: "conflicts with main", Conflict: true}), 0, false, false},
		"busy":       {ErrBusy, 0, false, true},
	} {
		r, b, out, _ := looper(t)
		if err := os.MkdirAll(r.Dir, 0o700); err != nil {
			t.Fatal(err)
		}
		b.heads["DEMO-1"] = &api.GateHead{SHA: "x", ApprovedSHA: "x"}
		r.Land = func(context.Context, string, string, string, int64) error { return c.err }
		err := r.land(context.Background(), "DEMO-1", view{heads: map[string]api.GateHead{"DEMO-1": {State: "landing", ApprovedSHA: "x"}}})
		it := Fold(entries(t, r), time.Now()).Items["DEMO-1"]
		if (err != nil) != c.fails || c.fails && !errors.Is(err, c.err) || it.Attempts != c.attempts || it.Landed != c.landed {
			t.Errorf("%s: %v, %+v", name, err, it)
		}
		if asks := name == "asks him"; it.Asked.IsZero() == asks || (it.Conflicts == 1) != (name == "main moved") || strings.Contains(out.String(), "DEMO-1 asks you: hold @a\n") != asks {
			t.Errorf("%s: asked %v\n%s", name, it.Asked, out)
		}
		if posted := b.said() == "changes DEMO-1 lane"; posted != (name == "main moved") { // the others Land posts
			t.Errorf("%s: the board saw %q", name, b.said())
		}
	}
}

const (
	asksFor = `{"sha":"SHA","verdict":"changes","findings":[{"severity":"M","file":"DEMO-1.txt","line":1,"defect":"off by one","evidence":"it says 0","fix":"say 1"}],"summary":"one defect"}`
	asksHim = `out='{"status":"blocked","summary":"s","question":"which port?"}'`
)

func sessions(t *testing.T, r Runner, role string) (n int) {
	t.Helper()
	for _, e := range entries(t, r) {
		if e.Kind == EntryStart && e.Role == role {
			n++
		}
	}
	return n
}

// TestQuestionIsAskedWhateverTheState: in a fix round the item is still in
// review, and a claim that ran out leaves it ready. One session asks.
func TestQuestionIsAskedWhateverTheState(t *testing.T) {
	t.Parallel()
	t.Run("in a fix round", func(t *testing.T) {
		r, b, _, play := looper(t, "DEMO-1")
		write(t, play, "verdict", asksFor)
		write(t, play, "do-1", asksHim)
		loop(t, r, func() bool { return b.state("DEMO-1") == "blocked" || sessions(t, r, dlane.RoleWriter) > 2 })
		if got := b.said(); !strings.HasSuffix(got, "\nblock DEMO-1 needs_input the writer asks: which port?") || sessions(t, r, dlane.RoleWriter) != 2 {
			t.Errorf("the board saw\n%s", got)
		}
	})
	t.Run("after the claim ran out", func(t *testing.T) {
		r, b, _, play := looper(t, "DEMO-1")
		write(t, play, "do-0", `touch "$PLAY/lapse"; `+asksHim)
		loop(t, r, func() bool { return b.state("DEMO-1") == "blocked" || sessions(t, r, dlane.RoleWriter) > 1 })
		if got := b.said(); got != "block DEMO-1 needs_input the writer asks: which port?" || sessions(t, r, dlane.RoleWriter) != 1 {
			t.Errorf("the board saw\n%s", got)
		}
	})
}

// TestNoNewCommitIsAnAttempt: a writer sent back that commits nothing hands
// in the refused head again, which its cached gate would call green.
func TestNoNewCommitIsAnAttempt(t *testing.T) {
	t.Parallel()
	r, b, _, play := looper(t, "DEMO-1")
	write(t, play, "verdict", asksFor)
	write(t, play, "do-1", ":")
	write(t, play, "do-2", ":")
	loop(t, r, func() bool { return b.state("DEMO-1") == "blocked" || sessions(t, r, dlane.RoleWriter) > 3 })
	if got := b.said(); !strings.Contains(got, "\nblock DEMO-1 capability 3 attempts, the last ended gate_red: no new commit") || sessions(t, r, dlane.RoleWriter) != 3 {
		t.Errorf("the board saw\n%s", got)
	}
	brief, _ := os.ReadFile(filepath.Join(play, "DEMO-1-writer-2"))
	if !strings.Contains(string(brief), "why: no new commit") || !strings.Contains(string(brief), "finding: M DEMO-1.txt:1 off by one") {
		t.Errorf("the third writer's brief:\n%s", brief)
	}
}

// TestRedGateTellsTheNextWriter: the end of what the check printed reaches
// the next brief, with the check's own command line.
func TestRedGateTellsTheNextWriter(t *testing.T) {
	t.Parallel()
	r, b, _, play := looper(t, "DEMO-1")
	commit(t, r.Repo.Path, "scripts/check.sh", "# --skip-npm-ci  reuse node_modules\n", "Check")
	first := ""
	b.red = func(sha string) string {
		if first == "" {
			first = sha
		}
		if sha == first {
			return strings.Repeat("noise ", 200) + "FAIL smoke: set ULTRON_PLAYWRIGHT"
		}
		return ""
	}
	loop(t, r, func() bool { return b.state("DEMO-1") == "done" })
	brief, _ := os.ReadFile(filepath.Join(play, "DEMO-1-writer-1"))
	if !strings.Contains(string(brief), "last session ended: gate_red") || !strings.Contains(string(brief), "FAIL smoke: set ULTRON_PLAYWRIGHT\n") ||
		!strings.Contains(string(brief), "check, `scripts/check.sh --skip-npm-ci`, before you end") {
		t.Errorf("the second writer's brief:\n%s", brief)
	}
}

// TestAWriterReadsItsOwnCommitIds: the gate and the reviewer see commits the
// lane wrote. What they say of one reaches the writer under the id its clone
// has, short or whole, of the head and of one before it; the journal keeps theirs.
func TestAWriterReadsItsOwnCommitIds(t *testing.T) {
	t.Parallel()
	r, b, _, play := looper(t, "DEMO-1")
	step := `export TZ=UTC+3; for f in a b; do echo x$n >$f.txt; git add -A; git commit -qm "Step $n $f"; done; git rev-parse HEAD~1 HEAD >"$PLAY/own-$n"`
	write(t, play, "do-0", step)
	write(t, play, "do-1", step)
	write(t, play, "review-do", `[ -e "$PLAY/verdict-0" ] || printf '{"sha":"SHA","verdict":"changes","findings":[{"severity":"M","file":"a.txt","line":1,"defect":"%s drops it","evidence":"git show %s","fix":"amend %s"}],"summary":"s"}' "$(git rev-parse --short=7 HEAD~1)" "$(git rev-parse HEAD)" "$(git rev-parse --short HEAD~3)" >"$PLAY/verdict-0"`)
	first := ""
	b.red = func(sha string) string {
		if first == "" {
			first = sha
			return "FAIL at " + sha[:9] + ", " + sh(t, r.Repo.Path, "rev-parse", sha+"^") + " is good, 1234567 and deadbeef1 are none"
		}
		return ""
	}
	loop(t, r, func() bool { return b.state("DEMO-1") == "done" })
	read := func(name string) string { b, _ := os.ReadFile(filepath.Join(play, name)); return string(b) }
	one, two := strings.Fields(read("own-0")), strings.Fields(read("own-1"))
	if len(one) != 2 || len(two) != 2 {
		t.Fatalf("own ids: %q %q", one, two)
	}
	for name, want := range map[string]string{
		"DEMO-1-writer-1": "why: the gate is red at " + one[1][:12] + ", its last output: FAIL at " + one[1][:12] + ", " + one[0][:12] + " is good, 1234567 and deadbeef1 are none\n",
		"DEMO-1-writer-2": "finding: M a.txt:1 " + two[0][:12] + " drops it | evidence: git show " + two[1][:12] + " | fix: amend " + one[0][:12] + "\n",
	} {
		if brief := read(name); !strings.Contains(brief, want) {
			t.Errorf("%s, want %q:\n%s", name, want, brief)
		}
	}
	for _, e := range entries(t, r) {
		if e.Kind == EntryGate && e.Head == first && (!strings.Contains(e.Why, first[:12]) || e.From != one[1] || len(e.Names) != 2) {
			t.Errorf("the journal has %+v", e)
		}
	}
}

// TestRefusedLoginStopsTheLane: the first one is enough, and the stop file
// says how to go on.
func TestRefusedLoginStopsTheLane(t *testing.T) {
	t.Parallel()
	r, b, _, play := looper(t, "DEMO-1")
	write(t, play, "do-0", `echo '{"type":"result","subtype":"success","is_error":true,"api_error_status":401,"result":"Failed to authenticate"}'; exit 1`)
	loop(t, r, func() bool { why, _ := Stopped(r.Dir); return why != "" })
	if why, _ := Stopped(r.Dir); !strings.Contains(why, "ultron lane login") || !strings.Contains(why, "401 Failed to authenticate") || sessions(t, r, dlane.RoleWriter) != 1 || b.state("DEMO-1") != "running" {
		t.Errorf("stopped: %q", why)
	}
}

// TestRebasedRoundLands: the brief's own line brings main into the clone,
// and the round after a conflict goes through.
func TestRebasedRoundLands(t *testing.T) {
	t.Parallel()
	r, b, _, play := looper(t, "DEMO-1")
	if err := r.Once(context.Background()); err != nil {
		t.Fatal(err)
	}
	commit(t, r.Repo.Path, "DEMO-1.txt", "mine\n", "Mine")
	write(t, play, "do-1", "line=$(sed -n 's/.*To rebase on main: `\\(.*\\)`.*/\\1/p' \"$PLAY/$item-writer-1\")\n"+
		`eval "$line" >/dev/null 2>&1 || { git checkout -q --theirs DEMO-1.txt; git add -A; GIT_EDITOR=true git rebase --continue >/dev/null; }`)
	loop(t, r, func() bool { return b.state("DEMO-1") == "done" || sessions(t, r, dlane.RoleWriter) > 2 })
	m, err := r.Repo.Merge(context.Background(), "DEMO-1", b.heads["DEMO-1"].SHA)
	if err != nil || !m.FF || b.state("DEMO-1") != "done" || sessions(t, r, dlane.RoleWriter) != 2 {
		t.Errorf("%v, fast-forward %v:\n%s", err, m.FF, b.said())
	}
}

// TestPrepareTakesNoHalfForWhole: a clone or an install cut short is made
// again, a changed lock file is installed, the same one is not.
func TestPrepareTakesNoHalfForWhole(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, _, _, play := looper(t)
	commit(t, r.Repo.Path, "package-lock.json", "{}\n", "Lock")
	plain := r.Fence
	r.Fence = func(role, dir string, npmCI bool, argv ...string) []string {
		if npmCI {
			return []string{"/bin/sh", "-c", `echo x >>"$PLAY/npm"; mkdir -p node_modules; code=$(cat "$PLAY/npm-exit"); [ "$code" != 2 ] || echo "npm error code E404" >&2; echo "npm: no such version" >&2; exit "$code"`}
		}
		return plain(role, dir, npmCI, argv...)
	}
	for _, d := range []string{"work/DEMO-1.part/.git", "log"} {
		if err := os.MkdirAll(filepath.Join(r.Dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	it, asked := api.ItemDetail{Item: api.Item{ID: "DEMO-1"}}, map[string]bool{}
	dir := r.clone("DEMO-1")
	for i, c := range []struct {
		lock, exit string // the lock file written before, "" for as it is
		answer     string // his, to the question of the step before
		installs   int    // so far
		why, err   string
		asks       string
	}{
		{"", "1", "", 1, "", "no session starts without node_modules: npm ci ended with 1: npm: no such version", ""},
		{"", "0", "", 2, "", "", ""},
		{"", "0", "", 2, "", "", ""},
		{`{"a":1,"packages":{}}`, "0", "", 2, "", "", asksAbout(`{"a":1,"packages":{}}`) + "package-lock.json adds or changes no package; Answer yes"},
		{"", "0", "yes", 3, "", "", ""},
		{"", "0", "", 3, "", "", ""},
		{`{"a":2,"packages":{}}`, "125", "", 3, "", "", asksAbout(`{"a":2,"packages":{}}`)},                                // his yes was to other bytes
		{"", "125", "yes", 4, "", "no session starts without node_modules: nothing was started: npm: no such version", ""}, // the network: the fence says so
		{"", "2", "", 5, "npm ci ended with 2: npm error code E404 npm: no such version", "", ""},
		{`{"a":3,"packages":{}}`, "0", "", 5, "", "", asksAbout(`{"a":3,"packages":{}}`)},
		{"", "0", "yes, but pin it", 5, "did not say yes to this package-lock.json", "", ""},
		{"{}\n", "0", "", 6, "", "", ""}, // main's own again
		{"", "0", "", 7, "", "", ""},     // the mark is of an ultron that proved no install
	} {
		if i == 12 {
			write(t, r.Dir, "log/DEMO-1.installed", blobID([]byte("{}\n")))
		}
		write(t, play, "npm-exit", c.exit)
		if c.lock != "" {
			write(t, dir, "package-lock.json", c.lock)
		}
		if c.answer != "" {
			it.Events = append(it.Events, api.ItemEvent{Op: "unblock", By: "operator", Data: map[string]any{"answer": c.answer}})
		}
		got, why, ask, err := r.prepare(ctx, it, ItemTally{asked: asked})
		if ask == nil != (c.asks == "") || ask != nil && !strings.HasPrefix(ask.full, c.asks) {
			t.Errorf("step %d asks %+v, want %q", i, ask, c.asks)
		}
		if ask != nil {
			asked[textID(ask.full)] = true
			it.Events = append(it.Events, api.ItemEvent{Op: "block", By: "agent", Data: map[string]any{"reason": ask.full}})
		}
		n, _ := os.ReadFile(filepath.Join(play, "npm"))
		if (c.err == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), c.err) || err == nil && got != dir ||
			!strings.Contains(why, c.why) || (c.why == "") != (why == "") || strings.Count(string(n), "x") != c.installs {
			t.Errorf("step %d: %q %q %v after %d installs", i, got, why, err, strings.Count(string(n), "x"))
		}
	}
	if exists(dir + ".part") {
		t.Error("the half clone is still there")
	}
	if b := (Brief{Item: "DEMO-1", NoModules: "npm: no such version"}).Text(); !strings.Contains(b, dataHeading+"\nnothing installed from this branch's lock file: npm: no such version\n") {
		t.Errorf("the brief:\n%s", b)
	}
}

// TestSessionsStayInsideTheClaim: it is made after the preparation, a
// session gets no more than it has left, and one too old is made anew.
func TestSessionsStayInsideTheClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, b, out, play := looper(t, "DEMO-1")
	commit(t, r.Repo.Path, "package-lock.json", "{}\n", "Lock")
	plain, during := r.Fence, ""
	r.Fence = func(role, dir string, npmCI bool, argv ...string) []string {
		if npmCI {
			during = b.state("DEMO-1")
			return []string{"/bin/mkdir", "-p", "node_modules"}
		}
		return plain(role, dir, npmCI, argv...)
	}
	write(t, play, "do-0", "exit 1")
	if err := r.Once(ctx); err != nil || during != "ready" || b.state("DEMO-1") != "running" {
		t.Fatalf("%v: npm ci ran while the item was %s", err, during)
	}
	it := b.get("DEMO-1")
	it.UpdatedAt = time.Now().Add(-30 * time.Minute)
	write(t, play, "do-1", "exit 1")
	if err := r.Once(ctx); err != nil || it.ClaimGen != 1 || sessions(t, r, dlane.RoleWriter) != 2 {
		t.Fatalf("30 minutes into a claim of 120: %v\n%s", err, out)
	}
	it.UpdatedAt = time.Now().Add(-105 * time.Minute)
	if err := r.Once(ctx); err != nil || !strings.Contains(out.String(), "DEMO-1 waits: its claim ends at") || sessions(t, r, dlane.RoleWriter) != 2 {
		t.Fatalf("15 minutes before its end: %v\n%s", err, out)
	}
	b.stuck = true // the Mac slept past its end, and the brain has yet to look
	it.UpdatedAt = time.Now().Add(-130 * time.Minute)
	if err := r.Once(ctx); err != nil || !strings.Contains(out.String(), "DEMO-1 waits: its claim ended at") || sessions(t, r, dlane.RoleWriter) != 2 {
		t.Fatalf("10 minutes after its end: %v\n%s", err, out)
	}
	b.stuck = false
	it.UpdatedAt = time.Now().Add(-125 * time.Minute)
	if err := r.Once(ctx); err != nil || it.ClaimGen != 2 || sessions(t, r, dlane.RoleWriter) != 3 || b.state("DEMO-1") != "review" || it.Attempts != 0 {
		t.Fatalf("%v: claim %d, %s, %d attempts on the board", err, it.ClaimGen, b.state("DEMO-1"), it.Attempts)
	}
	write(t, play, "hang-DEMO-1", "")
	it.State, it.MaxAttempts = "running", 9
	if err := r.journal().Append(Entry{At: r.Now(), Kind: EntryGate, Item: "DEMO-1", Exit: dlane.ExitGateRed}); err != nil {
		t.Fatal(err)
	}
	v, err := r.snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	v.leases["DEMO-1"] = r.Now().Add(leaseSpare + time.Second)
	if err := r.start(ctx, dlane.Action{Kind: dlane.Start, Item: "DEMO-1"}, v); err != nil {
		t.Fatal(err)
	}
	es := entries(t, r)
	if last := es[len(es)-1]; last.Exit != dlane.ExitUnavailable || !strings.Contains(last.Why, "no end after") {
		t.Errorf("last entry %+v", last)
	}
}

// TestLeaseIsTheBrains: a session under a short claim ends before it, one too
// short for any is not worked under, and a brain that names no end is taken
// for one that holds the built-in time.
func TestLeaseIsTheBrains(t *testing.T) {
	t.Parallel()
	r, b, _, play := looper(t, "DEMO-1")
	write(t, play, "hang-DEMO-1", "")
	b.lease = leaseSpare + 2*time.Second
	if err := r.Once(context.Background()); err != nil {
		t.Fatal(err)
	}
	es := entries(t, r)
	if last := es[len(es)-1]; last.Exit != dlane.ExitUnavailable || !strings.Contains(last.Why, "no end after 1.") {
		t.Errorf("under a claim with 2 seconds to spare: %+v", last)
	}
	r, b, _, _ = looper(t, "DEMO-1")
	b.lease = leaseSpare
	if err := r.Once(context.Background()); err == nil || !strings.Contains(err.Error(), "too short for a session") || sessions(t, r, dlane.RoleWriter) != 0 {
		t.Errorf("under a claim of 5 minutes: %v", err)
	}
	at := time.Now()
	if got := leaseEnd(api.Item{UpdatedAt: at}); !got.Equal(at.Add(45 * time.Minute)) {
		t.Errorf("an older brain: %s from %s", got, at)
	}
}

// TestRedPostedGateRenewsTheClaim: the brain keeps a claim that showed a
// verdict inside its lease, so the next session need not wait.
func TestRedPostedGateRenewsTheClaim(t *testing.T) {
	t.Parallel()
	r, b, _, play := looper(t, "DEMO-1")
	b.red = func(string) string { return "FAIL" }
	if err := r.Once(context.Background()); err != nil {
		t.Fatal(err)
	}
	v, err := r.snapshot(context.Background())
	if at := b.get("DEMO-1").UpdatedAt; err != nil || !v.leases["DEMO-1"].Equal(at.Add(4*time.Hour)) {
		t.Errorf("%v: the claim is held to %s, want 4 hours from %s", err, v.leases["DEMO-1"], at)
	}
	write(t, play, "do-1", ":") // no new commit: nothing is posted
	b.get("DEMO-1").UpdatedAt = time.Now()
	if err := r.Once(context.Background()); err != nil {
		t.Fatal(err)
	}
	v, err = r.snapshot(context.Background())
	if at := b.get("DEMO-1").UpdatedAt; err != nil || !v.leases["DEMO-1"].Equal(at.Add(2*time.Hour)) {
		t.Errorf("%v: the claim is held to %s, want 2 hours from %s", err, v.leases["DEMO-1"], at)
	}
}

// TestGreenGateOutlivesTheClaim: the claim ends while the check runs, and
// the head goes to its reviewer, not to a second writer.
func TestGreenGateOutlivesTheClaim(t *testing.T) {
	t.Parallel()
	r, b, _, _ := looper(t, "DEMO-1")
	gates := 0
	r.Gate = func(ctx context.Context, id, sha string) (string, error) {
		if gates++; gates == 1 {
			b.mu.Lock()
			b.get(id).State = "ready"
			b.mu.Unlock()
		}
		return b.gate(ctx, id, sha)
	}
	loop(t, r, func() bool { return b.state("DEMO-1") == "done" || sessions(t, r, dlane.RoleWriter) > 1 })
	if gates != 2 || sessions(t, r, dlane.RoleWriter) != 1 {
		t.Errorf("%d gates, the board saw\n%s", gates, b.said())
	}
}

// TestOnlyTheWritersFaultsCost: a bundle that fails for the machine's reason
// says why, costs nothing and asks him the second time.
func TestOnlyTheWritersFaultsCost(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tally := func(r Runner) ItemTally { return Fold(entries(t, r), time.Now()).Items["DEMO-1"] }
	for do, why := range map[string]string{":": "holds no new commit to take", "git checkout -q --detach; git branch -qD item/DEMO-1": "has no branch item/DEMO-1"} {
		r, _, _, play := looper(t, "DEMO-1")
		write(t, play, "do-0", do)
		if err := r.Once(ctx); err != nil {
			t.Fatal(err)
		}
		if it := tally(r); it.Attempts != 1 || !strings.Contains(it.LastWhy, why) {
			t.Errorf("%s: %+v", do, it)
		}
	}
	for name, bundle := range map[string]string{"bundle": `echo "fatal: disk full" >&2; exit 128`, "fetch": "echo garbage"} {
		r, b, _, _ := looper(t, "DEMO-1")
		plain := r.Fence
		r.Fence = func(role, dir string, npmCI bool, argv ...string) []string {
			if argv[0] == "git" {
				return []string{"/bin/sh", "-c", bundle}
			}
			return plain(role, dir, npmCI, argv...)
		}
		want := map[string]string{"bundle": "git bundle ended with 128: fatal: disk full", "fetch": "the head could not be taken: git fetch"}[name]
		for range dlane.MaxNotRuns {
			if err := r.Once(ctx); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("%s: %v", name, err)
			}
		}
		if err := r.Once(ctx); err != nil || tally(r).Attempts != 0 || !strings.Contains(b.said(), "block DEMO-1 needs_input the gate or the landing did not run 6 times on one commit: "+want) {
			t.Errorf("%s: %v, %+v:\n%s", name, err, tally(r), b.said())
		}
	}
}

// TestOneStartWithoutAReading: the next one waits an hour or for a reading,
// the governor's too, and after three he is told what to type.
func TestOneStartWithoutAReading(t *testing.T) {
	t.Parallel()
	r, b, out, play := looper(t, "DEMO-1")
	until := time.Now().Add(9 * time.Hour)
	b.get("DEMO-1").MaxAttempts, b.get("DEMO-1").LaneUntil = 9, &until
	for i := range 5 {
		write(t, play, fmt.Sprint("do-", i), "exit 1")
	}
	now, meter := time.Now().Add(-20*time.Minute), dlane.Meter{}
	r.Now = func() time.Time { return now }
	r.Plan = func(time.Time) Plan { return Plan{Cap: 3, Hold5h: 95, Hold7d: 55, Meter: meter} }
	if err := r.Once(context.Background()); err != nil || sessions(t, r, dlane.RoleWriter) != 1 {
		t.Fatalf("the first: %v\n%s", err, out)
	}
	now = now.Add(20 * time.Minute)
	if err := r.Once(context.Background()); err != nil || sessions(t, r, dlane.RoleWriter) != 1 || !strings.Contains(out.String(), "DEMO-1 waits: no meter reading") {
		t.Fatalf("the second: %v\n%s", err, out)
	}
	meter = dlane.Meter{FiveHour: 10, SevenDay: 10, At: now.Add(-16 * time.Minute)}
	if err := r.Once(context.Background()); err != nil || sessions(t, r, dlane.RoleWriter) != 2 {
		t.Errorf("after a reading: %v\n%s", err, out)
	}
	for i, want := range []int{2, 3, 3, 4, 4, 4} { // half an hour each: the third blind one is the fourth of all
		now = now.Add(30*time.Minute + time.Second)
		b.get("DEMO-1").UpdatedAt = now
		if err := r.Once(context.Background()); err != nil || sessions(t, r, dlane.RoleWriter) != want {
			t.Fatalf("%d half hours later: %v, %d sessions, want %d\n%s", i+1, err, sessions(t, r, dlane.RoleWriter), want, out)
		}
	}
	if !strings.Contains(out.String(), "3 starts in a row gave no meter reading: ultron lane stop demo-app && ultron lane resume demo-app") {
		t.Errorf("it does not say what to type:\n%s", out)
	}
}

// apiFails is a do-<n> whose first request the API failed: no reading.
const apiFails = `echo '{"type":"result","subtype":"success","is_error":true,"api_error_status":529,"usage":{},"result":"overloaded"}'; exit 1`

// TestAFailedRequestIsNoBlindStart: the last reading is old, the API fails the
// first request, and the lane goes on by itself when the API is back.
func TestAFailedRequestIsNoBlindStart(t *testing.T) {
	t.Parallel()
	r, b, out, play := looper(t, "DEMO-1")
	write(t, play, "do-0", apiFails)
	now := time.Now().Add(-30 * time.Minute)
	r.Now = func() time.Time { return now }
	r.Plan(now) // the governor's last reading
	now = now.Add(16 * time.Minute)
	if err := r.Once(context.Background()); err != nil || !strings.Contains(out.String(), "ended unavailable") {
		t.Fatalf("the first: %v\n%s", err, out)
	}
	now = now.Add(6 * time.Minute)
	if err := r.Once(context.Background()); err != nil || b.state("DEMO-1") != "review" {
		t.Errorf("six minutes later: %v\n%s", err, out)
	}
	start := func(id string) Entry { return Entry{At: now, Kind: EntryStart, Item: "DEMO-1", Session: id} }
	exit := func(id string, e dlane.Exit, tokens int64) Entry {
		return Entry{At: now, Kind: EntryExit, Item: "DEMO-1", Session: id, Exit: e, Tokens: tokens}
	}
	for name, c := range map[string]struct {
		es   []Entry
		want int
	}{
		"unavailable":           {[]Entry{start("a"), exit("a", dlane.ExitUnavailable, 0)}, 0},
		"limit":                 {[]Entry{start("a"), exit("a", dlane.ExitLimit, 0)}, 0},
		"no login":              {[]Entry{start("a"), exit("a", dlane.ExitNoLogin, 0)}, 0},
		"refused at init":       {[]Entry{start("a"), exit("a", dlane.ExitRefused, 0)}, 0},
		"it used tokens":        {[]Entry{start("a"), exit("a", dlane.ExitUnavailable, 9)}, 1},
		"a crash":               {[]Entry{start("a"), exit("a", dlane.ExitCrash, 0)}, 1},
		"killed with no answer": {[]Entry{start("a"), {At: now, Kind: EntryExit, Item: "DEMO-1", Session: "a", Exit: dlane.ExitUnavailable, Unsure: true}}, 1},
		"only its own":          {[]Entry{start("a"), exit("a", dlane.ExitCrash, 0), start("b"), exit("b", dlane.ExitLimit, 0)}, 1},
		"another's late exit":   {[]Entry{start("a"), exit("b", dlane.ExitLimit, 0)}, 1},
		"he resumed it":         {[]Entry{start("a"), exit("a", dlane.ExitCrash, 0), {At: now, Kind: EntryResume}}, 0},
		"he resumed it alive":   {[]Entry{start("a"), {At: now, Kind: EntryResume}, exit("a", dlane.ExitUnavailable, 0)}, 0},
		"and another began":     {[]Entry{start("a"), {At: now, Kind: EntryResume}, exit("a", dlane.ExitUnavailable, 0), start("b")}, 1},
	} {
		if got := Fold(c.es, now).Blind(time.Time{}); got != c.want {
			t.Errorf("%s: %d blind starts, want %d", name, got, c.want)
		}
	}
}

// TestTwoRefusalsWithNoUsageStopTheLane: nothing says when the plan opens
// again, so the lane asks once more and no further.
func TestTwoRefusalsWithNoUsageStopTheLane(t *testing.T) {
	t.Parallel()
	r, _, out, play := looper(t, "DEMO-1")
	for _, n := range []string{"do-0", "do-1"} {
		write(t, play, n, `echo '{"type":"rate_limit_event","rate_limit_info":{"status":"rejected"}}'; sleep 5; exit 1`)
	}
	now := time.Now().Add(-20 * time.Minute)
	r.Now = func() time.Time { return now }
	if err := r.Once(context.Background()); err != nil || !strings.Contains(out.String(), "ended limit") {
		t.Fatalf("the first: %v\n%s", err, out)
	}
	now = now.Add(20 * time.Minute)
	if err := r.Once(context.Background()); err == nil || !strings.Contains(err.Error(), "stopped itself: the plan refused two sessions in a row") {
		t.Fatalf("the second: %v\n%s", err, out)
	}
	if _, err := Resume(r.Dir, now); err != nil {
		t.Fatal(err)
	}
	limit := Entry{At: now, Kind: EntryExit, Item: "DEMO-1", Role: dlane.RoleWriter, Exit: dlane.ExitLimit}
	read, under, week, crash := limit, limit, limit, limit
	read.Meter, crash.Exit = &dlane.Meter{FiveHour: 85, At: now}, dlane.ExitCrash
	under.Meter, week.Meter = &dlane.Meter{FiveHour: 84, SevenDay: 54, At: now}, &dlane.Meter{SevenDay: 55, At: now}
	for name, c := range map[string]struct {
		es   []Entry
		want int
	}{"resumed": {entries(t, r), 0}, "two": {[]Entry{limit, limit}, 2}, "one said its usage": {[]Entry{limit, read, limit}, 1}, "the week": {[]Entry{limit, week}, 0}, "both under the lines": {[]Entry{under, under}, 2}, "not in a row": {[]Entry{limit, crash, limit}, 1}} {
		if got := Fold(c.es, now).BlindLimits(95, 55); got != c.want {
			t.Errorf("%s: %d, want %d", name, got, c.want)
		}
	}
}

// TestTwoRefusalsUnderTheLinesStopTheLane: the plan can refuse for a limit
// that is in neither window, and the reading then looks like room.
func TestTwoRefusalsUnderTheLinesStopTheLane(t *testing.T) {
	t.Parallel()
	r, _, out, play := looper(t, "DEMO-1")
	for _, n := range []string{"do-0", "do-1"} {
		write(t, play, n, `echo '{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","unifiedWindows":{"five_hour":{"utilization":0.55},"seven_day":{"utilization":0.29}}}}'; sleep 5; exit 1`)
	}
	now := time.Now().Add(-20 * time.Minute)
	r.Now = func() time.Time { return now }
	if err := r.Once(context.Background()); err != nil || !strings.Contains(out.String(), "ended limit") {
		t.Fatalf("the first: %v\n%s", err, out)
	}
	now = now.Add(16 * time.Minute)
	if err := r.Once(context.Background()); err == nil || !strings.Contains(err.Error(), "stopped itself: the plan refused two sessions in a row") {
		t.Errorf("the second: %v\n%s", err, out)
	}
}

// TestIdleNamesWhatWaitsForHim: "nothing to do" beside a question of his
// reads like a lane that is done.
func TestIdleNamesWhatWaitsForHim(t *testing.T) {
	t.Parallel()
	r, b, out, _ := looper(t, "DEMO-1", "DEMO-2", "DEMO-3", "DEMO-4")
	for id, state := range map[string]string{"DEMO-1": "blocked", "DEMO-2": "blocked", "DEMO-3": "blocked", "DEMO-4": "done"} {
		b.get(id).State = state
	}
	b.get("DEMO-2").LaneUntil = nil // not the lane's
	past := time.Now().Add(-time.Minute)
	b.get("DEMO-3").LaneUntil = &past // his ok ended while he was asked
	if err := r.Once(context.Background()); err != nil || !strings.Contains(out.String(), "nothing to do in demo-app until you answer DEMO-1, DEMO-3 (ultron item unblock ID --answer TEXT). Your ok on DEMO-3 ended: ultron lane approve DEMO-3\n") {
		t.Errorf("%v\n%s", err, out)
	}
	// Something else that waits does not hide the question: the lane's last line is what he reads.
	b.get("DEMO-4").State, b.get("DEMO-4").LaneUntil = "ready", &past
	if err := r.Once(context.Background()); err != nil || !strings.HasSuffix(out.String(),
		"DEMO-4 waits: no ok of his on DEMO-4. Others wait until you answer DEMO-1, DEMO-3 (ultron item unblock ID --answer TEXT). Your ok on DEMO-3 ended: ultron lane approve DEMO-3\n") {
		t.Errorf("beside an item that waits: %v\n%s", err, out)
	}
}

// TestThreeSessionsCutInTheirWorkStopTheLane: each review the API cuts is paid
// for and starts over, and no attempt or budget of the item counts it.
func TestThreeSessionsCutInTheirWorkStopTheLane(t *testing.T) {
	t.Parallel()
	r, b, out, play := looper(t, "DEMO-1")
	now := time.Now().Add(-50 * time.Minute)
	r.Now = func() time.Time { return now }
	if err := r.Once(context.Background()); err != nil || b.state("DEMO-1") != "review" {
		t.Fatalf("the writer: %v\n%s", err, out)
	}
	write(t, play, "review-do", `echo '{"type":"assistant","message":{"id":"m1","usage":{"input_tokens":900}}}'; echo '{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","unifiedWindows":{"five_hour":{"utilization":0.1},"seven_day":{"utilization":0.1}}}}'
`+apiFails)
	for i := range 2 {
		now = now.Add(6 * time.Minute)
		if err := r.Once(context.Background()); err != nil {
			t.Fatalf("review %d: %v\n%s", i, err, out)
		}
	}
	now = now.Add(6 * time.Minute)
	if err := r.Once(context.Background()); err != nil || sessions(t, r, dlane.RoleReviewer) != 2 || !strings.Contains(out.String(), "the API failed 2 sessions in a row: the next one is at") {
		t.Fatalf("six minutes after the second: %v\n%s", err, out)
	}
	now = now.Add(5 * time.Minute)
	if err := r.Once(context.Background()); err == nil || !strings.Contains(err.Error(), "stopped itself: the plan or the API ended three sessions") || sessions(t, r, dlane.RoleReviewer) != 3 {
		t.Errorf("the third: %v\n%s", err, out)
	}
	exit := func(e dlane.Exit, turns int) Entry {
		return Entry{At: now, Kind: EntryExit, Item: "DEMO-1", Role: dlane.RoleReviewer, Exit: e, Turns: turns}
	}
	cut, idle := exit(dlane.ExitUnavailable, 4), exit(dlane.ExitUnavailable, 0)
	for name, c := range map[string]struct {
		es   []Entry
		want int
	}{
		"with one that never began": {[]Entry{cut, idle, cut}, 2}, "a limit": {[]Entry{cut, exit(dlane.ExitLimit, 3)}, 2},
		"one that ended": {[]Entry{cut, exit(dlane.ExitDone, 9), cut}, 1}, "resumed": {[]Entry{cut, cut, {At: now, Kind: EntryResume}}, 0},
	} {
		if got := Fold(c.es, now).PaidFails; got != c.want {
			t.Errorf("%s: %d, want %d", name, got, c.want)
		}
	}
}

// TestALookBeforeTheSession: a clone and npm ci take minutes, and what let
// the session start may have changed meanwhile.
func TestALookBeforeTheSession(t *testing.T) {
	t.Parallel()
	past := time.Now().Add(-time.Second)
	for name, c := range map[string]struct {
		change func(it *api.ItemDetail, p *Plan)
		why    string
	}{
		"a halt":       {func(_ *api.ItemDetail, p *Plan) { p.Halt = true }, "waits: halted"},
		"a revoke":     {func(it *api.ItemDetail, _ *Plan) { it.LaneUntil = nil }, "no ok of his"},
		"an ok's end":  {func(it *api.ItemDetail, _ *Plan) { it.LaneUntil = &past }, "no ok of his"},
		"a reading":    {func(_ *api.ItemDetail, p *Plan) { p.Meter.FiveHour = 96 }, "5h at 96%"},
		"a lost state": {func(_ *api.ItemDetail, p *Plan) { p.Missing = "no state" }, "goes on at the next run"},
	} {
		r, b, out, _ := looper(t, "DEMO-1")
		commit(t, r.Repo.Path, "package-lock.json", "{}\n", "Lock")
		plan, plain := r.Plan(time.Now()), r.Fence
		r.Plan = func(time.Time) Plan { return plan }
		r.Fence = func(role, dir string, npmCI bool, argv ...string) []string {
			if npmCI {
				b.mu.Lock()
				defer b.mu.Unlock()
				c.change(b.get("DEMO-1"), &plan)
				return []string{"/bin/mkdir", "-p", "node_modules"}
			}
			return plain(role, dir, npmCI, argv...)
		}
		if err := r.Once(context.Background()); err != nil || sessions(t, r, dlane.RoleWriter) != 0 || b.state("DEMO-1") != "ready" || !strings.Contains(out.String(), c.why) {
			t.Errorf("%s: %v, %d sessions, %s\n%s", name, err, sessions(t, r, dlane.RoleWriter), b.state("DEMO-1"), out)
		}
	}

	r, b, out, _ := looper(t, "DEMO-1")
	if err := r.Once(context.Background()); err != nil || b.state("DEMO-1") != "review" {
		t.Fatalf("%v\n%s", err, out)
	}
	plan, looks := r.Plan(time.Now()), 0
	r.Plan = func(time.Time) Plan {
		looks++
		p := plan
		p.Halt = looks > 1
		return p
	}
	if err := r.Once(context.Background()); err != nil || sessions(t, r, dlane.RoleReviewer) != 0 || !strings.Contains(out.String(), "waits: halted") {
		t.Errorf("a review: %v\n%s", err, out)
	}
}

// TestAQuestionTheBrainRefusesIsStillAsked: an id in it is enough for the
// brain to take it for a secret. He is told where to read it.
func TestAQuestionTheBrainRefusesIsStillAsked(t *testing.T) {
	t.Parallel()
	r, b, out, play := looper(t, "DEMO-1")
	id := newID()
	write(t, play, "do-0", `out='{"status":"blocked","summary":"s","question":"keep `+id+`?"}'`)
	if err := r.Once(context.Background()); err != nil || b.said() != "block DEMO-1 needs_input "+unsaid || strings.Contains(out.String(), id) {
		t.Fatalf("%v: the board saw %q\n%s", err, b.said(), out)
	}
	if lines, err := Status("demo-app", r.Dir, time.Now()); err != nil || !strings.Contains(strings.Join(lines, "\n"), "last blocked: keep "+id+"?") {
		t.Errorf("the status: %q %v", lines, err)
	}
}
