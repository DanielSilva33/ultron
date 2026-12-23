package lane

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

// still keeps git from tidying a repository up in the background after a push:
// it writes there while the test's folder is being removed.
func still(t *testing.T, dir string) {
	t.Helper()
	for _, k := range []string{"receive.autogc", "maintenance.auto"} {
		sh(t, dir, "config", k, "false")
	}
	sh(t, dir, "config", "gc.auto", "0")
}

// public is a bare repository in place of GitHub's, holding r's main as it is
// now. Each push that arrives leaves a line in its folder's "arrived".
func public(t *testing.T, r Repo) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "public.git")
	sh(t, filepath.Dir(dir), "init", "-q", "--bare", "-b", "main", dir)
	still(t, dir)
	sh(t, r.Path, "push", "-q", dir, "main:main")
	hook := filepath.Join(dir, "hooks", "post-receive")
	write(t, dir, "hooks/post-receive", "#!/bin/sh\ncat >>\"$GIT_DIR/arrived\"\n")
	if err := os.Chmod(hook, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func arrived(t *testing.T, bare string) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(bare, "arrived"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return strings.Count(string(b), "\n")
}

// publisher sends over git's own file transport: no test has a network.
func publisher(t *testing.T) (p *Publisher, bare string, clock *time.Time) {
	t.Helper()
	r, _ := project(t)
	bare, now := public(t, r), time.Now()
	return &Publisher{Project: "demo-app", Repo: r, Dir: filepath.Join(t.TempDir(), "demo-app"), Address: bare, protocol: "file",
		Home: "/Users/alice", User: "alice", Now: func() time.Time { return now }}, bare, &now
}

func owe(t *testing.T, p *Publisher, sha string) {
	t.Helper()
	if err := Owe(context.Background(), p.Repo, p.Dir, item, sha, Merge{SHA: sha}, p.Now()); err != nil {
		t.Fatal(err)
	}
}

func at(t *testing.T, bare string) string { t.Helper(); return sh(t, bare, "rev-parse", "main") }

func kinds(t *testing.T, p *Publisher) string {
	t.Helper()
	es, err := journalOf(p.Dir).Read()
	if err != nil {
		t.Fatal(err)
	}
	var ks []string
	for _, e := range es {
		ks = append(ks, e.Kind)
	}
	return strings.Join(ks, " ")
}

// wants fails unless a send ends in an error with want in it, and main of the
// address stays where it was.
func wants(t *testing.T, p *Publisher, bare, want string) {
	t.Helper()
	was := at(t, bare)
	if said, err := p.Send(context.Background()); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("sent %q, %v; want %q", said, err, want)
	}
	if got := at(t, bare); got != was {
		t.Errorf("main of the address moved to %.12s", got)
	}
}

// TestPublishSendsTheLandedCommit: that commit and nothing beside it, by none
// of the project's own config.
func TestPublishSendsTheLandedCommit(t *testing.T) {
	t.Parallel()
	p, bare, _ := publisher(t)
	landed := commit(t, p.Repo.Path, "b.txt", "b\n", "Add b")
	sh(t, p.Repo.Path, "tag", "-a", "v1", "-m", "v1")
	sh(t, p.Repo.Path, "config", "push.followTags", "true")
	sh(t, p.Repo.Path, "config", "url."+filepath.Join(t.TempDir(), "elsewhere")+".insteadOf", bare)
	write(t, p.Repo.Path, ".git/hooks/pre-push", "#!/bin/sh\ntouch ran\n")
	if err := os.Chmod(filepath.Join(p.Repo.Path, ".git/hooks/pre-push"), 0o755); err != nil {
		t.Fatal(err)
	}
	owe(t, p, landed)
	commit(t, p.Repo.Path, "c.txt", "c\n", "His own, after it")
	if due, err := p.due(); !due || err != nil {
		t.Fatalf("due %v, %v", due, err)
	}
	before := sh(t, p.Repo.Path, "for-each-ref")
	said, err := p.Send(context.Background())
	if err != nil || !strings.Contains(said, "DEMO-1 is published") {
		t.Fatalf("%q, %v", said, err)
	}
	if got := at(t, bare); got != landed {
		t.Errorf("the address has %.12s, want the landed %.12s", got, landed)
	}
	if refs := sh(t, bare, "for-each-ref", "--format=%(refname)"); refs != "refs/heads/main" {
		t.Errorf("the address has the refs %q", refs)
	}
	if exists(filepath.Join(p.Repo.Path, "ran")) {
		t.Error("the project's hook ran")
	}
	if after := sh(t, p.Repo.Path, "for-each-ref"); after != before {
		t.Errorf("the project's refs changed:\n%s", after)
	}
	if due, _ := p.due(); due {
		t.Error("it is still due")
	}
	if said, err := p.Send(context.Background()); err != nil || !strings.Contains(said, "nothing is owed") || arrived(t, bare) != 1 {
		t.Errorf("a second send: %q, %v, %d arrived", said, err, arrived(t, bare))
	}
	if got := kinds(t, p); got != "owed sent" {
		t.Errorf("the journal has %q", got)
	}
}

// TestPublishToAnEmptyAddress reads the whole history, not the last commits.
func TestPublishToAnEmptyAddress(t *testing.T) {
	t.Parallel()
	p, _, _ := publisher(t)
	bare := filepath.Join(t.TempDir(), "empty.git")
	sh(t, filepath.Dir(bare), "init", "-q", "--bare", bare)
	still(t, bare)
	p.Address = bare
	commit(t, p.Repo.Path, "b.txt", "see /Users/alice/x\n", "Add b")
	owe(t, p, commit(t, p.Repo.Path, "b.txt", "b\n", "Remove it"))
	if _, err := p.Send(context.Background()); err == nil || !strings.Contains(err.Error(), "b.txt holds a path of this Mac (home)") {
		t.Fatalf("got %v", err)
	}
	if refs := sh(t, bare, "for-each-ref"); refs != "" {
		t.Errorf("the address got %s", refs)
	}
	p.Home, p.User = "", ""
	if _, err := p.Send(context.Background()); err != nil {
		t.Errorf("a clean one: %v", err)
	}
}

