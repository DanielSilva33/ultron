package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/governor"
	"github.com/DanielSilva33/ultron/internal/edge/harvest"
	"github.com/DanielSilva33/ultron/internal/edge/lane"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/service/auth"
	ingestsvc "github.com/DanielSilva33/ultron/internal/service/ingest"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	httpapi "github.com/DanielSilva33/ultron/internal/transport/http"
	"github.com/DanielSilva33/ultron/migrations"
)

// answering is a claude that gives one row and the reading it was asked for.
const answering = `#!/bin/sh
for a in "$@"; do [ "$prev" = "--session-id" ] && id="$a"; prev="$a"; done
cat > /dev/null
printf '{"type":"system","subtype":"init","session_id":"%s","model":"claude-haiku-4-6","tools":["StructuredOutput"],"mcp_servers":[],"permissionMode":"default"}\n' "$id"
printf '{"type":"result","subtype":"success","num_turns":1,"total_cost_usd":0.002,"usage":{"input_tokens":100,"output_tokens":20,"cache_read_input_tokens":7},"structured_output":{"rows":[]}}\n'
`

func governed(t *testing.T, home string, st governor.State, hold7d float64) {
	t.Helper()
	u, err := config.LoadUser(home)
	if err != nil {
		t.Fatal(err)
	}
	if u.Governor = nil; hold7d > 0 {
		u.Governor = &config.Governor{Hold7d: &hold7d}
	}
	if err := config.SaveUser(home, u); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, "state"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := governor.Write(governor.StatePath(home), st); err != nil {
		t.Fatal(err)
	}
}

func reading(five, seven float64) governor.State {
	now, reset := time.Now(), time.Now().Add(time.Hour)
	return governor.State{WrittenAt: now, Board: &governor.Board{}, Meter: &governor.Meter{SampledAt: now,
		Windows: []governor.Window{{Minutes: 300, Utilization: five, ResetsAt: &reset}, {Minutes: 10080, Utilization: seven, ResetsAt: &reset}}}}
}

