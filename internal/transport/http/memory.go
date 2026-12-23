package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/service/memory"
)

// MemoryService is the memory store's write path. Every method takes the
// caller's class: the service records it and checks it again.
type MemoryService interface {
	Remember(ctx context.Context, by domain.Class, req api.MemoryRequest) (api.MemoryResult, error)
	Supersede(ctx context.Context, by domain.Class, id string, req api.MemoryRequest) (api.MemoryResult, error)
	Forget(ctx context.Context, by domain.Class, id, reason string) (api.MemoryResult, error)
	Purge(ctx context.Context, by domain.Class, id, reason string) (api.MemoryResult, error)
	Replay(ctx context.Context, by domain.Class, force bool) (api.MemoryResult, error)
	Export(ctx context.Context, by domain.Class) (api.MemoryResult, error)
	Import(ctx context.Context, by domain.Class) (api.MemoryResult, error)
	Status(ctx context.Context) api.MemoryStatus
	Verify(ctx context.Context) api.MemoryVerify
	Propose(ctx context.Context, by domain.Class, req api.ProposeRequest) (api.ProposeResult, error)
	Flag(ctx context.Context, by domain.Class, id string, req api.FlagRequest) (api.ProposeResult, error)
	Inbox(ctx context.Context, by domain.Class) (api.Inbox, error)
	Accept(ctx context.Context, by domain.Class, id string, a api.MemoryAction) (api.MemoryResult, error)
	Reject(ctx context.Context, by domain.Class, id, reason string) (api.MemoryResult, error)
	Merge(ctx context.Context, by domain.Class, id, into string) (api.MemoryResult, error)
	HarvestState(ctx context.Context, by domain.Class, project string) (api.HarvestState, error)
	Harvest(ctx context.Context, by domain.Class, req api.HarvestRequest) (api.HarvestResult, error)
	Batches(ctx context.Context) (api.HarvestBatches, error)
	UndoBatch(ctx context.Context, by domain.Class, batch string) (api.HarvestUndo, error)
}

func memoryRoutes(v1 *http.ServeMux, svc MemoryService) {
	harvestRoutes(v1, svc)
	v1.Handle("GET "+api.MemoryStatusPath, require(domain.CapRead, func(w http.ResponseWriter, r *http.Request) {
		st := svc.Status(r.Context())
		Add(r.Context(), "memory_state", st.State)
		writeJSON(w, http.StatusOK, st)
	}))
	v1.Handle("GET "+api.MemoryVerifyPath, require(domain.CapRead, func(w http.ResponseWriter, r *http.Request) {
		v := svc.Verify(r.Context())
		Add(r.Context(), "memory_verify", v.State)
		writeJSON(w, http.StatusOK, v)
	}))
	propose := func(pattern, op string, do func(r *http.Request, by domain.Class) (api.ProposeResult, error)) {
		v1.Handle(pattern, require(domain.CapPropose, func(w http.ResponseWriter, r *http.Request) {
			Add(r.Context(), "memory_op", op)
			res, err := do(r, classOf(r.Context()))
			if err != nil {
				memoryError(w, r, err)
				return
			}
			Add(r.Context(), "memory_id", res.ID)
			Add(r.Context(), "memory_seq", res.Seq)
			Add(r.Context(), "memory_suspicious", res.Suspicious)
			if res.Reason != "" {
				Add(r.Context(), "memory_reason", res.Reason)
			}
			writeJSON(w, http.StatusOK, res)
		}))
	}
	propose("POST "+api.MemoryProposePath, "propose", func(r *http.Request, by domain.Class) (api.ProposeResult, error) {
		var req api.ProposeRequest
		if err := decodeBody(r, &req); err != nil {
			return api.ProposeResult{}, badProposal(err)
		}
		return svc.Propose(r.Context(), by, req)
	})
	propose("POST "+api.MemoryPath+"/{id}/flag", "flag", func(r *http.Request, by domain.Class) (api.ProposeResult, error) {
		var req api.FlagRequest
		if err := decodeBody(r, &req); err != nil {
			return api.ProposeResult{}, badProposal(err)
		}
		return svc.Flag(r.Context(), by, r.PathValue("id"), req)
	})
	write := func(pattern, op string, do func(r *http.Request, by domain.Class) (api.MemoryResult, error)) {
		v1.Handle(pattern, require(domain.CapCurate, func(w http.ResponseWriter, r *http.Request) {
			Add(r.Context(), "memory_op", op)
			res, err := do(r, classOf(r.Context()))
			if res.ID != "" {
				Add(r.Context(), "memory_id", res.ID)
				Add(r.Context(), "memory_seq", res.Seq)
			}
			if err != nil {
				memoryError(w, r, err)
				return
			}
			writeJSON(w, http.StatusOK, res)
		}))
	}
	write("POST "+api.MemoryPath, "remember", func(r *http.Request, by domain.Class) (api.MemoryResult, error) {
		var req api.MemoryRequest
		if err := decodeBody(r, &req); err != nil {
			return api.MemoryResult{}, err
		}
		return svc.Remember(r.Context(), by, req)
	})
	write("POST "+api.MemoryPath+"/{id}/supersede", "supersede", func(r *http.Request, by domain.Class) (api.MemoryResult, error) {
		var req api.MemoryRequest
		if err := decodeBody(r, &req); err != nil {
			return api.MemoryResult{}, err
		}
		return svc.Supersede(r.Context(), by, r.PathValue("id"), req)
	})
	action := func(do func(r *http.Request, by domain.Class, a api.MemoryAction) (api.MemoryResult, error)) func(*http.Request, domain.Class) (api.MemoryResult, error) {
		return func(r *http.Request, by domain.Class) (api.MemoryResult, error) {
			var a api.MemoryAction
			if err := decodeBody(r, &a); err != nil {
				return api.MemoryResult{}, err
			}
			return do(r, by, a)
		}
	}
	write("POST "+api.MemoryPath+"/{id}/forget", "forget", action(func(r *http.Request, by domain.Class, a api.MemoryAction) (api.MemoryResult, error) {
		return svc.Forget(r.Context(), by, r.PathValue("id"), a.Reason)
	}))
	write("POST "+api.MemoryPath+"/{id}/purge", "purge", action(func(r *http.Request, by domain.Class, a api.MemoryAction) (api.MemoryResult, error) {
		return svc.Purge(r.Context(), by, r.PathValue("id"), a.Reason)
	}))
	// The inbox. `supersede <old> --by <proposal>` is an accept naming the
	// memory replaced; no route follows a link the proposer chose.
	v1.Handle("GET "+api.MemoryInboxPath, require(domain.CapCurate, func(w http.ResponseWriter, r *http.Request) {
		Add(r.Context(), "memory_op", "inbox")
		in, err := svc.Inbox(r.Context(), classOf(r.Context()))
		if err != nil {
			memoryError(w, r, err)
			return
		}
		Add(r.Context(), "memory_proposed", len(in.Proposals))
		Add(r.Context(), "memory_unattested", len(in.Unattested))
		writeJSON(w, http.StatusOK, in)
	}))
	write("POST "+api.MemoryPath+"/{id}/accept", "accept", action(func(r *http.Request, by domain.Class, a api.MemoryAction) (api.MemoryResult, error) {
		return svc.Accept(r.Context(), by, r.PathValue("id"), a)
	}))
	write("POST "+api.MemoryPath+"/{id}/reject", "reject", action(func(r *http.Request, by domain.Class, a api.MemoryAction) (api.MemoryResult, error) {
		return svc.Reject(r.Context(), by, r.PathValue("id"), a.Reason)
	}))
	write("POST "+api.MemoryPath+"/{id}/merge", "merge", action(func(r *http.Request, by domain.Class, a api.MemoryAction) (api.MemoryResult, error) {
		return svc.Merge(r.Context(), by, r.PathValue("id"), a.Into)
	}))
	write("POST "+api.MemoryReplayPath, "replay", action(func(r *http.Request, by domain.Class, a api.MemoryAction) (api.MemoryResult, error) {
		return svc.Replay(r.Context(), by, a.Force)
	}))
	write("POST "+api.MemoryExportPath, "export", action(func(r *http.Request, by domain.Class, _ api.MemoryAction) (api.MemoryResult, error) {
		return svc.Export(r.Context(), by)
	}))
	write("POST "+api.MemoryImportPath, "import", action(func(r *http.Request, by domain.Class, _ api.MemoryAction) (api.MemoryResult, error) {
		return svc.Import(r.Context(), by)
	}))
}

