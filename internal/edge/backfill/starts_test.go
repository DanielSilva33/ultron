package backfill

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
)

func TestPlanStartsHoldsAMoveAgainstTheBirthTime(t *testing.T) {
	const s, m, h = time.Second, time.Minute, time.Hour
	t0 := time.Date(2026, 12, 22, 5, 0, 0, 0, time.UTC)
	none := time.Duration(-1 << 62)
	for name, c := range map[string]struct {
		by     string
		birth  time.Duration // from the stored start; the move is one hour
		kept   bool
		doubts string
	}{
		"a slow first call":            {api.StartByUsage, 0, true, ""},
		"stored, at the bound":         {api.StartByUsage, 5 * s, true, ""},
		"stored, before it":            {api.StartByHook, -5 * s, true, ""},
		"past the bound":               {api.StartByUsage, 6 * s, false, DoubtBirth},
		"older than the stored start":  {api.StartByHook, -6 * s, false, DoubtBirth},
		"the hook's start":             {api.StartByHook, h - 5*s, false, ""},
		"a launch before the hook's":   {api.StartByHook, h - 6*s, false, DoubtBirth},
		"a launch after the hook's":    {api.StartByHook, h + 6*s, false, DoubtBirth},
		"the call's launch":            {api.StartByUsage, h - 2*m, false, ""},
		"a launch long before a call":  {api.StartByUsage, h - 2*m - s, false, DoubtBirth},
		"a launch after the call":      {api.StartByUsage, h + 6*s, false, DoubtBirth},
		"no birth time":                {api.StartByUsage, none, false, ""},
		"no birth time, a hook's move": {api.StartByHook, none, false, ""},
	} {
		births := map[string]time.Time{"other": t0}
		if c.birth != none {
			births["a"] = t0.Add(c.birth)
		}
		p := PlanStarts(api.RunStarts{Right: 3, Inherited: []string{"a"},
			Fixes: []api.StartFix{{Run: "a", From: t0, To: t0.Add(h), By: c.by, Called: true}}}, births, nil, true)
		if len(p.Kept)+len(p.Moves) != 1 || (len(p.Kept) == 1) != c.kept || p.Right != 3 {
			t.Errorf("%s: %+v", name, p)
			continue
		}
		if c.kept {
			continue
		}
		if got := strings.Join(p.Moves[0].Doubts, ","); got != c.doubts || p.Doubtful != min(len(c.doubts), 1) {
			t.Errorf("%s: doubts %q (%d), want %q", name, got, p.Doubtful, c.doubts)
		}
		if (p.NotChecked == 1) != (c.birth == none) || (p.Moves[0].Birth == nil) != (c.birth == none) || p.NotChecked+p.Agree+p.Differ != 1 {
			t.Errorf("%s: %+v", name, p)
		}
	}
}

func TestPlanStartsSettlesALook(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 5, 0, 0, 0, time.UTC)
	to := t0.Add(3 * time.Minute)
	p := PlanStarts(api.RunStarts{Right: 1, Looks: []api.StartLook{{Run: "slow", From: t0, To: &to}, {Run: "off", From: t0, To: &to}, {Run: "gone", From: t0}}},
		map[string]time.Time{"slow": t0.Add(time.Second), "off": to}, []string{"slow"}, false)
	if len(p.Settled) != 1 || p.Settled[0].Run != "slow" || !p.Settled[0].Named || len(p.Unknown) != 0 {
		t.Errorf("settled %+v, unknown %v", p.Settled, p.Unknown)
	}
	if p.Right != 2 || len(p.Looks) != 2 || p.Looks[0].Run != "off" || !p.Looks[0].Birth.Equal(to) || p.Looks[1].Birth != nil {
		t.Errorf("%+v", p)
	}
}

