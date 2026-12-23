package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/service/turns"
)

// TurnIngester stores one batch of session turns.
type TurnIngester interface {
	Ingest(ctx context.Context, req api.TurnsRequest) (api.TurnsResponse, error)
}

func ingestTurns(svc TurnIngester) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req api.TurnsRequest
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_json", "body is not a valid turns request")
			return
		}
		if _, err := dec.Token(); err != io.EOF {
			writeError(w, r, http.StatusBadRequest, "invalid_json", "trailing data after the request")
			return
		}
		res, err := svc.Ingest(r.Context(), req)
		switch {
		case errors.Is(err, turns.ErrInvalid):
			writeError(w, r, http.StatusBadRequest, "invalid_batch", err.Error())
			return
		case err != nil:
			Add(r.Context(), "ingest_error", err.Error())
			writeError(w, r, http.StatusInternalServerError, "internal", "ingest failed")
			return
		}
		// Counts only: a turn's text never reaches the log.
		Add(r.Context(), "turns", len(req.Turns))
		Add(r.Context(), "turns_accepted", res.Accepted)
		Add(r.Context(), "turns_duplicate", res.Duplicate)
		Add(r.Context(), "turns_quarantined", res.Quarantined)
		Add(r.Context(), "turns_rejected", len(res.Rejected))
		writeJSON(w, http.StatusOK, res)
	}
}

// TurnSearcher searches the turns of one project.
type TurnSearcher interface {
	SearchTurns(ctx context.Context, req api.TurnSearchRequest) (api.TurnSearchResponse, error)
}

func searchTurns(svc TurnSearcher) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req api.TurnSearchRequest
		if err := decodeBody(r, &req); err != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_json", err.Error())
			return
		}
		Add(r.Context(), "search_project", projectAttr(req.Project))
		res, err := svc.SearchTurns(r.Context(), req)
		if err != nil {
			searchError(w, r, err)
			return
		}
		Add(r.Context(), "search_results", len(res.Results))
		writeJSON(w, http.StatusOK, res)
	}
}

// TurnPurger deletes turns for an operator.
type TurnPurger interface {
	Purge(ctx context.Context, req api.TurnPurgeRequest) (api.TurnPurgeResponse, error)
}

func purgeTurns(svc TurnPurger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req api.TurnPurgeRequest
		if err := decodeBody(r, &req); err != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_json", err.Error())
			return
		}
		res, err := svc.Purge(r.Context(), req)
		switch {
		case errors.Is(err, turns.ErrInvalid):
			writeError(w, r, http.StatusBadRequest, "invalid_purge", err.Error())
			return
		case err != nil:
			Add(r.Context(), "purge_error", errorClass(err))
			writeError(w, r, http.StatusInternalServerError, "internal", "purge failed")
			return
		}
		Add(r.Context(), "turns_purged", res.Turns)
		Add(r.Context(), "dry_run", res.DryRun)
		writeJSON(w, http.StatusOK, res)
	}
}
