package lane

import (
	"context"
	"crypto/sha1"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	dlane "github.com/DanielSilva33/ultron/internal/domain/lane"
)

func sha1Of(text string) string {
	return fmt.Sprintf("%x", sha1.Sum(fmt.Appendf(nil, "blob %d\x00%s", len(text), text)))
}

func locked(packages string) string {
	return `{"lockfileVersion":3,"packages":{"":{"name":"demo"},"node_modules/react":{"version":"19.0.0","resolved":"https://registry.npmjs.org/react/-/react-19.0.0.tgz","integrity":"sha512-x"}` + packages + `}}` + "\n"
}

// asksAbout starts the question about a lock beside project's package.json.
func asksAbout(text string) string {
	return "install @" + sha1Of(text) + "+" + newManifest([]byte(`{"dependencies":{"react":"19"}}`)).id() + ": "
}

const leftPad = `,"node_modules/left-pad":{"version":"1.3.0","resolved":"https://registry.npmjs.org/left-pad/-/left-pad-1.3.0.tgz","integrity":"sha512-x"}`

// TestALockFileOfAWriterWaitsForHim: what it adds would run in the gate and in
// the next session, so neither installs before he said yes to that very file,
// and one yes is enough for both. A session that crashed has no head to gate:
// then the next one's preparation asks.
func TestALockFileOfAWriterWaitsForHim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, c := range []struct {
		name, file, more, asks string
		answer                 string
		installs               int
		brief                  string
	}{
		{"yes", "package-lock.json", leftPad, "package-lock.json adds or changes left-pad@1.3.0; Answer yes", "yes", 2, ""},
		{"no", "package-lock.json", leftPad, "left-pad@1.3.0", "no, write it yourself", 1, "did not say yes to this package-lock.json"},
		{"a shrinkwrap goes before it", "npm-shrinkwrap.json", leftPad, "npm-shrinkwrap.json adds or changes left-pad@1.3.0; react@19.0.0;", "yes", 2, ""},
		{"a name the brain refuses", "package-lock.json", `,"node_modules/x-2001ad77-02ec-473b-a951-1ce60d6917c7":{"version":"1.0.0"}`, "package-lock.json adds or changes 1 package (1 not plainly the registry's own), not named here", "yes", 2, ""},
	} {
		for ends, gates := range map[string]int{"": 1, "; exit 1": 0} { // of the head that has the file, once he said yes
			name := c.name + ends
			r, b, out, play := looper(t, "DEMO-1")
			commit(t, r.Repo.Path, "package-lock.json", locked(""), "Lock")
			b.red = func(string) string { return "FAIL" }
			plain, installs := r.Fence, 0
			r.Fence = func(role, dir string, npmCI bool, argv ...string) []string {
				if npmCI {
					installs++
					return []string{"/bin/mkdir", "-p", "node_modules"}
				}
				return plain(role, dir, npmCI, argv...)
			}
			text := locked(c.more)
			write(t, play, "new-lock", text)
			write(t, play, "do-0", `cp "$PLAY/new-lock" `+c.file+`; echo node_modules >.gitignore; git add -A; git commit -qm "Add it"`+ends)
			write(t, play, "do-1", "exit 1")
			for range 2 { // the writer that changes it, then the question
				if err := r.Once(ctx); err != nil {
					t.Fatalf("%s: %v\n%s", name, err, out)
				}
			}
			if said := b.said(); b.state("DEMO-1") != "blocked" || !strings.HasPrefix(said, "block DEMO-1 needs_input "+asksAbout(text)) || !strings.Contains(said, c.asks) || installs != 1 || sessions(t, r, dlane.RoleWriter) != 1 {
				t.Fatalf("%s: %d installs, %d sessions, the board saw\n%s\n%s", name, installs, sessions(t, r, dlane.RoleWriter), said, out)
			}
			// Whoever asks, the gate or the next session, he can read these very bytes, and not by a git that runs in the worker's clone.
			if shows := sh(t, r.Repo.Path, "cat-file", "blob", sha1Of(text)); shows+"\n" != text {
				t.Errorf("%s: the project's repository shows %q", name, shows)
			}
			commit(t, r.Repo.Path, "package-lock.json", locked(leftPad+`,"node_modules/other":{"version":"2.0.0"}`), "Another item's") // the same question reads otherwise now
			b.unblock("DEMO-1", c.answer)
			if err := r.Once(ctx); err != nil || installs != c.installs || sessions(t, r, dlane.RoleWriter) != 2 {
				t.Errorf("%s: after his answer: %v, %d installs, %d sessions\n%s", name, err, installs, sessions(t, r, dlane.RoleWriter), out)
			}
			if c.answer != "yes" || c.name == "a name the brain refuses" { // that head is refused before its gate, for the same id
				gates = 0
			}
			if n := strings.Count(b.said(), "red DEMO-1"); n != gates || strings.Count(b.said(), "install @") != 1 {
				t.Errorf("%s: %d gates, want %d, the board saw\n%s", name, n, gates, b.said())
			}
			if brief, _ := os.ReadFile(filepath.Join(play, "DEMO-1-writer-1")); !strings.Contains(string(brief), c.brief) || (c.brief == "") == strings.Contains(string(brief), "nothing installed") {
				t.Errorf("%s: the brief:\n%s", name, brief)
			}
			claims, second := map[string]bool{}, ""
			for _, e := range entries(t, r) {
				if e.Kind == EntryClaim {
					claims[e.Session] = true
				} else if e.Kind == EntryStart {
					second = e.Session
				}
			}
			if ends != "" && !claims[domain.LaneHolder(second)] {
				t.Errorf("%s: his answer made the item ready, and the session claimed nothing", name)
			}
		}
	}
}

