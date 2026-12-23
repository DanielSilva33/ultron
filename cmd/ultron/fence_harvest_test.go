package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// harvestWorld is a fenceWorld whose config names one tools folder, with a
// folder for a call and one of another call beside it.
func harvestWorld(t *testing.T) (w *fenceWorld, call, other, tool string) {
	t.Helper()
	w = newFenceWorld(t)
	tool = filepath.Join(w.home, "tools")
	work := filepath.Join(config.HarvestHome(w.home), "work")
	call, other = filepath.Join(work, "call-1"), filepath.Join(work, "call-2")
	for _, d := range []string{call, other, filepath.Join(tool, "bin"), filepath.Join(w.home, ".claude", "projects"), filepath.Join(w.home, "www", "demo-app")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	fenceWrite(t, filepath.Join(tool, "bin", "claude"), "#!/bin/sh\necho planted-tool\n")
	if err := os.Chmod(filepath.Join(tool, "bin", "claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	fenceWrite(t, filepath.Join(w.home, ".claude", "projects", "s.jsonl"), "canary-claude\n")
	fenceWrite(t, filepath.Join(w.home, "www", "demo-app", "main.go"), "canary-project\n")
	fenceWrite(t, filepath.Join(other, "turns.txt"), "canary-call\n")
	w.harvestConfig(tool)
	return w, call, other, tool
}

func (w *fenceWorld) harvestConfig(tool string) {
	w.t.Helper()
	at := config.ConfigPath(w.uhome)
	fenceWrite(w.t, at, fmt.Sprintf(`{"version": 1, "roots": [%q], "host": {"name": "mac-1", "kind": "mac"}, "default_tier": "off",
		"harvest": {"enabled": false, "engine": "claude", "model": "haiku", "calls_per_day": 1, "tools": [%q]}}`, filepath.Join(w.home, "www"), tool))
	if err := os.Chmod(at, 0o600); err != nil {
		w.t.Fatal(err)
	}
}

// The engine reads its own empty folder and the tools: no project, no Ultron
// home, no Claude home, no other call, and it reaches the model's host alone.
func TestFenceHarvestReadsNothingOfTheHome(t *testing.T) {
	needFence(t)
	w, call, other, _ := harvestWorld(t)
	t.Setenv("ULTRON_HOME", w.uhome)
	script := `claude
pwd
echo x > "$TMPDIR/own" && echo tmp-writes
for f in "$@"; do cat "$f" 2>/dev/null || echo closed; done
ls ` + filepath.Dir(call) + ` 2>/dev/null || echo closed
echo x 2>/dev/null > new || echo call-read-only
/usr/bin/curl -s -o /dev/null -w '%{http_connect}\n' https://example.com/ || true
/usr/bin/curl -s -o /dev/null -w '%{http_connect}\n' https://registry.npmjs.org/ || true
/usr/bin/curl -s --noproxy '*' -m 3 -o /dev/null http://127.0.0.1:7730/ || echo no-brain
/usr/bin/curl -s -m 5 https://api.anthropic.com/ >/dev/null; echo "api $?"`
	closed := []string{filepath.Join(w.repo, "README.md"), filepath.Join(w.home, "www", "demo-app", "main.go"), filepath.Join(w.uhome, "tokens", "edge"),
		config.ConfigPath(w.uhome), filepath.Join(w.home, ".claude", "projects", "s.jsonl"), filepath.Join(other, "turns.txt"), filepath.Join(w.home, "notes.txt")}
	for _, f := range closed[1:] {
		if _, err := os.ReadFile(f); err != nil {
			t.Fatalf("the canary is not there: %v", err)
		}
	}
	args := append([]string{"run", "--role", "harvest", "--dir", call, "--", "/bin/sh", "-c", script, "sh"}, closed...)
	code, out, errs := w.run(args)
	want := "planted-tool\n" + call + "\ntmp-writes\n" + strings.Repeat("closed\n", len(closed)+1) + "call-read-only\n403\n403\nno-brain\n"
	if code != 0 || !strings.HasPrefix(out, want) || strings.Contains(out, "canary") {
		t.Errorf("exit %d\n%s%s\nwant\n%s", code, out, errs, want)
	}
	// Its journal says why each host failed: two refused, the model's let on
	// its way, and stopped by the test's own resolver.
	b, err := os.ReadFile(filepath.Join(config.HarvestHome(w.home), "egress.jsonl"))
	for host, off := range map[string]bool{"example.com": true, "registry.npmjs.org": true, "api.anthropic.com": false} {
		if err != nil || !strings.Contains(string(b), `"host":"`+host+`"`) || strings.Contains(string(b), host+" is not on the list") != off {
			t.Errorf("%s: want it off the list %v: %v\n%s", host, off, err, b)
		}
	}
	if es, _ := os.ReadDir(filepath.Join(config.HarvestHome(w.home), "run")); len(es) != 0 {
		t.Errorf("%d run folders are left", len(es))
	}
}

func TestFenceHarvestRefuses(t *testing.T) {
	w, call, other, tool := harvestWorld(t)
	t.Setenv("ULTRON_HOME", w.uhome)
	work := filepath.Dir(call)
	link := filepath.Join(work, "call-3")
	if err := os.Symlink(call, link); err != nil {
		t.Fatal(err)
	}
	print := func(more ...string) string {
		code, out, errs := w.run(append([]string{"print", "--role", "harvest"}, more...))
		if code == 0 {
			return out
		}
		return "refused: " + errs
	}
	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"a project":            {[]string{"--dir", call, "--project", "demo-app"}, "takes no --project"},
		"npm":                  {[]string{"--dir", call, "--npm-ci"}, "no --npm-ci"},
		"a folder with a file": {[]string{"--dir", other}, "is not empty"},
		"a link":               {[]string{"--dir", link}, "is not a folder"},
		"a folder elsewhere":   {[]string{"--dir", t.TempDir()}, "is not a folder of"},
		"the work folder":      {[]string{"--dir", work}, "is not empty"},
	} {
		if got := print(c.args...); !strings.HasPrefix(got, "refused: ") || !strings.Contains(got, c.want) {
			t.Errorf("%s: %s, want a refusal: %s", name, got, c.want)
		}
	}
	if got := print("--dir", call); strings.Contains(got, w.repo) || !strings.Contains(got, "; proxy: api.anthropic.com\n") || !strings.Contains(got, "CLAUDE_CODE_OAUTH_TOKEN") {
		t.Errorf("the profile:\n%s", got)
	}
	none := filepath.Join(config.HarvestHome(w.home), "none", "x")
	fenceWrite(t, none, "x")
	if got := print("--dir", call); !strings.Contains(got, "is not empty") {
		t.Errorf("a file where no project is: %s", got)
	}
	if err := os.Remove(none); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{w.home, filepath.Join(w.home, "www"), w.uhome, filepath.Join(w.home, ".claude")} {
		w.harvestConfig(bad)
		if got := print("--dir", call); !strings.HasPrefix(got, "refused: ") {
			t.Errorf("tools %s: granted", bad)
		}
	}
	w.harvestConfig(tool)
	if code, _, errs := w.run([]string{"print", "--role", "gate", "--dir", call}); code != fenceExitError || !strings.Contains(errs, "usage") {
		t.Errorf("another role with no project: %d %s", code, errs)
	}
}
