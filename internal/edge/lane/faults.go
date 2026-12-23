package lane

import (
	"context"
	"strings"
)

// MainsLock says whether sha brings no lock file of its own: the one npm
// reads there, and what package.json tells npm, are those of main now or of
// the commit where sha left it. It only tells whose fault a failed install
// is, never that one is allowed: what cannot be read is the head's.
func MainsLock(ctx context.Context, path, main, sha string) bool {
	r := Repo{Path: path, Main: main}
	l, ok, err := r.lockAt(ctx, sha)
	if err != nil || !ok {
		return false
	}
	revs := []string{"refs/heads/" + main}
	if base, err := run(ctx, path, nil, "merge-base", revs[0], sha); err == nil {
		revs = append(revs, strings.TrimSpace(base))
	}
	for _, rev := range revs {
		if locked, told, _, err := r.has(ctx, rev, l); err == nil && locked && told {
			return true
		}
	}
	return false
}
