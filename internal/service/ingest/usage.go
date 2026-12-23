package ingest

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

// UsageProjector writes validated usage rows, deduplicated on message id.
type UsageProjector interface {
	ProjectUsage(ctx context.Context, host, hostKind string, rows []domain.UsageRow) (domain.IngestResult, error)
}

const maxTokens = 1e12

// IngestUsage validates the envelope (any error is ErrInvalid), then each row
// on its own: a bad row is reported and skipped.
func (s Service) IngestUsage(ctx context.Context, req api.UsageRequest) (api.UsageResponse, error) {
	switch {
	case !isIdent(req.Host, 64):
		return api.UsageResponse{}, fmt.Errorf("%w: host", ErrInvalid)
	case !hostKinds[req.HostKind]:
		return api.UsageResponse{}, fmt.Errorf("%w: host_kind", ErrInvalid)
	case len(req.Rows) > api.MaxUsageRows:
		return api.UsageResponse{}, fmt.Errorf("%w: too many rows", ErrInvalid)
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	maxTS := now().Add(24 * time.Hour)
	rejected := []api.RejectedLine{}
	var rows []domain.UsageRow
	ctxDropped := 0
	for i, r := range req.Rows {
		row, err := parseUsage(r, maxTS)
		if err != nil {
			rejected = append(rejected, api.RejectedLine{Index: i, Reason: err.Error()})
			continue
		}
		if r.Ctx != nil && row.Ctx == nil {
			ctxDropped++
		}
		rows = append(rows, row)
	}
	if ctxDropped > 0 && s.Log != nil {
		s.Log.Warn("usage_ctx_dropped", "host", req.Host, "count", ctxDropped)
	}
	if len(rows) == 0 {
		return api.UsageResponse{Rejected: rejected}, nil
	}
	res, err := s.U.ProjectUsage(ctx, req.Host, req.HostKind, rows)
	if err != nil {
		return api.UsageResponse{}, err
	}
	if s.Notify != nil && len(res.NewIDs) > 0 && !req.Backfill {
		fresh := make(map[string]bool, len(res.NewIDs))
		for _, id := range res.NewIDs {
			fresh[id] = true
		}
		seen := map[string]bool{}
		runs := make([]string, 0, len(res.NewIDs))
		for _, r := range rows {
			if id := cmp.Or(r.Agent, r.Session); fresh[r.MessageID] && !seen[id] {
				seen[id] = true
				runs = append(runs, id)
			}
		}
		s.Notify.Committed(runs, nil)
	}
	if s.CtxNotify != nil && len(res.Notices) > 0 && !req.Backfill {
		s.CtxNotify.CtxNotices(res.Notices)
	}
	if s.Log != nil {
		for _, n := range res.Notices {
			s.Log.Info("ctx_notice", "session", n.Session, "ctx_tokens", n.Ctx, "threshold", n.Threshold, "backfill", req.Backfill)
		}
	}
	return api.UsageResponse{Accepted: res.Accepted, Duplicate: res.Duplicate, Rejected: rejected}, nil
}

func parseUsage(r api.UsageRow, maxTS time.Time) (domain.UsageRow, error) {
	switch {
	case !isIdent(r.MessageID, 128):
		return domain.UsageRow{}, errors.New("message_id")
	case !isIdent(r.Model, 64):
		return domain.UsageRow{}, errors.New("model")
	case !isIdent(r.Session, 128):
		return domain.UsageRow{}, errors.New("session")
	case r.Agent != "" && !isIdent(r.Agent, 128):
		return domain.UsageRow{}, errors.New("agent")
	case r.Harness != "" && !domain.Harness(r.Harness).Valid():
		return domain.UsageRow{}, errors.New("harness")
	case r.Backend != "" && !domain.Backend(r.Backend).Valid():
		return domain.UsageRow{}, errors.New("backend")
	}
	ts, err := time.Parse(time.RFC3339Nano, r.TS)
	if err != nil || ts.Before(minTS) || ts.After(maxTS) {
		return domain.UsageRow{}, errors.New("ts")
	}
	for _, n := range []int64{r.Input, r.Output, r.CacheCreation, r.CacheRead} {
		if n < 0 || n > maxTokens {
			return domain.UsageRow{}, errors.New("tokens")
		}
	}
	return domain.UsageRow{MessageID: r.MessageID, Model: r.Model, Session: r.Session, Agent: r.Agent,
		Harness: domain.Harness(r.Harness), Backend: domain.Backend(r.Backend), TS: ts.UTC(),
		Input: r.Input, Output: r.Output, CacheCreation: r.CacheCreation, CacheRead: r.CacheRead, CacheSplit: parseSplit(r.CacheSplit, r.CacheCreation),
		Ctx: parseCtx(r.Ctx), HarnessVersion: parseHarnessVersion(r.HarnessVersion)}, nil
}

// parseSplit drops a split out of bounds, or over the row's cache writes
// (it would bill more than was written), never the row.
func parseSplit(c *api.CacheSplit, written int64) *domain.CacheSplit {
	if c == nil || c.W5m < 0 || c.W1h < 0 || c.W5m > maxTokens || c.W1h > maxTokens || c.W5m+c.W1h > written {
		return nil
	}
	return &domain.CacheSplit{W5m: c.W5m, W1h: c.W1h}
}

// parseCtx drops a ctx the brain cannot store, never the row: its token
// counts stand, and ctx_method stays NULL so a later re-ship can fill it.
func parseCtx(c *api.UsageCtx) *domain.Ctx {
	if c == nil {
		return nil
	}
	out := domain.Ctx{Method: domain.CtxMethod(c.Method), N: [...]int64{c.System, c.Tools, c.ClaudeMD, c.Skills,
		c.Lessons, c.FileRead, c.ToolOutput, c.Brief, c.Handback, c.Assistant}, ResolvedPM: c.ResolvedPM}
	if !out.Valid() {
		return nil
	}
	return &out
}

// parseHarnessVersion drops a version the brain cannot store, never the row.
func parseHarnessVersion(v string) string {
	if !domain.ValidHarnessVersion(v) {
		return ""
	}
	return v
}
