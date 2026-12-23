package httpapi

import (
	"context"
	"errors"
	"net/http"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	signalsvc "github.com/DanielSilva33/ultron/internal/service/signal"
)

// SignalService counts an observation and files what its rule decides.
type SignalService interface {
	Report(ctx context.Context, by domain.Class, o domain.SignalObs) (signalsvc.Result, error)
}

// signalRoutes: the reporter is the token's class; the rule says which
// classes may report a kind, so the route asks only for propose.
func signalRoutes(v1 *http.ServeMux, svc SignalService) {
	v1.Handle("POST "+api.SignalsPath, require(domain.CapPropose, func(w http.ResponseWriter, r *http.Request) {
		if _, ok := query(w, r); !ok {
			return
		}
		var req api.SignalRequest
		if err := decodeBody(r, &req); err != nil {
			itemError(w, r, err)
			return
		}
		res, err := svc.Report(r.Context(), classOf(r.Context()), domain.SignalObs{
			Project: req.Project, Kind: req.Kind, Fingerprint: req.Fingerprint, Evidence: req.Evidence, Reason: req.Reason, Over: req.Over})
		switch {
		case errors.Is(err, domain.ErrSignalForbidden):
			writeError(w, r, http.StatusForbidden, "forbidden", err.Error())
			return
		case errors.Is(err, domain.ErrSignalInvalid):
			writeError(w, r, http.StatusUnprocessableEntity, "invalid_signal", err.Error())
			return
		case err != nil:
			itemError(w, r, err)
			return
		}
		Add(r.Context(), "signal_kind", req.Kind) // on the rule table by now
		Add(r.Context(), "signal_filed", res.Filed)
		Add(r.Context(), "signal_held", res.Held)
		Add(r.Context(), "item_id", res.ItemID)
		writeJSON(w, http.StatusOK, api.SignalResponse{Count: res.Count, ItemID: res.ItemID, Filed: res.Filed, Held: res.Held})
	}))
}
