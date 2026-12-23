package config

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const goodLane = `{"root": "/Users/alice/lane", "projects": {"demo-app": {
  "repo": "/Users/alice/www/demo-app", "tools": ["/Users/alice/node"], "path": ["/Users/alice/node/bin"],
  "author": {"name": "Alice", "email": "alice@example.com"}}}}`

func noRemotes(context.Context, string) ([]string, error) { return nil, nil }

func laneFile(t *testing.T, body string, mode os.FileMode) string {
	t.Helper()
	path := LanePath(t.TempDir())
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadLane(t *testing.T) {
	l, err := LoadLane(laneFile(t, goodLane, 0o600))
	if err != nil {
		t.Fatal(err)
	}
	var asked string
	p, err := l.Project(context.Background(), "demo-app", func(_ context.Context, repo string) ([]string, error) {
		asked = repo
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if l.Root != "/Users/alice/lane" || asked != "/Users/alice/www/demo-app" || p.Repo != asked || p.Ports != (LanePorts{4310, 10}) || p.Author.Name != "Alice" {
		t.Fatalf("root %q, asked %q, project %+v", l.Root, asked, p)
	}
}

func TestLaneResearch(t *testing.T) {
	l, err := LoadLane(laneFile(t, strings.Replace(goodLane, `"tools"`, `"research": ["src/content"], "tools"`, 1), 0o600))
	if err != nil {
		t.Fatal(err)
	}
	p, err := l.Project(context.Background(), "demo-app", noRemotes)
	if err != nil || len(p.Research) != 1 || p.Research[0] != "src/content" || p.Models.Research != "opus" {
		t.Errorf("%+v %v", p, err)
	}
}

func TestLoadLaneRefuses(t *testing.T) {
	edit := func(old, new string) string {
		if strings.Count(goodLane, old) != 1 {
			t.Fatalf("fixture: %q", old)
		}
		return strings.Replace(goodLane, old, new, 1)
	}
	for _, tc := range []struct {
		name, body string
		mode       os.FileMode
		want       string
	}{
		{"readable by the group", goodLane, 0o640, "mode -rw-r----- is too open, want 0600"},
		{"readable by others", goodLane, 0o604, "mode -rw----r-- is too open, want 0600"},
		{"unknown key", edit(`"root"`, `"rooot": "x", "root"`), 0o600, `unknown field "rooot"`},
		{"unknown key of a project", edit(`"tools"`, `"write": ["/"], "tools"`), 0o600, `unknown field "write"`},
		{"unknown key of the author", edit(`"email"`, `"mail"`), 0o600, `unknown field "mail"`},
		{"more after the object", goodLane + `{}`, 0o600, "trailing data after the object"},
		{"no root", edit(`"/Users/alice/lane"`, `""`), 0o600, `root: "" is not a clean absolute path`},
		{"relative repo", edit(`"/Users/alice/www/demo-app"`, `"www/demo-app"`), 0o600, `projects.demo-app.repo: "www/demo-app" is not a clean absolute path`},
		{"a tool with ..", edit(`["/Users/alice/node"]`, `["/Users/alice/node/../.ssh"]`), 0o600, `projects.demo-app.tools: "/Users/alice/node/../.ssh" is not`},
		{"a relative dirs entry", edit(`"tools"`, `"dirs": ["work"], "tools"`), 0o600, `projects.demo-app.dirs: "work" is not a clean absolute path`},
		{"research above the repository", edit(`"tools"`, `"research": ["../other"], "tools"`), 0o600, `projects.demo-app.research: "../other" is not a clean path below`},
		{"an absolute research path", edit(`"tools"`, `"research": ["/src"], "tools"`), 0o600, `projects.demo-app.research: "/src" is not a clean path below`},
		{"research of everything", edit(`"tools"`, `"research": ["."], "tools"`), 0o600, `projects.demo-app.research: "." is not a clean path below`},
		{"a flag for the researcher's model", edit(`"tools"`, `"models": {"research": "--x"}, "tools"`), 0o600, `projects.demo-app.models: "--x" is not a model name`},
		{"slug", edit(`"demo-app"`, `"../demo"`), 0o600, `projects: "../demo" is not a project slug`},
		{"author", edit(`"Alice"`, `"Al\nice"`), 0o600, "projects.demo-app.author:"},
		{"shared ports", edit(`{"demo-app"`, `{"zeta": {"repo": "/z", "ports": {"first": 4319, "count": 2}}, "demo-app"`), 0o600, "projects.zeta.ports: shared with demo-app"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadLane(laneFile(t, tc.body, tc.mode))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %v, want %q", err, tc.want)
			}
		})
	}
	t.Run("a symlink", func(t *testing.T) {
		link := filepath.Join(t.TempDir(), "lane.json")
		if err := os.Symlink(laneFile(t, goodLane, 0o600), link); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadLane(link); err == nil || !strings.Contains(err.Error(), "is a symlink") {
			t.Errorf("got %v", err)
		}
	})
	t.Run("no file", func(t *testing.T) {
		if _, err := LoadLane(LanePath(t.TempDir())); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("got %v", err)
		}
	})
}

