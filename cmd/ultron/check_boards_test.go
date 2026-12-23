package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/service/auth"
	itemsvc "github.com/DanielSilva33/ultron/internal/service/item"
	readsvc "github.com/DanielSilva33/ultron/internal/service/read"
	signalsvc "github.com/DanielSilva33/ultron/internal/service/signal"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	httpapi "github.com/DanielSilva33/ultron/internal/transport/http"
	"github.com/DanielSilva33/ultron/migrations"
)

// strangersHome is a home where no project is named ultron, with these
// folders under its root. acme is denied, lab holds an ignore file and
// private has the tier off.
func strangersHome(t *testing.T, folders ...string) (home, root string) {
	t.Helper()
	home, root = filepath.Join(t.TempDir(), "u"), t.TempDir()
	t.Setenv("HOME", t.TempDir())
	for _, f := range folders {
		if err := os.MkdirAll(filepath.Join(root, f), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if slices.Contains(folders, "lab") {
		putFile(t, filepath.Join(root, "lab", ".ultron-ignore"), "", 0o600)
	}
	if err := config.SaveUser(home, config.User{Version: 1, Roots: []string{root}, Host: config.Host{Name: "mac-1", Kind: "mac"},
		DefaultTier: domain.TierTelemetry, Tiers: map[string]domain.Tier{"private": domain.TierOff},
		Index: json.RawMessage(`{"roots":[],"deny":["acme"]}`)}); err != nil {
		t.Fatal(err)
	}
	return home, root
}

// ownChecks is the agent's loop with each check's verdict in the test's
// hand; everything after the verdict is the real one.
func ownChecks(home, url string, now *time.Time, log *bytes.Buffer, fails map[string]bool) *checkLoop {
	l := newCheckLoop(home, url, "ultron", slog.New(slog.NewTextHandler(log, nil)))
	l.Now = func() time.Time { return *now }
	for _, c := range l.Checks {
		c.due = func(time.Time) bool { return c.told != now.Format(time.DateOnly) }
		if c.name != "backup" {
			c.due = func(time.Time) bool { return !c.tried.Equal(*now) }
		}
		c.run = func(context.Context, time.Time) error {
			if fails[c.name] {
				return errors.New("it fails")
			}
			return nil
		}
	}
	return l
}

// The whole way, with the real handler and store: on a home with no project
// ultron the three checks reach the board of the project worked on last that
// he did not exclude, stay on it, and leave it after a good run.
func TestOwnChecksReachAStrangersBoard(t *testing.T) {
	ctx := t.Context()
	db := pgtest.New(t)
	su := db.Pool(t, "")
	if _, err := postgres.Migrate(ctx, su, migrations.FS); err != nil {
		t.Fatal(err)
	}
	home, _ := strangersHome(t, "Demo-App", "old-app", "acme", "lab", "private")
	for i, slug := range []string{"_other", "gone", "acme", "lab", "private", "Demo-App", "old-app"} { // the newest first
		if _, err := su.Exec(ctx, `INSERT INTO project (slug, last_seen) VALUES ($1, now() - make_interval(hours => $2))`, slug, i); err != nil {
			t.Fatal(err)
		}
	}
	hashes := map[domain.Class]string{}
	for _, c := range domain.Classes {
		tok, _ := auth.Generate(c)
		hashes[c] = auth.Hash(tok)
		if err := config.WriteSecret(config.TokenPath(home, c), []byte(tok+"\n")); err != nil {
			t.Fatal(err)
		}
	}
	a, err := auth.NewAuthenticator(hashes)
	if err != nil {
		t.Fatal(err)
	}
	app, ro := db.Pool(t, "ultron_app"), db.Pool(t, "ultron_ro")
	var h http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, r) }))
	defer srv.Close()
	h = httpapi.NewRouter(httpapi.Deps{Log: slog.New(slog.DiscardHandler), Auth: a, AllowedHosts: []string{strings.TrimPrefix(srv.URL, "http://")},
		Read:    readsvc.Service{Store: postgres.Reader{Pool: ro}},
		Items:   itemsvc.Service{Store: postgres.Item{Pool: app}, Read: postgres.Item{Pool: ro}},
		Signals: signalsvc.Service{Store: postgres.Item{Pool: app}}})

	board := func(step string, want ...string) {
		t.Helper()
		rows, err := su.Query(ctx, `SELECT i.project || ' ' || i.source_external_id || ' ' || i.state FROM item i ORDER BY i.source_external_id, i.dedup_key`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var got []string
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			got = append(got, s)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: the board has %q, want %q", step, got, want)
		}
	}
	now := time.Now().UTC()
	var log bytes.Buffer
	fails := map[string]bool{"index": true, "probe": true, "backup": true}
	loop := ownChecks(home, srv.URL, &now, &log, fails)
	next := func(d time.Duration) {
		now = now.Add(d)
		loop.step(ctx)
	}
	open := []string{"demo-app backup-failed:backup proposed", "demo-app self-check-failed:index proposed", "demo-app self-check-failed:probe proposed"}
	next(0)
	board("they fail", open...)
	if _, err := su.Exec(ctx, `UPDATE project SET last_seen = now() + interval '1 hour' WHERE slug = 'old-app'`); err != nil {
		t.Fatal(err)
	}
	loop = ownChecks(home, srv.URL, &now, &log, fails) // the agent starts anew
	next(24 * time.Hour)
	board("a day later, on another project", open...)
	loop = ownChecks(home, srv.URL, &now, &log, fails)
	clear(fails)
	next(time.Hour)
	board("they pass", "demo-app backup-failed:backup dropped", "demo-app self-check-failed:index dropped", "demo-app self-check-failed:probe dropped")
	if t.Failed() {
		t.Logf("log:\n%s", log.String())
	}
}

