package eval

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
)

// Table prints one line per ranker and subset, then pair deltas and gates.
func Table(w io.Writer, r *Result, subsets []string) {
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "RANKER\tSUBSET\tN\tR@5 [95% CI]\tFOUND IN THE ANSWER\tR@10\tR@20\tMRR@10\tSTALE\tLEAKS\tTOK p50/p95\tMS p50/p95\tCALLS")
	for _, rr := range r.Rankers {
		name := rr.Name
		if rr.Role == RoleBaseline {
			name += " (baseline)"
		}
		row(tw, name, "all", rr.Summary)
		for _, s := range subsets {
			if m, ok := rr.Subsets[s]; ok {
				row(tw, "", s, m)
			}
		}
	}
	tw.Flush()
	for _, rr := range r.Rankers {
		if d := rr.PTPairs; d != nil {
			fmt.Fprintf(w, "%s pt pairs: n=%d R@5 pt=%.2f en=%.2f delta=%+.1f pts (pt-only %d, en-only %d)\n",
				rr.Name, d.Pairs, d.PTRecallAt5, d.ENRecallAt5, d.DeltaPoints, d.PTOnly, d.ENOnly)
		}
	}
	for _, rr := range r.Rankers {
		if rr.Summary.OrderChecked == 0 {
			continue
		}
		parts := []string{fmt.Sprintf("all %.2f (n=%d)", rr.Summary.OrderRate, rr.Summary.OrderChecked)}
		for _, s := range subsets {
			if m, ok := rr.Subsets[s]; ok && m.OrderChecked > 0 {
				parts = append(parts, fmt.Sprintf("%s %.2f (n=%d)", s, m.OrderRate, m.OrderChecked))
			}
		}
		fmt.Fprintf(w, "%s right above wrong: %s\n", rr.Name, strings.Join(parts, ", "))
	}
	for _, rr := range r.Rankers {
		switch {
		case rr.Gate == nil:
		case rr.Gate.Pass:
			fmt.Fprintf(w, "%s gate: pass\n", rr.Name)
		default:
			fmt.Fprintf(w, "%s gate: FAIL %s\n", rr.Name, strings.Join(rr.Gate.Failures, "; "))
		}
	}
}

// inAnswer is the share of the labeled queries found in what a search prints,
// and the median tokens of that.
func (m Metrics) inAnswer() string {
	if m.InAnswer == nil {
		return "-"
	}
	return fmt.Sprintf("%.2f (%.0f tok)", m.InAnswer.Value, m.AnswerTokensMedian)
}

func row(w io.Writer, name, subset string, m Metrics) {
	stale, calls := "-", "-"
	if m.StaleChecked > 0 {
		stale = fmt.Sprintf("%.2f", m.StaleHitRate)
	}
	if c := m.Calls; c != nil {
		calls = fmt.Sprintf("%d/%d med %.0f", c.Answered, c.Asked, c.Median)
	}
	fmt.Fprintf(w, "%s\t%s\t%d\t%.2f [%.2f-%.2f]\t%s\t%.2f\t%.2f\t%.2f\t%s\t%d\t%.0f/%.0f\t%.2f/%.2f\t%s\n",
		name, subset, m.RecallAt5.N, m.RecallAt5.Value, m.RecallAt5.Lo, m.RecallAt5.Hi, m.inAnswer(),
		m.RecallAt10.Value, m.RecallAt20.Value, m.MRRAt10, stale, m.ScopeLeaks,
		m.TokensMedian, m.TokensP95, m.LatencyP50MS, m.LatencyP95MS, calls)
}

// Write stores the result as dir/<set>-<UTC stamp>.json, owner-only; it
// never overwrites an earlier run.
func Write(dir string, r *Result) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return "", err
	}
	stem := filepath.Join(dir, fmt.Sprintf("%s-%s", r.Set, r.StartedAt.Format("20060102T150405.000Z")))
	p := stem + ".json"
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	for n := 2; errors.Is(err, fs.ErrExist) && n < 100; n++ {
		p = fmt.Sprintf("%s-%d.json", stem, n)
		f, err = os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	}
	if err != nil {
		return "", err
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		f.Close()
		return "", err
	}
	return p, f.Close()
}

// ReadResult loads a result file.
func ReadResult(p string) (*Result, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	var r Result
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	return &r, nil
}

// Pick returns the named ranker, or the first one when name is empty.
func (r *Result) Pick(name string) (RankerResult, error) {
	if len(r.Rankers) == 0 {
		return RankerResult{}, errors.New("result has no rankers")
	}
	if name == "" {
		return r.Rankers[0], nil
	}
	for _, rr := range r.Rankers {
		if rr.Name == name {
			return rr, nil
		}
	}
	return RankerResult{}, fmt.Errorf("no ranker %q in result", name)
}

// Comparison is a paired R@5 comparison over the queries both runs share.
type Comparison struct {
	Common  int
	AOnly   []string // ids A hit at 5 and B missed
	BOnly   []string
	P       float64
	Verdict string // better | worse | noise, for A against B
}