// TestTheLockOfACommit is readLock's, whatever a checkout would hold.
func TestTheLockOfACommit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, _ := project(t)
	for _, c := range []struct{ file, text, want string }{
		{"README.md", "none\n", ""}, {packageLock, locked(""), packageLock}, {shrinkwrap, "", packageLock}, {shrinkwrap, "\n", shrinkwrap}, {shrinkwrap, locked(leftPad), shrinkwrap},
	} {
		sha := commit(t, r.Path, c.file, c.text, "One more")
		l, ok, err := r.lockAt(ctx, sha)
		disk := readLock(r.Path)
		if err != nil || ok != (c.want != "") || l.file != c.want || ok && (l.file != disk.file || l.blob != disk.blob || len(l.packages) != len(disk.packages)) {
			t.Errorf("%s %q: %s %s %v %v, on disk %s %s", c.file, c.text, l.file, l.blob, ok, err, disk.file, disk.blob)
		}
	}
}

// TestOnlyNpmsOwnKeyIsRead: npm knows one spelling of packages, so a list
// under another one is not what it installs.
func TestOnlyNpmsOwnKeyIsRead(t *testing.T) {
	t.Parallel()
	list := func(from string) string {
		return `{"node_modules/a":{"version":"1.0.0","integrity":"sha512-x","resolved":"` + from + `"}}`
	}
	const evil, clean = "https://registry.npmjs.org/evil/-/evil-1.0.0.tgz", "https://registry.npmjs.org/a/-/a-1.0.0.tgz"
	r, _ := project(t)
	for name, text := range map[string]string{
		"a clean one after it":  `{"packages":` + list(evil) + `,"Packages":` + list(clean) + `}`,
		"a clean one before it": `{"PACKAGES":` + list(clean) + `,"packages":` + list(evil) + `}`,
		"twice, the last wins":  `{"packages":` + list(clean) + `,"packages":` + list(evil) + `}`,
	} {
		if q, err := r.lockQuestion(context.Background(), newLock(packageLock, []byte(text)), "refs/heads/main", false, manifest{}); err != nil || !strings.Contains(q.full, "(1 not plainly the registry's own) a@1.0.0 from \""+evil+"\"") {
			t.Errorf("%s: %s", name, q.full)
		}
	}
	if l := newLock(packageLock, []byte(`{"dependencies":{"a":{"version":"1.0.0"}},"Packages":`+list(clean)+`}`)); l.packages != nil {
		t.Errorf("npm reads dependencies of this one, he is shown %v", l.packages)
	}
}