// fakeBoard is a brain that knows some projects and tells who was named.
type fakeBoard struct {
	*httptest.Server
	projects []api.Project
	known    []string
	held     string
	lose     bool // it takes the signal, and the answer is lost
	seen     []string
}

func newFakeBoard(t *testing.T, home string, seen ...string) *fakeBoard {
	t.Helper()
	writeTokens(t, home)
	b := &fakeBoard{known: seen}
	for i, s := range seen {
		b.projects = append(b.projects, api.Project{Slug: s, Tier: "telemetry", LastSeen: time.Date(2026, 12, 22, 9, 0, -i, 0, time.UTC)})
	}
	slices.Reverse(b.projects)
	b.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == api.ProjectsPath {
			_ = json.NewEncoder(w).Encode(api.ProjectList{Projects: b.projects})
			return
		}
		var req api.SignalRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if !slices.Contains(b.known, req.Project) {
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprintf(w, `{"error":{"code":"invalid_signal","message":"project %s is not known"}}`, req.Project)
			return
		}
		s := req.Project + " " + req.Fingerprint
		if req.Over {
			s += " over"
		}
		b.seen = append(b.seen, s)
		if b.lose {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_ = json.NewEncoder(w).Encode(api.SignalResponse{Count: 1, Held: b.held})
	}))
	t.Cleanup(b.Close)
	return b
}

func (b *fakeBoard) took(t *testing.T, step string, want ...string) {
	t.Helper()
	if !slices.Equal(b.seen, want) {
		t.Errorf("%s: the boards took %q, want %q", step, b.seen, want)
	}
	b.seen = nil
}

func TestWhichBoardAnOwnCheckGoesTo(t *testing.T) {
	all := []string{"acme", "lab", "private", "demo-app", "old-app"}
	for name, c := range map[string]struct {
		folders, seen []string
		more          func(t *testing.T, home, root string, b *fakeBoard)
		want          []string
	}{
		"the last one seen":        {all, all, nil, []string{"demo-app index"}},
		"ultron, when it is known": {append(all, "ultron"), append(all, "ultron"), nil, []string{"ultron index"}},
		"ultron, with no folder":   {all, append(all, "ultron"), nil, []string{"ultron index"}},
		"ultron, which he excluded": {append(all, "ultron"), append(all, "ultron"), func(t *testing.T, _, root string, _ *fakeBoard) {
			putFile(t, filepath.Join(root, "ultron", ".ultron-ignore"), "", 0o600)
		}, []string{"demo-app index"}},
		"off in the brain": {all, all, func(_ *testing.T, _, _ string, b *fakeBoard) {
			i := slices.IndexFunc(b.projects, func(p api.Project) bool { return p.Slug == "demo-app" })
			b.projects[i].Tier = "off"
		}, []string{"old-app index"}},
		"a lane's before the last seen": {all, all, func(t *testing.T, home, root string, _ *fakeBoard) {
			putFile(t, config.LanePath(home), `{"root":"`+filepath.Join(home, "lanes")+`","projects":{"old-app":{"repo":"`+filepath.Join(root, "old-app")+`"}}}`, 0o600)
		}, []string{"old-app index"}},
		"no index block": {all, all, func(t *testing.T, home, _ string, _ *fakeBoard) {
			u, err := config.LoadUser(home)
			if u.Index = nil; err == nil {
				err = config.SaveUser(home, u)
			}
			if err != nil {
				t.Fatal(err)
			}
		}, []string{"acme index"}},
		"only excluded ones": {all[:3], all[:3], nil, nil},
		"rules that cannot be read": {all, all, func(t *testing.T, home, _ string, _ *fakeBoard) {
			putFile(t, config.ConfigPath(home), `{`, 0o600)
		}, nil},
		"ultron, and rules that cannot be read": {all, append(all, "ultron"), func(t *testing.T, home, _ string, _ *fakeBoard) {
			putFile(t, config.ConfigPath(home), `{`, 0o600)
		}, []string{"ultron index"}},
	} {
		t.Run(name, func(t *testing.T) {
			home, root := strangersHome(t, c.folders...)
			b := newFakeBoard(t, home, c.seen...)
			if c.more != nil {
				c.more(t, home, root, b)
			}
			now := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
			var log bytes.Buffer
			l := ownChecks(home, b.URL, &now, &log, map[string]bool{"index": true})
			l.step(t.Context())
			b.took(t, "it fails", c.want...)
			if said := strings.Contains(log.String(), "check_signal_failed"); said != (c.want == nil) {
				t.Errorf("log:\n%s", log.String())
			}
		})
	}
}

