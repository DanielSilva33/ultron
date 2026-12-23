package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	dlane "github.com/DanielSilva33/ultron/internal/domain/lane"
)

// TestALaneSignalNamesItsProject: the item belongs on the board of the
// project whose loop is down, not on the one the doctor checks go to.
func TestALaneSignalNamesItsProject(t *testing.T) {
	w := newServiceWorld(t)
	var got []string
	brain := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var req api.SignalRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		got = append(got, req.Kind+" "+req.Project+" "+req.Fingerprint)
		fmt.Fprint(rw, `{"count":1,"item_id":"DEMO-7","filed":true,"held":""}`)
	}))
	defer brain.Close()
	l := slog.New(slog.NewTextHandler(new(bytes.Buffer), nil))
	look := func(context.Context) ([]laneLook, error) {
		return []laneLook{{Project: "demo-app", Code: dlane.StopLogin}}, nil
	}
	loop, site := newLaneWatch(w.home, w.user, brain.URL, "ultron", l), newSiteWatch(w.home, brain.URL, "ultron", noPost, l)
	if loop.Home != w.home || site.Home != w.home {
		t.Errorf("a watch keeps no refusal: %q, %q", loop.Home, site.Home)
	}
	loop.Look, site.Look = look, look
	loop.step(t.Context())
	site.step(t.Context())
	if s := strings.Join(got, ", "); s != "lane-down demo-app demo-app, live-failed demo-app demo-app" {
		t.Errorf("the brain was told %q", s)
	}
	if newLaneWatch(w.home, w.user, brain.URL, "", l).Signal != nil {
		t.Error("with no --signal the watch still tells the board")
	}
}

// TestTheSameRefusalIsLoggedOnceADay, however often the agent starts.
func TestTheSameRefusalIsLoggedOnceADay(t *testing.T) {
	home, now, answer := t.TempDir(), time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC), "project is not known"
	start := func(name string) (lines int) {
		var log bytes.Buffer
		w := &laneWatch{Name: name, Home: home, Log: slog.New(slog.NewTextHandler(&log, nil)), Now: func() time.Time { return now },
			Look: func(context.Context) ([]laneLook, error) {
				return []laneLook{{Project: "demo-app"}, {Project: "demo-two"}}, nil
			},
			Signal: func(context.Context, api.SignalRequest) (string, error) {
				if answer == "" {
					return "", nil
				}
				return "", fmt.Errorf("brain: 422: %s", answer)
			}}
		for range 3 {
			w.step(t.Context())
			now = now.Add(laneWatchAgain)
		}
		return strings.Count(log.String(), "_signal_failed")
	}
	for _, c := range []struct {
		when, name, answer string
		after              time.Duration
		want               int
	}{
		{"the first start", "", "project is not known", 0, 2},
		{"the next start", "", "project is not known", 0, 0},
		{"the watch of the sites", "live", "project is not known", 0, 2},
		{"another reason", "", "no rule for kind", 0, 2},
		{"it was taken", "", "", 0, 0},
		{"refused again after that", "", "no rule for kind", 0, 2},
		{"the next day", "", "no rule for kind", 24 * time.Hour, 2},
	} {
		now, answer = now.Add(c.after), c.answer
		if n := start(c.name); n != c.want {
			t.Errorf("%s: %d lines, want %d", c.when, n, c.want)
		}
	}
}
