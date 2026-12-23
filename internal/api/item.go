package api

import "time"

const (
	ItemsPath = "/v1/items"
	BoardPath = "/v1/board"
	// ItemsVerifyPath folds the item journal beside the rows; read
	// capability. No generated or accepted item id is lower case.
	ItemsVerifyPath = "/v1/items/verify"

	// TruncatedHeader is set on a list that left rows out: "limit" (live
	// rows, or rows of the state asked for, are past the limit), "done"
	// (older done items are not on the board) or both, comma-separated.
	TruncatedHeader = "X-Ultron-Truncated"
	TruncatedLimit  = "limit"
	TruncatedDone   = "done"
)

// ItemVerbs are the moves a token may ask for. Every other transition is
// made by code inside the brain and has no route.
var ItemVerbs = []string{"approve", "claim", "block", "unblock", "drop", "set", "grant", "revoke"}

type ItemBody struct {
	Goal       string `json:"goal"`
	Context    string `json:"context"`
	Accept     string `json:"accept"`
	OutOfScope string `json:"out_of_scope"`
}

type ItemSource struct {
	Kind       string `json:"kind"`
	ExternalID string `json:"external_id"`
	URL        string `json:"url"`
}

type ItemBlock struct {
	Kind   string `json:"kind"`
	Reason string `json:"reason"`
	Count  int    `json:"count"`
}

type ItemQuestion struct {
	Seq  int64     `json:"seq"`
	Text string    `json:"text"`
	At   time.Time `json:"at"`
}

type ItemProgress struct {
	Done  int `json:"done"`
	Total int `json:"total"`
}

// Item is a work item as /v1/board and /v1/items return it. The first seven
// fields are the board's first contract: Column is the six-way fold of
// State, Agent and RunID are its newest run (null when no run names it)
// and Tokens the sum of all its runs. Block is set only while State is blocked; Progress only
// on an epic. Lists are never null. DroppedDeps are the
// WaitingOn that never land: a set takes them out of deps. BodyOmitted: a list carries no sections
// (Body is empty); /v1/items/{id} has them.
type Item struct {
	ID          string  `json:"id"`
	Title       string  `json:"title"`
	ProjectSlug string  `json:"project_slug"`
	Column      *string `json:"column"`
	Agent       *string `json:"agent"`
	Tokens      int64   `json:"tokens"`
	RunID       *string `json:"run_id"`

	Kind         string         `json:"kind"`
	Parent       *string        `json:"parent"`
	State        string         `json:"state"`
	Priority     int            `json:"priority"`
	Order        int            `json:"order"`
	Deps         []string       `json:"deps"`
	WaitingOn    []string       `json:"waiting_on"`
	DroppedDeps  []string       `json:"dropped_deps"`
	Touches      []string       `json:"touches"`
	Body         ItemBody       `json:"body"`
	BodyOmitted  bool           `json:"body_omitted"`
	Source       *ItemSource    `json:"source"`
	OriginTrust  string         `json:"origin_trust"`
	Class        *string        `json:"class"`
	Checks       []string       `json:"checks"`
	SpecRef      *string        `json:"spec_ref"`
	Block        *ItemBlock     `json:"block"`
	Questions    []ItemQuestion `json:"questions"`
	Progress     *ItemProgress  `json:"progress"`
	Branch       *string        `json:"branch"`
	Base         *string        `json:"base"`
	Worktree     *string        `json:"worktree"`
	PRURL        *string        `json:"pr_url"`
	LandedSHA    *string        `json:"landed_sha"`
	LandedAt     *time.Time     `json:"landed_at"`
	MaxAttempts  int            `json:"max_attempts"`
	Attempts     int            `json:"attempts"`
	BudgetTokens *int64         `json:"budget_tokens"`
	RunAfter     *time.Time     `json:"run_after"`
	LaneUntil    *time.Time     `json:"lane_until"` // the operator's ok for the lane; null when there is none
	LaneBy       *string        `json:"lane_by"`
	LeaseUntil   *time.Time     `json:"lease_until"` // a running item's claim holds until then; null in any other state, or when no claim ends
	ClaimGen     int64          `json:"claim_gen"`
	CreatedAt    time.Time      `json:"created_at"`
	UpdatedAt    time.Time      `json:"updated_at"`
}

// ItemEvent is one journal line of an item. Data is the payload as it was
// journaled.
type ItemEvent struct {
	Seq     int64     `json:"seq"`
	Op      string    `json:"op"`
	By      string    `json:"by"`
	Channel string    `json:"channel"`
	At      time.Time `json:"at"`
	Data    any       `json:"data"`
}

