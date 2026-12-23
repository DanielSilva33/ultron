package lane

import (
	"strings"
	"testing"
)

// TestWhatOfALockIsWanted: the proof asks for what package.json reaches. What
// it cannot decide is missing only when nothing at all is there. The lock
// files that npm itself reads are in TestAnOldLockIsNoMissingPackage.
func TestWhatOfALockIsWanted(t *testing.T) {
	t.Parallel()
	const v = `{"version":"1.0.0"}`
	const linked = `"node_modules/w":{"resolved":"libs/w","link":true},"libs/w":{"dependencies":{"x":"1"}},"node_modules/x":` + v
	for _, c := range []struct{ name, pkg, lock, on, want string }{ // on: the folders that hold a package
		{"all there", `{"dependencies":{"x":"1"}}`, locked(`,"node_modules/x":` + v), "node_modules/x", ""},
		{"nothing needs it", `{}`, `{"packages":{"node_modules/x":` + v + `}}`, "", ""},
		{"no package.json, one there", "", `{"packages":{"node_modules/x":` + v + `,"node_modules/y":` + v + `}}`, "node_modules/x", ""},
		{"no package.json, none there", "", `{"packages":{"node_modules/x":` + v + `,"node_modules/y":` + v + `}}`, "", "did not install any of the 2 packages"},
		{"a package.json nobody can read", `{"dependencies":{"` + "\xff" + `":"1"}}`, `{"packages":{"node_modules/x":` + v + `}}`, "", "did not install any of the 1 package "},
		{"two that need each other", `{"dependencies":{"x":"1"}}`, `{"packages":{"node_modules/x":{"dependencies":{"y":"1"}},"node_modules/y":{"dependencies":{"x":"1"}}}}`, "node_modules/x", "first node_modules/y"},
		{"by an optional one, and by another", `{"optionalDependencies":{"a":"1"},"dependencies":{"b":"1"}}`,
			`{"packages":{"node_modules/a":{"optional":true,"dependencies":{"x":"1"}},"node_modules/b":{"dependencies":{"x":"1"}},"node_modules/x":` + v + `}}`, "node_modules/b", "first node_modules/x"},
		{"an optional peer", `{"dependencies":{"b":"1"}}`,
			`{"packages":{"node_modules/b":{"peerDependencies":{"x":"1"},"peerDependenciesMeta":{"x":{"optional":true}}},"node_modules/x":` + v + `}}`, "node_modules/b", ""},
		{"in dependencies and optional ones", `{"dependencies":{"b":"1","x":"1"},"optionalDependencies":{"x":"1"}}`, `{"packages":{"node_modules/b":{},"node_modules/x":` + v + `}}`, "node_modules/b", ""},
		{"a pattern only npm reads", `{"dependencies":{"b":"1"},"workspaces":["libs/**"]}`, `{"packages":{"node_modules/b":{},` + linked + `}}`, "node_modules/b libs/w", ""},
		{"and nothing there", `{"workspaces":["{libs,apps}/*"]}`, `{"packages":{` + linked + `}}`, "libs/w", "did not install any of the 1 package "},
		{"a pattern of another folder", `{"workspaces":["apps/*"]}`, `{"packages":{` + linked + `}}`, "libs/w", ""},
		{"a workspace", `{"workspaces":["/libs/*"]}`, `{"packages":{` + linked + `}}`, "libs/w node_modules/w", ""}, // its own package.json on the disk needs nothing
		{"a link out of the project", `{"dependencies":{"b":"1","o":"file:../o"}}`, `{"packages":{"node_modules/b":{},"node_modules/o":{"resolved":"../o","link":true},"../o":{"dependencies":{"n":"1"}},"../o/node_modules/n":` + v + `}}`, "node_modules/b", ""},
		{"behind an optional one", `{"dependencies":{"b":"1"}}`, `{"packages":{"node_modules/b":{"peerDependencies":{"y":"1"}},"node_modules/y":{"optional":true,"dependencies":{"x":"1"}},"node_modules/x":` + v + `}}`, "node_modules/b", ""},
		{"beside the one that needs it", `{"dependencies":{"b":"1"}}`,
			`{"packages":{"node_modules/b":{"dependencies":{"x":"1"}},"node_modules/b/node_modules/x":{"dependencies":{"y":"1"}},"node_modules/b/node_modules/y":` + v + `,"node_modules/y":` + v + `}}`, "node_modules/b node_modules/b/node_modules/x node_modules/y", "of the 3 in package-lock.json, first node_modules/b/node_modules/y"},
		{"npm 6", `{"dependencies":{"x":"1"}}`, `{"dependencies":{"x":{"version":"1.0.0","requires":{"y":"1"},"dependencies":{"y":{"version":"1.0.0"}}},"y":{"version":"2.0.0"}}}`, "node_modules/x", "of the 2 in package-lock.json, first node_modules/x/node_modules/y"},
		{"npm 6, an old one", `{"dependencies":{"x":"1"}}`, `{"dependencies":{"x":{"version":"1.0.0"},"y":{"version":"2.0.0"}}}`, "node_modules/x", ""},
	} {
		dir := t.TempDir()
		if c.pkg != "" {
			write(t, dir, packageJSON, c.pkg)
		}
		write(t, dir, packageLock, c.lock)
		for _, at := range strings.Fields(c.on) {
			write(t, dir, at+"/"+packageJSON, "\ufeff{}") // npm takes the mark off
		}
		if got := NotInstalled(dir); (got == "") != (c.want == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
