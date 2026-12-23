package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	dlane "github.com/DanielSilva33/ultron/internal/domain/lane"
	"github.com/DanielSilva33/ultron/internal/edge/lane"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

func noPost(context.Context, string, api.LiveRequest) (api.LiveResponse, error) {
	return api.LiveResponse{}, nil
}

const liveBlock = `, "publish": "https://github.com/alice/demo-app.git", "live": {"url": "https://demo-app.example/", "commit": {"path": "/version.json", "field": "commit"}, "smoke": ["node", "smoke.mjs"]}`

type siteWorld struct {
	*serviceWorld
	now time.Time
}

func newSiteWorld(t *testing.T) *siteWorld {
	w := &siteWorld{newServiceWorld(t), time.Now().UTC()}
	if err := os.MkdirAll(w.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	w.write(config.ConfigPath(w.home), strings.TrimSuffix(goodConfig, "}")+`,"never_publish":["other-org"]}`, 0o600)
	w.block(liveBlock)
	return w
}

func (w *siteWorld) block(live string) {
	w.write(config.LanePath(w.home), fmt.Sprintf(`{"root": %q, "projects": {"demo-app": {"repo": "/Users/alice/demo-app"%s}}}`, filepath.Dir(w.dir), live), 0o600)
}

func (w *siteWorld) journal(es ...lane.Entry) {
	w.t.Helper()
	for _, e := range es {
		w.now = w.now.Add(time.Second)
		e.At = w.now
		if err := (lane.Journal{Path: filepath.Join(w.dir, "journal.jsonl")}).Append(e); err != nil {
			w.t.Fatal(err)
		}
	}
}

func sentEntry(head string) lane.Entry {
	return lane.Entry{Kind: lane.EntrySent, Head: head, Tip: head}
}

func liveEntry(head string, state dlane.Exit) lane.Entry {
	return lane.Entry{Kind: lane.EntryLive, Head: head, Exit: state, Live: &dlane.Live{Other: "9c1b", Status: 500}}
}

var commitA, commitB = strings.Repeat("a1", 20), strings.Repeat("b2", 20)

// TestSiteWatchTellsOnceAVerdict: from the journal to the board. A look that
// is under way changes nothing, and what he looks for again is no news until
// it has a verdict of its own.
func TestSiteWatchTellsOnceAVerdict(t *testing.T) {
	w := newSiteWorld(t)
	watch := newSiteWatch(w.home, "http://127.0.0.1:1", "ultron", noPost, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
	var said []string
	watch.Signal = func(_ context.Context, r api.SignalRequest) (string, error) {
		said = append(said, strings.TrimSpace(fmt.Sprint(r.Fingerprint, " ", r.Reason, map[bool]string{true: "over"}[r.Over])))
		return "", nil
	}
	after := func(what string, want string) {
		t.Helper()
		said = nil
		for range 40 {
			watch.step(t.Context())
		}
		if got := strings.Join(said, ", "); got != want {
			t.Fatalf("%s: the board heard %q, want %q", what, got, want)
		}
	}
	w.journal(sentEntry(commitA))
	after("a send awaited by an agent that just started", "")
	w.journal(liveEntry(commitA, dlane.LiveChecking), liveEntry(commitA, dlane.LiveRed))
	after("one red check", "")
	w.journal(liveEntry(commitA, dlane.LiveFail))
	after("red twice", "demo-app check-failed a1a1a1a1a1a1")
	w.journal(liveEntry(commitA, dlane.LiveArriving))
	after("he looks again", "")
	w.journal(liveEntry(commitA, dlane.LiveFail))
	after("the same verdict", "")
	w.journal(sentEntry(commitB))
	after("he sent another", "")
	w.journal(liveEntry(commitB, dlane.LiveNever))
	after("it did not arrive", "demo-app over, demo-app never-arrived b2b2b2b2b2b2")
	w.journal(liveEntry(commitB, dlane.LiveUnchecked))
	after("nobody could look", "demo-app over, demo-app unchecked b2b2b2b2b2b2")
	for _, why := range []string{dlane.LiveHostBlocks, dlane.LiveNoAnswer} {
		e := liveEntry(commitB, dlane.LiveUnchecked)
		e.Live.Why = why
		w.journal(e)
		after(why, "demo-app over, demo-app "+why+" b2b2b2b2b2b2")
	}
	e := liveEntry(commitB, dlane.LiveFail)
	e.Live.Why = dlane.LiveAsksTooMuch
	w.journal(e)
	after("a smoke that asks too much", "demo-app over, demo-app asks-too-much b2b2b2b2b2b2")
	w.journal(liveEntry(commitB, dlane.LivePass))
	after("it passes", "demo-app over")
	w.journal(liveEntry(commitB, dlane.LiveFail))
	after("red later", "demo-app check-failed b2b2b2b2b2b2")
	w.block(`, "live": {"url": "ftp://x"}`)
	after("a block that is no good judges nothing", "")
	w.block("")
	after("no live block", "demo-app over")
}

// TestDoctorSaysABadVerdict: with the lane itself in order.
func TestDoctorSaysABadVerdict(t *testing.T) {
	w := newSiteWorld(t)
	w.write(filepath.Join(w.dir, "service-off"), "", 0o600)
	for _, c := range []struct {
		state dlane.Exit
		want  string
	}{{dlane.LiveArriving, ""}, {dlane.LiveFail, "lane demo-app: live: a1a1a1a1a1a1 is there, and its check was red twice"},
		{dlane.LiveNever, "is not there"}, {dlane.LiveUnchecked, "could not be looked for"}, {dlane.LivePass, ""}} {
		w.journal(sentEntry(commitA), liveEntry(commitA, c.state))
		_ = lane.WriteStop(w.dir, "by hand") // so that no brain is asked
		var out bytes.Buffer
		err := lanesCheck(t.Context(), "http://127.0.0.1:1", &out)
		if (err != nil) != (c.want != "") || !strings.Contains(out.String(), c.want) || c.want == "" && strings.Contains(out.String(), "live") {
			t.Errorf("%s: %v\n%s", c.state, err, out.String())
		}
		if c.want != "" && (err.Error() != "lanes: 1 of 1 do not work" || !strings.Contains(out.String(), "ultron lane live demo-app")) {
			t.Errorf("%s: %v, no command in\n%s", c.state, err, out.String())
		}
	}
}

// TestSiteWatchTellsEachItem: a pass too, each verdict once, and one that the
// brain refused half an hour later.
func TestSiteWatchTellsEachItem(t *testing.T) {
	now := time.Now()
	var said []string
	refuse := ""
	items := &itemLives{log: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)), now: func() time.Time { return now },
		told: map[string]api.LiveRequest{}, next: map[string]time.Time{},
		post: func(_ context.Context, id string, r api.LiveRequest) (api.LiveResponse, error) {
			said = append(said, fmt.Sprintf("%s %s %.2s", id, r.Result, r.SHA))
			if id == refuse {
				return api.LiveResponse{}, fmt.Errorf("it has not landed")
			}
			return api.LiveResponse{}, nil
		}}
	w := newSiteWorld(t)
	after := func(what string, minutes int, want string) {
		t.Helper()
		said = nil
		for range minutes {
			looks, err := lookAtSites(w.home, w.now)
			if err != nil || len(looks) != 1 {
				t.Fatal(looks, err)
			}
			items.tell(t.Context(), looks[0])
			now = now.Add(time.Minute)
		}
		if got := strings.Join(said, ", "); got != want {
			t.Fatalf("%s: %q, want %q", what, got, want)
		}
	}
	owed := func(id, head string) lane.Entry { return lane.Entry{Kind: lane.EntryOwed, Head: head, Why: id} }
	w.journal(owed("DEMO-1", commitA), owed("DEMO-2", commitA), sentEntry(commitA), liveEntry(commitA, dlane.LiveRed))
	after("no verdict", 40, "")
	refuse = "DEMO-2"
	w.journal(liveEntry(commitA, dlane.LiveFail))
	after("red", 29, "DEMO-1 fail a1, DEMO-2 fail a1")
	refuse = ""
	after("the brain takes it now", 40, "DEMO-2 fail a1")
	w.journal(owed("DEMO-3", commitB), sentEntry(commitB))
	after("the fix is sent", 40, "")
	w.journal(liveEntry(commitB, dlane.LivePass), owed("DEMO-4", commitA), sentEntry(commitA)) // the next follows at once
	after("green", 40, "DEMO-1 pass b2, DEMO-2 pass b2, DEMO-3 pass b2")
	w.block("")
	after("no live block", 40, "")
}

