package main

import (
	"context"
	"maps"

	"github.com/DanielSilva33/ultron/internal/edge/fence"
	"github.com/DanielSilva33/ultron/internal/edge/lane"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// mainsLockEnv tells the fence of a gate that the lock file it installs is
// main's own. The fenced command never sees it.
const mainsLockEnv = "ULTRON_MAINS_LOCK"

// judged is chk as it runs for sha: a fence is told whose lock file it installs.
func judged(ctx context.Context, chk config.GateCheck, path, main, sha string) config.GateCheck {
	if isFenceRun(chk.Argv) && lane.MainsLock(ctx, path, main, sha) {
		env := map[string]string{mainsLockEnv: "1"}
		maps.Copy(env, chk.Env)
		chk.Env = env
	}
	return chk
}

// npmRefused is fence.NPMRefused, but for what the registry says of a package
// of main's lock file: that one installed before, so no writer can mend it.
func npmRefused(said string, mains bool) string {
	if mains && fence.RegistrySaid(said) {
		return ""
	}
	return fence.NPMRefused(said)
}
