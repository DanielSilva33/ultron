package governor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
)

var t0 = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

func at(d time.Duration) *time.Time { t := t0.Add(d); return &t }

func fullState() State {
	return State{
		WrittenAt: t0,
		Meter: &Meter{SampledAt: t0.Add(-time.Minute), Windows: []Window{
			{Minutes: FiveHours, Utilization: 41.5, ResetsAt: at(2 * time.Hour)},
			{Minutes: SevenDays, Utilization: 12, ResetsAt: at(72 * time.Hour)},
		}},
		Board: &Board{Agents: []Agent{{ID: "a1", Item: "ULT-1"}}, Items: []string{"ULT-1"}},
	}
}

func TestWriteIsPrivateAtomicAndRoundTrips(t *testing.T) {
	path := StatePath(t.TempDir())
	want := fullState()
	for i := 0; i < 2; i++ { // the second write replaces the first
		if err := Write(path, want); err != nil {
			t.Fatal(err)
		}
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %o, want 600", fi.Mode().Perm())
	}
	names, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "*"))
	hidden, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".*"))
	if len(names) != 1 || len(hidden) != 0 {
		t.Errorf("the rename left files behind: %v %v", names, hidden)
	}
	got, fail := Load(path, t0.Add(time.Minute))
	if fail != "" {
		t.Fatalf("fail %q", fail)
	}
	want.V = StateVersion
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("round trip\n got %+v\nwant %+v", *got, want)
	}
}

func TestLoadNamesWhyAStateIsNotUsed(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	fresh := `"written_at":"2026-12-22T12:00:00Z"`
	locked := write("locked.json", `{"v":1,`+fresh+`}`)
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, path string
		now        time.Time
		fail       string
		state      bool
	}{
		{"fresh", write("ok.json", `{"v":1,`+fresh+`}`), t0, "", true},
		{"at the age limit", write("edge.json", `{"v":1,`+fresh+`}`), t0.Add(MaxAge), "", true},
		{"missing", filepath.Join(dir, "none.json"), t0, FailMissing, false},
		{"unreadable", locked, t0, FailUnreadable, false},
		{"a directory", dir, t0, FailUnreadable, false},
		{"malformed", write("bad.json", `{"v":1,`), t0, FailMalformed, false},
		{"no version", write("v0.json", `{`+fresh+`}`), t0, FailMalformed, false},
		{"no time", write("notime.json", `{"v":1}`), t0, FailMalformed, false},
		{"newer version", write("v2.json", `{"v":2,`+fresh+`}`), t0, FailNewer, true},
		{"stale", write("stale.json", `{"v":1,`+fresh+`}`), t0.Add(MaxAge + time.Second), FailStale, true},
		{"from the future", write("future.json", `{"v":1,`+fresh+`}`), t0.Add(-2 * time.Minute), FailStale, true},
	} {
		st, fail := Load(c.path, c.now)
		if fail != c.fail || (st != nil) != c.state {
			t.Errorf("%s: fail %q state %v, want %q %v", c.name, fail, st != nil, c.fail, c.state)
		}
	}
}

type fakeBrain struct {
	runs    []api.AgentRun
	recent  []api.AgentRun
	asked   int // reads of the recent runs
	items   []api.Item
	cut     string
	runsErr error
	itemErr error
	gotRuns brainclient.RunsQuery
	states  []string // the item reads, by state
}

func (f *fakeBrain) ListRuns(_ context.Context, q brainclient.RunsQuery) ([]api.AgentRun, error) {
	if !q.Live {
		f.asked++
		return f.recent, nil
	}
	f.gotRuns = q
	return f.runs, f.runsErr
}

func (f *fakeBrain) Items(_ context.Context, q brainclient.ItemsQuery) ([]api.Item, string, error) {
	f.states = append(f.states, q.State)
	var out []api.Item
	for _, it := range f.items {
		if q.State == "" || it.State == q.State {
			out = append(out, it)
		}
	}
	if q.State == "" {
		return out, "limit", f.itemErr // cut: allowed for the projects
	}
	return out, f.cut, f.itemErr
}