// TestPublishIsNeverForced: a main that went another way stays, seen before
// the send or moved under it.
func TestPublishIsNeverForced(t *testing.T) {
	t.Parallel()
	p, bare, _ := publisher(t)
	other := filepath.Join(t.TempDir(), "other")
	sh(t, filepath.Dir(other), "clone", "-q", bare, other)
	owe(t, p, commit(t, p.Repo.Path, "b.txt", "b\n", "Add b"))

	calls := 0
	p.Halted = func() bool { // asked at the start, then last before the send
		if calls++; calls == 2 {
			commit(t, other, "theirs.txt", "moved under it\n", "Theirs")
			sh(t, other, "push", "-q", "origin", "main")
		}
		return false
	}
	if _, err := p.Send(context.Background()); err == nil || !strings.Contains(err.Error(), "try 1 of 6 failed") {
		t.Errorf("a main that moved under the send: %v", err)
	}
	if at(t, bare) != sh(t, other, "rev-parse", "HEAD") || arrived(t, bare) != 1 {
		t.Error("their commit is gone from the address")
	}
	p.Halted = nil
	wants(t, p, bare, "somebody else pushed there")
	// Known here, but on another line.
	sh(t, p.Repo.Path, "fetch", "-q", bare, "main")
	wants(t, p, bare, "which this commit does not follow")
	if due, _ := p.due(); due {
		t.Error("a refused one is tried again by itself")
	}
	if got := kinds(t, p); got != "owed send_failed send_refused send_refused" {
		t.Errorf("the journal has %q", got)
	}
}

// TestPublishStopsALeak: what must not become public is named by its file
// and rule, never by its value, even when a later commit took it out.
func TestPublishStopsALeak(t *testing.T) {
	t.Parallel()
	key := scanner.Canaries()[0]
	for name, c := range map[string]struct{ file, text, msg, want, value string }{
		"a secret":              {"b.txt", key.Value + "\n", "Add", "b.txt holds what reads like a secret (", key.Needle},
		"the home folder":       {"b.txt", "open /Users/Alice/www/x\n", "Add", "b.txt holds a path of this Mac (home)", "www/x"},
		"as a claude folder":    {"b.txt", "projects/-Users-alice-www\n", "Add", "b.txt holds a path of this Mac (home)", "-www"},
		"in an address":         {"b.txt", "?at=%2FUsers%2Falice%2Fwww\n", "Add", "b.txt holds a path of this Mac (home)", "%2Fwww"},
		"the user in a path":    {"b.txt", `"/Volumes/data/alice/x"` + "\n", "Add", "b.txt holds a path of this Mac (user name)", "Volumes"},
		"the user's ~":          {"b.txt", "~alice/x\n", "Add", "b.txt holds a path of this Mac (user name)", "~alice"},
		"in a file's address":   {"b.txt", "file:///srv/alice/x\n", "Add", "b.txt holds a path of this Mac (user name)", "srv"},
		"in a message":          {"b.txt", "b\n", "Fix /Users/alice/x", "its message holds a path of this Mac (home)", "alice"},
		"in a picture":          {"b.png", "\x89PNG\x00\x01/Users/alice/x\x00", "Add", "b.png holds a path of this Mac (home)", "alice"},
		"a private address":     {"b.txt", "host: 192.168.1.10:80\n", "Add", "b.txt holds a private address", "1.10"},
		"one at a line's end":   {"b.txt", "it is 100.101.2.3.\n", "Add", "b.txt holds a private address", "101.2"},
		"a private v6 address":  {"b.txt", "[fd7a:115c:a1e0::1]\n", "Add", "b.txt holds a private address", "115c"},
		"a tailnet name":        {"b.txt", "http://mac.tail1.ts.net/\n", "Add", "b.txt holds a private address (tailnet)", "tail1"},
		"an environment file":   {"web/.env", "A=1\n", "Add", "web/.env is an environment file (env-file)", "A=1"},
		"an environment's file": {"web/.env.local", "A=1\n", "Add", "web/.env.local is an environment file", "A=1"},
	} {
		t.Run(name, func(t *testing.T) {
			p, bare, _ := publisher(t)
			commit(t, p.Repo.Path, c.file, c.text, c.msg)
			sh(t, p.Repo.Path, "rm", "-q", c.file)
			owe(t, p, commit(t, p.Repo.Path, "c.txt", "c\n", "Take it out"))
			wants(t, p, bare, c.want)
			es, err := journalOf(p.Dir).Read()
			if err != nil {
				t.Fatal(err)
			}
			refused := false
			for _, e := range es { // its times and ids are digits too: a value could be in one by chance
				refused = refused || e.Kind == EntrySendRefused && strings.Contains(e.Why, c.want)
				if strings.Contains(e.Why, c.value) {
					t.Errorf("the journal says %s", e.Why)
				}
			}
			if !refused {
				t.Errorf("the journal has no refusal: %+v", es)
			}
			if arrived(t, bare) != 0 {
				t.Error("something arrived")
			}
		})
	}
}

