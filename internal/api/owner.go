package api

import "time"

const (
	OwnerCodesPath    = "/v1/owner/codes"    // POST, operator: a new code
	OwnerSessionPath  = "/v1/owner/session"  // the page's: trade a code, ask, end
	OwnerSessionsPath = "/v1/owner/sessions" // DELETE, operator: end them all
)

// OwnerCode opens one browser, once. It is shown here and nowhere again.
type OwnerCode struct {
	Code      string    `json:"code"`
	ExpiresAt time.Time `json:"expires_at"`
}

type OwnerTrade struct {
	Code string `json:"code"`
}

// OwnerToken is what the page keeps and sends as its bearer. It is shown here
// and nowhere again.
type OwnerToken struct {
	Token string    `json:"token"`
	Until time.Time `json:"until"`
}

// OwnerState says whether the bearer that asks is the owner's.
type OwnerState struct {
	Owner bool       `json:"owner"`
	Since *time.Time `json:"since,omitempty"`
	Until *time.Time `json:"until,omitempty"`
}

type OwnerClosed struct {
	Ended int `json:"ended"`
}
