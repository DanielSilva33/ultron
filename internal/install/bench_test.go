package install

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTooSlow(t *testing.T) {
	const ms = time.Millisecond
	for _, c := range []struct {
		p95    time.Duration
		others []time.Duration
		want   bool
	}{
		{15 * ms, nil, false},
		{16 * ms, nil, true},                       // nothing to compare with
		{14 * ms, []time.Duration{5 * ms}, false},  // slower, within the budget
		{40 * ms, []time.Duration{35 * ms}, false}, // a loaded host
		{36 * ms, []time.Duration{30 * ms}, false}, // exactly 20%
		{37 * ms, []time.Duration{30 * ms}, true},
		{36 * ms, []time.Duration{30 * ms, 25 * ms}, true}, // the fastest one kept
		{36 * ms, []time.Duration{25 * ms, 30 * ms}, true},
	} {
		if got := tooSlow(c.p95, c.others...); got != c.want {
			t.Errorf("tooSlow(%s, %s) = %v", c.p95, c.others, got)
		}
	}
}

// The slow stub sleeps 300 ms in its hook: over the budget on any host.
func TestInstallComparesTheHookWithTheCurrentBinary(t *testing.T) {
	r := newRepo(t)
	in := installer(r, t.TempDir())
	var out strings.Builder
	c := Checker{Setup: setup, Bench: 3, Current: in.Bin, Out: &out}
	good := r.commit("")
	in.must(t)
	in.Check = c.Check

	slow := r.commit("slow")
	_, err := in.Run(t.Context())
	if err == nil || !strings.Contains(err.Error(), "too slow: hook p95 3") || !strings.Contains(err.Error(), "current binary ") {
		t.Fatalf("a slow hook against a fast current one: %v", err)
	}
	wantLinks(t, in.Layout, good, "")

	// Slow against slow is the host's load, not the build's.
	in.Check = Checker{Setup: setup, Out: &out}.Check
	in.must(t)
	in.Check = c.Check
	r.write("other", "x")
	next := r.commit("slow")
	in.must(t)
	wantLinks(t, in.Layout, next, slow)
	if !strings.Contains(out.String(), "ok hook p95 3") {
		t.Fatalf("the accepted build's time is not printed:\n%s", out.String())
	}
}

// A current binary that does not run is an update: the budget decides.
func TestBenchWithACurrentThatDoesNotRun(t *testing.T) {
	r := newRepo(t)
	in := installer(r, t.TempDir())
	r.commit("slow")
	in.Check = Checker{Setup: setup, Bench: 1, Current: "/usr/bin/false", Out: in.Out}.Check
	if _, err := in.Run(t.Context()); err == nil || !strings.Contains(err.Error(), "too slow: ") || !strings.Contains(err.Error(), "the current binary does not run") ||
		strings.Contains(err.Error(), "rounds") {
		t.Errorf("%v", err)
	}
}

func TestFirstVerdict(t *testing.T) {
	const ms = time.Millisecond
	for p95, want := range map[time.Duration][2]bool{ // over, refused
		15 * ms: {false, false}, 16 * ms: {true, false}, 21 * ms: {true, false}, 60 * ms: {true, false}, 61 * ms: {true, true},
	} {
		if over, refused := firstVerdict(p95); over != want[0] || refused != want[1] {
			t.Errorf("firstVerdict(%s) = %v, %v", p95, over, refused)
		}
	}
}

