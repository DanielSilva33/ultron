package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	neturl "net/url"
	"path/filepath"
	"strings"
)

// BackupSet is one restic snapshot stream, tagged with its name.
type BackupSet struct {
	Name    string   `json:"name"`
	Paths   []string `json:"paths"`   // absolute; a glob is expanded at run time
	Exclude []string `json:"exclude"` // restic --exclude patterns
}

// Backup is the backup block of config.json. Credentials never live here:
// they are read from the Keychain at run time.
type Backup struct {
	Repository           string      `json:"repository"`
	RestUser             string      `json:"rest_user,omitempty"`
	KeychainService      string      `json:"keychain_service,omitempty"`
	DumpDir              string      `json:"dump_dir,omitempty"`
	KeepDumps            int         `json:"keep_dumps,omitempty"`
	CacheDir             string      `json:"cache_dir,omitempty"`
	DatabaseURL          string      `json:"database_url,omitempty"`
	DatabasePasswordFile string      `json:"database_password_file,omitempty"`
	Sets                 []BackupSet `json:"sets"`
}

const (
	DefaultKeychainService = "ultron-backup"
	DefaultKeepDumps       = 7
	// DumpSet is the tag of the pg_dump snapshots; no configured set may use it.
	DumpSet = "db"
)

// BackupConfig decodes and validates the backup block, filling defaults.
func (u User) BackupConfig(home string) (Backup, error) {
	if len(u.Backup) == 0 {
		return Backup{}, errors.New("config.json has no backup block (see deploy/config.example.json)")
	}
	var b Backup
	dec := json.NewDecoder(bytes.NewReader(u.Backup))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&b); err != nil {
		return b, fmt.Errorf("backup: %w", err)
	}
	b.KeychainService = or(b.KeychainService, DefaultKeychainService)
	// Snapshots carry the host and the set, not the home.
	var shared error
	if b.KeychainService == DefaultKeychainService && !IsDefaultHome(home) {
		shared = fmt.Errorf("backup.keychain_service: %q opens the default Ultron home's repository, and snapshots do not say whose they are: give %s a repository and a keychain_service of its own", DefaultKeychainService, home)
	}
	place, err := u.Place()
	if err != nil {
		return b, err
	}
	b.DatabaseURL = or(b.DatabaseURL, place.PostgresURL("ultron"))
	b.DatabasePasswordFile = or(b.DatabasePasswordFile, PGPasswordPath(home))
	if b.KeepDumps == 0 {
		b.KeepDumps = DefaultKeepDumps
	}
	if b.CacheDir == "" {
		b.CacheDir = filepath.Join(home, "backup", "restic-cache")
	}
	if b.DumpDir == "" {
		b.DumpDir = filepath.Join(home, "backup", "dumps")
	}
	return b, errors.Join(b.Validate(), shared)
}

// Validate rejects anything that could leak a secret into the repository or
// make the exclude rules unpredictable.
func (b Backup) Validate() error {
	var errs []error
	if !validRepository(b.Repository) {
		errs = append(errs, fmt.Errorf("backup.repository: %q, want rest:http(s)://host:port/path/ with no credentials, or an absolute path", b.Repository))
	}
	if b.RestUser != "" && !hostName(b.RestUser) {
		errs = append(errs, fmt.Errorf("backup.rest_user: %q, want 1-64 of [A-Za-z0-9._-]", b.RestUser))
	}
	if strings.HasPrefix(b.Repository, "rest:") && b.RestUser == "" {
		errs = append(errs, errors.New("backup.rest_user: required for a rest: repository"))
	}
	if !hostName(b.KeychainService) {
		errs = append(errs, fmt.Errorf("backup.keychain_service: %q", b.KeychainService))
	}
	for field, p := range map[string]string{"dump_dir": b.DumpDir, "cache_dir": b.CacheDir, "database_password_file": b.DatabasePasswordFile} {
		if !absClean(p) {
			errs = append(errs, fmt.Errorf("backup.%s: %q is not a clean absolute path", field, p))
		}
	}
	if b.KeepDumps < 1 || b.KeepDumps > 168 {
		errs = append(errs, fmt.Errorf("backup.keep_dumps: %d, want 1-168", b.KeepDumps))
	}
	if u, err := neturl.Parse(b.DatabaseURL); err != nil || u.Scheme != "postgres" && u.Scheme != "postgresql" || u.User == nil || hasPassword(u) || queryPassword(u) {
		errs = append(errs, errors.New("backup.database_url: want postgres://user@host:port/db with no password"))
	}
	seen := map[string]bool{DumpSet: true}
	if len(b.Sets) == 0 {
		errs = append(errs, errors.New("backup.sets: at least one set is required"))
	}
	for i, s := range b.Sets {
		if !setName(s.Name) || seen[s.Name] {
			errs = append(errs, fmt.Errorf("backup.sets[%d].name: %q, want a unique 1-32 of [a-z0-9-], not %q", i, s.Name, DumpSet))
		}
		seen[s.Name] = true
		if len(s.Paths) == 0 {
			errs = append(errs, fmt.Errorf("backup.sets[%d].paths: at least one path is required", i))
		}
		for _, p := range s.Paths {
			if !absClean(p) {
				errs = append(errs, fmt.Errorf("backup.sets[%d].paths: %q is not a clean absolute path", i, p))
			} else if IsEnvFile(filepath.Base(p)) {
				errs = append(errs, fmt.Errorf("backup.sets[%d].paths: %q is an env file; they are never backed up", i, p))
			}
		}
		for _, x := range s.Exclude {
			if !cacheSafe(x, 512) || strings.HasPrefix(x, "!") {
				errs = append(errs, fmt.Errorf("backup.sets[%d].exclude: %q, want a restic pattern with no negation", i, x))
			}
		}
	}
	return errors.Join(errs...)
}

// IsEnvFile is the name rule behind the excludes every set carries
// (.env*, *.env, any case).
func IsEnvFile(name string) bool {
	n := strings.ToLower(name)
	return strings.HasPrefix(n, ".env") || strings.HasSuffix(n, ".env")
}

func validRepository(r string) bool {
	if absClean(r) {
		return true
	}
	rest, ok := strings.CutPrefix(r, "rest:")
	if !ok {
		return false
	}
	u, err := neturl.Parse(rest)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && u.User == nil &&
		u.RawQuery == "" && u.Fragment == "" && cacheSafe(r, 512)
}

func hasPassword(u *neturl.URL) bool {
	_, ok := u.User.Password()
	return ok
}

// queryPassword catches ?password=, ?sslpassword= and ?passfile=, which would
// reach the pg_dump container's argv with the URL; an unparsable query counts.
func queryPassword(u *neturl.URL) bool {
	q, err := neturl.ParseQuery(u.RawQuery)
	if err != nil {
		return true
	}
	for k := range q {
		if k = strings.ToLower(k); strings.Contains(k, "password") || k == "passfile" {
			return true
		}
	}
	return false
}

// absClean also refuses ':', the separator of a docker -v mount.
func absClean(p string) bool {
	return cacheSafe(p, 4096) && filepath.IsAbs(p) && filepath.Clean(p) == p && !strings.Contains(p, ":")
}

func setName(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return true
}
