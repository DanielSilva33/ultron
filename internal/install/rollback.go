package install

import (
	"context"
	"fmt"
)

// Back says how to roll back. The zero value refuses a version found red.
type Back struct {
	Expect string // the version to leave; ErrMoved when current is another one
	Red    string // why it leaves: kept in its manifest, and it goes back to whatever previous is
	ToRed  bool   // go back to a version found red too
}

// Rollback makes previous current, and current previous. It needs no brain
// and runs nothing of the version it leaves. A cut after the first rename
// leaves both links on the version it goes back to.
func (l Layout) Rollback(ctx context.Context, b Back) (from, to string, err error) {
	release, err := l.lock("swap.lock", swapWait)
	if err != nil {
		return "", "", err
	}
	defer release()
	// A file copied over the link by hand is what runs: leave that one.
	if err := l.adopt(); err != nil {
		return "", "", err
	}
	if from, err = l.Current(); err != nil {
		return "", "", err
	}
	if to, err = l.Previous(); err != nil {
		return "", "", err
	}
	switch {
	case b.Expect != "" && from != b.Expect:
		return "", "", fmt.Errorf("%w: %s, not %s", ErrMoved, or(from, "none"), b.Expect)
	case to == "" || to == from:
		return "", "", fmt.Errorf("no previous version to go back to (see `%s versions`)", l.Bin)
	}
	if m, _ := l.manifest(to); m.Red != "" && b.Red == "" && !b.ToRed {
		return "", "", fmt.Errorf("%w: %s, %s", ErrRed, to, m.Red)
	}
	ctx, cancel := context.WithTimeout(ctx, childTimeout)
	defer cancel()
	if _, err := output(command(ctx, l.Binary(to), "version")); err != nil {
		return "", "", fmt.Errorf("previous version %s does not run, current stays %s: %w", to, or(from, "none"), err)
	}
	if b.Red != "" { // first, so that no cut leaves an unmarked previous; a lost mark is no reason to stay
		_ = l.setRed(from, b.Red)
	}
	if err := l.point("current", to); err != nil {
		return "", "", err
	}
	if from != "" {
		if err := l.point("previous", from); err != nil {
			return "", "", err
		}
	}
	return from, to, l.ensureBin()
}

func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
