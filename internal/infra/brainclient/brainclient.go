// Package brainclient ships spool files to the brain's ingest API. `ultron
// ingest` uses it now; the shipper reuses ShipFile.
package brainclient

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/DanielSilva33/ultron/internal/api"
)

// maxBatchBytes keeps a request well under the brain's 1 MiB body cap even
// when JSON escaping grows every line.
const maxBatchBytes = 256 << 10

type Client struct {
	BaseURL  string
	Token    string
	Host     string
	HostKind string
	HTTP     *http.Client
	As       string // X-Ultron-Client, "" for ultron-cli
	Backfill bool   // mark usage batches historical (ultron backfill)
	// SearchLog lets the brain log this client's searches and gets
	// (api.SearchLogHeader); "" keeps them out. Session is where they run.
	SearchLog, Session string
}

// GapError is the brain's 409: resend from Cursor.
type GapError struct{ Cursor int64 }

func (e *GapError) Error() string { return fmt.Sprintf("cursor gap: brain is at byte %d", e.Cursor) }

// StatusError is any non-200 answer the brain gave that is not a cursor gap.
type StatusError struct {
	Status int
	msg    string
	// Code and Message are the brain's own error, "" when it sent none.
	Code, Message string
}

func (e *StatusError) Error() string { return e.msg }

// Stats sums every batch of one ShipFile call.
type Stats struct {
	Batches, Lines, Accepted, Duplicate, Rejected int
	Cursor                                        int64
}

// ShipFile sends the complete lines of path from byte offset from. A trailing
// line without a newline is still being written and is left for later.
func (c *Client) ShipFile(ctx context.Context, path string, from int64) (Stats, error) {
	st := Stats{Cursor: from}
	f, err := os.Open(path)
	if err != nil {
		return st, err
	}
	defer f.Close()
	if _, err := f.Seek(from, io.SeekStart); err != nil {
		return st, err
	}
	r := bufio.NewReader(f)
	req := api.IngestRequest{Host: c.Host, HostKind: c.HostKind, File: filepath.Base(path), Offset: from, End: from}
	size := 0
	flush := func() error {
		if len(req.Lines) == 0 {
			return nil
		}
		res, err := c.Send(ctx, req)
		if err != nil {
			return err
		}
		st.Batches++
		st.Lines += len(req.Lines)
		st.Accepted += res.Accepted
		st.Duplicate += res.Duplicate
		st.Rejected += len(res.Rejected)
		st.Cursor = res.Cursor
		req.Offset, req.Lines, size = req.End, nil, 0
		return nil
	}
	for {
		line, err := r.ReadBytes('\n')
		if err == io.EOF {
			break
		}
		if err != nil {
			return st, err
		}
		if size+len(line) > maxBatchBytes || len(req.Lines) == api.MaxIngestLines {
			if err := flush(); err != nil {
				return st, err
			}
		}
		req.Lines = append(req.Lines, wireLine(line[:len(line)-1]))
		req.End += int64(len(line))
		size += len(line)
	}
	return st, flush()
}

// wireLine blanks a non-UTF-8 line: JSON would turn each bad byte into
// U+FFFD, the batch would outgrow [Offset, End) and be refused forever. The
// brain rejects the blank line and its cursor still moves past the bytes.
func wireLine(b []byte) string {
	if !utf8.Valid(b) {
		return ""
	}
	return string(b)
}

// Cursor asks the brain where its cursor for file stands by sending an empty
// batch at size: the brain answers 409 with its cursor when it is behind, or
// its cursor when it already covers size. The empty batch never moves it.
func (c *Client) Cursor(ctx context.Context, file string, size int64) (int64, error) {
	res, err := c.Send(ctx, api.IngestRequest{Host: c.Host, HostKind: c.HostKind, File: filepath.Base(file), Offset: size, End: size})
	var gap *GapError
	if errors.As(err, &gap) {
		return gap.Cursor, nil
	}
	return res.Cursor, err
}

// Send posts one spool batch.
func (c *Client) Send(ctx context.Context, req api.IngestRequest) (api.IngestResponse, error) {
	var out api.IngestResponse
	err := c.post(ctx, api.IngestPath, req, &out)
	return out, err
}

// SendUsage posts one batch of transcript usage rows.
func (c *Client) SendUsage(ctx context.Context, rows []api.UsageRow) (api.UsageResponse, error) {
	var out api.UsageResponse
	err := c.post(ctx, api.UsagePath, api.UsageRequest{Host: c.Host, HostKind: c.HostKind, Rows: rows, Backfill: c.Backfill}, &out)
	return out, err
}

