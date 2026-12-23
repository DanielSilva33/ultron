package lane

import (
	"fmt"
	"path"
	"slices"
	"strings"
)

// pick is the first session in board order, but for a ready item that touches
// the files of one in review or landing: that one goes first when it has a
// session to run now. When it has none the ready item starts beside it and
// says why, so nothing ever waits for an item that waits itself.
func pick(items []Item, steps []Action) *Action {
	session := func(i int) bool {
		return steps[i].Kind == Start || steps[i].Kind == Review || steps[i].Kind == Research || steps[i].Kind == Plan
	}
next:
	for i, it := range items {
		if !session(i) {
			continue
		}
		a := steps[i]
		if it.State == StateReady { // the operator's idea goes before what only waits
			if at := slices.IndexFunc(steps, func(a Action) bool { return a.Kind == Plan }); at >= 0 {
				return &steps[at]
			}
		}
		for j, other := range items {
			if it.State != StateReady || other.State != StateReview && other.State != StateLanding || !Overlap(it.Touches, other.Touches) {
				continue
			}
			if session(j) {
				continue next
			}
			if a.Why == "" {
				a.Why = fmt.Sprintf("it starts beside %s, which touches the same files and does not move now: %s", other.ID, or(steps[j].Why, "the lane does not hold it"))
			}
		}
		return &a
	}
	return nil
}

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// Overlap says whether two lists of touched paths may name one file. A pattern
// counts as the folder above its first wildcard, and case folds as on a Mac's
// disk: too wide only makes an item start later.
func Overlap(a, b []string) bool {
	return slices.ContainsFunc(a, func(x string) bool {
		x = root(x)
		return slices.ContainsFunc(b, func(y string) bool {
			y = root(y)
			return strings.HasPrefix(x, y) || strings.HasPrefix(y, x)
		})
	})
}

// root is a touched path as "/a/b/", so that no name is the start of another.
func root(p string) string {
	if i := strings.IndexAny(p, "*?[{"); i >= 0 {
		p = p[:strings.LastIndex(p[:i], "/")+1]
	}
	return strings.TrimSuffix(strings.ToLower(path.Clean("/"+p)), "/") + "/"
}