// TestTwoKeysThatReadAsOne: Go writes half a surrogate pair, or a byte that is
// no UTF-8, as U+FFFD, so one of npm's two entries would hide the other.
func TestTwoKeysThatReadAsOne(t *testing.T) {
	t.Parallel()
	for name, key := range map[string]string{"half a pair": `\ud800`, "a bad byte": "\xff", "the sign itself": "\ufffd"} {
		for where, text := range map[string]string{
			"a package": `{"packages":{"node_modules/` + key + `":{"version":"1.0.0"}}}`, "in one": `{"packages":{"node_modules/a":{"dependencies":{"` + key + `":"1"}}}}`,
		} {
			if l := newLock(packageLock, []byte(text)); l.packages != nil {
				t.Errorf("%s, %s: he is shown %q", name, where, l.packages)
			}
		}
	}
	if l := newLock(packageLock, []byte(`{"packages":{"node_modules/a\ud83d\ude00":{"version":"1.0.0"}}}`)); len(l.packages) != 1 {
		t.Error("a whole pair is no key")
	}
}

// TestALockUnderAnotherNameIsNotGated: git knows one spelling of a name, the
// disk the gate checks out on opens it under others, and npm follows a link.
// None of that is a commit without a lock file: it goes back to its writer.
func TestALockUnderAnotherNameIsNotGated(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const add = `blob=$(git hash-object -w "$PLAY/new-lock"); git update-index --add --cacheinfo 100644,$blob,`
	for _, c := range []struct{ name, does, why string }{
		{"a shrinkwrap beside main's lock", add + `NPM-Shrinkwrap.json`, "NPM-Shrinkwrap.json opens npm-shrinkwrap.json on a disk that folds case"},
		{"a lone lock", `git rm -q --cached package-lock.json; ` + add + `Package-Lock.json`, "Package-Lock.json opens package-lock.json"},
		{"a package.json", `git rm -q --cached package.json; ` + add + `Package.json`, "Package.json opens package.json"},
		{"a letter ASCII has not", `git rm -q --cached package-lock.json; ` + add + `pac$(printf '\342\204\252')age-lock.json`, "age-lock.json\" opens package-lock.json"},
		{"a link whose target is JSON", `rm package-lock.json; ln -s '{"packages":{}}' package-lock.json; git add -A`, "package-lock.json is no regular file"},
		{"a folder", `mkdir npm-shrinkwrap.json; echo x >npm-shrinkwrap.json/x; git add -A`, "npm-shrinkwrap.json is no regular file"},
		{"a submodule", `git update-index --add --cacheinfo 160000,$(git rev-parse HEAD),npm-shrinkwrap.json`, "npm-shrinkwrap.json is no regular file"},
	} {
		r, b, out, play := looper(t, "DEMO-1")
		commit(t, r.Repo.Path, packageLock, locked(""), "Lock")
		plain := r.Fence
		r.Fence = func(role, dir string, npmCI bool, argv ...string) []string {
			if npmCI {
				return []string{"/bin/mkdir", "-p", "node_modules"}
			}
			return plain(role, dir, npmCI, argv...)
		}
		write(t, play, "new-lock", locked(leftPad))
		write(t, play, "do-0", c.does+`; git commit -qm "Add it"`)
		if err := r.Once(ctx); err != nil {
			t.Fatalf("%s: %v\n%s", c.name, err, out)
		}
		it := Fold(entries(t, r), time.Now()).Items["DEMO-1"]
		if b.said() != "" || it.Last != dlane.ExitGateRed || it.Attempts != 1 || !strings.Contains(it.LastWhy, "the head was refused: ") || !strings.Contains(it.LastWhy, c.why) {
			t.Errorf("%s: %+v, the board saw %q\n%s", c.name, it, b.said(), out)
		}
	}
}

