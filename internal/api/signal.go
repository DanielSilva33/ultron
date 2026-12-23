package api

import "time"

const SignalsPath = "/v1/signals"

// SignalRequest reports one observation of a signal. Fingerprint is a token
// of the kind's allowlist (a doctor check name); Evidence holds ids, never
// text.
type SignalRequest struct {
	Project     string   `json:"project"`
	Kind        string   `json:"kind"`
	Fingerprint string   `json:"fingerprint"`
	Evidence    []string `json:"evidence,omitempty"`
	// Reason is a token of the kind's own list, for a kind that takes one.
	// Over says that the fact passed, for a kind that ends by itself: its
	// item is closed unless somebody works on it.
	Reason string `json:"reason,omitempty"`
	Over   bool   `json:"over,omitempty"`
}

// SignalResponse is what the observation did. ItemID is the item the signal
// points at ("" when it never filed one), Filed whether this report filed
// it, Held why it filed nothing.
type SignalResponse struct {
	Count  int64  `json:"count"`
	ItemID string `json:"item_id"`
	Filed  bool   `json:"filed"`
	Held   string `json:"held"`
}

// GateRequest posts one run of an item's check at a sha, to
// POST /v1/items/{id}/gate. Outcome is green, red or not_run.
type GateRequest struct {
	SHA        string   `json:"sha"`
	Check      string   `json:"check"`
	Outcome    string   `json:"outcome"`
	ExitCode   int      `json:"exit_code"`
	DurationMS int64    `json:"duration_ms"`
	Tail       []string `json:"tail,omitempty"`
	// Argv is the command the edge ran, ConfigDigest the sha256 of the
	// check's config block. The brain stores both and verifies neither.
	Argv         []string `json:"argv"`
	ConfigDigest string   `json:"config_digest"`
}

// GateStatus answers GET /v1/items/{id}/gate?sha=: what `ultron gate` reads
// before a run. Outcomes holds the green or red result each check has at the sha.
type GateStatus struct {
	Project  string            `json:"project"`
	State    string            `json:"state"`
	Checks   []string          `json:"checks"`
	Outcomes map[string]string `json:"outcomes"`
}

// GateResponse: Outcome is the sha's stored verdict (an earlier one when
// Fresh is false), State the item's state after the call, Moved whether
// this call took it to review.
type GateResponse struct {
	Outcome string `json:"outcome"`
	Fresh   bool   `json:"fresh"`
	State   string `json:"state"`
	Moved   bool   `json:"moved"`
}

// VerdictRequest posts a review verdict on an item's gated head, to
// POST /v1/items/{id}/verdict. Verdict is approve or changes; By names who
// gave it ("" is the token class).
type VerdictRequest struct {
	SHA     string `json:"sha"`
	Verdict string `json:"verdict"`
	By      string `json:"by,omitempty"`
	// Seen: the journal line (GateHead.Pos) an approval's reviewer read the
	// item at. Why: the words of a request for changes, the operator's only.
	Seen int64  `json:"seen,omitempty"`
	Why  string `json:"why,omitempty"`
}

// MoveResponse answers a verdict and a landing: the item's state after the
// call and whether this call moved it.
type MoveResponse struct {
	State string `json:"state"`
	Moved bool   `json:"moved"`
}

// GateHead answers GET /v1/items/{id}/verdict: the item's gated head (SHA
// and Outcome, "" while it has none), the newest verdict when it is about
// that head, and ApprovedSHA, the newest approved sha: the one a landing
// names, which is not the head once something was gated after it.
type GateHead struct {
	Project     string `json:"project"`
	State       string `json:"state"`
	SHA         string `json:"sha"`
	Outcome     string `json:"outcome"`
	Verdict     string `json:"verdict"`
	By          string `json:"by"`
	ApprovedSHA string `json:"approved_sha"`
	LandedSHA   string `json:"landed_sha"`
	// Pos is the item's newest journal line: a brain that answers 0 is older
	// than the rule and takes no claim. Refused is the operator's request for
	// changes while it holds sha or nothing was approved since; Late is what
	// he is told when it came after a landing's claim.
	Pos     int64        `json:"pos,omitempty"`
	Refused *GateRefusal `json:"refused,omitempty"`
	Late    string       `json:"late,omitempty"`
}

// GateRefusal is the operator's request for changes: its journal line, the
// commit he named, who he is there and his words.
type GateRefusal struct {
	Line int64  `json:"line"`
	SHA  string `json:"sha"`
	By   string `json:"by"`
	Why  string `json:"why,omitempty"`
}

// ClaimRequest is posted to POST /v1/items/{id}/landing right before main
// moves to head_sha. ClaimResponse is the journal line the claim left; a 409
// with the code approval_ended says whose word stands against it.
type ClaimRequest struct {
	HeadSHA string `json:"head_sha"`
}

type ClaimResponse struct {
	Pos int64 `json:"pos"`
}

// LandedRequest posts the proof that main holds an item's approved head,
// to POST /v1/items/{id}/landed. LandedSHA is the commit of main that
// brought it in; Proof is where main was read, "remote" or "local". Reason is
// the operator's alone: main holds the head under LandedSHA, a later commit.
type LandedRequest struct {
	HeadSHA   string `json:"head_sha"`
	LandedSHA string `json:"landed_sha"`
	Proof     string `json:"proof"`
	Reason    string `json:"reason,omitempty"`
}

// LiveRequest posts what was found on the site of the send that carried an
// item, to POST /v1/items/{id}/live: ItemLive's result and commit.
type LiveRequest struct {
	SHA    string `json:"sha"`
	Result string `json:"result"`
	// At is when the executor found it; none, or one in the future, is now.
	At time.Time `json:"at,omitzero"`
}

// LiveResponse: Fresh is false when the brain had that verdict already.
type LiveResponse struct {
	State string `json:"state"`
	Fresh bool   `json:"fresh"`
}
