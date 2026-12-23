package httpapi

import (
	"net/http"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

func harvestRoutes(v1 *http.ServeMux, svc MemoryService) {
	v1.Handle("GET "+api.HarvestPath, require(domain.CapHarvest, func(w http.ResponseWriter, r *http.Request) {
		Add(r.Context(), "memory_op", "harvest_state")
		st, err := svc.HarvestState(r.Context(), classOf(r.Context()), r.URL.Query().Get("project"))
		if err != nil {
			memoryError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, st)
	}))
	v1.Handle("POST "+api.HarvestPath, require(domain.CapHarvest, func(w http.ResponseWriter, r *http.Request) {
		Add(r.Context(), "memory_op", "harvest")
		var req api.HarvestRequest
		if err := decodeBody(r, &req); err != nil {
			memoryError(w, r, badProposal(err))
			return
		}
		res, err := svc.Harvest(r.Context(), classOf(r.Context()), req)
		// Counts and the batch id only: a person's words never reach the log.
		Add(r.Context(), "harvest_rows", len(req.Rows))
		Add(r.Context(), "harvest_stored", len(res.IDs))
		if err != nil {
			memoryError(w, r, err)
			return
		}
		Add(r.Context(), "harvest_batch", res.Batch)
		Add(r.Context(), "harvest_dropped", res.Dropped)
		writeJSON(w, http.StatusOK, res)
	}))
	v1.Handle("GET "+api.HarvestBatchesPath, require(domain.CapRead, func(w http.ResponseWriter, r *http.Request) {
		bs, err := svc.Batches(r.Context())
		if err != nil {
			memoryError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, bs)
	}))
	v1.Handle("POST "+api.HarvestBatchesPath+"/{id}/undo", require(domain.CapCurate, func(w http.ResponseWriter, r *http.Request) {
		Add(r.Context(), "memory_op", "undo")
		res, err := svc.UndoBatch(r.Context(), classOf(r.Context()), r.PathValue("id"))
		Add(r.Context(), "harvest_retired", res.Retired)
		if err != nil {
			memoryError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, res)
	}))
}
