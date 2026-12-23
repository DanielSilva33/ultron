package domain

import (
	"strings"
	"time"
)

// GateLandedLater are the moves of a landing the operator answers for: main
// holds the approved head under landed, a later commit of its branch. The
// reason stays in the journal.
func GateLandedLater(itemID, head, landed, proof, reason string, at time.Time) []ItemEvent {
	evs := GateLanded(itemID, head, landed, proof, at)
	evs[0].By, evs[0].Data.Reason = PrincipalOperator, reason
	return evs
}

// landedBy holds a watch to who may say it, at replay too: code proves a
// landing and gives no reason, the operator gives one.
func landedBy(ev ItemEvent) error {
	said := strings.TrimSpace(ev.Data.Reason) != ""
	switch {
	case ev.By == PrincipalOperator && !said:
		return itemInvalid("reason: closing at a later commit needs one")
	case ev.By != PrincipalOperator && ev.Data.Reason != "":
		return itemInvalid("reason: only the operator closes at a later commit")
	}
	return kept("reason", ev.Data.Reason, itemLineMax, false)
}
