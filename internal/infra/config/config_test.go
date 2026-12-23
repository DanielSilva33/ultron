package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLoadBrainAllowlists(t *testing.T) {
	env := map[string]string{
		"ULTRON_DATABASE_URL": "postgres://ultron@ultron-pg/ultron",
		"ULTRON_LISTEN":       "0.0.0.0:7730",
		"ULTRON_EXTRA_HOSTS":  "mac.tail.ts.net",
	}
	b, err := LoadBrain(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(b.AllowedHosts, "127.0.0.1:7730") || slices.Contains(b.AllowedHosts, "0.0.0.0:7730") {
		t.Errorf("hosts = %v", b.AllowedHosts)
	}
	if !slices.Contains(b.AllowedOrigins, "http://localhost:7730") {
		t.Errorf("origins = %v", b.AllowedOrigins)
	}
	if _, err := LoadBrain(func(string) string { return "" }); err == nil {
		t.Error("missing database url accepted")
	}
}

func TestSecretFilesAre0600(t *testing.T) {
	p := filepath.Join(t.TempDir(), "d", "secret")
	if err := WriteSecret(p, []byte("s3cr3t\n")); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(p)
	dst, _ := os.Stat(filepath.Dir(p))
	if st.Mode().Perm() != 0o600 || dst.Mode().Perm() != 0o700 {
		t.Fatalf("modes file=%v dir=%v", st.Mode().Perm(), dst.Mode().Perm())
	}
	if v, err := ReadSecret(p); err != nil || v != "s3cr3t" {
		t.Fatalf("ReadSecret = %q, %v", v, err)
	}
	_ = os.Chmod(p, 0o644)
	if _, err := ReadSecret(p); err == nil {
		t.Fatal("ReadSecret accepted a 0644 file")
	}
}

// Without a usable home there is no safe place for secrets or the spool.
func TestHomeFailsClosed(t *testing.T) {
	for name, env := range map[string][2]string{
		"no HOME":              {"", ""},
		"relative ULTRON_HOME": {"rel/ultron", "/Users/x"},
	} {
		t.Setenv("ULTRON_HOME", env[0])
		t.Setenv("HOME", env[1])
		if h, err := Home(); err == nil {
			t.Errorf("%s: Home() = %q, want an error", name, h)
		}
	}
	t.Setenv("ULTRON_HOME", "")
	t.Setenv("HOME", "/Users/x")
	if h, err := Home(); err != nil || h != "/Users/x/.config/ultron" {
		t.Errorf("control: Home() = %q, %v", h, err)
	}
}

// A symlink planted where the temp file goes must not redirect the write.
func TestWriteSecretDoesNotFollowSymlink(t *testing.T) {
	dir, other := t.TempDir(), t.TempDir()
	victim := filepath.Join(other, "victim")
	if err := os.WriteFile(victim, []byte("orig"), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "secret")
	if err := os.Symlink(victim, path+".tmp"); err != nil {
		t.Fatal(err)
	}
	if err := WriteSecret(path, []byte("new")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "orig" {
		t.Errorf("victim rewritten: %q", b)
	}
	if st, err := os.Lstat(victim); err != nil || st.Mode().Perm() != 0o644 {
		t.Errorf("victim mode changed: %v %v", st.Mode(), err)
	}
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0o600 {
		t.Fatalf("secret: %v %v", st.Mode(), err)
	}
	if b, _ := os.ReadFile(path); string(b) != "new" {
		t.Errorf("secret = %q", b)
	}
}

func TestLoadBrainReapAfter(t *testing.T) {
	load := func(v string) (Brain, error) {
		env := map[string]string{"ULTRON_DATABASE_URL": "postgres://ultron@ultron-pg/ultron", "ULTRON_REAP_AFTER": v}
		return LoadBrain(func(k string) string { return env[k] })
	}
	if b, err := load(""); err != nil || b.ReapAfter != 10*time.Minute {
		t.Errorf("default: %v %v", b.ReapAfter, err)
	}
	if b, err := load("25m"); err != nil || b.ReapAfter != 25*time.Minute {
		t.Errorf("set: %v %v", b.ReapAfter, err)
	}
	for _, v := range []string{"ten", "30s", "-5m"} {
		if _, err := load(v); err == nil {
			t.Errorf("%q accepted", v)
		}
	}
}

func TestLoadBrainCtxNoticeTokens(t *testing.T) {
	load := func(v string) (Brain, error) {
		env := map[string]string{"ULTRON_DATABASE_URL": "postgres://ultron@ultron-pg/ultron", "ULTRON_CTX_NOTICE_TOKENS": v}
		return LoadBrain(func(k string) string { return env[k] })
	}
	for v, want := range map[string]int64{"": 120_000, "150000": 150_000, "0": 0, "10000000": 10_000_000} {
		if b, err := load(v); err != nil || b.CtxNoticeTokens != want {
			t.Errorf("%q: %d %v", v, b.CtxNoticeTokens, err)
		}
	}
	for _, v := range []string{"120k", "-1", "999", "10000001", "9223372036854775807"} {
		if _, err := load(v); err == nil {
			t.Errorf("%q accepted", v)
		}
	}
}

func TestLoadBrainReapOpenToolAfter(t *testing.T) {
	load := func(after, open string) (Brain, error) {
		env := map[string]string{"ULTRON_DATABASE_URL": "postgres://ultron@ultron-pg/ultron",
			"ULTRON_REAP_AFTER": after, "ULTRON_REAP_OPEN_TOOL_AFTER": open}
		return LoadBrain(func(k string) string { return env[k] })
	}
	if b, err := load("", ""); err != nil || b.ReapOpenToolAfter != 60*time.Minute {
		t.Errorf("default: %v %v", b.ReapOpenToolAfter, err)
	}
	if b, err := load("90m", ""); err != nil || b.ReapOpenToolAfter != 90*time.Minute {
		t.Errorf("default below ULTRON_REAP_AFTER: %v %v", b.ReapOpenToolAfter, err)
	}
	if b, err := load("", "2h"); err != nil || b.ReapOpenToolAfter != 2*time.Hour {
		t.Errorf("set: %v %v", b.ReapOpenToolAfter, err)
	}
	for _, v := range []string{"long", "5m", "-1h"} {
		if _, err := load("", v); err == nil {
			t.Errorf("%q accepted", v)
		}
	}
}

func TestLoadBrainSearchLogDays(t *testing.T) {
	for v, want := range map[string]int{"": 180, "30": 30, "0": 0, "730": 730, "731": -1, "-1": -1, "6m": -1} {
		env := map[string]string{"ULTRON_DATABASE_URL": "postgres://ultron@ultron-pg/ultron", "ULTRON_SEARCH_LOG_DAYS": v}
		b, err := LoadBrain(func(k string) string { return env[k] })
		if want < 0 {
			if err == nil {
				t.Errorf("%q accepted as %d days", v, b.SearchLogDays)
			}
		} else if err != nil || b.SearchLogDays != want {
			t.Errorf("%q: %d days (%v), want %d", v, b.SearchLogDays, err, want)
		}
	}
}

func TestLoadBrainHarvest(t *testing.T) {
	for v, want := range map[string]string{"": "off", "off": "off", "on": "on", "true": "", "ON": "", "0": ""} {
		env := map[string]string{"ULTRON_DATABASE_URL": "postgres://ultron@ultron-pg/ultron", "ULTRON_HARVEST": v}
		b, err := LoadBrain(func(k string) string { return env[k] })
		if (err != nil) != (want == "") || b.Harvest != (want == "on") {
			t.Errorf("%q: harvest %v, %v, want %q", v, b.Harvest, err, want)
		}
	}
}

func TestLoadBrainItemLease(t *testing.T) {
	load := func(lease, hold string) (Brain, error) {
		env := map[string]string{"ULTRON_DATABASE_URL": "postgres://ultron@ultron-pg/ultron", "ULTRON_ITEM_LEASE": lease, "ULTRON_ITEM_HOLD_7D": hold}
		return LoadBrain(func(k string) string { return env[k] })
	}
	for _, c := range []struct {
		lease, hold string
		want        time.Duration
		pct         float64
	}{{"", "", 45 * time.Minute, 55}, {"0", "0", 0, 0}, {"1m", "100", time.Minute, 100}, {"168h", "70.5", 168 * time.Hour, 70.5}} {
		if b, err := load(c.lease, c.hold); err != nil || b.ItemLease != c.want || b.ItemHold7d != c.pct {
			t.Errorf("%q, %q: %v, %v, %v; want %v, %v", c.lease, c.hold, b.ItemLease, b.ItemHold7d, err, c.want, c.pct)
		}
	}
	for _, bad := range []string{"59s", "-1m", "169h", "soon"} {
		if _, err := load(bad, ""); err == nil || !strings.Contains(err.Error(), "ULTRON_ITEM_LEASE") {
			t.Errorf("lease %q: %v", bad, err)
		}
	}
	for _, bad := range []string{"-1", "101", "NaN", "x"} {
		if _, err := load("", bad); err == nil || !strings.Contains(err.Error(), "ULTRON_ITEM_HOLD_7D") {
			t.Errorf("hold %q: %v", bad, err)
		}
	}
}
