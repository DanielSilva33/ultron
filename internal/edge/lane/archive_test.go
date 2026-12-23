package lane

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestAnArchiveInTheRepositoryAsks: npm unpacks and installs one that a file:
// dependency names, and no reviewer reads what is in it. He is asked by name,
// for a new one and for other bytes under a name he knows.
func TestAnArchiveInTheRepositoryAsks(t *testing.T) {
	t.Parallel()
	for path, text := range map[string]string{"vendor/clsx-2.1.1.tgz": "\x1f\x8b\x00", "Pack.TAR.GZ": "x", "a/b.tar": "x"} {
		l, b, head, tip := landing(t, path, text)
		if _, err := l.Land(context.Background(), item, head, "run-9"); err == nil || !strings.Contains(err.Error(), "hold @"+head+": "+path+" ") || strings.Join(b.posts, " ") != "ask" {
			t.Errorf("%s: %v, posts %v", path, err, b.posts)
		}
		mainAt(t, l.Repo, tip)
	}

	link := func(t *testing.T, dir, at, to string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, at)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(to, filepath.Join(dir, at)); err != nil {
			t.Fatal(err)
		}
	}
	for name, c := range map[string]struct {
		links       map[string]string // main has them
		path, was   string            // and this file
		added, to   string            // the head adds a link, or
		text, wants string            // changes the file
	}{
		"other bytes":               {path: "x.tgz", was: "a", text: "b", wants: "x.tgz +"},
		"what a link opens":         {links: map[string]string{"vendor/l.tgz": "../data/x.bin"}, path: "data/x.bin", was: "a", text: "b", wants: "data/x.bin opened as an archive +1/-1 new vendor/l.tgz"},
		"through a second link":     {links: map[string]string{"l.tgz": "m", "m": "data/x.bin"}, path: "data/x.bin", was: "a", text: "b", wants: "data/x.bin opened as an archive"},
		"the second link itself":    {links: map[string]string{"l.tgz": "m/x.bin", "m": "data"}, path: "data/x.bin", was: "a", added: "m", to: "other", wants: "m opened as an archive"},
		"through a linked folder":   {links: map[string]string{"l.tgz": "m/x.bin", "m": "data"}, path: "data/x.bin", was: "a", text: "b", wants: "data/x.bin opened as an archive"},
		"in other letters":          {links: map[string]string{"l.TGZ": "./Data//X.bin"}, path: "data/x.bin", was: "a", text: "b", wants: "data/x.bin opened as an archive"},
		"a new link to one":         {path: "x.tgz", was: "a", added: "vendor/clsx", to: "../x.tgz", wants: "vendor/clsx links to an archive"},
		"a new link by such a name": {path: "x.bin", was: "a", added: "l.tgz", to: "x.bin", wants: "l.tgz +"},
		"links in a ring":           {links: map[string]string{"l.tgz": "m", "m": "l.tgz"}, path: "x.bin", was: "a", text: "b"},
		"a link out of here":        {links: map[string]string{"l.tgz": "../../x.bin", "n.tgz": "/x.bin"}, path: "x.bin", was: "a", text: "b"},
		"no archive":                {links: map[string]string{"l": "x.bin"}, path: "x.bin", was: "a", text: "b"},
	} {
		r, _ := project(t)
		for at, to := range c.links {
			link(t, r.Path, at, to)
		}
		tip := commit(t, r.Path, c.path, c.was+"\n", "Main")
		if c.added != "" {
			_ = os.Remove(filepath.Join(r.Path, c.added))
			link(t, r.Path, c.added, c.to)
			c.path, c.text = "other.txt", "o"
		}
		head := commit(t, r.Path, c.path, c.text+"\n", "Work")
		held, err := r.Held(context.Background(), Merge{Tip: tip, SHA: head}, DefaultHold)
		if got := strings.Join(Paths(held), " | "); err != nil || (c.wants == "") != (got == "") || !strings.HasPrefix(got, c.wants) || len(held) > 1 {
			t.Errorf("%s: held %q (%v), want %q", name, got, err, c.wants)
		}
	}
}
