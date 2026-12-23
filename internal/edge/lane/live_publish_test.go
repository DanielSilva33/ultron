package lane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	dlane "github.com/DanielSilva33/ultron/internal/domain/lane"
)

// lands makes a commit on main that is owed.
func lands(t *testing.T, r Runner, name string) string {
	t.Helper()
	sha := commit(t, r.Repo.Path, name, name+"\n", "Add "+name)
	owe(t, r.Publish, sha)
	return sha
}

// turn is what a pass of the executor does before it reads the board.
func turn(r Runner) { r.publish(context.Background()); r.live(context.Background()) }

// TestLiveHoldsTheNextSend: after two red checks a landing is owed and stays,
// until his own send, whose pass opens the lane again.
func TestLiveHoldsTheNextSend(t *testing.T) {
	t.Parallel()
	r, s, _, out := watched(t, wantRequests)
	bare := r.Publish.Address
	first := lands(t, r, "b.txt")
	s.commit, s.health = first, 500
	turn(r)
	if l := stands(t, r); l.State != dlane.LiveFail || at(t, bare) != first {
		t.Fatalf("%+v", l)
	}
	second := lands(t, r, "c.txt")
	turn(r)
	if got := at(t, bare); got != first || !strings.Contains(out.String(), "DEMO-1 landed and is not published: "+first[:12]+" is there, and its check was red twice") {
		t.Errorf("the address has %.12s, said %s", got, out)
	}
	if err := r.journal().Append(Entry{At: r.Now(), Kind: EntrySendFailed, Head: second, Why: "x"}); err != nil { // else there is no next try
		t.Fatal(err)
	}
	if next := r.Publish.next(); !next.IsZero() {
		t.Errorf("the Mac is kept awake for %s", next)
	}
	if work, err := Work(r.Dir, nil, true, r.Now()); work != "" || err != nil {
		t.Errorf("a held send is work: %q, %v", work, err)
	}
	if line, err := PublishStatus("demo-app", r.Dir, true); err != nil || strings.Contains(line, "its first try comes") || !strings.Contains(line, "it is held") {
		t.Errorf("the status is %q, %v", line, err)
	}
	// He took the block out: the executor sends, and one that is dead is missed.
	if work, err := Work(r.Dir, nil, false, r.Now()); work != "the send of DEMO-1" || err != nil {
		t.Errorf("with no block the send is no work: %q, %v", work, err)
	}
	if line, err := PublishStatus("demo-app", r.Dir, false); err != nil || strings.Contains(line, "it is held") {
		t.Errorf("with no block the status is %q, %v", line, err)
	}
	s.set(func() { s.commit, s.health = second, 200 })
	if said, err := r.Publish.ByHand(context.Background()); err != nil || at(t, bare) != second {
		t.Fatalf("%q, %v", said, err)
	}
	if l := stands(t, r); l.Head != second || l.State != dlane.LiveArriving {
		t.Errorf("%+v", l)
	}
	turn(r)
	third := lands(t, r, "d.txt")
	s.set(func() { s.commit = third })
	if turn(r); at(t, bare) != third || stands(t, r).State != dlane.LivePass {
		t.Errorf("the address has %.12s after a pass, want %.12s", at(t, bare), third)
	}
}

// TestLiveWaitsForTheTip: main of the address had more than was owed, so the
// site will never say the owed commit.
func TestLiveWaitsForTheTip(t *testing.T) {
	t.Parallel()
	r, s, _, _ := watched(t, wantRequests)
	owed := lands(t, r, "b.txt")
	tip := commit(t, r.Repo.Path, "c.txt", "c\n", "His own, after it")
	sh(t, r.Repo.Path, "push", "-q", r.Publish.Address, "main")
	s.commit = tip
	turn(r)
	if l := stands(t, r); l.Head != tip || l.State != dlane.LivePass {
		t.Errorf("%.12s is awaited, %s; %.12s was owed, the address is at %.12s", l.Head, l.State, owed, tip)
	}
}

