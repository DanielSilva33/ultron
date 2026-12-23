package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	dlane "github.com/DanielSilva33/ultron/internal/domain/lane"
	"github.com/DanielSilva33/ultron/internal/edge/lane"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

// lookAtSites is what the executor found of the newest send of each project
// of lane.json. It asks no site and no brain: the verdict is in the journal.
func lookAtSites(home string, now time.Time) ([]laneLook, error) {
	l, err := config.LoadLane(config.LanePath(home))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var all []laneLook
	for _, p := range l.Slugs() {
		look := laneLook{Project: p}
		if live, err := l.Live(p); err != nil {
			look.Err = err
		} else if live != nil {
			look = siteLook(filepath.Join(l.Root, p), p, now)
		}
		all = append(all, look)
	}
	return all, nil
}

// liveOfLate is how far back an agent that starts tells what it finds.
const liveOfLate = 7 * 24 * time.Hour

func siteLook(dir, project string, now time.Time) laneLook {
	look := laneLook{Project: project}
	l, err := lane.LiveState(dir)
	if err == nil {
		look.Lives, err = lane.LiveItems(dir, now.Add(-liveOfLate))
	}
	if err != nil {
		look.Err = err
		return look
	}
	code := map[dlane.Exit]string{dlane.LiveFail: domain.LiveCheckFailed, dlane.LiveNever: domain.LiveNeverArrived, dlane.LiveUnchecked: domain.LiveUnchecked}[l.State]
	if code != "" && l.Why != "" {
		code = l.Why // the same words: internal/domain/lane/live.go
	}
	if look.Open = l.State != "" && !l.Verdict(); code != "" {
		look.Code = domain.LiveReason(code, l.Head)
		look.Why, look.Err = lane.LiveStatus(dir, project)
	}
	return look
}

// siteLine is what doctor prints of a bad verdict.
func (l laneLook) siteLine() string {
	if l.Err != nil {
		return fmt.Sprintf("lane %s: live: not known: %v", l.Project, l.Err)
	}
	return fmt.Sprintf("lane %s: %s", l.Project, l.Why)
}

type postLive func(ctx context.Context, item string, req api.LiveRequest) (api.LiveResponse, error)

// itemLives tells each item of a send what was found, once a verdict. The
// brain keeps no verdict twice, so what an earlier agent told is told again.
type itemLives struct {
	post postLive
	log  *slog.Logger
	now  func() time.Time
	told map[string]api.LiveRequest
	next map[string]time.Time // after a refusal
}

func (t *itemLives) tell(ctx context.Context, l laneLook) {
	for _, v := range l.Lives {
		id, req := v.Item, api.LiveRequest{SHA: v.Head, Result: string(v.State), At: v.At}
		if t.told[id] == req || t.now().Before(t.next[id]) {
			continue
		}
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		_, err := t.post(ctx, id, req)
		cancel()
		if err != nil {
			t.next[id] = t.now().Add(laneWatchAgain)
			t.log.Warn("live_not_told", "item", id, "error", scanner.OneLine(err.Error(), 300))
			continue
		}
		t.told[id] = req
	}
}

// newSiteWatch tells the board of a send that did not prove itself, and each
// item it carried what was found. post goes with the edge token.
func newSiteWatch(home, brain, project string, post postLive, log *slog.Logger) *laneWatch {
	items := &itemLives{post: post, log: log, now: time.Now, told: map[string]api.LiveRequest{}, next: map[string]time.Time{}}
	return &laneWatch{Name: "live", Home: home, Log: log, Now: time.Now, Every: laneWatchEvery, Signal: laneSignal(home, brain, project, domain.SignalLive), Each: items.tell,
		Look: func(context.Context) ([]laneLook, error) {
			all, err := lookAtSites(home, time.Now())
			if err != nil {
				return nil, err
			}
			return withLeft(home, all), nil
		}}
}
