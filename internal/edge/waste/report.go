package waste

import (
	"cmp"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/DanielSilva33/ultron/internal/edge/cost"
)

// ScopeSum is what the report covers and what it spent at list price.
type ScopeSum struct {
	Kind     string  `json:"kind"`
	Value    string  `json:"value"`
	Sessions int     `json:"sessions"`
	Runs     int     `json:"runs"`
	Calls    int     `json:"calls"`
	USD      float64 `json:"usd"`
	Units    float64 `json:"units"`
	Unpriced int     `json:"unpriced_calls"` // calls of a model the price table lacks
	Tokens   int64   `json:"tokens"`         // every class, as the board counts them
	// An item's: who named its runs, those with no transcript here, and the
	// main threads that launched them, whose own calls are no item's.
	Source       string    `json:"source,omitempty"`
	Missing      int       `json:"missing_runs,omitempty"`
	Orchestrator *ScopeSum `json:"orchestrator,omitempty"`
}

func (s *ScopeSum) add(c *Call) {
	s.Calls++
	s.Tokens += c.Input + c.Read + c.Write + c.Output
	p, ok := priceOf(c)
	if !ok {
		s.Unpriced++
		return
	}
	usd := p.USD(split(c)).Total()
	s.USD += usd
	s.Units += p.Units(usd)
}

// KindSum is one detector's total. Share is of the scope's spend; kinds
// overlap (a resumed agent's cold call is also a cache miss), so the shares
// do not add up.
type KindSum struct {
	Kind  string  `json:"kind"`
	Count int     `json:"count"`
	USD   float64 `json:"usd"`
	Units float64 `json:"units"`
	Share float64 `json:"share"`
}

// P3 is the output-net trigger for one project: the share of its context
// that big non-reader results held. The decision reads it over a week
// (--since 7d).
type P3 struct {
	Project   string  `json:"project"`
	Share     float64 `json:"share"`
	Threshold float64 `json:"threshold"`
	Over      bool    `json:"over"`
}

// Report is the findings ranked by cost, with the per-kind summary.
type Report struct {
	Scope    ScopeSum  `json:"scope"`
	Kinds    []KindSum `json:"kinds"`
	P3       []P3      `json:"p3"`
	Findings []Finding `json:"findings"`
}

func (d *detector) report() *Report {
	rep := &Report{Scope: ScopeSum{Kind: d.scope.Kind, Value: d.scope.Value, Source: d.scope.Source, Missing: d.scope.Missing}, Findings: d.out}
	sessions := map[string]bool{}
	for _, r := range d.scope.Runs {
		sessions[r.Session] = true
		if r.Orchestrator {
			if rep.Scope.Orchestrator == nil {
				rep.Scope.Orchestrator = &ScopeSum{Kind: "orchestrator", Value: d.scope.Value}
			}
			o := rep.Scope.Orchestrator
			o.Sessions++
			o.Runs++
			for _, c := range r.Calls {
				o.add(c)
			}
			continue
		}
		rep.Scope.Runs++
		for _, c := range r.Calls {
			if !c.Skip {
				rep.Scope.add(c)
			}
		}
	}
	rep.Scope.Sessions = len(sessions)
	slices.SortStableFunc(rep.Findings, func(a, b Finding) int { return cmp.Compare(b.USD, a.USD) })
	for _, k := range Kinds {
		s := KindSum{Kind: k}
		for _, f := range rep.Findings {
			if f.Kind == k {
				s.Count++
				s.USD += f.USD
				s.Units += f.Units
			}
		}
		if rep.Scope.USD > 0 {
			s.Share = s.USD / rep.Scope.USD
		}
		rep.Kinds = append(rep.Kinds, s)
	}
	for _, p := range slices.Sorted(maps.Keys(d.ctx)) {
		share := 0.0
		if d.ctx[p] > 0 {
			share = d.big[p] / d.ctx[p]
		}
		rep.P3 = append(rep.P3, P3{Project: p, Share: share, Threshold: P3Threshold, Over: share >= P3Threshold})
	}
	return rep
}

// Print writes the summary and the top findings; top 0 prints them all.
func (r *Report) Print(w io.Writer, top int) {
	s := r.Scope
	fmt.Fprintf(w, "scope %s=%s sessions=%d runs=%d calls=%d tokens=%d spend=$%.2f units=%.0f", s.Kind, s.Value, s.Sessions, s.Runs, s.Calls, s.Tokens, s.USD, s.Units)
	if s.Unpriced > 0 {
		fmt.Fprintf(w, " unpriced_calls=%d", s.Unpriced)
	}
	if o := s.Orchestrator; o != nil {
		fmt.Fprintf(w, "\norchestrator sessions=%d calls=%d tokens=%d spend=$%.2f: the whole main threads that launched these runs, not in the scope", o.Sessions, o.Calls, o.Tokens, o.USD)
	}
	if s.Source == "brain" {
		fmt.Fprintf(w, "\nruns: the brain's, %d with no transcript here", s.Missing)
	} else if s.Source != "" {
		fmt.Fprint(w, "\nruns: FALLBACK, from the Agent calls in the transcripts, not from the brain")
	}
	fmt.Fprintf(w, "\nprices: %s retrieved %s; estimates, kinds overlap\n\n", cost.PriceSource, cost.PriceRetrieved)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "kind\tcount\tusd\tunits\tshare\t")
	for _, k := range r.Kinds {
		fmt.Fprintf(tw, "%s\t%d\t%.2f\t%.0f\t%.1f%%\t\n", k.Kind, k.Count, k.USD, k.Units, 100*k.Share)
	}
	tw.Flush()
	for _, p := range r.P3 {
		verdict := "below"
		if p.Over {
			verdict = "AT OR OVER"
		}
		fmt.Fprintf(w, "p3 %s: %s results hold %.2f%% of context, %s the %.0f%% re-open threshold", p.Project, BigResult, 100*p.Share, verdict, 100*p.Threshold)
		if s.Kind != "since" {
			fmt.Fprint(w, " (scope share; the trigger reads a project-week: --since 7d)")
		}
		fmt.Fprintln(w)
	}
	n := len(r.Findings)
	if top > 0 && top < n {
		n = top
	}
	fmt.Fprintf(w, "\nfindings %d of %d, by estimated cost\n", n, len(r.Findings))
	tw = tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "#\tkind\tsession\trun\tturn\tusd\tunits\tevidence")
	for i, f := range r.Findings[:n] {
		usd := fmt.Sprintf("%.4f", f.USD)
		if f.Unpriced {
			usd = "unpriced"
		}
		fmt.Fprintf(tw, "%d\t%s\t%.8s\t%s\t%d\t%s\t%.0f\t%s\n", i+1, f.Kind, f.Session, f.Run, f.Turn, usd, f.Units, evidence(f.Evidence))
	}
	tw.Flush()
}

func evidence(ev map[string]any) string {
	var b strings.Builder
	for i, k := range slices.Sorted(maps.Keys(ev)) {
		if i > 0 {
			b.WriteByte(' ')
		}
		fmt.Fprintf(&b, "%s=%v", k, ev[k])
	}
	return b.String()
}
