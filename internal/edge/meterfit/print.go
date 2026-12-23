package meterfit

import (
	"fmt"
	"io"
	"math"
	"strings"
	"time"
)

func plural(n int, noun string) string {
	if noun == "" {
		return fmt.Sprint(n)
	}
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

func pct(f float64) string { return fmt.Sprintf("%.1f%%", 100*f) }

func num(f float64) string {
	switch {
	case math.IsInf(f, 1):
		return "inf"
	case f < 1:
		return fmt.Sprintf("%.3f", f)
	}
	return fmt.Sprintf("%.2f", f)
}

// perPoint turns a scale (points per million tokens) into tokens per point.
func perPoint(scale float64) string {
	if scale <= 0 {
		return "inf"
	}
	return fmt.Sprintf("%.2fM", 1/scale)
}

func (m Model) print(w io.Writer) {
	fmt.Fprintf(w, "  %-16s %-7s %-18s %s\n", "category", "weight", "95% interval", "list price")
	for _, r := range m.Rows {
		iv := fmt.Sprintf("[%s, %s]", num(r.Lo), num(r.Hi))
		switch {
		case r.Tied && r.Category == "input":
			iv = "anchor"
		case r.Tied:
			iv = "tied to input"
		}
		fmt.Fprintf(w, "  %-16s %-7s %-18s %s\n", r.Category, num(r.Weight), iv, num(r.List))
	}
	fmt.Fprintf(w, "  scale: 1 point of the 5h meter = %s input tokens of %s [%s, %s]\n", perPoint(m.Scale), Anchor, perPoint(m.ScaleHi), perPoint(m.ScaleLo))
	fmt.Fprintf(w, "  fit error: %.2f points RMS over %s\n", m.RMSE, plural(m.Segments, "segment"))
}

// Print writes the report: counts first, so a refusal still says why.
func (r Report) Print(w io.Writer) {
	day := func(t time.Time) string { return t.UTC().Format("2006-01-02 15:04Z") }
	fmt.Fprintf(w, "meter fit: %s 5h window", r.Meter)
	if !r.First.IsZero() {
		fmt.Fprintf(w, ", samples %s to %s", day(r.First), day(r.Last))
	}
	fmt.Fprintf(w, "\nwindows: %d seen, %d in the fit (%s, mean rise %.1f points), %d excluded", r.Windows, r.Usable,
		plural(r.Segments, "segment"), r.MeanRise, r.ShortWindows+r.CutWindows)
	if r.ShortWindows+r.CutWindows > 0 {
		fmt.Fprintf(w, ": %d rose under %.0f points, %d left no run of %.0f points after step exclusions", r.ShortWindows, minRise, r.CutWindows, minRise)
	}
	fmt.Fprintln(w)
	var ex []string
	for _, e := range r.Excluded {
		ex = append(ex, fmt.Sprintf("%d %s (%.0f points)", e.Steps, e.Why, e.Points))
	}
	fmt.Fprintf(w, "steps excluded: %s\n", strings.Join(ex, ", "))
	fmt.Fprintf(w, "points unattributed: %.0f of %.0f the meter rose (usage this host did not record)\n", r.Unattributed, r.TotalPoints)
	if len(r.Unpriced) > 0 {
		fmt.Fprintf(w, "models without a list price (their steps are excluded): %s\n", strings.Join(r.Unpriced, ", "))
	}
	for _, p := range r.Promotions {
		fmt.Fprintf(w, "promotion: usage from %s to %s counted at %gx (%s); %s of the fitted tokens\n", day(p.From), day(p.To), p.Scale, p.Source, pct(r.PromotionShare))
	}
	if r.Refused != "" {
		fmt.Fprintln(w, r.Refused)
		return
	}
	fmt.Fprintf(w, "weights relative to one input token of %s (model families scaled by list input price):\n", Anchor)
	r.Small.print(w)
	fmt.Fprintf(w, "  assumed, not fitted: cache writes at their list ratio to input; one weight per category across models; a write with no TTL split is a 5m write (%s of write tokens)\n", pct(r.UnsplitShare))
	if r.Wide != nil {
		fmt.Fprintln(w, "wide model (every category free):")
		r.Wide.print(w)
	} else {
		fmt.Fprintf(w, "wide model (every category free): not identifiable, not printed: %s\n", r.WideWhy)
	}
	row := r.Small.Rows[r.Small.ReadRow]
	fmt.Fprintf(w, "verdict: cache read weight is %s %gx input: %s (weight %s, interval [%s, %s], independent share %s)\n",
		map[string]string{"above": "above", "below": "below", "undecided": "undecided against"}[r.Verdict], Threshold, r.VerdictWhy,
		num(row.Weight), num(row.Lo), num(row.Hi), pct(r.Small.Unique[1]))
}
