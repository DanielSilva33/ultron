package main

import (
	"os"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/edge/governor"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// runHook is fail-open by contract: whatever happens, exit 0, so Claude
// Code never sees an error. It prints nothing, except the session brief
// to an orchestrator session (answerLifecycle) and the governor's refusal
// of a spawn (answerSpawn).
func runHook(start time.Time) {
	defer func() {
		recover()
		os.Exit(0)
	}()
	home, err := config.Home()
	if err != nil {
		return
	}
	o := edge.HookOptionsFromEnv(start, config.SpoolDir(home))
	o.Host, _ = os.Hostname()
	o.TurnsDir, o.LostPath = config.TurnsDir(home), config.HookLostPath(home)
	if o.Off { // before the config, which may not load
		_, _, _ = edge.Run(os.Stdin, o)
		return
	}
	hc, err := config.LoadHook(home)
	if err != nil {
		// A broken config may have meant "off": record the failure, capture nothing.
		_ = edge.WriteConfigError(o)
		// A halt needs no config; the other rules stay at observe.
		if governor.ReadHalt(home) != nil {
			if spawn := edge.ReadSpawn(os.Stdin); spawn != nil {
				answerSpawn(home, governor.DefaultRules(), *spawn, time.Now(), os.Stdout)
			}
		}
		return
	}
	o.Roots, o.Policy = hc.Roots, hc.Policy
	if hc.Host.Name != "" {
		o.Host = hc.Host.Name
	}
	_, lc, spawn, _ := edge.Handle(os.Stdin, o)
	if lc != nil {
		answerLifecycle(home, hc, *lc, os.Getenv, os.Stdout)
	}
	if spawn != nil {
		answerSpawn(home, governorRules(hc.Governor), *spawn, time.Now(), os.Stdout)
	}
}
