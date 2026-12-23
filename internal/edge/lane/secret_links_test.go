package lane

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge/research"
)

// Addresses of public pages that the guessing rules take for a key.
const (
	playlist = "https://www.youtube.com/playlist?list=" + "PLZHQObOWTQDNU6R1_67000Dx_ZCJB-3pi"
	notion   = "https://acme.notion.site/Guide-" + "1f2e3d4c5b6a79880123456789abcdef"
	drive    = "https://drive.google.com/file/d/" + "1aB2cD3eF4gH5iJ6kL7mN8oP9qR0sT1uV/view"
)

const oddWord = "Zq7Rk2Vx9Lm4" + "Tb8WpQ3sN6yJ" // no real key

// TestAKnownAddressIsNoSecret: only whole, and only for the rules that guess.
func TestAKnownAddressIsNoSecret(t *testing.T) {
	t.Parallel()
	r, _ := project(t)
	login := "sk-ant-" + "oat01-" + strings.Repeat("Qw7_x-Zt", 11) + "AA" // no real one
	r.Login = func() (string, error) { return login, nil }
	google := "https://site-a.dev/map?k=" + "AIza" + "SyQw7xZt"
	held := "https://site-a.dev/" + strings.Join(strings.Split(login, "-"), "/")
	inMain := "https://drive.google.com/file/d/" + "9zY8xW7vU6tS5rQ4pO3nM2lK1jI0hG/view"
	commit(t, r.Path, "src/old.md", "See ("+inMain+").\n", "Name a source")
	for name, c := range map[string]struct{ line, msg, want string }{
		"in code":              {`url: "` + playlist + `",`, "Add", ""},
		"in markdown":          {"[a](" + notion + "), [b](" + drive + ").", "Add", ""},
		"at the line's end":    {"see " + playlist, "Add", ""},
		"in JSON":              {`"url":"` + strings.ReplaceAll(notion, "/", `\/`) + `"`, "Add", ""},
		"in a message":         {"b", "Add " + playlist, ""},
		"main's":               {"again: " + inMain, "Add", ""},
		"nobody's":             {"see " + strings.Replace(playlist, "PLZH", "PLAB", 1), "Add", "(entropy)"},
		"longer":               {"see " + playlist + oddWord, "Add", "(entropy)"},
		"longer behind a mark": {"see " + playlist + ")." + oddWord, "Add", "(entropy)"},
		"a key beside it":      {playlist + " " + oddWord, "Add", "(entropy)"},
		"a key before it":      {oddWord + playlist, "Add", "(entropy)"},
		"a key's form in it":   {"see " + google, "Add", "(google)"},
		"a name for it":        {"api_key=" + playlist, "Add", "(assignment)"},
		"the login in it":      {"see " + held, "Add", "the lane's login"},
	} {
		dst := clone(t, r)
		commit(t, dst, "src/a.ts", c.line+"\n", c.msg)
		_, err := r.Fetch(context.Background(), item, bundle(t, dst), playlist, notion, drive, google, held)
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}

// TestAListedLinkLands: a content item names the pages code opened, whatever
// their addresses look like, and the head is sent too.
func TestAListedLinkLands(t *testing.T) {
	t.Parallel()
	r, b, _, play, _ := contentLooper(t, "DEMO-1")
	write(t, play, "answer", answerOf(playlist, notion, drive))
	write(t, play, "do-0", `mkdir -p src/content; echo 'a = "`+playlist+`"; b = "`+notion+`"; c = "`+drive+`"' >src/content/a.ts; git add -A; git commit -qm "Add sources"`)
	loop(t, r, func() bool { return b.state("DEMO-1") == "done" })
	if got := steps(t, r); got != "research:done links writer:done reviewer:done" {
		t.Errorf("the steps were %s", got)
	}
}

// TestPublishKnowsTheAddresses that are public there and those code opened for
// an item. One he committed by hand is his to accept, on a first send as on a
// later one: that the commit holds it excuses nothing.
func TestPublishKnowsTheAddresses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const hit = " holds what reads like a secret (entropy)"
	for name, first := range map[string]bool{"a first send": true, "a later send": false} {
		p, bare, _ := publisher(t)
		if first {
			bare = filepath.Join(t.TempDir(), "empty.git")
			sh(t, filepath.Dir(bare), "init", "-q", "--bare", "-b", "main", bare)
			p.Address = bare
		}
		send := func(accept ...Accept) error {
			t.Helper()
			said, err := p.Send(ctx, accept...)
			if err != nil {
				return err
			}
			if at(t, bare) != sh(t, p.Repo.Path, "rev-parse", "main") {
				t.Errorf("%s: %s, and it is not there", name, said)
			}
			return nil
		}
		// What the lane landed: its address is in the list of its item.
		write(t, p.Dir, "research/DEMO-7.json", "no list")
		list := research.File{Item: item, Links: []research.Checked{{Link: research.Link{URL: playlist}, FinalURL: notion}}}
		if _, err := list.Write(p.Dir); err != nil {
			t.Fatal(err)
		}
		owe(t, p, commit(t, p.Repo.Path, "a.md", "see "+playlist+" and "+notion+".\n", "Add sources"))
		if err := send(); err != nil {
			t.Fatalf("%s: a listed one: %v", name, err)
		}
		if first { // and once more with nothing there
			sh(t, bare, "update-ref", "-d", "refs/heads/main")
		}
		byHand := commit(t, p.Repo.Path, "b.md", "see "+drive+"\n", "Add mine")
		owe(t, p, byHand)
		if err := send(); err == nil || !strings.Contains(err.Error(), "b.md"+hit) || strings.Contains(err.Error(), "a.md") {
			t.Errorf("%s: one by hand: %v", name, err)
		}
		owe(t, p, commit(t, p.Repo.Path, "c.md", "again: "+drive+"\n", "Say it again"))
		if err := send(); err == nil || !strings.Contains(err.Error(), "b.md"+hit) || !strings.Contains(err.Error(), "c.md"+hit) {
			t.Errorf("%s: twice by hand: %v", name, err)
		}
		again := sh(t, p.Repo.Path, "rev-parse", "main")
		if err := send(Accept{Commit: byHand, Rule: "entropy", Place: "b.md"}, Accept{Commit: again, Rule: "entropy", Place: "c.md"}); err != nil {
			t.Fatalf("%s: both accepted: %v", name, err)
		}
		// It is public now, and so nobody's secret; with a word more it is one.
		owe(t, p, commit(t, p.Repo.Path, "d.md", "see "+drive+"\n", "Once more"))
		if err := send(); err != nil {
			t.Errorf("%s: a public one: %v", name, err)
		}
		owe(t, p, commit(t, p.Repo.Path, "e.md", "see "+drive+" "+oddWord+"\n", "Add a word"))
		if err := send(); err == nil || !strings.Contains(err.Error(), "e.md"+hit) {
			t.Errorf("%s: a word beside it: %v", name, err)
		}
	}
}

