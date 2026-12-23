package main

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/edge/lane"
)

// npmLab is the real npm, and a registry of its own.
type npmLab struct {
	t         *testing.T
	npm, here string // here: the os and cpu of this host, as an entry has them
	mux       *http.ServeMux
	url       string
	sums      map[string]string
}

func newNpmLab(t *testing.T) *npmLab {
	t.Helper()
	npm, err := exec.LookPath("npm")
	if err != nil {
		t.Skip("no npm here")
	}
	node, err := exec.Command(filepath.Join(filepath.Dir(npm), "node"), "-p", "process.arch").Output()
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	reg := httptest.NewServer(mux)
	t.Cleanup(reg.Close)
	here := fmt.Sprintf(`,"os":[%q],"cpu":[%q]`, runtime.GOOS, strings.TrimSpace(string(node)))
	return &npmLab{t, npm, here, mux, reg.URL, map[string]string{}}
}

// entry is a package of the registry as a lock file has it, at a folder.
func (l *npmLab) entry(at, more string) string {
	name := at[strings.LastIndex(at, "node_modules/")+len("node_modules/"):]
	if l.sums[name] == "" {
		tgz, sum := tarball(l.t, name, "2.1.1")
		l.sums[name] = sum
		l.mux.HandleFunc("/"+name+"/-/", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(tgz) })
	}
	return fmt.Sprintf(`%q:{"version":"2.1.1","resolved":"%s/%[3]s/-/%[3]s-2.1.1.tgz","integrity":%[4]q%[5]s}`, at, l.url, name, l.sums[name], more)
}

// ci is npm ci, as the fence runs it, in a new folder with these files.
func (l *npmLab) ci(files map[string]string) (dir string, code error, said string) {
	l.t.Helper()
	dir, home := l.t.TempDir(), l.t.TempDir()
	for file, text := range files {
		if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(file)), 0o700); err != nil {
			l.t.Fatal(err)
		}
		fenceWrite(l.t, filepath.Join(dir, file), text)
	}
	cmd := exec.Command(npmCI[0], append(slices.Clone(npmCI[1:]), "--registry="+l.url+"/")...)
	cmd.Dir, cmd.Env = dir, []string{"PATH=" + filepath.Dir(l.npm) + ":/usr/bin:/bin", "HOME=" + home, "npm_config_cache=" + filepath.Join(home, "npm"), "npm_config_fetch_retries=0"}
	out, code := cmd.CombinedOutput()
	return dir, code, string(out)
}

// lockOf3 is a lock file: what package.json said when it was written, and its packages.
func lockOf3(needs string, packages ...string) string {
	return `{"name":"demo","version":"1.0.0","lockfileVersion":3,"requires":true,"packages":{` + strings.Join(append([]string{`"":{` + needs + `}`}, packages...), ",") + `}}`
}

// TestNoSettingInstallsLess is the real npm with a project's .npmrc: npm ci
// that ends with 0 has installed all of the lock file, or the proof says that
// it has not. An optional package for another system is not missing.
func TestNoSettingInstallsLess(t *testing.T) {
	l := newNpmLab(t)
	const needs = `"name":"demo","version":"1.0.0","workspaces":["packages/a"],"dependencies":{"clsx":"2.1.1"},"devDependencies":{"fordev":"2.1.1"},"peerDependencies":{"peered":"2.1.1"},"optionalDependencies":{"native":"2.1.1","foreign":"2.1.1"}`
	lock := lockOf3(needs, l.entry("node_modules/clsx", `,"bin":{"cli":"package.json"}`), l.entry("node_modules/fordev", `,"dev":true`), l.entry("node_modules/ofa", ""), l.entry("node_modules/peered", `,"peer":true`),
		l.entry("node_modules/native", `,"optional":true`+l.here), l.entry("node_modules/foreign", `,"optional":true,"os":["aix"],"cpu":["ppc64"]`),
		`"node_modules/a":{"resolved":"packages/a","link":true}`, `"packages/a":{"version":"1.0.0","dependencies":{"ofa":"2.1.1"}}`)
	install := func(npmrc string) (missing []string, proof string, code error, out string) {
		dir, code, out := l.ci(map[string]string{"package.json": "{" + needs + "}", "packages/a/package.json": `{"name":"a","version":"1.0.0","dependencies":{"ofa":"2.1.1"}}`, ".npmrc": npmrc, "package-lock.json": lock})
		for _, at := range []string{"clsx/package.json", "fordev/package.json", "ofa/package.json", "peered/package.json", "native/package.json", "a/package.json", ".bin/cli"} {
			if _, err := os.Stat(filepath.Join(dir, "node_modules", at)); err != nil {
				missing = append(missing, at)
			}
		}
		return missing, lane.NotInstalled(dir), code, out
	}
	for _, npmrc := range []string{"", "package-lock-only=true\n", "omit[]=dev\n", "omit[]=optional\nomit[]=peer\n", "omit=dev\n", "only=production\n", "production=true\n", "optional=false\n",
		"os=aix\n", "cpu=ppc64\n", "os=aix\ncpu=ppc64\nlibc=musl\n", "bin-links=false\n", "package-lock=false\n", "global=true\n", "location=global\n", "prefix=/dev/null/x\n",
		"install-strategy=linked\n", "global-style=true\n", "dry-run=true\n"} {
		if missing, proof, err, out := install(npmrc); err != nil || len(missing) > 0 || proof != "" {
			t.Errorf("%q: %v, missing %q, the proof says %q\n%.900s", npmrc, err, missing, proof, out)
		}
	}
	// No flag takes these back: the proof has to see it, or npm.
	for _, npmrc := range []string{"workspace=a\n", "workspace[]=a\n", "workspaces=false\n", "workspaces=true\n", "include-workspace-root=false\nworkspace=a\n", "legacy-peer-deps=true\n"} {
		missing, proof, err, out := install(npmrc)
		t.Logf("%q: %v, missing %q, the proof says %q", npmrc, err, missing, proof)
		if err == nil && len(missing) > 0 && proof == "" {
			t.Errorf("%q: npm ends with 0 without %q and nobody says so\n%.900s", npmrc, missing, out)
		}
	}
}

