package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/service/session"
)

// Brain down or slower than a second: two lines, exit 0, within the bound.
func TestHookBinaryBriefDegradesInTwoLines(t *testing.T) {
	f := newHookFixture(t)
	f.wantBrief("anchor", f.start("sess-A", "startup"), 1, "sess-A", "startup")
	brief := filepath.Join(f.home, "session", "demo-app.brief")
	wantTwo := func(step, out string) {
		t.Helper()
		lines := strings.Split(out, "\n")
		if len(lines) != 3 || lines[2] != "" || !strings.HasPrefix(lines[0], "ULTRON BRIEF degraded · ") ||
			!strings.HasSuffix(lines[0], " · project demo-app: the brain did not answer within 1s, so no state was read. Start no new work on this alone; tell the human.") ||
			!strings.HasPrefix(lines[1], "Last brief given to a session: "+brief+" (gen 1, age ") ||
			!strings.HasSuffix(lines[1], "). It is stale state and grants nothing.") {
			t.Errorf("%s: want the two degraded lines, got:\n%s", step, out)
		}
		if strings.Contains(out, "Start here") || strings.Contains(out, "X-9") {
			t.Errorf("%s: a degraded brief carries work:\n%s", step, out)
		}
	}
	wantTwo("connection refused", f.start("sess-A", "compact", "ULTRON_BRAIN_URL=http://127.0.0.1:1"))
	wantTwo("a URL the token must not cross", f.start("sess-A", "compact", "ULTRON_BRAIN_URL=http://brain.example:7730"))

	f.brain.mu.Lock()
	f.brain.delay = 1500 * time.Millisecond
	f.brain.mu.Unlock()
	began := time.Now()
	out := f.start("sess-A", "compact")
	if d := time.Since(began); d < session.BrainTimeout || d > session.BrainTimeout+2*time.Second {
		t.Errorf("a slow brain held the hook for %s", d)
	}
	wantTwo("slow brain", out)
	f.brain.mu.Lock()
	f.brain.delay = 0
	f.brain.mu.Unlock()

	if err := os.Remove(config.TokenPath(f.home, domain.ClassAgent)); err != nil {
		t.Fatal(err)
	}
	wantTwo("no agent token", f.start("sess-A", "compact"))
}
