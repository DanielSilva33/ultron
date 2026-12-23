package httpapi

import (
	"context"
	"net/http"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	gatesvc "github.com/DanielSilva33/ultron/internal/service/gate"
)

// GateService stores a gate run and moves the item it proves green.
type GateService interface {
	Record(ctx context.Context, by domain.Class, g domain.GateResult) (gatesvc.Result, error)
	Status(ctx context.Context, by domain.Class, itemID, sha string) (gatesvc.Status, error)
	Head(ctx context.Context, by domain.Class, itemID string) (gatesvc.Head, error)
	Review(ctx context.Context, by domain.Class, r domain.Review) (domain.ItemState, bool, error)
	MainStatus(ctx context.Context, by domain.Class, project, sha string) (gatesvc.MainState, error)
	RecordMain(ctx context.Context, by domain.Class, g domain.MainGate) (gatesvc.MainResult, error)
	Landed(ctx context.Context, by domain.Class, itemID, head, landed, proof string) (domain.ItemState, bool, error)
	Claim(ctx context.Context, by domain.Class, itemID, sha string) (int64, error)
	LandedLater(ctx context.Context, by domain.Class, itemID, head, landed, proof, reason string) (domain.ItemState, bool, error)
	Live(ctx context.Context, by domain.Class, v domain.LiveVerdict) (domain.ItemState, bool, error)
}

