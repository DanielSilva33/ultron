package brainclient

import (
	"context"
	"net/url"
	"strconv"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
)

// Search runs the fused search; any token class may call it.
func (c *Client) Search(ctx context.Context, req api.SearchRequest) (api.SearchResponse, error) {
	var out api.SearchResponse
	return out, c.post(ctx, api.SearchPath, req, &out)
}

// Get reads one search result whole.
func (c *Client) Get(ctx context.Context, req api.GetRequest) (api.GetResponse, error) {
	var out api.GetResponse
	return out, c.post(ctx, api.SearchGetPath, req, &out)
}

// SearchLogQuery is one read of the search log; zero fields are left to the
// brain. No project needs the curate capability.
type SearchLogQuery struct {
	Project string
	Since   time.Time
	Missed  bool // groups only
	Limit   int  // not the summary
}

func (q SearchLogQuery) values() url.Values {
	v := url.Values{}
	if q.Project != "" {
		v.Set("project", q.Project)
	}
	if !q.Since.IsZero() {
		v.Set("since", q.Since.UTC().Format(time.RFC3339))
	}
	if q.Missed {
		v.Set("missed", "1")
	}
	if q.Limit > 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	return v
}

// Searches lists logged searches, newest first.
func (c *Client) Searches(ctx context.Context, q SearchLogQuery) (out api.LoggedSearches, err error) {
	return out, c.get(ctx, api.SearchLogPath, q.values(), &out)
}

// SearchGroups lists near-equal queries, the most missed first.
func (c *Client) SearchGroups(ctx context.Context, q SearchLogQuery) (out api.SearchGroups, err error) {
	return out, c.get(ctx, api.SearchLogGroupsPath, q.values(), &out)
}

// SearchSummary reads the weekly line's numbers.
func (c *Client) SearchSummary(ctx context.Context, q SearchLogQuery) (out api.SearchSummary, err error) {
	return out, c.get(ctx, api.SearchLogSummaryPath, q.values(), &out)
}

// PurgeSearches deletes one project's logged searches and gets.
func (c *Client) PurgeSearches(ctx context.Context, project string) (out api.SearchLogPurged, err error) {
	return out, c.post(ctx, api.SearchLogPurgePath, api.SearchLogPurgeRequest{Project: project}, &out)
}
