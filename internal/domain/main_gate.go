package domain

import (
	"context"
	"slices"
	"time"
)

// MainGate is one run of a project's check on its main branch at one sha. It
// proves nothing for an item: a red one is a signal, a green one is kept.
type MainGate struct {
	Project, SHA, CheckName string
	Outcome                 GateOutcome
	Seconds                 int64
	Tail                    []string
	At                      time.Time
}

// MainGateCheck is the check name every project's main gate may use. Any
// other one is a name the project's item gates had first.
const MainGateCheck = "gate"

const mainGateSecondsMax = 7 * 24 * 60 * 60

func (g MainGate) Valid() error {
	switch {
	case !IsItemProject(g.Project):
		return itemInvalid("project %q", g.Project)
	case !shaRE.MatchString(g.SHA):
		return itemInvalid("sha: want the 40 hex digits of main's tip")
	case !IsCheckName(g.CheckName):
		return itemInvalid("check: not a check's name")
	case !slices.Contains([]GateOutcome{GateGreen, GateRed, GateNotRun}, g.Outcome):
		return itemInvalid("outcome %q", g.Outcome)
	case g.Seconds < 0 || g.Seconds > mainGateSecondsMax:
		return itemInvalid("seconds is out of range")
	case len(g.Tail) > GateTailMax:
		return itemInvalid("tail: over %d lines", GateTailMax)
	}
	for _, l := range g.Tail {
		if err := line("tail", l, itemLineMax); err != nil {
			return err
		}
	}
	return nil
}

// Signal is what a red g reports. The check's name is the fingerprint: the
// brain reads no test name out of a tail the edge sent.
func (g MainGate) Signal() SignalObs {
	return SignalObs{Project: g.Project, Kind: SignalGateRed, Fingerprint: g.CheckName, Evidence: []string{g.SHA}}
}

// MainGateTx stores a main gate and the signal it raises together.
type MainGateTx interface {
	SignalTx
	// RecordMainGate stores g. A check that already has a green or red
	// result at the sha keeps it: stored is that one and fresh is false.
	RecordMainGate(ctx context.Context, g MainGate) (stored GateOutcome, fresh bool, err error)
	// Rearm lets go of the item o's signal filed when the operator dropped
	// it and the check was green on main since the signal's last red, so the
	// next observation files again. It keeps the count.
	Rearm(ctx context.Context, o SignalObs) error
	// ClearHold forgets why the last observation of o's signal filed nothing.
	ClearHold(ctx context.Context, o SignalObs) error
	// MainGatesAt reads the green or red result of each check at a sha.
	MainGatesAt(ctx context.Context, project, sha string) (map[string]GateOutcome, error)
	// GateChecks lists the check names with a green or red item gate in the
	// project.
	GateChecks(ctx context.Context, project string) ([]string, error)
}
