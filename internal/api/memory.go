package api

// Memory routes. Every mutation needs the curate capability (operator
// class); status needs read.
const (
	MemoryPath       = "/v1/memory"
	MemoryStatusPath = "/v1/memory/status"
	// Verify replays the journal beside the tables; read capability.
	MemoryVerifyPath = "/v1/memory/verify"
	MemoryReplayPath = "/v1/memory/replay"
	MemoryExportPath = "/v1/memory/export"
	MemoryImportPath = "/v1/memory/import"
	// Propose and flag need the propose capability (agent class and up).
	MemoryProposePath = "/v1/memory/propose"
	// The inbox and its verbs (POST MemoryPath/{id}/accept|reject|merge)
	// need curate.
	MemoryInboxPath = "/v1/memory/inbox"
)

// MemorySource is what the edge read for a source: the raw HEAD commit
// object and the file. The brain derives the git sha (sha1 of the object)
// and the anchor hash (sha256 of the file) itself and keeps neither byte
// string, so no caller-chosen hex reaches the journal.
type MemorySource struct {
	Path   string `json:"path"`            // relative to the repository top
	Lines  string `json:"lines,omitempty"` // L<a>[-L<b>]
	Commit []byte `json:"commit"`          // git cat-file commit HEAD
	File   []byte `json:"file"`
}

// SourceFileMax caps MemorySource.File: base64 of it plus the rest of a
// request stays under MaxRequestBody.
const SourceFileMax = 512 << 10

// ProposeRequest is the body of propose. There is no field for origin,
// tier, status, attestation or author: the decoder refuses unknown fields,
// and the brain takes all five from the caller's token class.
type ProposeRequest struct {
	Kind        string        `json:"kind"`
	Scope       string        `json:"scope"` // project:<slug>
	Title       string        `json:"title"`
	Body        string        `json:"body"`
	Tags        []string      `json:"tags,omitempty"`
	Paths       []string      `json:"paths,omitempty"`
	Evidence    string        `json:"evidence,omitempty"`
	SourceRunID string        `json:"source_run_id,omitempty"` // a claim: stored as given, bounded by the project-day cap
	SourceItem  string        `json:"source_item,omitempty"`
	Source      *MemorySource `json:"source,omitempty"`
	Supersedes  string        `json:"supersedes,omitempty"` // a memory the proposal would replace
}

// FlagRequest is the body of flag. Project picks the scopes the memory must
// be readable from, as on get.
type FlagRequest struct {
	Reason      string `json:"reason"` // stale | wrong | duplicate
	Note        string `json:"note,omitempty"`
	Project     string `json:"project,omitempty"`
	SourceRunID string `json:"source_run_id,omitempty"`
}

// ProposeResult answers propose and flag. A refusal is the error envelope
// with one of the domain.Reason* codes.
type ProposeResult struct {
	ID          string `json:"id"`
	Reason      string `json:"reason,omitempty"`       // duplicate: ID already holds this content, its hits went up
	DuplicateOf string `json:"duplicate_of,omitempty"` // stored, linked to a near-duplicate
	Suspicious  bool   `json:"suspicious,omitempty"`
	Seq         int64  `json:"seq,omitempty"`
}

// MemoryRequest is the body of remember and supersede. Origin, tier, status,
// author and times are the brain's: a caller cannot set them. A supersede
// inherits kind, scope, lang, title, tags and paths it leaves empty.
type MemoryRequest struct {
	Kind        string   `json:"kind,omitempty"`
	Scope       string   `json:"scope,omitempty"`
	Title       string   `json:"title,omitempty"`
	Body        string   `json:"body"`
	Lang        string   `json:"lang,omitempty"`
	Tags        []string `json:"tags,omitempty"`
	Paths       []string `json:"paths,omitempty"`
	Pinned      bool     `json:"pinned,omitempty"`
	SourceRunID string   `json:"source_run_id,omitempty"`
	SourceItem  string   `json:"source_item,omitempty"`
	Evidence    string   `json:"evidence,omitempty"`
	// Source_ref and the anchor are derived from it, never sent as hex.
	Source *MemorySource `json:"source,omitempty"`
}

