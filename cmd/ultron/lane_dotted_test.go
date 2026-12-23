package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	dlane "github.com/DanielSilva33/ultron/internal/domain/lane"
	"github.com/DanielSilva33/ultron/internal/edge/lane"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// TestADottedProjectIsRefusedAlone: nothing of it starts and the others go
// on, but what an older ultron started for it is still found and ended.
func TestADottedProjectIsRefusedAlone(t *testing.T) {
	w := newServiceWorld(t)
	root := filepath.Dir(w.dir)
	w.write(config.LanePath(w.home), `{"root": "`+root+`", "projects": {
		"demo-app": {"repo": "/Users/alice/demo-app"},
		"demo.site": {"repo": "/Users/alice/demo.site", "ports": {"first": 4400, "count": 10}}}}`, 0o600)
	dir := filepath.Join(root, "demo.site")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	const why = `"demo.site" has a dot`
	refused := func(name string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("%s: %v", name, err)
		}
	}

	refused("its executor", laneStarts(w.home, "demo.site"))
	if err := laneStarts(w.home, "demo-app"); err == nil || strings.Contains(err.Error(), "a dot") {
		t.Errorf("the other project stands on its own faults: %v", err)
	}
	refused("its check with no fence", fencedCheck(w.home, "demo.site", []string{"make", "check"}))

	none := func(context.Context, string) ([]api.Item, error) { return nil, nil }
	looks, err := lookAtLanes(t.Context(), w.home, w.user, none, time.Now())
	if err != nil || len(looks) != 2 || looks[0].Project != "demo-app" || looks[0].Err != nil {
		t.Fatalf("the looks: %+v, %v", looks, err)
	}
	refused("doctor", looks[1].Err)

	var out bytes.Buffer
	if err := laneFiles(w.home, []string{"status"}, time.Now(), nil, nil, &out); err != nil || !strings.Contains(out.String(), why) || !strings.Contains(out.String(), "demo-app") {
		t.Errorf("status: %v\n%s", err, &out)
	}
	out.Reset()
	if err := laneFiles(w.home, []string{"stop", "demo.site"}, time.Now(), nil, nil, &out); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if by, err := lane.Stopped(dir); err != nil || by == "" {
		t.Errorf("it is not stopped: %q, %v", by, err)
	}
	out.Reset()
	if err := haltLanes(t.Context(), w.home, &out); err != nil || !strings.Contains(out.String(), "lane demo.site: ") || !strings.Contains(out.String(), "lane demo-app: ") {
		t.Errorf("halt --hard: %v\n%s", err, &out)
	}

	// Its new name is in lane.json; the old executor's folder is noted.
	if err := noteLaneDir(w.home, "demo.site", dir); err != nil {
		t.Fatal(err)
	}
	w.write(config.LanePath(w.home), `{"root": "`+root+`", "projects": {"demo-site": {"repo": "/Users/alice/demo.site"}}}`, 0o600)
	dropFalseNotes(w.home)
	if dirs, err := laneDirs(w.home); err != nil || !slices.Equal(dirs["demo.site"], []string{dir}) {
		t.Errorf("after its rename: %v, %v", dirs, err)
	}
}

// TestADottedProjectsAnswersAreKept: an executor of an older ultron still
// writes there, and its sessions answered as any other's.
func TestADottedProjectsAnswersAreKept(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	putFile(t, config.LanePath(home), `{"root": "`+root+`", "projects": {
		"demo-app": {"repo": "/Users/alice/demo-app"},
		"demo.site": {"repo": "/Users/alice/demo.site", "ports": {"first": 4400, "count": 10}}}}`, 0o600)
	for _, p := range []string{"demo-app", "demo.site"} {
		if err := os.MkdirAll(filepath.Join(root, p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := (lane.Journal{Path: lane.JournalPath(filepath.Join(root, p))}).Append(lane.Entry{At: time.Now(), Kind: lane.EntryExit,
			Item: "DEMO-1", Role: dlane.RoleWriter, Session: "s-1", Exit: dlane.ExitDone, Why: "did it in " + p}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := workerWords(home)
	if err != nil || len(got) != 2 || got[0].Folder != "/Users/alice/demo-app" || got[1].Folder != "/Users/alice/demo.site" || got[1].Text != "did it in demo.site" {
		t.Errorf("%+v, %v", got, err)
	}
}
