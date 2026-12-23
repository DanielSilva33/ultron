package brainclient

import (
	"context"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
)

// RunsQuery is one /v1/runs page; zero fields are left to the brain.
type RunsQuery struct {
	Project     string
	Session     string
	Live, Stale bool
	Limit       int
}

// ListRuns reads one page of agent runs, newest first; Token must hold the
// read capability.
func (c *Client) ListRuns(ctx context.Context, q RunsQuery) ([]api.AgentRun, error) {
	v := url.Values{}
	if q.Project != "" {
		v.Set("project", q.Project)
	}
	if q.Session != "" {
		v.Set("session", q.Session)
	}
	if q.Live {
		v.Set("live", "1")
	}
	if q.Stale {
		v.Set("stale", "1")
	}
	if q.Limit > 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	var out []api.AgentRun
	if err := c.get(ctx, api.RunsPath, v, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// GetRun reads one run with its cwd, last mark and last tool events.
func (c *Client) GetRun(ctx context.Context, id string) (api.RunDetail, error) {
	var out api.RunDetail
	err := c.get(ctx, api.RunsPath+"/"+url.PathEscape(id), nil, &out)
	return out, err
}

// SessionRuns reads every run of one session, all pages.
func (c *Client) SessionRuns(ctx context.Context, session string) ([]api.AgentRun, error) {
	return c.allRuns(ctx, url.Values{"session": {session}, "limit": {"200"}}, time.Time{})
}

// ItemRuns reads every run of one item, all pages.
func (c *Client) ItemRuns(ctx context.Context, item string) ([]api.AgentRun, error) {
	rs, err := c.allRuns(ctx, url.Values{"q": {item}, "limit": {"200"}}, time.Time{}) // q matches parts of other fields too
	return slices.DeleteFunc(rs, func(r api.AgentRun) bool { return r.Item == nil || *r.Item != item }), err
}

// RunsSince reads every run that started at or after since.
func (c *Client) RunsSince(ctx context.Context, since time.Time) ([]api.AgentRun, error) {
	rs, err := c.allRuns(ctx, url.Values{"limit": {"200"}}, since)
	return slices.DeleteFunc(rs, func(r api.AgentRun) bool { return r.StartedAt.Before(since) }), err
}

// allRuns follows the pages, newest first, until one reaches past since.
func (c *Client) allRuns(ctx context.Context, v url.Values, since time.Time) ([]api.AgentRun, error) {
	var all []api.AgentRun
	for {
		var page []api.AgentRun
		h, err := c.getHeader(ctx, api.RunsPath, v, &page)
		if err != nil {
			return nil, err
		}
		all = append(all, page...)
		next := h.Get(api.NextCursorHeader)
		if next == "" || len(page) == 0 || page[len(page)-1].StartedAt.Before(since) {
			return all, nil
		}
		v.Set("cursor", next)
	}
}

// SessionUsage reads one session's usage per run and model.
func (c *Client) SessionUsage(ctx context.Context, session string) ([]api.UsageBucket, error) {
	var out []api.UsageBucket
	err := c.get(ctx, api.SessionsPath+"/"+url.PathEscape(session)+"/usage", nil, &out)
	return out, err
}

// MeterSteps reads the plan meter's samples joined with usage.
func (c *Client) MeterSteps(ctx context.Context) (api.MeterSteps, error) {
	var out api.MeterSteps
	err := c.get(ctx, api.MeterStepsPath, nil, &out)
	return out, err
}

// WeekSteps is MeterSteps for the 7-day window. A brain from before the
// parameter answers 400.
func (c *Client) WeekSteps(ctx context.Context) (api.MeterSteps, error) {
	var out api.MeterSteps
	err := c.get(ctx, api.MeterStepsPath, url.Values{"window": {strconv.Itoa(api.SevenDayMinutes)}}, &out)
	return out, err
}

// RunStarts reads which subagent runs start before their own events.
func (c *Client) RunStarts(ctx context.Context) (api.RunStarts, error) {
	var out api.RunStarts
	err := c.get(ctx, api.RunStartsPath, nil, &out)
	return out, err
}

// MoveStarts moves run starts; Token must hold the curate capability.
func (c *Client) MoveStarts(ctx context.Context, moves []api.StartMove) (moved int, err error) {
	var out api.StartMovesResponse
	err = c.post(ctx, api.RunStartsPath, api.StartMovesRequest{Moves: moves}, &out)
	return out.Moved, err
}

// Limits reads the latest sample of every meter window.
func (c *Client) Limits(ctx context.Context) (api.Limits, error) {
	var out api.Limits
	err := c.get(ctx, "/v1/limits", nil, &out)
	return out, err
}
