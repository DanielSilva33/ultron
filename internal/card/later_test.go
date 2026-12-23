package card

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// A head that went into main under a later commit of its branch: main must
// hold that commit, and the commit must hold the head.
func TestLandedUnder(t *testing.T) {
	ctx := context.Background()
	later := func(t *testing.T, dir string) string {
		run(t, dir, "checkout", "-q", "item")
		at := commit(t, dir, "e.txt", "not gated")
		run(t, dir, "checkout", "-q", "main")
		return at
	}
	merge := func(t *testing.T, dir string) string {
		run(t, dir, "merge", "-q", "--no-ff", "-m", "merge item", "item")
		return run(t, dir, "rev-parse", "HEAD")
	}
	for _, c := range []struct {
		name string
		// do names the later commit; want is "" when it is taken.
		do        func(t *testing.T, dir, head string) string
		want      string
		notLanded bool
	}{
		{name: "merged under a later commit", do: func(t *testing.T, dir, _ string) string {
			at := later(t, dir)
			merge(t, dir)
			commit(t, dir, "d.txt", "later work")
			return at
		}},
		{name: "the merge itself", do: func(t *testing.T, dir, _ string) string {
			later(t, dir)
			return merge(t, dir)
		}},
		{name: "a later commit main does not hold", do: func(t *testing.T, dir, _ string) string {
			return later(t, dir)
		}, want: "does not hold", notLanded: true},
		{name: "a commit of main without the head", do: func(t *testing.T, dir, _ string) string {
			at := commit(t, dir, "c.txt", "other work")
			later(t, dir)
			merge(t, dir)
			return at
		}, want: "does not hold the approved head", notLanded: true},
		{name: "a commit of main, the head nowhere on it", do: func(t *testing.T, dir, _ string) string {
			return commit(t, dir, "c.txt", "other work")
		}, want: "does not hold the approved head", notLanded: true},
		{name: "a head that landed by itself", do: func(t *testing.T, dir, _ string) string {
			return merge(t, dir)
		}, want: "it lands without a later commit"},
		{name: "the head as its own later commit", do: func(t *testing.T, dir, head string) string {
			run(t, dir, "merge", "-q", "--ff-only", "item")
			return head
		}, want: "it lands without a later commit"},
		{name: "a commit nobody has", do: func(t *testing.T, dir, _ string) string {
			return strings.Repeat("a", 40)
		}, want: "does not hold aaaaaaaaaaaa", notLanded: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, head := landRepo(t)
			at := c.do(t, dir, head)
			err := Repo{Path: dir, Main: "main"}.LandedUnder(ctx, head, at)
			if (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) || errors.Is(err, ErrNotLanded) != c.notLanded {
				t.Errorf("%v; want %q", err, c.want)
			}
		})
	}
}