// InboxItem is one proposal as the operator decides on it. Links are the
// proposer's claims and the brain's near-duplicate: shown, never followed.
type InboxItem struct {
	ID         string      `json:"id"`
	Kind       string      `json:"kind"`
	Project    string      `json:"project"`
	Origin     string      `json:"origin"` // the token class that wrote it, no more
	Title      string      `json:"title"`
	Tier       string      `json:"tier"`
	Attested   bool        `json:"attested"`
	RecordedAt string      `json:"recorded_at"`
	AgeDays    int         `json:"age_days"`
	Suspicious bool        `json:"suspicious"`
	NonEnglish bool        `json:"non_english"`
	Links      []InboxLink `json:"links,omitempty"`
}

// InboxLink is a link of a proposal with what its target is now.
type InboxLink struct {
	Kind      string `json:"kind"`
	To        string `json:"to"`
	Status    string `json:"status"` // the target's status; "missing" when it is gone
	SameScope bool   `json:"same_scope"`
}

// Inbox answers GET MemoryInboxPath. Unattested lists every active memory
// above the record tier that no human presence vouched for.
type Inbox struct {
	Proposals  []InboxItem `json:"proposals"`
	Unattested []InboxItem `json:"unattested"`
}

// MemoryAction is the body of forget, purge, replay and the inbox verbs.
type MemoryAction struct {
	Tier       string `json:"tier,omitempty"`       // accept: record (default) | curated
	Supersedes string `json:"supersedes,omitempty"` // accept: the active memory the proposal replaces
	Into       string `json:"into,omitempty"`       // merge: the active memory the proposal duplicates
	Reason     string `json:"reason,omitempty"`
	Force      bool   `json:"force,omitempty"` // replay: take the journal over a database that disagrees
}

// MemoryResult answers every mutation.
type MemoryResult struct {
	ID        string   `json:"id,omitempty"`
	Seq       int64    `json:"seq,omitempty"`       // journal line of the mutation
	Duplicate bool     `json:"duplicate,omitempty"` // remember: ID already held this content, nothing written
	Count     int      `json:"count,omitempty"`     // replay: lines applied; export, import: memories
	Files     []string `json:"files,omitempty"`     // purge: journal files rewritten
	RowHash   string   `json:"row_hash,omitempty"`
	Tier      string   `json:"tier,omitempty"` // accept: the tier the memory landed in
	// Unattested: accept, always true until a human presence check exists.
	Unattested bool `json:"unattested,omitempty"`
}

// MemoryStatus compares the journal with its projection.
// State: ok | behind (lines not yet applied) | broken (chain) | truncated
// (journal shorter than the database) | diverged (sums differ) | unavailable.
type MemoryStatus struct {
	State      string `json:"state"`
	Reason     string `json:"reason,omitempty"`
	JournalSeq int64  `json:"journal_seq"`
	JournalSum string `json:"journal_sum"`
	DBSeq      int64  `json:"db_seq"`
	DBSum      string `json:"db_sum"`
	Rows       int    `json:"rows"`
	RowHash    string `json:"row_hash"`
}

// MemoryVerify is the rows against a replay of the whole journal. State: ok |
// diverged (First names the first row and field) | skipped (the head is not
// the journal's: status says why) | broken (the journal does not verify, or
// holds a line no writer makes) | unavailable.
type MemoryVerify struct {
	State     string `json:"state"`
	Reason    string `json:"reason,omitempty"`
	Rows      int    `json:"rows"`        // rows the journal makes
	RowHash   string `json:"row_hash"`    // of the rows the journal makes
	DBRowHash string `json:"db_row_hash"` // of the rows the database holds
	First     string `json:"first,omitempty"`
}
