package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/edge/fence"
)

// tarball is a package of one file, as a registry serves it.
func tarball(t *testing.T, name, version string) (tgz []byte, integrity string) {
	t.Helper()
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	w := tar.NewWriter(z)
	text := fmt.Sprintf(`{"name":%q,"version":%q}`, name, version)
	if err := w.WriteHeader(&tar.Header{Name: "package/package.json", Mode: 0o644, Size: int64(len(text))}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(text)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha512.Sum512(b.Bytes())
	return b.Bytes(), "sha512-" + base64.StdEncoding.EncodeToString(sum[:])
}

// TestNoAddressOfPackageJSONInstalls is the real npm against a registry of
// its own. An address in package.json, or in an entry's own dependencies,
// goes before the locked tarball: npm would put evil at node_modules/clsx,
// with the lock file as he knows it. What npm says of each failure is a
// verdict on the files, or none when the registry or the way to it failed.
func TestNoAddressOfPackageJSONInstalls(t *testing.T) {
	npm, err := exec.LookPath("npm")
	if err != nil {
		t.Skip("no npm here")
	}
	mux := http.NewServeMux()
	reg := httptest.NewServer(mux)
	defer reg.Close()
	mux.HandleFunc("/down/", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) })
	mux.HandleFunc("/slow/", func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	shut := httptest.NewServer(http.NotFoundHandler())
	shut.Close()
	at := func(name string) string { return reg.URL + "/" + name + "/-/" + name + "-2.1.1.tgz" }
	integrity := map[string]string{}
	for _, name := range []string{"clsx", "evil", "parent"} {
		tgz, sum := tarball(t, name, "2.1.1")
		integrity[name] = sum
		mux.HandleFunc("/"+name+"/-/", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(tgz) })
		mux.HandleFunc("/"+name, func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"name": name, "dist-tags": map[string]any{"latest": "2.1.1"}, "versions": map[string]any{
				"2.1.1": map[string]any{"name": name, "version": "2.1.1", "dist": map[string]any{"tarball": at(name), "integrity": sum}}}})
		})
	}
	type obj = map[string]any
	entry := func(name string, more obj) obj {
		e := obj{"version": "2.1.1", "resolved": at(name), "integrity": integrity[name]}
		for k, v := range more {
			e[k] = v
		}
		return e
	}
	plain := obj{"clsx": "^2.1.1"}
	for _, c := range []struct {
		name     string
		pkg      obj
		root     obj // dependencies of the lock's own root entry
		packages obj
		says     string // "" installs clsx
		host     bool   // not the files' fault
	}{
		{"as main has it", obj{"dependencies": plain}, plain, obj{"node_modules/clsx": entry("clsx", nil)}, "", false},
		{"an address in dependencies", obj{"dependencies": obj{"clsx": at("evil")}}, plain, obj{"node_modules/clsx": entry("clsx", nil)}, "EALLOWREMOTE", false},
		{"an address in overrides too", obj{"dependencies": obj{"parent": "^2.1.1", "clsx": at("evil")}, "overrides": obj{"clsx": at("evil")}}, obj{"parent": "^2.1.1", "clsx": "^2.1.1"},
			obj{"node_modules/parent": entry("parent", obj{"dependencies": plain}), "node_modules/clsx": entry("clsx", nil)}, "EALLOWREMOTE", false},
		{"an address in a locked entry", obj{"dependencies": obj{"parent": "^2.1.1"}}, obj{"parent": "^2.1.1"},
			obj{"node_modules/parent": entry("parent", obj{"dependencies": obj{"clsx": at("evil")}}), "node_modules/clsx": entry("clsx", nil)}, "EALLOWREMOTE", false},
		{"a lock out of step", obj{"dependencies": obj{"clsx": "^2.1.1", "parent": "^2.1.1"}}, plain, obj{"node_modules/clsx": entry("clsx", nil)}, "EUSAGE", false},
		{"no such version", obj{"dependencies": plain}, plain, obj{"node_modules/clsx": entry("clsx", obj{"resolved": at("gone")})}, "E404", false},
		{"other bytes than the lock's", obj{"dependencies": plain}, plain, obj{"node_modules/clsx": entry("clsx", obj{"integrity": integrity["evil"]})}, "EINTEGRITY", false},
		{"a version that is none", obj{"dependencies": plain}, plain, obj{"node_modules/clsx": entry("clsx", obj{"version": 3})}, "Invalid version", false},
		{"a registry that fails", obj{"dependencies": plain}, plain, obj{"node_modules/clsx": entry("clsx", obj{"resolved": at("down")})}, "E503", true},
		{"a registry that hangs", obj{"dependencies": plain}, plain, obj{"node_modules/clsx": entry("clsx", obj{"resolved": at("slow")})}, "network timeout", true},
		{"no registry", obj{"dependencies": plain}, plain, obj{"node_modules/clsx": entry("clsx", nil)}, "ECONNREFUSED", true},
	} {
		dir, home := t.TempDir(), t.TempDir()
		c.pkg["name"], c.pkg["version"] = "demo", "1.0.0"
		c.packages[""] = obj{"name": "demo", "version": "1.0.0", "dependencies": c.root}
		for file, v := range map[string]any{"package.json": c.pkg, "package-lock.json": obj{"name": "demo", "version": "1.0.0", "lockfileVersion": 3, "requires": true, "packages": c.packages}} {
			b, err := json.Marshal(v)
			if err == nil {
				err = os.WriteFile(filepath.Join(dir, file), b, 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		argv := slices.Clone(npmCI)
		if last := argv[len(argv)-1]; last != "--registry=https://registry.npmjs.org/" {
			t.Fatalf("anchor: the last word is %q", last)
		}
		argv[len(argv)-1] = "--registry=" + reg.URL + "/"
		if c.name == "no registry" {
			argv[len(argv)-1] = "--registry=" + shut.URL + "/"
			b, _ := os.ReadFile(filepath.Join(dir, "package-lock.json"))
			fenceWrite(t, filepath.Join(dir, "package-lock.json"), strings.ReplaceAll(string(b), reg.URL, shut.URL))
		}
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Dir, cmd.Env = dir, []string{"PATH=" + filepath.Dir(npm) + ":/usr/bin:/bin", "HOME=" + home, "npm_config_cache=" + filepath.Join(home, "npm"),
			"npm_config_fetch_retries=0", "npm_config_fetch_timeout=1500"}
		out, err := cmd.CombinedOutput()
		got, _ := os.ReadFile(filepath.Join(dir, "node_modules", "clsx", "package.json"))
		if c.says == "" && (err != nil || !strings.Contains(string(got), `"clsx"`)) || c.says != "" && (err == nil || !strings.Contains(string(out), c.says)) || strings.Contains(string(got), "evil") {
			t.Errorf("%s: %v, node_modules/clsx is %s\n%s", c.name, err, got, out)
		}
		if why := fence.NPMRefused(string(out)); c.says != "" && c.host != (why == "") || !c.host && !strings.Contains(why, c.says) {
			t.Errorf("%s: the files are refused for %q\n%s", c.name, why, out)
		}
	}
}

// TestNoSettingOfTheProjectChangesWhatNpmSays: the project's .npmrc is a
// worker's, and code reads npm's words. Whatever it sets, the refusal reads as
// it does with no .npmrc.
func TestNoSettingOfTheProjectChangesWhatNpmSays(t *testing.T) {
	npm, err := exec.LookPath("npm")
	if err != nil {
		t.Skip("no npm here")
	}
	reg := httptest.NewServer(http.NotFoundHandler())
	defer reg.Close()
	refusal := func(npmrc string) (why, out string) {
		dir, home := t.TempDir(), t.TempDir()
		for file, text := range map[string]string{
			"package.json": `{"name":"demo","version":"1.0.0","dependencies":{"clsx":"2.1.1"}}`,
			"package-lock.json": `{"name":"demo","version":"1.0.0","lockfileVersion":3,"packages":{"":{"name":"demo","version":"1.0.0","dependencies":{"clsx":"2.1.1"}},` +
				`"node_modules/clsx":{"version":"2.1.1","resolved":"` + reg.URL + `/clsx/-/clsx-2.1.1.tgz","integrity":"sha512-eA=="}}}`,
			".npmrc": npmrc,
		} {
			fenceWrite(t, filepath.Join(dir, file), text)
		}
		cmd := exec.Command(npmCI[0], append(slices.Clone(npmCI[1:]), "--registry="+reg.URL+"/")...)
		cmd.Dir, cmd.Env = dir, []string{"PATH=" + filepath.Dir(npm) + ":/usr/bin:/bin", "HOME=" + home, "npm_config_cache=" + filepath.Join(home, "npm")}
		said, err := cmd.CombinedOutput()
		if err == nil {
			t.Errorf("%q: npm ends with 0 and installed nothing", npmrc)
		}
		return strings.ReplaceAll(fence.NPMRefused(string(said)), home, "HOME"), string(said)
	}
	plain, out := refusal("")
	if !strings.HasPrefix(plain, "npm error code E404 ") {
		t.Fatalf("anchor: %q\n%s", plain, out)
	}
	for _, npmrc := range []string{
		"heading=evil\n", "color=always\n", "color=true\n", "loglevel=silent\n", "loglevel=silly\n", "json=true\n", "usage=true\n", "dry-run=true\n",
		"timing=true\n", "unicode=true\n", "progress=true\n", "lang=pt_BR\n", "language=pt\n", "logs-max=0\n", "logs-dir=/dev/null/x y\n", "long=true\n", "parseable=true\n",
		"heading=evil\ncolor=always\nloglevel=silent\njson=true\nusage=true\ndry-run=true\ntiming=true\nunicode=true\nprogress=true\nlogs-max=0\n",
	} {
		if why, out := refusal(npmrc); why != plain {
			t.Errorf("%q: the refusal reads %q, want %q\n%.600s", npmrc, why, plain, out)
		}
	}
}

// TestRealNpmKnowsTheFlagInTheFence: the check of npm itself runs behind the
// wall too. The lock names nothing, so nothing is asked of a registry.
func TestRealNpmKnowsTheFlagInTheFence(t *testing.T) {
	needFence(t)
	npm, err := exec.LookPath("npm")
	if err != nil {
		t.Skip("no npm here")
	}
	w := newFenceWorld(t)
	bin := filepath.Dir(npm)
	w.grant(`"tools": [%q], "path": [%q]`, filepath.Dir(bin), bin)
	fenceWrite(t, filepath.Join(w.clone, "package.json"), `{"name":"demo","version":"1.0.0"}`)
	fenceWrite(t, filepath.Join(w.clone, "package-lock.json"), `{"name":"demo","version":"1.0.0","lockfileVersion":3,"packages":{"":{"name":"demo","version":"1.0.0"}}}`)
	a := w.args("run", "gate", "/bin/sh", "-c", "exit 6")
	if code, out, errs := w.run(slices.Insert(a, slices.Index(a, "--"), "--npm-ci")); code != 6 {
		t.Errorf("exit %d, want the command's own 6: %s%s", code, out, errs)
	}
}