// request is the only place that puts the token on a request: every verb
// and the agent take the rule of CheckURL from here.
func (c *Client) request(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	if err := CheckURL(c.BaseURL); err != nil {
		return nil, err
	}
	hr, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.BaseURL, "/")+path, body)
	if err != nil {
		return nil, err
	}
	hr.Header.Set("Authorization", "Bearer "+c.Token)
	hr.Header.Set("X-Ultron-Client", cmp.Or(c.As, "ultron-cli"))
	return hr, nil
}

// client follows no redirect to where request would refuse to go: Go sends
// the token again when only the scheme changes.
func (c *Client) client(timeout time.Duration) *http.Client {
	hc := http.Client{Timeout: timeout}
	if c.HTTP != nil {
		hc = *c.HTTP
	}
	next := hc.CheckRedirect
	hc.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if err := CheckURL(r.URL.String()); err != nil {
			return err
		}
		if next != nil {
			return next(r, via)
		}
		if len(via) >= 10 { // what Go does without a CheckRedirect
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
	return &hc
}

func (c *Client) post(ctx context.Context, path string, in, out any) error {
	return c.send(ctx, http.MethodPost, path, in, out)
}

func (c *Client) send(ctx context.Context, method, path string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	hr, err := c.request(ctx, method, path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	hr.Header.Set("Content-Type", "application/json")
	if c.SearchLog != "" {
		hr.Header.Set(api.SearchLogHeader, c.SearchLog)
		if c.Session != "" {
			hr.Header.Set(api.SessionHeader, c.Session)
		}
	}
	resp, err := c.client(30 * time.Second).Do(hr)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	switch resp.StatusCode {
	case http.StatusOK, http.StatusCreated:
		return json.Unmarshal(b, out)
	case http.StatusConflict:
		var gap api.CursorGap
		if json.Unmarshal(b, &gap) == nil && gap.Error.Code == "cursor_gap" {
			return &GapError{Cursor: gap.Cursor}
		}
	}
	var e struct {
		Error api.ErrorDetail `json:"error"`
	}
	if json.Unmarshal(b, &e) == nil && e.Error.Code != "" {
		return &StatusError{resp.StatusCode, fmt.Sprintf("brain: %s: %s: %s", resp.Status, e.Error.Code, e.Error.Message), e.Error.Code, e.Error.Message}
	}
	return &StatusError{Status: resp.StatusCode, msg: "brain: " + resp.Status}
}

// SendLimits posts one meter reading.
func (c *Client) SendLimits(ctx context.Context, req api.LimitsRequest) (api.LimitsResponse, error) {
	var out api.LimitsResponse
	err := c.post(ctx, api.LimitsPath, req, &out)
	return out, err
}

// DocRoot lists one root's indexed docs, after removing req.Remove.
func (c *Client) DocRoot(ctx context.Context, req api.DocRootRequest) (api.DocRootResponse, error) {
	var out api.DocRootResponse
	err := c.post(ctx, api.DocRootPath, req, &out)
	return out, err
}

// SendTurns posts one batch of sanitized session turns.
func (c *Client) SendTurns(ctx context.Context, req api.TurnsRequest) (api.TurnsResponse, error) {
	var out api.TurnsResponse
	err := c.post(ctx, api.TurnsPath, req, &out)
	return out, err
}

// SearchTurns searches the session turns of one project.
func (c *Client) SearchTurns(ctx context.Context, req api.TurnSearchRequest) (api.TurnSearchResponse, error) {
	var out api.TurnSearchResponse
	err := c.post(ctx, api.TurnSearchPath, req, &out)
	return out, err
}

// PurgeTurns deletes turns, or counts them.
func (c *Client) PurgeTurns(ctx context.Context, req api.TurnPurgeRequest) (api.TurnPurgeResponse, error) {
	var out api.TurnPurgeResponse
	err := c.post(ctx, api.TurnPurgePath, req, &out)
	return out, err
}

// UpsertDoc posts one curated markdown file to the doc index.
func (c *Client) UpsertDoc(ctx context.Context, req api.DocRequest) (api.DocResponse, error) {
	var out api.DocResponse
	err := c.post(ctx, api.DocsPath, req, &out)
	return out, err
}