// TestLiveAnOlderSendIsOvertaken, also when no executor waits for it.
func TestLiveAnOlderSendIsOvertaken(t *testing.T) {
	t.Parallel()
	r, _, _, _ := watched(t, wantRequests)
	first := lands(t, r, "b.txt")
	r.publish(context.Background())
	second := lands(t, r, "c.txt")
	if due, err := r.Publish.due(); due || err != nil {
		t.Errorf("sent beside one on its way: %v, %v", due, err)
	}
	if _, err := r.Publish.ByHand(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := states(t, r); got != first[:4]+":overtaken" {
		t.Errorf("the journal has %q", got)
	}
	if l := stands(t, r); l.Head != second || l.State != dlane.LiveArriving {
		t.Errorf("%+v", l)
	}
}

// TestLiveBlockThatIsNoGood holds the executor's sends and says so. His own
// goes, and is looked at once the block is mended.
func TestLiveBlockThatIsNoGood(t *testing.T) {
	t.Parallel()
	r, s, _, out := watched(t, wantRequests)
	was, v := at(t, r.Publish.Address), r.Publish.Live
	r.Publish.Live, r.Publish.LiveErr = nil, errors.New("lane.json: projects.demo-app.live: want exactly one of smoke and requests")
	head := lands(t, r, "b.txt")
	if turn(r); at(t, r.Publish.Address) != was || !strings.Contains(out.String(), "want exactly one of smoke and requests") || !r.Publish.next().IsZero() {
		t.Errorf("sent with no check, or not said: %s", out)
	}
	if _, err := r.Publish.ByHand(context.Background()); err != nil || at(t, r.Publish.Address) != head {
		t.Fatal(err)
	}
	r.Publish.Live, r.Publish.LiveErr = v, nil
	s.commit = head
	if turn(r); stands(t, r).State != dlane.LivePass {
		t.Errorf("%+v", stands(t, r))
	}
}

// TestNoLiveBlockChangesNothing: neither the journal's bytes nor the sends.
func TestNoLiveBlockChangesNothing(t *testing.T) {
	t.Parallel()
	r, s, _, _ := watched(t, wantRequests)
	r.Publish.Live = nil
	first := lands(t, r, "b.txt")
	turn(r)
	second := lands(t, r, "c.txt")
	if turn(r); at(t, r.Publish.Address) != second || len(s.asked) != 0 {
		t.Errorf("the address has %.12s, the site was asked %v", at(t, r.Publish.Address), s.asked)
	}
	b, err := os.ReadFile(JournalPath(r.Dir))
	if err != nil {
		t.Fatal(err)
	}
	var want string
	for _, sha := range []string{first, second} {
		stamp, _ := json.Marshal(r.Now())
		want += `{"at":` + string(stamp) + `,"kind":"owed","head":"` + sha + `","why":"DEMO-1"}` + "\n" + `{"at":` + string(stamp) + `,"kind":"sent","head":"` + sha + `"}` + "\n"
	}
	if string(b) != want {
		t.Errorf("the journal is\n%swant\n%s", b, want)
	}
}

// TestLoopLooksAfterASend: the executor's own loop takes a landing to its
// verdict before the next item starts.
func TestLoopLooksAfterASend(t *testing.T) {
	t.Parallel()
	r, b, out, _ := looper(t, "DEMO-1", "DEMO-2")
	w, s, _, _ := watched(t, wantRequests)
	w.Publish.Repo, w.Publish.Dir, w.Publish.Address, w.Publish.Now = r.Repo, r.Dir, public(t, r.Repo), r.Now
	w.Publish.Live.Sleep = func(context.Context, time.Duration) {}
	r.Publish = w.Publish
	r.Land = func(ctx context.Context, id, sha, by string, seen int64) error {
		m, err := r.Repo.Merge(ctx, id, sha)
		if err == nil && !m.Done {
			err = r.Repo.Advance(ctx, m)
		}
		if err == nil {
			err = Owe(ctx, r.Repo, r.Dir, id, sha, m, r.Now())
		}
		if err != nil {
			return err
		}
		s.set(func() { s.commit = sh(t, r.Repo.Path, "rev-parse", "main") })
		return b.land(ctx, id, sha, by, seen)
	}
	loop(t, r, func() bool { return strings.Count(out.String(), "is live, its check is green") == 2 })
	var ks []string
	for _, e := range entries(t, r) {
		if e.Kind == EntrySent || e.Kind == EntryStart && e.Role == dlane.RoleWriter || e.Kind == EntryLive && e.Exit == dlane.LivePass {
			ks = append(ks, e.Kind)
		}
	}
	if got := strings.Join(ks, " "); got != "start sent live start sent live" {
		t.Errorf("the order was %q", got)
	}
}

// TestLookAgain by hand: with no executor it looks itself, and beside one it
// leaves the look to it, so there is never a second one.
func TestLookAgain(t *testing.T) {
	t.Parallel()
	r, s, _, _ := watched(t, wantRequests)
	head := lands(t, r, "b.txt")
	s.commit, s.health = head, 500
	turn(r)
	if said, err := r.LookAgain(context.Background(), false); err == nil || !strings.Contains(err.Error(), "red twice") {
		t.Errorf("%q, %v", said, err)
	}
	s.set(func() { s.health = 200 })

	lock, err := os.OpenFile(LockPath(r.Dir), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	asked := len(s.asked)
	for _, want := range []string{"the executor looks at " + head[:12] + " at its next step", "the executor has it in hand: " + head[:12] + " is awaited"} {
		if said, err := r.LookAgain(context.Background(), false); err != nil || !strings.Contains(said, want) {
			t.Errorf("beside an executor: %q, %v; want %q", said, err, want)
		}
	}
	if len(s.asked) != asked {
		t.Error("it looked beside the executor")
	}
	if turn(r); stands(t, r).State != dlane.LivePass {
		t.Errorf("the executor did not take it: %+v", stands(t, r))
	}
	lock.Close()

	if said, err := r.LookAgain(context.Background(), false); err != nil || !strings.Contains(said, head[:12]+" is live, its check is green") {
		t.Errorf("%q, %v", said, err)
	}
}

// TestLookAgainOnAnOlderJournal: a send from before the block is looked at
// only when he asks.
func TestLookAgainOnAnOlderJournal(t *testing.T) {
	t.Parallel()
	r, s, _, _ := watched(t, wantRequests)
	v := r.Publish.Live
	r.Publish.Live = nil
	s.commit = lands(t, r, "b.txt")
	turn(r)
	r.Publish.Live = v
	if turn(r); len(s.asked) != 0 || stands(t, r).Holds() {
		t.Errorf("asked %v, %+v", s.asked, stands(t, r))
	}
	if said, err := r.LookAgain(context.Background(), false); err != nil || stands(t, r).State != dlane.LivePass {
		t.Errorf("%q, %v", said, err)
	}
}

// TestLiveANewerSendEndsTheWait: the hour before the next try of a check is
// not the newer send's.
func TestLiveANewerSendEndsTheWait(t *testing.T) {
	r, s, tick, _ := watched(t, `"smoke":["node","smoke.mjs"]`)
	r.Fence = func(string, string, bool, ...string) []string { return []string{"/bin/sh", "-c", "exit 125"} }
	first := commit(t, r.Repo.Path, "b.txt", "b\n", "Add b")
	second := commit(t, r.Repo.Path, "c.txt", "c\n", "Add c")
	s.commit = first
	began, seen := r.Now(), time.Duration(0)
	*tick = func(d time.Duration) {
		if d > time.Minute {
			t.Errorf("a wait of %s in one go: a newer send stands behind it", d)
		}
		switch l := stands(t, r); {
		case l.Head == first && l.NotRuns == 4:
			line, err := LiveStatus(r.Dir, r.Project)
			if want := first[:12] + " was there, and its check could not run 4 times"; err != nil || !strings.Contains(line, want) {
				t.Errorf("the status is %q, %v; want %q", line, err, want)
			}
			s.set(func() { s.commit = second })
			sent(t, r, second)
			began = r.Now()
			r.Publish.Live.Want.Smoke, r.Publish.Live.Want.Requests = nil, nil
		case l.Head == second && l.Answered > 0 && seen == 0:
			seen = r.Now().Sub(began)
		}
	}
	sent(t, r, first)
	r.live(context.Background())
	if l := stands(t, r); l.Head != second || l.State != dlane.LivePass || seen > time.Minute {
		t.Errorf("%+v, first looked at %s after it was sent", l, seen)
	}
}

// TestLookAgainAtWhatHePushed: he sent a later commit by himself, so the site
// will never say the one that is awaited.
func TestLookAgainAtWhatHePushed(t *testing.T) {
	r, s, _, _ := watched(t, wantRequests)
	first := lands(t, r, "b.txt")
	r.publish(context.Background())
	his := commit(t, r.Repo.Path, "c.txt", "c\n", "His own, after it")
	sh(t, r.Repo.Path, "push", "-q", r.Publish.Address, "main")
	s.commit = his
	lock, err := os.OpenFile(LockPath(r.Dir), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	if said, err := r.LookAgain(context.Background(), false); err != nil || !strings.Contains(said, "the executor looks at "+his[:12]) || stands(t, r).Head != his {
		t.Errorf("beside an executor that awaits %.12s: %q, %v", first, said, err)
	}
	lock.Close()
	if said, err := r.LookAgain(context.Background(), false); err != nil || !strings.Contains(said, his[:12]+" is live") {
		t.Errorf("%q, %v", said, err)
	}
	if es := entries(t, r); es[len(es)-1].Head != his || !slices.ContainsFunc(es, func(e Entry) bool { return e.Kind == EntryLive && e.Head == his && e.Tip == first }) {
		t.Error("the journal does not say that his push holds the send")
	}
	// What the executor kept of the old one on its way out changes nothing.
	if err := r.journal().Append(liveEntry(dlane.Live{Head: first, State: dlane.LiveArriving, First: r.Now(), Used: time.Minute}, r.Now())); err != nil {
		t.Fatal(err)
	}
	if l := stands(t, r); l.Head != his || l.State != dlane.LivePass {
		t.Errorf("%+v", l)
	}

	// With the address out of reach, or at what main does not hold, it is the
	// one it knows.
	was := r.Publish.Address
	r.Publish.Address = filepath.Join(t.TempDir(), "gone")
	if said, err := r.LookAgain(context.Background(), false); err != nil || stands(t, r).Head != his {
		t.Errorf("no address: %q, %v", said, err)
	}
	r.Publish.Address = was
	sh(t, r.Repo.Path, "push", "-q", "-f", was, sh(t, r.Repo.Path, "commit-tree", "-m", "Not in main", his+"^{tree}")+":refs/heads/main")
	if said, err := r.LookAgain(context.Background(), false); err != nil || stands(t, r).Head != his {
		t.Errorf("a stranger's: %q, %v", said, err)
	}
}

// TestLookAgainWhileOneIsSent: the address is asked for seconds, and the
// executor sends meanwhile. The look is then at what was sent last.
func TestLookAgainWhileOneIsSent(t *testing.T) {
	t.Parallel()
	r, s, _, _ := watched(t, wantRequests)
	first := lands(t, r, "b.txt")
	r.publish(context.Background())
	second := commit(t, r.Repo.Path, "c.txt", "c\n", "Add c")
	s.commit = second
	helper, asked := r.Publish.Helper, 0
	r.Publish.Helper = func() (string, error) { // called for each git that asks the address
		if asked++; asked == 1 {
			sent(t, r, second)
		}
		if helper == nil {
			return "", nil
		}
		return helper()
	}
	said, err := r.LookAgain(context.Background(), false)
	if l := stands(t, r); err != nil || asked == 0 || l.Head != second || l.State != dlane.LivePass || strings.Contains(states(t, r), first[:4]) {
		t.Errorf("%q, %v, %d: %+v: %s", said, err, asked, l, states(t, r))
	}
}

// TestLookAgainAtOnce: a block stands for a look by hand too, which says until
// when. Only he can set it aside, and the journal says that he did.
func TestLookAgainAtOnce(t *testing.T) {
	r, s, tick, out := watched(t, wantRequests)
	head := lands(t, r, "b.txt")
	r.publish(context.Background())
	s.commit, s.blocks = head, "/healthz"
	began := r.Now()
	relay := func(wait time.Duration) {
		t.Helper()
		line := fmt.Sprintf(`{"ts":%q,"host":"example.com","verdict":"allow","until":%q}`+"\n", began.UTC().Format(time.RFC3339Nano), began.Add(wait).UTC().Format(time.RFC3339Nano))
		if err := os.WriteFile(filepath.Join(r.Dir, "egress.jsonl"), []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	relay(3 * time.Hour)
	until := began.Add(3 * time.Hour).UTC().Format("01-02 15:04Z")
	// cut runs do until the first pause is over, which asks nothing.
	cut := func(do func(ctx context.Context)) {
		t.Helper()
		ctx, stop := context.WithCancel(context.Background())
		defer stop()
		asked := len(s.asked)
		*tick = func(time.Duration) { stop() }
		if do(ctx); len(s.asked) != asked {
			t.Errorf("asked %v under a block", s.asked[asked:])
		}
		*tick = nil
	}
	cut(func(ctx context.Context) { _, _ = r.LookAgain(ctx, false) })
	if says := out.String(); !strings.Contains(says, "is left alone until "+until+": ultron lane live "+r.Project+" --now looks at once") {
		t.Errorf("it waits and says %q", says)
	}

	lock, err := os.OpenFile(LockPath(r.Dir), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	if said, err := r.LookAgain(context.Background(), false); err != nil || !strings.Contains(said, "left alone until "+until) {
		t.Errorf("beside an executor: %q, %v", said, err)
	}
	s.blocks = ""
	// His word comes while the executor waits, which is stopped then with
	// something of its own to write down.
	relay(4 * time.Hour)
	ctx, stop := context.WithCancel(context.Background())
	*tick = func(time.Duration) {
		*tick = nil
		if said, err := r.LookAgain(context.Background(), true); err != nil || !strings.Contains(said, "the executor looks at "+head[:12]) {
			t.Errorf("beside an executor, at once: %q, %v", said, err)
		}
		stop()
	}
	r.live(ctx)
	lock.Close()
	if es := entries(t, r); es[len(es)-1].Why != askedNow || !stands(t, r).Until.IsZero() {
		t.Errorf("the journal ends with %+v", es[len(es)-1])
	}
	r.live(context.Background())
	if l := stands(t, r); l.State != dlane.LivePass || r.Now().Sub(began) > 10*time.Minute {
		t.Errorf("%+v after %s", l, r.Now().Sub(began))
	}
	// Nor does the old block come back for the next send.
	second := lands(t, r, "c.txt")
	r.publish(context.Background())
	s.commit = second
	r.live(context.Background())
	if l := stands(t, r); l.Head != second || l.State != dlane.LivePass || r.Now().Sub(began) > 20*time.Minute {
		t.Errorf("%+v after %s", l, r.Now().Sub(began))
	}

	// With no executor the command itself looks at once, and a block it meets
	// stands again.
	s.blocks = "/version.json"
	asked := len(s.asked)
	ctx, stop = context.WithCancel(context.Background())
	*tick = func(d time.Duration) {
		if d == waitStep {
			stop()
		}
	}
	_, _ = r.LookAgain(ctx, true)
	if l := stands(t, r); len(s.asked) != asked+1 || !l.Until.After(r.Now()) || l.Asked.IsZero() {
		t.Errorf("%d requests: %+v", len(s.asked)-asked, l)
	}
}

// TestLookAgainAtOnceUnderACheck: one that runs is no wait, and is not begun
// again.
func TestLookAgainAtOnceUnderACheck(t *testing.T) {
	r, _, _, _ := watched(t, wantRequests)
	head := lands(t, r, "b.txt")
	r.publish(context.Background())
	lock, err := os.OpenFile(LockPath(r.Dir), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	for state, again := range map[dlane.Exit]bool{dlane.LiveChecking: false, dlane.LiveRed: false, dlane.LiveArriving: true} {
		l := stands(t, r)
		l.Head, l.State, l.Reds = head, state, 1
		if err := r.journal().Append(liveEntry(l, r.Now())); err != nil {
			t.Fatal(err)
		}
		said, err := r.LookAgain(context.Background(), true)
		if err != nil || strings.Contains(said, "has it in hand") == again || (stands(t, r).Reds == 0) != again {
			t.Errorf("%s: %q, %v: %+v", state, said, err, stands(t, r))
		}
	}
}
