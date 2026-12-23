package lane

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// TestNothingInvisibleIsPublished: a character that shows nothing can spell a
// text no reader sees. Where commits are published it goes back at the take
// and stops a send; elsewhere it lands as before.
func TestNothingInvisibleIsPublished(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, _ := project(t)
	const line, name = "b.txt holds a character that shows nothing (hidden-text)", "a file's name holds a character that shows nothing (hidden-text)"
	for what, c := range map[string]struct{ file, text, want string }{
		"a zero-width space":        {"b.txt", "pay\u200bload\n", line},
		"a joiner between letters":  {"b.txt", "a\u200db\n", line},
		"a joiner behind an emoji":  {"b.txt", "\U0001f469\u200db\n", line},
		"a line turned around":      {"b.txt", "x \u202e y\n", line},
		"an isolate":                {"b.txt", "x \u2066 y\n", line},
		"tag characters":            {"b.txt", "a\U000e0068\U000e0069\n", line},
		"selectors behind a letter": {"b.txt", "a\ufe0fb\ufe0f\n", line},
		"two selectors in a row":    {"b.txt", "\u2764\ufe0f\ufe0e\n", line},
		"the other selectors":       {"b.txt", "\u2764\U000e0101\n", line},
		"a filler":                  {"b.txt", "a\u3164b\n", line},
		"a mark in mid-file":        {"b.txt", "a\n\ufeffb\n", line},
		"a mark in mid-line":        {"b.txt", "a\ufeffb\n", line},
		"a mark in a later part":    {"a.txt", "one\n\ufeffb\n", strings.Replace(line, "b.txt", "a.txt", 1)},
		"in a name":                 {"b\u200b.txt", "b\n", name},
		"accents and other scripts": {"b.txt", "voil\u00e0, cafe\u0301, \u4f60\u597d, \u0645\u0631\u062d\u0628\u0627\r\n", ""},
		"an emoji of several":       {"b.txt", "\U0001f469\u200d\U0001f4bb \U0001f469\U0001f3fd\u200d\U0001f4bb \u2764\ufe0f\u200d\U0001f525 1\ufe0f\u20e3 \u2764\ufe0f\n", ""},
		"the mark a file starts by": {"b.txt", "\ufeffa\nb\n", ""},
		"a picture":                 {"b.png", "\x89PNG\x00\xff\u200b\x00", ""},
	} {
		dst := clone(t, r)
		commit(t, dst, c.file, c.text, "Add")
		sh(t, dst, "rm", "-q", c.file)
		commit(t, dst, "c.txt", "c\n", "Take it out")
		in := bundle(t, dst)
		if _, err := r.Fetch(ctx, item, in); err != nil {
			t.Errorf("%s, and nothing is published: %v", what, err)
		}
		open := r
		open.Public = NewMachine("/Users/alice", "alice")
		_, err := open.Fetch(ctx, item, in)
		if c.want == "" && err != nil || c.want != "" && (!errors.As(err, new(*RefusedError)) || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: %v, want %q", what, err, c.want)
		}
	}
	p, bare, _ := publisher(t)
	owe(t, p, commit(t, p.Repo.Path, "b.txt", "b\n", "Say\u200b it"))
	wants(t, p, bare, "its message holds a character that shows nothing (hidden-text)")
	head := commit(t, p.Repo.Path, "b.txt", "a\u200bb\n", "Change it")
	owe(t, p, head)
	wants(t, p, bare, line)
}