// TestFetchRefusesWhatMayNotBePublic: with an address, the head goes back to
// its writer for what the send would refuse; without one it lands as before.
func TestFetchRefusesWhatMayNotBePublic(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, _ := project(t)
	for name, c := range map[string]struct{ file, text, msg, want string }{
		"the home folder":       {"b.txt", "open /Users/Alice/www/x\n", "Add", "b.txt holds a path of this Mac (home)"},
		"in a message":          {"b.txt", "b\n", "Fix /Users/alice/www/x", "its message holds a path of this Mac (home)"},
		"a folder of that name": {"srv/alice/www/x", "b\n", "Add", ""},
		"a private address":     {"b.txt", "host: 192.168.1.10:80\n", "Add", "b.txt holds a private address"},
		"an environment file":   {"web/.env.local", "A=1\n", "Add", "web/.env.local is an environment file (env-file)"},
		"one of an odd folder":  {"a\u00e7\u00e3o/.env", "A=1\n", "Add", `"a\u00e7\u00e3o/.env" is an environment file (env-file)`},
		"an empty one":          {".env", "", "Add", ".env is an environment file (env-file)"},
		"its example":           {".env.example", "A=\n", "Add", ""},
	} {
		dst := clone(t, r)
		commit(t, dst, c.file, c.text, c.msg)
		sh(t, dst, "rm", "-q", c.file)
		commit(t, dst, "c.txt", "c\n", "Take it out")
		in := bundle(t, dst)
		if _, err := r.Fetch(ctx, item, in); err != nil {
			t.Errorf("%s, and nothing is published: %v", name, err)
		}
		open := r
		open.Public = NewMachine("/Users/alice", "alice")
		_, err := open.Fetch(ctx, item, in)
		if c.want == "" {
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		if !errors.As(err, new(*RefusedError)) || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "www") || strings.Contains(err.Error(), "1.10") {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	// Main has one already, as private projects do: taking it out is no fault.
	commit(t, r.Path, ".env", "A=1\n", "His")
	dst := clone(t, r)
	sh(t, dst, "rm", "-q", ".env")
	sh(t, dst, "commit", "-qm", "Take it out")
	r.Public = NewMachine("/Users/alice", "alice")
	if _, err := r.Fetch(ctx, item, bundle(t, dst)); err != nil {
		t.Errorf("its removal: %v", err)
	}
}

// TestAMessageGitHubActsOnGoesBack: where commits are published, and nowhere
// else. The example in the refusal is one that passes.
func TestAMessageGitHubActsOnGoesBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, _ := project(t)
	const calls, shuts, names = "it calls somebody", "it closes an issue", "it names an issue of a repository"
	for msg, want := range map[string]string{
		"Thank @alice":                               calls,
		"@alice asked":                               calls,
		"Add\n\nSeen by (@acme/team)":                calls,
		"Move to @types/node":                        calls,
		"Fix #12":                                    shuts,
		"Add\n\nThis FIXES: #1, and more":            shuts,
		"Add\n\nresolved\ngh-3":                      shuts,
		"Add\n\n**closes** #4":                       shuts,
		"See alice/demo-app#1":                       names,
		"Add\n\nas in alice#7":                       names,
		"See https://GitHub.com/alice/app/issues/3":  names,
		"See http://www.github.com/alice/app/pull/3": names,
		"Fixes alice/app#1":                          names,
		plainly:                                      "",
		"Fix the 12 colours of #fff and #3":          "",
		"Use react@19.0.0 of bob@example.com":        "",
		"Prefix #3 of https://github.com/alice/app":  "",
	} {
		dir := clone(t, r)
		commit(t, dir, "b.txt", "b\n", msg)
		in := bundle(t, dir)
		if _, err := r.Fetch(ctx, item, in); err != nil {
			t.Errorf("%q, and nothing is published: %v", msg, err)
		}
		open := r
		open.Public = NewMachine("/Users/alice", "alice")
		_, err := open.Fetch(ctx, item, in)
		if want == "" {
			if err != nil {
				t.Errorf("%q: %v", msg, err)
			}
			continue
		}
		if !errors.As(err, new(*RefusedError)) || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), plainly) {
			t.Errorf("%q: %v, want %q", msg, err, want)
		}
	}
	for _, public := range []bool{false, true} {
		if got := strings.Contains((Brief{Item: item, Public: public}).Text(), "no @name in one"); got != public {
			t.Errorf("published %v: the brief says so %v", public, got)
		}
	}
}

// TestALeakGoesBackToItsWriter: no gate, no review; the next session is told
// the file and the rule, mends it, and the item lands.
func TestALeakGoesBackToItsWriter(t *testing.T) {
	t.Parallel()
	r, b, _, play := looper(t, "DEMO-1")
	r.Repo.Public = NewMachine("/Users/alice", "alice")
	write(t, play, "do-0", `echo "see /Users/alice/www/x" >b.txt; git add -A; git commit -qm "Add it"`)
	write(t, play, "do-1", `git reset -q --hard main; echo b >b.txt; git add -A; git commit -qm "Add it"`)
	loop(t, r, func() bool { return b.state("DEMO-1") == "done" })
	brief, _ := os.ReadFile(filepath.Join(play, "DEMO-1-writer-1"))
	if !strings.Contains(string(brief), "no @name in one") || !strings.Contains(string(brief), "the head was refused: commit ") || !strings.Contains(string(brief), "b.txt holds a path of this Mac (home)") || strings.Contains(string(brief), "alice/www") {
		t.Errorf("the second writer's brief:\n%s", brief)
	}
	if it := Fold(entries(t, r), time.Now()).Items["DEMO-1"]; it.Attempts != 1 {
		t.Errorf("it cost %d attempts, want 1", it.Attempts)
	}
}

