package httpapi

import (
	"context"
	"errors"
	"net/http"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/service/runstart"
)

// StartService checks and moves the starts of subagent runs.
type StartService interface {
	Starts(ctx context.Context) (api.RunStarts, error)
	Move(ctx context.Context, req api.StartMovesRequest) (api.StartMovesResponse, error)
}

func getRunStarts(svc StartService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := query(w, r); !ok {
			return
		}
		v, err := svc.Starts(r.Context())
		if err == nil {
			Add(r.Context(), "starts_early", v.Early)
			Add(r.Context(), "starts_fixable", len(v.Fixes))
			Add(r.Context(), "starts_look", len(v.Looks))
		}
		readResult(w, r, v, err)
	}
}

func moveRunStarts(svc StartService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req api.StartMovesRequest
		if err := decodeBody(r, &req); err != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_json", err.Error())
			return
		}
		res, err := svc.Move(r.Context(), req)
		switch {
		case errors.Is(err, runstart.ErrInvalid):
			writeError(w, r, http.StatusBadRequest, "invalid_moves", err.Error())
			return
		case err != nil:
			Add(r.Context(), "move_error", errorClass(err))
			writeError(w, r, http.StatusInternalServerError, "internal", "move failed")
			return
		}
		Add(r.Context(), "starts_asked", len(req.Moves))
		Add(r.Context(), "starts_moved", res.Moved)
		writeJSON(w, http.StatusOK, res)
	}
}
