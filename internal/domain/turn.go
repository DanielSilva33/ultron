package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"time"
)

// MaxTurnText caps a stored turn, in runes (the turn.text CHECK).
const MaxTurnText = 8192

const (
	TurnHuman    = "human"    // what a person typed
	TurnFinal    = "final"    // the agent's last text of an exchange
	TurnHandback = "handback" // a subagent's report to its caller
	TurnWorker   = "worker"   // the final answer of a session the lane opened; never a person's word

	OriginTyped  = "typed"
	OriginPasted = "pasted" // a pasted block was cut to its head
	OriginAgent  = "agent"

	TurnActive      = "active"
	TurnQuarantined = "quarantined" // reads like an instruction: kept, never searched
)

// Turn is one stored row of a session's raw stream.
type Turn struct {
	UID     string
	Project string
	Session string
	Run     string // agent id, or the session id for the main run
	Seq     int64
	Role    string
	Origin  string
	Status  string
	TS      time.Time
	Text    string
	SHA     string
	Item    string // a worker's: the item it worked on
}

// TextSHA is the hex sha256 a turn carries for its text.
func TextSHA(text string) string {
	h := sha256.Sum256([]byte(text))
	return hex.EncodeToString(h[:])
}

// TurnUID names a turn by what it says and when, never by where its line
// sits: a rewritten or copied transcript yields the same uid.
func TurnUID(project, role, ts, sha string) string {
	return TextSHA("turn\x00" + project + "\x00" + role + "\x00" + ts + "\x00" + sha)
}

// TurnQuery is the turn leg's OR query over one project; an empty filter
// takes all.
type TurnQuery struct {
	Text, Project, Role, Session string
	Since                        time.Time
	Limit                        int
}

// TurnPurge names what a purge deletes: exactly one of a session, a project
// or everything said before a time.
type TurnPurge struct {
	Session, Project string
	Before           time.Time
}
