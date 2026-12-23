package governor

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
)

// Reads is the part of brainclient the writer uses; its token holds the
// read capability.
type Reads interface {
	ListRuns(ctx context.Context, q brainclient.RunsQuery) ([]api.AgentRun, error)
	Items(ctx context.Context, q brainclient.ItemsQuery) ([]api.Item, string, error)
}

// Writer keeps the state file current. It never stops the edge agent: a
// source it cannot read becomes a nil section, and a state it cannot
// write goes stale, which the hook reads as allow.
type Writer struct {
	Path string
	// Brain is asked on every pass, so a token minted later is picked up;
	// nil means the brain cannot be asked.
	Brain func() Reads
	Meter func() *Meter
	Log   *slog.Logger
	Poll  time.Duration    // zero means 5 s
	Now   func() time.Time // zero means time.Now

	lastErr string
	live    []string // the agents of the last pass, sorted
	done    []Agent
	doneAt  time.Time

	projects   []string // the projects with items, read once a minute
	projectsAt time.Time
}

// workedStates: an item is claimed once and then moves on; its reviewers
// and fix rounds start in the later states.
var workedStates = []domain.ItemState{domain.ItemRunning, domain.ItemReview, domain.ItemLanding, domain.ItemWatching, domain.ItemBlocked}

// recentRuns bounds the list the finished agents are taken from.
const recentRuns = 50

const brainTimeout = 3 * time.Second

// Run writes until ctx ends and returns nil.
func (w *Writer) Run(ctx context.Context) error {
	poll := w.Poll
	if poll == 0 {
		poll = 5 * time.Second
	}
	for {
		w.report(w.Pass(ctx))
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(poll):
		}
	}
}

// report logs a failure when it starts, changes or ends, not on every pass.
func (w *Writer) report(err error) {
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	if msg == w.lastErr || w.Log == nil {
		w.lastErr = msg
		return
	}
	w.lastErr = msg
	if msg == "" {
		w.Log.Info("governor_state_ok")
		return
	}
	w.Log.Warn("governor_state_partial", "error", msg)
}

// Pass writes one state. The error names what was left out; the file is
// written anyway unless the write itself failed.
func (w *Writer) Pass(ctx context.Context) error {
	now := time.Now
	if w.Now != nil {
		now = w.Now
	}
	st := State{WrittenAt: now()}
	if w.Meter != nil {
		st.Meter = w.Meter()
	}
	board, err := w.board(ctx, st.WrittenAt)
	st.Board = board
	return errors.Join(err, Write(w.Path, st), trimLedger(filepath.Join(filepath.Dir(w.Path), ledgerName), st.WrittenAt))
}

func (w *Writer) board(ctx context.Context, now time.Time) (*Board, error) {
	if w.Brain == nil {
		return nil, errors.New("board: no brain")
	}
	c := w.Brain()
	if c == nil {
		return nil, errors.New("board: the brain cannot be asked")
	}
	ctx, cancel := context.WithTimeout(ctx, brainTimeout)
	defer cancel()
	runs, err := c.ListRuns(ctx, brainclient.RunsQuery{Live: true})
	if err != nil {
		return nil, errors.New("board: live runs could not be read")
	}
	b := &Board{Agents: agents(runs, true), Items: []string{}}
	for _, state := range workedStates {
		items, cut, err := c.Items(ctx, brainclient.ItemsQuery{State: string(state)})
		if err != nil {
			return nil, fmt.Errorf("board: %s items could not be read", state)
		}
		if cut != "" {
			// A partial list would refuse the items it left out.
			return nil, fmt.Errorf("board: the list of %s items was cut", state)
		}
		for _, it := range items {
			b.Items = append(b.Items, it.ID)
		}
	}
	slices.Sort(b.Items)
	if w.projectsAt.IsZero() || now.Sub(w.projectsAt) >= time.Minute {
		// A cut list only leaves a project out, which allows.
		items, _, err := c.Items(ctx, brainclient.ItemsQuery{})
		if err != nil {
			return nil, errors.New("board: items could not be read")
		}
		w.projects, w.projectsAt = Projects(items), now
	}
	b.Projects = w.projects

	// The list of recent runs is the dear read, and it changes when a run
	// leaves the live list.
	live := make([]string, 0, len(b.Agents))
	for _, a := range b.Agents {
		live = append(live, a.ID)
	}
	slices.Sort(live)
	if w.doneAt.IsZero() || now.Sub(w.doneAt) >= time.Minute || !slices.Equal(live, w.live) {
		recent, rerr := c.ListRuns(ctx, brainclient.RunsQuery{Limit: recentRuns})
		if rerr != nil {
			err = errors.New("board: finished runs could not be read")
		} else {
			w.done, w.doneAt, w.live = agents(recent, false), now, live
		}
	}
	b.Done = w.done
	return b, err
}

// Projects are the slugs that have an item, sorted.
func Projects(items []api.Item) []string {
	var out []string
	for _, it := range items {
		if it.ProjectSlug != "" {
			out = append(out, it.ProjectSlug)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// agents are the subagent runs among runs: the open ones or the ended ones.
func agents(runs []api.AgentRun, open bool) []Agent {
	out := []Agent{}
	for _, r := range runs {
		if r.Kind != "subagent" || r.ID == "" || (r.EndedAt == nil) != open {
			continue
		}
		a := Agent{ID: r.ID, StartedAt: r.StartedAt, EndedAt: r.EndedAt}
		if r.Item != nil {
			a.Item = *r.Item
		}
		out = append(out, a)
	}
	return out
}
