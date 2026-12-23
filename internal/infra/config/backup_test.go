package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func backupUser(t *testing.T, b map[string]any) User {
	t.Helper()
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	return User{Backup: raw}
}

func validBackup() map[string]any {
	return map[string]any{
		"repository": "rest:http://backup-host:8000/mac-1/",
		"rest_user":  "mac-1",
		"sets":       []map[string]any{{"name": "vault", "paths": []string{"/Users/alice/notes"}, "exclude": []string{".trash"}}},
	}
}

func TestBackupConfigDefaults(t *testing.T) {
	t.Setenv("HOME", "/Users/alice")
	b, err := backupUser(t, validBackup()).BackupConfig("/Users/alice/.config/ultron")
	if err != nil {
		t.Fatal(err)
	}
	if b.KeepDumps != DefaultKeepDumps || b.KeychainService != DefaultKeychainService || b.DatabaseURL != "postgres://ultron@127.0.0.1:5440/ultron?sslmode=disable" ||
		b.DatabasePasswordFile != "/Users/alice/.config/ultron/pg_password" || b.CacheDir != "/Users/alice/.config/ultron/backup/restic-cache" ||
		b.DumpDir != "/Users/alice/.config/ultron/backup/dumps" {
		t.Fatalf("defaults: %+v", b)
	}
	set := validBackup()
	set["dump_dir"], set["keychain_service"] = "/Volumes/x/dumps", "h-backup"
	if b, err := backupUser(t, set).BackupConfig("/h"); err != nil || b.DumpDir != "/Volumes/x/dumps" {
		t.Fatalf("a set dump_dir: %q, %v", b.DumpDir, err)
	}
}

func TestBackupConfigRejects(t *testing.T) {
	for name, c := range map[string]struct {
		key  string
		val  any
		want string
	}{
		"credentials in the repository": {"repository", "rest:http://mac-1:pw@backup-host:8000/mac-1/", "backup.repository"},
		"sftp repository":               {"repository", "sftp:backup-host:/srv/restic", "backup.repository"},
		"relative local repository":     {"repository", "restic-repo", "backup.repository"},
		"rest without a user":           {"rest_user", "", "rest_user: required"},
		"password in the database url":  {"database_url", "postgres://ultron:pw@127.0.0.1:5440/ultron", "backup.database_url"},
		"password query param":          {"database_url", "postgres://ultron@127.0.0.1:5440/ultron?sslmode=disable&password=pw", "backup.database_url"},
		"Password query param":          {"database_url", "postgres://ultron@127.0.0.1:5440/ultron?Password=pw", "backup.database_url"},
		"sslpassword query param":       {"database_url", "postgres://ultron@127.0.0.1:5440/ultron?sslpassword=pw", "backup.database_url"},
		"passfile query param":          {"database_url", "postgres://ultron@127.0.0.1:5440/ultron?passfile=/tmp/pgpass", "backup.database_url"},
		"bad query":                     {"database_url", "postgres://ultron@127.0.0.1:5440/ultron?password=%zz", "backup.database_url"},
		"relative dump dir":             {"dump_dir", "dumps", "backup.dump_dir"},
		"colon in the dump dir":         {"dump_dir", "/Users/alice/a:b", "backup.dump_dir"},
		"keep too many":                 {"keep_dumps", 500, "keep_dumps"},
		"unknown key":                   {"retention", "7d", "unknown field"},
		"an env file as a path":         {"sets", []map[string]any{{"name": "x", "paths": []string{"/Users/alice/code/app/.env.local"}}}, "env file"},
		"a *.env file as a path":        {"sets", []map[string]any{{"name": "x", "paths": []string{"/Users/alice/qa/env/app.qa.ENV"}}}, "env file"},
		"a negated exclude":             {"sets", []map[string]any{{"name": "x", "paths": []string{"/Users/alice/code"}, "exclude": []string{"!.env"}}}, "no negation"},
		"the reserved dump set":         {"sets", []map[string]any{{"name": DumpSet, "paths": []string{"/Users/alice/code"}}}, "sets[0].name"},
		"a duplicate set":               {"sets", []map[string]any{{"name": "x", "paths": []string{"/a"}}, {"name": "x", "paths": []string{"/b"}}}, "sets[1].name"},
		"a relative path":               {"sets", []map[string]any{{"name": "x", "paths": []string{"code/../x"}}}, "clean absolute"},
		"no sets":                       {"sets", []map[string]any{}, "at least one set"},
	} {
		b := validBackup()
		b[c.key] = c.val
		_, err := backupUser(t, b).BackupConfig("/Users/alice/.config/ultron")
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
	}
	if _, err := (User{}).BackupConfig("/h"); err == nil {
		t.Error("no backup block must be an error")
	}
}

func TestIsEnvFile(t *testing.T) {
	for n, want := range map[string]bool{".env": true, ".env.local": true, ".envrc": true, ".env.example": true, ".ENV": true, ".Env.Local": true, "a.env": true, "demo.qa.ENV": true,
		"env": false, "a.envrc": false, "environment": false, "x": false} {
		if IsEnvFile(n) != want {
			t.Errorf("IsEnvFile(%q) != %v", n, want)
		}
	}
}

// A copied backup block reaches the first home's repository under the same
// host and tag: its stopped backup looks fresh, and a drill takes any dump.
func TestBackupOfASecondHomeHasItsOwnKeychainItem(t *testing.T) {
	t.Setenv("HOME", "/Users/alice")
	const second = "/Users/alice/second"
	named := validBackup()
	named["keychain_service"] = DefaultKeychainService
	for _, b := range []map[string]any{validBackup(), named} {
		if _, err := backupUser(t, b).BackupConfig(second); err == nil || !strings.Contains(err.Error(), "backup.keychain_service") || !strings.Contains(err.Error(), "repository") {
			t.Errorf("the default home's service: %v", err)
		}
	}
	named["keychain_service"] = "ultron-trial-backup"
	if b, err := backupUser(t, named).BackupConfig(second); err != nil || b.KeychainService != "ultron-trial-backup" {
		t.Errorf("its own: %v", err)
	}
}
