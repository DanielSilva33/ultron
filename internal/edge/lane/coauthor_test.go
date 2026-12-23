package lane

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// The scan would stop this address in any other line: it is a tailnet's.
const helper, helped = "Helper Bot <bot@mac.tail1.ts.net>", "Co-Authored-By: Helper Bot <bot@mac.tail1.ts.net>"

// TestTheLaneNamesACoauthor: on each commit, as its last line and a trailer
// git reads; without the key a commit's message is what its session wrote.
func TestTheLaneNamesACoauthor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, tip := project(t)
	dir := clone(t, r)
	msgs := []string{"Add", "Change\n\nWhy: it was\nnot right.", "List\n\n- a\n- b\n\n---\n\nThe end"}
	for i, m := range msgs {
		commit(t, dir, "b.txt", strings.Repeat("b\n", i+1), m)
	}
	in := bundle(t, dir)
	plain, err := r.Fetch(ctx, item, in)
	if err != nil {
		t.Fatal(err)
	}
	if got := sh(t, r.Path, "log", "--format=%B", tip+".."+plain); strings.Contains(got, "Helper") {
		t.Errorf("without the key: %s", got)
	}
	r.Coauthor, r.Public = helper, NewMachine("/Users/alice", "alice")
	head, err := r.Fetch(ctx, item, in)
	if err != nil {
		t.Fatal(err)
	}
	shas := strings.Fields(sh(t, r.Path, "rev-list", "--reverse", tip+".."+head))
	if len(shas) != len(msgs) {
		t.Fatalf("%d commits, want %d", len(shas), len(msgs))
	}
	for i, sha := range shas {
		if _, got, _ := strings.Cut(string(rawObject(t, r.Path, "commit", sha)), "\n\n"); got != msgs[i]+"\n\n"+helped+"\n" {
			t.Errorf("message %d: %q", i, got)
		}
		if got := sh(t, r.Path, "log", "-1", "--format=%(trailers:key=co-authored-by,only)", sha); got != helped {
			t.Errorf("git reads %q as the trailers of %d", got, i)
		}
	}
	if again, err := r.Fetch(ctx, item, in); err != nil || again != head {
		t.Errorf("a second reading: %.12s, %v, want %.12s", again, err, head)
	}
	m, err := r.Merge(ctx, item, head)
	if err != nil || !m.FF {
		t.Fatalf("its landing: %+v, %v", m, err)
	}
	off := r
	off.Coauthor = ""
	if _, err := off.Merge(ctx, item, head); !errors.As(err, new(*RefusedError)) {
		t.Errorf("a project with no such key lands it: %v", err)
	}
}

// TestNoOtherTrailerLands: the one line is the lane's to write. A session's
// own is refused, the same one too. A landing by hand takes that one alone.
func TestNoOtherTrailerLands(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, _ := project(t)
	r.Coauthor = helper
	for name, c := range map[string]struct {
		msg  string
		hand bool // it lands by hand
	}{
		"the same one":      {"Add\n\n" + helped, true},
		"another's":         {"Add\n\nCo-Authored-By: Mallory <m@example.com>", false},
		"two":               {"Add\n\nCo-Authored-By: Mallory <m@example.com>\n" + helped, false},
		"two of the same":   {"Add\n\n" + helped + "\n" + helped, false},
		"a longer address":  {"Add\n\n" + helped + ".example.com", false},
		"one in the text":   {"Add\n\nco-authored-by: Mallory\n\n" + helped, false},
		"another key":       {"Add\n\nSigned-off-by: Alice <alice@example.com>", false},
		"one key more":      {"Add\n\nSigned-off-by: Alice <alice@example.com>\n" + helped, false},
		"a tool's own line": {"Add\n\nGenerated with Claude Code\n\n" + helped, false},
	} {
		dir := clone(t, r)
		head := commit(t, dir, "b.txt", "b\n", c.msg)
		if _, err := r.Fetch(ctx, item, bundle(t, dir)); !errors.As(err, new(*RefusedError)) || !strings.Contains(err.Error(), "carries a trailer") {
			t.Errorf("%s, of a session: %v", name, err)
		}
		sh(t, r.Path, "fetch", "-q", dir, "+refs/heads/item/"+item+":refs/heads/his")
		if _, err := r.Merge(ctx, item, head); (err == nil) != c.hand || err != nil && !strings.Contains(err.Error(), "carries a trailer") {
			t.Errorf("%s, by hand: %v", name, err)
		}
	}
}

// TestASendKnowsTheCoauthor: the lane's own line stops no send. The same
// address anywhere else does, and so does the line without the key.
func TestASendKnowsTheCoauthor(t *testing.T) {
	t.Parallel()
	const leak = "its message holds a private address (tailnet)"
	for name, c := range map[string]struct{ who, msg, want string }{
		"the lane's line":    {helper, "Add\n\n" + helped, ""},
		"in the text":        {helper, "Ask bot@mac.tail1.ts.net\n\n" + helped, leak},
		"with no such key":   {"", "Add\n\n" + helped, leak},
		"twice, for another": {helper, "Add\n\n" + helped + "\n\n" + helped, leak},
	} {
		p, bare, _ := publisher(t)
		p.Repo.Coauthor = c.who
		head := commit(t, p.Repo.Path, "b.txt", "b\n", c.msg)
		owe(t, p, head)
		if c.want != "" {
			wants(t, p, bare, c.want)
			continue
		}
		if _, err := p.Send(context.Background()); err != nil || at(t, bare) != head {
			t.Errorf("%s: %v", name, err)
		}
	}
}
