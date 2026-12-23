package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/infra/gaterun"
)

// gatePostLimit bounds one call to the brain, gatePostWaits space the tries
// of one post: a brain that restarts as a long check ends is back in time.
const gatePostLimit = 10 * time.Second

var gatePostWaits = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 15 * time.Second, 30 * time.Second}

// gatePost posts a result until the brain answers. A result is posted even
// after Ctrl-C, but then tried once.
func gatePost[R any](ctx context.Context, send func(context.Context) (R, error), errw io.Writer) (R, error) {
	for i := 0; ; i++ {
		pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), gatePostLimit)
		resp, err := send(pctx)
		cancel()
		if err == nil || gateRefused(err) || i == len(gatePostWaits) || ctx.Err() != nil {
			return resp, err
		}
		fmt.Fprintf(errw, "ultron gate: %v; trying again in %s\n", err, gatePostWaits[i])
		select {
		case <-ctx.Done():
			return resp, err
		case <-time.After(gatePostWaits[i]):
		}
	}
}

// gateRefused: the brain read the result and said no. The same bytes get
// the same answer, so they are neither sent again nor kept.
func gateRefused(err error) bool {
	var se *brainclient.StatusError
	return errors.As(err, &se) && se.Status < 500 && se.Status != 429
}

// gateKeptPath holds the last verdict of an item's check the brain did not
// take. A run can last an hour, its post must not be what loses it.
func gateKeptPath(home, id, check string) string {
	return filepath.Join(home, "gate", id+"."+check+".json")
}

func gateKeep(path string, req api.GateRequest) error {
	req.Argv = nil // the digest stands for it
	b, err := json.Marshal(req)
	if err != nil {
		return err
	}
	return config.WriteSecret(path, b)
}

// gateKept reads a kept verdict of this very commit, check and config. Any
// other one is a run to make again.
func gateKept(path, sha, check, digest string) (gaterun.Result, bool) {
	var req api.GateRequest
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &req) != nil || req.SHA != sha || req.Check != check || req.ConfigDigest != digest {
		return gaterun.Result{}, false
	}
	out := domain.GateOutcome(req.Outcome)
	return gaterun.Result{Outcome: out, Exit: req.ExitCode, Duration: time.Duration(req.DurationMS) * time.Millisecond, Tail: req.Tail},
		out == domain.GateGreen || out == domain.GateRed
}