// Compare runs a two-sided sign test on per-query hits at 5; a p under
// 0.05 names the side with more wins, anything else is noise.
func Compare(a, b RankerResult) (Comparison, error) {
	bq := map[string]QueryResult{}
	for _, q := range b.Queries {
		bq[q.ID] = q
	}
	var c Comparison
	for _, qa := range a.Queries {
		qb, ok := bq[qa.ID]
		if !ok || !qa.Labeled || !qb.Labeled {
			continue
		}
		c.Common++
		switch {
		case qa.Hit5 && !qb.Hit5:
			c.AOnly = append(c.AOnly, qa.ID)
		case qb.Hit5 && !qa.Hit5:
			c.BOnly = append(c.BOnly, qa.ID)
		}
	}
	if c.Common == 0 {
		return c, errors.New("compare: the two runs share no labeled query id")
	}
	slices.Sort(c.AOnly)
	slices.Sort(c.BOnly)
	c.P = SignTestP(len(c.AOnly), len(c.BOnly))
	switch {
	case c.P >= 0.05:
		c.Verdict = "noise"
	case len(c.AOnly) > len(c.BOnly):
		c.Verdict = "better"
	default:
		c.Verdict = "worse"
	}
	return c, nil
}

// RoleSweep is a config of a sweep: scored, never gated.
const RoleSweep = "sweep"

const sweepFormat = "%-34s %4s  %-18s %-19s %5s %5s %6s  %-11s %7s %8s  %s\n"

// SweepHeader and SweepRow print a sweep as it runs, one config per line.
func SweepHeader(w io.Writer) {
	fmt.Fprintf(w, sweepFormat, "CONFIG", "N", "R@5 [95% CI]", "FOUND IN THE ANSWER", "R@10", "R@20", "MRR@10", "PT R@5 (n)", "TOK p50", "MS p95", "RESULT")
}

func SweepRow(w io.Writer, rr RankerResult, file string) {
	m, pt := rr.Summary, "-"
	if s, ok := rr.Subsets["pt"]; ok {
		pt = fmt.Sprintf("%.2f (%d)", s.RecallAt5.Value, s.RecallAt5.N)
	}
	fmt.Fprintf(w, sweepFormat, rr.Name, fmt.Sprint(m.RecallAt5.N),
		fmt.Sprintf("%.2f [%.2f-%.2f]", m.RecallAt5.Value, m.RecallAt5.Lo, m.RecallAt5.Hi), m.inAnswer(),
		fmt.Sprintf("%.2f", m.RecallAt10.Value), fmt.Sprintf("%.2f", m.RecallAt20.Value), fmt.Sprintf("%.2f", m.MRRAt10),
		pt, fmt.Sprintf("%.0f", m.TokensMedian), fmt.Sprintf("%.2f", m.LatencyP95MS), file)
}

// Flips are the labeled queries whose top-5 outcome differs between two
// rows of one sweep: ids only. A config is judged by which queries it
// gains and loses against the live row, not by a recall the set's size
// cannot separate.
func Flips(base, other RankerResult) (gained, lost []string) {
	was := map[string]bool{}
	for _, q := range base.Queries {
		if q.Labeled {
			was[q.ID] = q.Hit5
		}
	}
	for _, q := range other.Queries {
		before, ok := was[q.ID]
		switch {
		case !ok || !q.Labeled || before == q.Hit5:
		case q.Hit5:
			gained = append(gained, q.ID)
		default:
			lost = append(lost, q.ID)
		}
	}
	return gained, lost
}

// SubsetRow prints, per subset of the set, a config's hits at 5 over the
// labeled queries and what it gained and lost against the base row, then
// the lost ids with their subset. Ids and counts only.
func SubsetRow(w io.Writer, subsets []string, base, other RankerResult) {
	type tally struct{ n, hit, gained, lost int }
	was, by := map[string]bool{}, map[string]*tally{}
	for _, q := range base.Queries {
		was[q.ID] = q.Hit5
	}
	var lost []string
	for _, q := range other.Queries {
		before, ok := was[q.ID]
		if !ok || !q.Labeled {
			continue
		}
		t := by[q.Subset]
		if t == nil {
			t = &tally{}
			by[q.Subset] = t
		}
		t.n++
		switch {
		case q.Hit5 && !before:
			t.gained++
		case !q.Hit5 && before:
			t.lost++
			lost = append(lost, q.ID+"["+q.Subset+"]")
		}
		if q.Hit5 {
			t.hit++
		}
	}
	fmt.Fprintf(w, "%-34s", other.Name)
	for _, s := range subsets {
		if t := by[s]; t != nil {
			fmt.Fprintf(w, " %s %d/%d (+%d -%d)", s, t.hit, t.n, t.gained, t.lost)
		}
	}
	if len(lost) == 0 {
		lost = []string{"-"}
	}
	fmt.Fprintf(w, "  lost: %s\n", strings.Join(lost, ","))
}

// FlipRow prints one config's flips against the base row.
func FlipRow(w io.Writer, name string, gained, lost []string) {
	list := func(ids []string) string {
		if len(ids) == 0 {
			return "-"
		}
		return strings.Join(ids, ",")
	}
	fmt.Fprintf(w, "%-34s +%d -%d  gained: %s  lost: %s\n", name, len(gained), len(lost), list(gained), list(lost))
}
