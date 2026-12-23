package brainclient

import (
	"context"
	"net/url"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
)

// WeekReport counts what the memory holds and took in since a time.
func (c *Client) WeekReport(ctx context.Context, project string, since time.Time) (out api.WeekReport, err error) {
	return out, c.get(ctx, api.WeekReportPath, reportValues(project, "since", since.UTC().Format(time.RFC3339)), &out)
}

// Probe searches for what was indexed on a UTC day.
func (c *Client) Probe(ctx context.Context, project string, day time.Time) (out api.Probe, err error) {
	return out, c.get(ctx, api.ProbePath, reportValues(project, "day", day.UTC().Format(time.DateOnly)), &out)
}

func reportValues(project, param, at string) url.Values {
	v := url.Values{param: {at}}
	if project != "" {
		v.Set("project", project)
	}
	return v
}
