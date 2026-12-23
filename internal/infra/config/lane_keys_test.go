package config

import (
	"strings"
	"testing"
)

func TestLaneModelsAndEnv(t *testing.T) {
	file := func(extra string) string {
		return `{"root": "/lane", "projects": {"demo-app": {"repo": "/code/demo-app"` + extra + `}}}`
	}
	l, err := decodeLane([]byte(file(`, "models": {"writer": "sonnet"}, "env": {"DEMO_APP_CHROME": "/opt/chrome"}`)))
	if p := l.projects["demo-app"]; err != nil || p.Models != (LaneModels{Writer: "sonnet", Reviewer: "opus", Research: "opus"}) || p.Env["DEMO_APP_CHROME"] != "/opt/chrome" {
		t.Errorf("got %+v (%v)", p, err)
	}
	if got := l.Slugs(); len(got) != 1 || got[0] != "demo-app" {
		t.Errorf("Slugs = %q", got)
	}
	for extra, want := range map[string]string{
		`, "models": {"writer": "--dangerous"}`:              "is not a model name",
		`, "env": {"PATH": "/opt"}`:                          "does not end in _CHROME or _PLAYWRIGHT",
		`, "env": {"DEMO_CHROME_X": "/opt"}`:                 "does not end in _CHROME or _PLAYWRIGHT",
		`, "env": {"X=/a;Y_CHROME": "/opt"}`:                 "does not end in _CHROME or _PLAYWRIGHT",
		`, "env": {"ULTRON_PLAYWRIGHT": "relative/path"}`:    "is not a clean absolute path",
		`, "env": {"ULTRON_PLAYWRIGHT": "/opt/../etc/node"}`: "is not a clean absolute path",
	} {
		if _, err := decodeLane([]byte(file(extra))); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", extra, err, want)
		}
	}
}