// TestALockGitCannotReadIsNoCommitWithout: that is this Mac's failure. It
// costs the writer nothing, and twice on one commit is a question.
func TestALockGitCannotReadIsNoCommitWithout(t *testing.T) {
	ctx := context.Background()
	r, _, _, _ := looper(t, "DEMO-1")
	head := commit(t, r.Repo.Path, packageLock, locked(""), "Lock")
	defer func(was time.Duration) { gitCall = was }(gitCall)
	gitCall = time.Nanosecond
	red, ask, err := r.lockOf(ctx, api.ItemDetail{}, head, ItemTally{})
	if nr := (*NotRunError)(nil); !errors.As(err, &nr) || nr.SHA != head || red != "" || ask != nil {
		t.Errorf("git was stopped: %q %v %v", red, ask, err)
	}
	gitCall = time.Minute
	blob := sha1Of(locked(""))
	if err := os.Remove(filepath.Join(r.Repo.Path, ".git", "objects", blob[:2], blob[2:])); err != nil {
		t.Fatal(err)
	}
	if red, ask, err := r.lockOf(ctx, api.ItemDetail{}, head, ItemTally{}); err == nil || !strings.Contains(err.Error(), "did not run: its lock file could not be read: git cat-file") || red != "" || ask != nil {
		t.Errorf("its blob is gone: %q %v %v", red, ask, err)
	}
	gone := r
	gone.Repo.Main = "nowhere" // main's own lock cannot be told: that is no question to him
	if _, _, _, err := gone.Repo.allowed(ctx, newLock(packageLock, []byte(locked(leftPad))), "", nil, nil); err == nil {
		t.Error("main cannot be read, and he is asked")
	}
}

// TestTheLockQuestionShowsAnAddress: the writer picks it, and npm installs
// what is there whatever the name beside it says.
func TestTheLockQuestionShowsAnAddress(t *testing.T) {
	t.Parallel()
	at := func(from string) map[string]any {
		return map[string]any{"version": "1.0.0", "resolved": from, "integrity": "sha512-x"}
	}
	was := map[string]any{"node_modules/a": at("https://registry.npmjs.org/a/-/a-1.0.0.tgz"), "node_modules/gone": at("")}
	bare := at("https://registry.npmjs.org/g/-/g-1.0.0.tgz")
	delete(bare, "integrity")
	now := map[string]any{"": at("x"), "node_modules/a": at("https://registry.npmjs.org/evil/-/evil-1.0.0.tgz"), "node_modules/g": bare,
		"node_modules/h":                      map[string]any{"version": "1.0.0/../../../evil/-/evil-1.0.0", "resolved": "https://registry.npmjs.org/h/-/h-1.0.0/../../../evil/-/evil-1.0.0.tgz", "integrity": "sha512-x"},
		"node_modules/i/../evil":              at("https://registry.npmjs.org/i/../evil/-/evil-1.0.0.tgz"),
		"node_modules/b/node_modules/@demo/c": at("https://registry.npmjs.org/@demo/c/-/c-1.0.0.tgz"), "node_modules/d": at(""), "node_modules/e\nf": "x"}
	want := `"e\nf@" from "no address" with no integrity|a@1.0.0 from "https://registry.npmjs.org/evil/-/evil-1.0.0.tgz"|d@1.0.0 from "no address"|g@1.0.0 with no integrity|h@1.0.0/../../../evil/-/evil-1.0.0 from "https://registry.npmjs.org/h/-/h-1.0.0/../../../evil/-/evil-1.0.0.tgz"|i/../evil@1.0.0 from "https://registry.npmjs.org/i/../evil/-/evil-1.0.0.tgz"|@demo/c@1.0.0`
	got, odd := changedPackages(was, now)
	if strings.Join(got, "|") != want || odd != 6 {
		t.Errorf("%d odd, got  %s\nwant %s", odd, strings.Join(got, "|"), want)
	}
	if got, odd := changedPackages(was, was); len(got) != 1 || got[0] != "no package" || odd != 0 {
		t.Errorf("the same packages: %q", got)
	}
}