func TestACallIsHeldByTheHaltAndTheGovernor(t *testing.T) {
	home := t.TempDir()
	harvestConfig(t, home, home, harvestOn)
	none := reading(1, 1)
	none.Meter = nil
	for _, c := range []struct {
		name string
		st   governor.State
		hold float64
		want string
	}{
		{"free", reading(10, 10), 60, ""},
		{"the week", reading(10, 60), 60, "60"},
		{"five hours", reading(95, 10), 60, "95"},
		{"no number for the week", reading(10, 10), 0, "hold_7d"},
		{"no reading", none, 60, "no fresh reading"},
	} {
		governed(t, home, c.st, c.hold)
		if err := harvestHold(home, time.Now()); (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
	governed(t, home, reading(10, 10), 60)
	if err := os.Remove(governor.StatePath(home)); err != nil {
		t.Fatal(err)
	}
	if err := harvestHold(home, time.Now()); err == nil {
		t.Error("a governor nobody can read holds nothing")
	}
	governed(t, home, reading(10, 10), 60)
	if err := os.WriteFile(filepath.Join(home, "halt"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := harvestHold(home, time.Now()); err == nil || !strings.Contains(err.Error(), "halted") {
		t.Errorf("under a halt: %v", err)
	}
}

// The engine of the config, started for real behind the fence with a planted
// claude: it answers, the call is counted, and a held or a spent one starts
// nothing.
func TestTheEngineRunsBehindItsFence(t *testing.T) {
	needFence(t)
	w, _, _, tool := harvestWorld(t)
	t.Setenv("ULTRON_HOME", w.uhome)
	if err := os.WriteFile(filepath.Join(tool, "bin", "claude"), []byte(answering), 0o755); err != nil {
		t.Fatal(err)
	}
	u, err := config.LoadUser(w.uhome)
	if err != nil {
		t.Fatal(err)
	}
	if got := harvestState(w.uhome, w.home, u, time.Now()); !strings.HasPrefix(got, "off, and could not run: ") || !strings.Contains(got, "no login") {
		t.Errorf("with no login: %s", got)
	}
	if err := config.WriteSecret(config.LaneLoginPath(w.uhome), []byte("planted-login\n")); err != nil {
		t.Fatal(err)
	}
	governed(t, w.uhome, reading(10, 10), 60)
	if u, err = config.LoadUser(w.uhome); err != nil {
		t.Fatal(err)
	}
	if got := harvestState(w.uhome, w.home, u, time.Now()); got != "off" {
		t.Errorf("switched off and ready: %s", got)
	}
	c, err := u.HarvestConfig()
	if err != nil {
		t.Fatal(err)
	}
	var spent []harvest.Usage
	eng, err := newHarvestEngine(w.uhome, w.home, c, func(u harvest.Usage) { spent = append(spent, u) })
	if err != nil {
		t.Fatal(err)
	}
	claude := eng.(*harvest.Claude)
	line := claude.Fence
	claude.Fence = func(dir string, argv ...string) []string { // this binary is no ultron
		l := line(dir, argv...)
		return append([]string{l[0], fenceChildArg, w.home}, l[2:]...)
	}
	governed(t, w.uhome, reading(10, 80), 60)
	if _, err := eng.Extract(context.Background(), "PLANTED", harvest.Schema); err == nil || !strings.Contains(err.Error(), "held") || len(spent) != 0 {
		t.Fatalf("over the week's hold: %v, %d calls", err, len(spent))
	}
	governed(t, w.uhome, reading(10, 10), 60)
	out, err := eng.Extract(context.Background(), "PLANTED", harvest.Schema)
	if err != nil || string(out) != `{"rows":[]}` {
		t.Fatalf("answer %s, %v", out, err)
	}
	if len(spent) != 1 || spent[0].Model != "claude-haiku-4-6" || spent[0].Tokens != 127 || spent[0].Parts != (lane.Used{Input: 100, Output: 20, CacheRead: 7}) {
		t.Errorf("spent %+v", spent)
	}
	if _, err := eng.Extract(context.Background(), "PLANTED", harvest.Schema); err == nil || !strings.Contains(err.Error(), "spent") {
		t.Errorf("over the day's cap: %v", err)
	}
	if es, err := os.ReadDir(filepath.Join(config.HarvestHome(w.home), "work")); err != nil || len(es) != 2 {
		t.Errorf("the call's folder is left: %d folders, %v", len(es), err)
	}
}

// What a call cost is a line here and an ended run of its own kind there.
func TestACallIsARunOfItsOwnKind(t *testing.T) {
	ctx := context.Background()
	db := pgtest.New(t)
	su := db.Pool(t, "")
	if _, err := postgres.Migrate(ctx, su, migrations.FS); err != nil {
		t.Fatal(err)
	}
	tok, _ := auth.Generate(domain.ClassEdge)
	a, err := auth.NewAuthenticator(map[domain.Class]string{domain.ClassEdge: auth.Hash(tok)})
	if err != nil {
		t.Fatal(err)
	}
	pr := postgres.Projector{Pool: db.Pool(t, "ultron_app")}
	ing := ingestsvc.Service{P: pr, U: pr}
	var h http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, r) }))
	defer srv.Close()
	quiet := slog.New(slog.DiscardHandler)
	h = httpapi.NewRouter(httpapi.Deps{Log: quiet, Auth: a, Ingest: ing, Usage: ing, AllowedHosts: []string{strings.TrimPrefix(srv.URL, "http://")}})

	home, userHome := t.TempDir(), t.TempDir()
	at := time.Now().Add(-time.Minute)
	var logged bytes.Buffer
	c := &brainclient.Client{BaseURL: srv.URL, Token: tok, Host: "mac-1", HostKind: "mac"}
	harvestSpent(home, userHome, c, slog.New(slog.NewTextHandler(&logged, nil)))(harvest.Usage{ID: "0b0c0d0e-0000-4000-8000-000000000001", At: at, Model: "claude-haiku-4-6",
		Tokens: 127, Cost: 0.002, Parts: lane.Used{Input: 100, Output: 20, CacheRead: 7}})
	if logged.Len() > 0 {
		t.Fatal(logged.String())
	}
	var project, status string
	var in, out, read int64
	if err := su.QueryRow(ctx, `SELECT r.project_slug, r.status, u.input_tokens, u.output_tokens, u.cache_read_tokens FROM agent_run r JOIN api_usage u ON u.agent_id = r.id
		WHERE r.agent_type = 'harvest'`).Scan(&project, &status, &in, &out, &read); err != nil {
		t.Fatal(err)
	}
	if project != "harvest" || in != 100 || out != 20 || read != 7 {
		t.Errorf("run of %s %s with %d %d %d", project, status, in, out, read)
	}
	var live int
	var left string
	if err := su.QueryRow(ctx, `SELECT count(*) FILTER (WHERE ended_at IS NULL), string_agg(kind || ' ' || status || ' ' || coalesce(ended_at::text, '-'), ', ') FROM agent_run`).Scan(&live, &left); err != nil || live != 0 {
		t.Errorf("%d runs are left open, %v: %s", live, err, left)
	}
	if calls, tokens, cost, err := harvestCost(home, at.Add(-time.Second)); calls != 1 || tokens != 127 || cost != 0.002 || err != nil {
		t.Errorf("the file: %d calls, %d tokens, %f, %v", calls, tokens, cost, err)
	}
	if calls, _, _, _ := harvestCost(home, at.Add(time.Second)); calls != 0 {
		t.Errorf("%d calls after the last one", calls)
	}
}

