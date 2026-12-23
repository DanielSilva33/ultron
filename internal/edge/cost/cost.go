// Package cost splits a session's token usage into the categories the API
// bills (uncached input, cache read, 5m write, 1h write, output) at list
// price, per run and model.
package cost

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"text/tabwriter"

	"github.com/DanielSilva33/ultron/internal/api"
)

// Tolerance is the bar of the split: the categories sum to the usage totals within 1%.
const Tolerance = 0.01

type key struct {
	run, model string
	long       bool
}

// Report sums a session's usage buckets and, when the transcripts were
// read, its assistant content per run.
type Report struct {
	rows   map[key]*api.UsageBucket
	Asst   map[string]*Assistant // by run label
	Source string                // where the check's totals come from, printed after it
}

// Add folds one bucket in. A model with one price merges its long and short
// calls; a tiered one keeps them apart.
func (r *Report) Add(b api.UsageBucket) {
	if r.rows == nil {
		r.rows = map[key]*api.UsageBucket{}
	}
	k := key{RunLabel(b.Agent), b.Model, b.Long && Tiered(b.Model)}
	t := r.rows[k]
	if t == nil {
		t = &api.UsageBucket{Agent: b.Agent, Model: b.Model, Long: k.long}
		r.rows[k] = t
	}
	t.Calls += b.Calls
	t.Input += b.Input
	t.Output += b.Output
	t.CacheRead += b.CacheRead
	t.CacheWrite += b.CacheWrite
	t.W5m += b.W5m
	t.W1h += b.W1h
	t.Unsplit += b.Unsplit
}

// AddRow folds one call in, as the transcripts log it.
func (r *Report) AddRow(u api.UsageRow) {
	b := api.UsageBucket{Agent: u.Agent, Model: u.Model, Calls: 1, Input: u.Input, Output: u.Output,
		CacheRead: u.CacheRead, CacheWrite: u.CacheCreation, Long: IsLong(u.Input, u.CacheRead, u.CacheCreation)}
	if s := u.CacheSplit; s != nil {
		b.W5m, b.W1h = s.W5m, s.W1h
	} else {
		b.Unsplit = u.CacheCreation
	}
	r.Add(b)
}

// RunLabel names a run: its agent id, or main for the main thread.
func RunLabel(agent string) string { return cmp.Or(agent, "main") }

// Split is one bucket's usage in billed categories, in tokens or USD.
type Split struct{ Uncached, Read, W5m, W1h, Out float64 }

func (s Split) Total() float64 { return s.Uncached + s.Read + s.W5m + s.W1h + s.Out }

func (s *Split) add(o Split) {
	s.Uncached += o.Uncached
	s.Read += o.Read
	s.W5m += o.W5m
	s.W1h += o.W1h
	s.Out += o.Out
}

func tokens(b api.UsageBucket) Split {
	return Split{float64(b.Input), float64(b.CacheRead), float64(b.W5m), float64(b.W1h), float64(b.Output)}
}

func usd(t Split, p Price) Split {
	return Split{t.Uncached * p.In / 1e6, t.Read * p.Hit / 1e6, t.W5m * p.W5m / 1e6, t.W1h * p.W1h / 1e6, t.Out * p.Out / 1e6}
}

// Totals are a session's usage counters from a source independent of the
// buckets (the brain's run totals, or the transcript rows), so the check
// catches a bucket that drops or double-counts a category.
type Totals struct{ Input, Output, CacheRead, CacheWrite int64 }

func (t Totals) All() int64 { return t.Input + t.Output + t.CacheRead + t.CacheWrite }