// Nobody can take it: the log says it once a day, over a restart too, and
// the end of a failure nobody heard of is no news.
func TestAnOwnCheckNobodyCanTake(t *testing.T) {
	home, _ := strangersHome(t, "acme", "lab", "private")
	b := newFakeBoard(t, home, "acme", "lab", "private")
	now := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	var log bytes.Buffer
	fails := map[string]bool{"backup": true}
	l := ownChecks(home, b.URL, &now, &log, fails)
	said := func(step string, want int) {
		t.Helper()
		l.step(t.Context())
		if n := strings.Count(log.String(), "check_signal_failed"); n != want {
			t.Errorf("%s: said %d times, want %d\n%s", step, n, want, log.String())
		}
		now = now.Add(time.Hour)
	}
	said("it fails", 1)
	said("an hour later", 1)
	l = ownChecks(home, b.URL, &now, &log, fails)
	said("a restart", 1)
	now = now.Add(24 * time.Hour)
	said("the next day", 2)
	if !strings.Contains(log.String(), "no project can take it") {
		t.Errorf("the log does not say why:\n%s", log.String())
	}
	clear(fails)
	said("it passes", 2)
	b.took(t, "all along")
}

// A board that was told hears of the end, though he excluded its project
// since, or its answer was lost, or it was down when the check passed.
func TestTheEndReachesEveryBoardThatWasTold(t *testing.T) {
	home, root := strangersHome(t, "demo-app", "old-app")
	b := newFakeBoard(t, home, "demo-app", "old-app")
	now := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	var log bytes.Buffer
	fails := map[string]bool{"index": true}
	l := ownChecks(home, b.URL, &now, &log, fails)
	next := func(d time.Duration, step string, want ...string) {
		t.Helper()
		now = now.Add(d)
		l.step(t.Context())
		b.took(t, step, want...)
	}
	b.lose = true
	next(0, "the answer is lost", "demo-app index")
	b.lose = false
	putFile(t, filepath.Join(root, "demo-app", ".ultron-ignore"), "", 0o600)
	next(24*time.Hour, "he excluded it", "old-app index")
	l = ownChecks(home, b.URL, &now, &log, fails)
	clear(fails)
	b.lose = true
	next(time.Hour, "it passes, the answers are lost", "demo-app index over", "old-app index over")
	b.lose = false
	for _, c := range l.Checks {
		c.due = func(time.Time) bool { return false } // the index check has nothing to do for a day
	}
	next(time.Hour, "again", "demo-app index over", "old-app index over")
	next(time.Hour, "it is over once")
}

// A full board shows nothing, so the check was not heard.
func TestAFullBoardIsSaid(t *testing.T) {
	home, _ := strangersHome(t, "demo-app")
	b := newFakeBoard(t, home, "demo-app")
	b.held = domain.HeldCap
	now := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	var log bytes.Buffer
	l := ownChecks(home, b.URL, &now, &log, map[string]bool{"index": true})
	l.step(t.Context())
	if !strings.Contains(log.String(), "no room") {
		t.Errorf("log:\n%s", log.String())
	}
}

func TestDoctorTellsThatNoBoardHears(t *testing.T) {
	m := newMac(t)
	const line = "alarms    "
	if err := os.Mkdir(filepath.Join(m.user, "code", "demo-app"), 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := m.doctor(t); err != nil || strings.Contains(out, line) {
		t.Errorf("a board that hears: %v\n%s", err, out)
	}
	putFile(t, filepath.Join(m.user, "code", "demo-app", ".ultron-ignore"), "", 0o600)
	out, err := m.doctor(t)
	if err != nil {
		t.Errorf("a warning is no red: %v", err)
	}
	says(t, out, "warn  "+line, "no project can take it", "-> ")
	if err := os.Remove(filepath.Join(m.user, "code", "demo-app", ".ultron-ignore")); err != nil {
		t.Fatal(err)
	}
	putFile(t, filepath.Join(m.home, "state", "check-boards.json"), `{"refused":{"index":"2026-12-23 the board of demo-app has no room"}}`, 0o600)
	out, _ = m.doctor(t)
	says(t, out, "warn  "+line, "index", "2026-12-23 the board of demo-app has no room")
	_, unknown := domain.SignalObs{Kind: "newer-than-this"}.Check(domain.ClassEdge, false) // what an older brain says
	older, _ := json.Marshal(map[string]any{"refused": map[string]string{"backup": "2026-12-23 " + unknown.Error()}})
	putFile(t, filepath.Join(m.home, "state", "check-boards.json"), string(older), 0o600)
	out, _ = m.doctor(t)
	says(t, out, "warn  "+line, "no rule for kind", "-> renew the brain, it is older than this command: ", " install --brain")
	m.projects = "[]"
	putFile(t, filepath.Join(m.home, "state", "check-boards.json"), `{}`, 0o600)
	out, _ = m.doctor(t)
	says(t, out, "wait  "+line)
}
