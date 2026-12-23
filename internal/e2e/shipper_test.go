package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/shipper"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/repository/spool"
	"github.com/DanielSilva33/ultron/internal/service/auth"
	"github.com/DanielSilva33/ultron/internal/service/ingest"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	httpapi "github.com/DanielSilva33/ultron/internal/transport/http"
	"github.com/DanielSilva33/ultron/migrations"
)

// brain is a real router on a fixed address that can be stopped and started.
type brain struct {
	t    *testing.T
	addr string
	h    http.Handler
	srv  *http.Server
}

func (b *brain) start() {
	b.t.Helper()
	var ln net.Listener
	var err error
	for range 50 { // the port can linger briefly after a stop
		if ln, err = net.Listen("tcp", b.addr); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		b.t.Fatal(err)
	}
	b.addr = ln.Addr().String()
	b.srv = &http.Server{Handler: b.h}
	go func() { _ = b.srv.Serve(ln) }()
}

func (b *brain) stop() { _ = b.srv.Close() }

func newBrain(t *testing.T, app *pgxpool.Pool) (*brain, string) {
	t.Helper()
	tok, err := auth.Generate(domain.ClassEdge)
	if err != nil {
		t.Fatal(err)
	}
	authn, err := auth.NewAuthenticator(map[domain.Class]string{domain.ClassEdge: auth.Hash(tok)})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	b := &brain{t: t, addr: addr, h: httpapi.NewRouter(httpapi.Deps{
		Log: slog.New(slog.NewJSONHandler(io.Discard, nil)), Auth: authn, DB: postgres.Pinger{Pool: app},
		AllowedHosts: []string{addr}, AllowedOrigins: []string{"http://" + addr},
		Ingest: ingest.Service{P: postgres.Projector{Pool: app}},
	})}
	b.start()
	t.Cleanup(b.stop)
	return b, tok
}

// pinnedDay is the stamp the fixtures start at and whose day file the test
// writes to, fixed once so a run that crosses UTC midnight cannot split the
// spool across two files.
func pinnedDay() time.Time { return pinAt(time.Now()) }

// pinAt is at least 2 minutes before now (a future stamp makes the hook's
// own duration negative, which ingest rejects) and at most 23:58 UTC, so the
// pin plus readClockAfter stays on the pin's day.
func pinAt(now time.Time) time.Time {
	p := now.UTC().Add(-2 * time.Minute).Truncate(time.Second)
	if last := p.Truncate(24 * time.Hour).Add(24*time.Hour - 2*time.Minute); p.After(last) {
		return last
	}
	return p
}

// readClockAfter places the read service's clock after every fixture stamp.
const readClockAfter = time.Minute

// hookLine is what a session's hook appends to the day file of day: a
// generic, valid spool line stamped with the current time.
func hookLine(t *testing.T, dir string, day time.Time) string {
	t.Helper()
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	id := hex.EncodeToString(b)
	now := time.Now().UTC()
	line := fmt.Sprintf(`{"v":1,"id":"%s","ts":"%s","event":"PostToolUse","session":"sess-e2e","project":"demo-app","tier":"standard","tool":"Bash","exit":0}`,
		id, now.Format(time.RFC3339Nano))
	if err := spool.Append(dir, day, []byte(line)); err != nil {
		t.Error(err)
	}
	return id
}

// spoolLines is `wc -l` over every day file.
func spoolLines(t *testing.T, dir string) int {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	n := 0
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		n += bytes.Count(b, []byte("\n"))
	}
	return n
}

// eventCount counts the events shipped from the spool, so it compares with
// spoolLines; the projector's own deny: rows are counted by denyCount.
func eventCount(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM run_event WHERE event_id NOT LIKE 'deny:%'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func denyCount(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM run_event WHERE event_id LIKE 'deny:%'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// shipBound is generous for -race under a parallel suite, and still far under
// the one-minute poll that TestShipperFollowsNewDayFile relies on.
const shipBound = 10 * time.Second

func waitFor(t *testing.T, limit time.Duration, cond func() bool) time.Duration {
	t.Helper()
	return waitEvery(t, limit, 5*time.Millisecond, cond)
}

func waitEvery(t *testing.T, limit, every time.Duration, cond func() bool) time.Duration {
	t.Helper()
	start := time.Now()
	for time.Since(start) < limit {
		if cond() {
			return time.Since(start)
		}
		time.Sleep(every)
	}
	return -1
}

func runShipper(t *testing.T, s *shipper.Shipper) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	return func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("shipper shutdown: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Error("shipper did not stop")
		}
	}
}

