package card

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
)

// fakeBrain answers GET /v1/runs/{id} from runs, 404 otherwise, or
// status for every run when it is set.
func fakeBrain(t *testing.T, runs map[string]api.AgentRun, status int) *brainclient.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r0, ok := runs[strings.TrimPrefix(r.URL.Path, api.RunsPath+"/")]
		switch {
		case status != 0:
			w.WriteHeader(status)
		case !ok:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"no such run"}}`))
		default:
			_ = json.NewEncoder(w).Encode(api.RunDetail{Run: r0})
		}
	}))
	t.Cleanup(srv.Close)
	return &brainclient.Client{BaseURL: srv.URL, Token: "t"}
}

func refs(t *testing.T, dir string) string {
	t.Helper()
	return run(t, dir, "for-each-ref", "--format=%(refname)")
}

// Only refs/wip/<run> of a run of this host and project that ended over
// the cutoff go: a fresh, live, unknown, foreign-project or foreign-host
// run's ref stays, and so does every ref outside refs/wip/<run>.
func TestPruneRemovesOnlyOldRunRefs(t *testing.T) {
	hermetic(t)
	root := realTemp(t)
	dir := filepath.Join(root, edge.FixtureProject)
	if err := mkdir(dir); err != nil {
		t.Fatal(err)
	}
	run(t, dir, "init", "-q", "-b", "main")
	write(t, dir, "a.go", "package a\n")
	run(t, dir, "add", "-A")
	run(t, dir, "commit", "-q", "-m", "Seed")
	for _, r := range []string{"refs/wip/old", "refs/wip/fresh", "refs/wip/live", "refs/wip/gone", "refs/wip/other",
		"refs/wip/away", "refs/wip/a/b", "refs/wipx/old", "refs/heads/old"} {
		run(t, dir, "update-ref", r, "HEAD")
	}
	ended := func(ago time.Duration) *time.Time { e := now.Add(-ago); return &e }
	day := 24 * time.Hour
	brain := fakeBrain(t, map[string]api.AgentRun{
		"old":   {HostID: "mac-1", ProjectSlug: "demo-app", EndedAt: ended(8 * day)},
		"fresh": {HostID: "mac-1", ProjectSlug: "demo-app", EndedAt: ended(6 * day)},
		"live":  {HostID: "mac-1", ProjectSlug: "demo-app"},
		"other": {HostID: "mac-1", ProjectSlug: "other-app", EndedAt: ended(8 * day)},
		"away":  {HostID: "mac-2", ProjectSlug: "demo-app", EndedAt: ended(8 * day)},
		"a/b":   {HostID: "mac-1", ProjectSlug: "demo-app", EndedAt: ended(8 * day)},
	}, 0)
	before := refs(t, dir)
	o := PruneOptions{Cwd: dir, OlderThan: 7 * day, DryRun: true, Now: now,
		Local: Local{Host: "mac-1", Roots: []string{root}, Policy: edge.FixturePolicy()}}
	var out bytes.Buffer
	if err := Prune(context.Background(), brain, o, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.String(), "would remove refs/wip/old ") || strings.Count(out.String(), "remove") != 1 {
		t.Errorf("dry run printed %q", out.String())
	}
	if got := refs(t, dir); got != before {
		t.Errorf("dry run changed refs:\n%s", got)
	}
	o.DryRun = false
	out.Reset()
	if err := Prune(context.Background(), brain, o, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.String(), "removed refs/wip/old ") || !strings.Contains(out.String(), "1 of 7 refs/wip refs") {
		t.Errorf("printed %q", out.String())
	}
	if got, want := refs(t, dir), strings.Replace(before, "refs/wip/old\n", "", 1); got != want {
		t.Errorf("refs\n%s\nwant\n%s", got, want)
	}
}

// A cwd outside the roots, or a brain that fails, removes nothing.
func TestPruneRefusesAndFailsClosed(t *testing.T) {
	hermetic(t)
	root := realTemp(t)
	dir := filepath.Join(root, edge.FixtureProject)
	outside := realTemp(t)
	for _, d := range []string{dir, outside} {
		if err := mkdir(d); err != nil {
			t.Fatal(err)
		}
		run(t, d, "init", "-q", "-b", "main")
		write(t, d, "a.go", "package a\n")
		run(t, d, "add", "-A")
		run(t, d, "commit", "-q", "-m", "Seed")
		run(t, d, "update-ref", "refs/wip/old", "HEAD")
	}
	old := now.Add(-30 * 24 * time.Hour)
	runs := map[string]api.AgentRun{"old": {HostID: "mac-1", ProjectSlug: "demo-app", EndedAt: &old}}
	local := Local{Host: "mac-1", Roots: []string{root}, Policy: edge.FixturePolicy()}
	for _, c := range []struct {
		cwd    string
		status int
		err    string
	}{
		{outside, 0, "outside the configured roots"},
		{dir, http.StatusInternalServerError, "500"},
	} {
		var out bytes.Buffer
		err := Prune(context.Background(), fakeBrain(t, runs, c.status), PruneOptions{Cwd: c.cwd, OlderThan: time.Hour, Now: now, Local: local}, &out)
		if err == nil || !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: err %v, want %q", c.cwd, err, c.err)
		}
		if got := refs(t, c.cwd); !strings.Contains(got, "refs/wip/old") {
			t.Errorf("%s: refs/wip/old removed", c.cwd)
		}
	}
}

// A refs/wip/<run> an agent made a symref to main is kept and reported,
// and main and its commit survive: deleting through it would delete main.
func TestPruneKeepsASymbolicWIPRef(t *testing.T) {
	hermetic(t)
	root := realTemp(t)
	dir := filepath.Join(root, edge.FixtureProject)
	if err := mkdir(dir); err != nil {
		t.Fatal(err)
	}
	run(t, dir, "init", "-q", "-b", "main")
	write(t, dir, "a.go", "package a\n")
	run(t, dir, "add", "-A")
	run(t, dir, "commit", "-q", "-m", "Seed")
	head := run(t, dir, "rev-parse", "refs/heads/main")
	run(t, dir, "symbolic-ref", "refs/wip/old", "refs/heads/main")
	ended := now.Add(-30 * 24 * time.Hour)
	brain := fakeBrain(t, map[string]api.AgentRun{"old": {HostID: "mac-1", ProjectSlug: "demo-app", EndedAt: &ended}}, 0)
	var out bytes.Buffer
	o := PruneOptions{Cwd: dir, OlderThan: time.Hour, Now: now,
		Local: Local{Host: "mac-1", Roots: []string{root}, Policy: edge.FixturePolicy()}}
	if err := Prune(context.Background(), brain, o, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.String(), "kept refs/wip/old (a symbolic ref)\n") || strings.Contains(out.String(), "removed") {
		t.Errorf("printed %q", out.String())
	}
	if got := run(t, dir, "rev-parse", "-q", "--verify", "refs/heads/main"); got != head {
		t.Errorf("main %q, want %q", got, head)
	}
	if got := run(t, dir, "cat-file", "-t", head); got != "commit" {
		t.Errorf("main's commit: %q", got)
	}
	if got := run(t, dir, "symbolic-ref", "refs/wip/old"); got != "refs/heads/main" {
		t.Errorf("symref now %q", got)
	}
}

func mkdir(d string) error { return os.MkdirAll(d, 0o755) }