// A try reads the newest turns, writes his words to a file only he reads, and
// posts no row, with the switch off.
const plantedWords = "the planted words of a turn"

// wordsLeft names what still holds them below the engine's folders.
func wordsLeft(t *testing.T, userHome string) (left []string) {
	t.Helper()
	root := config.HarvestHome(userHome)
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		b, err := os.ReadFile(p)
		if strings.Contains(string(b), plantedWords) {
			rel, _ := filepath.Rel(root, p)
			left = append(left, rel)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return left
}

// What a killed call left goes at the next look, with the switch off too; a
// call that runs keeps its folders.
func TestALookSweepsWhatAKilledCallLeft(t *testing.T) {
	home, userHome := t.TempDir(), t.TempDir()
	gone := exec.Command("/usr/bin/true")
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}
	dead, self := gone.Process.Pid, os.Getpid()
	live := []string{fmt.Sprintf("run/harvest-%d-live/tmp/turn.txt", self), fmt.Sprintf("work/call-%d-live/turn.txt", self)}
	plant := func() {
		t.Helper()
		for i, name := range append([]string{fmt.Sprintf("run/harvest-%d-new/claude/turn.txt", dead), fmt.Sprintf("work/call-%d-new/turn.txt", dead),
			fmt.Sprintf("run/harvest-%d-old/tmp/turn.txt", self), fmt.Sprintf("work/call-%d-old/turn.txt", self), "work/call-1/turn.txt", "work/other/turn.txt"}, live...) {
			at := filepath.Join(config.HarvestHome(userHome), name)
			if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(at, []byte(plantedWords), 0o600); err != nil {
				t.Fatal(err)
			}
			if i == 0 {
				if err := os.Chmod(filepath.Dir(at), 0o500); err != nil { // the engine's own doing
					t.Fatal(err)
				}
			}
			if top := filepath.Join(config.HarvestHome(userHome), filepath.Join(strings.Split(name, "/")[:2]...)); strings.HasSuffix(top, "-old") {
				old := time.Now().Add(-6 * time.Minute)
				if err := os.Chtimes(top, old, old); err != nil {
					t.Fatal(err)
				}
			}
		}
		if n := len(wordsLeft(t, userHome)); n != 8 {
			t.Fatalf("anchor: %d planted, want 8", n)
		}
	}
	harvestConfig(t, home, home, strings.Replace(harvestOn, "true", "false", 1))
	plant()
	if on, err := harvestLoop(home, userHome, home, nil, nil, slog.New(slog.DiscardHandler)).Enabled(); on || err != nil {
		t.Fatalf("anchor: the switch is off: %v, %v", on, err)
	}
	if left := wordsLeft(t, userHome); !slices.Equal(left, live) {
		t.Errorf("after a look: %v, want only %v", left, live)
	}
	plant()
	if err := harvestTry(context.Background(), home, userHome, home, nil, io.Discard); err == nil {
		t.Fatal("anchor: a try with no meter reading is held")
	}
	if left := wordsLeft(t, userHome); !slices.Equal(left, live) {
		t.Errorf("after a try: %v, want only %v", left, live)
	}
}

