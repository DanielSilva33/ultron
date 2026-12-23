package searchlog

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

// ErrInvalid: the request is a 400.
var ErrInvalid = errors.New("invalid search log request")

// LogReader reads the log as ultron_ro.
type LogReader interface {
	Searches(ctx context.Context, q domain.SearchLogQuery) ([]api.LoggedSearch, error)
	SearchGroups(ctx context.Context, q domain.SearchLogQuery) ([]api.SearchGroup, error)
	SearchSummary(ctx context.Context, q domain.SearchLogQuery) (api.SearchSummary, error)
}

type Purger interface {
	Purge(ctx context.Context, project string) (searches, gets int64, err error)
}

// Reader answers the log's routes. It works while recording is off.
type Reader struct {
	Log   LogReader
	Purge Purger
	Lost  func() (dropped, failed int64) // nil: nothing is recorded
	Now   func() time.Time
}

// Query is a read as the route takes it; a zero Since is the last week and a
// zero Limit the default.
type Query struct {
	Project    string
	Since      time.Time
	MissedOnly bool
	Limit      int
}

func (r Reader) query(q Query) (domain.SearchLogQuery, error) {
	if _, err := domain.SearchScopes(q.Project); err != nil {
		return domain.SearchLogQuery{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	now := r.Now()
	if q.Since.IsZero() {
		q.Since = now.Add(-api.SearchLogDefaultSince)
	}
	if q.Limit == 0 {
		q.Limit = api.SearchLogDefaultLimit
	}
	if q.Limit < 1 || q.Limit > api.SearchLogMaxLimit {
		return domain.SearchLogQuery{}, fmt.Errorf("%w: limit: want 1-%d", ErrInvalid, api.SearchLogMaxLimit)
	}
	return domain.SearchLogQuery{Project: q.Project, Since: q.Since, Settled: now.Add(-domain.SearchFollow), MissedOnly: q.MissedOnly, Limit: q.Limit}, nil
}

func (r Reader) Searches(ctx context.Context, q Query) (api.LoggedSearches, error) {
	lq, err := r.query(q)
	if err != nil {
		return api.LoggedSearches{}, err
	}
	s, err := r.Log.Searches(ctx, lq)
	return api.LoggedSearches{Searches: s}, err
}

func (r Reader) Groups(ctx context.Context, q Query) (api.SearchGroups, error) {
	lq, err := r.query(q)
	if err != nil {
		return api.SearchGroups{}, err
	}
	g, err := r.Log.SearchGroups(ctx, lq)
	return api.SearchGroups{Groups: g}, err
}

// Summary is the weekly line's numbers in one read.
func (r Reader) Summary(ctx context.Context, q Query) (api.SearchSummary, error) {
	lq, err := r.query(q)
	if err != nil {
		return api.SearchSummary{}, err
	}
	s, err := r.Log.SearchSummary(ctx, lq)
	if err != nil {
		return api.SearchSummary{}, err
	}
	s.Project, s.Since, s.Waiting = lq.Project, lq.Since, s.Searches-s.Opened-s.Missed-s.Aside
	if settled := s.Opened + s.Missed; settled > 0 {
		share := float64(s.Opened) / float64(settled)
		s.OpenedShare = &share
	}
	if r.Lost != nil {
		s.Dropped, s.Failed = r.Lost()
	}
	lq.MissedOnly, lq.Limit = true, api.SearchLogTopMissed
	s.TopMissed, err = r.Log.SearchGroups(ctx, lq)
	return s, err
}

// PurgeProject deletes every logged search and get of one project.
func (r Reader) PurgeProject(ctx context.Context, project string) (api.SearchLogPurged, error) {
	if _, err := domain.SearchScopes(project); err != nil || project == "" {
		return api.SearchLogPurged{}, fmt.Errorf("%w: %w", ErrInvalid, domain.ErrInvalidProject)
	}
	s, g, err := r.Purge.Purge(ctx, project)
	return api.SearchLogPurged{Searches: s, Gets: g}, err
}