// TestALockNobodyCanReadIsNotInstalled: npm takes an empty shrinkwrap for none
// and installs package-lock.json, and a question that shows no package would
// buy any with one yes.
func TestALockNobodyCanReadIsNotInstalled(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, c := range []struct{ name, main, does, asks, brief string }{
		{"an empty shrinkwrap", "", `: >npm-shrinkwrap.json; cp "$PLAY/new-lock" package-lock.json`, "package-lock.json adds or changes left-pad@1.3.0", ""},
		{"main's own empty shrinkwrap", "npm-shrinkwrap.json", `cp "$PLAY/new-lock" package-lock.json`, "package-lock.json adds or changes left-pad@1.3.0", ""},
		{"no list", "", `echo '{"lockfileVersion":1,"dependencies":{}}' >package-lock.json`, "", "package-lock.json names no packages the lane can read"},
		{"a link", "", `mv package-lock.json x.json; ln -s x.json package-lock.json`, "", "package-lock.json names no packages the lane can read"},
	} {
		r, b, out, play := looper(t, "DEMO-1")
		commit(t, r.Repo.Path, "package-lock.json", locked(""), "Lock")
		if c.main != "" {
			commit(t, r.Repo.Path, c.main, "", "Empty")
		}
		plain, installs := r.Fence, 0
		r.Fence = func(role, dir string, npmCI bool, argv ...string) []string {
			if npmCI {
				installs++
				return []string{"/bin/mkdir", "-p", "node_modules"}
			}
			return plain(role, dir, npmCI, argv...)
		}
		write(t, play, "new-lock", locked(leftPad))
		write(t, play, "do-0", c.does+`; echo node_modules >.gitignore; git add -A; git commit -qm "Add it"; exit 1`)
		for range 2 {
			if err := r.Once(ctx); err != nil {
				t.Fatalf("%s: %v\n%s", c.name, err, out)
			}
		}
		brief, _ := os.ReadFile(filepath.Join(play, "DEMO-1-writer-1"))
		if installs != 1 || !strings.Contains(b.said(), c.asks) || (c.asks == "") == (b.state("DEMO-1") == "blocked") || !strings.Contains(string(brief), c.brief) {
			t.Errorf("%s: %d installs, %s, the board saw\n%s\nthe brief\n%s", c.name, installs, b.state("DEMO-1"), b.said(), brief)
		}
	}
}