// TestAnOldLockIsNoMissingPackage is the real npm with a lock file that says
// more than the project needs: npm leaves out what nothing asks for and ends
// with 0, and the proof has nothing to say. What is needed is proved all the
// same: with any one of those folders gone, the proof names it.
func TestAnOldLockIsNoMissingPackage(t *testing.T) {
	l := newNpmLab(t)
	clsx, ofa, deep := l.entry("node_modules/clsx", ""), l.entry("node_modules/ofa", ""), l.entry("node_modules/deep", "")
	const a, b = `"node_modules/a":{"resolved":"packages/a","link":true}`, `"node_modules/b":{"resolved":"packages/b","link":true}`
	for _, c := range []struct {
		name, needs, lock string
		files             map[string]string
		left, has         string // what npm leaves out, and what it installs
	}{
		{"one of two taken out by hand", `"dependencies":{"ofa":"2.1.1"}`, lockOf3(`"dependencies":{"clsx":"2.1.1","ofa":"2.1.1"}`, clsx, ofa), nil, "clsx", "ofa"},
		{"the only one", `"name":"demo"`, lockOf3(`"dependencies":{"clsx":"2.1.1"}`, clsx), nil, "clsx", ""},
		{"with one of its own", `"devDependencies":{"ofa":"2.1.1"}`, lockOf3(`"dependencies":{"clsx":"2.1.1"},"devDependencies":{"ofa":"2.1.1"}`,
			l.entry("node_modules/clsx", `,"dependencies":{"deep":"2.1.1"}`), deep, l.entry("node_modules/ofa", `,"dev":true`)), nil, "clsx deep", "ofa"},
		{"one folder's own, and the top one's", `"dependencies":{"ofa":"2.1.1"}`, lockOf3(`"dependencies":{"deep":"2.1.1","ofa":"2.1.1"}`,
			l.entry("node_modules/ofa", `,"dependencies":{"clsx":"2.1.1","deep":"2.1.1"}`), l.entry("node_modules/ofa/node_modules/deep", ""), deep, clsx), nil, "deep", "ofa clsx ofa/node_modules/deep"},
		{"a peer of a package", `"dependencies":{"ofa":"2.1.1"}`, lockOf3(`"dependencies":{"deep":"2.1.1","ofa":"2.1.1"}`,
			l.entry("node_modules/ofa", `,"peerDependencies":{"clsx":"2.1.1"}`), l.entry("node_modules/clsx", `,"peer":true`), deep), nil, "deep", "ofa clsx"},
		{"npm 6 wrote it", `"dependencies":{"ofa":"2.1.1"}`, `{"name":"demo","version":"1.0.0","lockfileVersion":1,"requires":true,"dependencies":{` + strings.NewReplacer("node_modules/", "").Replace(clsx+","+ofa) + `}}`, nil, "", "ofa"},
		{"called extraneous, and needed", `"dependencies":{"ofa":"2.1.1"}`, lockOf3(`"dependencies":{"ofa":"2.1.1"}`, l.entry("node_modules/ofa", `,"extraneous":true`)), nil, "", "ofa"},
		{"made optional, for another system", `"dependencies":{"ofa":"2.1.1"},"optionalDependencies":{"clsx":"2.1.1"}`, lockOf3(`"dependencies":{"clsx":"2.1.1","ofa":"2.1.1"}`,
			l.entry("node_modules/clsx", `,"os":["aix"]`), ofa), nil, "clsx", "ofa"},
		{"a workspace whose folder is gone", `"workspaces":["packages/*"]`, lockOf3(`"workspaces":["packages/*"]`, a, `"packages/a":{"version":"1.0.0","devDependencies":{"ofa":"2.1.1"}}`, b,
			`"packages/b":{"version":"1.0.0","dependencies":{"clsx":"2.1.1"}}`, clsx, l.entry("node_modules/ofa", `,"dev":true`)),
			map[string]string{"packages/a/package.json": `{"name":"a","version":"1.0.0","devDependencies":{"ofa":"2.1.1"}}`}, "b clsx", "a ofa"},
		{"a workspace that needs less, and a link", `"workspaces":{"packages":["./packages/a/"]},"dependencies":{"b":"file:packages/b"}`, lockOf3(`"workspaces":{"packages":["./packages/a/"]},"dependencies":{"b":"file:packages/b"}`,
			a, `"packages/a":{"version":"1.0.0","dependencies":{"clsx":"2.1.1"}}`, b, `"packages/b":{"version":"1.0.0","dependencies":{"ofa":"2.1.1"}}`, clsx, l.entry("packages/b/node_modules/ofa", "")),
			map[string]string{"packages/a/package.json": `{"name":"a","version":"1.0.0"}`, "packages/b/package.json": `{"name":"b","version":"1.0.0","dependencies":{"ofa":"2.1.1"}}`}, "clsx", "a b ../packages/b/node_modules/ofa"},
	} {
		files := map[string]string{"package.json": "{" + c.needs + "}", "package-lock.json": c.lock}
		maps.Copy(files, c.files)
		dir, code, out := l.ci(files)
		if code != nil {
			t.Errorf("%s: %v\n%.900s", c.name, code, out)
			continue
		}
		modules := filepath.Join(dir, "node_modules")
		for _, at := range strings.Fields(c.left) {
			if _, err := os.Lstat(filepath.Join(modules, at)); err == nil {
				t.Errorf("%s: npm installed %s after all", c.name, at)
			}
		}
		if proof := lane.NotInstalled(dir); proof != "" {
			t.Errorf("%s: the proof says %q", c.name, proof)
		}
		for _, at := range strings.Fields(c.has) {
			at = filepath.Join(modules, at)
			if err := os.Rename(at, at+"-gone"); err != nil {
				t.Errorf("%s: npm did not install it: %v", c.name, err)
				continue
			}
			rel, _ := filepath.Rel(dir, at)
			if proof := lane.NotInstalled(dir); !strings.Contains(proof, "first "+rel) && !strings.Contains(proof, "did not install any") {
				t.Errorf("%s: without %s the proof says %q", c.name, rel, proof)
			}
			if err := os.Rename(at+"-gone", at); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// TestNoProofNoCommand: npm ci that ends with 0 and leaves less than the lock
// file names is a red of the files, and the command is not started. An npm of
// the project's tools stands in for one a setting made smaller.
func TestNoProofNoCommand(t *testing.T) {
	needFence(t)
	for did, want := range map[string]struct {
		code int
		says string
	}{
		"exit 0": {1, "did not install 1 package of the 1 in package-lock.json, first node_modules/clsx"},
		`mkdir -p node_modules/clsx; echo '{"version":"2.1.0"}' >node_modules/clsx/package.json`: {1, "did not install 1 package"},
		`mkdir -p node_modules/clsx; echo '{"version":"2.1.1"}' >node_modules/clsx/package.json`: {6, ""},
	} {
		w := newFenceWorld(t)
		bin := filepath.Join(filepath.Dir(w.repo), "npm", "bin")
		if err := os.MkdirAll(bin, 0o700); err != nil {
			t.Fatal(err)
		}
		fenceWrite(t, filepath.Join(bin, "npm"), "#!/bin/sh\n[ \"$2\" != --usage ] || { echo --allow-remote; exit 0; }\n"+did+"\n")
		if err := os.Chmod(filepath.Join(bin, "npm"), 0o700); err != nil {
			t.Fatal(err)
		}
		w.grant(`"tools": [%q], "path": [%q]`, filepath.Dir(bin), bin)
		fenceWrite(t, filepath.Join(w.clone, "package.json"), `{"name":"demo","version":"1.0.0","dependencies":{"clsx":"2.1.1"}}`)
		fenceWrite(t, filepath.Join(w.clone, "package-lock.json"), `{"packages":{"node_modules/clsx":{"version":"2.1.1"},"node_modules/other":{"version":"1.0.0","optional":true}}}`)
		a := w.args("run", "gate", "/bin/sh", "-c", "exit 6")
		code, out, errs := w.run(slices.Insert(a, slices.Index(a, "--"), "--npm-ci"))
		if code != want.code || !strings.Contains(errs, want.says) {
			t.Errorf("%q: exit %d, want %d and %q: %s%s", did, code, want.code, want.says, out, errs)
		}
	}
}
