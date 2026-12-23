package config

import (
	"os"
	"strings"
	"testing"
)

// companyHome is a home whose config.json names the companies with this.
func companyHome(t *testing.T, never string) string {
	t.Helper()
	home := t.TempDir()
	cfg := `{"version": 1, "roots": ["/code"], "host": {"name": "mac-1", "kind": "mac"}, "default_tier": "telemetry"` + never + `}`
	if err := os.WriteFile(ConfigPath(home), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}

const aCompany = `, "never_publish": ["other-org", "example-org"]`

// TestLaneResearchAndPublish: a project may have both, and a mistake in the
// address takes nothing from the rest of its entry.
func TestLaneResearchAndPublish(t *testing.T) {
	for address, ok := range map[string]bool{"https://github.com/alice/demo-app": true, "https://alice@github.com/alice/demo-app": false} {
		l, err := decodeLane([]byte(`{"root": "/lane", "projects": {"demo-app": {"repo": "/code/demo-app", "models": {"writer": "sonnet", "research": "haiku"},
			"research": ["src/content"], "publish": "` + address + `"}}}`))
		if err != nil {
			t.Fatal(err)
		}
		l.home = companyHome(t, aCompany)
		p := l.projects["demo-app"]
		if p.Models != (LaneModels{Writer: "sonnet", Reviewer: "opus", Research: "haiku"}) || len(p.Research) != 1 || p.Research[0] != "src/content" {
			t.Errorf("%s: %+v, %v", address, p.Models, p.Research)
		}
		if at, err := l.Publish("demo-app"); (err == nil) != ok || ok && at != address {
			t.Errorf("%s: %q, %v", address, at, err)
		}
	}
}

func TestLanePublish(t *testing.T) {
	home := companyHome(t, aCompany)
	// The file itself always loads: a stop and a halt need nothing of this.
	load := func(extra, slug string) (string, error) {
		t.Helper()
		l, err := decodeLane([]byte(`{"root": "/lane", "projects": {"demo-app": {"repo": "/code/demo-app"` + extra + `}}}`))
		if err != nil || !l.Has("demo-app") || l.Root != "/lane" {
			t.Fatalf("lane.json with %s: %v", extra, err)
		}
		l.home = home
		return l.Publish(slug)
	}
	for _, none := range []string{"", `, "publish": ""`, `, "publish": null`} {
		for _, slug := range []string{"demo-app", "other"} {
			if at, err := load(none, slug); err != nil || at != "" {
				t.Errorf("with no address (%s): %q, %v", none, at, err)
			}
		}
	}
	if _, err := load(`, "publish": {"token": "planted"}`, "demo-app"); err == nil || !strings.Contains(err.Error(), "publish: want a string") || strings.Contains(err.Error(), "planted") {
		t.Errorf("no string: %v", err)
	}
	for _, good := range []string{"https://github.com/alice/demo-app", "https://github.com/Alice/Demo-App.git"} {
		if at, err := load(`, "publish": "`+good+`"`, "demo-app"); err != nil || at != good {
			t.Errorf("%s: %q (%v)", good, at, err)
		}
	}
	for bad, want := range map[string]string{
		"http://github.com/alice/demo-app":                "want https://github.com/OWNER/REPO",
		"git@github.com:alice/demo-app":                   "want https://github.com/OWNER/REPO",
		"https://gitlab.com/alice/demo-app":               "want https://github.com/OWNER/REPO",
		"https://github.com.example.com/alice/demo-app":   "want https://github.com/OWNER/REPO",
		"https://github.com:444/alice/demo-app":           "want https://github.com/OWNER/REPO",
		"https://alice@github.com/alice/demo-app":         "want https://github.com/OWNER/REPO",
		"https://alice:planted@github.com/alice/demo-app": "want https://github.com/OWNER/REPO",
		"https://github.com/alice/demo-app?t=planted":     "want https://github.com/OWNER/REPO",
		"https://github.com/alice/../demo-app":            "want https://github.com/OWNER/REPO",
		"https://github.com/alice/demo-app/":              "want https://github.com/OWNER/REPO",
		"https://github.com/example-org/demo-app":         "is the company's organisation",
		"https://github.com/Example-ORG/demo-app.git":     "is the company's organisation",
		"https://github.com/alice/another":                "is not the project's own",
	} {
		if _, err := load(`, "publish": "`+bad+`"`, "demo-app"); err == nil || !strings.Contains(err.Error(), "projects.demo-app.publish: ") || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "planted") {
			t.Errorf("%s: %v, want %q", bad, err, want)
		}
	}
}

