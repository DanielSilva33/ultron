package main

import (
	"fmt"
	"io"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge/governor"
)

// laneFull names who fills the governor's cap, which the lane waits on like
// every spawn. It prints nothing while there is a place, or when the
// governor's state does not tell.
func laneFull(home string, now time.Time, out io.Writer) {
	u, err := userConfig(home)
	if err != nil {
		fmt.Fprintln(out, "whether the cap of agents is full is not known: config.json does not load (ultron doctor --config)")
		return
	}
	p := lanePlan(home, governorRules(u.Governor), now)
	if p.Missing != "" || p.Agents < p.Cap {
		return
	}
	st, _ := governor.Load(governor.StatePath(home), now)
	if st == nil || st.Board == nil {
		return // replaced since
	}
	fmt.Fprintf(out, "no place for a new session: the cap of %d agents is full\n", p.Cap)
	if n := st.Board.Starting(governor.RecentSpawns(home, now), now); n > 0 {
		fmt.Fprintf(out, "  %d of them only just started, and the brain does not list them yet\n", n)
	}
	liveAgents(out, st.Board, now)
}
