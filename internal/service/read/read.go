// Package read serves the brain's read API: it validates queries, sets the
// time windows and assembles views from the read-only store.
package read

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

// Store reads projections. Implementations act as ultron_ro.
type Store interface {
	Projects(ctx context.Context, w api.ProjectWindow, limit int) ([]api.ProjectSummary, error)
	Project(ctx context.Context, slug string, w api.ProjectWindow) (api.ProjectSummary, bool, error)
	Sessions(ctx context.Context, slug string, limit int) ([]api.Session, error)
	ToolRuns(ctx context.Context, slug string, limit int) ([]api.ToolRun, error)
	Runs(ctx context.Context, f api.RunFilter) ([]api.AgentRun, error)
	UsageByDay(ctx context.Context, since time.Time) (map[string]api.Tokens, error)
	Limits(ctx context.Context, now time.Time) (api.Limits, error)
	RunDetail(ctx context.Context, id string, events int) (api.RunDetail, bool, error)
	SessionUsage(ctx context.Context, session string) ([]api.UsageBucket, error)
	MeterSamples(ctx context.Context, m domain.Meter, minutes int, since time.Time, max int) ([]domain.LimitSample, error)
	MeterUsage(ctx context.Context, cuts []time.Time) ([]api.MeterBucket, error)
}

var (
	// ErrInvalid wraps a query error; the request is a 400.
	ErrInvalid = errors.New("invalid query")
	// ErrNotFound: the request is a 404.
	ErrNotFound = errors.New("not found")
)

// LiveWindow: an open run unseen for longer is stale, not live.
const LiveWindow = 30 * time.Minute

const (
	DefaultLimit   = 50
	MaxRunLimit    = 200
	MaxListLimit   = 500
	MaxProjects    = 1000 // the CLI lists every project in one call
	detailRows     = 50
	cardEvents     = 5
	spendDays      = 7
	maxQueryText   = 64
	maxProjectSlug = 128
)

// Statuses are the run statuses the projector and the reaper write.
var Statuses = map[string]bool{"running": true, "idle": true, "done": true, "limit_hit": true, "failed": true, "killed": true}

type Service struct {
	Store Store
	Now   func() time.Time
	// StaleAfter and StaleOpenToolAfter match the reaper's windows; zero
	// means domain.DefaultReapAfter and domain.DefaultReapOpenToolAfter.
	StaleAfter, StaleOpenToolAfter time.Duration
	// Promotions overrides domain.PlanPromotions (tests).
	Promotions []domain.PlanPromotion
}

// KilledWindow bounds the killed runs stale=1 lists, by ended_at.
const KilledWindow = 24 * time.Hour

func (s Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s Service) window() api.ProjectWindow {
	now := s.now()
	day := now.Truncate(24 * time.Hour)
	return api.ProjectWindow{LiveSince: now.Add(-LiveWindow), DayStart: day, WeekStart: day.AddDate(0, 0, -(spendDays - 1))}
}

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// limit applies the default (0) and the cap.
func limit(n, max int) (int, error) {
	switch {
	case n == 0:
		return min(DefaultLimit, max), nil
	case n < 0 || n > max:
		return 0, invalid("limit must be 1..%d", max)
	}
	return n, nil
}

// Projects defaults to the cap, not DefaultLimit: the CLI reads one page.
func (s Service) Projects(ctx context.Context, n int) ([]api.ProjectSummary, error) {
	if n == 0 {
		n = MaxProjects
	}
	n, err := limit(n, MaxProjects)
	if err != nil {
		return nil, err
	}
	return s.Store.Projects(ctx, s.window(), n)
}

func (s Service) Project(ctx context.Context, slug string) (api.ProjectDetail, error) {
	if !validSlug(slug) {
		return api.ProjectDetail{}, invalid("project slug")
	}
	p, ok, err := s.Store.Project(ctx, slug, s.window())
	if err != nil {
		return api.ProjectDetail{}, err
	}
	if !ok {
		return api.ProjectDetail{}, ErrNotFound
	}
	d := api.ProjectDetail{Project: p}
	if d.Sessions, err = s.Store.Sessions(ctx, slug, detailRows); err != nil {
		return api.ProjectDetail{}, err
	}
	if d.ToolRuns, err = s.Store.ToolRuns(ctx, slug, detailRows); err != nil {
		return api.ProjectDetail{}, err
	}
	return d, nil
}

// SessionUsage is one session's usage per run, model and prompt size; a
// session with no call is an empty list.
func (s Service) SessionUsage(ctx context.Context, id string) ([]api.UsageBucket, error) {
	if !validIdent(id, 128) {
		return nil, invalid("session id")
	}
	return s.Store.SessionUsage(ctx, id)
}

// Run is one run with what a resume card needs: cwd, last mark, last events.
func (s Service) Run(ctx context.Context, id string) (api.RunDetail, error) {
	if !validIdent(id, 128) {
		return api.RunDetail{}, invalid("run id")
	}
	d, ok, err := s.Store.RunDetail(ctx, id, cardEvents)
	if err == nil && !ok {
		err = ErrNotFound
	}
	return d, err
}

