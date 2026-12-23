package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/service/read"
)

// Reader is the read service.
type Reader interface {
	Projects(ctx context.Context, limit int) ([]api.ProjectSummary, error)
	Project(ctx context.Context, slug string) (api.ProjectDetail, error)
	Runs(ctx context.Context, q read.RunQuery) ([]api.AgentRun, string, error)
	Limits(ctx context.Context) (api.Limits, error)
	Spend(ctx context.Context) (api.SpendSummary, error)
	Run(ctx context.Context, id string) (api.RunDetail, error)
	SessionUsage(ctx context.Context, id string) ([]api.UsageBucket, error)
	MeterSteps(ctx context.Context, windowMinutes int) (api.MeterSteps, error)
}

// NextCursorHeader carries the cursor of the next /v1/runs page; the body
// stays a bare array, as the UI reads it.
const NextCursorHeader = api.NextCursorHeader

// query rejects unknown and repeated parameters, then returns the values.
func query(w http.ResponseWriter, r *http.Request, allowed ...string) (map[string]string, bool) {
	vals, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_query", "malformed query string")
		return nil, false
	}
	out := map[string]string{}
	for k, v := range vals {
		if !contains(allowed, k) {
			writeError(w, r, http.StatusBadRequest, "invalid_query", "unknown parameter "+strconv.Quote(k))
			return nil, false
		}
		if len(v) != 1 {
			writeError(w, r, http.StatusBadRequest, "invalid_query", "repeated parameter "+strconv.Quote(k))
			return nil, false
		}
		out[k] = v[0]
	}
	if s, ok := out["limit"]; ok {
		if n, err := strconv.Atoi(s); err != nil || n < 1 {
			writeError(w, r, http.StatusBadRequest, "invalid_query", "limit must be a positive integer")
			return nil, false
		}
	}
	return out, true
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// readResult maps a service error onto the error envelope.
func readResult(w http.ResponseWriter, r *http.Request, v any, err error) {
	switch {
	case errors.Is(err, read.ErrInvalid):
		writeError(w, r, http.StatusBadRequest, "invalid_query", err.Error())
	case errors.Is(err, read.ErrNotFound):
		writeError(w, r, http.StatusNotFound, "not_found", "no such resource")
	case err != nil:
		Add(r.Context(), "read_error", err.Error())
		writeError(w, r, http.StatusInternalServerError, "internal", "read failed")
	default:
		writeJSON(w, http.StatusOK, v)
	}
}

// listProjectSummaries keeps the envelope and fields of api.ProjectList and
// adds the counters, read as ultron_ro.
func listProjectSummaries(svc Reader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q, ok := query(w, r, "limit")
		if !ok {
			return
		}
		v, err := svc.Projects(r.Context(), atoi(q["limit"]))
		readResult(w, r, api.ProjectSummaries{Projects: v}, err)
	}
}

func getProject(svc Reader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := query(w, r); !ok {
			return
		}
		v, err := svc.Project(r.Context(), r.PathValue("slug"))
		readResult(w, r, v, err)
	}
}

func listRuns(svc Reader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q, ok := query(w, r, "project", "session", "status", "model", "q", "live", "stale", "limit", "cursor")
		if !ok {
			return
		}
		rq := read.RunQuery{Project: q["project"], Session: q["session"], Status: q["status"], Model: q["model"], Q: q["q"],
			Cursor: q["cursor"], Limit: atoi(q["limit"])}
		for _, f := range []struct {
			name string
			dst  *bool
		}{{"live", &rq.Live}, {"stale", &rq.Stale}} {
			switch q[f.name] {
			case "", "0":
			case "1":
				*f.dst = true
			default:
				writeError(w, r, http.StatusBadRequest, "invalid_query", f.name+" must be 0 or 1")
				return
			}
		}
		runs, next, err := svc.Runs(r.Context(), rq)
		if err == nil && next != "" {
			w.Header().Set(NextCursorHeader, next)
		}
		Add(r.Context(), "rows", len(runs))
		readResult(w, r, runs, err)
	}
}

func getRun(svc Reader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := query(w, r); !ok {
			return
		}
		v, err := svc.Run(r.Context(), r.PathValue("id"))
		readResult(w, r, v, err)
	}
}

func getSessionUsage(svc Reader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := query(w, r); !ok {
			return
		}
		v, err := svc.SessionUsage(r.Context(), r.PathValue("id"))
		if err == nil {
			Add(r.Context(), "rows", len(v))
		}
		readResult(w, r, v, err)
	}
}

func getLimits(svc Reader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := query(w, r); !ok {
			return
		}
		v, err := svc.Limits(r.Context())
		readResult(w, r, v, err)
	}
}

func getMeterSteps(svc Reader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		vals, ok := query(w, r, "window")
		if !ok {
			return
		}
		window := api.FiveHourMinutes
		switch vals["window"] {
		case "", strconv.Itoa(api.FiveHourMinutes):
		case strconv.Itoa(api.SevenDayMinutes):
			window = api.SevenDayMinutes
		default:
			writeError(w, r, http.StatusBadRequest, "invalid_query", "window must be 300 or 10080")
			return
		}
		v, err := svc.MeterSteps(r.Context(), window)
		if err == nil {
			Add(r.Context(), "rows", len(v.Steps))
		}
		readResult(w, r, v, err)
	}
}

func getSpend(svc Reader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := query(w, r); !ok {
			return
		}
		v, err := svc.Spend(r.Context())
		readResult(w, r, v, err)
	}
}