// TestPublishAccept: a refused send lists every hit, and his word lets one
// out: that rule, at that place, of that commit.
func TestPublishAccept(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p, bare, _ := publisher(t)
	key := scanner.Canaries()[0]
	secret := key.Value + "/.env"
	write(t, p.Repo.Path, "a b.txt", "host: 192.168.1.10:80\n/Users/alice/x\n/Users/alice/y\n")
	write(t, p.Repo.Path, secret, "/Users/alice/x\n")
	first := commit(t, p.Repo.Path, "b.txt", "10.1.2.3 and mac.tail1.ts.net\n", "Fix /Users/alice/x")
	sh(t, p.Repo.Path, "rm", "-q", "b.txt", "a b.txt", secret)
	second := commit(t, p.Repo.Path, "b.txt", "10.1.2.3\n", "Add")
	owe(t, p, second)

	list := func(accept ...string) (all []string) {
		t.Helper()
		var as []Accept
		for _, s := range accept {
			a, err := ParseAccept(s)
			if err != nil {
				t.Fatal(err)
			}
			as = append(as, a)
		}
		_, err := p.Send(ctx, as...)
		no := (*RefusedError)(nil)
		if !errors.As(err, &no) {
			t.Fatalf("accept %q: %v", accept, err)
		}
		for _, l := range no.List {
			if strings.Contains(l, key.Needle) || strings.Contains(l, "1.10") {
				t.Errorf("a value is in %s", l)
			}
			_, l, _ = strings.Cut(l, "--accept ")
			all = append(all, strings.Trim(l, "'"))
		}
		slices.Sort(all)
		return all
	}
	all := list()
	one, two := first+":", second+":"
	want := []string{one + "home:%message", one + `home:"a b.txt"`, one + `private-address:"a b.txt"`, one + "private-address:b.txt", one + "tailnet:b.txt", two + "private-address:b.txt"}
	for _, w := range want {
		if !slices.Contains(all, w) {
			t.Errorf("the list has no %s:\n%s", w, strings.Join(all, "\n"))
		}
	}
	for _, at := range []string{"home:%file", "env-file:%file", key.Rule + ":%name"} {
		if !slices.ContainsFunc(all, func(l string) bool { return strings.HasPrefix(l, one+at) }) {
			t.Errorf("%s: a file whose name is a secret has no such place:\n%s", at, strings.Join(all, "\n"))
		}
	}
	line, err := PublishStatus("demo-app", p.Dir, false)
	if err != nil || !strings.Contains(line, fmt.Sprintf("%d hits, `ultron lane publish demo-app` lists each", len(all))) {
		t.Errorf("status: %s, %v", line, err)
	}

	// One word, one hit less: not the same rule elsewhere, nor another there.
	left := list(one + "private-address:b.txt")
	if gone := slices.DeleteFunc(slices.Clone(all), func(l string) bool { return slices.Contains(left, l) }); len(left) != len(all)-1 || !slices.Equal(gone, []string{one + "private-address:b.txt"}) {
		t.Errorf("accepting one let out %q", gone)
	}
	es, err := journalOf(p.Dir).Read()
	if err != nil {
		t.Fatal(err)
	}
	kept := slices.DeleteFunc(es, func(e Entry) bool { return e.Kind != EntryAccepted })
	if len(kept) != 1 || kept[0].Head != first || kept[0].Why != "private-address:b.txt" || kept[0].By != string(domain.PrincipalOperator) || kept[0].At.IsZero() {
		t.Errorf("the journal has %+v", kept)
	}
	// A slip is no word, and takes the good one beside it down with it.
	for _, slip := range []string{one + "private-address:c.txt", two + "tailnet:b.txt", strings.Repeat("0", 40) + ":home:%message"} {
		a, _ := ParseAccept(slip)
		good, _ := ParseAccept(two + "private-address:b.txt")
		if _, err := p.Send(ctx, good, a); err == nil || !strings.Contains(err.Error(), "no hit in what is to be sent is "+slip) {
			t.Errorf("%s: %v", slip, err)
		}
	}
	if again := list(); !slices.Equal(again, left) {
		t.Errorf("after the slips: %q", again)
	}
	if arrived(t, bare) != 0 {
		t.Fatal("something arrived")
	}

	var rest []Accept
	for _, s := range left {
		a, err := ParseAccept(s)
		if err != nil {
			t.Fatal(err)
		}
		rest = append(rest, a)
	}
	// The network fails: his words stand for the next try, and for a newer main.
	p.Address = filepath.Join(t.TempDir(), "gone.git")
	if _, err := p.Send(ctx, rest...); err == nil {
		t.Fatal("sent to nowhere")
	}
	p.Address = bare
	if _, err := p.Send(ctx, rest...); err != nil || at(t, bare) != second {
		t.Fatalf("all accepted: %v", err)
	}
	if _, err := p.Send(ctx, rest...); err == nil || !strings.Contains(err.Error(), "nothing is accepted") {
		t.Errorf("with nothing owed: %v", err)
	}
	owe(t, p, commit(t, p.Repo.Path, "b.txt", "10.1.2.3 again\n", "Again"))
	wants(t, p, bare, "b.txt holds a private address")
}

// TestAWordForANameKeepsItsFileIn: the name of a file and what is in it are
// two places. His word for the one lets no hit of the same rule in the other out.
func TestAWordForANameKeepsItsFileIn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p, bare, _ := publisher(t)
	sha := commit(t, p.Repo.Path, "10.1.2.3/b.txt", "10.4.5.6\n", "Add")
	owe(t, p, sha)
	name, file := sha+":private-address:%name1", sha+":private-address:%file1"
	for _, c := range []struct{ word, left string }{{name, file}, {file, ""}} {
		a, err := ParseAccept(c.word)
		if err != nil {
			t.Fatal(err)
		}
		_, err = p.Send(ctx, a)
		no := (*RefusedError)(nil)
		switch {
		case c.left == "" && err == nil && at(t, bare) == sha:
		case c.left == "" || !errors.As(err, &no) || len(no.List) != 1 || !strings.HasSuffix(no.List[0], " --accept "+c.left):
			t.Fatalf("his word for %s: %v, %+v", c.word, err, no)
		}
	}
}

