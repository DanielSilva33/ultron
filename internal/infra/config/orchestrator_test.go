package config

import (
	"os"
	"reflect"
	"strings"
	"testing"
)

func orchUser() User {
	return User{Version: 1, Roots: []string{"/Users/alice/code"}, Host: Host{Name: "mac-1", Kind: "mac"}, DefaultTier: "telemetry",
		Orchestrator: map[string]Orchestrator{
			"demo-app": {StateFile: ".worktrees/.state/orchestrator-now.md", ProductionRepos: []string{"demo-api", "demo-web"}},
			"lab":      {StateFile: "STATE.md"},
		}}
}

// The hook reads the registration from the cache and, with the cache gone,
// from config.json: both give the same projects.
func TestOrchestratorSurvivesTheHookCache(t *testing.T) {
	home := t.TempDir()
	u := orchUser()
	if err := SaveUser(home, u); err != nil {
		t.Fatal(err)
	}
	if !HookCacheFresh(home) {
		t.Fatal("anchor: the cache is not in use")
	}
	cached, err := LoadHook(home)
	if err != nil || !reflect.DeepEqual(cached.Orchestrators, u.Orchestrator) {
		t.Fatalf("from the cache: %+v, %v", cached.Orchestrators, err)
	}
	if err := os.Remove(HookCachePath(home)); err != nil {
		t.Fatal(err)
	}
	decoded, err := LoadHook(home)
	if err != nil || !reflect.DeepEqual(decoded.Orchestrators, u.Orchestrator) {
		t.Fatalf("from config.json: %+v, %v", decoded.Orchestrators, err)
	}
	if k, o, ok := cached.Orchestrator("Demo-App"); !ok || k != "demo-app" || o.StateFile != ".worktrees/.state/orchestrator-now.md" {
		t.Errorf("case-folded lookup: %q %+v %v", k, o, ok)
	}
	if _, _, ok := cached.Orchestrator("demo"); ok {
		t.Error("an unregistered project is registered")
	}
}

func TestOrchestratorValidation(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(*User)
		want string
	}{
		"absolute state file": {func(u *User) { u.Orchestrator["lab"] = Orchestrator{StateFile: "/Users/alice/STATE.md"} }, "orchestrator.lab.state_file"},
		"escaping state file": {func(u *User) { u.Orchestrator["lab"] = Orchestrator{StateFile: "../other/STATE.md"} }, "orchestrator.lab.state_file"},
		"unclean state file":  {func(u *User) { u.Orchestrator["lab"] = Orchestrator{StateFile: "a/../STATE.md"} }, "orchestrator.lab.state_file"},
		"no state file":       {func(u *User) { u.Orchestrator["lab"] = Orchestrator{} }, "orchestrator.lab.state_file"},
		"tab in state file":   {func(u *User) { u.Orchestrator["lab"] = Orchestrator{StateFile: "a\tb.md"} }, "orchestrator.lab.state_file"},
		"bad repo name": {func(u *User) {
			u.Orchestrator["lab"] = Orchestrator{StateFile: "S.md", ProductionRepos: []string{"a,b"}}
		}, "production_repos"},
		"bad project name":     {func(u *User) { u.Orchestrator["a/b"] = Orchestrator{StateFile: "S.md"} }, `bad project name "a/b"`},
		"names differ in case": {func(u *User) { u.Orchestrator["LAB"] = Orchestrator{StateFile: "S.md"} }, "differ only in case"},
	} {
		u := orchUser()
		if err := u.Validate(); err != nil {
			t.Fatalf("anchor: the base config is invalid: %v", err)
		}
		tc.edit(&u)
		if err := u.Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
}
