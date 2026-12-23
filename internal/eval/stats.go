package eval

import (
	"math"
	"slices"
)

const z95 = 1.959963984540054

// Interval is a proportion with its Wilson 95% score interval.
type Interval struct {
	Value float64 `json:"value"`
	Lo    float64 `json:"lo"`
	Hi    float64 `json:"hi"`
	K     int     `json:"k"`
	N     int     `json:"n"`
}

// Wilson is the 95% score interval of k successes in n trials; it stays
// inside [0, 1] and is honest at small n, where the normal one is not.
func Wilson(k, n int) Interval {
	if n == 0 {
		return Interval{}
	}
	p, nf := float64(k)/float64(n), float64(n)
	z2 := z95 * z95
	den := 1 + z2/nf
	c := (p + z2/(2*nf)) / den
	h := z95 * math.Sqrt(p*(1-p)/nf+z2/(4*nf*nf)) / den
	return Interval{Value: p, Lo: max(0, c-h), Hi: min(1, c+h), K: k, N: n}
}

// SignTestP is the exact two-sided sign test p-value for a wins against b
// losses; ties are dropped before the call.
func SignTestP(a, b int) float64 {
	n := a + b
	if n == 0 {
		return 1
	}
	lo := min(a, b)
	var tail float64
	for i := 0; i <= lo; i++ {
		tail += math.Exp(lchoose(n, i) - float64(n)*math.Ln2)
	}
	return min(1, 2*tail)
}

func lchoose(n, k int) float64 {
	a, _ := math.Lgamma(float64(n + 1))
	b, _ := math.Lgamma(float64(k + 1))
	c, _ := math.Lgamma(float64(n - k + 1))
	return a - b - c
}

// percentile is nearest-rank: always one of the observed values.
func percentile(xs []float64, p float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := slices.Clone(xs)
	slices.Sort(s)
	i := int(math.Ceil(p/100*float64(len(s)))) - 1
	return s[min(max(i, 0), len(s)-1)]
}