// TestAcceptedHitsStand for the executor's own later try.
func TestAcceptedHitsStand(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p, bare, _ := publisher(t)
	sha := commit(t, p.Repo.Path, "b.txt", "10.1.2.3\n", "Add")
	owe(t, p, sha)
	a, err := ParseAccept(sha + ":private-address:b.txt")
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	p.Halted = func() bool { calls++; return calls == 2 } // after the scan
	if _, err := p.Send(ctx, a); err == nil || !strings.Contains(err.Error(), "halted") {
		t.Fatal(err)
	}
	p.Halted = nil
	newer := commit(t, p.Repo.Path, "c.txt", "c\n", "Add c")
	owe(t, p, newer)
	if _, err := p.Send(ctx); err != nil || at(t, bare) != newer {
		t.Errorf("the next try: %v", err)
	}
}

func TestParseAccept(t *testing.T) {
	t.Parallel()
	full := strings.Repeat("0123456789", 4)
	for s, want := range map[string]string{
		full + ":hex:a:b.txt":    "",
		full[:12] + ":hex:b.txt": "COMMIT:RULE:PLACE",
		full[:39] + ":hex:b.txt": "COMMIT:RULE:PLACE",
		full + ":hex":            "COMMIT:RULE:PLACE",
		full + ":hex:":           "COMMIT:RULE:PLACE",
		full + "::b.txt":         "COMMIT:RULE:PLACE",
		"HEAD:hex:b.txt":         "COMMIT:RULE:PLACE",
		full + ":login:b.txt":    "is never accepted",
	} {
		if a, err := ParseAccept(s); want == "" && (err != nil || a.String() != s) || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v, %v", s, a, err)
		}
	}
	a, h := Accept{Commit: full, Rule: "hex", Place: "b.txt"}, hit{commit: full, rule: "hex", place: "b.txt"}
	if !a.takes(h) {
		t.Error("it does not take the hit it names")
	}
	if h.commit = full[:39] + "0"; a.takes(h) {
		t.Error("it takes the hit of a commit that only starts alike")
	}
}

// TestPublishTakesWhatIsPublic: what the address has already is not judged
// again, nor its removal, nor what only looks like this Mac.
func TestPublishTakesWhatIsPublic(t *testing.T) {
	t.Parallel()
	p, bare, _ := publisher(t)
	commit(t, p.Repo.Path, "old.txt", "/Users/alice/x 10.1.2.3\n", "Old")
	commit(t, p.Repo.Path, ".env", "A=1\n", "Old too")
	sh(t, p.Repo.Path, "push", "-q", bare, "main")
	sh(t, p.Repo.Path, "rm", "-q", ".env", "old.txt")
	commit(t, p.Repo.Path, "b.txt", "https://github.com/alice/demo-app github.com/alice (linkedin.com/in/alice) @alice/ui tests/alice/x /alice33/ malice/alice.txt\n"+
		"127.0.0.1 0.0.0.0 10.0.0.0/8 v10.1.2.3 1.10.1.2.3 8.8.8.8 172.32.1.1 fc:1 /Users/"+"you/x\n", "Add") // in two parts: no file here names a home
	owe(t, p, commit(t, p.Repo.Path, ".env.example", "A=\n", "Say what it needs"))
	if _, err := p.Send(context.Background()); err != nil {
		t.Error(err)
	}
}

// TestPublishRetriesAreBounded: six tries, further and further apart, the last
// after a cut of two hours; the
// next landing pays the older debt and starts the count again.
func TestPublishRetriesAreBounded(t *testing.T) {
	t.Parallel()
	p, bare, clock := publisher(t)
	first := commit(t, p.Repo.Path, "b.txt", "b\n", "Add b")
	owe(t, p, first)
	p.Address = filepath.Join(t.TempDir(), "gone.git")
	start, tries := *clock, []string{}
	for range 1000 { // minutes, well past what a seventh would wait
		due, err := p.due()
		if err != nil {
			t.Fatal(err)
		}
		if due {
			tries = append(tries, clock.Sub(start).String())
			if _, err := p.Send(context.Background()); err == nil || strings.Contains(err.Error(), p.Address) {
				t.Fatalf("try %d: %v", len(tries), err)
			}
		}
		*clock = clock.Add(time.Minute)
	}
	if got := strings.Join(tries, " "); got != "0s 1m0s 5m0s 21m0s 1h25m0s 2h29m0s" {
		t.Errorf("tried at %s", got)
	}
	line, err := PublishStatus("demo-app", p.Dir, false)
	if err != nil || !strings.Contains(line, "nothing was ever published · DEMO-1 landed and is not published ("+first[:12]+"), 6 tries failed") ||
		!strings.Contains(line, "ultron lane publish demo-app") || !strings.Contains(line, "does not appear to be a git repository") {
		t.Errorf("status: %s, %v", line, err)
	}
	// By hand it is tried all the same.
	wants(t, p, bare, "7 tries failed")

	second := commit(t, p.Repo.Path, "c.txt", "c\n", "Add c")
	owe(t, p, second)
	p.Address = bare
	if due, _ := p.due(); !due {
		t.Fatal("a newer landing is not tried")
	}
	if _, err := p.Send(context.Background()); err != nil || at(t, bare) != second {
		t.Errorf("the newer main: %v, the address has %.12s", err, at(t, bare))
	}
	if line, _ = PublishStatus("demo-app", p.Dir, false); !strings.Contains(line, second[:12]+" was published") || strings.Contains(line, "is not published") {
		t.Errorf("status: %s", line)
	}
}