// TestALongListNamesTheOddOnes: a writer picks the names, so the one package
// that is not the registry's own could sort after all he has room to read, or
// behind one entry too long for it.
func TestALongListNamesTheOddOnes(t *testing.T) {
	t.Parallel()
	r, _ := project(t)
	pkgs := map[string]any{}
	for i := range 39 {
		n := fmt.Sprintf("a%02d-%s", i, strings.Repeat("x", 20))
		pkgs["node_modules/"+n] = map[string]any{"version": "1.0.0", "integrity": "sha512-x", "resolved": "https://registry.npmjs.org/" + n + "/-/" + n + "-1.0.0.tgz"}
	}
	pkgs["node_modules/zz"] = map[string]any{"version": "1.0.0", "integrity": "sha512-x", "resolved": "https://registry.npmjs.org/evil/-/evil-1.0.0.tgz"}
	q, err := r.lockQuestion(context.Background(), lock{file: packageLock, blob: "b", packages: pkgs}, "refs/heads/main", false, manifest{})
	if err != nil || !strings.Contains(q.full, `(1 not plainly the registry's own) zz@1.0.0 from "https://registry.npmjs.org/evil/-/evil-1.0.0.tgz"; a00-`) || !strings.Contains(q.full, " more, not listed.") {
		t.Errorf("one odd package of 40: %s", q.full)
	}
	pkgs["node_modules/"+strings.Repeat("\u20ac", 120)] = map[string]any{"version": "1.0.0"}
	q, err = r.lockQuestion(context.Background(), lock{file: packageLock, blob: "b", packages: pkgs}, "refs/heads/main", false, manifest{})
	if err != nil || !strings.Contains(q.full, `(2 not plainly the registry's own) zz@1.0.0 from`) || len(q.full) > 500 {
		t.Errorf("with one entry too long to show: %d bytes, %s", len(q.full), q.full)
	}
	const short = "install @b: package-lock.json adds or changes 41 packages (2 not plainly the registry's own), not named here: the brain does not take an id or a key in one. " +
		"Read it with git cat-file blob b | cat -v in the project's repository. Answer yes to install it for the gate and the next session, or say what to change."
	if q.short != short {
		t.Errorf("what he is asked when the brain refuses the names:\n%s\nwant\n%s", q.short, short)
	}
}

// TestALockSwappedDuringItsInstall: a process that left the session's group
// and its folder outlives the sweep, and npm reads the file after he said yes
// to it.
func TestALockSwappedDuringItsInstall(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, swap := range map[string]string{"the file": "echo '{}' >package-lock.json", "a shrinkwrap beside it": "echo '{}' >npm-shrinkwrap.json", "nothing": ":"} {
		r, _, _, _ := looper(t, "DEMO-1")
		commit(t, r.Repo.Path, packageLock, locked(""), "Lock")
		if err := os.MkdirAll(filepath.Join(r.Dir, "log"), 0o700); err != nil {
			t.Fatal(err)
		}
		r.Fence = func(string, string, bool, ...string) []string {
			return []string{"/bin/sh", "-c", "mkdir -p node_modules; " + swap}
		}
		_, why, ask, err := r.prepare(ctx, api.ItemDetail{Item: api.Item{ID: "DEMO-1"}}, ItemTally{})
		mark := exists(filepath.Join(r.Dir, "log", "DEMO-1.installed"))
		if swapped := name != "nothing"; mark == swapped || swapped != (err != nil && strings.Contains(err.Error(), "changed while npm ci ran")) || why != "" || ask != nil || exists(filepath.Join(r.clone("DEMO-1"), "node_modules")) == swapped {
			t.Errorf("%s: %q %v %v, marked as installed: %v", name, why, ask, err, mark)
		}
	}
}

// TestWhyNpmFailed: npm names the code first and can go on for pages.
func TestWhyNpmFailed(t *testing.T) {
	t.Parallel()
	said := func(lines ...string) string {
		var w tail
		for _, l := range lines {
			_, _ = w.Write([]byte(l)) // cut anywhere
		}
		return w.String()
	}
	usage := strings.Repeat("npm error   --omit Dependency types to omit\n", 60)
	if got := said("npm error code EUS", "AGE\n", usage); !strings.HasPrefix(got, "npm error code EUSAGE ") {
		t.Errorf("cut in its code, he reads %q", got)
	}
	if got := said("npm error code EUSAGE\n", usage); !strings.HasPrefix(got, "npm error code EUSAGE ") || strings.Count(got, "EUSAGE") != 1 || len(got) > 450 {
		t.Errorf("he reads %q", got)
	}
}