// The real fence, killed while its engine holds a turn on the disk.
func TestAKilledFenceLeavesNothingPastTheNextLook(t *testing.T) {
	needFence(t)
	w, _, _, tool := harvestWorld(t)
	t.Setenv("ULTRON_HOME", w.uhome)
	if err := os.WriteFile(filepath.Join(tool, "bin", "claude"), []byte("#!/bin/sh\ncat > \"$TMPDIR/turn.txt\"\nsleep 5\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteSecret(config.LaneLoginPath(w.uhome), []byte("planted-login\n")); err != nil {
		t.Fatal(err)
	}
	governed(t, w.uhome, reading(10, 10), 60)
	u, err := config.LoadUser(w.uhome)
	if err != nil {
		t.Fatal(err)
	}
	c, err := u.HarvestConfig()
	if err != nil {
		t.Fatal(err)
	}
	eng, err := newHarvestEngine(w.uhome, w.home, c, nil)
	if err != nil {
		t.Fatal(err)
	}
	claude := eng.(*harvest.Claude)
	line := claude.Fence
	claude.Fence = func(dir string, argv ...string) []string { // this binary is no ultron
		l := line(dir, argv...)
		return append([]string{l[0], fenceChildArg, w.home}, l[2:]...)
	}
	ended := make(chan error, 1)
	go func() {
		_, err := eng.Extract(context.Background(), plantedWords, harvest.Schema)
		ended <- err
	}()
	var left []string
	for end := time.Now().Add(20 * time.Second); len(left) == 0 && time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		for _, l := range wordsLeft(t, w.home) {
			if strings.HasPrefix(l, "run/") {
				left = append(left, l)
			}
		}
	}
	if len(left) != 1 {
		t.Fatalf("anchor: the engine's turn is not on the disk: %v", left)
	}
	pid, err := strconv.Atoi(strings.Split(left[0], "-")[1])
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if err := <-ended; err == nil {
		t.Fatal("anchor: a killed call answered")
	}
	if len(wordsLeft(t, w.home)) == 0 {
		t.Fatal("anchor: the kill left nothing to sweep")
	}
	if _, err := harvestLoop(w.uhome, w.home, w.home, nil, nil, slog.New(slog.DiscardHandler)).Enabled(); err != nil {
		t.Fatal(err)
	}
	if left := wordsLeft(t, w.home); len(left) != 0 {
		t.Errorf("left after the next look: %v", left)
	}
}

func TestHarvestTryStoresNothing(t *testing.T) {
	root, home, trans := t.TempDir(), t.TempDir(), t.TempDir()
	app := filepath.Join(root, "demo-app")
	if err := os.Mkdir(app, 0o700); err != nil {
		t.Fatal(err)
	}
	harvestConfig(t, home, root, strings.Replace(harvestOn, "true", "false", 1))
	governed(t, home, reading(10, 10), 60)
	if err := config.WriteSecret(config.TokenPath(home, domain.ClassEdge), []byte("planted-token\n")); err != nil {
		t.Fatal(err)
	}
	var file bytes.Buffer
	for i, text := range []string{"the oldest words stay at home", "always keep two replicas of the queue", "never merge by hand, let the agent do it"} {
		b, _ := json.Marshal(map[string]any{"type": "user", "origin": map[string]any{"kind": "human"}, "promptSource": "typed", "sessionId": "s-1", "cwd": app,
			"timestamp": time.Now().Add(time.Duration(i-10) * time.Minute).Format(time.RFC3339Nano), "message": map[string]any{"content": text}})
		file.Write(append(b, '\n'))
	}
	if err := os.WriteFile(filepath.Join(trans, "s-1.jsonl"), file.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	var posted []string
	off := true // the brain's own switch, as it stands on the day of a first try
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posted = append(posted, r.Method+" "+r.URL.Path)
		if off {
			http.Error(w, `{"error":{"code":"harvest_off"}}`, http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(api.HarvestState{Left: 5})
	}))
	defer srv.Close()
	var prompts []string
	var out bytes.Buffer
	real := harvestEngine
	defer func() { harvestEngine = real }()
	harvestEngine = func(string, string, config.Harvest, func(harvest.Usage)) (harvest.Extractor, error) {
		return engineFunc(func(p string) string {
			if prompts = append(prompts, p); !strings.Contains(out.String(), harvestLeaves) {
				t.Errorf("asked before it said what leaves: %s", out.String())
			}
			return `{"rows":[` +
				`{"kind":"preference","title":"Replicas","body":"Keep two replicas of the queue.","quote":"always keep two replicas of the queue","replaces":""},` +
				`{"kind":"decision","title":"By hand","body":"Nobody merges by hand.","quote":"never merge by hand, let the agent do it","replaces":""}]}`
		}), nil
	}
	if err := harvestTry(context.Background(), home, t.TempDir(), trans, []string{"--limit", "2", "--brain", srv.URL}, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if len(prompts) != 1 || strings.Contains(prompts[0], "oldest words") || !strings.Contains(prompts[0], "two replicas") {
		t.Fatalf("the prompts: %q", prompts)
	}
	if n := strings.Count(out.String(), harvestLeaves); n != 1 {
		t.Errorf("what leaves is said %d times", n)
	}
	if !strings.Contains(out.String(), "without the rows it knows") {
		t.Errorf("it does not say that the brain gave nothing: %s", out.String())
	}
	for _, p := range posted {
		if !strings.HasPrefix(p, "GET ") {
			t.Errorf("a try posted: %s", p)
		}
	}
	files, _ := filepath.Glob(filepath.Join(config.HarvestDir(home), "*"))
	if len(files) != 1 || !strings.Contains(out.String(), files[0]) {
		t.Fatalf("files %v, output %s", files, out.String())
	}
	fi, err := os.Stat(files[0])
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("the file: %v, %v", fi.Mode(), err)
	}
	var got []tried
	b, _ := os.ReadFile(files[0])
	if err := json.Unmarshal(b, &got); err != nil || len(got) != 1 || len(got[0].Rows) != 2 || got[0].Rows[0].Would != "record, proven" || got[0].Rows[1].Would != "refused: "+domain.ReasonAuthority {
		t.Errorf("the file holds %s, %v", b, err)
	}
	if strings.Contains(out.String(), "replicas") {
		t.Error("his words are on the terminal")
	}
	governed(t, home, reading(10, 99), 60)
	if err := harvestTry(context.Background(), home, t.TempDir(), trans, []string{"--brain", srv.URL}, &out); err == nil || len(prompts) != 1 {
		t.Errorf("held, it asked anyway: %v", err)
	}
	if err := harvestTry(context.Background(), home, t.TempDir(), trans, []string{"--limit", fmt.Sprint(harvestTryMost + 1)}, &out); err == nil {
		t.Error("a limit over the most was taken")
	}
}

