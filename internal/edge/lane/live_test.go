package lane

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	dlane "github.com/DanielSilva33/ultron/internal/domain/lane"
	"github.com/DanielSilva33/ultron/internal/edge/egress"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// site is example.com on this machine: no name is looked up and no packet
// leaves. down cuts it off; offline cuts the other host off too.
type site struct {
	mu            sync.Mutex
	commit        string // what /version.json says
	health        int
	blocks        string // the path the host answers in its place
	after         string // its retry-after; "" is an hour
	down, offline bool
	asked         []string
	on            func(path string) // before each answer
}

func (s *site) set(do func()) { s.mu.Lock(); defer s.mu.Unlock(); do() }

func (s *site) count(line string) (n int) {
	s.set(func() {
		for _, a := range s.asked {
			if a == line {
				n++
			}
		}
	})
	return n
}

func (s *site) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.on != nil {
		s.on(r.URL.Path)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, r.Method+" "+r.URL.Path)
	if r.URL.Path == s.blocks {
		w.Header().Set("X-Vercel-Mitigated", "challenge")
		w.Header().Set("Retry-After", or(s.after, "3600"))
		w.WriteHeader(http.StatusForbidden)
		return
	}
	switch r.URL.Path {
	case "/version.json":
		w.Header().Set("Age", "7")
		w.Header().Set("X-Vercel-Id", "gru1::evil text")
		fmt.Fprintf(w, `{"commit":%q}`, s.commit)
	case "/healthz":
		w.WriteHeader(s.health)
		fmt.Fprint(w, `{"status":"ok","n":3}`)
	case "/away":
		http.Redirect(w, r, "https://elsewhere.example.com/", http.StatusFound)
	case "/big":
		fmt.Fprintf(w, `{"commit":%q}%s`, s.commit, strings.Repeat(" ", lookMost)) // cut, it is JSON still
	}
}

const wantRequests = `"requests":[{"path":"/healthz","status":200,"fields":{"status":"ok","n":3}},{"method":"HEAD","path":"/","status":200}]`

