package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// Gate is the gate block of config.json: the commands `ultron gate` may
// run, by project and check name, and the lock file every gate on this
// machine takes (the one a wrapper takes with lockf). Work is the folder
// the gate makes its checkouts in, one per project and check: a stable
// path, so a build cache keyed on the source folder still hits.
type Gate struct {
	Lock     string                          `json:"lock,omitempty"`
	Work     string                          `json:"work,omitempty"`
	LockWait string                          `json:"lock_wait,omitempty"`
	Checks   map[string]map[string]GateCheck `json:"checks"`
	Repos    map[string]GateRepo             `json:"repos,omitempty"`

	Wait time.Duration `json:"-"`
}

// GateRepo is where a project's work lands: the top of its main work tree,
// the branch (default "main") and the URL that branch is read from. With no
// remote the branch is read from path itself. No flag overrides it: what an
// agent passes cannot pick the branch its own work is measured against.
type GateRepo struct {
	Path   string `json:"path"`
	Main   string `json:"main,omitempty"`
	Remote string `json:"remote,omitempty"`
}

// GateCheck is one command: an argv list, never a shell line.
type GateCheck struct {
	Argv    []string          `json:"argv"`
	Env     map[string]string `json:"env,omitempty"`
	Timeout string            `json:"timeout,omitempty"`

	Limit time.Duration `json:"-"`
}

// Digest is the sha256 of the check as config.json spells it: what a gate
// row keeps so a green can be traced to the command and env that made it.
func (c GateCheck) Digest() string {
	b, _ := json.Marshal(c) // strings and a string map: cannot fail
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

const (
	DefaultGateTimeout  = time.Hour
	DefaultGateLockWait = 45 * time.Minute
	gateTimeoutMax      = 6 * time.Hour
)

var (
	branchRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,199}$`)
	remoteRE = regexp.MustCompile(`^(/|https://|ssh://|[A-Za-z0-9_][A-Za-z0-9._-]*@[A-Za-z0-9][A-Za-z0-9.-]*:)[!-~]+$`)
)

var envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// GateLockPath is the default lock file.
func GateLockPath(home string) string { return filepath.Join(home, "gate.lock") }

// GateConfig decodes and validates the gate block, filling defaults.
func (u User) GateConfig(home string) (Gate, error) {
	if len(u.Gate) == 0 {
		return Gate{}, errors.New("config.json has no gate block (see deploy/config.example.json)")
	}
	var g Gate
	dec := json.NewDecoder(bytes.NewReader(u.Gate))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&g); err != nil {
		return g, fmt.Errorf("gate: %w", err)
	}
	g.Lock = or(g.Lock, GateLockPath(home))
	if !filepath.IsAbs(g.Lock) {
		return g, fmt.Errorf("gate.lock: %q is not an absolute path", g.Lock)
	}
	if g.Work == "" {
		cache, err := os.UserCacheDir()
		if err != nil {
			return g, fmt.Errorf("gate.work: no default: %w", err)
		}
		g.Work = filepath.Join(cache, "ultron", "gate")
	}
	if !filepath.IsAbs(g.Work) {
		return g, fmt.Errorf("gate.work: %q is not an absolute path", g.Work)
	}
	var err error
	if g.Wait, err = gateDuration(g.LockWait, DefaultGateLockWait); err != nil {
		return g, fmt.Errorf("gate.lock_wait: %w", err)
	}
	for project, checks := range g.Checks {
		if !domain.IsItemProject(project) {
			return g, fmt.Errorf("gate.checks: %q is not a project slug", project)
		}
		for name, c := range checks {
			at := "gate.checks." + project + "." + name
			switch {
			case !domain.IsCheckName(name):
				return g, fmt.Errorf("%s: not a check name", at)
			case len(c.Argv) == 0 || !filepath.IsAbs(c.Argv[0]):
				return g, fmt.Errorf("%s.argv: want a list whose first entry is an absolute path", at)
			}
			for k := range c.Env {
				// The check's home is always a scratch folder.
				if !envNameRE.MatchString(k) || k == "ULTRON_HOME" {
					return g, fmt.Errorf("%s.env: %q cannot be set", at, k)
				}
			}
			if c.Limit, err = gateDuration(c.Timeout, DefaultGateTimeout); err != nil {
				return g, fmt.Errorf("%s.timeout: %w", at, err)
			}
			checks[name] = c
		}
	}
	for project, r := range g.Repos {
		at := "gate.repos." + project
		r.Main = or(r.Main, "main")
		switch {
		case !domain.IsItemProject(project):
			return g, fmt.Errorf("gate.repos: %q is not a project slug", project)
		case !filepath.IsAbs(r.Path):
			return g, fmt.Errorf("%s.path: %q is not an absolute path", at, r.Path)
		case !branchRE.MatchString(r.Main) || strings.Contains(r.Main, ".."):
			return g, fmt.Errorf("%s.main: %q is not a branch name", at, r.Main)
		case r.Remote != "" && !remoteRE.MatchString(r.Remote):
			return g, fmt.Errorf("%s.remote: want an https:// or ssh:// URL, user@host:path or an absolute path", at)
		}
		if u, err := url.Parse(r.Remote); err == nil && u.User != nil {
			if _, has := u.User.Password(); has {
				return g, fmt.Errorf("%s.remote: a password does not belong in config.json: use git's credential helper", at)
			}
		}
		g.Repos[project] = r
	}
	return g, nil
}

// Repo is project's repository, or an error saying what to configure.
func (g Gate) Repo(project string) (GateRepo, error) {
	r, ok := g.Repos[project]
	if !ok {
		return r, fmt.Errorf("config.json's gate.repos has no entry for project %s (path, main, remote)", project)
	}
	return r, nil
}

func gateDuration(s string, def time.Duration) (time.Duration, error) {
	if s == "" {
		return def, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 || d > gateTimeoutMax {
		return 0, fmt.Errorf("%q: want a duration up to %s, like 45m", s, gateTimeoutMax)
	}
	return d, nil
}
