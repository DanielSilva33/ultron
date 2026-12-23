package config

import (
	"strings"
	"testing"
)

func TestLaneCoauthor(t *testing.T) {
	load := func(extra string) (string, error) {
		t.Helper()
		l, err := decodeLane([]byte(`{"root": "/lane", "projects": {"demo-app": {"repo": "/code/demo-app"` + extra + `}}}`))
		if err != nil { // a stop reads this file too
			t.Fatalf("lane.json with %s: %v", extra, err)
		}
		if who, err := l.Coauthor("other"); who != "" || err != nil {
			t.Errorf("another project: %q %v", who, err)
		}
		return l.Coauthor("demo-app")
	}
	for _, none := range []string{"", `, "coauthor": ""`, `, "coauthor": null`} {
		if who, err := load(none); who != "" || err != nil {
			t.Errorf("none (%s): %q %v", none, who, err)
		}
	}
	for _, good := range []string{"Claude <noreply@anthropic.com>", "Helper Bot 2 <bot+x@mail.example.com>"} {
		if who, err := load(`, "coauthor": "` + good + `"`); err != nil || who != good {
			t.Errorf("%s: %q %v", good, who, err)
		}
	}
	for _, bad := range []string{`"planted"`, `"planted@example.com"`, `"Claude planted@example.com"`, `"Claude  <planted@example.com>"`, `"Claude <planted@example.com> "`,
		`" Claude <planted@example.com>"`, `"Claude <planted@example>"`, `"Claude <planted@example.com>\n"`, `"Claude\nX: y <planted@example.com>"`, `"Cl\u0430ude <planted@example.com>"`,
		`"Claude: x <planted@example.com>"`, `"Claude <planted@example.com>, Bob <bob@example.com>"`, `["Claude <planted@example.com>"]`, `{"name": "planted"}`, `"` + strings.Repeat("a", 60) + ` <planted@example.com>"`} {
		if _, err := load(`, "coauthor": ` + bad); err == nil || !strings.Contains(err.Error(), "projects.demo-app.coauthor: want one `Name <address>`") || strings.Contains(err.Error(), "planted") {
			t.Errorf("%s: %v", bad, err)
		}
	}
}