// With nothing to compare with, the best of three rounds counts, and only a
// hook over four times the budget stops the install. Both say how to go on.
func TestFirstInstallOnABusyMac(t *testing.T) {
	dir := t.TempDir()
	bin, count := filepath.Join(dir, "ultron"), filepath.Join(dir, "count")
	// Each round is one run that warms up and one that is timed.
	stub := func(busy string) {
		if err := errors.Join(os.WriteFile(count, nil, 0o600), os.WriteFile(bin, []byte(`#!/bin/sh
[ "$1" = hook ] || exit 0
echo x >>'`+count+`'
[ $(wc -l <'`+count+`') -gt `+busy+` ] || exec sleep 0.3
`), 0o755)); err != nil {
			t.Fatal(err)
		}
	}
	c := Checker{Setup: setup, Bench: 1, Command: "go run ./cmd/ultron"}
	const way = "`go run ./cmd/ultron doctor --hook-bench 200`"

	stub("4")
	p95, refused, said, err := c.firstBench(t.Context(), bin)
	if err != nil || refused || p95 >= 300*time.Millisecond {
		t.Errorf("two busy rounds and a quiet one: %s %v %v, %s", p95, refused, err, said)
	}
	stub("99")
	p95, refused, said, err = c.firstBench(t.Context(), bin)
	if err != nil || !refused || p95 < 300*time.Millisecond || !strings.Contains(said, "hook p95 3") || !strings.Contains(said, "best of 3 rounds") ||
		!strings.Contains(said, "busy Mac") || !strings.Contains(said, way) {
		t.Errorf("busy all the time: %s %v %v, %s", p95, refused, err, said)
	}
	if n, _ := os.ReadFile(count); strings.Count(string(n), "x") != 6 {
		t.Errorf("runs of the hook: %d, want 3 rounds of 2", strings.Count(string(n), "x"))
	}
	if said := c.firstWords(21*time.Millisecond, 3); !strings.Contains(said, "hook p95 21ms") || !strings.Contains(said, "busy Mac") || !strings.Contains(said, way) {
		t.Errorf("over the budget and taken: %s", said)
	}

	r := newRepo(t)
	in := installer(r, t.TempDir())
	r.commit("slow")
	c.Out = in.Out
	in.Check = c.Check
	if _, err := in.Run(t.Context()); err == nil || !strings.Contains(err.Error(), "too slow: hook p95 3") || !strings.Contains(err.Error(), way) {
		t.Errorf("a first install with a slow hook: %v", err)
	}
}

// ULT-C3 L3: each step is within 20% of the last; the fastest version kept
// still ends the series. The hook sleeps for its whole time, so the numbers
// hold on a busy host.
func TestSmallStepsDoNotAddUp(t *testing.T) {
	l := Layout{Root: t.TempDir()}
	add := func(sleep string) string {
		t.Helper()
		if err := os.MkdirAll(l.staging(), 0o755); err != nil {
			t.Fatal(err)
		}
		bin := filepath.Join(l.staging(), binName)
		if err := os.WriteFile(bin, []byte("#!/bin/sh\n[ \"$1\" != hook ] || exec sleep "+sleep+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return bin
	}
	c := Checker{Setup: setup, Bench: 1, Out: io.Discard}
	red := strings.Repeat("f", 40)
	add("0")
	if err := l.seal(l.staging(), Manifest{ID: red, HookP95: time.Millisecond, Red: "does nothing"}); err != nil {
		t.Fatal(err)
	}
	var installed []string
	for i, sleep := range []string{"0.500", "0.560", "0.627", "0.702"} { // +12% each
		id := strings.Repeat(string("abcd"[i]), 40)
		bin := add(sleep)
		best, err := l.Fastest()
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 && best != "" {
			t.Fatalf("a red version is the measure: %s", best)
		}
		if i > 0 && best != l.Binary(installed[0]) {
			t.Fatalf("the fastest is %s, want the first one", best)
		}
		var cur string
		if i > 0 {
			cur = l.Binary(installed[i-1])
		}
		p95, slow, said, err := c.bench(t.Context(), bin, cur, best)
		if err != nil {
			t.Fatal(err)
		}
		if slow && i > 0 {
			if i == 1 || !strings.Contains(said, "fastest one kept") {
				t.Fatalf("step %d refused: %s", i, said)
			}
			return
		}
		if err := l.seal(l.staging(), Manifest{ID: id, HookP95: p95}); err != nil {
			t.Fatal(err)
		}
		installed = append(installed, id)
	}
	t.Fatal("three steps of 12% were all taken")
}

// The time an install measured is what a later one picks the fastest by.
func TestInstallKeepsTheHookTime(t *testing.T) {
	r := newRepo(t)
	in := installer(r, t.TempDir())
	in.Check = func(context.Context, string, string) (time.Duration, error) { return 7 * time.Millisecond, nil }
	sha := r.commit("")
	in.must(t)
	if best, err := in.Fastest(); err != nil || best != in.Binary(sha) {
		t.Fatalf("fastest %q, %v", best, err)
	}
	if m, err := in.manifest(sha); err != nil || m.HookP95 != 7*time.Millisecond {
		t.Fatalf("manifest %+v, %v", m, err)
	}
}
