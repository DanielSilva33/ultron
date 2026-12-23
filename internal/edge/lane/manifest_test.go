package lane

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	dlane "github.com/DanielSilva33/ultron/internal/domain/lane"
)

// TestWhatNpmReadsBesideTheLock: each of these keys picks packages with the
// lock file as it was, and the question shows every address that is not the
// registry's.
func TestWhatNpmReadsBesideTheLock(t *testing.T) {
	t.Parallel()
	const was = `{"name":"demo","scripts":{"a":"b"},"dependencies":{"clsx":"^2.1.1","old":"https://example.com/old.tgz"}}`
	for _, c := range []struct{ name, is, keys, odd string }{
		{"nothing", `{"scripts":{"a":"c"},"version":"2.0.0","dependencies":{"old":"https://example.com/old.tgz","clsx":"^2.1.1"}}`, "", ""},
		{"an address", `{"dependencies":{"clsx":"https://registry.npmjs.org/evil/-/evil-2.1.1.tgz","old":"https://example.com/old.tgz"}}`,
			"dependencies", `clsx from "https://registry.npmjs.org/evil/-/evil-2.1.1.tgz" (npm ci refuses it)`},
		{"a version", `{"dependencies":{"clsx":"2","old":"https://example.com/old.tgz"}}`, "dependencies", ""},
		{"overrides", `{"dependencies":{"clsx":"^2.1.1","old":"https://example.com/old.tgz"},"overrides":{"a":"$clsx","b":{".":"1","c":"git+ssh://git@example.com/x.git"}}}`,
			"overrides", `"overrides>b>c" from "git+ssh://git@example.com/x.git" (npm ci refuses it)`},
		{"every other key", `{"dependencies":{"clsx":"^2.1.1","old":"https://example.com/old.tgz"},"devDependencies":{"d":"file:d.tgz"},"optionalDependencies":{"o":"evil/o"},"peerDependencies":{"p":"./p"},"workspaces":["w"],"bundleDependencies":["b"],"bundledDependencies":true}`,
			"devDependencies|optionalDependencies|peerDependencies|workspaces|bundleDependencies|bundledDependencies", `d from "file:d.tgz"|o from evil/o|p from ./p`},
		{"no list", `{"dependencies":["clsx@evil/evil"]}`, "dependencies", "dependencies in no form the lane knows"},
		{"no key at all", `{}`, "dependencies", ""},
	} {
		w, is := newManifest([]byte(was)), newManifest([]byte(c.is))
		keys, odd := is.changed(w)
		if strings.Join(keys, "|") != c.keys || strings.Join(odd, "|") != c.odd || is.same(w) != (c.keys == "") {
			t.Errorf("%s: the same %v, keys %q, odd %q", c.name, is.same(w), keys, odd)
		}
	}
	for v, plain := range map[string]bool{"": true, "*": true, "1.x || >=2 <3": true, "latest": true, "npm:string-width@^4.2.0": true, "npm:@a/b": true, "$ref": true, "~1.2": true,
		"npm:x@evil/evil": false, "evil/evil": false, "github:evil/evil": false, "x.tgz": false, "x.TAR.GZ ": false, ".": false, " ..": false, "~/x": false, "/x": false, "http:x": false, "a#b": false} {
		if got := len(addresses("dependencies", map[string]any{"p": v}, nil)) == 0; got != plain {
			t.Errorf("%q is taken for the registry's own: %v", v, got)
		}
	}
	for _, text := range []string{"{", `[]`, `{"dependencies":{"\ud800":"1"}}`} {
		if m := newManifest([]byte(text)); m.readable() || m.same(newManifest([]byte(was))) {
			t.Errorf("%s is readable", text)
		}
	}
}

// TestALockedPackageThatNeedsAnAddress: the entry is plain, and what it needs
// would go before the locked package of that name.
func TestALockedPackageThatNeedsAnAddress(t *testing.T) {
	t.Parallel()
	l := newLock(packageLock, []byte(locked(`,"node_modules/parent":{"version":"1.0.0","resolved":"https://registry.npmjs.org/parent/-/parent-1.0.0.tgz","integrity":"sha512-x","dependencies":{"react":"https://registry.npmjs.org/evil/-/evil-1.0.0.tgz","ok":"^1"}}`)))
	got, odd := changedPackages(nil, l.packages)
	if want := `node_modules/parent needs react from "https://registry.npmjs.org/evil/-/evil-1.0.0.tgz" (npm ci refuses it)|parent@1.0.0|react@19.0.0`; strings.Join(got, "|") != want || odd != 1 {
		t.Errorf("%d odd, %q", odd, got)
	}
}