// Check prints the split per run and model, per model, and in total, the
// generated-vs-read shares and the assistant split, then fails when a
// category misses its usage total by more than Tolerance, or the sum misses
// the total. Each category checks on its own: writes are ~1% of the tokens,
// so the sum alone would not see them go missing.
func (r *Report) Check(out io.Writer, want Totals) error {
	if len(r.rows) == 0 {
		return errors.New("cost: no call")
	}
	keys := slices.SortedFunc(maps.Keys(r.rows), func(a, b key) int {
		return cmp.Or(cmp.Compare(a.run, b.run), cmp.Compare(a.model, b.model), cmp.Compare(fmt.Sprint(a.long), fmt.Sprint(b.long)))
	})
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "run\tmodel\tcalls\tuncached\tread\twrite_5m\twrite_1h\toutput\t$uncached\t$read\t$write_5m\t$write_1h\t$output\t$total\t")
	var tok, cost Split
	var calls, unsplit, unpricedWrite int64
	byModel := map[string]*[2]Split{} // tokens, USD
	unpriced := map[string]bool{}
	for _, k := range keys {
		b := *r.rows[k]
		calls += b.Calls
		unsplit += b.Unsplit
		label := modelLabel(k)
		m := byModel[label]
		if m == nil {
			m = &[2]Split{}
			byModel[label] = m
		}
		t := tokens(b)
		tok.add(t)
		m[0].add(t)
		p, ok := PriceOf(b.Model, k.long)
		if !ok {
			unpriced[label] = true
			fmt.Fprintf(tw, "%s\t%s\t%d\t%s\tunpriced\t\t\t\t\t\t\n", k.run, label, b.Calls, tokCols(t))
			continue
		}
		unpricedWrite += max(b.CacheWrite-b.W5m-b.W1h, 0) // written without a TTL: no price applies
		c := usd(t, p)
		cost.add(c)
		m[1].add(c)
		fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%s\t\n", k.run, label, b.Calls, tokCols(t), usdCols(c))
	}
	for _, label := range slices.Sorted(maps.Keys(byModel)) {
		m := byModel[label]
		if unpriced[label] {
			fmt.Fprintf(tw, "model\t%s\t\t%s\tunpriced\t\t\t\t\t\t\n", label, tokCols(m[0]))
			continue
		}
		fmt.Fprintf(tw, "model\t%s\t\t%s\t%s\t\n", label, tokCols(m[0]), usdCols(m[1]))
	}
	note := ""
	if unpricedWrite > 0 {
		note = fmt.Sprintf("+ unpriced_write=%d tokens", unpricedWrite)
	}
	fmt.Fprintf(tw, "total\t\t%d\t%s\t%s\t%s\n", calls, tokCols(tok), usdCols(cost), note)
	tw.Flush()
	fmt.Fprintf(out, "share tokens: generated=%s read=%s write=%s uncached=%s\n",
		pct(tok.Out, tok.Total()), pct(tok.Read, tok.Total()), pct(tok.W5m+tok.W1h, tok.Total()), pct(tok.Uncached, tok.Total()))
	fmt.Fprintf(out, "share usd: generated=%s read=%s write=%s uncached=%s", pct(cost.Out, cost.Total()),
		pct(cost.Read, cost.Total()), pct(cost.W5m+cost.W1h, cost.Total()), pct(cost.Uncached, cost.Total()))
	if len(unpriced) > 0 {
		fmt.Fprintf(out, " (unpriced excluded: %v)", slices.Sorted(maps.Keys(unpriced)))
	}
	fmt.Fprintf(out, "\nprices: %s retrieved %s\n", PriceSource, PriceRetrieved)
	r.printAssistant(out)

	checks := []struct {
		name      string
		got, want int64
	}{
		{"uncached", int64(tok.Uncached), want.Input},
		{"read", int64(tok.Read), want.CacheRead},
		{"write", int64(tok.W5m + tok.W1h), want.CacheWrite},
		{"output", int64(tok.Out), want.Output},
		{"sum", int64(tok.Total()), want.All()},
	}
	var bad []string
	fmt.Fprint(out, "check")
	for _, c := range checks {
		d := diff(c.got, c.want)
		fmt.Fprintf(out, " %s=%+.2f%%", c.name, 100*d)
		if d > Tolerance || d < -Tolerance {
			bad = append(bad, c.name)
		}
	}
	fmt.Fprintf(out, " unsplit_write=%d usage=%d\n", unsplit, want.All())
	if r.Source != "" {
		fmt.Fprintf(out, "check source: %s\n", r.Source)
	}
	if len(bad) > 0 {
		return fmt.Errorf("cost: %v differ from the usage totals by more than %.0f%%", bad, 100*Tolerance)
	}
	return nil
}

func modelLabel(k key) string {
	if k.long {
		return k.model + "(long)"
	}
	return k.model
}

func tokCols(t Split) string {
	return fmt.Sprintf("%.0f\t%.0f\t%.0f\t%.0f\t%.0f", t.Uncached, t.Read, t.W5m, t.W1h, t.Out)
}

func usdCols(c Split) string {
	return fmt.Sprintf("%.2f\t%.2f\t%.2f\t%.2f\t%.2f\t%.2f", c.Uncached, c.Read, c.W5m, c.W1h, c.Out, c.Total())
}

func pct(n, of float64) string {
	if of == 0 {
		return "-"
	}
	return fmt.Sprintf("%.1f%%", 100*n/of)
}

// diff is (n - of) / of; 0 when both are 0.
func diff(n, of int64) float64 {
	if of == 0 {
		if n == 0 {
			return 0
		}
		return 1
	}
	return float64(n-of) / float64(of)
}