func TestLaneProjectRefuses(t *testing.T) {
	l, err := LoadLane(laneFile(t, goodLane, 0o600))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, slug string
		remotes    func(context.Context, string) ([]string, error)
		want       string
	}{
		{"not listed", "other-app", noRemotes, `lane.json has no project "other-app"`},
		{"a remote", "demo-app", func(context.Context, string) ([]string, error) { return []string{"backup", "origin"}, nil },
			"projects.demo-app.repo: /Users/alice/www/demo-app has a remote (backup, origin)"},
		{"unreadable", "demo-app", func(context.Context, string) ([]string, error) { return nil, errors.New("no repository") },
			"projects.demo-app.repo: no repository"},
	} {
		p, err := l.Project(context.Background(), tc.slug, tc.remotes)
		if err == nil || !strings.Contains(err.Error(), tc.want) || p.Repo != "" {
			t.Errorf("%s: got %v and %+v, want %q", tc.name, err, p, tc.want)
		}
	}
}

func TestLaneExample(t *testing.T) {
	b, err := os.ReadFile("../../../deploy/lane.example.json")
	if err != nil {
		t.Fatal(err)
	}
	l, err := decodeLane(b)
	if err != nil {
		t.Fatal(err)
	}
	if p, err := l.Project(context.Background(), "demo-app", noRemotes); err != nil || p.Browser == "" || len(p.Path) != 1 {
		t.Fatalf("%+v, %v", p, err)
	}
	// The two examples go together: one's address needs the other's companies.
	cfg, err := os.ReadFile("../../../deploy/config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	l.home = t.TempDir()
	if err := os.WriteFile(ConfigPath(l.home), cfg, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Publish("demo-app"); err == nil || !strings.Contains(err.Error(), "the example's name") {
		t.Errorf("copied as it is, the example publishes: %v", err)
	}
	filled := strings.Replace(string(cfg), `["example-org"]`, `["other-org"]`, 1)
	if err := os.WriteFile(ConfigPath(l.home), []byte(filled), 0o600); err != nil {
		t.Fatal(err)
	}
	if v, err := l.Live("demo-app"); err != nil || v == nil {
		t.Fatalf("its live block: %+v, %v", v, err)
	}
}

// The lock of a lane is <project>.lock beside its folder. The project of such
// a name is refused, and no other one.
func TestALaneHasNoDotInItsName(t *testing.T) {
	const file = `{"root":"/Users/alice/lane","projects":{"other":{"repo":"/Users/alice/other","ports":{"first":4400,"count":10}},"NAME":{"repo":"/Users/alice/demo-app"}}}`
	for name, ok := range map[string]bool{"demo-app": true, "demo-app.lock": false, "demo.app": false} {
		l, err := decodeLane([]byte(strings.Replace(file, "NAME", name, 1)))
		if err != nil || l.Takes("other") != nil {
			t.Fatalf("%s: %v, the other one: %v", name, err, l.Takes("other"))
		}
		_, perr := l.Project(t.Context(), name, noRemotes)
		if terr := l.Takes(name); (terr == nil) != ok || (perr == nil) != ok || !ok && (!strings.Contains(terr.Error(), "a dot") || !strings.Contains(perr.Error(), "a dot")) {
			t.Errorf("%s: %v, %v", name, terr, perr)
		}
		if l.Has(name) != ok || slices.Contains(l.Slugs(), name) != ok || slices.Contains(l.Refused(), name) == ok || l.Repo(name) != "/Users/alice/demo-app" {
			t.Errorf("%s: slugs %v, refused %v, repo %q", name, l.Slugs(), l.Refused(), l.Repo(name))
		}
	}
}
