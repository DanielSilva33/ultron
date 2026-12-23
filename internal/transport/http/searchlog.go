package httpapi

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/service/searchlog"
)

// SearchLogReader reads and purges the search log.
type SearchLogReader interface {
	Searches(ctx context.Context, q searchlog.Query) (api.LoggedSearches, error)
	Groups(ctx context.Context, q searchlog.Query) (api.SearchGroups, error)
	Summary(ctx context.Context, q searchlog.Query) (api.SearchSummary, error)
	PurgeProject(ctx context.Context, project string) (api.SearchLogPurged, error)
}

func searchLogRoutes(v1 *http.ServeMux, svc SearchLogReader) {
	v1.Handle("GET "+api.SearchLogPath, logRead(svc.Searches, "limit"))
	v1.Handle("GET "+api.SearchLogGroupsPath, logRead(svc.Groups, "limit", "missed"))
	v1.Handle("GET "+api.SearchLogSummaryPath, logRead(svc.Summary))
	v1.Handle("POST "+api.SearchLogPurgePath, require(domain.CapCurate, func(w http.ResponseWriter, r *http.Request) {
		var req api.SearchLogPurgeRequest
		if err := decodeBody(r, &req); err != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_json", err.Error())
			return
		}
		res, err := svc.PurgeProject(r.Context(), req.Project)
		logResult(w, r, res, err)
	}))
}

// logRead: one project's log is as readable as a search of it. Without a
// project the read crosses every scope, which only a curator may do.
func logRead[T any](read func(context.Context, searchlog.Query) (T, error), params ...string) http.Handler {
	return require(domain.CapSearch, func(w http.ResponseWriter, r *http.Request) {
		vals, ok := query(w, r, append([]string{"project", "since"}, params...)...)
		if !ok {
			return
		}
		q := searchlog.Query{Project: vals["project"], Limit: atoi(vals["limit"]), MissedOnly: vals["missed"] == "1"}
		if q.Project == "" && !classOf(r.Context()).Allows(domain.CapCurate) {
			writeError(w, r, http.StatusForbidden, "forbidden", "this token class must name a project")
			return
		}
		if s, ok := vals["since"]; ok {
			t, err := time.Parse(time.RFC3339, s)
			if err != nil {
				writeError(w, r, http.StatusBadRequest, "invalid_query", "since: want an RFC 3339 time")
				return
			}
			q.Since = t
		}
		res, err := read(r.Context(), q)
		logResult(w, r, res, err)
	})
}

// logResult never logs a store error's text: it can quote a query.
func logResult(w http.ResponseWriter, r *http.Request, v any, err error) {
	switch {
	case errors.Is(err, searchlog.ErrInvalid):
		writeError(w, r, http.StatusBadRequest, "invalid_query", err.Error())
	case err != nil:
		Add(r.Context(), "search_log_error", errorClass(err))
		writeError(w, r, http.StatusInternalServerError, "internal", "search log failed")
	default:
		writeJSON(w, http.StatusOK, v)
	}
}