// badProposal: an unknown field (origin, tier, status, attested, author)
// is refused like any malformed body, with propose's own code.
func badProposal(err error) error {
	return &memory.Refusal{Reason: domain.ReasonInvalid, Message: err.Error() + "; origin, tier, status and author are the brain's"}
}

var errBadBody = errors.New("body is not valid JSON for this route")

// decodeBody reads one strict JSON object; an empty body is the zero value.
func decodeBody(r *http.Request, v any) error {
	if !hasBody(r) {
		return nil
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return errBadBody
	}
	if _, err := dec.Token(); err != io.EOF {
		return errBadBody
	}
	return nil
}

// memoryError maps a service error. Messages name fields, ids and journal
// positions, never the content of a memory.
func memoryError(w http.ResponseWriter, r *http.Request, err error) {
	if ref, ok := errors.AsType[*memory.Refusal](err); ok {
		status := http.StatusUnprocessableEntity
		if ref.Reason == domain.ReasonRateLimited {
			status = http.StatusTooManyRequests
		}
		writeError(w, r, status, ref.Reason, ref.Message)
		return
	}
	switch {
	case errors.Is(err, errBadBody):
		writeError(w, r, http.StatusBadRequest, "invalid_json", err.Error())
	case errors.Is(err, memory.ErrForbidden):
		writeError(w, r, http.StatusForbidden, "forbidden", err.Error())
	case errors.Is(err, memory.ErrSecret):
		writeError(w, r, http.StatusUnprocessableEntity, "secret_detected", err.Error())
	case errors.Is(err, domain.ErrInvalidMemory):
		writeError(w, r, http.StatusBadRequest, "invalid_memory", err.Error())
	case errors.Is(err, memory.ErrNotFound):
		writeError(w, r, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, memory.ErrConflict):
		writeError(w, r, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, memory.ErrHarvestOff):
		// Not a 4xx: the edge would set the transcript aside for a day.
		writeError(w, r, http.StatusServiceUnavailable, "harvest_off", err.Error())
	case errors.Is(err, memory.ErrPending):
		Add(r.Context(), "memory_error", err.Error())
		writeError(w, r, http.StatusServiceUnavailable, "projection_pending", "journaled; the database write failed and is retried on the next write or start")
	case errors.Is(err, memory.ErrUnavailable):
		Add(r.Context(), "memory_error", err.Error())
		writeError(w, r, http.StatusServiceUnavailable, "memory_unavailable", err.Error())
	default:
		Add(r.Context(), "memory_error", err.Error())
		writeError(w, r, http.StatusInternalServerError, "internal", "memory operation failed")
	}
}