func TestWriterPass(t *testing.T) {
	item := "ULT-7"
	board := func() *fakeBrain {
		return &fakeBrain{
			runs: []api.AgentRun{
				{ID: "s1", Agent: "main", Kind: "main"},
				{ID: "a2", Agent: "backend-dev", Kind: "subagent", Item: &item, StartedAt: t0},
				{ID: "a3", Agent: "backend-dev", Kind: "subagent"},
				{ID: "", Kind: "subagent"},
			},
			recent: []api.AgentRun{
				{ID: "a2", Kind: "subagent", StartedAt: t0},
				{ID: "a1", Agent: "qa-verifier", Kind: "subagent", EndedAt: at(-time.Hour)},
				{ID: "s0", Agent: "main", Kind: "main", EndedAt: at(-time.Hour)},
			},
			items: []api.Item{{ID: "ULT-9", State: "review", ProjectSlug: "ultron"}, {ID: "ULT-7", State: "running", ProjectSlug: "ultron"},
				{ID: "D-1", State: "landing", ProjectSlug: "demo-app"}, {ID: "D-2", State: "watching", ProjectSlug: "demo-app"}, {ID: "D-3", State: "blocked", ProjectSlug: "demo-app"},
				{ID: "D-4", State: "ready", ProjectSlug: "demo-app"}, {ID: "D-5", State: "done", ProjectSlug: "old-app"}},
		}
	}
	meter := fullState().Meter
	for _, c := range []struct {
		name  string
		brain func() Reads
		want  *Board
		err   bool
	}{
		{"all read", func() Reads { return board() },
			&Board{Agents: []Agent{{ID: "a2", Item: "ULT-7", StartedAt: t0}, {ID: "a3"}}, Items: []string{"D-1", "D-2", "D-3", "ULT-7", "ULT-9"}, Projects: []string{"demo-app", "old-app", "ultron"}, Done: []Agent{{ID: "a1", EndedAt: at(-time.Hour)}}}, false},
		{"nothing live", func() Reads { return &fakeBrain{} }, &Board{Agents: []Agent{}, Items: []string{}}, false},
		{"no token", func() Reads { return nil }, nil, true},
		{"runs fail", func() Reads { b := board(); b.runsErr = errors.New("down"); return b }, nil, true},
		{"items fail", func() Reads { b := board(); b.itemErr = errors.New("down"); return b }, nil, true},
		{"items cut", func() Reads { b := board(); b.cut = "limit"; return b }, nil, true},
	} {
		path := StatePath(t.TempDir())
		w := &Writer{Path: path, Brain: c.brain, Now: func() time.Time { return t0 },
			Meter: func() *Meter { return meter }}
		if err := w.Pass(context.Background()); (err != nil) != c.err {
			t.Errorf("%s: err %v, want error %v", c.name, err, c.err)
		}
		st, fail := Load(path, t0)
		if fail != "" {
			t.Fatalf("%s: the state was not written: %s", c.name, fail)
		}
		if !reflect.DeepEqual(st.Board, c.want) {
			t.Errorf("%s: board %+v, want %+v", c.name, st.Board, c.want)
		}
		// What is local is written whatever the brain said.
		if !reflect.DeepEqual(st.Meter, meter) || !st.WrittenAt.Equal(t0) {
			t.Errorf("%s: meter %+v at %s", c.name, st.Meter, st.WrittenAt)
		}
	}
	b := board()
	w := &Writer{Path: StatePath(t.TempDir()), Brain: func() Reads { return b }}
	if err := w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !b.gotRuns.Live || strings.Join(b.states, ",") != "running,review,landing,watching,blocked," {
		t.Errorf("asked runs %+v items %q, want live runs and the worked states, then every item once", b.gotRuns, b.states)
	}
	st, _ := Load(w.Path, time.Now())
	if st == nil || st.Meter != nil {
		t.Errorf("no meter source: %+v", st)
	}
}

// The recent runs are read when a run leaves the live list, and once a
// minute, not on every pass.
func TestWriterReadsFinishedRunsWhenTheLiveListChanges(t *testing.T) {
	b := &fakeBrain{runs: []api.AgentRun{{ID: "a2", Kind: "subagent"}}}
	now := t0
	w := &Writer{Path: StatePath(t.TempDir()), Brain: func() Reads { return b }, Now: func() time.Time { return now }}
	pass := func(want int, why string) {
		t.Helper()
		if err := w.Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
		if b.asked != want {
			t.Errorf("%s: %d reads of the recent runs, want %d", why, b.asked, want)
		}
	}
	pass(1, "first pass")
	now = now.Add(5 * time.Second)
	pass(1, "nothing changed")
	b.runs, b.recent = nil, []api.AgentRun{{ID: "a2", Kind: "subagent", EndedAt: at(0)}}
	now = now.Add(5 * time.Second)
	pass(2, "a2 ended")
	if st, _ := Load(w.Path, now); st == nil || len(st.Board.Done) != 1 || st.Board.Done[0].ID != "a2" {
		t.Errorf("done: %+v", st)
	}
	now = now.Add(time.Minute)
	pass(3, "a minute later")
}

// status prints the reason: its number is the limit the rules use.
func TestUnusedOldNamesTheLimit(t *testing.T) {
	m := Meter{SampledAt: t0.Add(-MeterMaxAge - time.Second)}
	want := fmt.Sprintf("older than %v minutes, with no usable reset time", MeterMaxAge.Minutes())
	if got := m.Unused(Window{Minutes: FiveHours}, t0); got != want {
		t.Errorf("%q, want %q", got, want)
	}
}
