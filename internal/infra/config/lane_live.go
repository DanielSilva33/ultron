package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
)

// LaneLive is a project's `live` block: the public site a send ends up at,
// and what must hold there. It has no key for a header, a cookie, a body or
// a query: a login has nowhere to stand.
type LaneLive struct {
	URL string `json:"url"` // https://HOST/
	// Commit is where the site says which commit it is made of.
	Commit struct {
		Path  string `json:"path"`
		Field string `json:"field"` // dotted, to a string of a JSON object
	} `json:"commit"`
	Smoke    []string      `json:"smoke,omitempty"` // argv, behind the fence, with SMOKE_URL
	Requests []LiveRequest `json:"requests,omitempty"`
	// ArriveMinutes of answers with another commit are "never".
	ArriveMinutes int `json:"arrive_minutes,omitempty"`
}

// LiveRequest is one request and what its answer must be.
type LiveRequest struct {
	Method string         `json:"method,omitempty"`
	Path   string         `json:"path"`
	Status int            `json:"status"`
	Fields map[string]any `json:"fields,omitempty"` // dotted path: string, float64 or bool
}

// Host is the one name the block leads to.
func (l LaneLive) Host() string {
	return strings.TrimSuffix(strings.TrimPrefix(l.URL, "https://"), "/")
}

var (
	// A name with a dot whose last label is no number, so never an address.
	liveURL   = regexp.MustCompile(`^https://([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.){1,8}[a-z][a-z0-9-]{0,61}[a-z0-9]/$`)
	livePath  = regexp.MustCompile(`^/([A-Za-z0-9._~-][A-Za-z0-9._~/-]{0,199})?$`)
	liveField = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}(\.[A-Za-z0-9_-]{1,64}){0,7}$`)
)

// Live is slug's block, nil for none. The error is for one that checks
// nothing, or could reach more than the project's own public site.
func (l Lane) Live(slug string) (*LaneLive, error) {
	raw := l.projects[slug].Live
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	v, err := decodeLive(raw)
	if err == nil {
		var address string
		if address, err = l.Publish(slug); err != nil {
			return nil, err
		} else if address == "" {
			err = errors.New("nothing is published without a publish address, so nothing arrives there")
		}
	}
	if err != nil {
		return nil, fmt.Errorf("lane.json: projects.%s.live: %w", slug, err)
	}
	return v, nil
}

func decodeLive(raw []byte) (*LaneLive, error) {
	v := LaneLive{}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		if strings.HasPrefix(err.Error(), "json: unknown field") {
			return nil, err
		}
		return nil, errors.New("want an object with url, commit, smoke or requests, and arrive_minutes")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("trailing data after the object")
	}
	if v.ArriveMinutes == 0 {
		v.ArriveMinutes = 15
	}
	switch {
	case !liveURL.MatchString(v.URL): // it may hold a token: not repeated
		return nil, errors.New("url: want https://HOST/, a public name with no user, port, path or query")
	case !livePath.MatchString(v.Commit.Path):
		return nil, errors.New("commit.path: want a plain path from /, with no query")
	case !liveField.MatchString(v.Commit.Field):
		return nil, errors.New("commit.field: want a dotted path to a string")
	case (len(v.Smoke) > 0) == (len(v.Requests) > 0):
		return nil, errors.New("want exactly one of smoke and requests")
	case v.ArriveMinutes < 1 || v.ArriveMinutes > 60:
		return nil, errors.New("arrive_minutes: want 1 to 60")
	case len(v.Smoke) > 32:
		return nil, errors.New("smoke: at most 32 words")
	case len(v.Requests) > 20:
		return nil, errors.New("requests: at most 20")
	}
	for i, w := range v.Smoke {
		if !cacheSafe(w, 256) || i == 0 && strings.HasPrefix(w, "-") {
			return nil, fmt.Errorf("smoke: word %d is empty, too long, an option in the command's place, or holds a control character", i+1)
		}
	}
	for i := range v.Requests {
		if err := v.Requests[i].check(); err != nil {
			return nil, fmt.Errorf("requests[%d].%w", i, err)
		}
	}
	return &v, nil
}

func (r *LiveRequest) check() error {
	if r.Method == "" {
		r.Method = http.MethodGet
	}
	switch {
	case r.Method != http.MethodGet && r.Method != http.MethodHead:
		return errors.New("method: only GET and HEAD")
	case !livePath.MatchString(r.Path):
		return errors.New("path: want a plain path from /, with no query")
	case r.Status < 200 || r.Status > 599:
		return errors.New("status: want 200 to 599")
	case r.Method == http.MethodHead && len(r.Fields) > 0:
		return errors.New("fields: a HEAD has no body")
	case len(r.Fields) > 20:
		return errors.New("fields: at most 20")
	}
	for name, want := range r.Fields {
		if !liveField.MatchString(name) {
			return errors.New("fields: want dotted paths")
		}
		switch w := want.(type) {
		case bool, float64:
		case string:
			if len(w) > 256 {
				return fmt.Errorf("fields.%s: over 256 bytes", name)
			}
		default:
			return fmt.Errorf("fields.%s: want a string, a number or a boolean", name)
		}
	}
	return nil
}
