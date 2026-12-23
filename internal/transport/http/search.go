package httpapi

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/service/search"
)

// Searcher is the fused search and its read-back.
type Searcher interface {
	Search(ctx context.Context, req api.SearchRequest) (api.SearchResponse, error)
	Get(ctx context.Context, req api.GetRequest) (api.GetResponse, error)
}

// SearchLogger records answered searches and gets off the request path.
type SearchLogger interface {
	Search(e domain.SearchEntry) bool
	Get(e domain.GetEntry) bool
}

// searchCaller is who asked; ok is false when the caller did not say that
// the call may be logged.
func searchCaller(r *http.Request, project string) (who domain.SearchCaller, ok bool) {
	who = domain.SearchCaller{Project: cmp.Or(project, domain.OtherProject)}
	switch r.Header.Get(api.SearchLogHeader) {
	case api.SearchLogCLI:
		who.Caller = string(classOf(r.Context()))
	case api.SearchLogHook:
		who.Caller = domain.CallerHook
	case api.SearchLogUI:
		who.Caller = domain.CallerUI
	default:
		return who, false
	}
	if s := r.Header.Get(api.SessionHeader); domain.ValidSessionID(s) {
		who.Session = s
	}
	return who, true
}

func logged(r *http.Request, took bool) {
	if !took {
		Add(r.Context(), "search_log", "dropped")
	}
}

// searchRoutes: both are POST so the text and the id stay out of the URL.
// The wide event takes counts and the query language, never the text.
func searchRoutes(v1 *http.ServeMux, svc Searcher, log SearchLogger) {
	v1.Handle("POST "+api.SearchPath, require(domain.CapSearch, func(w http.ResponseWriter, r *http.Request) {
		var req api.SearchRequest
		if err := decodeBody(r, &req); err != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_json", err.Error())
			return
		}
		Add(r.Context(), "query_lang", domain.QueryLang(req.Text))
		Add(r.Context(), "search_project", projectAttr(req.Project))
		start := time.Now()
		res, err := svc.Search(r.Context(), req)
		took := time.Since(start)
		if err != nil {
			searchError(w, r, err)
			return
		}
		Add(r.Context(), "search_results", len(res.Results))
		Add(r.Context(), "search_tokens", res.Tokens)
		Add(r.Context(), "search_degraded", res.Degraded)
		if who, ok := searchCaller(r, req.Project); ok && log != nil {
			e := domain.SearchEntry{SearchCaller: who, At: start, Degraded: res.Degraded, Query: strings.TrimSpace(req.Text),
				K: cmp.Or(req.K, api.SearchDefaultK), Latency: took, Aside: res.AsideIDs()}
			for _, h := range res.Results {
				e.IDs, e.Classes = append(e.IDs, h.ID), append(e.Classes, domain.ResultClass(h.Kind))
			}
			logged(r, log.Search(e))
		}
		writeJSON(w, http.StatusOK, res)
	}))
	v1.Handle("POST "+api.SearchGetPath, require(domain.CapSearch, func(w http.ResponseWriter, r *http.Request) {
		var req api.GetRequest
		if err := decodeBody(r, &req); err != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_json", err.Error())
			return
		}
		Add(r.Context(), "search_project", projectAttr(req.Project))
		res, err := svc.Get(r.Context(), req)
		if err != nil {
			searchError(w, r, err)
			return
		}
		Add(r.Context(), "get_kind", res.Kind)
		if who, ok := searchCaller(r, req.Project); ok && log != nil {
			logged(r, log.Get(domain.GetEntry{SearchCaller: who, At: time.Now(), What: res.ID, Class: domain.ResultClass(res.Kind)}))
		}
		writeJSON(w, http.StatusOK, res)
	}))
}

// projectAttr logs a project only when it is a slug: the field is the
// caller's text.
func projectAttr(p string) string {
	if _, err := domain.SearchScopes(p); err != nil {
		return "invalid"
	}
	return p
}

// errorClass is the only part of a 500's cause that is logged: a store
// error can quote the query or a row.
func errorClass(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	return "store"
}

func searchError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, search.ErrInvalid):
		writeError(w, r, http.StatusBadRequest, "invalid_search", err.Error())
	case errors.Is(err, search.ErrNotFound):
		writeError(w, r, http.StatusNotFound, "not_found", "no such id in the scopes this project reads")
	default:
		Add(r.Context(), "search_error", errorClass(err))
		writeError(w, r, http.StatusInternalServerError, "internal", "search failed")
	}
}