// touchBirth creates a transcript born at b: on APFS a modification time
// older than the birth time moves the birth time back to it.
func touchBirth(t *testing.T, path string, b time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, m := range []time.Time{b, b.Add(time.Hour)} { // it grew for an hour
		if err := os.Chtimes(path, m, m); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBirthsReadsWhenAFileWasCreated(t *testing.T) {
	root := t.TempDir()
	b := time.Date(2026, 12, 20, 5, 0, 0, 123456000, time.UTC)
	touchBirth(t, filepath.Join(root, "demo", "s1", "subagents", "agent-a1.jsonl"), b)
	touchBirth(t, filepath.Join(root, "demo", "s2", "subagents", "agent-a1.jsonl"), b.Add(time.Hour)) // a copy
	touchBirth(t, filepath.Join(root, "demo", "s1.jsonl"), b)
	if err := os.Symlink("nowhere", filepath.Join(root, "demo", "s1", "subagents", "agent-a2.jsonl")); err != nil {
		t.Fatal(err)
	}
	got, err := Births(root)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "darwin" {
		if len(got) != 0 {
			t.Errorf("a birth time was guessed: %v", got)
		}
		return
	}
	if len(got) != 1 || !got["a1"].Equal(b) {
		t.Errorf("%v, want a1 at %v", got, b)
	}
}

func TestBirthsRefusesARootThatIsNoFolder(t *testing.T) {
	root := t.TempDir()
	if got, err := Births(root); err != nil || len(got) != 0 {
		t.Errorf("an empty root: %v, %v", got, err)
	}
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(root, "typo"), file} {
		if _, err := Births(p); err == nil || !strings.Contains(err.Error(), "transcripts root") || !strings.Contains(err.Error(), p) {
			t.Errorf("%s: %v", p, err)
		}
	}
}

func TestPlanStartsNeverMovesARunToKeep(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 5, 0, 0, 0, time.UTC)
	fix := func(run string) api.StartFix {
		return api.StartFix{Run: run, From: t0, To: t0.Add(time.Hour), By: api.StartByUsage, Called: true}
	}
	p := PlanStarts(api.RunStarts{Fixes: []api.StartFix{fix("a"), fix("b"), fix("c")}, Looks: []api.StartLook{{Run: "l1", From: t0}, {Run: "l2", From: t0}}},
		map[string]time.Time{"c": t0}, []string{"a", "c", "l2", "typo"}, false)
	if len(p.Moves) != 1 || p.Moves[0].Run != "b" || len(p.Kept) != 2 || p.Kept[0].Kept != "--keep" || p.Kept[1].Kept != "birth agrees" {
		t.Errorf("%+v", p)
	}
	if len(p.Looks) != 2 || p.Looks[0].Named || !p.Looks[1].Named || strings.Join(p.Unknown, ",") != "typo" {
		t.Errorf("looks %+v, unknown %v", p.Looks, p.Unknown)
	}
}

// A brain that does not send `called` says nothing about a usage move: the
// call is where the new start comes from.
func TestPlanStartsDoubtsNoUsageMoveForItsCall(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 5, 0, 0, 0, time.UTC)
	for by, want := range map[string]string{api.StartByUsage: "", api.StartByHook: DoubtNoCall} {
		p := PlanStarts(api.RunStarts{Inherited: []string{"a"}, Fixes: []api.StartFix{{Run: "a", From: t0, To: t0.Add(time.Hour), By: by}}}, nil, nil, true)
		if got := strings.Join(p.Moves[0].Doubts, ","); got != want {
			t.Errorf("%s: doubts %q, want %q", by, got, want)
		}
	}
}

// The id is what a person agreed to write: the moves, their doubts and
// whether doubtful ones are among them.
func TestStartPlanIDCoversTheDoubts(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 5, 0, 0, 0, time.UTC)
	fix := func(run string, called bool) api.StartFix {
		return api.StartFix{Run: run, From: t0, To: t0.Add(time.Hour), By: api.StartByHook, Called: called}
	}
	res := api.RunStarts{Inherited: []string{"a", "b"}, Fixes: []api.StartFix{fix("a", true), fix("b", true)}}
	differs := map[string]time.Time{"b": t0.Add(time.Minute)}
	id := func(res api.RunStarts, births map[string]time.Time, doubtful bool) string {
		return PlanStarts(res, births, nil, doubtful).ID()
	}
	uncalled := api.RunStarts{Inherited: res.Inherited, Fixes: []api.StartFix{fix("a", true), fix("b", false)}}
	seen := map[string]string{}
	for name, got := range map[string]string{
		"sound":                  id(res, nil, false),
		"sound, --doubtful":      id(res, nil, true),
		"b differs":              id(res, differs, false),
		"b differs, --doubtful":  id(res, differs, true),
		"b uncalled, --doubtful": id(uncalled, nil, true),
		"b has both, --doubtful": id(uncalled, differs, true),
	} {
		if was, ok := seen[got]; ok {
			t.Errorf("%q and %q share the id %s", name, was, got)
		}
		seen[got] = name
	}
	if a, b := id(res, differs, false), id(uncalled, nil, false); a != b || !strings.HasPrefix(a, "1-") {
		t.Errorf("one move is written either way: %s, %s", a, b)
	}
}

func TestPlanStartsLeavesDoubtfulMovesOut(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 5, 0, 0, 0, time.UTC)
	res := api.RunStarts{Inherited: []string{"sound"}}
	for _, run := range []string{"own", "sound"} {
		res.Fixes = append(res.Fixes, api.StartFix{Run: run, From: t0, To: t0.Add(time.Hour), By: api.StartByHook, Called: true})
	}
	runs := func(rows []StartRow) (s string) {
		for _, r := range rows {
			s += r.Run + " "
		}
		return s
	}
	for doubtful, want := range map[bool][2]string{false: {"sound ", "own "}, true: {"own sound ", ""}} {
		p := PlanStarts(res, nil, nil, doubtful)
		if runs(p.Moves) != want[0] || runs(p.Skipped) != want[1] || p.Doubtful != 1 || p.NotChecked != 2 {
			t.Errorf("doubtful=%t: %+v", doubtful, p)
		}
	}
}