// TestAHeadIsJudgedByWhereItWasCut: main's lock file or package.json changes
// under a worker. One whose writer touched neither is not asked about, in the
// gate and in an install made again. What he changed is, and so is a head that
// was put on another commit of main, with that commit's files.
func TestAHeadIsJudgedByWhereItWasCut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const pkg, next = `{"dependencies":{"react":"19"}}`, `{"dependencies":{"react":"19","left-pad":"1.3.0"}}`
	const work = `echo x >work-1.txt; echo node_modules >.gitignore; `
	const add = `git add -A; git commit -qm "Work"`
	const rebase = `; git fetch -q "$(cat "$PLAY/repo")" main; git rebase -q FETCH_HEAD`
	for _, c := range []struct {
		name, does string
		file, text string // what another item changes on main meanwhile
		again      bool   // node_modules goes, and the session crashed: the next one installs
		asks       string // "" asks nothing
	}{
		{"main's lock moved", work + add, packageLock, locked(leftPad), false, ""},
		{"main's package.json moved", work + add, packageJSON, next, false, ""},
		{"main's lock moved, installed again", work + add + `; rm -rf node_modules; exit 1`, packageLock, locked(leftPad), true, ""},
		{"he changed the lock too", work + `cp "$PLAY/his" package-lock.json; ` + add, packageLock, strings.ReplaceAll(locked(""), "19.0.0", "19.1.0"), false,
			`: package-lock.json adds or changes (1 not plainly the registry's own) his@1.0.0 from "no address" with no integrity; Answer yes`}, // and not react, which is main's doing
		{"he changed package.json", work + `echo '{"dependencies":{"react":"18"}}' >package.json; ` + add, packageLock, locked(leftPad), false, ": package.json changes dependencies; package-lock.json is main's. Answer"},
		{"rebased on main", work + add + rebase, packageLock, locked(leftPad), false, ""},
		{"rebased, with main's old lock", work + add + rebase + `; git show main:package-lock.json >package-lock.json; ` + add, packageLock, locked(leftPad), false, ": package-lock.json adds or changes no package;"},
		// The lane writes a merge again on the commit the clone was cut from: main's new lock is main's all the same.
		{"main merged in", work + add + strings.Replace(rebase, "git rebase -q FETCH_HEAD", "git merge -q --no-edit FETCH_HEAD", 1), packageLock, locked(leftPad), false, ""},
		// Its base is no commit the lane cut from, though main holds it: a lock
		// file inside a landed branch, which nobody was asked about.
		{"put on a commit inside a landed branch", `git reset -q --hard "$(cat "$PLAY/inside")"; ` + work + add, packageLock, locked(""), false, "inside@1.0.0"},
	} {
		r, b, out, play := looper(t, "DEMO-1")
		commit(t, r.Repo.Path, packageLock, locked(leftPad+`,"node_modules/inside":{"version":"1.0.0"}`), "Inside")
		write(t, play, "inside", sh(t, r.Repo.Path, "rev-parse", "HEAD"))
		commit(t, r.Repo.Path, packageJSON, pkg, "Package")
		cut := commit(t, r.Repo.Path, packageLock, locked(""), "Lock")
		write(t, play, "his", locked(`,"node_modules/his":{"version":"1.0.0"}`))
		write(t, play, "repo", r.Repo.Path)
		write(t, play, "do-0", c.does)
		plain, installs := r.Fence, 0
		r.Fence = func(role, dir string, npmCI bool, argv ...string) []string {
			if npmCI {
				if installs++; installs == 1 && c.text != locked("") { // after the clone was cut
					commit(t, r.Repo.Path, c.file, c.text, "Another item's")
				}
				return []string{"/bin/mkdir", "-p", "node_modules"}
			}
			return plain(role, dir, npmCI, argv...)
		}
		b.red = func(string) string { return "FAIL" }
		for range 2 {
			if err := r.Once(ctx); err != nil {
				t.Fatalf("%s: %v\n%s", c.name, err, out)
			}
			if !c.again {
				break
			}
		}
		if c.asks != "" && b.state("DEMO-1") != "blocked" { // the gate comes with the next look
			if err := r.Once(ctx); err != nil {
				t.Fatalf("%s: %v\n%s", c.name, err, out)
			}
		}
		if got := Fold(entries(t, r), time.Now()).Items["DEMO-1"].base; got != cut {
			t.Errorf("%s: the journal has it cut from %.12s, want %.12s", c.name, got, cut)
		}
		// A gate that ran is red here: none runs before he is asked.
		if asked := strings.Contains(b.said(), "install @"); asked != (c.asks != "") || !strings.Contains(b.said(), c.asks) || asked == strings.Contains(b.said(), "red DEMO-1") || c.again && installs != 2 {
			t.Errorf("%s: asked %v, %d installs, the board saw\n%s\n%s", c.name, asked, installs, b.said(), out)
		}
	}
}