// The switch says once, before its first pass, what leaves the machine, and
// again when it was off in between. The manual says the same words.
func TestTheSwitchSaysWhatLeaves(t *testing.T) {
	home := t.TempDir()
	real := harvestEngine
	defer func() { harvestEngine = real }()
	harvestEngine = func(string, string, config.Harvest, func(harvest.Usage)) (harvest.Extractor, error) {
		return engineFunc(func(string) string { return `{"rows":[]}` }), nil
	}
	var out bytes.Buffer
	loop := harvestLoop(home, home, home, nil, nil, slog.New(slog.NewTextHandler(&out, nil)))
	off := strings.Replace(harvestOn, "true", "false", 1)
	for i, c := range []struct {
		block string
		said  int
	}{{off, 0}, {harvestOn, 1}, {harvestOn, 1}, {off, 1}, {harvestOn, 2}} {
		harvestConfig(t, home, home, c.block)
		if on, err := loop.Enabled(); err != nil || on != (c.block == harvestOn) {
			t.Fatalf("look %d: %v, %v", i, on, err)
		}
		if n := strings.Count(out.String(), harvestLeaves); n != c.said {
			t.Errorf("look %d: said %d times, want %d: %s", i, n, c.said, out.String())
		}
	}
	readme, err := os.ReadFile("../../docs/memory.md")
	if err != nil || !strings.Contains(string(readme), harvestLeaves) {
		t.Errorf("docs/memory.md does not say what leaves: %v", err)
	}
}

// A try's file holds whole typed turns: it is gone after a week, and nothing
// beside it is.
func TestTryFilesAreGoneAfterAWeek(t *testing.T) {
	home, now := t.TempDir(), time.Now()
	dir := config.HarvestDir(home)
	for name, age := range map[string]time.Duration{"try-20261201T000000Z.json": 8 * 24 * time.Hour, "try-20261220T000000Z.json": 6 * 24 * time.Hour, "ledger.json": 90 * 24 * time.Hour} {
		if err := config.WriteSecret(filepath.Join(dir, name), []byte("{}")); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(filepath.Join(dir, name), now.Add(-age), now.Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	// The loop looks before every pass, with the switch off too.
	harvestConfig(t, home, home, strings.Replace(harvestOn, "true", "false", 1))
	loop := harvestLoop(home, home, home, nil, nil, slog.New(slog.DiscardHandler))
	if on, err := loop.Enabled(); on || err != nil {
		t.Fatalf("anchor: the switch is off: %v, %v", on, err)
	}
	left, _ := filepath.Glob(filepath.Join(dir, "*"))
	for i := range left {
		left[i] = filepath.Base(left[i])
	}
	if want := []string{"ledger.json", "try-20261220T000000Z.json"}; !slices.Equal(left, want) {
		t.Errorf("left %v, want %v", left, want)
	}
}