// TestSiteWatchWithAnOlderBrain: one that knows neither the signal nor the
// route. Both are tried again later, and the loop's own report goes through.
func TestSiteWatchWithAnOlderBrain(t *testing.T) {
	w := newSiteWorld(t)
	w.journal(lane.Entry{Kind: lane.EntryOwed, Head: commitA, Why: "DEMO-1"}, sentEntry(commitA), liveEntry(commitA, dlane.LiveFail))
	var got []string
	brain := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var req api.SignalRequest
		if r.URL.Path == api.SignalsPath {
			_ = json.NewDecoder(r.Body).Decode(&req)
		}
		got = append(got, strings.TrimSpace(r.URL.Path+" "+req.Kind))
		switch {
		case req.Kind == domain.SignalLane:
			fmt.Fprint(rw, `{"count":1,"item_id":"DEMO-7","filed":true,"held":""}`)
		case r.URL.Path == api.SignalsPath:
			http.Error(rw, `{"error":{"code":"invalid_signal","message":"no rule for kind"}}`, http.StatusUnprocessableEntity)
		default:
			http.Error(rw, `{"error":{"code":"forbidden","message":"token class lacks propose"}}`, http.StatusForbidden)
		}
	}))
	defer brain.Close()
	var log bytes.Buffer
	l := slog.New(slog.NewTextHandler(&log, nil))
	site := newSiteWatch(w.home, brain.URL, "ultron", (&brainclient.Client{BaseURL: brain.URL, Token: "edge"}).ItemLive, l)
	for range 20 {
		site.step(t.Context())
	}
	if s := strings.Join(got, ", "); s != "/v1/signals live-failed, /v1/items/DEMO-1/live" {
		t.Errorf("in twenty looks the older brain was asked %s", s)
	}
	if s := log.String(); strings.Count(s, "live_not_told") != 1 || strings.Count(s, "live_signal_failed") != 1 {
		t.Errorf("the log:\n%s", s)
	}
	loop := newLaneWatch(w.home, w.user, brain.URL, "ultron", l)
	loop.Look = func(context.Context) ([]laneLook, error) {
		return []laneLook{{Project: "demo-app", Code: dlane.StopLogin}}, nil
	}
	got = nil
	loop.step(t.Context())
	if s := strings.Join(got, ", "); s != "/v1/signals lane-down" || loop.seen["demo-app"].told != dlane.StopLogin {
		t.Errorf("the loop's report: %s, told %q", s, loop.seen["demo-app"].told)
	}
}

// TestSiteWatchSignalsFirst: a brain that hangs on each item's verdict costs
// ten seconds an item, and the bad send must be on the board before that.
func TestSiteWatchSignalsFirst(t *testing.T) {
	var did []string
	looks := []laneLook{{Project: "demo-app", Code: "check-failed a1a1a1a1a1a1"}, {Project: "demo-open", Open: true}, {Project: "demo-dark", Err: fmt.Errorf("no journal")}, {Project: "demo-two", Code: "unchecked a1a1a1a1a1a1"}}
	watch := &laneWatch{Name: "live", Log: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)), Now: time.Now,
		Look: func(context.Context) ([]laneLook, error) { return looks, nil },
		Each: func(_ context.Context, l laneLook) { did = append(did, "each "+l.Project) },
		Signal: func(_ context.Context, r api.SignalRequest) (string, error) {
			did = append(did, "signal "+r.Fingerprint)
			return "", nil
		}}
	watch.step(t.Context())
	if got, want := strings.Join(did, ", "), "signal demo-app, signal demo-two, each demo-app, each demo-open, each demo-two"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
}
