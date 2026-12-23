package session

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/repository/sessionfile"
)

// stubBrain lists as live the main run of every session in live.
type stubBrain struct {
	mu    sync.Mutex
	live  map[string]bool
	err   error
	delay time.Duration
	calls int
	told  []api.Answer
}

func (b *stubBrain) answer(ctx context.Context) error {
	b.mu.Lock()
	b.calls++
	err, delay := b.err, b.delay
	b.mu.Unlock()
	select {
	case <-time.After(delay):
	case <-ctx.Done():
		return ctx.Err()
	}
	return err
}

func (b *stubBrain) LiveRuns(ctx context.Context, project, session string) ([]api.AgentRun, error) {
	if err := b.answer(ctx); err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []api.AgentRun
	for s, live := range b.live {
		if live && (session == "" || session == s) {
			out = append(out, api.AgentRun{ID: s, SessionID: s, Kind: "main", Status: "idle", Agent: "main", LastSeen: t0})
		}
	}
	return out, nil
}

func (b *stubBrain) Run(ctx context.Context, id string) (api.RunDetail, error) {
	return api.RunDetail{}, b.answer(ctx)
}

func (b *stubBrain) Answers(ctx context.Context, project string) ([]api.Answer, error) {
	return b.told, b.answer(ctx)
}

func (b *stubBrain) Limits(ctx context.Context) (api.Limits, error) {
	return api.Limits{}, b.answer(ctx)
}

func (b *stubBrain) set(session string, live bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.live[session] = live
}

func fixture(t *testing.T) (Service, *stubBrain, Project) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "STATE.md"), []byte(stateFile), 0o644); err != nil {
		t.Fatal(err)
	}
	b := &stubBrain{live: map[string]bool{}}
	return Service{Brain: b, Store: sessionfile.Store{Home: t.TempDir()}, Now: func() time.Time { return t0 }, Timeout: 200 * time.Millisecond},
		b, Project{Slug: "Demo-App", Dir: dir, StateFile: "STATE.md", Production: production}
}

func start(s Service, p Project, session, source string) string {
	out, whole := s.SessionStart(context.Background(), Start{Project: p, Session: session, Source: source, Mode: "auto"})
	if whole != strings.HasPrefix(out, "ULTRON BRIEF gen ") {
		return "whole=" + map[bool]string{true: "true", false: "false"}[whole] + " disagrees with: " + out
	}
	return out
}

func wantBrief(t *testing.T, step, out, gen, session string) {
	t.Helper()
	if !strings.HasPrefix(out, "ULTRON BRIEF gen "+gen+" · ") || !strings.Contains(out, " · session "+session+" · ") ||
		!strings.Contains(out, "Start here: X-8:") {
		t.Fatalf("%s: want brief gen %s for session %s, got:\n%s", step, gen, session, out)
	}
}

// One session per project holds the role. Each "nothing" below sits next
// to a brief given under the same fixture, so the silence is a decision.
func TestSessionStartGivesTheBriefToOneSession(t *testing.T) {
	s, brain, p := fixture(t)

	wantBrief(t, "first session", start(s, p, "sess-A", "startup"), "1", "sess-A")
	brain.set("sess-A", true)

	if out := start(s, p, "sess-B", "startup"); out != "" {
		t.Fatalf("a second main session got:\n%s", out)
	}
	if st, _ := s.Store.Load(p.Slug); st.Holder != "sess-A" || st.Gen != 1 {
		t.Fatalf("the refused session changed the record: %+v", st)
	}
	wantBrief(t, "holder compacts", start(s, p, "sess-A", "compact"), "2", "sess-A")
	wantBrief(t, "holder resumes", start(s, p, "sess-A", "resume"), "3", "sess-A")

	for _, src := range []string{"fork", "", "weird"} {
		if out := start(s, p, "sess-A", src); out != "" {
			t.Errorf("source %q got:\n%s", src, out)
		}
	}
	if out, _ := s.SessionStart(context.Background(), Start{Project: p, Source: "startup"}); out != "" {
		t.Errorf("a start with no session id got:\n%s", out)
	}

	// /clear: the old id ends on this host while the brain still lists it.
	s.SessionEnd(p, "sess-A")
	wantBrief(t, "after /clear", start(s, p, "sess-C", "clear"), "4", "sess-C")
	brain.set("sess-C", true)
	if out := start(s, p, "sess-B", "compact"); out != "" {
		t.Fatalf("the second session got the brief after the holder changed:\n%s", out)
	}

	// The old holder comes back (resume) while the new one is live: nothing.
	if out := start(s, p, "sess-A", "resume"); out != "" {
		t.Fatalf("a resumed former holder got:\n%s", out)
	}

	// The holder dies without a SessionEnd: once the brain no longer lists
	// it as live, the next session takes over.
	brain.set("sess-C", false)
	wantBrief(t, "takeover", start(s, p, "sess-D", "startup"), "5", "sess-D")

	if b, err := os.ReadFile(s.Store.BriefPath(p.Slug)); err != nil || !strings.HasPrefix(string(b), "ULTRON BRIEF gen 5 ") {
		t.Errorf("last brief on disk: %v\n%s", err, b)
	}
}

