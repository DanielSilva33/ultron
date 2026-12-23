package config

import (
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
)

func demoUser() User {
	return User{
		Version:     1,
		Roots:       []string{"/Users/alice/code"},
		Host:        Host{Name: "mac-1", Kind: "mac"},
		DefaultTier: domain.TierTelemetry,
		Tiers:       map[string]domain.Tier{"demo-app": domain.TierFull, "secret-lab": domain.TierOff},
		Aliases:     map[string]string{"old-demo-app": "demo-app"},
	}
}

func TestUserValidate(t *testing.T) {
	if err := demoUser().Validate(); err != nil {
		t.Fatalf("demo config: %v", err)
	}
	bad := map[string]func(*User){
		"version":      func(u *User) { u.Version = 2 },
		"no roots":     func(u *User) { u.Roots = nil },
		"relative":     func(u *User) { u.Roots = []string{"code"} },
		"root newline": func(u *User) { u.Roots = []string{"/x\nroot\t/y"} },
		"host name":    func(u *User) { u.Host.Name = "my host" },
		"host kind":    func(u *User) { u.Host.Kind = "phone" },
		"default":      func(u *User) { u.DefaultTier = "everything" },
		"tier value":   func(u *User) { u.Tiers = map[string]domain.Tier{"demo-app": "max"} },
		"slug slash":   func(u *User) { u.Tiers = map[string]domain.Tier{"a/b": domain.TierOff} },
		"slug tab":     func(u *User) { u.Tiers = map[string]domain.Tier{"a\tb": domain.TierOff} },
		"slug C1":      func(u *User) { u.Tiers = map[string]domain.Tier{"a\u0085b": domain.TierOff} },
		"root C1":      func(u *User) { u.Roots = []string{"/x\u009broot"} },
		"alias":        func(u *User) { u.Aliases = map[string]string{"..": "demo-app"} },
	}
	for name, mut := range bad {
		u := demoUser()
		mut(&u)
		if u.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestLoadUserRejectsUnknownKeys(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(ConfigPath(home), []byte(`{"version":1,"roots":["/a"],"host":{"name":"h","kind":"mac"},"default_tier":"telemetry","tier":{"x":"off"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadUser(home); err == nil || !strings.Contains(err.Error(), "tier") {
		t.Errorf("typo key accepted: %v", err)
	}
}

func TestHookCacheRoundTrip(t *testing.T) {
	home := t.TempDir()
	u := demoUser()
	if err := SaveUser(home, u); err != nil {
		t.Fatal(err)
	}
	if !HookCacheFresh(home) {
		t.Fatal("cache not fresh after SaveUser")
	}
	got, _, err := readHookCache(HookCachePath(home))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, u.Hook()) {
		t.Errorf("cache %+v\nwant  %+v", got, u.Hook())
	}
	loaded, err := LoadUser(home)
	loaded.src = ""
	if err != nil || !reflect.DeepEqual(loaded, u) {
		t.Errorf("config round trip: %+v %v", loaded, err)
	}
}

// A hand edit of config.json must win over an older cache at once.
func TestLoadHookPrefersNewerConfig(t *testing.T) {
	home := t.TempDir()
	u := demoUser()
	if err := SaveUser(home, u); err != nil {
		t.Fatal(err)
	}
	if h, err := LoadHook(home); err != nil || h.Policy.Tier("demo-app") != domain.TierFull {
		t.Fatalf("cached: %+v %v", h, err)
	}
	u.Tiers["demo-app"] = domain.TierOff
	b := []byte(`{"version":1,"roots":["/Users/alice/code"],"host":{"name":"mac-1","kind":"mac"},"default_tier":"telemetry","tiers":{"demo-app":"off"}}`)
	if err := os.WriteFile(ConfigPath(home), b, 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(time.Minute)
	if err := os.Chtimes(ConfigPath(home), future, future); err != nil {
		t.Fatal(err)
	}
	if HookCacheFresh(home) {
		t.Error("cache reported fresh after a newer config")
	}
	if h, err := LoadHook(home); err != nil || h.Policy.Tier("demo-app") != domain.TierOff {
		t.Errorf("stale cache won: %+v %v", h, err)
	}
	// A broken config is an error, never a silent default.
	if err := os.WriteFile(ConfigPath(home), []byte(`{"version":1,`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(ConfigPath(home), future.Add(time.Minute), future.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadHook(home); err == nil {
		t.Error("broken config loaded")
	}
}

func TestLoadHookWithoutConfig(t *testing.T) {
	h, err := LoadHook(t.TempDir())
	if err != nil || len(h.Roots) != 0 || h.Policy.Tier("anything") != domain.TierTelemetry {
		t.Errorf("no config: %+v %v", h, err)
	}
}

func TestHookCacheRejectsGarbage(t *testing.T) {
	home := t.TempDir()
	for _, body := range []string{"", "ultron-hook-cache 1\nroot\t/a\n", "ultron-hook-cache 1\nbogus\tx\nend\n", "ultron-hook-cache 1\ndefault\tmax\nend\n", "ultron-hook-cache 2\ndefault\ttelemetry\nend\n"} {
		if err := os.WriteFile(HookCachePath(home), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := readHookCache(HookCachePath(home)); err == nil {
			t.Errorf("accepted %q", body)
		}
	}
}

// The shipped example must stay a valid config.
func TestExampleConfigIsValid(t *testing.T) {
	if tc, err := (User{Turns: []byte(`{"enabled": true}`)}).TurnsConfig(); err != nil || !tc.Enabled {
		t.Fatalf("turns on = %+v, %v", tc, err)
	}
	for _, raw := range []string{``, `{"enabled": false}`, `{"enable": true}`, `{"enabled": "yes"}`} {
		if tc, err := (User{Turns: []byte(raw)}).TurnsConfig(); tc.Enabled || (err != nil) != (len(raw) > 0 && raw != `{"enabled": false}`) {
			t.Errorf("turns %s = %+v, %v: anything but a plain true is off", raw, tc, err)
		}
	}
	for raw, want := range map[string]string{
		``:                  "[standard full]",
		`{"enabled": true}`: "[standard full]",
		`{"enabled": true, "tiers": ["telemetry", "full"]}`:  "[telemetry full]",
		`{"enabled": true, "tiers": null}`:                   "",
		`{"enabled": true, "tiers": []}`:                     "",
		`{"enabled": true, "tiers": "full"}`:                 "",
		`{"enabled": true, "tiers": ["full", "off"]}`:        "",
		`{"enabled": true, "tiers": ["full", ""]}`:           "",
		`{"enabled": true, "tiers": ["Full"]}`:               "",
		`{"enabled": true, "tiers": ["full", "everything"]}`: "",
	} {
		tc, err := (User{Turns: []byte(raw)}).TurnsConfig()
		if got := fmt.Sprint(tc.Tiers); want != "" && (err != nil || got != want) || want == "" && (err == nil || tc.Enabled || tc.Tiers != nil) {
			t.Errorf("turns %s = %+v, %v, want %q", raw, tc, err, want)
		}
	}
	b, err := os.ReadFile("../../../deploy/config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	u, err := decodeUser(b)
	if err != nil {
		t.Fatalf("deploy/config.example.json: %v", err)
	}
	if r, err := u.Dispatch(); err != nil || len(r.Providers) == 0 || len(r.Routing.Roles) == 0 {
		t.Fatal("deploy/config.example.json: no providers or routing")
	}
	if err := u.ValidateRouting(); err != nil {
		t.Fatalf("deploy/config.example.json routing: %v", err)
	}
	if srcs, err := u.LimitSources(t.TempDir()); err != nil || len(srcs) == 0 {
		t.Fatalf("deploy/config.example.json limits: %d sources, %v", len(srcs), err)
	}
	t.Setenv("HOME", "/Users/alice")
	if b, err := u.BackupConfig("/Users/alice/.config/ultron"); err != nil || len(b.Sets) == 0 || b.DumpDir != "/Users/alice/.config/ultron/backup/dumps" {
		t.Fatalf("deploy/config.example.json backup: %d sets, dump_dir %q, %v", len(b.Sets), b.DumpDir, err)
	}
	if x, err := u.IndexConfig(); err != nil || len(x.Roots) == 0 {
		t.Fatalf("deploy/config.example.json index: %d roots, %v", len(x.Roots), err)
	}
}

// An edit between loading the config and compiling the cache must not leave
// a cache of the old content that passes for the new file.
func TestCompileHookRaceKeepsNewConfig(t *testing.T) {
	home := t.TempDir()
	if err := SaveUser(home, demoUser()); err != nil {
		t.Fatal(err)
	}
	u, err := LoadUser(home)
	if err != nil {
		t.Fatal(err)
	}
	b := []byte(`{"version":1,"roots":["/Users/alice/code"],"host":{"name":"mac-1","kind":"mac"},"default_tier":"telemetry","tiers":{"demo-app":"off"}}`)
	if err := os.WriteFile(ConfigPath(home), b, 0o600); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(ConfigPath(home), past, past); err != nil {
		t.Fatal(err)
	}
	if err := CompileHook(home, u); err != nil {
		t.Fatal(err)
	}
	if h, err := LoadHook(home); err != nil || h.Policy.Tier("demo-app") != domain.TierOff {
		t.Errorf("cache of the old content won: %+v %v", h.Policy, err)
	}
	if HookCacheFresh(home) {
		t.Error("cache of the old content reported fresh")
	}
}

// Keys that differ only in case name one folder on a case-insensitive disk.
func TestUserValidateRejectsCaseFoldDuplicates(t *testing.T) {
	for name, mut := range map[string]func(*User){
		"tiers":   func(u *User) { u.Tiers["Demo-App"] = domain.TierOff },
		"aliases": func(u *User) { u.Aliases["OLD-demo-app"] = "secret-lab" },
	} {
		u := demoUser()
		mut(&u)
		if u.Validate() == nil {
			t.Errorf("%s: case-fold duplicate accepted", name)
		}
	}
}

// config.json and hook.cache decide what is captured, so a file someone else
// can write, or owns, is never trusted.
func TestLoadRefusesWritableOrForeignConfig(t *testing.T) {
	home := t.TempDir()
	if err := SaveUser(home, demoUser()); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []os.FileMode{0o620, 0o602} {
		if err := os.Chmod(ConfigPath(home), mode); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadHook(home); err == nil {
			t.Errorf("config mode %v: LoadHook accepted it", mode)
		}
		if _, err := LoadUser(home); err == nil {
			t.Errorf("config mode %v: LoadUser accepted it", mode)
		}
	}
	if err := os.Chmod(ConfigPath(home), 0o600); err != nil {
		t.Fatal(err)
	}
	// A writable cache is ignored: the config itself decides.
	off := []byte(`{"version":1,"roots":["/Users/alice/code"],"host":{"name":"mac-1","kind":"mac"},"default_tier":"telemetry","tiers":{"demo-app":"off"}}`)
	if err := os.WriteFile(ConfigPath(home), off, 0o600); err != nil {
		t.Fatal(err)
	}
	u, err := LoadUser(home)
	if err != nil {
		t.Fatal(err)
	}
	u.Tiers["demo-app"] = domain.TierFull // a forged cache that claims the current digest
	if err := CompileHook(home, u); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(HookCachePath(home), 0o622); err != nil {
		t.Fatal(err)
	}
	if h, err := LoadHook(home); err != nil || h.Policy.Tier("demo-app") != domain.TierOff {
		t.Errorf("writable cache trusted: %+v %v", h.Policy, err)
	}
	if os.Getuid() != 0 {
		if err := os.Remove(ConfigPath(home)); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("/etc/hosts", ConfigPath(home)); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadHook(home); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Errorf("symlinked config: %v", err)
		}
		if _, err := readPrivate("/etc/hosts"); err == nil || !strings.Contains(err.Error(), "owned") {
			t.Errorf("root-owned config: %v", err)
		}
	}
}