// gateRoutes: the gate capability is the edge's and the operator's. The
// path is more specific than the item verbs', which still refuse "review".
func gateRoutes(v1 *http.ServeMux, svc GateService) {
	mainGateRoutes(v1, svc)
	v1.Handle("GET "+api.ItemsPath+"/{id}/gate", require(domain.CapGate, func(w http.ResponseWriter, r *http.Request) {
		q, ok := query(w, r, "sha")
		if !ok {
			return
		}
		id, err := itemID(r)
		if err != nil {
			itemError(w, r, err)
			return
		}
		st, err := svc.Status(r.Context(), classOf(r.Context()), id, q["sha"])
		if err != nil {
			itemError(w, r, err)
			return
		}
		Add(r.Context(), "item_id", id)
		outs := map[string]string{}
		for c, o := range st.Outcomes {
			outs[c] = string(o)
		}
		writeJSON(w, http.StatusOK, api.GateStatus{Project: st.Project, State: string(st.State), Checks: append([]string{}, st.Checks...), Outcomes: outs})
	}))
	v1.Handle("POST "+api.ItemsPath+"/{id}/gate", require(domain.CapGate, func(w http.ResponseWriter, r *http.Request) {
		if _, ok := query(w, r); !ok {
			return
		}
		id, err := itemID(r)
		if err != nil {
			itemError(w, r, err)
			return
		}
		var req api.GateRequest
		if err := decodeBody(r, &req); err != nil {
			itemError(w, r, err)
			return
		}
		res, err := svc.Record(r.Context(), classOf(r.Context()), domain.GateResult{ItemID: id, SHA: req.SHA, CheckName: req.Check,
			Outcome: domain.GateOutcome(req.Outcome), Exit: req.ExitCode, DurationMS: req.DurationMS, Tail: req.Tail,
			Argv: req.Argv, ConfigDigest: req.ConfigDigest})
		if err != nil {
			itemError(w, r, err)
			return
		}
		Add(r.Context(), "item_id", id)
		Add(r.Context(), "gate_outcome", string(res.Outcome))
		Add(r.Context(), "gate_moved", res.Moved)
		writeJSON(w, http.StatusOK, api.GateResponse{Outcome: string(res.Outcome), Fresh: res.Fresh, State: string(res.State), Moved: res.Moved})
	}))
	v1.Handle("GET "+api.ItemsPath+"/{id}/verdict", require(domain.CapGate, func(w http.ResponseWriter, r *http.Request) {
		if _, ok := query(w, r); !ok {
			return
		}
		id, err := itemID(r)
		if err != nil {
			itemError(w, r, err)
			return
		}
		h, err := svc.Head(r.Context(), classOf(r.Context()), id)
		if err != nil {
			itemError(w, r, err)
			return
		}
		out := api.GateHead{Project: h.Project, State: string(h.State), SHA: h.SHA, Outcome: string(h.Outcome),
			Verdict: h.Verdict, By: h.By, ApprovedSHA: h.Approved, LandedSHA: h.LandedSHA, Pos: h.Pos, Late: h.Late}
		if h.No.Seq > 0 {
			out.Refused = &api.GateRefusal{Line: h.No.Seq, SHA: h.No.SHA, By: h.No.By, Why: h.No.Why}
		}
		Add(r.Context(), "item_id", id)
		writeJSON(w, http.StatusOK, out)
	}))
	// A verdict and a landing are code's proofs too: the item verbs "land",
	// "watch" and "done" stay closed to every token.
	move := func(name string, call func(r *http.Request, id string) (domain.ItemState, bool, error)) http.Handler {
		return require(domain.CapGate, func(w http.ResponseWriter, r *http.Request) {
			if _, ok := query(w, r); !ok {
				return
			}
			id, err := itemID(r)
			if err != nil {
				itemError(w, r, err)
				return
			}
			state, moved, err := call(r, id)
			if err != nil {
				itemError(w, r, err)
				return
			}
			Add(r.Context(), "item_id", id)
			Add(r.Context(), name+"_moved", moved)
			writeJSON(w, http.StatusOK, api.MoveResponse{State: string(state), Moved: moved})
		})
	}
	v1.Handle("POST "+api.ItemsPath+"/{id}/verdict", move("verdict", func(r *http.Request, id string) (domain.ItemState, bool, error) {
		var req api.VerdictRequest
		if err := decodeBody(r, &req); err != nil {
			return "", false, err
		}
		return svc.Review(r.Context(), classOf(r.Context()), domain.Review{ItemID: id, SHA: req.SHA, Verdict: req.Verdict, By: req.By, Seen: req.Seen, Why: req.Why})
	}))
	v1.Handle("POST "+api.ItemsPath+"/{id}/landed", move("landed", func(r *http.Request, id string) (domain.ItemState, bool, error) {
		var req api.LandedRequest
		if err := decodeBody(r, &req); err != nil {
			return "", false, err
		}
		if req.Reason != "" {
			return svc.LandedLater(r.Context(), classOf(r.Context()), id, req.HeadSHA, req.LandedSHA, req.Proof, req.Reason)
		}
		return svc.Landed(r.Context(), classOf(r.Context()), id, req.HeadSHA, req.LandedSHA, req.Proof)
	}))
	v1.Handle("POST "+api.ItemsPath+"/{id}/landing", require(domain.CapGate, func(w http.ResponseWriter, r *http.Request) {
		if _, ok := query(w, r); !ok {
			return
		}
		id, err := itemID(r)
		if err != nil {
			itemError(w, r, err)
			return
		}
		var req api.ClaimRequest
		if err := decodeBody(r, &req); err != nil {
			itemError(w, r, err)
			return
		}
		pos, err := svc.Claim(r.Context(), classOf(r.Context()), id, req.HeadSHA)
		if err != nil {
			itemError(w, r, err)
			return
		}
		Add(r.Context(), "item_id", id)
		writeJSON(w, http.StatusOK, api.ClaimResponse{Pos: pos})
	}))
	v1.Handle("POST "+api.ItemsPath+"/{id}/live", require(domain.CapGate, func(w http.ResponseWriter, r *http.Request) {
		if _, ok := query(w, r); !ok {
			return
		}
		id, err := itemID(r)
		if err != nil {
			itemError(w, r, err)
			return
		}
		var req api.LiveRequest
		if err := decodeBody(r, &req); err != nil {
			itemError(w, r, err)
			return
		}
		state, fresh, err := svc.Live(r.Context(), classOf(r.Context()), domain.LiveVerdict{ItemID: id, SHA: req.SHA, Result: req.Result, At: req.At})
		if err != nil {
			itemError(w, r, err)
			return
		}
		Add(r.Context(), "item_id", id)
		Add(r.Context(), "live_result", req.Result)
		writeJSON(w, http.StatusOK, api.LiveResponse{State: string(state), Fresh: fresh})
	}))
}
