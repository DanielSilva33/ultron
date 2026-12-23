package install

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge"
)

// HookP95Budget is what one hook may cost Claude Code, process start included.
const HookP95Budget = 15 * time.Millisecond

// tooSlow is the install's rule: over the budget and more than 20% slower
// than one of the others in the same minutes. Over the budget alone is a
// loaded host; where the others do not run, the budget decides.
func tooSlow(p95 time.Duration, others ...time.Duration) bool {
	return p95 > HookP95Budget &&
		(len(others) == 0 || slices.ContainsFunc(others, func(o time.Duration) bool { return p95*5 > o*6 }))
}

// Fastest is the kept binary with the lowest hook time at its install, ""
// when none has one: next to the current binary alone, each install could be
// 20% slower than the last. A red one is left out, it may be fast because it
// does nothing.
func (l Layout) Fastest() (string, error) {
	vs, err := l.List()
	if err != nil {
		return "", err
	}
	vs = slices.DeleteFunc(vs, func(v Version) bool { return v.HookP95 <= 0 || v.Red != "" })
	if len(vs) == 0 {
		return "", nil
	}
	return l.Binary(slices.MinFunc(vs, func(a, b Version) int { return cmp.Compare(a.HookP95, b.HookP95) }).ID), nil
}

type benched struct {
	bin, home string
	wall      []time.Duration
}

// bench times Bench hook processes of bin, of current and of best, taking
// turns, so a busy moment falls on all. said has the numbers.
func (c Checker) bench(ctx context.Context, bin, current, best string) (p95 time.Duration, slow bool, said string, err error) {
	b, err := c.warm(ctx, bin)
	if err != nil {
		return 0, false, "", err
	}
	defer os.RemoveAll(b.home)
	runs, names := []*benched{b}, []string{"hook p95"}
	said = "no current binary to compare with"
	add := func(path, name string) {
		r, err := c.warm(ctx, path)
		if err != nil {
			said = "the " + name + " does not run"
			return
		}
		runs, names = append(runs, r), append(names, name)
	}
	if current != "" {
		add(current, "current binary")
	}
	if best != "" && !sameFile(best, current) && !sameFile(best, bin) {
		add(best, "fastest one kept")
	}
	defer func() {
		for _, r := range runs[1:] {
			os.RemoveAll(r.home)
		}
	}()
	payloads := edge.BenchPayloads()
	for n := range c.Bench {
		for _, r := range runs {
			t0 := time.Now()
			if err := r.hook(ctx, payloads[n%len(payloads)]); err != nil {
				return 0, false, "", fmt.Errorf("hook run %d of %s: %w", n+1, r.bin, err)
			}
			r.wall = append(r.wall, time.Since(t0))
		}
	}
	var others []time.Duration
	var parts []string
	for i, r := range runs {
		d := p95Of(r.wall)
		parts = append(parts, names[i]+" "+d.String())
		if i > 0 {
			others = append(others, d)
		}
	}
	if len(others) == 0 {
		parts = append(parts, said)
	}
	p95 = p95Of(b.wall)
	return p95, tooSlow(p95, others...), fmt.Sprintf("%s, budget %s", strings.Join(parts, ", "), HookP95Budget), nil
}

const (
	firstRounds = 3 // of the bench, while it is over the budget
	firstTimes  = 4 // the budget that a first install may cost
)

// firstBench is the bench of an install with no version to compare with,
// where a slow build and a busy Mac look the same. The best round counts.
func (c Checker) firstBench(ctx context.Context, bin string) (p95 time.Duration, refused bool, said string, err error) {
	for n := 1; ; n++ {
		p, _, _, err := c.bench(ctx, bin, "", "")
		if err != nil {
			return 0, false, "", err
		}
		if n == 1 || p < p95 {
			p95 = p
		}
		if over, refused := firstVerdict(p95); !over || n == firstRounds {
			return p95, refused, c.firstWords(p95, n), nil
		}
	}
}

func firstVerdict(p95 time.Duration) (over, refused bool) {
	return p95 > HookP95Budget, p95 > firstTimes*HookP95Budget
}

func (c Checker) firstWords(p95 time.Duration, rounds int) string {
	said := fmt.Sprintf("hook p95 %s, no version to compare with, budget %s", p95, HookP95Budget)
	over, refused := firstVerdict(p95)
	if rounds > 1 {
		said += fmt.Sprintf(", best of %d rounds", rounds)
	}
	measure := fmt.Sprintf("`%s doctor --hook-bench 200` measures it again", cmp.Or(c.Command, "ultron"))
	switch {
	case refused:
		said += ". A busy Mac can do this: " + measure + "; when it is quiet, run the install again"
	case over:
		said += ". That is slow, and a busy Mac does this, so the install goes on: " + measure
	}
	return said
}

func sameFile(a, b string) bool {
	x, err := os.Stat(a)
	if err != nil {
		return false
	}
	y, err := os.Stat(b)
	return err == nil && os.SameFile(x, y)
}

// warm gives bin a home of its own, since the hook cache in it is the
// binary's, and runs it once: a first run costs more.
func (c Checker) warm(ctx context.Context, bin string) (*benched, error) {
	home, err := c.scratch()
	if err != nil {
		return nil, err
	}
	b := &benched{bin: bin, home: home}
	cmd := command(ctx, bin, "doctor", "--config")
	cmd.Dir, cmd.Env = home, scratchEnv(home)
	if _, err = output(cmd); err == nil {
		err = b.hook(ctx, edge.BenchPayloads()[0])
	}
	if err != nil {
		os.RemoveAll(home)
		return nil, err
	}
	return b, nil
}

func (b *benched) hook(ctx context.Context, payload []byte) error {
	ctx, cancel := context.WithTimeout(ctx, childTimeout)
	defer cancel()
	cmd := command(ctx, b.bin, "hook")
	cmd.Dir, cmd.Env, cmd.Stdin = b.home, scratchEnv(b.home), bytes.NewReader(payload)
	return cmd.Run()
}

func p95Of(ds []time.Duration) time.Duration {
	s := slices.Sorted(slices.Values(ds))
	return s[(len(s)*95+99)/100-1].Round(10 * time.Microsecond)
}