// TestALockQuestionStandsOverRounds: the ids the lane gates are its own, not
// the clone's, and main's lock moves meanwhile. His yes still counts for the
// next round, which stands on the first, and what that round changes is told
// against the commit the clone was cut from: react is main's doing.
func TestALockQuestionStandsOverRounds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, b, out, play := looper(t, "DEMO-1")
	commit(t, r.Repo.Path, packageJSON, `{"dependencies":{"react":"19"}}`, "Package")
	cut := commit(t, r.Repo.Path, packageLock, locked(""), "Lock")
	const his, more = `,"node_modules/his":{"version":"1.0.0"}`, `,"node_modules/more":{"version":"1.0.0"}`
	write(t, play, "lock-0", locked(his))
	write(t, play, "lock-1", locked(his+more))
	for i, n := range []string{"0", "1"} {
		write(t, play, "do-"+n, fmt.Sprintf(`export TZ=UTC+3; echo node_modules >.gitignore; echo x >work-%d.txt; cp "$PLAY/lock-%s" package-lock.json; git add -A; git commit -qm "Step %s"`, i, n, n))
	}
	plain, installs := r.Fence, 0
	r.Fence = func(role, dir string, npmCI bool, argv ...string) []string {
		if npmCI {
			if installs++; installs == 1 {
				commit(t, r.Repo.Path, packageLock, strings.ReplaceAll(locked(""), "19.0.0", "19.1.0"), "Another item's")
			}
			return []string{"/bin/mkdir", "-p", "node_modules"}
		}
		return plain(role, dir, npmCI, argv...)
	}
	asked := func() {
		t.Helper()
		if err := r.Once(ctx); err != nil || b.state("DEMO-1") != "blocked" {
			t.Fatalf("%v, %s\n%s\n%s", err, b.state("DEMO-1"), b.said(), out)
		}
	}
	reds := 0
	b.red = func(string) string {
		if reds++; reds == 1 {
			return "FAIL"
		}
		return ""
	}
	asked()
	b.unblock("DEMO-1", "yes")
	asked() // the first head is gated and red, the second session has his packages, its head asks again
	if n := strings.Count(b.said(), "install @"); n != 2 || installs != 2 || reds != 1 {
		t.Fatalf("%d questions, %d installs, %d gates\n%s", n, installs, reds, b.said())
	}
	_, last, _ := strings.Cut(b.said(), "red DEMO-1")
	if !strings.Contains(last, asksAbout(locked(his+more))) || !strings.Contains(last, " more@1.0.0 ") || strings.Contains(last, "react") {
		t.Errorf("the second round's question: %q", last)
	}
	b.unblock("DEMO-1", "yes")
	if err := r.Once(ctx); err != nil || strings.Count(b.said(), "install @") != 2 {
		t.Fatalf("after his second yes: %v\n%s", err, b.said())
	}
	var gates []Entry
	for _, e := range entries(t, r) {
		if e.Kind == EntryGate {
			gates = append(gates, e)
		}
	}
	if len(gates) < 2 || gates[0].Head == gates[0].From || gates[1].Head == gates[1].From ||
		sh(t, r.Repo.Path, "rev-parse", gates[1].Head+"^") != gates[0].Head || sh(t, r.Repo.Path, "rev-parse", gates[0].Head+"^") != cut {
		t.Errorf("the gates %+v, cut from %.12s", gates, cut)
	}
}