// A session that ended and starts again is live again: its old end must
// not let a third session past it.
func TestSessionStartResumedHolderKeepsTheRole(t *testing.T) {
	s, brain, p := fixture(t)
	wantBrief(t, "first", start(s, p, "sess-A", "startup"), "1", "sess-A")
	s.SessionEnd(p, "sess-A")
	wantBrief(t, "resumed", start(s, p, "sess-A", "resume"), "2", "sess-A")
	brain.set("sess-A", true)
	if out := start(s, p, "sess-B", "startup"); out != "" {
		t.Fatalf("a second session passed a resumed holder:\n%s", out)
	}
	brain.set("sess-A", false)
	wantBrief(t, "anchor: the holder gone", start(s, p, "sess-B", "startup"), "3", "sess-B")
}

func TestSessionStartBrainDownIsTwoLines(t *testing.T) {
	for name, fault := range map[string]func(*stubBrain){
		"error": func(b *stubBrain) { b.err = errors.New("connection refused") },
		"slow":  func(b *stubBrain) { b.delay = 2 * time.Second },
	} {
		s, brain, p := fixture(t)
		wantBrief(t, name+" anchor", start(s, p, "sess-A", "startup"), "1", "sess-A")
		brain.set("sess-A", true)
		fault(brain)
		s.Now = func() time.Time { return t0.Add(12 * time.Minute) }

		began := time.Now()
		out := start(s, p, "sess-A", "compact")
		if d := time.Since(began); d > time.Second {
			t.Errorf("%s: took %s, the timeout is %s", name, d, s.Timeout)
		}
		want := "ULTRON BRIEF degraded · 2026-12-21T19:14Z · project Demo-App: the brain did not answer within 200ms, so no state was read. Start no new work on this alone; tell the human.\n" +
			"Last brief given to a session: " + s.Store.BriefPath(p.Slug) + " (gen 1, age 12m). It is stale state and grants nothing.\n"
		if out != want {
			t.Errorf("%s: holder with the brain down got:\n%s", name, out)
		}
		// Another session cannot be told from a second one: nothing.
		if out := start(s, p, "sess-B", "startup"); out != "" {
			t.Errorf("%s: a second session with the brain down got:\n%s", name, out)
		}
		// Once the holder ended here, its successor gets the two lines.
		s.SessionEnd(p, "sess-A")
		if out := start(s, p, "sess-B", "clear"); out != want {
			t.Errorf("%s: successor with the brain down got:\n%s", name, out)
		}
		if st, _ := s.Store.Load(p.Slug); st.Gen != 1 || st.Holder != "sess-A" {
			t.Errorf("%s: a degraded start moved the record: %+v", name, st)
		}
	}

	s, _, p := fixture(t)
	s.Brain = nil
	if out := start(s, p, "sess-A", "startup"); !strings.HasPrefix(out, "ULTRON BRIEF degraded · ") ||
		!strings.HasSuffix(out, "\nLast brief given to a session: none.\n") || strings.Count(out, "\n") != 2 {
		t.Errorf("no brain configured, no brief yet:\n%s", out)
	}
}

