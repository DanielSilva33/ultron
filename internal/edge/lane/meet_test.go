package lane

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
)

// TestMainMergedInBringsItsOwnLinks: a branch that merged main is written
// again on the commit it was cut from, so all main gained since is in its
// head. That is not the writer's: neither its links nor a file of no text.
func TestMainMergedInBringsItsOwnLinks(t *testing.T) {
	t.Parallel()
	r, _, _, _, _ := contentLooper(t, item)
	ctx, it := context.Background(), api.ItemDetail{Item: api.Item{ID: item, Touches: []string{"src/content"}}}
	dir := clone(t, r.Repo)
	commit(t, dir, "src/content/mine.ts", "x\n", "Add mine")
	commit(t, r.Repo.Path, "src/content/his.ts", "see https://his.dev/page\n", "Add his")
	commit(t, r.Repo.Path, "src/content/his.dat", "\x00\x01", "Add his data")
	sh(t, dir, "fetch", "-q", r.Repo.Path, "main")
	sh(t, dir, "merge", "-q", "--no-edit", "-m", "Take main in", "FETCH_HEAD")
	if red, err := r.strayLinks(ctx, it, fetched(t, r.Repo, dir)); red != "" || err != nil {
		t.Errorf("main's own: %q, %v", red, err)
	}
	commit(t, dir, "src/content/mine.dat", "\x00\x01", "Add my data")
	if red, err := r.strayLinks(ctx, it, fetched(t, r.Repo, dir)); err != nil || !strings.Contains(red, "git takes src/content/mine.dat for no text") {
		t.Errorf("its own beside it: %q, %v", red, err)
	}
	commit(t, dir, "src/content/mine.ts", "see https://stray.dev/x\n", "Name a page")
	if red, err := r.strayLinks(ctx, it, fetched(t, r.Repo, dir)); err != nil || !strings.Contains(red, "main: \"https://stray.dev/x\"") {
		t.Errorf("a link of its own: %q, %v", red, err)
	}
}

// TestSourcesACoauthorAndASend takes one content item from its research to the
// public address: the links code opened, one of which reads like a key, a head
// written again with the co-author's line, a round sent back on the way, one
// landing and one send of that very commit.
func TestSourcesACoauthorAndASend(t *testing.T) {
	t.Parallel()
	r, b, out, play, _ := contentLooper(t, "DEMO-1")
	r.Repo.Coauthor, r.Repo.Public = helper, NewMachine("/Users/alice", "alice")
	bare := public(t, r.Repo)
	was := at(t, bare)
	r.Land = func(ctx context.Context, id, sha, by string, seen int64) error {
		b.heads[id].Project = "demo-app"
		m, err := Lander{Repo: r.Repo, Brain: lander{b}, Projects: []string{"demo-app"}, Now: time.Now, Seen: seen, Dir: r.Dir}.Land(ctx, id, sha, by)
		if err != nil {
			return err
		}
		if err := Owe(ctx, r.Repo, r.Dir, id, or(sha, b.heads[id].ApprovedSHA), m, r.Now()); err != nil {
			return err
		}
		return b.land(ctx, id, sha, by, seen)
	}
	r.Publish = &Publisher{Project: r.Project, Repo: r.Repo, Dir: r.Dir, Address: bare, protocol: "file", Home: "/Users/alice", User: "alice", Now: r.Now}
	write(t, play, "answer", answerOf(linkA, playlist))
	write(t, play, "do-0", `mkdir -p src/content; echo 'a = "`+linkA+`"; b = "`+playlist+`"; c = "`+drive+`"' >src/content/a.ts; git add -A; git commit -qm "Add sources"; git rev-parse HEAD >"$PLAY/first"`)
	write(t, play, "do-1", `echo 'a = "`+linkA+`"; b = "`+playlist+`"' >src/content/a.ts; git add -A; git commit -q --amend -m "Add two sources"; echo more >src/content/b.md; git add -A; git commit -qm "Say more"; git log --format=%B main..HEAD >"$PLAY/messages"`)
	loop(t, r, func() bool { return strings.Contains(out.String(), "DEMO-1 is published") })

	if got := steps(t, r); got != "research:done links writer:done writer:done reviewer:done" {
		t.Errorf("the steps were %s", got)
	}
	// The link nobody opened is refused as what it reads like, under the name
	// the clone has for its commit.
	first := strings.TrimSpace(played(t, play, "first"))
	if s := played(t, play, "DEMO-1-writer-1"); !strings.Contains(s, "commit "+first[:12]+": src/content/a.ts holds what reads like a secret (entropy)") || strings.Contains(s, "1aB2cD3eF4") {
		t.Errorf("the second brief:\n%s", s)
	}
	if s := played(t, play, "DEMO-1-reviewer-0"); !strings.Contains(s, "`git log -p --text main..HEAD`") || !strings.Contains(s, playlist) {
		t.Errorf("the review's brief:\n%s", s)
	}
	head := b.heads["DEMO-1"].SHA
	if at(t, bare) != head || sh(t, r.Repo.Path, "rev-parse", "main") != head || arrived(t, bare) != 1 {
		t.Errorf("the address has %.12s after %d sends, the reviewed head is %.12s", at(t, bare), arrived(t, bare), head)
	}
	if ks := kinds(t, r.Publish); strings.Count(ks, EntryOwed) != 1 || strings.Count(ks, EntrySent) != 1 || strings.Contains(ks, EntrySendRefused) {
		t.Errorf("the journal is %s", ks)
	}
	if got, want := sh(t, bare, "log", "--reverse", "--format=%an %cn|%B|", was+"..main"), "Alice Alice|Add two sources\n\n"+helped+"\n|\nAlice Alice|Say more\n\n"+helped+"\n|"; got != want {
		t.Errorf("what was sent reads\n%s\nwant\n%s", got, want)
	}
	if strings.Contains(played(t, play, "messages"), "Helper") {
		t.Error("the session wrote that line itself")
	}
	if got := sh(t, bare, "show", "main:src/content/a.ts"); !strings.Contains(got, playlist) || strings.Contains(got, drive) {
		t.Errorf("the page reads %q", got)
	}
	es := entries(t, r)
	for _, e := range es {
		if e.Kind == EntryGate && e.Exit == "" && (e.Head != head || e.From == head || e.Names[head[:12]] != e.From[:12]) {
			t.Errorf("the green gate has %+v", e)
		}
	}
	if it := Fold(es, time.Now()).Items["DEMO-1"]; !it.Landed || it.Sources.Kept != 2 {
		t.Errorf("the tally is %+v", it)
	}
}
