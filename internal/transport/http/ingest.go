package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/service/docs"
	"github.com/DanielSilva33/ultron/internal/service/ingest"
)

// Ingester projects one spool batch.
type Ingester interface {
	Ingest(ctx context.Context, req api.IngestRequest) (api.IngestResponse, error)
}

func ingestSpool(svc Ingester) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req api.IngestRequest
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_json", "body is not a valid ingest request")
			return
		}
		if _, err := dec.Token(); err != io.EOF {
			writeError(w, r, http.StatusBadRequest, "invalid_json", "trailing data after the request")
			return
		}
		res, err := svc.Ingest(r.Context(), req)
		if errors.Is(err, ingest.ErrInvalid) {
			writeError(w, r, http.StatusBadRequest, "invalid_batch", err.Error())
			return
		}
		Add(r.Context(), "ingest_file", req.File)
		Add(r.Context(), "ingest_lines", len(req.Lines))
		var gap *domain.CursorGapError
		switch {
		case errors.As(err, &gap):
			Add(r.Context(), "error_code", "cursor_gap")
			writeJSON(w, http.StatusConflict, api.CursorGap{
				Error:  api.ErrorDetail{Code: "cursor_gap", Message: "batch starts past the stored cursor; resend from cursor"},
				Cursor: gap.Cursor,
			})
			return
		case err != nil:
			Add(r.Context(), "ingest_error", err.Error())
			writeError(w, r, http.StatusInternalServerError, "internal", "ingest failed")
			return
		}
		Add(r.Context(), "ingest_accepted", res.Accepted)
		Add(r.Context(), "ingest_duplicate", res.Duplicate)
		Add(r.Context(), "ingest_rejected", len(res.Rejected))
		if res.UnknownEnds > 0 {
			Add(r.Context(), "ingest_unknown_ends", res.UnknownEnds)
		}
		writeJSON(w, http.StatusOK, res)
	}
}

// UsageIngester projects one usage batch.
type UsageIngester interface {
	IngestUsage(ctx context.Context, req api.UsageRequest) (api.UsageResponse, error)
}

func ingestUsage(svc UsageIngester) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req api.UsageRequest
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_json", "body is not a valid usage request")
			return
		}
		if _, err := dec.Token(); err != io.EOF {
			writeError(w, r, http.StatusBadRequest, "invalid_json", "trailing data after the request")
			return
		}
		res, err := svc.IngestUsage(r.Context(), req)
		switch {
		case errors.Is(err, ingest.ErrInvalid):
			writeError(w, r, http.StatusBadRequest, "invalid_batch", err.Error())
			return
		case err != nil:
			Add(r.Context(), "ingest_error", err.Error())
			writeError(w, r, http.StatusInternalServerError, "internal", "ingest failed")
			return
		}
		Add(r.Context(), "usage_rows", len(req.Rows))
		Add(r.Context(), "ingest_accepted", res.Accepted)
		Add(r.Context(), "ingest_duplicate", res.Duplicate)
		Add(r.Context(), "ingest_rejected", len(res.Rejected))
		writeJSON(w, http.StatusOK, res)
	}
}

// LimitsIngester stores one meter reading.
type LimitsIngester interface {
	IngestLimits(ctx context.Context, req api.LimitsRequest) (api.LimitsResponse, error)
}

func ingestLimits(svc LimitsIngester) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req api.LimitsRequest
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_json", "body is not a valid limits request")
			return
		}
		if _, err := dec.Token(); err != io.EOF {
			writeError(w, r, http.StatusBadRequest, "invalid_json", "trailing data after the request")
			return
		}
		res, err := svc.IngestLimits(r.Context(), req)
		switch {
		case errors.Is(err, ingest.ErrInvalid):
			writeError(w, r, http.StatusBadRequest, "invalid_batch", err.Error())
			return
		case err != nil:
			Add(r.Context(), "ingest_error", err.Error())
			writeError(w, r, http.StatusInternalServerError, "internal", "ingest failed")
			return
		}
		Add(r.Context(), "limits_meter", req.Meter)
		Add(r.Context(), "ingest_accepted", res.Accepted)
		Add(r.Context(), "ingest_duplicate", res.Duplicate)
		writeJSON(w, http.StatusOK, res)
	}
}

// DocIngester chunks and stores one curated markdown file.
type DocIngester interface {
	Upsert(ctx context.Context, req api.DocRequest) (api.DocResponse, error)
	Root(ctx context.Context, req api.DocRootRequest) (api.DocRootResponse, error)
}

// ingestDoc: edge class only. The indexer is a background edge process and
// docs are a rebuildable projection of files on disk, like the spool; an
// agent never writes the index, and the operator token stays for rare
// interactive verbs. The scope comes from the brain's allowlist, by root.
func ingestDoc(svc DocIngester) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req api.DocRequest
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
				writeError(w, r, http.StatusRequestEntityTooLarge, "too_large", "request over 1 MiB as sent (JSON-escaped)")
				return
			}
			writeError(w, r, http.StatusBadRequest, "invalid_json", "body is not a valid doc request")
			return
		}
		if _, err := dec.Token(); err != io.EOF {
			writeError(w, r, http.StatusBadRequest, "invalid_json", "trailing data after the request")
			return
		}
		res, err := svc.Upsert(r.Context(), req)
		switch {
		case errors.Is(err, docs.ErrInvalid):
			writeError(w, r, http.StatusBadRequest, "invalid_doc", err.Error())
			return
		case errors.Is(err, docs.ErrRootNotAllowed):
			writeError(w, r, http.StatusForbidden, "root_not_allowed", err.Error())
			return
		case errors.Is(err, docs.ErrScopeMismatch):
			writeError(w, r, http.StatusUnprocessableEntity, "scope_mismatch", err.Error())
			return
		case errors.Is(err, docs.ErrSecret):
			Add(r.Context(), "doc_refused", err.Error())
			writeError(w, r, http.StatusUnprocessableEntity, "secret_suspected", err.Error())
			return
		case err != nil:
			Add(r.Context(), "ingest_error", err.Error())
			writeError(w, r, http.StatusInternalServerError, "internal", "doc upsert failed")
			return
		}
		Add(r.Context(), "doc_status", res.Status)
		Add(r.Context(), "doc_chunks", res.Chunks)
		writeJSON(w, http.StatusOK, res)
	}
}

// docRoot: edge class only, like ingestDoc. It logs counts, never a path.
func docRoot(svc DocIngester) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req api.DocRootRequest
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_json", "body is not a valid doc root request")
			return
		}
		res, err := svc.Root(r.Context(), req)
		switch {
		case errors.Is(err, docs.ErrInvalid):
			writeError(w, r, http.StatusBadRequest, "invalid_doc", err.Error())
			return
		case errors.Is(err, docs.ErrRootNotAllowed):
			writeError(w, r, http.StatusForbidden, "root_not_allowed", err.Error())
			return
		case errors.Is(err, docs.ErrRootEnabled):
			writeError(w, r, http.StatusConflict, "root_enabled", err.Error())
			return
		case err != nil:
			Add(r.Context(), "ingest_error", err.Error())
			writeError(w, r, http.StatusInternalServerError, "internal", "doc root failed")
			return
		}
		Add(r.Context(), "doc_removed", res.Removed)
		Add(r.Context(), "doc_listed", len(res.Docs))
		writeJSON(w, http.StatusOK, res)
	}
}