// ItemLive is the newest verdict on the site of a send that carried the item:
// pass, fail, never (it did not arrive) or unchecked (nobody could look). SHA
// is main after the send. At is when it was found.
type ItemLive struct {
	SHA    string    `json:"sha"`
	Result string    `json:"result"`
	At     time.Time `json:"at"`
}

// ItemDetail is GET /v1/items/{id}: the item and its journal, oldest first.
type ItemDetail struct {
	Item
	Events []ItemEvent `json:"events"`
	Live   *ItemLive   `json:"live"` // null until a send that carried it was looked at
	Next   ItemNext    `json:"next"`
}

// ItemNext says who takes the item from here: lane, session or nobody, and
// the same as a sentence.
type ItemNext struct {
	Who  string `json:"who"`
	Text string `json:"text"`
}

// AnswerRequest is the owner's answer. Question is the seq of the block event
// he read.
type AnswerRequest struct {
	Answer   string `json:"answer"`
	Question int64  `json:"question"`
}

// AnswersPath lists what the owner told the board of ?project= over the last
// day, after the journal line ?after=, oldest first; read capability.
const AnswersPath = "/v1/answers"

// Answers: Head is the journal's last line, where the next look starts.
type Answers struct {
	Head    int64    `json:"head"`
	Answers []Answer `json:"answers"`
}

// Answer is an answer or an idea. Taken: somebody took the item up since.
type Answer struct {
	Seq   int64     `json:"seq"`
	ID    string    `json:"id"`
	Kind  string    `json:"kind"`
	Text  string    `json:"text"`
	At    time.Time `json:"at"`
	Taken bool      `json:"taken"`
}

// How a client that takes work up names itself in X-Ultron-Client: the loop
// of a project, and a session behind `ultron board wait`.
const (
	ClientLane = "ultron-lane"
	ClientWait = "ultron-wait"
)

// ItemRequest is the body of a create (POST /v1/items) and of a move
// (POST /v1/items/{id}/{verb}). It has no field for who acts: that is the
// class of the token. A move reads only the fields of its verb.
type ItemRequest struct {
	// create
	Op       string `json:"op,omitempty"` // add | propose (the default)
	ID       string `json:"id,omitempty"` // empty: the project's next id
	Project  string `json:"project,omitempty"`
	Kind     string `json:"kind,omitempty"` // task (the default) | epic
	Parent   string `json:"parent,omitempty"`
	DedupKey string `json:"dedup_key,omitempty"`
	Run      string `json:"run,omitempty"` // propose: the run it comes from, a claim
	// create and set; null leaves a field alone
	Title        *string     `json:"title,omitempty"`
	Goal         *string     `json:"goal,omitempty"`
	Context      *string     `json:"context,omitempty"`
	Accept       *string     `json:"accept,omitempty"`
	OutOfScope   *string     `json:"out_of_scope,omitempty"`
	Priority     *int        `json:"priority,omitempty"`
	Order        *int        `json:"order,omitempty"`
	Deps         *[]string   `json:"deps,omitempty"`
	Touches      *[]string   `json:"touches,omitempty"`
	Source       *ItemSource `json:"source,omitempty"`
	SpecRef      *string     `json:"spec_ref,omitempty"`
	Class        *string     `json:"class,omitempty"`
	Checks       *[]string   `json:"checks,omitempty"`
	MaxAttempts  *int        `json:"max_attempts,omitempty"`
	BudgetTokens *int64      `json:"budget_tokens,omitempty"`
	// claim: the generation the caller read
	ClaimGen *int64 `json:"claim_gen,omitempty"`
	Holder   string `json:"holder,omitempty"`
	// block, drop
	BlockKind string `json:"block_kind,omitempty"`
	Reason    string `json:"reason,omitempty"`
	// unblock
	Answer string `json:"answer,omitempty"`
	// grant
	LaneUntil *time.Time `json:"lane_until,omitempty"`
}

// ItemVerify is the item rows against a fold of the whole journal. State:
// ok | drift. It names items by id only, at most ItemVerifyIDs of them.
type ItemVerify struct {
	State     string   `json:"state"`
	Items     int      `json:"items"`
	Events    int      `json:"events"`
	Drifted   int      `json:"drifted"`
	IDs       []string `json:"ids,omitempty"`
	StoppedAt int64    `json:"stopped_at,omitempty"` // the event the rules refuse: later ones are not compared
}

const ItemVerifyIDs = 20
