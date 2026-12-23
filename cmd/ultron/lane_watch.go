package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/governor"
	"github.com/DanielSilva33/ultron/internal/edge/lane"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

// laneLook is one look at a project's loop. Code is why it is down, "" when
// it is not; Err says that nobody can tell.
type laneLook struct {
	Project, Code, Why string
	Err                error
	Open               bool // no verdict yet: what was told before stands

	Lives []lane.ItemLive // of a site: what the sends of late came to, by item
}

// line is what doctor prints.
func (l laneLook) line() string {
	switch {
	case l.Err != nil:
		return fmt.Sprintf("lane %s: not known: %v", l.Project, l.Err)
	case l.Code == "":
		return fmt.Sprintf("lane %s: ok", l.Project)
	}
	says, command, _ := domain.LaneCure(l.Project, l.Code)
	return fmt.Sprintf("lane %s: down: %s (%s); %s", l.Project, says, l.Why, command)
}

type laneItems func(ctx context.Context, project string) ([]api.Item, error)

// lookAtLanes looks at every project of lane.json. What the operator stopped is not
// down, and neither is one that has nothing to do.
func lookAtLanes(ctx context.Context, home, userHome string, items laneItems, now time.Time) ([]laneLook, error) {
	l, err := config.LoadLane(config.LanePath(home))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	halted := governor.ReadHalt(home) != nil
	var all []laneLook
	for _, p := range l.Slugs() {
		look := laneLook{Project: p}
		live, err := l.Live(p)
		look.Code, look.Why, look.Err = laneDown(ctx, home, filepath.Join(l.Root, p), p, userHome, halted, live != nil || err != nil, items, now)
		all = append(all, look)
	}
	for _, p := range l.Refused() {
		all = append(all, laneLook{Project: p, Err: l.Takes(p)})
	}
	return all, nil
}

// lookAtAllLanes adds the projects that left lane.json: they are not down, and
// the board may still say so.
func lookAtAllLanes(ctx context.Context, home, userHome string, items laneItems, now time.Time) ([]laneLook, error) {
	all, err := lookAtLanes(ctx, home, userHome, items, now)
	if err != nil {
		return nil, err
	}
	dropFalseNotes(home)
	return withLeft(home, all), nil
}

func withLeft(home string, all []laneLook) []laneLook {
	dirs, _ := laneDirs(home)
	for _, l := range all {
		delete(dirs, l.Project)
	}
	for _, p := range slices.Sorted(maps.Keys(dirs)) {
		all = append(all, laneLook{Project: p})
	}
	return all
}

func laneDown(ctx context.Context, home, dir, project, userHome string, halted, live bool, items laneItems, now time.Time) (code, why string, err error) {
	if halted || config.Exists(serviceOff(dir)) { // the operator's word goes before the lane's own
		return "", "", nil
	}
	if code, why, err = lane.OwnStop(dir); err != nil || code != "" {
		return code, why, err
	}
	if his, err := lane.Stopped(dir); err != nil || his != "" {
		return "", "", err
	}
	if alive, err := lane.Living(dir); err != nil || alive {
		return "", "", err
	}
	its, err := items(ctx, project)
	if err != nil {
		return "", "", err
	}
	work, err := lane.Work(dir, its, live, now)
	if err != nil || work == "" {
		return "", "", err
	}
	if !config.Exists((laneService{home: home, userHome: userHome, project: project}).plist()) {
		return domain.LaneNotInstalled, work + " waits", nil
	}
	return domain.LaneNotRunning, work + " waits", nil
}

func brainItems(home, brain string) laneItems {
	return func(ctx context.Context, project string) ([]api.Item, error) {
		c, err := agentClient(home, brain)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		its, _, err := c.Items(ctx, brainclient.ItemsQuery{Project: project})
		return its, err
	}
}

