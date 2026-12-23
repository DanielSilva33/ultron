package edge

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/domain"
)

func mkdirs(t *testing.T, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func bashAt(t *testing.T, cwd string) []byte {
	t.Helper()
	return bytes.ReplaceAll(fixture(t, "PostToolUse.Bash.json"), []byte(`"cwd":"`+FixtureRoot+`/demo-app`), []byte(`"cwd":"`+cwd))
}

func assertNotCaptured(t *testing.T, name string, o Options, payload []byte) {
	t.Helper()
	if wrote, _ := RunHook(bytes.NewReader(payload), o); wrote {
		t.Errorf("%s: captured %v", name, spoolLines(t, o))
	}
}

// APFS is case-insensitive: a case variant of an off project's path is the
// same folder and must stay off.
func TestHookTierCaseVariants(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("case-insensitive filesystem only")
	}
	root := t.TempDir()
	mkdirs(t, filepath.Join(root, "secret-lab", "sub"), filepath.Join(root, "quiet", "sub"), filepath.Join(root, "demo-app"))
	if err := os.WriteFile(filepath.Join(root, "quiet", IgnoreFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, cwd := range map[string]string{
		"folder case":          filepath.Join(root, "SECRET-Lab", "sub"),
		"root case":            strings.ToUpper(root) + "/secret-lab/sub",
		"ignore file, case":    filepath.Join(root, "QUIET", "sub"),
		"root and ignore case": strings.ToLower(root) + "/Quiet",
	} {
		assertNotCaptured(t, name, opts(t, root), bashAt(t, cwd))
	}
	got := hookOne(t, opts(t, root), bashAt(t, strings.ToLower(root)+"/DEMO-APP"))
	if got["project"] != "demo-app" || got["tier"] != "full" {
		t.Errorf("alias case: %v", got)
	}
}

// A symlink into an off project, or a root reached through a symlink, must
// not move the session out of the off tier.
func TestHookTierSymlinks(t *testing.T) {
	root, other := t.TempDir(), t.TempDir()
	off := filepath.Join(root, "secret-lab")
	mkdirs(t, filepath.Join(off, "sub"), filepath.Join(root, "demo-app"))
	symlink(t, off, filepath.Join(root, "innocent"))
	symlink(t, off, filepath.Join(other, "link"))
	symlink(t, root, filepath.Join(other, "www"))
	realOff, err := filepath.EvalSymlinks(off)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name  string
		roots []string
		cwd   string
	}{
		{"link inside root", []string{root}, filepath.Join(root, "innocent", "sub")},
		{"link outside roots", []string{root}, filepath.Join(other, "link")},
		{"root is a link, cwd is real", []string{filepath.Join(other, "www")}, filepath.Join(realOff, "sub")},
		{"root is real, cwd via root link", []string{root}, filepath.Join(other, "www", "secret-lab")},
	}
	for _, tc := range cases {
		assertNotCaptured(t, tc.name, opts(t, tc.roots...), bashAt(t, tc.cwd))
	}
	// Control: a real project keeps its tier whichever spelling reaches it.
	for _, cwd := range []string{filepath.Join(root, "demo-app"), filepath.Join(other, "www", "demo-app")} {
		got := hookOne(t, opts(t, root), bashAt(t, cwd))
		if got["project"] != "demo-app" || got["tier"] != "full" {
			t.Errorf("control %s: %v", cwd, got)
		}
	}
}

// A path that lands in an off or ignored project is dropped even when the
// session runs in an open one.
func TestHookTargetInOffProjectDropped(t *testing.T) {
	root := t.TempDir()
	mkdirs(t, filepath.Join(root, "demo-app"), filepath.Join(root, "secret-lab"), filepath.Join(root, "quiet"), filepath.Join(root, "demo-new"))
	if err := os.WriteFile(filepath.Join(root, "quiet", IgnoreFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	symlink(t, filepath.Join(root, "secret-lab"), filepath.Join(root, "demo-app", "link"))
	cwd := filepath.Join(root, "demo-app")
	payload := func(tool, key, target string) []byte {
		return []byte(`{"hook_event_name":"PostToolUse","session_id":"s1","cwd":"` + cwd + `","tool_name":"` + tool +
			`","tool_use_id":"t-` + tool + `","tool_input":{"` + key + `":"` + target + `"},"tool_response":{}}`)
	}
	cases := []struct{ tool, key, target string }{
		{"Read", "file_path", filepath.Join(root, "secret-lab", "notes.md")},
		{"Write", "file_path", filepath.Join(root, "secret-lab", "new", "x.go")},
		{"Edit", "file_path", filepath.Join(root, "quiet", "a.txt")},
		{"Grep", "path", filepath.Join(root, "secret-lab")},
		{"Glob", "path", "../quiet"},
		{"Read", "file_path", filepath.Join(cwd, "link", "notes.md")},
		// A telemetry project drops paths too, even when a standard session reads into it.
		{"Read", "file_path", filepath.Join(root, "demo-new", "strategy.go")},
	}
	if runtime.GOOS == "darwin" {
		cases = append(cases, struct{ tool, key, target string }{"Read", "file_path", filepath.Join(root, "Secret-Lab", "notes.md")})
	}
	for _, tc := range cases {
		got := hookOne(t, opts(t, root), payload(tc.tool, tc.key, tc.target))
		if v, ok := got["target"]; ok {
			t.Errorf("%s %s: target = %v", tc.tool, tc.target, v)
		}
	}
	// Control: a target in the session's own project is kept.
	got := hookOne(t, opts(t, root), payload("Read", "file_path", filepath.Join(cwd, "GLOBAL_CONTEXT.md")))
	if got["target"] != "GLOBAL_CONTEXT.md" {
		t.Errorf("control: target = %v", got["target"])
	}
}

// A project folder holding a control character ships as _other at _other's
// tier (telemetry at most), not at the root's default: no cwd, no target.
func TestHookControlFolderTakesOtherTier(t *testing.T) {
	o := opts(t)
	o.Policy.Default = domain.TierFull
	dir := FixtureRoot + "/demo\tapp"
	got := hookOne(t, o, mustJSON(map[string]any{
		"hook_event_name": "PostToolUse", "session_id": "s1", "cwd": dir + "/sub",
		"tool_name": "Read", "tool_use_id": "t1", "tool_input": map[string]any{"file_path": dir + "/sub/a.go"},
	}))
	if got["project"] != domain.OtherProject || got["tier"] != string(domain.TierTelemetry) || got["cwd"] != nil || got["target"] != nil {
		t.Errorf("control folder: %v", got)
	}
	// Anchor: the same layout without the control ships at the default.
	plain := hookOne(t, o, mustJSON(map[string]any{
		"hook_event_name": "PostToolUse", "session_id": "s1", "cwd": FixtureRoot + "/demoapp/sub",
		"tool_name": "Read", "tool_use_id": "t1", "tool_input": map[string]any{"file_path": FixtureRoot + "/demoapp/sub/a.go"},
	}))
	if plain["tier"] != string(domain.TierFull) || plain["cwd"] != "sub" {
		t.Errorf("plain folder: %v", plain)
	}
}