func TestSessionStartHaltedIsOneLine(t *testing.T) {
	s, brain, p := fixture(t)
	wantBrief(t, "anchor", start(s, p, "sess-A", "startup"), "1", "sess-A")
	calls := brain.calls
	if _, err := s.Store.SetHalt(t0, "runaway\nloop"); err != nil {
		t.Fatal(err)
	}
	want := "ULTRON HALTED 2026-12-21T19:02:00Z (runaway): lifecycle automation is off. Start no work and spawn nothing; tell the human.\n"
	for _, sess := range []string{"sess-A", "sess-B"} {
		if out := start(s, p, sess, "clear"); out != want {
			t.Errorf("%s halted:\n%s", sess, out)
		}
	}
	if brain.calls != calls {
		t.Errorf("a halted start asked the brain %d times", brain.calls-calls)
	}
	if st, _ := s.Store.Load(p.Slug); st.Gen != 1 {
		t.Errorf("a halted start moved the record: %+v", st)
	}
	if out, err := s.Brief(context.Background(), p, ""); err != nil || out != want {
		t.Errorf("preview halted: %v\n%s", err, out)
	}
	if was, err := s.Store.ClearHalt(); !was || err != nil {
		t.Fatal(was, err)
	}
	wantBrief(t, "cleared", start(s, p, "sess-A", "clear"), "2", "sess-A")
}

