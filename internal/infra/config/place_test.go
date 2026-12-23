package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
)

func TestPlace(t *testing.T) {
	for _, raw := range []string{"", "{}"} {
		p, err := User{Brain: json.RawMessage(raw)}.Place()
		if err != nil || p != DefaultPlace || p.Slug() != "ultron" || p.URL() != "http://127.0.0.1:7730" ||
			p.PostgresURL("ultron_ro") != "postgres://ultron_ro@127.0.0.1:5440/ultron?sslmode=disable" {
			t.Errorf("%q: %+v, %v", raw, p, err)
		}
	}
	p, err := User{Brain: json.RawMessage(`{"project":"trial","subnet":"10.221.0.16/28","port":7830,"postgres_port":5540}`)}.Place()
	if err != nil || p.Containers != "trial" || p.Volume != "trial-pgdata" || p.Slug() != "ultron-trial" {
		t.Errorf("%+v, %v", p, err)
	}
	for raw, want := range map[string]string{
		`{"prot":7830}`:            `unknown field "prot"`,
		`{"project":"Trial_1"}`:    "brain.project",
		`{"port":80}`:              "brain.port: 80",
		`{"port":5440}`:            "is the brain's own port",
		`{"subnet":"8.8.8.0/28"}`:  "brain.subnet",
		`{"subnet":"10.0.0.1/28"}`: "brain.subnet",
		`{"project":"trial","port":7830,"postgres_port":5540}`:                                                       "brain.subnet: 10.221.0.0/28 is the first Ultron's",
		`{"project":"trial","subnet":"10.221.0.16/28","postgres_port":5540}`:                                         "brain.port: 7730 is the first Ultron's",
		`{"project":"trial","subnet":"10.221.0.16/28","port":7830}`:                                                  "brain.postgres_port: 5440 is the first Ultron's",
		`{"project":"trial","subnet":"10.221.0.16/28","port":7830,"postgres_port":5540,"volume":"ultron-pgdata"}`:    "brain.volume: ultron-pgdata is the first Ultron's",
		`{"project":"trial","subnet":"10.221.0.16/28","port":7830,"postgres_port":5540,"container_prefix":"ultron"}`: "brain.container_prefix: ultron is the first Ultron's",
	} {
		if _, err := (User{Brain: json.RawMessage(raw)}).Place(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: want %q, got %v", raw, want, err)
		}
	}
	// The backup dumps the database of its own home.
	u := User{Brain: json.RawMessage(`{"postgres_port":5540}`), Backup: json.RawMessage(`{"repository":"/r","keychain_service":"trial-backup","sets":[{"name":"notes","paths":["/n"]}]}`)}
	if b, err := u.BackupConfig(t.TempDir()); err != nil || !strings.Contains(b.DatabaseURL, ":5540/") {
		t.Errorf("%q, %v", b.DatabaseURL, err)
	}
}

// Only the brain block counts, so that an older or broken rest of the file
// does not move the brain.
func TestLoadPlaceReadsOnlyItsBlock(t *testing.T) {
	home := t.TempDir()
	if p, err := LoadPlace(home); err != nil || p != DefaultPlace {
		t.Fatalf("no file: %+v, %v", p, err)
	}
	if err := os.WriteFile(ConfigPath(home), []byte(`{"version": 9, "no_such_key": 1, "brain": {"port": 7830}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if p, err := LoadPlace(home); err != nil || p.Port != 7830 || p.Project != "ultron" {
		t.Errorf("%+v, %v", p, err)
	}
}

// Only the answer changes: a value written out by hand stays, and a default
// is not made one.
func TestSetVectorSearch(t *testing.T) {
	for block, want := range map[string]string{
		"":                       `{"vector_search":false}`,
		"null":                   `{"vector_search":false}`,
		`{"port":7830}`:          `{"port":7830,"vector_search":false}`,
		`{"vector_search":true}`: `{"vector_search":false}`,
		`{"harvest":"on"}`:       `{"vector_search":false,"harvest":"on"}`,
	} {
		home := t.TempDir()
		u := User{Version: 1, Roots: []string{"/Users/alice/code"}, Host: Host{Name: "mac-1", Kind: "mac"}, DefaultTier: "telemetry",
			Aliases: map[string]string{"old": "demo-app"}, Brain: json.RawMessage(block)}
		if err := SaveUser(home, u); err != nil {
			t.Fatal(err)
		}
		if err := SetVectorSearch(home, false); err != nil {
			t.Fatal(err)
		}
		got, err := LoadUser(home)
		var b bytes.Buffer
		if err := errors.Join(err, json.Compact(&b, got.Brain)); err != nil || b.String() != want || got.Aliases["old"] != "demo-app" {
			t.Errorf("%q: %s, aliases %v, %v", block, b.String(), got.Aliases, err)
		}
		if !HookCacheFresh(home) {
			t.Errorf("%q: the hook cache is stale", block)
		}
	}
	if err := SetVectorSearch(t.TempDir(), true); err == nil {
		t.Error("an answer with no config.json to keep it")
	}
}

func TestTheBrainsHarvestSwitch(t *testing.T) {
	for in, ok := range map[string]bool{`{}`: true, `{"harvest":"on"}`: true, `{"harvest":"off"}`: true, `{"harvest":"yes"}`: false, `{"harvest":true}`: false} {
		if _, err := decodePlace([]byte(in)); (err == nil) != ok || !ok && !strings.Contains(err.Error(), "harvest") {
			t.Errorf("%s: %v", in, err)
		}
	}
}