func lanesCheck(ctx context.Context, brain string, out io.Writer) error {
	home, err := config.Home()
	if err != nil {
		return err
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	looks, err := lookAtLanes(ctx, home, userHome, brainItems(home, brain), time.Now())
	if err != nil {
		return fmt.Errorf("lanes: %w", err)
	}
	sites, err := lookAtSites(home, time.Now())
	if err != nil {
		return fmt.Errorf("lanes: %w", err)
	}
	bad := map[string]bool{}
	for _, l := range looks {
		fmt.Fprintln(out, l.line())
		if l.Err != nil || l.Code != "" {
			bad[l.Project] = true
		}
	}
	for _, l := range sites {
		if l.Err != nil || l.Code != "" {
			fmt.Fprintln(out, l.siteLine())
			bad[l.Project] = true
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("lanes: %d of %d do not work", len(bad), len(looks))
	}
	return nil
}

const (
	laneWatchEvery = time.Minute
	// laneWatchTwice: launchd starts one that ended again within a minute.
	laneWatchTwice = 2
	laneWatchAgain = 30 * time.Minute // after the brain took no report
)

// laneWatch tells the board about a loop that is down, once, and takes it
// back when the loop works again. siteWatch is the same for what the site of
// a project was found to be.
type laneWatch struct {
	Name   string // what the log calls it; "" is lane
	Home   string // where what was refused is kept; "" keeps nothing
	Look   func(ctx context.Context) ([]laneLook, error)
	Signal func(ctx context.Context, req api.SignalRequest) (held string, err error) // nil only logs
	Each   func(ctx context.Context, l laneLook)                                     // nil, or called with each look that could be judged
	Log    *slog.Logger
	Now    func() time.Time
	Every  time.Duration

	seen map[string]*laneSeen
	dark map[string]string // why a project, or "" for all, was not judged last
}

type laneSeen struct {
	code  string // what the newest looks say
	looks int    // in a row that say it
	told  string // what the board has; "?" when this process does not know
	next  time.Time
}

func newLaneWatch(home, userHome, brain, project string, log *slog.Logger) *laneWatch {
	w := &laneWatch{Home: home, Log: log, Now: time.Now, Every: laneWatchEvery, Signal: laneSignal(home, brain, project, domain.SignalLane)}
	w.Look = func(ctx context.Context) ([]laneLook, error) {
		return lookAtAllLanes(ctx, home, userHome, brainItems(home, brain), w.Now())
	}
	return w
}

// laneSignal reports to the board of the project that the signal is about.
// board is the agent's --signal, where its own checks go: "" tells nobody.
func laneSignal(home, brain, board, kind string) func(context.Context, api.SignalRequest) (string, error) {
	if board == "" {
		return nil
	}
	return func(ctx context.Context, req api.SignalRequest) (string, error) {
		req.Project, req.Kind = req.Fingerprint, kind
		c, err := agentClient(home, brain)
		if err != nil {
			return "", err
		}
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		res, err := c.Signal(ctx, req)
		return res.Held, err
	}
}

// Run ends only with ctx.
func (w *laneWatch) Run(ctx context.Context) error {
	for {
		w.step(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(w.Every):
		}
	}
}

func (w *laneWatch) step(ctx context.Context) {
	looks, err := w.Look(ctx)
	if w.seen == nil {
		w.seen, w.dark = map[string]*laneSeen{}, map[string]string{}
	}
	if w.unknown("", err) {
		return
	}
	for _, p := range slices.Sorted(maps.Keys(w.seen)) {
		if !slices.ContainsFunc(looks, func(l laneLook) bool { return l.Project == p }) {
			looks = append(looks, laneLook{Project: p}) // it left lane.json and its folder is gone
		}
	}
	var known []laneLook
	for _, l := range looks {
		s := w.seen[l.Project]
		if s == nil {
			s = &laneSeen{told: "?"}
			w.seen[l.Project] = s
		}
		if w.unknown(l.Project, l.Err) {
			continue
		}
		known = append(known, l)
		if l.Open {
			continue
		}
		if s.looks++; l.Code != s.code {
			s.code, s.looks = l.Code, 1
		}
		// Its own stop is sure at once; no executor may be one that starts.
		if s.code == s.told || (s.code == domain.LaneNotRunning || s.code == domain.LaneNotInstalled) && s.looks < laneWatchTwice {
			continue
		}
		if now := w.Now(); !now.Before(s.next) {
			if !w.tell(ctx, l, s) {
				s.next = now.Add(laneWatchAgain)
			}
		}
	}
	for _, l := range known { // after every signal: it may wait for the brain, item by item
		if w.Each != nil {
			w.Each(ctx, l)
		}
	}
}

// unknown logs why nobody can judge a loop, once for each reason in a row.
func (w *laneWatch) unknown(project string, err error) bool {
	if err == nil {
		delete(w.dark, project)
		return false
	}
	if why := scanner.OneLine(err.Error(), 300); w.dark[project] != why {
		w.dark[project] = why
		w.Log.Warn(w.name()+"_not_known", "project", project, "error", why)
	}
	return true
}

// tell brings the board to s.code. One reason after another closes the item
// of the first: an item's words are of the day it was filed.
func (w *laneWatch) tell(ctx context.Context, l laneLook, s *laneSeen) (took bool) {
	if l.Code != "" {
		w.Log.Warn(w.name()+"_down", "project", l.Project, "reason", l.Code, "why", scanner.OneLine(l.Why, 300))
	}
	if w.Signal == nil {
		s.told = l.Code
		return true
	}
	defer func() {
		if took {
			w.refused(l.Project, "")
		}
	}()
	if l.Code == "" || s.told != "?" && s.told != "" {
		if _, err := w.Signal(ctx, api.SignalRequest{Fingerprint: l.Project, Over: true}); err != nil {
			return w.failed(l, err)
		}
		if s.told = ""; l.Code == "" {
			w.Log.Info(w.name()+"_ok", "project", l.Project)
			return true
		}
	}
	held, err := w.Signal(ctx, api.SignalRequest{Fingerprint: l.Project, Reason: l.Code})
	if err == nil && (held == domain.HeldCap || held == domain.HeldQuota || held == domain.HeldRuleOff) {
		err = errors.New("the board has no room for it: " + held)
	}
	if err != nil {
		return w.failed(l, err)
	}
	s.told = l.Code
	return true
}

func (w *laneWatch) failed(l laneLook, err error) bool {
	if why := scanner.OneLine(err.Error(), 300); w.refused(l.Project, why) {
		w.Log.Warn(w.name()+"_signal_failed", "project", l.Project, "error", why)
	}
	return false
}

// refused keeps why a project's signal was not taken, "" when it was, and
// says whether that is new today (UTC). The file outlasts the agent, which
// starts many times a day; one that cannot be read or written logs once more.
func (w *laneWatch) refused(project, why string) (news bool) {
	if w.Home == "" {
		return true
	}
	path := filepath.Join(w.Home, "state", w.name()+"-refused.json")
	all := map[string]string{}
	if text, err := config.ReadSecret(path); err == nil && json.Unmarshal([]byte(text), &all) != nil || all == nil {
		all = map[string]string{}
	}
	is := ""
	if why != "" {
		is = w.Now().UTC().Format(time.DateOnly) + " " + why
	}
	if all[project] == is {
		return false
	}
	if all[project] = is; is == "" {
		delete(all, project)
	}
	b, err := json.Marshal(all)
	if err == nil {
		err = config.WriteSecret(path, b)
	}
	if err != nil {
		w.Log.Debug("refusals_not_kept", "error", scanner.OneLine(err.Error(), 300))
	}
	return true
}

func (w *laneWatch) name() string { return or(w.Name, "lane") }
