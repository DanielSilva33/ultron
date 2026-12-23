package attr

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

// Tolerance is the bar of the split: the classes sum to within 5% of the input.
const Tolerance = 0.05

// MinCoverage is the share of a session's calls that must be attributed: a
// diff over a few calls says nothing about the rest.
const MinCoverage = 0.95

// Report sums a session's attribution for `ultron doctor --attribution`.
type Report struct {
	Calls, Attributed, Input int64 // Input of the attributed calls only
	N                        [domain.NumCtxClasses]int64
	Versions                 map[string]int64 // calls per harness version
	Misses                   map[string]int   // dry run only: why calls stayed unattributed
	Resolved                 [101]int64       // calls by percent of hashes resolved (brain: chain; dry run: all gated)
}

// Check prints the per-class totals and fails above the tolerance, or when
// under MinCoverage of the calls are attributed (none included: a check with
// nothing to compare must not pass).
func (t Report) Check(out io.Writer) error {
	var sum int64
	for i, n := range t.N {
		sum += n
		fmt.Fprintf(out, "%-12s %12d %6.2f%%\n", domain.CtxClassNames[i], n, 100*share(n, t.Input))
	}
	diff := share(sum-t.Input, t.Input)
	fmt.Fprintf(out, "classes=%d input=%d diff=%+.2f%% attributed=%d/%d\n", sum, t.Input, 100*diff, t.Attributed, t.Calls)
	t.printVersions(out)
	for _, k := range slices.Sorted(maps.Keys(t.Misses)) {
		fmt.Fprintf(out, "unattributed %s=%d\n", k, t.Misses[k])
	}
	if q, ok := percentiles(t.Resolved); ok {
		fmt.Fprintf(out, "resolved min=%d%% p1=%d%% p5=%d%% median=%d%%\n", q[0], q[1], q[2], q[3])
	}
	cov := share(t.Attributed, t.Calls)
	switch {
	case t.Attributed == 0:
		return errors.New("attribution: no attributed call")
	case cov < MinCoverage:
		return fmt.Errorf("attribution: %.2f%% of calls attributed, under %.0f%%", 100*cov, 100*MinCoverage)
	case diff > Tolerance || diff < -Tolerance:
		return fmt.Errorf("attribution: classes differ from input by %+.2f%%", 100*diff)
	}
	return nil
}

// printVersions lists the calls per harness version; calls with none are
// unknown (shipped before the version was, or an invalid version).
func (t Report) printVersions(out io.Writer) {
	known := int64(0)
	fmt.Fprint(out, "harness")
	for _, v := range slices.Sorted(maps.Keys(t.Versions)) {
		known += t.Versions[v]
		fmt.Fprintf(out, " %s=%d", v, t.Versions[v])
	}
	if t.Calls > known {
		fmt.Fprintf(out, " unknown=%d", t.Calls-known)
	}
	fmt.Fprintln(out)
}

// percentiles reads min, p1, p5 and the median off a percent histogram.
func percentiles(h [101]int64) (q [4]int, ok bool) {
	var n int64
	for _, c := range h {
		n += c
	}
	if n == 0 {
		return q, false
	}
	q = [4]int{-1, -1, -1, -1}
	var seen int64
	for i, c := range h {
		seen += c
		if q[0] < 0 && c > 0 {
			q[0] = i
		}
		if q[1] < 0 && seen*100 >= n {
			q[1] = i
		}
		if q[2] < 0 && seen*20 >= n {
			q[2] = i
		}
		if q[3] < 0 && seen*2 >= n {
			q[3] = i
		}
	}
	return q, true
}

func share(n, of int64) float64 {
	if of == 0 {
		return 0
	}
	return float64(n) / float64(of)
}

// FromRuns sums the attributed calls of a session's runs.
func FromRuns(runs []api.AgentRun) Report {
	var t Report
	for _, r := range runs {
		c := r.Tokens.Ctx
		if c == nil {
			continue
		}
		t.Calls += c.TotalCalls
		t.Attributed += c.Calls
		t.Input += c.Input
		for i, name := range domain.CtxClassNames {
			t.N[i] += c.Classes[name]
		}
		for v, n := range c.Versions {
			if t.Versions == nil {
				t.Versions = map[string]int64{}
			}
			t.Versions[v] += n
		}
		for pct, n := range c.Resolved {
			if pct >= 0 && pct < len(t.Resolved) {
				t.Resolved[pct] += n
			}
		}
	}
	return t
}