// TestPublishAfterARestart: a send that arrived and was not written down is
// not made twice, and one that was cut before it arrived is made.
func TestPublishAfterARestart(t *testing.T) {
	t.Parallel()
	p, bare, _ := publisher(t)
	landed := commit(t, p.Repo.Path, "b.txt", "b\n", "Add b")
	owe(t, p, landed)
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	p.Halted = func() bool {
		if calls++; calls == 2 {
			cancel()
		}
		return false
	}
	if _, err := p.Send(ctx); err == nil || !strings.Contains(err.Error(), "was stopped") || at(t, bare) == landed {
		t.Fatalf("a send cut short: %v", err)
	}
	if got := kinds(t, p); got != "owed" {
		t.Errorf("the stop is in the journal: %q", got)
	}
	if due, _ := p.due(); !due {
		t.Error("the debt is lost")
	}

	sh(t, p.Repo.Path, "push", "-q", bare, landed+":main") // it arrives, and the process dies
	if said, err := p.Send(context.Background()); err != nil || !strings.Contains(said, "as it was already") {
		t.Errorf("%q, %v", said, err)
	}
	if n := arrived(t, bare); n != 1 {
		t.Errorf("%d pushes arrived, want 1", n)
	}
	if got := kinds(t, p); got != "owed sent" {
		t.Errorf("the journal has %q", got)
	}
}

func TestPublishIsHeld(t *testing.T) {
	t.Parallel()
	p, bare, _ := publisher(t)
	owe(t, p, commit(t, p.Repo.Path, "b.txt", "b\n", "Add b"))
	p.Halted = func() bool { return true }
	wants(t, p, bare, "halted")
	calls := 0
	p.Halted = func() bool { calls++; return calls == 2 } // during the scan
	wants(t, p, bare, "halted")
	p.Halted = nil
	if err := WriteStop(p.Dir, "his word"); err != nil {
		t.Fatal(err)
	}
	wants(t, p, bare, "stopped: his word")
	if got := kinds(t, p); got != "owed" || arrived(t, bare) != 0 {
		t.Errorf("held, and the journal has %q", got)
	}
	if err := os.Remove(stopPath(p.Dir)); err != nil {
		t.Fatal(err)
	}
	sh(t, p.Repo.Path, "reset", "-q", "--hard", "HEAD~1") // he took it back
	wants(t, p, bare, "main does not hold it any more")
}

// TestAnAddressRefusedLaterGetsNothing: he may name the company while an
// executor runs that owes it a commit.
func TestAnAddressRefusedLaterGetsNothing(t *testing.T) {
	t.Parallel()
	r, _, _, out := watched(t, wantRequests)
	landed := lands(t, r, "b.txt")
	bare, no := r.Publish.Address, errors.New("the company's organisation")
	was := at(t, bare)
	r.Publish.Allowed = func() error { return no }
	r.publish(context.Background())
	wants(t, r.Publish, bare, no.Error())
	calls := 0
	r.Publish.Allowed = func() error { // during the scan
		if calls++; calls == 2 {
			return no
		}
		return nil
	}
	wants(t, r.Publish, bare, no.Error())
	if got := kinds(t, r.Publish); got != "owed" || at(t, bare) != was || !strings.Contains(out.String(), no.Error()) {
		t.Errorf("the journal has %q, the executor said %q", got, out.String())
	}
	r.Publish.Allowed = func() error { return nil }
	if r.publish(context.Background()); at(t, bare) != landed {
		t.Errorf("allowed again, the address has %.12s, want %.12s", at(t, bare), landed)
	}
}

// TestOwe: a landing found done again owes what main got from it, and an
// older one never takes the place of a newer.
func TestOwe(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p, _, _ := publisher(t)
	head := func() string {
		es, err := journalOf(p.Dir).Read()
		if err != nil {
			t.Fatal(err)
		}
		return foldDebt(es).Head
	}
	dst := clone(t, p.Repo)
	commit(t, dst, "b.txt", "b\n", "Add b")
	work := fetched(t, p.Repo, dst)
	commit(t, p.Repo.Path, "c.txt", "c\n", "His")
	m, err := p.Repo.Merge(ctx, item, work)
	if err != nil || m.FF {
		t.Fatalf("%+v, %v", m, err)
	}
	if err := p.Repo.Advance(ctx, m); err != nil {
		t.Fatal(err)
	}
	later := commit(t, p.Repo.Path, "d.txt", "d\n", "His, later")
	again, err := p.Repo.Merge(ctx, item, work)
	if err != nil || !again.Done {
		t.Fatalf("%+v, %v", again, err)
	}
	if err := Owe(ctx, p.Repo, p.Dir, item, work, again, p.Now()); err != nil || head() != m.SHA {
		t.Errorf("owed %.12s, want the merge %.12s (%v)", head(), m.SHA, err)
	}
	owe(t, p, later)
	if err := Owe(ctx, p.Repo, p.Dir, item, work, again, p.Now()); err != nil || head() != later {
		t.Errorf("owed %.12s, want the newer %.12s (%v)", head(), later, err)
	}
	if err := Owe(ctx, p.Repo, p.Dir, "DEMO-2", later, Merge{Tip: later, Done: true}, p.Now()); err != nil || kinds(t, p) != "owed owed held" || head() != later {
		t.Errorf("one commit owed twice, or DEMO-2 is lost: %q (%v)", kinds(t, p), err)
	}
	if err := Owe(ctx, p.Repo, p.Dir, "DEMO-2", later, Merge{Tip: later, Done: true}, p.Now()); err != nil || kinds(t, p) != "owed owed held" {
		t.Errorf("DEMO-2 is noted twice: %q (%v)", kinds(t, p), err)
	}
}