// ULT-05 Verify, scaled down: events show up (latency logged; the bound is
// shipBound, not the 1 s target, so load cannot flake it), even while a hook
// holds LOCK_EX; with the brain stopped the hooks keep writing;
// once it is back the event count equals `wc -l` of the spool, and a
// restarted shipper resends nothing.
func TestShipperCatchesUpAfterBrainOutage(t *testing.T) {
	db := pgtest.New(t)
	ctx := context.Background()
	if _, err := postgres.Migrate(ctx, db.Pool(t, ""), migrations.FS); err != nil {
		t.Fatal(err)
	}
	app := db.Pool(t, "ultron_app")
	b, tok := newBrain(t, app)
	dir := filepath.Join(t.TempDir(), "spool")
	day := pinnedDay()
	client := func() *brainclient.Client {
		return &brainclient.Client{BaseURL: "http://" + b.addr, Token: tok, Host: "mac-1", HostKind: "mac",
			HTTP: &http.Client{Timeout: 2 * time.Second}}
	}
	visible := func(id string) func() bool {
		return func() bool {
			var n int
			_ = app.QueryRow(ctx, `SELECT count(*) FROM run_event WHERE event_id = $1`, id).Scan(&n)
			return n == 1
		}
	}

	hookLine(t, dir, day) // the day file exists before the shipper starts
	s1 := &shipper.Shipper{Dir: dir, Client: client(), MaxBackoff: 300 * time.Millisecond}
	stop := runShipper(t, s1)

	var worst time.Duration
	for range 5 {
		lat := waitFor(t, shipBound, visible(hookLine(t, dir, day)))
		if lat < 0 {
			t.Fatalf("event not visible within %s", shipBound)
		}
		worst = max(worst, lat)
	}
	// A hook holding LOCK_EX must not stall the shipper.
	f, err := os.OpenFile(spool.Path(dir, day), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	locked := filepath.Join(t.TempDir(), "locked-spool")
	id := hookLine(t, locked, day)
	raw, _ := os.ReadFile(spool.Path(locked, day))
	if _, err := f.Write(raw); err != nil {
		t.Fatal(err)
	}
	if lat := waitFor(t, shipBound, visible(id)); lat < 0 {
		t.Fatalf("event written under LOCK_EX not shipped within %s", shipBound)
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	f.Close()
	t.Logf("hook to visible: worst of 5 = %s", worst)
	// A row is visible before its ack reaches the shipper: stopping either side
	// in between loses the ack, so the line is resent or missing from Stats.
	acked := func(s *shipper.Shipper, n int) func() bool {
		return func() bool { return s.Stats.Lines.Load() == int64(n) }
	}
	if lat := waitFor(t, shipBound, acked(s1, spoolLines(t, dir))); lat < 0 {
		t.Fatalf("shipper acked %d lines, spool has %d", s1.Stats.Lines.Load(), spoolLines(t, dir))
	}

	b.stop()
	var wg sync.WaitGroup
	for range 2 { // two concurrent sessions
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 150 {
				hookLine(t, dir, day)
				time.Sleep(3 * time.Millisecond)
			}
		}()
	}
	wg.Wait()
	time.Sleep(700 * time.Millisecond)
	if n := eventCount(t, app); n >= spoolLines(t, dir) {
		t.Fatalf("brain down, yet %d events", n)
	}
	b.start()
	want := spoolLines(t, dir)
	if lat := waitFor(t, shipBound, func() bool { return eventCount(t, app) == want }); lat < 0 {
		t.Fatalf("after restart: %d events, spool has %d lines", eventCount(t, app), want)
	} else {
		t.Logf("caught up %d lines %s after the brain came back", want, lat)
	}
	if lat := waitFor(t, shipBound, acked(s1, want)); lat < 0 {
		t.Fatalf("shipper acked %d lines, spool has %d", s1.Stats.Lines.Load(), want)
	}
	stop()
	if d, r := s1.Stats.Duplicate.Load(), s1.Stats.Rejected.Load(); d != 0 || r != 0 {
		t.Fatalf("duplicates %d rejected %d", d, r)
	}

	for range 10 {
		hookLine(t, dir, day)
	}
	s2 := &shipper.Shipper{Dir: dir, Client: client()}
	stop = runShipper(t, s2)
	want = spoolLines(t, dir)
	if lat := waitFor(t, shipBound, func() bool { return eventCount(t, app) == want }); lat < 0 {
		t.Fatalf("after shipper restart: %d events, spool has %d lines", eventCount(t, app), want)
	}
	if lat := waitFor(t, shipBound, acked(s2, 10)); lat < 0 {
		t.Fatalf("restarted shipper acked %d lines, want 10", s2.Stats.Lines.Load())
	}
	stop()
	if l, d := s2.Stats.Lines.Load(), s2.Stats.Duplicate.Load(); l != 10 || d != 0 {
		t.Fatalf("restarted shipper sent %d lines (%d duplicates), want 10 and 0", l, d)
	}
}

// A day file that appears while the shipper runs is shipped at once, and the
// watch moves onto it: with the safety poll set to a minute, only a kqueue
// event on the new file can ship its later writes within shipBound.
func TestShipperFollowsNewDayFile(t *testing.T) {
	db := pgtest.New(t)
	ctx := context.Background()
	if _, err := postgres.Migrate(ctx, db.Pool(t, ""), migrations.FS); err != nil {
		t.Fatal(err)
	}
	app := db.Pool(t, "ultron_app")
	b, tok := newBrain(t, app)
	dir := filepath.Join(t.TempDir(), "spool")
	day1 := pinnedDay()
	day2 := day1.Add(24 * time.Hour)
	visible := func(id string) func() bool {
		return func() bool {
			var n int
			_ = app.QueryRow(ctx, `SELECT count(*) FROM run_event WHERE event_id = $1`, id).Scan(&n)
			return n == 1
		}
	}

	hookLine(t, dir, day1)
	s := &shipper.Shipper{Dir: dir, Poll: time.Minute, Client: &brainclient.Client{BaseURL: "http://" + b.addr, Token: tok,
		Host: "mac-1", HostKind: "mac", HTTP: &http.Client{Timeout: 2 * time.Second}}}
	stop := runShipper(t, s)
	defer stop()
	if lat := waitFor(t, shipBound, func() bool { return eventCount(t, app) == 1 }); lat < 0 {
		t.Fatal("first day file not shipped")
	}
	if lat := waitFor(t, shipBound, visible(hookLine(t, dir, day1))); lat < 0 {
		t.Fatalf("append to the first day file not shipped within %s", shipBound)
	}

	if lat := waitFor(t, shipBound, visible(hookLine(t, dir, day2))); lat < 0 {
		t.Fatalf("new day file not shipped within %s", shipBound)
	}
	// The watch moved before the ship we saw read the file's size, so the
	// very next append raises an event.
	if lat := waitFor(t, shipBound, visible(hookLine(t, dir, day2))); lat < 0 {
		t.Fatalf("append to the new day file not shipped within %s: the watch did not move", shipBound)
	}
	want := spoolLines(t, dir)
	if lat := waitFor(t, shipBound, func() bool { return eventCount(t, app) == want }); lat < 0 {
		t.Fatalf("%d events, spool has %d lines", eventCount(t, app), want)
	}
}

// Between 00:00 and 00:02 UTC the pin falls on the previous day, so the
// fixtures land in yesterday's day file while hooks write today's: the
// shipper must still ship every line of both.
func TestShipperShipsFixturesPinnedToThePreviousDay(t *testing.T) {
	now := time.Now().UTC()
	midnight := now.Truncate(24 * time.Hour)
	pin := pinAt(midnight.Add(time.Minute)) // the clock forced to 00:01 UTC
	if !pin.Before(midnight) {
		t.Fatalf("pin %s is not on the previous day", pin)
	}
	db := pgtest.New(t)
	if _, err := postgres.Migrate(context.Background(), db.Pool(t, ""), migrations.FS); err != nil {
		t.Fatal(err)
	}
	app := db.Pool(t, "ultron_app")
	b, tok := newBrain(t, app)
	dir := filepath.Dir(spoolFixturesAt(t, pin))
	hookLine(t, dir, now)
	if files, _ := filepath.Glob(filepath.Join(dir, "*.jsonl")); len(files) != 2 {
		t.Fatalf("want yesterday's and today's day files, got %v", files)
	}

	s := &shipper.Shipper{Dir: dir, Client: &brainclient.Client{BaseURL: "http://" + b.addr, Token: tok,
		Host: "mac-1", HostKind: "mac", HTTP: &http.Client{Timeout: 2 * time.Second}}}
	stop := runShipper(t, s)
	defer stop()
	want := spoolLines(t, dir)
	if lat := waitFor(t, 3*time.Second, func() bool { return eventCount(t, app) == want }); lat < 0 {
		t.Fatalf("%d events, spool has %d lines", eventCount(t, app), want)
	}
	// The PermissionDenied fixture, whichever day file ships first.
	if n := denyCount(t, app); n != 1 {
		t.Fatalf("%d tool_denied rows, want 1", n)
	}
}

// The pin is in the past and shares a UTC day with the read clock at any
// wall-clock time, before and after noon included.
func TestPinIsPastAndSameDay(t *testing.T) {
	for _, hms := range []string{"00:00:00", "00:00:30", "00:01:59", "01:01:11", "11:59:59", "12:00:00", "12:00:01", "18:30:00", "23:58:00", "23:59:59"} {
		now, err := time.Parse(time.RFC3339, "2026-12-18T"+hms+"Z")
		if err != nil {
			t.Fatal(err)
		}
		p := pinAt(now)
		end := p.Add(readClockAfter)
		if !end.Before(now) {
			t.Errorf("%s: read clock %s not before now", hms, end.Format(time.TimeOnly))
		}
		if !end.Truncate(24 * time.Hour).Equal(p.Truncate(24 * time.Hour)) {
			t.Errorf("%s: pin %s and read clock %s on different days", hms, p, end)
		}
	}
}
