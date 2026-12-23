// Package api holds the brain's wire types, shared by the HTTP handlers and
// the clients (ultron ingest, the shipper).
package api

import (
	"encoding/json"
	"time"
)

// IngestPath is the spool ingest route.
const IngestPath = "/v1/ingest/spool"

// MaxIngestLines caps one batch.
const MaxIngestLines = 500

// BackfillFile names the batches `ultron backfill` sends: a spool file name
// no day file can take, so a backfill never moves a live file's cursor, and the
// brain tells no stream listener about historical rows.
const BackfillFile = "backfill.jsonl"

// LabelFile names the batches of `ultron backfill --items`: start events read
// only for the item of a run the brain already holds. A name of its own, so a
// brain that would read them as starts refuses the batch.
const LabelFile = "labels.jsonl"

// IngestRequest carries raw spool lines (no trailing newline) covering bytes
// [Offset, End) of one day file.
type IngestRequest struct {
	Host     string   `json:"host"`
	HostKind string   `json:"host_kind"`
	File     string   `json:"file"`
	Offset   int64    `json:"offset"`
	End      int64    `json:"end"`
	Lines    []string `json:"lines"`
}

// IngestResponse: a rejected line is skipped for good; the cursor still
// moves past it.
type IngestResponse struct {
	Cursor    int64          `json:"cursor"`
	Accepted  int            `json:"accepted"`
	Duplicate int            `json:"duplicate"`
	Rejected  []RejectedLine `json:"rejected"`
	// UnknownEnds is for the request's log line alone.
	UnknownEnds int `json:"-"`
}

type RejectedLine struct {
	Index  int    `json:"index"`
	Reason string `json:"reason"`
}

// CursorGap is the 409 body: resend from Cursor.
type CursorGap struct {
	Error  ErrorDetail `json:"error"`
	Cursor int64       `json:"cursor"`
}

type ErrorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ProjectsPath lists the projects the brain has seen or holds items for (read capability).
const ProjectsPath = "/v1/projects"