// TestPublishKeepsTheLogin asks for one over HTTP: it reaches the server and
// nothing else, not even what other programs of this user can read.
func TestPublishKeepsTheLogin(t *testing.T) {
	p, bare, _ := publisher(t)
	token := "gho" + "_" + strings.Repeat("Zq4", 12) // no real one
	secret := filepath.Join(t.TempDir(), "login")
	write(t, filepath.Dir(secret), "login", token)
	helperEnv := filepath.Join(filepath.Dir(secret), "env")
	p.Helper = func() (string, error) {
		return fmt.Sprintf(`!f() { env >'%s'; [ "$1" = get ] || exit 0; echo username=alice; printf 'password=%%s\n' "$(cat '%s')"; }; f`, helperEnv, secret), nil
	}
	exe := sh(t, bare, "--exec-path")
	backend := &cgi.Handler{Path: filepath.Join(exe, "git-http-backend"), Env: []string{"GIT_PROJECT_ROOT=" + filepath.Dir(bare), "GIT_HTTP_EXPORT_ALL=1", "REMOTE_USER=alice"}}
	var mu sync.Mutex
	var seen strings.Builder // argv and environment of what runs while it is in use
	refuse, loggedIn, redirected := false, 0, 0
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { mu.Lock(); redirected++; mu.Unlock() }))
	defer other.Close()
	redirect := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		_, pass, _ := q.BasicAuth()
		switch {
		case redirect:
			http.Redirect(w, q, other.URL+q.URL.String(), http.StatusMovedPermanently)
		case pass != token:
			w.Header().Set("WWW-Authenticate", `Basic realm="x"`)
			w.WriteHeader(http.StatusUnauthorized)
		case refuse:
			http.Error(w, "no", http.StatusForbidden)
		default:
			loggedIn++
			out, _ := exec.Command("/bin/ps", "-axwwE", "-o", "command=").Output()
			seen.Write(out)
			backend.ServeHTTP(w, q)
		}
	}))
	defer srv.Close()
	p.Address, p.protocol = srv.URL+"/public.git", "http"
	t.Setenv("ULTRON_CANARY_OF_CALLER", "1")
	landed := commit(t, p.Repo.Path, "b.txt", "b\n", "Add b")
	owe(t, p, landed)

	redirect = true
	wants(t, p, bare, "try 1 of 6 failed")
	redirect, refuse = false, true
	wants(t, p, bare, "try 2 of 6 failed")
	refuse = false
	said, err := p.Send(context.Background())
	if err != nil || at(t, bare) != landed || loggedIn == 0 {
		t.Fatalf("%q, %v, %d requests with the login", said, err, loggedIn)
	}
	if redirected != 0 {
		t.Error("a redirect was followed")
	}
	if !strings.Contains(seen.String(), "remote-http") {
		t.Error("git was not seen at work: this proves nothing")
	}
	journal, _ := os.ReadFile(journalOf(p.Dir).Path)
	env, err := os.ReadFile(helperEnv)
	if err != nil {
		t.Fatal(err)
	}
	line, _ := PublishStatus("demo-app", p.Dir, false)
	for where, s := range map[string]string{"a process": seen.String(), "the journal": string(journal), "the helper's environment": string(env), "status": line, "what is said": said} {
		if strings.Contains(s, token) {
			t.Errorf("the login is in %s", where)
		}
	}
	if s := string(env); strings.Contains(s, "ULTRON_CANARY_OF_CALLER") || strings.Contains(s, "HOME="+os.Getenv("HOME")+"\n") {
		t.Errorf("git has more than its own environment:\n%s", s)
	}
}

// TestPublishIsBoundedInTime: an address that takes the call and never
// answers costs one try, and leaves no process.
func TestPublishIsBoundedInTime(t *testing.T) {
	defer func(d time.Duration) { sendCall = d }(sendCall)
	sendCall = time.Second
	p, _, _ := publisher(t)
	end := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-end }))
	defer srv.Close()
	defer close(end)
	p.Address, p.protocol = srv.URL+"/public.git", "http"
	owe(t, p, commit(t, p.Repo.Path, "b.txt", "b\n", "Add b"))
	start := time.Now()
	if _, err := p.Send(context.Background()); err == nil || !strings.Contains(err.Error(), "did not answer in 1s") || time.Since(start) > 20*time.Second {
		t.Errorf("%v after %s", err, time.Since(start))
	}
	out, _ := exec.Command("/bin/ps", "-axww", "-o", "command=").Output()
	if strings.Contains(string(out), srv.URL) {
		t.Error("git is still at it")
	}
}