// RunQuery is /v1/runs as parsed by the transport, not yet validated.
type RunQuery struct {
	Project, Status, Model, Q, Cursor string
	Session                           string
	Live, Stale                       bool
	Limit                             int
}

// Runs returns one page and the cursor of the next, empty on the last page.
func (s Service) Runs(ctx context.Context, q RunQuery) ([]api.AgentRun, string, error) {
	f := api.RunFilter{Project: q.Project, Session: q.Session, Status: q.Status, Model: q.Model, Q: strings.TrimSpace(q.Q)}
	var err error
	if f.Limit, err = limit(q.Limit, MaxRunLimit); err != nil {
		return nil, "", err
	}
	switch {
	case f.Project != "" && !validSlug(f.Project):
		return nil, "", invalid("project")
	case f.Session != "" && !validIdent(f.Session, 128):
		return nil, "", invalid("session")
	case f.Status != "" && !Statuses[f.Status]:
		return nil, "", invalid("status must be one of running, idle, done, limit_hit, failed, killed")
	case f.Model != "" && !validIdent(f.Model, 64):
		return nil, "", invalid("model")
	case len(f.Q) > maxQueryText || !validText(f.Q):
		return nil, "", invalid("q must be at most %d characters of text", maxQueryText)
	}
	switch {
	case q.Live && q.Stale:
		return nil, "", invalid("live and stale are exclusive")
	case q.Live:
		since := s.now().Add(-LiveWindow)
		f.LiveSince = &since
	case q.Stale:
		after, openTool := s.StaleAfter, s.StaleOpenToolAfter
		if after <= 0 {
			after = domain.DefaultReapAfter
		}
		if openTool <= 0 {
			openTool = domain.DefaultReapOpenToolAfter
		}
		now := s.now()
		f.Stale = &api.StaleCutoffs{Quiet: now.Add(-after), OpenTool: now.Add(-openTool), KilledSince: now.Add(-KilledWindow)}
	}
	if q.Cursor != "" {
		c, err := decodeCursor(q.Cursor)
		if err != nil {
			return nil, "", invalid("cursor")
		}
		f.After = &c
	}
	runs, err := s.Store.Runs(ctx, f)
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(runs) == f.Limit {
		last := runs[len(runs)-1]
		next = encodeCursor(api.RunCursor{StartedAt: last.StartedAt, ID: last.ID})
	}
	return runs, next, nil
}

// Limits is the latest sample of every (meter, window) as of now.
func (s Service) Limits(ctx context.Context) (api.Limits, error) { return s.Store.Limits(ctx, s.now()) }

// Spend reports tokens per UTC day for the last 7 days. USD stays null until
// a price table exists.
func (s Service) Spend(ctx context.Context) (api.SpendSummary, error) {
	w := s.window()
	byDay, err := s.Store.UsageByDay(ctx, w.WeekStart)
	if err != nil {
		return api.SpendSummary{}, err
	}
	out := api.SpendSummary{Daily: make([]api.SpendDay, 0, spendDays)}
	for i := range spendDays {
		day := w.WeekStart.AddDate(0, 0, i).Format(time.DateOnly)
		t := byDay[day]
		out.Daily = append(out.Daily, api.SpendDay{Day: day, Tokens: t})
		out.WeekTokens = add(out.WeekTokens, t)
	}
	out.TodayTokens = out.Daily[spendDays-1].Tokens
	return out, nil
}

func add(a, b api.Tokens) api.Tokens {
	return api.Tokens{Input: a.Input + b.Input, Output: a.Output + b.Output,
		CacheRead: a.CacheRead + b.CacheRead, CacheWrite: a.CacheWrite + b.CacheWrite}
}

func encodeCursor(c api.RunCursor) string {
	return base64.RawURLEncoding.EncodeToString([]byte(c.StartedAt.UTC().Format(time.RFC3339Nano) + "|" + c.ID))
}

func decodeCursor(s string) (api.RunCursor, error) {
	if len(s) > 256 {
		return api.RunCursor{}, errors.New("too long")
	}
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return api.RunCursor{}, err
	}
	ts, id, ok := strings.Cut(string(b), "|")
	if !ok || !validIdent(id, 128) {
		return api.RunCursor{}, errors.New("shape")
	}
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return api.RunCursor{}, err
	}
	return api.RunCursor{StartedAt: t, ID: id}, nil
}

// validSlug mirrors ingest: one line of text, no '/'.
func validSlug(s string) bool {
	return s != "" && len(s) <= maxProjectSlug && validText(s) && !strings.ContainsRune(s, '/')
}

// validIdent mirrors the edge's ident charset.
func validIdent(s string, max int) bool {
	if s == "" || len(s) > max {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._-:[]@/", r)) {
			return false
		}
	}
	return true
}

// validText mirrors ingest's isText: no C0 or C1 control.
func validText(s string) bool {
	return utf8.ValidString(s) && !scanner.HasControl(s)
}