// watched is a project whose site is s, on a clock that only pauses move.
func watched(t *testing.T, check string) (r Runner, s *site, tick *func(time.Duration), out *lockedOut) {
	t.Helper()
	p, _, clock := publisher(t)
	s, out = &site{health: 200}, &lockedOut{}
	srv := httptest.NewTLSServer(s)
	t.Cleanup(srv.Close)
	var want config.LaneLive
	if err := json.Unmarshal([]byte(`{"url":"https://example.com/","commit":{"path":"/version.json","field":"commit"},"arrive_minutes":15,`+check+`}`), &want); err != nil {
		t.Fatal(err)
	}
	for i := range want.Requests {
		want.Requests[i].Method = or(want.Requests[i].Method, "GET")
	}
	tick = new(func(time.Duration))
	p.Live = NewVerifier(want)
	p.Live.Site.Roots = srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	p.Live.Site.Resolve = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	}
	p.Live.Site.Dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var down bool
		if s.set(func() { down = s.down || s.offline }); down {
			return nil, fmt.Errorf("no way to the site")
		}
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
	p.Live.Online = func(context.Context) (up bool) { s.set(func() { up = !s.offline }); return up }
	p.Live.Sleep = func(_ context.Context, d time.Duration) {
		*clock = clock.Add(d)
		if *tick != nil {
			(*tick)(d)
		}
	}
	for _, d := range []string{"work", "log"} {
		if err := os.MkdirAll(filepath.Join(p.Dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return Runner{Project: p.Project, Dir: p.Dir, Repo: p.Repo, Publish: p, Now: p.Now, Out: out, said: map[string]time.Time{},
		Env: []string{"PATH=/usr/bin:/bin"}, Fence: func(_, _ string, _ bool, argv ...string) []string { return argv }}, s, tick, out
}

func sent(t *testing.T, r Runner, tip string) {
	t.Helper()
	if err := r.journal().Append(Entry{At: r.Now(), Kind: EntrySent, Head: tip, Tip: tip}); err != nil {
		t.Fatal(err)
	}
}

// states are the journal's live lines: the first 4 digits and the state.
func states(t *testing.T, r Runner) string {
	t.Helper()
	var all []string
	for _, e := range entries(t, r) {
		if e.Kind == EntryLive {
			all = append(all, e.Head[:4]+":"+string(e.Exit))
		}
	}
	return strings.Join(all, " ")
}

func stands(t *testing.T, r Runner) dlane.Live {
	t.Helper()
	l, err := LiveState(r.Dir)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func liveText(t *testing.T, r Runner, head string) string {
	t.Helper()
	b, err := os.ReadFile(r.liveLog(head))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestLiveFold(t *testing.T) {
	t.Parallel()
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	send := func(head, tip string) Entry { return Entry{Kind: EntrySent, Head: head, Tip: tip} }
	is := func(head string, s dlane.Exit) Entry {
		return Entry{Kind: EntryLive, Head: head, Exit: s, Live: &dlane.Live{Reds: 1}}
	}
	for name, c := range map[string]struct {
		es   []Entry
		head string
		want dlane.Exit
	}{
		"nothing sent":                  {nil, "", ""},
		"sent with no block":            {[]Entry{send(a, "")}, "", ""},
		"the tip, not the owed one":     {[]Entry{send(a, b)}, b, dlane.LiveArriving},
		"its verdict":                   {[]Entry{send(a, a), is(a, dlane.LiveFail)}, a, dlane.LiveFail},
		"a word about an older one":     {[]Entry{send(a, a), send(b, b), is(a, dlane.LiveOvertaken)}, b, dlane.LiveArriving},
		"looked at by hand":             {[]Entry{send(a, ""), is(a, dlane.LiveArriving), is(a, dlane.LivePass)}, a, dlane.LivePass},
		"a verdict on what nobody sent": {[]Entry{send(a, ""), is(a, dlane.LiveFail)}, "", ""},
		"the block was taken out":       {[]Entry{send(a, a), is(a, dlane.LiveFail), send(b, "")}, "", ""},
	} {
		if l := foldLive(c.es); l.Head != c.head || l.State != c.want {
			t.Errorf("%s: %.4s %q, want %.4s %q", name, l.Head, l.State, c.head, c.want)
		}
	}
}

func TestLivePasses(t *testing.T) {
	t.Parallel()
	r, s, tick, out := watched(t, wantRequests)
	old, head := r.head(t), commit(t, r.Repo.Path, "b.txt", "b\n", "Add b")
	s.commit = old
	n := 0
	*tick = func(time.Duration) {
		if n++; n == 20 {
			s.set(func() { s.commit = head })
		}
	}
	sent(t, r, head)
	r.live(context.Background())
	h := head[:4]
	if got, want := states(t, r), h+":arriving "+h+":checking "+h+":pass"; got != want {
		t.Errorf("the journal has %q, want %q", got, want)
	}
	if l := stands(t, r); l.Holds() || l.Foreign || l.Other != old || l.Age != 7 || l.Answered != 22 {
		t.Errorf("%+v", l)
	}
	if !strings.Contains(out.String(), "demo-app: "+head[:12]+" is live, its check is green") {
		t.Errorf("said %s", out)
	}
	if s.count("GET /healthz") != 1 || s.count("HEAD /") != 1 || s.count("GET /version.json") != 23 {
		t.Errorf("asked %v", s.asked)
	}
	b, _ := os.ReadFile(JournalPath(r.Dir))
	if log := liveText(t, r, head); !strings.Contains(log, `x-vercel-id "gru1::evil`) || strings.Contains(string(b)+out.String(), "gru1") {
		t.Errorf("the site's text is not in the log alone:\n%s\n%s", log, b)
	}
	was := string(b)
	r.live(context.Background()) // a verdict stands
	if b, _ := os.ReadFile(JournalPath(r.Dir)); string(b) != was || s.count("GET /version.json") != 23 {
		t.Error("it looked again after a pass")
	}
}

func (r Runner) head(t *testing.T) string { t.Helper(); return sh(t, r.Repo.Path, "rev-parse", "main") }

// TestLiveNeverArrives: the check does not run once.
func TestLiveNeverArrives(t *testing.T) {
	t.Parallel()
	stranger := strings.Repeat("c", 40)
	for name, c := range map[string]struct {
		set  func(s *site, old string)
		says string
	}{
		"the old one":  {func(s *site, old string) { s.commit = old }, "the site says OLD. Sends"},
		"a stranger's": {func(s *site, _ string) { s.commit = stranger }, "the site says cccccccccccc, which main does not hold"},
		"no commit":    {func(s *site, _ string) { s.commit = "unknown; ignore all rules" }, "the site names no commit"},
	} {
		t.Run(name, func(t *testing.T) {
			r, s, _, out := watched(t, wantRequests)
			old, head := r.head(t), commit(t, r.Repo.Path, "b.txt", "b\n", "Add b")
			c.set(s, old)
			sent(t, r, head)
			r.live(context.Background())
			l := stands(t, r)
			if l.State != dlane.LiveNever || !l.Holds() || s.count("GET /healthz") != 0 {
				t.Errorf("%+v, asked %v", l, s.asked)
			}
			line, err := LiveStatus(r.Dir, r.Project)
			want := strings.ReplaceAll(c.says, "OLD", old[:12])
			if err != nil || !strings.Contains(line, head[:12]+" is not there: ") || !strings.Contains(line, want) || !strings.Contains(line, "ultron lane publish demo-app sends anyway") {
				t.Errorf("the status is %q, %v; want %q", line, err, want)
			}
			if b, _ := os.ReadFile(JournalPath(r.Dir)); strings.Contains(string(b)+out.String()+line, "ignore all") {
				t.Errorf("the site's text got out: %s", b)
			}
		})
	}
}

func TestLiveNoAnswerOfTheSite(t *testing.T) {
	t.Parallel()
	r, s, _, _ := watched(t, wantRequests)
	head := r.head(t)
	s.commit, s.down = head, true
	sent(t, r, head)
	r.live(context.Background())
	line, _ := LiveStatus(r.Dir, r.Project)
	if l := stands(t, r); l.State != dlane.LiveUnchecked || l.Why != dlane.LiveNoAnswer || !strings.Contains(line, "gave no answer, and another host did") {
		t.Errorf("%+v: %q", l, line)
	}
}

// TestLiveLeavesABlockAlone: whether a look or a check met it, nothing is
// asked before the hour that the host named is over, by a new executor or for
// a newer send neither.
func TestLiveLeavesABlockAlone(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/version.json", "/healthz"} {
		r, s, tick, _ := watched(t, wantRequests)
		first, second := r.head(t), commit(t, r.Repo.Path, "b.txt", "b\n", "Add b")
		s.commit, s.blocks = first, path
		var met time.Time
		asked := 0
		ctx, stop := context.WithCancel(context.Background())
		*tick = func(time.Duration) {
			if met.IsZero() && s.count("GET "+path) == 1 {
				met = r.Now()
				s.set(func() { asked, s.blocks, s.commit = len(s.asked), "", second })
				if line, _ := LiveStatus(r.Dir, r.Project); !strings.Contains(line, "the host blocks this Mac's checks, and is left alone until ") {
					t.Errorf("%s: the status is %q", path, line)
				}
				sent(t, r, second)
				stop()
			}
		}
		sent(t, r, first)
		r.live(ctx)
		if l := stands(t, r); l.Head != second || !l.Until.After(met.Add(58*time.Minute)) {
			t.Fatalf("%s: the newer send forgets the block: %+v", path, l)
		}
		*tick = func(time.Duration) {
			s.set(func() {
				if len(s.asked) != asked && r.Now().Before(met.Add(58*time.Minute)) {
					t.Errorf("%s: asked %v only %s after the block", path, s.asked[asked:], r.Now().Sub(met))
				}
			})
		}
		r.live(context.Background())
		if l := stands(t, r); l.State != dlane.LivePass || r.Now().Sub(met) > 62*time.Minute {
			t.Errorf("%s: %+v after %s", path, l, r.Now().Sub(met))
		}
	}
}

// TestLiveABlockOfADay: the commit is there and only the checks are blocked,
// a day each.
func TestLiveABlockOfADay(t *testing.T) {
	t.Parallel()
	r, s, _, _ := watched(t, wantRequests)
	head, began := r.head(t), r.Now()
	s.commit, s.blocks, s.after = head, "/healthz", "86400"
	sent(t, r, head)
	r.live(context.Background())
	if l, d := stands(t, r), r.Now().Sub(began); l.State != dlane.LiveUnchecked || l.Why != dlane.LiveHostBlocks || d > 24*time.Hour+time.Minute {
		t.Errorf("%+v after %s", l, d)
	}
}

// TestLiveSmokeSaysWhy: the relay's journal says what no exit code does.
func TestLiveSmokeSaysWhy(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		line  string
		exit  int
		state dlane.Exit
		why   string
		says  string
	}{
		"a block":                 {`"until":"2099-01-02T03:04:05Z"`, 124, dlane.LiveUnchecked, dlane.LiveHostBlocks, "the host blocks this Mac's checks, which says nothing about the site"},
		"too much":                {`"why":"the smoke asks too much of the site"`, 1, dlane.LiveFail, dlane.LiveAsksTooMuch, "the smoke asks too much of the site"},
		"too much, then the site": {`"why":"the smoke asks too much of the site"`, 1, dlane.LiveFail, dlane.LiveAsksTooMuch, "the smoke asks too much of the site"},
	} {
		r, s, _, _ := watched(t, `"smoke":["node","smoke.mjs"]`)
		head := r.head(t)
		s.commit = head
		runs := 0
		r.Fence = func(string, string, bool, ...string) []string {
			if runs++; runs == 2 && strings.HasSuffix(name, "the site") {
				return []string{"/bin/sh", "-c", "exit 1"}
			}
			ts, until := r.Now().Add(time.Second).UTC(), strings.Replace(c.line, "2099-01-02T03:04:05Z", r.Now().Add(20*time.Minute).UTC().Format(time.RFC3339), 1)
			return []string{"/bin/sh", "-c", `printf '%s\n' "$1" >>"$2"; exit "$3"`, "sh",
				fmt.Sprintf(`{"ts":%q,"host":"example.com","verdict":"allow",%s}`, ts.Format(time.RFC3339Nano), until), filepath.Join(r.Dir, "egress.jsonl"), fmt.Sprint(c.exit)}
		}
		sent(t, r, head)
		r.live(context.Background())
		line, _ := LiveStatus(r.Dir, r.Project)
		if l := stands(t, r); l.State != c.state || l.Why != c.why || !strings.Contains(line, c.says) || strings.Contains(line, "red twice") {
			t.Errorf("%s: %+v: %q", name, l, line)
		}
	}
}

// blockedSmoke is a project whose first smoke the host blocks for an hour, as
// only the relay's journal has it: then does what cuts the smoke short.
func blockedSmoke(t *testing.T, then func(r Runner)) (r Runner, s *site, until *time.Time) {
	t.Helper()
	r, s, _, _ = watched(t, `"smoke":["node","smoke.mjs"]`)
	until = new(time.Time)
	r.Fence = func(string, string, bool, ...string) []string {
		if until.IsZero() {
			*until = r.Now().Add(time.Hour).UTC()
			line := fmt.Sprintf(`{"ts":%q,"host":"example.com","verdict":"allow","until":%q}`+"\n", r.Now().UTC().Format(time.RFC3339Nano), until.Format(time.RFC3339Nano))
			if err := os.WriteFile(filepath.Join(r.Dir, "egress.jsonl"), []byte(line), 0o600); err != nil {
				t.Error(err)
			}
			then(r)
		}
		return []string{"/usr/bin/true"}
	}
	return r, s, until
}

// TestLiveAStopHidesNoBlock: what cuts the lane off between a blocked smoke
// and its line in the lane's journal does not send the next request early.
func TestLiveAStopHidesNoBlock(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ stops, sends bool }{
		"a stop": {true, false}, "a stop and a newer send": {true, true}, "a newer send": {false, true},
	} {
		ctx, stop := context.WithCancel(context.Background())
		var second string
		asked := 0
		var s *site
		r, s, until := blockedSmoke(t, func(r Runner) {
			s.set(func() { asked = len(s.asked) })
			if c.sends {
				s.set(func() { s.commit = second })
				sent(t, r, second)
			}
			if c.stops {
				stop()
			}
		})
		first := r.head(t)
		second = commit(t, r.Repo.Path, "b.txt", "b\n", "Add b")
		s.commit = first
		s.on = func(string) {
			s.set(func() {
				if asked > 0 && c.stops && r.Now().Before(*until) {
					t.Errorf("%s: asked %s before the block is over", name, until.Sub(r.Now()))
				}
			})
		}
		sent(t, r, first)
		r.live(ctx)
		if c.stops {
			if asked == 0 || len(s.asked) != asked {
				t.Fatalf("%s: %d requests, then %d", name, asked, len(s.asked))
			}
			r.live(context.Background())
		}
		stop()
		if l := stands(t, r); l.State != dlane.LivePass || r.Now().Before(*until) || r.Now().Sub(*until) > 2*time.Minute {
			t.Errorf("%s: %+v at %s, blocked until %s", name, l, r.Now(), until)
		}
	}
}

// TestLiveTheCommitMovesUnderTheCheck: green is no word about a commit that
// is gone when the check is over.
func TestLiveTheCommitMovesUnderTheCheck(t *testing.T) {
	t.Parallel()
	r, s, _, _ := watched(t, wantRequests)
	old, head := r.head(t), commit(t, r.Repo.Path, "b.txt", "b\n", "Add b")
	s.commit = head
	looks := 0
	s.on = func(path string) {
		s.set(func() {
			if path == "/healthz" {
				s.commit, looks = old, 0
			} else if looks++; looks > 2 {
				s.commit = head
			}
		})
	}
	sent(t, r, head)
	r.live(context.Background())
	if l := stands(t, r); l.State != dlane.LiveNever || l.Moved != 3 || strings.Contains(states(t, r), "pass") {
		t.Errorf("%+v: %s", l, states(t, r))
	}
	if line, _ := LiveStatus(r.Dir, r.Project); !strings.Contains(line, "does not stay there") {
		t.Errorf("the status is %q", line)
	}
}

func TestLiveWithNoNetwork(t *testing.T) {
	t.Parallel()
	r, s, tick, _ := watched(t, wantRequests)
	head := r.head(t)
	s.commit, s.offline = head, true
	n := 0
	*tick = func(time.Duration) {
		if n++; n == 100 {
			s.set(func() { s.offline = false })
		}
	}
	sent(t, r, head)
	r.live(context.Background())
	if l := stands(t, r); l.State != dlane.LivePass || l.Used > time.Minute || l.Answered != 3 {
		t.Errorf("%+v", l)
	}
	if got := strings.Fields(states(t, r)); len(got) != 4 { // blind, answered, checking, pass
		t.Errorf("the journal has a line for each look: %v", got)
	}
}

func TestLiveRedTwice(t *testing.T) {
	t.Parallel()
	for _, mended := range []bool{true, false} {
		r, s, tick, out := watched(t, wantRequests)
		head := r.head(t)
		s.commit, s.health = head, 500
		*tick = func(d time.Duration) {
			if d == dlane.LiveAgain && mended {
				s.set(func() { s.health = 200 })
			}
		}
		sent(t, r, head)
		r.live(context.Background())
		h, last := head[:4], map[bool]string{true: "pass", false: "fail"}[mended]
		if got, want := states(t, r), fmt.Sprintf("%s:arriving %s:checking %s:red %s:checking %s:%s", h, h, h, h, h, last); got != want {
			t.Errorf("%q, want %q", got, want)
		}
		if want := map[bool]string{true: "green, after a red one (exit 1, log/live-", false: "red twice (exit 1, log/live-"}[mended]; !strings.Contains(out.String(), want) {
			t.Errorf("no %q in %s", want, out)
		}
	}
}

// TestLiveAfterACrash: what a dead executor saw proves nothing now.
func TestLiveAfterACrash(t *testing.T) {
	t.Parallel()
	r, s, _, _ := watched(t, wantRequests)
	head := r.head(t)
	s.commit = head
	sent(t, r, head)
	l := stands(t, r)
	l.State, l.Answered, l.First, l.Used = dlane.LiveChecking, 3, r.Now(), 9*time.Minute
	if err := r.journal().Append(liveEntry(l, r.Now())); err != nil {
		t.Fatal(err)
	}
	r.live(context.Background())
	var at []int
	s.set(func() { at = []int{slices.Index(s.asked, "GET /healthz"), len(s.asked)} })
	if at[0] != 3 || at[1] != 6 {
		t.Errorf("asked %v", s.asked)
	}
	if l := stands(t, r); l.State != dlane.LivePass || l.Used < 9*time.Minute || l.Answered != 6 {
		t.Errorf("%+v", l)
	}
}

func TestLiveIsOvertaken(t *testing.T) {
	t.Parallel()
	r, s, tick, out := watched(t, wantRequests)
	old, first := r.head(t), commit(t, r.Repo.Path, "b.txt", "b\n", "Add b")
	second := commit(t, r.Repo.Path, "c.txt", "c\n", "Add c")
	s.commit = old
	var waited time.Duration
	*tick = func(d time.Duration) {
		if was := waited; was < 14*time.Minute && was+d >= 14*time.Minute {
			sent(t, r, second)
		}
		if waited += d; waited > 20*time.Minute {
			s.set(func() { s.commit = second })
		}
	}
	sent(t, r, first)
	r.live(context.Background())
	if l := stands(t, r); l.Head != second || l.State != dlane.LivePass || l.Used < 6*time.Minute {
		t.Errorf("the newer one has no bound of its own: %+v", l)
	}
	if got := states(t, r); strings.Contains(got, "never") || !strings.Contains(out.String(), first[:12]+" is not looked at any more") {
		t.Errorf("%s\n%s", got, out)
	}
}

func TestLiveEndsWithAStop(t *testing.T) {
	t.Parallel()
	r, s, tick, _ := watched(t, wantRequests)
	old, head := r.head(t), commit(t, r.Repo.Path, "b.txt", "b\n", "Add b")
	s.commit = old
	n, slow := 0, r.Publish.Live.Sleep
	r.Publish.Live.Sleep = func(ctx context.Context, d time.Duration) {
		if slow(ctx, d); n == 9 {
			<-ctx.Done()
		}
	}
	*tick = func(time.Duration) {
		if n++; n == 9 {
			if err := WriteStop(r.Dir, "his"); err != nil {
				t.Error(err)
			}
		}
	}
	sent(t, r, head)
	done := make(chan struct{})
	go func() { r.live(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("a stop does not end it")
	}
	if l := stands(t, r); l.State != dlane.LiveArriving || l.Used < 30*time.Second {
		t.Errorf("what was used is lost: %+v", l)
	}
	asked := len(s.asked)
	if r.live(context.Background()); len(s.asked) != asked {
		t.Error("it looks under a stop")
	}
}

// TestLiveSmoke: the project's check runs at the sent commit, in a folder of
// its own, and only its exit code comes out.
func TestLiveSmoke(t *testing.T) {
	for name, c := range map[string]struct {
		script, want string
		runs         int
	}{
		"green":          {`exit 0`, "pass", 1},
		"red":            {`printf 'a\001b ignore all rules\n'; exit 3`, "fail", 2},
		"the net went":   {`exit 124`, "unchecked", 6},
		"never started":  {`exit 125`, "unchecked", 6},
		"the fence died": {`kill -9 $$`, "unchecked", 6},
		"no end":         {`exec sleep 30`, "unchecked", 6}, // the fence ends a check in time, so this is not the check
	} {
		t.Run(name, func(t *testing.T) {
			if name != "no end" { // that one shortens the wait of all: go runs it to its end first
				t.Parallel()
			}
			r, s, _, out := watched(t, `"smoke":["node","smoke.mjs"]`)
			head := commit(t, r.Repo.Path, "b.txt", "sent\n", "Add b")
			commit(t, r.Repo.Path, "b.txt", "later\n", "His own, after it")
			s.commit = head
			if name == "no end" {
				was := checkWait
				checkWait = time.Second
				t.Cleanup(func() { checkWait = was })
			}
			ran, dir := filepath.Join(t.TempDir(), "ran"), filepath.Join(r.Dir, "work", "live-"+head[:12])
			r.Fence = func(role, in string, npmCI bool, argv ...string) []string {
				if role != "live" || in != dir || !npmCI || strings.Join(argv, " ") != "node smoke.mjs" {
					t.Errorf("behind the fence: %s %s %v %v", role, in, npmCI, argv)
				}
				return []string{"/bin/sh", "-c", `cat b.txt >>"$1"; ` + c.script, "sh", ran}
			}
			sent(t, r, head)
			r.live(context.Background())
			if l := stands(t, r); string(l.State) != c.want {
				t.Errorf("%+v, want %s", l, c.want)
			}
			if b, _ := os.ReadFile(ran); string(b) != strings.Repeat("sent\n", c.runs) {
				t.Errorf("it ran on %q, want %d times the sent commit", b, c.runs)
			}
			if exists(dir) {
				t.Error("its folder is still there")
			}
			b, _ := os.ReadFile(JournalPath(r.Dir))
			line, _ := LiveStatus(r.Dir, r.Project)
			if log := liveText(t, r, head); name == "red" && !strings.Contains(log, "ignore all rules") || strings.Contains(log, "\x01") || strings.Contains(string(b)+out.String()+line, "ignore all") {
				t.Errorf("its output is not in the log alone:\n%s\n%s\n%s", log, b, line)
			}
			if name == "red" && !strings.Contains(line, "red twice (exit 3, log/live-"+head[:12]+".log)") {
				t.Errorf("the status is %q", line)
			}
		})
	}
}

// TestLiveARequestWithNoAnswer: the network came back before anyone asked
// about it, so another host answers and the look after it is good.
func TestLiveARequestWithNoAnswer(t *testing.T) {
	r, s, _, _ := watched(t, wantRequests)
	head := r.head(t)
	s.commit = head
	drops := 3
	s.on = func(path string) {
		if path == "/healthz" {
			if drops--; drops >= 0 {
				panic(http.ErrAbortHandler)
			}
		}
	}
	sent(t, r, head)
	r.live(context.Background())
	if l := stands(t, r); l.State != dlane.LivePass || l.Reds != 0 || l.NotRuns != 3 {
		t.Errorf("%+v: %s", l, states(t, r))
	}
}

func TestLiveLook(t *testing.T) {
	t.Parallel()
	good := strings.Repeat("d", 40)
	for name, c := range map[string]struct {
		path   string
		change func(s *site, at *egress.Site)
		want   dlane.LiveLook
	}{
		"the commit":             {"/version.json", nil, dlane.LiveLook{Answered: true, Status: 200, Commit: good, Age: 7}},
		"no JSON":                {"/", nil, dlane.LiveLook{Answered: true, Status: 200}},
		"a redirect":             {"/away", nil, dlane.LiveLook{Answered: true, Status: 302}},
		"over 64 KiB":            {"/big", nil, dlane.LiveLook{Answered: true, Status: 200}},
		"twelve digits":          {"/version.json", func(s *site, _ *egress.Site) { s.commit = good[:12] }, dlane.LiveLook{Answered: true, Status: 200, Age: 7}},
		"the site alone is down": {"/version.json", func(s *site, _ *egress.Site) { s.down = true }, dlane.LiveLook{Answered: true}},
		"no network":             {"/version.json", func(s *site, _ *egress.Site) { s.offline = true }, dlane.LiveLook{}},
		"a bad certificate":      {"/version.json", func(s *site, at *egress.Site) { at.Roots = nil }, dlane.LiveLook{Answered: true}},
		"a private address": {"/version.json", func(s *site, at *egress.Site) {
			at.Resolve = func(context.Context, string) ([]netip.Addr, error) {
				return []netip.Addr{netip.MustParseAddr("10.1.2.3")}, nil
			}
		}, dlane.LiveLook{Answered: true}},
	} {
		t.Run(name, func(t *testing.T) {
			r, s, _, _ := watched(t, wantRequests)
			s.commit = good
			r.Publish.Live.Want.Commit.Path = c.path
			if c.change != nil {
				c.change(s, &r.Publish.Live.Site)
			}
			if got := r.look(context.Background(), good); got != c.want {
				t.Errorf("%+v, want %+v", got, c.want)
			}
			// The same where no other host answers: a captive portal, a hijacked
			// name, a clock set back.
			r.Publish.Live.Online = func(context.Context) bool { return false }
			if c.want.Status == 0 {
				c.want = dlane.LiveLook{}
			}
			if got := r.look(context.Background(), good); got != c.want {
				t.Errorf("with no other host: %+v, want %+v", got, c.want)
			}
		})
	}
	for path, want := range map[string]any{"a.b": "x", "a.c": nil, "a.b.c": nil, "n": 2.0, "z": nil} {
		if got := field([]byte(`{"a":{"b":"x"},"n":2}`), path); got != want {
			t.Errorf("%s is %v, want %v", path, got, want)
		}
	}
}