// TestASendByHandCanBeEnded: by a stop and by a halt while it runs, with no
// try counted; and its line leads a hard halt to a process that hangs.
func TestASendByHandCanBeEnded(t *testing.T) {
	t.Parallel()
	p, _, _ := publisher(t)
	end, asked := make(chan struct{}), make(chan struct{}, 10)
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked <- struct{}{}; <-end }))
	defer srv.Close()
	defer close(end)
	p.Address, p.protocol = srv.URL+"/public.git", "http"
	landed := commit(t, p.Repo.Path, "b.txt", "b\n", "Add b")
	owe(t, p, landed)
	var halted atomic.Bool
	p.Halted = halted.Load
	for name, c := range map[string]struct {
		do   func()
		want string
	}{
		"stop": {func() {
			if err := WriteStop(p.Dir, "his word"); err != nil {
				t.Error(err)
			}
		}, "stopped: his word"},
		"halt": {func() { halted.Store(true) }, "halted"},
	} {
		sent := make(chan error, 1)
		go func() { _, err := p.ByHand(context.Background()); sent <- err }()
		<-asked
		start := time.Now()
		c.do()
		select {
		case err := <-sent:
			if err == nil || !strings.Contains(err.Error(), "the send of "+landed[:12]+" was stopped") || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%s: %v", name, err)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("%s: it still runs after %s", name, time.Since(start))
		}
		_ = os.Remove(stopPath(p.Dir))
		halted.Store(false)
	}
	if got := kinds(t, p); got != "owed sending sending" {
		t.Errorf("the journal has %q", got)
	}
	es, err := journalOf(p.Dir).Read()
	if err != nil {
		t.Fatal(err)
	}
	if e := byHand(es); e.PID != os.Getpid() || e.Born == "" || e.Born != Born(e.PID) || e.Head != landed || e.By != string(domain.PrincipalOperator) {
		t.Errorf("its line is %+v", e)
	}

	hung := exec.Command("/bin/sh", "-c", `trap "" TERM; echo up; while :; do sleep 0.2; done`)
	hung.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	up, err := hung.StdoutPipe()
	if err == nil {
		err = hung.Start()
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Kill(-hung.Process.Pid, syscall.SIGKILL) }()
	if _, err := up.Read(make([]byte, 3)); err != nil {
		t.Fatal(err)
	}
	gone := make(chan error, 1)
	go func() { gone <- hung.Wait() }()
	pid := hung.Process.Pid
	if err := journalOf(p.Dir).Append(Entry{At: time.Now(), Kind: EntrySending, Head: landed, PID: pid, Born: Born(pid)}); err != nil {
		t.Fatal(err)
	}
	if killed, err := Kill(context.Background(), p.Dir, 300*time.Millisecond); err != nil || !slices.Equal(killed, []string{"a send by hand"}) {
		t.Errorf("a hard halt killed %q, %v", killed, err)
	}
	select {
	case <-gone:
	case <-time.After(5 * time.Second):
		t.Error("it lives")
	}
}

// TestLoopPublishes: the executor sends each landing by itself. One that
// fails keeps no item from its end, and is said.
func TestLoopPublishes(t *testing.T) {
	t.Parallel()
	r, b, out, _ := looper(t, "DEMO-1", "DEMO-2")
	bare := public(t, r.Repo)
	was := at(t, bare)
	r.Land = func(ctx context.Context, id, sha, by string, seen int64) error {
		m, err := r.Repo.Merge(ctx, id, sha)
		if err == nil && !m.Done {
			err = r.Repo.Advance(ctx, m)
		}
		if err == nil {
			err = Owe(ctx, r.Repo, r.Dir, id, sha, m, r.Now())
		}
		if err != nil {
			return err
		}
		return b.land(ctx, id, sha, by, seen)
	}
	gone := filepath.Join(t.TempDir(), "gone.git")
	r.Publish = &Publisher{Project: r.Project, Repo: r.Repo, Dir: r.Dir, Address: gone, protocol: "file", Now: r.Now}
	loop(t, r, func() bool {
		if b.state("DEMO-1") == "done" && strings.Contains(out.String(), "DEMO-1 landed and is not published") {
			_ = os.Rename(bare, gone)
		}
		return strings.Contains(out.String(), "DEMO-2 is published")
	})
	if got, main := at(t, gone), sh(t, r.Repo.Path, "rev-parse", "main"); got != main || got == was {
		t.Errorf("the address has %.12s, main is at %.12s", got, main)
	}
	if got := strings.Count(b.said(), "land "); got != 2 {
		t.Errorf("%d landings, want 2:\n%s", got, b.said())
	}
	es := entries(t, r)
	for _, id := range []string{"DEMO-1", "DEMO-2"} {
		if it := Fold(es, time.Now()).Items[id]; !it.Landed || it.Attempts != 0 {
			t.Errorf("%s: %+v", id, it)
		}
	}
}

// TestAHeldLandingIsPublishedOnce: a landing that asks him is a question of
// the journal and owes nothing. After his yes the same head lands, and it
// alone is owed and sent.
func TestAHeldLandingIsPublishedOnce(t *testing.T) {
	t.Parallel()
	r, b, out, play := looper(t, "DEMO-1")
	write(t, play, "do-0", `mkdir docker; echo x >docker/a; git add -A; git commit -qm "Add it"`)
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
	r.Publish = &Publisher{Project: r.Project, Repo: r.Repo, Dir: r.Dir, Address: bare, protocol: "file", Now: r.Now}
	loop(t, r, func() bool { return strings.Contains(out.String(), "until you answer DEMO-1") })
	status := func() string {
		s, err := Status(r.Project, r.Dir, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(s, "\n")
	}
	if got := kinds(t, r.Publish); !strings.HasSuffix(got, " ask") || strings.Contains(got, "owed") || at(t, bare) != was ||
		!strings.Contains(out.String(), `DEMO-1 asks you: hold @`) || !strings.Contains(status(), "asked you at") {
		t.Fatalf("while it asks: journal %s, the address moved: %v\n%s\n%s", got, at(t, bare) != was, status(), out)
	}
	head := b.heads["DEMO-1"].SHA
	b.unblock("DEMO-1", "yes")
	loop(t, r, func() bool {
		return strings.Contains(out.String(), "DEMO-1 is published") && strings.Contains(out.String(), "nothing to do in demo-app\n")
	})
	got := kinds(t, r.Publish)
	if strings.Count(got, "owed") != 1 || strings.Count(got, "sent") != 1 || strings.Count(got, "ask") != 1 || arrived(t, bare) != 1 || at(t, bare) != head {
		t.Errorf("after his yes: journal %s, %d arrived, the address has %.12s, want %.12s\n%s", got, arrived(t, bare), at(t, bare), head, out)
	}
	if s := status(); !strings.Contains(s, "landed") || strings.Contains(s, "asked you") {
		t.Errorf("status:\n%s", s)
	}
}