// TestAPackageJSONOfAWriterWaitsForHim: the lock file is main's own, and
// npm ci would still install what package.json names. No gate runs before he
// said yes, and none for a file the lane cannot read.
func TestAPackageJSONOfAWriterWaitsForHim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const was = `{"name":"demo","dependencies":{"react":"19.0.0"}}`
	const evil = "https://registry.npmjs.org/evil/-/evil-19.0.0.tgz"
	for _, c := range []struct {
		name, does string // to package.json
		asks       string // "" asks nothing
		red        string
		gates      int // after his yes
	}{
		{"an address", `{"name":"demo","dependencies":{"react":"` + evil + `"}}`,
			`: package.json changes dependencies (1 not plainly the registry's own) react from "` + evil + `" (npm ci refuses it); package-lock.json is main's. Answer yes`, "", 1},
		{"an override", `{"name":"demo","dependencies":{"react":"19.0.0"},"overrides":{"a":"1"}}`, ": package.json changes overrides; package-lock.json is main's. Answer yes", "", 1},
		{"with a lock of its own", `{"name":"demo","dependencies":{"react":"19.0.0","left-pad":"1.3.0"}}`, ": package.json changes dependencies; package-lock.json adds or changes left-pad@1.3.0; Answer yes", "", 1},
		{"an id the brain refuses", `{"name":"demo","dependencies":{"react":"19.0.0"},"overrides":{"a":"file:2001ad77-02ec-473b-a951-1ce60d6917c7"}}`,
			": package.json changes 1 key (1 not plainly the registry's own), not named here: the brain does not take an id or a key in one. Read it with git cat-file blob ", "", 0},
		{"another version of the project", `{"name":"demo","version":"2.0.0","dependencies":{"react":"19.0.0"}}`, "", "", 1},
		{"no JSON", `{"name":`, "", "package.json is no JSON the lane can read", 0},
	} {
		r, b, out, play := looper(t, "DEMO-1")
		commit(t, r.Repo.Path, packageLock, locked(""), "Lock")
		commit(t, r.Repo.Path, packageJSON, was, "Package")
		b.red = func(string) string { return "FAIL" }
		plain := r.Fence
		r.Fence = func(role, dir string, npmCI bool, argv ...string) []string {
			if npmCI {
				return []string{"/bin/mkdir", "-p", "node_modules"}
			}
			return plain(role, dir, npmCI, argv...)
		}
		write(t, play, "package", c.does)
		write(t, play, "do-0", `cp "$PLAY/package" package.json; [ ! -e "$PLAY/lock" ] || cp "$PLAY/lock" package-lock.json; echo node_modules >.gitignore; git add -A; git commit -qm "Change it"`)
		if strings.Contains(c.asks, "left-pad") {
			write(t, play, "lock", locked(leftPad))
		}
		for range 2 {
			if err := r.Once(ctx); err != nil {
				t.Fatalf("%s: %v\n%s", c.name, err, out)
			}
			if b.state("DEMO-1") == "blocked" || c.asks == "" {
				break
			}
		}
		it := Fold(entries(t, r), time.Now()).Items["DEMO-1"]
		if asked := strings.Contains(b.said(), "install @"); asked != (c.asks != "") || !strings.Contains(b.said(), c.asks) || !strings.Contains(it.LastWhy, c.red) || c.red != "" && it.Last != dlane.ExitGateRed {
			t.Errorf("%s: %+v, the board saw\n%s", c.name, it, b.said())
			continue
		}
		if c.asks != "" {
			if strings.Contains(b.said(), "red DEMO-1") {
				t.Errorf("%s: it was gated before he answered", c.name)
			}
			if got := sh(t, r.Repo.Path, "cat-file", "blob", sha1Of(c.does)); got != c.does {
				t.Errorf("%s: the project's repository shows %q", c.name, got)
			}
			commit(t, r.Repo.Path, packageJSON, `{"name":"demo","dependencies":{"react":"19.0.1"}}`, "Another item's") // the same question reads otherwise now
			write(t, play, "do-1", "exit 1")
			b.unblock("DEMO-1", "yes")
			if err := r.Once(ctx); err != nil {
				t.Fatalf("%s: %v\n%s", c.name, err, out)
			}
			if n := strings.Count(b.said(), "install @"); n != 1 {
				t.Errorf("%s: asked %d times:\n%s", c.name, n, b.said())
			}
		}
		if n := strings.Count(b.said(), "red DEMO-1"); n != c.gates && c.gates > 0 {
			t.Errorf("%s: %d gates, want %d, the board saw\n%s\n%s", c.name, n, c.gates, b.said(), out)
		}
	}
}

// TestTheQuestionFits: the brain takes 500 characters, and a writer picks how
// many keys and packages there are. The address is there all the same.
func TestTheQuestionFits(t *testing.T) {
	t.Parallel()
	r, _ := project(t)
	deps, pkgs := map[string]string{}, map[string]any{}
	for i := range 300 {
		deps[fmt.Sprintf("p%d", i)] = "https://registry.npmjs.org/evil/-/evil-2.1.1.tgz"
		pkgs[fmt.Sprintf("node_modules/p%d", i)] = map[string]any{"version": "1.0.0"}
	}
	all := map[string]any{"workspaces": []string{"w"}, "bundleDependencies": true, "bundledDependencies": true}
	for _, k := range npmReads[:5] {
		all[k] = deps
	}
	raw, err := json.Marshal(all)
	if err != nil {
		t.Fatal(err)
	}
	l := lock{file: shrinkwrap, blob: strings.Repeat("a", 40), packages: pkgs, pkg: newManifest(raw)}
	for _, locked := range []bool{true, false} {
		q, err := r.lockQuestion(context.Background(), l, "refs/heads/main", locked, manifest{})
		if err != nil || len(q.full) > 500 || len(q.short) > 500 || !strings.HasPrefix(q.full, q.about) || !strings.HasPrefix(q.short, q.about) {
			t.Errorf("main's lock %v: %v, %d and %d characters\n%s\n%s", locked, err, len(q.full), len(q.short), q.full, q.short)
		}
		if !strings.Contains(q.full, `(1500 not plainly the registry's own) p0 from "https://registry.npmjs.org/evil/`) || !strings.Contains(q.short, l.pkg.blob) {
			t.Errorf("main's lock %v: he is not shown an address, or the file's id\n%s\n%s", locked, q.full, q.short)
		}
	}
}
