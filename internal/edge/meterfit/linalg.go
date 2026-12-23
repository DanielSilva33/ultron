package meterfit

import "math"

// cats is the widest model: one weight per billed category.
const cats = 5

const (
	catIn = iota
	catW5m
	catW1h
	catRead
	catOut
)

type vec [cats]float64

// gram is the normal-equation form of a set of segments: sums add, so a
// bootstrap replicate is a sum of window grams.
type gram struct {
	g  [cats][cats]float64
	b  vec
	yy float64
	n  int
}

func (a *gram) add(x vec, y float64) {
	for i := range cats {
		for j := range cats {
			a.g[i][j] += x[i] * x[j]
		}
		a.b[i] += x[i] * y
	}
	a.yy += y * y
	a.n++
}

func (a *gram) merge(o *gram) {
	for i := range cats {
		for j := range cats {
			a.g[i][j] += o.g[i][j]
		}
		a.b[i] += o.b[i]
	}
	a.yy += o.yy
	a.n += o.n
}

// project maps the gram onto the columns t[i]·x (a model that ties
// categories together).
func (a *gram) project(t []vec) (g [][]float64, b []float64) {
	p := len(t)
	g, b = make([][]float64, p), make([]float64, p)
	for i := range p {
		g[i] = make([]float64, p)
		for k := range cats {
			b[i] += t[i][k] * a.b[k]
			for j := range p {
				for l := range cats {
					g[i][j] += t[i][k] * a.g[k][l] * t[j][l]
				}
			}
		}
	}
	return g, b
}

// singular is the pivot, relative to a unit diagonal, under which a column
// set is treated as dependent.
const singular = 1e-9

// solve returns the least-squares solution on the columns in set, by
// Gaussian elimination on the system scaled to a unit diagonal; ok is
// false when the columns are dependent.
func solve(g [][]float64, b []float64, set []int) (x []float64, ok bool) {
	n := len(set)
	m := make([][]float64, n)
	for i, ci := range set {
		if g[ci][ci] <= 0 {
			return nil, false
		}
		m[i] = make([]float64, n+1)
		for j, cj := range set {
			m[i][j] = g[ci][cj] / math.Sqrt(g[ci][ci]*g[cj][cj])
		}
		m[i][n] = b[ci] / math.Sqrt(g[ci][ci])
	}
	for c := range n {
		piv := c
		for r := c + 1; r < n; r++ {
			if math.Abs(m[r][c]) > math.Abs(m[piv][c]) {
				piv = r
			}
		}
		if math.Abs(m[piv][c]) < singular {
			return nil, false
		}
		m[c], m[piv] = m[piv], m[c]
		for r := range n {
			if r == c {
				continue
			}
			f := m[r][c] / m[c][c]
			for k := c; k <= n; k++ {
				m[r][k] -= f * m[c][k]
			}
		}
	}
	x = make([]float64, n)
	for i, ci := range set {
		x[i] = m[i][n] / m[i][i] / math.Sqrt(g[ci][ci])
	}
	return x, true
}

// nnls minimises |Xb - y|² over b >= 0 from the normal equations. With at
// most five columns it tries every column subset: the optimum is the
// feasible subset solution with the lowest error, and no active-set
// bookkeeping can go wrong on collinear columns.
func nnls(g [][]float64, b []float64) []float64 {
	p := len(b)
	best, bestGain := make([]float64, p), 0.0
	for mask := 1; mask < 1<<p; mask++ {
		var set []int
		for i := range p {
			if mask&(1<<i) != 0 {
				set = append(set, i)
			}
		}
		x, ok := solve(g, b, set)
		if !ok {
			continue
		}
		gain, feasible := 0.0, true
		for i, c := range set {
			feasible = feasible && x[i] >= 0
			gain += x[i] * b[c] // the error falls by b·x at a subset optimum
		}
		if feasible && gain > bestGain {
			bestGain = gain
			clear(best)
			for i, c := range set {
				best[c] = x[i]
			}
		}
	}
	return best
}

// unique is the share of column j's norm that the other columns cannot
// reproduce: 0 for a column that is a combination of the others. Rounding
// noise in the meter grows by 1/unique in that column's weight.
func unique(g [][]float64, j int) float64 {
	p := len(g)
	if g[j][j] <= 0 {
		return 0
	}
	m := make([][]float64, p)
	for i := range p {
		m[i] = make([]float64, p)
		for k := range p {
			if d := g[i][i] * g[k][k]; d > 0 {
				m[i][k] = g[i][k] / math.Sqrt(d)
			}
		}
	}
	// Deflate by every other column in turn (a Schur complement per step).
	for k := range p {
		if k == j || m[k][k] < singular {
			continue
		}
		col := make([]float64, p)
		for i := range p {
			col[i] = m[i][k]
		}
		d := m[k][k]
		for i := range p {
			for l := range p {
				m[i][l] -= col[i] * col[l] / d
			}
		}
	}
	return math.Sqrt(math.Max(m[j][j], 0))
}

// rmse is the root mean square error of b on the gram's segments.
func rmse(g [][]float64, bv []float64, yy float64, n int, b []float64) float64 {
	if n == 0 {
		return 0
	}
	ss := yy
	for i := range b {
		ss -= 2 * b[i] * bv[i]
		for j := range b {
			ss += b[i] * g[i][j] * b[j]
		}
	}
	return math.Sqrt(math.Max(ss, 0) / float64(n))
}