// The record is what keeps the next start exclusive: when it cannot be
// written, no brief goes out.
func TestSessionStartWithoutARecordGivesNothing(t *testing.T) {
	s, _, p := fixture(t)
	wantBrief(t, "anchor", start(s, p, "sess-A", "startup"), "1", "sess-A")
	dir := filepath.Dir(s.Store.BriefPath(p.Slug))
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	// N4: and the session is told so, in one line that carries no state.
	want := "ULTRON BRIEF unavailable · 2026-12-21T19:02Z · project Demo-App: the session record " + s.Store.RecordPath(p.Slug) +
		" could not be updated, so this host cannot tell which session holds the orchestrator role. Start no new work on this alone; tell the human.\n"
	if out := start(s, p, "sess-A", "compact"); out != want {
		t.Errorf("a brief went out with no record, or nothing at all:\n%s", out)
	}
	if st, err := s.Store.Load(p.Slug); err != nil || st.Gen != 1 {
		t.Errorf("the record moved: %+v, %v", st, err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	wantBrief(t, "once it can be written", start(s, p, "sess-A", "compact"), "2", "sess-A")
}

// The state file is opened inside the project folder: a symlink that
// leaves it is not followed, and the brief says the file was not read.
func TestStateFileStaysInsideTheProject(t *testing.T) {
	s, _, p := fixture(t)
	outside := filepath.Join(t.TempDir(), "outside.md")
	if err := os.WriteFile(outside, []byte("## Next\n- OUTSIDE-LINE\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(p.Dir, "link.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("STATE.md", filepath.Join(p.Dir, "inside.md")); err != nil {
		t.Fatal(err)
	}
	p.StateFile = "inside.md"
	wantBrief(t, "anchor: a symlink that stays inside is read", start(s, p, "sess-A", "startup"), "1", "sess-A")

	for _, f := range []string{"link.md", "missing.md", "."} {
		p.StateFile = f
		out := start(s, p, "sess-A", "compact")
		if strings.Contains(out, "OUTSIDE-LINE") || !strings.Contains(out, "Next [file, unconfirmed]\n(state file not read: ") ||
			!strings.Contains(out, "Start here: the state file lists no Next item.") || strings.Contains(out, outside) {
			t.Errorf("state file %q:\n%s", f, out)
		}
	}
}

// n1: a FIFO in place of the state file must not hang the hook.
func TestStateFileThatIsAFIFODoesNotBlock(t *testing.T) {
	s, _, p := fixture(t)
	wantBrief(t, "anchor", start(s, p, "sess-A", "startup"), "1", "sess-A")
	if err := syscall.Mkfifo(filepath.Join(p.Dir, "fifo.md"), 0o600); err != nil {
		t.Skip("no mkfifo here:", err)
	}
	p.StateFile = "fifo.md"
	done := make(chan string, 1)
	go func() { done <- start(s, p, "sess-A", "compact") }()
	select {
	case out := <-done:
		if !strings.Contains(out, "Next [file, unconfirmed]\n(state file not read: not a regular file)\n") {
			t.Errorf("a FIFO state file:\n%s", out)
		}
	case <-time.After(time.Second):
		// Unblock the reader so the test binary can exit.
		if w, err := os.OpenFile(filepath.Join(p.Dir, "fifo.md"), os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			w.Close()
		}
		t.Fatal("reading a FIFO state file blocked for 1 s")
	}
}

// L5: a state file over the cap is not read at all, and the brief says so;
// cut at the cap it would lose Next without a word.
func TestStateFileOverTheCapIsNotRead(t *testing.T) {
	s, _, p := fixture(t)
	filler := "## Detail\n" + strings.Repeat("- filler line that is never lifted\n", maxStateFile/35)
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(p.Dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fits := "## Next\n- X-8: first\n" + filler
	write("fits.md", fits[:maxStateFile])
	p.StateFile = "fits.md"
	wantBrief(t, "anchor: exactly the cap is read", start(s, p, "sess-A", "startup"), "1", "sess-A")

	write("big.md", filler+"\n## Next\n- X-8: PAST-THE-CAP\n")
	p.StateFile = "big.md"
	out := start(s, p, "sess-A", "compact")
	if !strings.Contains(out, "Next [file, unconfirmed]\n(state file not read: larger than 256 KiB)\n") ||
		!strings.Contains(out, "Start here: the state file lists no Next item.") || strings.Contains(out, "filler") {
		t.Errorf("a state file over the cap:\n%s", out)
	}
}

// L3: a main session started in a worktree or a subfolder never takes the
// role, not even when the holder has ended. The halt line still reaches it.
func TestSessionStartOutsideTheRootNeverTakesTheRole(t *testing.T) {
	s, _, p := fixture(t)
	wantBrief(t, "anchor", start(s, p, "sess-A", "startup"), "1", "sess-A")
	s.SessionEnd(p, "sess-A")
	sub := Start{Project: p, Session: "sess-W", Source: "startup", Mode: "auto", Rel: ".worktrees/demo-api/X-7"}
	if out, whole := s.SessionStart(context.Background(), sub); out != "" || whole {
		t.Errorf("a worktree session took the role:\n%s", out)
	}
	if st, _ := s.Store.Load(p.Slug); st.Holder != "sess-A" || st.Gen != 1 {
		t.Errorf("record moved: %+v", st)
	}
	wantBrief(t, "the same start at the root", start(s, p, "sess-W", "startup"), "2", "sess-W")

	if _, err := s.Store.SetHalt(t0, "runaway loop"); err != nil {
		t.Fatal(err)
	}
	if out, _ := s.SessionStart(context.Background(), sub); !strings.HasPrefix(out, "ULTRON HALTED ") {
		t.Errorf("a worktree session must still be told of the halt:\n%s", out)
	}
}

// L4: a record nobody can read must not silence every start for good. The
// session is told in one line that carries no state and starts no work.
func TestSessionStartWithAnUnreadableRecordSaysSo(t *testing.T) {
	s, _, p := fixture(t)
	wantBrief(t, "anchor", start(s, p, "sess-A", "startup"), "1", "sess-A")
	rec := s.Store.RecordPath(p.Slug)
	good, err := os.ReadFile(rec)
	if err != nil {
		t.Fatal(err)
	}
	want := "ULTRON BRIEF unavailable · 2026-12-21T19:02Z · project Demo-App: the session record " + rec +
		" is unreadable, so this host cannot tell which session holds the orchestrator role. Start no new work on this alone; tell the human.\n"
	damage := map[string]func(){
		"garbage":   func() { _ = os.WriteFile(rec, []byte("{not json"), 0o600) },
		"too large": func() { _ = os.WriteFile(rec, []byte(strings.Repeat(" ", 64<<10)+string(good)), 0o600) },
		"a symlink": func() {
			other := filepath.Join(t.TempDir(), "other.json")
			_ = os.WriteFile(other, good, 0o600)
			_ = os.Remove(rec)
			_ = os.Symlink(other, rec)
		},
	}
	for name, do := range damage {
		do()
		for _, session := range []string{"sess-A", "sess-B"} {
			if out := start(s, p, session, "startup"); out != want {
				t.Errorf("%s, %s:\n%s", name, session, out)
			}
		}
	}
	if err := os.Remove(rec); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rec, good, 0o600); err != nil {
		t.Fatal(err)
	}
	wantBrief(t, "repaired", start(s, p, "sess-A", "compact"), "2", "sess-A")
}

// N4: the session that should get the brief is told when a kept lock stops
// the record from changing (a failed write: see
// TestSessionStartWithoutARecordGivesNothing). Only losing the role to
// another start is silent.
func TestSessionStartUnderAKeptLockSaysSo(t *testing.T) {
	s, _, p := fixture(t)
	wantBrief(t, "anchor", start(s, p, "sess-A", "startup"), "1", "sess-A")
	s.SessionEnd(p, "sess-A")
	rec := s.Store.RecordPath(p.Slug)
	want := "ULTRON BRIEF unavailable · 2026-12-21T19:02Z · project Demo-App: the session record " + rec +
		" is locked by another process, so this host cannot tell which session holds the orchestrator role. Start no new work on this alone; tell the human.\n"

	keep, err := os.Open(strings.TrimSuffix(rec, ".json") + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	defer keep.Close()
	if err := syscall.Flock(int(keep.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	if out := start(s, p, "sess-B", "clear"); out != want {
		t.Errorf("a kept lock:\n%s", out)
	}
	if st, err := s.Store.Load(p.Slug); err != nil || st.Holder != "sess-A" || st.Gen != 1 {
		t.Errorf("the record moved: %+v, %v", st, err)
	}
	if err := syscall.Flock(int(keep.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	wantBrief(t, "once the lock is free", start(s, p, "sess-B", "clear"), "2", "sess-B")
}

// holdBrain answers Limits only once released, so a start can be held
// inside its brain read.
type holdBrain struct {
	Brain
	entered, release chan struct{}
}

func (h holdBrain) Limits(ctx context.Context) (api.Limits, error) {
	h.entered <- struct{}{}
	<-h.release
	return h.Brain.Limits(ctx)
}

func held(s Service) (Service, holdBrain) {
	h := holdBrain{s.Brain, make(chan struct{}, 1), make(chan struct{})}
	s.Brain, s.Timeout = h, 5*time.Second
	return s, h
}

// L2: the brain read of a start takes up to a second and holds no lock.
// Two starts in that window must not both get the brief.
func TestSessionStartRaceGivesOneBrief(t *testing.T) {
	s, _, p := fixture(t)
	slow, h := held(s)
	first := make(chan string, 1)
	go func() { first <- start(slow, p, "sess-A", "startup") }()
	<-h.entered
	wantBrief(t, "the start that finishes first", start(s, p, "sess-B", "startup"), "1", "sess-B")
	close(h.release)
	if out := <-first; out != "" {
		t.Errorf("the start that was held got a brief too:\n%s", out)
	}
	if st, _ := s.Store.Load(p.Slug); st.Holder != "sess-B" || st.Gen != 1 {
		t.Errorf("record: %+v", st)
	}
}

// n5: the end of the very session that is starting, recorded while the
// start reads the brain, is not erased by the start: the session is gone,
// so it gets no brief and the next one is its successor. A resume, whose
// end was recorded before the start, still takes the role.
func TestSessionStartKeepsItsOwnEnd(t *testing.T) {
	s, _, p := fixture(t)
	wantBrief(t, "anchor", start(s, p, "sess-A", "startup"), "1", "sess-A")
	slow, h := held(s)
	again := make(chan string, 1)
	go func() { again <- start(slow, p, "sess-A", "compact") }()
	<-h.entered
	s.SessionEnd(p, "sess-A")
	close(h.release)
	if out := <-again; out != "" {
		t.Errorf("a session that ended during its start got a brief:\n%s", out)
	}
	if st, _ := s.Store.Load(p.Slug); !st.HasEnded("sess-A") || st.Gen != 1 {
		t.Errorf("the start erased its own end: %+v", st)
	}
	wantBrief(t, "the successor", start(s, p, "sess-B", "clear"), "2", "sess-B")
	wantBrief(t, "a resume of the ended session", start(s, p, "sess-A", "resume"), "3", "sess-A")
}

// L2: a SessionEnd recorded while a start reads the brain is not lost.
func TestSessionEndDuringAStartIsKept(t *testing.T) {
	s, _, p := fixture(t)
	wantBrief(t, "anchor", start(s, p, "sess-A", "startup"), "1", "sess-A")
	s.SessionEnd(p, "sess-A")
	slow, h := held(s)
	next := make(chan string, 1)
	go func() { next <- start(slow, p, "sess-B", "clear") }()
	<-h.entered
	s.SessionEnd(p, "sess-Z")
	close(h.release)
	wantBrief(t, "the held start", <-next, "2", "sess-B")
	if st, _ := s.Store.Load(p.Slug); !st.HasEnded("sess-Z") || !st.HasEnded("sess-A") || st.Holder != "sess-B" {
		t.Errorf("the end recorded during the start was lost: %+v", st)
	}
}
