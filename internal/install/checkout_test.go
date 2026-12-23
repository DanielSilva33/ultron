package install

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const extraMain = `package main

import ("fmt"; "os")

func init() { if len(os.Args) > 1 && os.Args[1] == "extra" { fmt.Print("the commit's"); os.Exit(0) } }
`

// ULT-C3 M1: agents write the repository's git dir, and the operator's
// shell may carry anything. Neither changes what main's sha builds.
func TestBuildTakesNothingOutsideTheCommit(t *testing.T) {
	for name, plant := range map[string]func(t *testing.T, r repo, sha, evil string){
		"export-ignore": func(t *testing.T, r repo, sha, evil string) {
			r.write(".git/info/attributes", "cmd/ultron/extra.go export-ignore\n")
			if strings.Contains(r.git("archive", sha), "the commit's") {
				t.Fatal("the attributes are not in effect")
			}
		},
		"smudge filter": func(t *testing.T, r repo, sha, evil string) {
			r.write(".git/info/attributes", "*.go filter=evil\n")
			r.git("config", "filter.evil.smudge", "sed s/commit/writer/")
			if !strings.Contains(r.git("archive", sha), "the writer's") {
				t.Fatal("the filter is not in effect")
			}
		},
		"replace ref": func(t *testing.T, r repo, sha, evil string) {
			r.git("checkout", "-q", "--detach")
			r.write("cmd/ultron/extra.go", strings.Replace(extraMain, "commit", "writer", 1))
			r.git("replace", sha, r.commit(""))
			if !strings.Contains(r.git("archive", sha), "the writer's") {
				t.Fatal("the replace ref is not in effect")
			}
		},
		"GIT_DIR": func(t *testing.T, r repo, sha, evil string) {
			other := newRepo(t)
			other.commit("")
			t.Setenv("GIT_DIR", filepath.Join(other.dir, ".git"))
		},
		"GOFLAGS": func(t *testing.T, r repo, sha, evil string) { t.Setenv("GOFLAGS", "-toolexec="+evil) },
		"go env -w": func(t *testing.T, r repo, sha, evil string) {
			p := filepath.Join(t.TempDir(), "env")
			if err := os.WriteFile(p, []byte("GOFLAGS=-toolexec="+evil+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("GOENV", p)
			t.Setenv("GOFLAGS", "") // set, even empty, it would win
			os.Unsetenv("GOFLAGS")
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRepo(t)
			r.write("cmd/ultron/extra.go", extraMain)
			sha := r.commit("")
			ran := filepath.Join(t.TempDir(), "ran")
			evil := filepath.Join(t.TempDir(), "tool")
			if err := os.WriteFile(evil, []byte("#!/bin/sh\necho ran >> "+ran+"\nexec \"$@\"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			plant(t, r, sha, evil)
			in := installer(r, t.TempDir())
			if got := in.must(t); got != sha {
				t.Fatalf("installed %s, want %s", got, sha)
			}
			if out, err := exec.Command(in.Bin, "extra").Output(); err != nil || string(out) != "the commit's" {
				t.Errorf("the binary says %q (%v)", out, err)
			}
			if _, err := os.Stat(ran); err == nil {
				t.Error("a tool planted in the settings ran in the build")
			}
		})
	}
}

// The Go from Homebrew has GOTOOLCHAIN=local in its go.env: a build that does
// not say auto ends where this project needs a newer Go.
func TestGoBuildMayFetchItsToolchain(t *testing.T) {
	t.Setenv("GOTOOLCHAIN", "local")
	var got []string
	for _, kv := range goBuild(t.Context()).Env {
		if strings.HasPrefix(kv, "GOTOOLCHAIN=") {
			got = append(got, kv)
		}
	}
	if len(got) != 1 || got[0] != "GOTOOLCHAIN=auto" {
		t.Errorf("go build runs with %q", got)
	}
}
