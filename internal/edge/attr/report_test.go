package attr_test

import (
	"io"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/attr"
)

// A diff within tolerance over a few calls says nothing about the rest:
// under 95% attributed fails, whatever the diff.
func TestReportGatesCoverage(t *testing.T) {
	rep := func(attributed int64) attr.Report {
		r := attr.Report{Calls: 100, Attributed: attributed, Input: 1000}
		r.N[domain.CtxSystem] = 1000
		return r
	}
	if err := rep(94).Check(io.Discard); err == nil || !strings.Contains(err.Error(), "94.00% of calls") {
		t.Fatalf("94/100: %v", err)
	}
	if err := rep(95).Check(io.Discard); err != nil {
		t.Fatalf("95/100: %v", err)
	}
	if err := rep(0).Check(io.Discard); err == nil {
		t.Fatal("0/100 passed")
	}
}

// The brain read counts every call of a run, so the gate holds there too.
func TestFromRunsCountsUnattributedCalls(t *testing.T) {
	runs := []api.AgentRun{
		{Tokens: api.Tokens{Ctx: &api.CtxTotals{Calls: 1, TotalCalls: 3, Input: 100, Classes: map[string]int64{"system": 100}}}},
		{Tokens: api.Tokens{Ctx: &api.CtxTotals{TotalCalls: 97}}},
		{},
	}
	rep := attr.FromRuns(runs)
	if rep.Calls != 100 || rep.Attributed != 1 || rep.Check(io.Discard) == nil {
		t.Fatalf("%+v", rep)
	}
}

// TE-01b: the report lists calls per harness version (unknown for the rest)
// and the share's min, p1, p5 and median.
func TestReportPrintsProvenance(t *testing.T) {
	r := attr.Report{Calls: 200, Attributed: 200, Input: 100, Versions: map[string]int64{"2.1.345": 150, "2.1.339": 40}}
	r.N[domain.CtxSystem] = 100
	r.Resolved[3], r.Resolved[30], r.Resolved[60], r.Resolved[90], r.Resolved[100] = 1, 9, 80, 60, 50
	var out strings.Builder
	if err := r.Check(&out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"harness 2.1.339=40 2.1.345=150 unknown=10\n", "resolved min=3% p1=30% p5=30% median=90%\n"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, out.String())
		}
	}
	runs := []api.AgentRun{
		{Tokens: api.Tokens{Ctx: &api.CtxTotals{Calls: 2, TotalCalls: 3, Versions: map[string]int64{"2.1.345": 3}, Resolved: map[int]int64{50: 2}}}},
		{Tokens: api.Tokens{Ctx: &api.CtxTotals{Calls: 1, TotalCalls: 1, Versions: map[string]int64{"2.1.345": 1}, Resolved: map[int]int64{50: 1, 999: 7}}}},
	}
	if got := attr.FromRuns(runs); got.Versions["2.1.345"] != 4 || got.Resolved[50] != 3 {
		t.Fatalf("FromRuns %+v", got)
	}
}
