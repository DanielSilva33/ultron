// Package domain holds Ultron's types and rules. It does no I/O.
package domain

import "time"

// Class is a principal class. A token belongs to exactly one class.
type Class string

const (
	ClassEdge     Class = "edge"     // ingest only
	ClassAgent    Class = "agent"    // scoped read + propose
	ClassOperator Class = "operator" // curate, all scopes

	// ClassOwner is the owner's browser. Classes and Valid leave it out: its
	// token comes only from a code of `ultron board open`, never from a file.
	ClassOwner Class = "owner"
)

const (
	// OwnerCodeTTL is how long the code of `ultron board open` can be traded.
	OwnerCodeTTL = 5 * time.Minute
	// OwnerSessionTTL is how long a browser stays the owner's.
	OwnerSessionTTL = 90 * 24 * time.Hour
)

// OwnerSession is one browser that is the owner's.
type OwnerSession struct{ Since, Until time.Time }

// Classes lists every token class, in a stable order.
var Classes = []Class{ClassEdge, ClassAgent, ClassOperator}

func (c Class) Valid() bool {
	switch c {
	case ClassEdge, ClassAgent, ClassOperator:
		return true
	}
	return false
}

// Capability is what a route requires. Production capabilities (C3) are
// absent from this set on purpose: no token can ever hold one.
type Capability string

const (
	CapIngest  Capability = "ingest"
	CapRead    Capability = "read"
	CapPropose Capability = "propose"
	CapCurate  Capability = "curate"
	// CapSearch reads docs and memories of the scopes a project may see. It
	// is apart from CapRead so the edge token can hold it without the run
	// and usage routes.
	CapSearch Capability = "search"
	// CapGate posts what code on the operator's machine proved: a gate
	// result. The agent class never holds it: a writer must not be able to
	// post its own green gate.
	CapGate Capability = "gate"
	// CapHarvest stores what a model read out of a person's turns. The edge
	// reads the transcripts, so it holds this; the quote check, the lints
	// and the budget are the brain's.
	CapHarvest Capability = "harvest"
	// CapApprove posts an approving verdict. The edge token is held by every
	// process of the user, the writer's included, so it files changes only.
	CapApprove Capability = "approve"
	// CapAnswer answers the question a blocked item waits on, as the owner.
	// No process of the user may hold it but his browser and his own token.
	CapAnswer Capability = "answer"
	// CapSuggest sends an idea, as the owner.
	CapSuggest Capability = "suggest"
)

var grants = map[Class]map[Capability]bool{
	ClassEdge:     {CapIngest: true, CapGate: true, CapHarvest: true}, // no search until a consumer exists
	ClassAgent:    {CapRead: true, CapPropose: true, CapSearch: true},
	ClassOperator: {CapRead: true, CapPropose: true, CapCurate: true, CapSearch: true, CapGate: true, CapApprove: true, CapAnswer: true, CapSuggest: true},
	ClassOwner:    {CapRead: true, CapSearch: true, CapAnswer: true, CapSuggest: true},
}

// Allows reports whether class c holds capability cap.
func (c Class) Allows(cap Capability) bool {
	return grants[c][cap]
}
