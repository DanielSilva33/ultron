package lane

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// NotInstalled is what the project in dir needs, its lock file names and
// node_modules does not have, in one line, and "" when all of it is there: npm
// ci ends with 0 after an install that a project's .npmrc made smaller too. A
// lock file can name more than package.json still asks for, which npm leaves
// out. A package the lock calls optional may be missing: npm skips one made
// for another system.
func NotInstalled(dir string) string {
	l := readLock(dir)
	if l.raw == nil {
		return "npm ci ended well and no lock file can be read"
	}
	top := object(l.raw)
	if top == nil {
		return "npm ci ended well and " + l.unreadable()
	}
	t := lockTree{l.packages, nil}
	if t.packages == nil {
		t.packages = map[string]any{}
		oldLock(top, "", t.packages)
	}
	var err error
	if t.root, err = os.OpenRoot(dir); err != nil {
		return "node_modules could not be read"
	}
	defer t.root.Close()
	want := t.wanted()
	var missing []string
	none := len(want) > 0
	for _, at := range slices.Sorted(maps.Keys(want)) {
		version, _ := t.at(at)["version"].(string)
		if holdsPackage(t.root, at, version) {
			none = false
		} else if want[at] {
			missing = append(missing, at)
		}
	}
	switch {
	case len(missing) > 0:
		return fmt.Sprintf("npm ci ended well and did not install %s of the %d in %s, first %s", counted(len(missing), "package"), len(want), l.file, name(missing[0]))
	case none:
		return fmt.Sprintf("npm ci ended well and did not install any of the %s in %s", counted(len(want), "package"), l.file)
	}
	return ""
}

// oldLock reads a lock file from before npm 7, a tree with no packages, as
// one of today.
func oldLock(in map[string]any, under string, packages map[string]any) {
	deps, _ := in["dependencies"].(map[string]any)
	for name, v := range deps {
		if p, _ := v.(map[string]any); p != nil {
			at := path.Join(under, "node_modules", name)
			packages[at] = map[string]any{"version": p["version"], "optional": p["optional"], "dependencies": p["requires"]}
			oldLock(p, at, packages)
		}
	}
}

// lockTree is a lock file's packages by folder, and the project they are for.
type lockTree struct {
	packages map[string]any
	root     *os.Root
}

func (t lockTree) at(folder string) map[string]any {
	p, _ := t.packages[folder].(map[string]any)
	return p
}

// linkTo is the folder a lock file's entry is a link to.
func linkTo(p map[string]any) (to string, link bool) {
	to, _ = p["resolved"].(string)
	return path.Clean(to), p["link"] == true
}

// wanted are the packages npm finds from package.json on, as Node looks for
// each. The value is false for one it may leave out, or that only npm can say.
func (t lockTree) wanted() map[string]bool {
	want := map[string]bool{}
	type folder struct {
		at   string
		sure bool
	}
	var next []folder
	reach := func(at string, sure bool) {
		p := t.at(at)
		sure = sure && p["optional"] != true
		if was, seen := want[at]; seen && (was || !sure) {
			return
		}
		want[at] = sure
		if to, link := linkTo(p); link {
			at = to
		}
		next = append(next, folder{at, sure})
	}
	top, ok := t.manifest("")
	if !ok {
		for at := range t.packages {
			if inModules(at) {
				reach(at, false)
			}
		}
	}
	for at := range t.packages {
		to, link := linkTo(t.at(at))
		if scope := path.Dir(at); !link || scope != "node_modules" && path.Dir(scope) != "node_modules" {
			continue
		}
		if is, sure := aWorkspace(top["workspaces"], to); is {
			if _, there := readIn(t.root, path.Join(to, packageJSON)); there {
				reach(at, sure && ok)
			}
		}
	}
	for next = append(next, folder{"", ok}); len(next) > 0; {
		from := next[len(next)-1]
		next = next[:len(next)-1]
		p, ok := t.at(from.at), true
		if !inModules(from.at) { // npm reads the project's own on the disk
			p, ok = t.manifest(from.at)
		}
		for name, must := range needs(p, !inModules(from.at)) {
			if at := t.find(from.at, name); at != "" {
				reach(at, from.sure && ok && must)
			}
		}
	}
	maps.DeleteFunc(want, func(at string, _ bool) bool {
		to, link := linkTo(t.at(at))
		return t.at(at)["optional"] == true || !filepath.IsLocal(at) || link && !filepath.IsLocal(to)
	})
	return want
}

