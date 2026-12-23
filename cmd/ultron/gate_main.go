package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/card"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/infra/gaterun"
)

// keptMainGate is a verdict on main the brain did not take, with the digest
// of the command that gave it.
type keptMainGate struct {
	Request      api.MainGateRequest `json:"request"`
	ConfigDigest string              `json:"config_digest"`
}

// gateMainCmd is `ultron gate --main`: one check on the tip of a project's
// main branch. It gates that commit and never the main work tree, which may
// be dirty or on another branch. extra: an argument that names an item's tree.
func gateMainCmd(ctx context.Context, home, brain, tokenFile, project, name string, extra bool, out, errw io.Writer) (int, error) {
	if extra || !domain.IsItemProject(project) {
		return gateExitError, errors.New(gateUsage)
	}
	if err := brainclient.CheckURL(brain); err != nil {
		return gateExitError, fmt.Errorf("ULTRON_BRAIN_URL: %w", err)
	}
	u, err := userConfig(home)
	if err != nil {
		return gateExitError, err
	}
	g, err := u.GateConfig(home)
	if err != nil {
		return gateExitError, err
	}
	checks := g.Checks[project]
	if name == "" {
		if len(checks) != 1 {
			return gateExitError, fmt.Errorf("config.json's gate block has %d checks for project %s: pass --check", len(checks), project)
		}
		for name = range checks {
		}
	}
	chk, ok := checks[name]
	if !ok {
		return gateExitError, fmt.Errorf("config.json's gate block has no check %q for project %s", name, project)
	}
	if err := fencedCheck(home, project, chk.Argv); err != nil {
		return gateExitError, err
	}
	r, err := g.Repo(project)
	if err != nil {
		return gateExitError, err
	}
	repo := card.Repo(r)
	sha, err := repo.Tip(ctx)
	if err != nil {
		return gateExitError, err
	}
	top, err := repo.Local(ctx, sha)
	if err != nil {
		return gateExitError, err
	}
	tok, err := config.ReadSecret(tokenFile)
	if err != nil {
		return gateExitError, fmt.Errorf("edge token (run `ultron token init`): %w", err)
	}
	c := &brainclient.Client{BaseURL: brain, Token: tok}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), gatePostLimit)
	st, err := c.MainGateStatus(sctx, project, sha)
	cancel()
	if err != nil {
		return gateExitError, err
	}
	if !slices.Contains(st.Checks, name) {
		return gateExitError, fmt.Errorf("the brain takes no main gate %q for %s, only %q: gate an item with it first", name, project, st.Checks)
	}

	kept := filepath.Join(home, "gate", "main."+project+"."+name+".json")
	say := func(outcome, note string) (int, error) {
		fmt.Fprintf(out, "gate main %s %s @%s: %s%s\n", project, name, sha, outcome, note)
		switch domain.GateOutcome(outcome) {
		case domain.GateGreen:
			return gateExitGreen, nil
		case domain.GateRed:
			return gateExitRed, nil
		}
		return gateExitNotRun, nil
	}
	// The first verdict at a commit stands. A red is posted again below: it
	// counts once, but its item may have found no room the first time.
	stored := domain.GateOutcome(st.Outcomes[name])
	if stored != "" {
		_ = os.Remove(kept)
	}
	if stored != "" && stored != domain.GateRed {
		return say(string(stored), " (the verdict this commit already had)")
	}
	post := func(res gaterun.Result, note string) (int, error) {
		req := api.MainGateRequest{Project: project, SHA: sha, Check: name, Outcome: string(res.Outcome), Seconds: int64(res.Duration / time.Second), Tail: res.Tail}
		if res.Outcome == domain.GateNotRun {
			note = ": " + res.Why
			req.Tail = append(slices.Clone(res.Tail), gaterun.Line("gate did not run: "+res.Why))
			req.Tail = req.Tail[max(0, len(req.Tail)-domain.GateTailMax):]
		}
		resp, err := gatePost(ctx, func(ctx context.Context) (api.MainGateResponse, error) { return c.MainGate(ctx, req) }, errw)
		if err != nil {
			err = fmt.Errorf("the result (%s) was not posted: %w", res.Outcome, err)
			if gateRefused(err) {
				_ = os.Remove(kept)
				return gateExitError, err
			}
			if res.Outcome == domain.GateNotRun {
				return gateExitError, err
			}
			b, kerr := json.Marshal(keptMainGate{Request: req, ConfigDigest: chk.Digest()})
			if kerr == nil {
				kerr = config.WriteSecret(kept, b)
			}
			if kerr != nil {
				return gateExitError, fmt.Errorf("%w; it could not be kept either: %w", err, kerr)
			}
			return gateExitError, fmt.Errorf("%w; it is kept: the next `ultron gate --main` at this commit posts it without a run", err)
		}
		if res.Outcome != domain.GateNotRun {
			_ = os.Remove(kept)
			if !resp.Fresh {
				note = " (the verdict this commit already had)"
			}
		}
		if resp.Count > 0 {
			note += fmt.Sprintf("; red at %d commit(s) of main", resp.Count)
			switch {
			case resp.Filed:
				note += ", filed " + resp.Item
			case resp.Held == domain.HeldOpen:
				note += ", " + resp.Item + " is open"
			default:
				note += ", no item filed: " + resp.Held
			}
		}
		return say(resp.Outcome, note)
	}

	if stored == domain.GateRed {
		return post(gaterun.Result{Outcome: stored}, "")
	}
	var k keptMainGate
	if b, err := os.ReadFile(kept); err == nil && json.Unmarshal(b, &k) == nil && k.ConfigDigest == chk.Digest() &&
		k.Request.Project == project && k.Request.Check == name && k.Request.SHA == sha {
		if o := domain.GateOutcome(k.Request.Outcome); o == domain.GateGreen || o == domain.GateRed {
			return post(gaterun.Result{Outcome: o, Duration: time.Duration(k.Request.Seconds) * time.Second, Tail: k.Request.Tail},
				" (an earlier run, whose post had failed)")
		}
	}
	res, err := gateRun(ctx, g, judged(ctx, chk, top, repo.Main, sha), filepath.Join(g.Work, project), name, top, sha, errw, func() string {
		switch now, err := repo.Tip(ctx); {
		case err != nil:
			fmt.Fprintln(errw, "ultron gate:", err)
			return "the main branch could not be read after the wait for the lock"
		case now != sha:
			return "main moved while waiting for the lock"
		}
		return ""
	})
	if err != nil {
		return gateExitError, err
	}
	return post(res, "")
}
