package brainclient

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
)

// ListProjects reads the brain's project registry; Token must hold the read
// capability (agent or operator).
func (c *Client) ListProjects(ctx context.Context) ([]api.Project, error) {
	var out api.ProjectList
	err := c.get(ctx, api.ProjectsPath, nil, &out)
	return out.Projects, err
}

// get sends one authenticated read and decodes a 200 body into out; any other
// status becomes an error carrying the brain's error envelope when present.
func (c *Client) get(ctx context.Context, path string, query url.Values, out any) error {
	_, err := c.getHeader(ctx, path, query, out)
	return err
}

// getHeader is get that also returns the response headers of a 200.
func (c *Client) getHeader(ctx context.Context, path string, query url.Values, out any) (http.Header, error) {
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	hr, err := c.request(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.client(10 * time.Second).Do(hr)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusOK {
		return resp.Header, json.Unmarshal(b, out)
	}
	var e struct {
		Error api.ErrorDetail `json:"error"`
	}
	if json.Unmarshal(b, &e) == nil && e.Error.Code != "" {
		return nil, &StatusError{resp.StatusCode, fmt.Sprintf("brain: %s: %s: %s", resp.Status, e.Error.Code, e.Error.Message), e.Error.Code, e.Error.Message}
	}
	return nil, &StatusError{Status: resp.StatusCode, msg: "brain: " + resp.Status}
}
