package httpapi

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/service/report"
)

// Reporter says what the memory did.
type Reporter interface {
	Week(ctx context.Context, project string, since time.Time) (api.WeekReport, error)
	Probe(ctx context.Context, project string, day time.Time) (api.Probe, error)
}

func reportRoutes(v1 *http.ServeMux, svc Reporter) {
	v1.Handle("GET "+api.WeekReportPath, reportRead("since", time.RFC3339, svc.Week, nil))
	v1.Handle("GET "+api.ProbePath, reportRead("day", time.DateOnly, svc.Probe, unnamed))
}

// unnamed leaves the counts and the ranks of a probe.
func unnamed(p api.Probe) api.Probe {
	ps := make([]api.ProbePiece, len(p.Pieces))
	for i, x := range p.Pieces {
		ps[i].Rank = x.Rank
	}
	p.Pieces = ps
	return p
}

// reportRead takes a project and one time. Every project at once is a
// curator's read, as in the search log; another class gets what redact
// leaves of it, and nothing without one.
func reportRead[T any](param, layout string, read func(context.Context, string, time.Time) (T, error), redact func(T) T) http.Handler {
	return require(domain.CapSearch, func(w http.ResponseWriter, r *http.Request) {
		vals, ok := query(w, r, "project", param)
		if !ok {
			return
		}
		all := vals["project"] == "" && !classOf(r.Context()).Allows(domain.CapCurate)
		if all && redact == nil {
			writeError(w, r, http.StatusForbidden, "forbidden", "this token class must name a project")
			return
		}
		var at time.Time
		if s := vals[param]; s != "" {
			var err error
			if at, err = time.Parse(layout, s); err != nil {
				writeError(w, r, http.StatusBadRequest, "invalid_query", param+": want the form "+layout)
				return
			}
		}
		res, err := read(r.Context(), vals["project"], at)
		switch {
		case errors.Is(err, report.ErrInvalid):
			writeError(w, r, http.StatusBadRequest, "invalid_query", err.Error())
		case err != nil: // the text can quote a title
			Add(r.Context(), "report_error", errorClass(err))
			writeError(w, r, http.StatusInternalServerError, "internal", "report failed")
		default:
			if all {
				res = redact(res)
			}
			writeJSON(w, http.StatusOK, res)
		}
	})
}
