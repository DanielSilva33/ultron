package httpapi

import (
	"net/http"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

func mainGateRoutes(v1 *http.ServeMux, svc GateService) {
	v1.Handle("GET "+api.MainGatePath, require(domain.CapGate, func(w http.ResponseWriter, r *http.Request) {
		q, ok := query(w, r, "project", "sha")
		if !ok {
			return
		}
		st, err := svc.MainStatus(r.Context(), classOf(r.Context()), q["project"], q["sha"])
		if err != nil {
			itemError(w, r, err)
			return
		}
		outs := map[string]string{}
		for c, o := range st.Outcomes {
			outs[c] = string(o)
		}
		writeJSON(w, http.StatusOK, api.MainGateStatus{Checks: st.Checks, Outcomes: outs})
	}))
	v1.Handle("POST "+api.MainGatePath, require(domain.CapGate, func(w http.ResponseWriter, r *http.Request) {
		if _, ok := query(w, r); !ok {
			return
		}
		var req api.MainGateRequest
		if err := decodeBody(r, &req); err != nil {
			itemError(w, r, err)
			return
		}
		res, err := svc.RecordMain(r.Context(), classOf(r.Context()), domain.MainGate{Project: req.Project, SHA: req.SHA, CheckName: req.Check,
			Outcome: domain.GateOutcome(req.Outcome), Seconds: req.Seconds, Tail: req.Tail})
		if err != nil {
			itemError(w, r, err)
			return
		}
		Add(r.Context(), "gate_outcome", string(res.Outcome))
		out := api.MainGateResponse{Outcome: string(res.Outcome), Fresh: res.Fresh}
		if s := res.Signal; s != nil {
			Add(r.Context(), "signal_filed", s.Filed)
			out.Count, out.Item, out.Filed, out.Held = s.Count, s.ItemID, s.Filed, s.Held
		}
		writeJSON(w, http.StatusOK, out)
	}))
}
