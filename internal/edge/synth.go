package edge

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/repository/spool"
)

// Synthesize turns a hook-shaped payload observed at ts into the spool line
// the hook would have written, through the hook's own projection: same
// allowlist, same tier rules. An off cwd yields no line. The id hashes key
// instead of the clock, so a re-run sends the same ids and the brain dedups.
// o.Roots must already be expanded (ExpandRoots).
func Synthesize(p map[string]json.RawMessage, cwd string, ts time.Time, key string, o Options) ([]byte, bool, error) {
	proj := ResolveProject(cwd, o.Roots, o.Policy)
	if proj.Tier == domain.TierOff {
		return nil, false, nil
	}
	o.Now = func() time.Time { return ts }
	ev := project(p, proj, cwd, o)
	ev.ID = eventID("backfill", ev.Session, ev.Agent, ev.Event, key)
	b, err := json.Marshal(ev)
	if err == nil && len(b)+1 > spool.MaxLine {
		err = errors.New("event too large")
	}
	return b, err == nil, err
}
