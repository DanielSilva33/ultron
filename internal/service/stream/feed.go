package stream

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

// Loader reads the current state of what a commit touched (as ultron_ro).
type Loader interface {
	RunsByID(ctx context.Context, ids []string) ([]api.AgentRun, error)
	ToolRunsByID(ctx context.Context, ids []string) ([]api.ToolRun, error)
	Limits(ctx context.Context, now time.Time) (api.Limits, error)
}

const (
	maxPending   = 4096
	maxAnnounced = 10000
	loadTimeout  = 5 * time.Second
)

// Feed turns commit notices into stream events. Committed only records ids
// and wakes the worker, so ingest never waits on a query or a client; bursts
// coalesce into one load.
type Feed struct {
	hub  *Hub
	load Loader
	log  *slog.Logger
	now  func() time.Time

	mu        sync.Mutex
	runs      map[string]struct{}
	tools     map[string]struct{}
	overflow  int
	limits    bool
	notices   []domain.CtxNotice
	wake      chan struct{}
	announced map[string]string // run id -> status sent in run.finished ("" none); worker goroutine only
}

func NewFeed(hub *Hub, load Loader, log *slog.Logger) *Feed {
	return &Feed{hub: hub, load: load, log: log, now: time.Now,
		runs: map[string]struct{}{}, tools: map[string]struct{}{}, wake: make(chan struct{}, 1),
		announced: map[string]string{}}
}

// Committed records the runs and finished tool events of one commit.
func (f *Feed) Committed(runs, toolEvents []string) {
	f.mu.Lock()
	for _, id := range runs {
		f.addLocked(f.runs, id)
	}
	for _, id := range toolEvents {
		f.addLocked(f.tools, id)
	}
	f.mu.Unlock()
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

func (f *Feed) addLocked(m map[string]struct{}, id string) {
	if len(f.runs)+len(f.tools) >= maxPending {
		f.overflow++
		return
	}
	m[id] = struct{}{}
}

// LimitsChanged records that the latest sample of some (meter, window) moved.
func (f *Feed) LimitsChanged() {
	f.mu.Lock()
	f.limits = true
	f.mu.Unlock()
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

// CtxNotices records main-session context crossings; each goes out as a
// tool.finished frame so the existing feed shows it.
func (f *Feed) CtxNotices(ns []domain.CtxNotice) {
	f.mu.Lock()
	for _, n := range ns {
		if len(f.notices) >= maxPending {
			f.overflow++
			continue
		}
		f.notices = append(f.notices, n)
	}
	f.mu.Unlock()
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

// ItemChanged tells every open page that an item moved.
func (f *Feed) ItemChanged(id, project string) {
	f.publish(api.ItemChangedEvent{Type: api.EventItemChanged, At: f.now().UTC(), ItemID: id, ProjectSlug: project})
}

// Run is the worker; it returns when ctx ends.
func (f *Feed) Run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-f.wake:
		}
		f.mu.Lock()
		runs, tools, overflow, limits, notices := keys(f.runs), keys(f.tools), f.overflow, f.limits, f.notices
		clear(f.runs)
		clear(f.tools)
		f.overflow, f.limits, f.notices = 0, false, nil
		f.mu.Unlock()
		if overflow > 0 {
			f.log.Warn("stream_backlog_overflow", "dropped_ids", overflow)
		}
		if f.hub.Len() == 0 {
			continue
		}
		f.flush(ctx, runs, tools, limits)
		f.flushNotices(ctx, notices)
	}
}

// flushNotices names each notice's project from its main run (run id ==
// session id); a session the hook never saw has none.
func (f *Feed) flushNotices(ctx context.Context, ns []domain.CtxNotice) {
	if len(ns) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, loadTimeout)
	defer cancel()
	ids := make([]string, 0, len(ns))
	for _, n := range ns {
		ids = append(ids, n.Session)
	}
	slug := map[string]string{}
	runs, err := f.load.RunsByID(ctx, ids)
	if err != nil {
		f.log.Error("stream_load_runs", "error", err.Error())
	}
	for _, r := range runs {
		slug[r.ID] = r.ProjectSlug
	}
	at := f.now().UTC()
	for _, n := range ns {
		tool, head, run := "context", domain.CtxNoticeText(n.Session, n.Ctx, n.Threshold), n.Session
		f.publish(api.ToolFinishedEvent{Type: api.EventToolFinished, At: at, ToolRun: api.ToolRun{
			ID: "ctx:" + n.MessageID, RunID: &run, ProjectSlug: cmp.Or(slug[n.Session], "-"), Tool: &tool, CmdHead: &head,
			StartedAt: n.TS, FinishedAt: n.TS}})
	}
}

func (f *Feed) flush(ctx context.Context, runIDs, toolIDs []string, limits bool) {
	ctx, cancel := context.WithTimeout(ctx, loadTimeout)
	defer cancel()
	at := f.now().UTC()
	if len(runIDs) > 0 {
		runs, err := f.load.RunsByID(ctx, runIDs)
		if err != nil {
			f.log.Error("stream_load_runs", "error", err.Error())
		}
		slices.SortFunc(runs, func(a, b api.AgentRun) int { return a.StartedAt.Compare(b.StartedAt) })
		for _, r := range runs {
			f.publishRun(at, r)
		}
	}
	if len(toolIDs) > 0 {
		tools, err := f.load.ToolRunsByID(ctx, toolIDs)
		if err != nil {
			f.log.Error("stream_load_tools", "error", err.Error())
		}
		slices.SortFunc(tools, func(a, b api.ToolRun) int { return a.FinishedAt.Compare(b.FinishedAt) })
		for _, t := range tools {
			f.publish(api.ToolFinishedEvent{Type: api.EventToolFinished, At: at, ToolRun: t})
		}
	}
	if limits {
		l, err := f.load.Limits(ctx, at)
		if err != nil {
			f.log.Error("stream_load_limits", "error", err.Error())
			return
		}
		f.publish(api.LimitsUpdatedEvent{Type: api.EventLimitsUpdated, At: at, Limits: l})
	}
}

var finished = map[string]bool{"done": true, "limit_hit": true, "failed": true, "killed": true}

// publishRun sends run.started the first time this process sees a run, then
// run.progress, and run.finished once it ends. A finished id stays known so a
// later commit (usage lags behind Stop) is progress only, until the run is
// open again or its final status changes (killed, then a late SubagentStop).
func (f *Feed) publishRun(at time.Time, r api.AgentRun) {
	if _, seen := f.announced[r.ID]; seen {
		f.publish(api.RunProgressEvent{Type: api.EventRunProgress, At: at, RunID: r.ID, Status: r.Status,
			Tokens: r.Tokens, CostUSD: r.CostUSD, ToolCalls: r.ToolCalls, ToolDenied: r.ToolDenied, LastSeen: r.LastSeen})
	} else {
		if len(f.announced) >= maxAnnounced {
			clear(f.announced)
		}
		f.announced[r.ID] = ""
		f.publish(api.RunStartedEvent{Type: api.EventRunStarted, At: at, Run: r})
	}
	if r.EndedAt == nil {
		f.announced[r.ID] = "" // a killed run revived by a newer event
	}
	if r.EndedAt != nil && finished[r.Status] && f.announced[r.ID] != r.Status {
		f.announced[r.ID] = r.Status
		f.publish(api.RunFinishedEvent{Type: api.EventRunFinished, At: at, RunID: r.ID, Status: r.Status, EndedAt: *r.EndedAt})
	}
}

func (f *Feed) publish(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		f.log.Error("stream_encode", "error", err.Error())
		return
	}
	f.hub.Publish(b)
}

func keys(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