// TestALinkWithAKeyIsDropped: no head may hold that address, so no writer is
// given it, and the journal does not repeat it.
func TestALinkWithAKeyIsDropped(t *testing.T) {
	t.Parallel()
	key := "AIza" + "SyQw7xZt"
	r, b, _, play, w := contentLooper(t, "DEMO-1")
	w.moved = map[string]string{linkB: "https://site-d.dev/two?k=" + key}
	write(t, play, "answer", answerOf(linkA, playlist, linkB, "https://site-c.dev/three?k="+key))
	loop(t, r, func() bool { return b.state("DEMO-1") == "done" })
	f, err := research.Read(r.Dir, "DEMO-1")
	if err != nil || len(f.Links) != 2 || f.Links[0].URL != linkA || f.Links[1].URL != playlist || len(f.Dropped) != 2 {
		t.Errorf("the list is %+v, %v", f, err)
	}
	const why = "its address has the form of a key (google), and no head may hold one"
	ls, err := Status(r.Project, r.Dir, time.Now())
	if s := strings.Join(ls, "\n"); err != nil || !strings.Contains(s, "2 links kept") || !strings.Contains(s, `dropped "https://site-c.dev/...": `+why) || !strings.Contains(s, `dropped "`+linkB+`": `+why) {
		t.Errorf("the status is\n%s\n%v", s, err)
	}
	for _, name := range []string{"journal.jsonl", filepath.Join(research.Dir, "DEMO-1.json")} {
		if got, err := os.ReadFile(filepath.Join(r.Dir, name)); err != nil || strings.Contains(string(got), key) {
			t.Errorf("%s repeats the key (%v)", name, err)
		}
	}
	if s := played(t, play, "DEMO-1-writer-0"); strings.Contains(s, key) {
		t.Errorf("the writer is given it:\n%s", s)
	}
}