// TestPublishIsClosedWithoutTheCompanies: whoever has not said which owners
// are the company's publishes nothing, and is told the key.
func TestPublishIsClosedWithoutTheCompanies(t *testing.T) {
	const address = "https://github.com/alice/demo-app"
	publish := func(home, address string) (string, error) {
		t.Helper()
		b := `{"root": "/lane", "projects": {"demo-app": {"repo": "/code/demo-app", "publish": "` + address + `"}}}`
		if err := os.WriteFile(LanePath(home), []byte(b), 0o600); err != nil {
			t.Fatal(err)
		}
		l, err := LoadLane(LanePath(home))
		if err != nil {
			t.Fatal(err)
		}
		return l.Publish("demo-app")
	}
	const none, form = "never_publish names no company", "never_publish: want a list of GitHub owners"
	const copied = "never_publish still has the example's name"
	for never, want := range map[string]string{
		"":                                                           none,
		`, "never_publish": null`:                                    none,
		`, "never_publish": []`:                                      none,
		`, "never_publish": ""`:                                      form,
		`, "never_publish": "example-org"`:                           form,
		`, "never_publish": {"a": 1}`:                                form,
		`, "never_publish": [1]`:                                     form,
		`, "never_publish": [""]`:                                    form,
		`, "never_publish": ["other-org", ""]`:                       form,
		`, "never_publish": ["other-org", null]`:                     form,
		`, "never_publish": [" example-org"]`:                        form,
		`, "never_publish": ["example-org/"]`:                        form,
		`, "never_publish": ["example-org.git"]`:                     form,
		`, "never_publish": ["example-org/demo-app"]`:                form,
		`, "never_publish": ["https://github.com/example-org"]`:      form,
		`, "never_publish": ["git@github.com:example-org/demo-app"]`: form,
		`, "never_publish": ["example-org"], "misspelt": 1`:          "unknown field",
		`, "never_publish": ["example-org"]`:                         copied,
		`, "never_publish": ["Example-Org", "example-org"]`:          copied,
	} {
		if at, err := publish(companyHome(t, never), address); err == nil || at != "" || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "config.json") {
			t.Errorf("with %q: %q, %v, want %q", never, at, err, want)
		}
	}
	if at, err := publish(t.TempDir(), address); err == nil || at != "" || !strings.Contains(err.Error(), "config.json") {
		t.Errorf("with no config.json: %q, %v", at, err)
	}
	t.Chdir(companyHome(t, aCompany)) // one that lies in the working folder is not the home's
	if at, err := (Lane{projects: map[string]LaneProject{"demo-app": {Publish: []byte(`"` + address + `"`)}}}).Publish("demo-app"); err == nil || at != "" {
		t.Errorf("with no home: %q, %v", at, err)
	}
	if at, err := publish(companyHome(t, aCompany), address); err != nil || at != address {
		t.Errorf("with the companies named: %q, %v", at, err)
	}
	if at, err := publish(t.TempDir(), ""); err != nil || at != "" {
		t.Errorf("a project that publishes nothing needs no key: %q, %v", at, err)
	}
	// The hook reads the same file: a mistake in this key ends no capture.
	if _, err := LoadUser(companyHome(t, `, "never_publish": "example-org"`)); err != nil {
		t.Errorf("a bad list stops all of config.json: %v", err)
	}
}
