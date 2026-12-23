package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// ULT-AUD1a: a search is logged only for a project at the standard tier or
// above, never from or for one that is off, ignored or denied.
func TestSearchLogFollowsTheTierAndTheDenylist(t *testing.T) {
	base := t.TempDir()
	dir := func(names ...string) string {
		p := filepath.Join(append([]string{base}, names...)...)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	app, off, tele, ignored, denied := dir("DemoApp"), dir("demo-off"), dir("demo-tele"), dir("demo-ignored"), dir("Acme api")
	nested := dir("DemoApp", "vendor", "acme")
	offInside, ignoredInside := dir("DemoApp", ".worktrees", "demo-off", "cmd"), dir("DemoApp", "pkg", "closed")
	for _, d := range []string{ignored, ignoredInside} {
		if err := os.WriteFile(filepath.Join(d, edge.IgnoreFile), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	linked := filepath.Join(app, "shop") // its name says nothing, its target is denied
	if err := os.Symlink(denied, linked); err != nil {
		t.Fatal(err)
	}
	user := func(deny string, def domain.Tier) string {
		home := t.TempDir()
		writeTokens(t, home)
		u := config.User{Version: 1, Roots: []string{base}, Host: config.Host{Name: "mac-1", Kind: "mac"}, DefaultTier: def,
			Tiers: map[string]domain.Tier{"demo-off": domain.TierOff, "demo-tele": domain.TierTelemetry}, Index: json.RawMessage(`{"roots":[],"deny":` + deny + `}`)}
		if deny == "" {
			u.Index = json.RawMessage(`{"roots":[]}`)
		}
		b, _ := json.Marshal(u)
		if err := os.WriteFile(filepath.Join(home, "config.json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
		return home
	}
	std := user(`["acme"]`, domain.TierStandard)
	broken := t.TempDir()
	writeTokens(t, broken)

	var log, session string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log, session = r.Header.Get(api.SearchLogHeader), r.Header.Get(api.SessionHeader)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "s-1")
	for name, c := range map[string]struct {
		home, cwd, project string // project "-": taken from cwd
		off                string
		want               bool
	}{
		"standard, by cwd":                        {std, app, "-", "", true},
		"standard, by name":                       {std, "/nowhere", "demoapp", "", true},
		"standard, seen from telemetry":           {std, tele, "demoapp", "", true},
		"telemetry":                               {std, tele, "-", "", false},
		"telemetry, by name":                      {std, app, "demo-tele", "", false},
		"off":                                     {std, off, "-", "", false},
		"off, by name":                            {std, app, "demo-off", "", false},
		"from an off folder":                      {std, off, "demoapp", "", false},
		"ignored":                                 {std, ignored, "-", "", false},
		"ignored, by name":                        {std, app, "demo-ignored", "", false},
		"denied":                                  {std, denied, "-", "", false},
		"denied, by name":                         {std, app, "acme-shop", "", false},
		"from a denied folder":                    {std, nested, "demoapp", "", false},
		"through a link to a denied folder":       {std, linked, "demoapp", "", false},
		"an off project inside a standard one":    {std, offInside, "-", "", false},
		"an ignored folder inside a standard one": {std, ignoredInside, "-", "", false},
		"no denylist":                             {user("", domain.TierStandard), app, "-", "", false},
		"an empty denylist":                       {user(`[]`, domain.TierStandard), app, "-", "", true},
		"no project":                              {std, "/nowhere", "-", "", false},
		"capture off":                             {std, app, "-", "1", false},
		"no config":                               {broken, app, "demoapp", "", false},
		"telemetry by default":                    {user(`[]`, ""), app, "-", "", false},
	} {
		t.Setenv("ULTRON_OFF", c.off)
		for _, verb := range []string{"search", "get"} {
			log, session = "unset", ""
			args := []string{"--brain", srv.URL, "key"}
			if c.project != "-" {
				args = append(args, "--project", c.project)
			}
			if err := searchCmd(c.home, c.cwd, verb, args, io.Discard); err != nil {
				t.Fatal(name, err)
			}
			if got := log == api.SearchLogCLI && session == "s-1"; got != c.want || !c.want && log+session != "" {
				t.Errorf("%s: %s sent log %q session %q, want logged %v", name, verb, log, session, c.want)
			}
		}
	}
	t.Setenv("ULTRON_OFF", "")
	for text, want := range map[string]string{"outage": api.SearchLogCLI, "acme outage": ""} {
		log = "unset"
		if err := searchCmd(std, app, "search", append([]string{"--brain", srv.URL}, strings.Fields(text)...), io.Discard); err != nil || log != want {
			t.Errorf("search %q sent log %q (%v), want %q", text, log, err, want)
		}
	}
}

// A denied name in the text drops the entry, wherever it was typed.
func TestSearchLogDropsATextWithADeniedName(t *testing.T) {
	base, home := t.TempDir(), t.TempDir()
	app := filepath.Join(base, "demo-app")
	if err := os.Mkdir(app, 0o755); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(config.User{Version: 1, Roots: []string{base}, Host: config.Host{Name: "mac-1", Kind: "mac"}, DefaultTier: domain.TierStandard,
		Index: json.RawMessage(`{"roots":[],"deny":["Acme Lab"]}`)})
	if err := os.WriteFile(filepath.Join(home, "config.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	for text, want := range map[string]bool{
		"outage last week":            true,
		"acme alone is another name":  true,
		"the ACME lab's outage":       false,
		"acme_lab":                    false,
		"kb/acme-lab/notes.md#outage": false,
	} {
		if got := searchLogged(home, app, "demo-app", text); got != want {
			t.Errorf("%q logged %v, want %v", text, got, want)
		}
	}
}