// Project is one row of the registry. Tier is the tier the latest event
// carried; the user's config.json stays the source of truth.
type Project struct {
	Slug      string    `json:"slug"`
	Tier      string    `json:"tier"`
	Host      string    `json:"host,omitempty"`
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`
}

type ProjectList struct {
	Projects []Project `json:"projects"`
}

// UsagePath is the per-API-call token usage route.
const UsagePath = "/v1/ingest/usage"

// MaxUsageRows caps one usage batch.
const MaxUsageRows = 500

// UsageRequest carries usage rows read from transcripts on one host.
type UsageRequest struct {
	Host     string     `json:"host"`
	HostKind string     `json:"host_kind"`
	Rows     []UsageRow `json:"rows"`
	Backfill bool       `json:"backfill,omitempty"` // historical rows: no stream notice
}

// UsageRow is the whole allowlist of what leaves a transcript: one API call's
// identity, model, time and token counts. Never add a text field here.
type UsageRow struct {
	MessageID     string `json:"message_id"`
	Model         string `json:"model"`
	Session       string `json:"session"`
	Agent         string `json:"agent,omitempty"`
	Harness       string `json:"harness,omitempty"` // empty reads as claude-code
	Backend       string `json:"backend,omitempty"` // a label, never a URL
	TS            string `json:"ts"`
	Input         int64  `json:"input_tokens"`
	Output        int64  `json:"output_tokens"`
	CacheCreation int64  `json:"cache_creation_input_tokens"`
	CacheRead     int64  `json:"cache_read_input_tokens"`
	// CacheSplit is cache_creation's split by TTL; omitted when the
	// transcript line has none.
	CacheSplit *CacheSplit `json:"cache_creation,omitempty"`
	Ctx        *UsageCtx   `json:"ctx,omitempty"`
	// HarnessVersion is the transcript line's harness version,
	// domain.ValidHarnessVersion or omitted.
	HarnessVersion string `json:"harness_version,omitempty"`
}

// CacheSplit is the API's usage.cache_creation object.
type CacheSplit struct {
	W5m int64 `json:"ephemeral_5m_input_tokens"`
	W1h int64 `json:"ephemeral_1h_input_tokens"`
}

// UsageCtx is a call's input context in estimated tokens per source class:
// integer counts and a method label, never text, hash or path.
type UsageCtx struct {
	Method     string `json:"method"` // chain | none (none: every count is zero)
	System     int64  `json:"system"`
	Tools      int64  `json:"tools"`
	ClaudeMD   int64  `json:"claude_md"`
	Skills     int64  `json:"skills"`
	Lessons    int64  `json:"lessons"`
	FileRead   int64  `json:"file_read"`
	ToolOutput int64  `json:"tool_output"`
	Brief      int64  `json:"brief"`
	Handback   int64  `json:"handback"`
	Assistant  int64  `json:"assistant"`
	// ResolvedPM: per mille of the chain's computed hashes that resolved,
	// chain only.
	ResolvedPM *int64 `json:"resolved_pm,omitempty"`
}

// UsageResponse: a rejected row is skipped for good.
type UsageResponse struct {
	Accepted  int            `json:"accepted"`
	Duplicate int            `json:"duplicate"`
	Rejected  []RejectedLine `json:"rejected"`
}

// LimitsPath is the plan-limit sample route.
const LimitsPath = "/v1/ingest/limits"

// MaxLimitWindows caps the windows of one sample.
const MaxLimitWindows = 8

// LimitsRequest is one reading of one meter. It never carries the source
// file or the host: a meter belongs to an account, not a machine.
type LimitsRequest struct {
	Meter     string          `json:"meter"`
	SampledAt string          `json:"sampled_at"`
	Windows   []LimitWindowIn `json:"windows"`
}

type LimitWindowIn struct {
	Minutes     int     `json:"minutes"`
	Utilization float64 `json:"utilization"`
	ResetsAt    string  `json:"resets_at,omitempty"`
}

// LimitsResponse counts windows; a retry of a stored sample is all duplicate.
type LimitsResponse struct {
	Accepted  int `json:"accepted"`
	Duplicate int `json:"duplicate"`
}

// DocsPath upserts one curated markdown file into the doc index.
const DocsPath = "/v1/ingest/docs"

// MaxRequestBody caps every /v1 request body, as sent (JSON-escaped).
const MaxRequestBody = 1 << 20

// MaxDocBody caps a doc's decoded markdown. Escaping can grow it up to
// sixfold (<, > and & become \u003c), so it alone does not keep a request
// under MaxRequestBody: a client checks DocRequestFits too.
const MaxDocBody = 768 << 10

// DocRequestFits reports whether req, encoded, fits MaxRequestBody.
func DocRequestFits(req DocRequest) bool {
	b, err := json.Marshal(req)
	return err == nil && len(b) <= MaxRequestBody
}

// DocRequest is one whole file. Path is the corpus-relative anchor base
// (<root name>/<rel>.md), never an absolute path; the brain chunks it and
// takes the scope from the root's allowlist entry. Scope is optional: one
// that disagrees is refused.
type DocRequest struct {
	Path   string `json:"path"`
	Scope  string `json:"scope,omitempty"`
	Title  string `json:"title,omitempty"`
	GitSHA string `json:"git_sha,omitempty"`
	Body   string `json:"body"`
}

// DocResponse: Status is created, updated or unchanged (same content, chunker
// version, scope and title); Chunks counts the stored pieces.
type DocResponse struct {
	Status string `json:"status"`
	Chunks int    `json:"chunks"`
}

// DocRootPath reads the docs one root holds, after removing the listed
// ones: how the indexer sends only what changed and follows deleted files.
const DocRootPath = "/v1/ingest/docs/root"

// MaxDocRemove bounds one request's removals; the indexer batches.
const MaxDocRemove = 500

type DocRootRequest struct {
	Root   string   `json:"root"`
	Remove []string `json:"remove,omitempty"` // doc paths under Root
	// Purge empties a root that is no longer allowlisted, at most MaxDocRemove
	// docs per request; the response lists what is left.
	Purge bool `json:"purge,omitempty"`
}

// DocRef is one indexed doc: Hash is the hex content hash the brain stored.
type DocRef struct {
	Path  string `json:"path"`
	Scope string `json:"scope"`
	Hash  string `json:"hash"`
}

type DocRootResponse struct {
	Docs    []DocRef `json:"docs"`
	Removed int      `json:"removed"`
}