// manifest is the package.json of a folder of the project's own, and what the
// lock file has of it when that cannot be read: then ok is false.
func (t lockTree) manifest(at string) (m map[string]any, ok bool) {
	raw, _ := readIn(t.root, path.Join(at, packageJSON))
	if m = object(raw); m != nil {
		return m, true
	}
	return t.at(at), false
}

func inModules(at string) bool { return strings.Contains("/"+at, "/node_modules/") }

// find is the folder that a package in the folder from gets name from.
func (t lockTree) find(from, name string) string {
	for dir := path.Clean(from); ; dir = path.Dir(dir) {
		at := path.Join(dir, "node_modules", name)
		if _, there := t.packages[at]; there && path.Base(dir) != "node_modules" {
			return at
		}
		if dir == "." || dir == ".." || dir == "/" {
			return ""
		}
	}
}

// needs are the names a package.json asks for, and whether npm must have each.
// A name in two lists counts as npm has it: by the later one here.
func needs(m map[string]any, own bool) map[string]bool {
	out := map[string]bool{}
	meta, _ := m["peerDependenciesMeta"].(map[string]any)
	for _, list := range []string{"peerDependencies", "dependencies", "optionalDependencies", "devDependencies"} {
		if list == "devDependencies" && !own {
			continue
		}
		names, _ := m[list].(map[string]any)
		for name := range names {
			of, _ := meta[name].(map[string]any)
			out[name] = list != "optionalDependencies" && (list != "peerDependencies" || of["optional"] != true)
		}
	}
	return out
}

// aWorkspace says whether package.json's workspaces name the folder at. It is
// not sure of a pattern that only npm can read.
func aWorkspace(workspaces any, at string) (is, sure bool) {
	if o, _ := workspaces.(map[string]any); o != nil {
		workspaces = o["packages"]
	}
	list, _ := workspaces.([]any)
	for _, v := range list {
		s, _ := v.(string)
		if strings.ContainsAny(s, `!{}[]()\`) || strings.Contains(s, "**") {
			return true, false
		}
		ok, _ := path.Match(path.Clean(strings.TrimLeft(s, "/")), at)
		is = is || ok
	}
	return is, !strings.Contains("/"+at, "/.") // * takes no name with a dot first
}

// readIn reads a file below root, with no byte order mark, as npm does. No
// link out of root is followed and no pipe waited on.
func readIn(root *os.Root, file string) ([]byte, bool) {
	f, err := root.OpenFile(filepath.FromSlash(file), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil, false
	}
	raw, err := io.ReadAll(io.LimitReader(f, 8<<20))
	return bytes.TrimPrefix(raw, []byte("\ufeff")), err == nil
}

// holdsPackage says whether a package is in the folder at, of this version
// when both say one.
func holdsPackage(root *os.Root, at, version string) bool {
	raw, ok := readIn(root, path.Join(at, packageJSON))
	var has struct{ Version any }
	if !ok || json.Unmarshal(raw, &has) != nil {
		return false
	}
	v, _ := has.Version.(string)
	return v == "" || !aVersion.MatchString(version) || plainVersion(v) == plainVersion(version)
}

// plainVersion is a version as npm compares two: with no v before it and no build.
func plainVersion(v string) string {
	v, _, _ = strings.Cut(strings.TrimLeft(v, "v= "), "+")
	return strings.TrimSpace(v)
}
