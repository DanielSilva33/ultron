package meterfit

import (
	"math"
	"testing"
)

func gramOf(rows [][2]float64, y []float64) ([][]float64, []float64) {
	var a gram
	for i, r := range rows {
		a.add(vec{r[0], r[1]}, y[i])
	}
	return a.project([]vec{{1}, {0, 1}})
}

// The unconstrained solution is (2, -1): the fit must drop the negative
// column and refit the other alone, not clamp it.
func TestNNLSRefitsWithoutANegativeColumn(t *testing.T) {
	rows := [][2]float64{{1, 0}, {1, 1}, {2, 1}, {3, 5}}
	y := make([]float64, len(rows))
	for i, r := range rows {
		y[i] = 2*r[0] - r[1]
	}
	g, b := gramOf(rows, y)
	free, ok := solve(g, b, []int{0, 1})
	if !ok || math.Abs(free[0]-2) > 1e-9 || math.Abs(free[1]+1) > 1e-9 {
		t.Fatalf("unconstrained: %v %v", free, ok)
	}
	alone, _ := solve(g, b, []int{0})
	got := nnls(g, b)
	if got[1] != 0 || math.Abs(got[0]-alone[0]) > 1e-12 || math.Abs(got[0]-2) < 0.1 {
		t.Fatalf("nnls %v, column 0 alone %v", got, alone)
	}
}

func TestUniqueShare(t *testing.T) {
	g, _ := gramOf([][2]float64{{1, 0}, {0, 2}}, []float64{0, 0})
	if u := unique(g, 0); math.Abs(u-1) > 1e-12 {
		t.Errorf("orthogonal: %v", u)
	}
	g, _ = gramOf([][2]float64{{1, 16}, {3, 48}, {5, 80}}, []float64{0, 0, 0})
	if u := unique(g, 1); u > 1e-6 {
		t.Errorf("proportional: %v", u)
	}
	if _, ok := solve(g, []float64{1, 1}, []int{0, 1}); ok {
		t.Error("dependent columns solved")
	}
	// 45 degrees apart: sin(45°) of the norm is its own.
	g, _ = gramOf([][2]float64{{1, 1}, {0, 1}}, []float64{0, 0})
	if u := unique(g, 0); math.Abs(u-math.Sqrt2/2) > 1e-12 {
		t.Errorf("45 degrees: %v", u)
	}
}
