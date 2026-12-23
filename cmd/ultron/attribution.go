package main

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/attr"
	"github.com/DanielSilva33/ultron/internal/edge/cost"
	usageadapter "github.com/DanielSilva33/ultron/internal/edge/usage"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// attributionDry rebuilds a session's attribution from its transcripts with
// no brain: each message id once, the first transcript to log it wins. The
// versions are the rows' own, as the brain would store them; the share
// histogram is every call that reached the gate, so it shows the calls
// dropped as unresolved (a message id logged by two transcripts counts twice).
func attributionDry(root, session string, out io.Writer) error {
	mains, _ := filepath.Glob(filepath.Join(root, "*", session+".jsonl"))
	subs, _ := filepath.Glob(filepath.Join(root, "*", session, "subagents", "agent-*.jsonl"))
	if len(mains)+len(subs) == 0 {
		return fmt.Errorf("no transcript for session %s", session)
	}
	// Paths never leave the host, so the dry run classifies at the full tier.
	full := func(string) domain.Tier { return domain.TierFull }
	t := attr.Report{Misses: map[string]int{}, Versions: map[string]int64{}}
	seen := map[string]bool{}
	for _, p := range append(mains, subs...) {
		rows, att, err := usageadapter.AttributeTranscript(p, 0, full)
		if err != nil {
			return err
		}
		for k, n := range att.Misses() {
			t.Misses[k] += n
		}
		for i, n := range att.Resolved() {
			t.Resolved[i] += n
		}
		for _, r := range rows {
			if seen[r.MessageID] {
				continue
			}
			seen[r.MessageID] = true
			t.Calls++
			if r.HarnessVersion != "" {
				t.Versions[r.HarnessVersion]++
			}
			if r.Ctx == nil || r.Ctx.Method != string(domain.CtxChain) {
				continue
			}
			t.Attributed++
			t.Input += r.Input + r.CacheRead + r.CacheCreation
			for i, n := range usageadapter.CtxOf(*r.Ctx).N {
				t.N[i] += n
			}
		}
	}
	return t.Check(out)
}

// attributionCheck reads the session's runs from the brain and compares the
// attributed classes with the input the brain stored for those calls.
func attributionCheck(ctx context.Context, home, brain, session string, out io.Writer) error {
	tok, err := config.ReadSecret(agentTokenFile(home))
	if err != nil {
		return fmt.Errorf("read token: %w", err)
	}
	runs, err := (&brainclient.Client{BaseURL: brain, Token: tok}).SessionRuns(ctx, session)
	if err != nil {
		return err
	}
	return attr.FromRuns(runs).Check(out)
}

// sessionFiles lists a session's transcripts, the main thread's first.
func sessionFiles(root, session string) ([]string, error) {
	mains, _ := filepath.Glob(filepath.Join(root, "*", session+".jsonl"))
	subs, _ := filepath.Glob(filepath.Join(root, "*", session, "subagents", "agent-*.jsonl"))
	if len(mains)+len(subs) == 0 {
		return nil, fmt.Errorf("no transcript for session %s", session)
	}
	return append(mains, subs...), nil
}

// fileRun is the run a transcript belongs to: agent-<id>.jsonl is <id>.
func fileRun(p string) string {
	b := strings.TrimSuffix(filepath.Base(p), ".jsonl")
	if id, ok := strings.CutPrefix(b, "agent-"); ok && filepath.Base(filepath.Dir(p)) == "subagents" {
		return id
	}
	return ""
}

// readAssistant fills the report's assistant split from the transcripts.
func readAssistant(files []string, rep *cost.Report) error {
	rep.Asst = map[string]*cost.Assistant{}
	owner := map[string]string{}
	for _, p := range files {
		run := cost.RunLabel(fileRun(p))
		a := rep.Asst[run]
		if a == nil {
			a = &cost.Assistant{}
			rep.Asst[run] = a
		}
		if err := cost.ReadAssistant(p, owner, a); err != nil {
			return fmt.Errorf("read %s: %w", filepath.Base(p), err)
		}
	}
	return nil
}

// costDry splits a session's usage from its transcripts alone: each message
// id once, the first transcript to log it wins, as attributionDry.
func costDry(root, session string, out io.Writer) error {
	files, err := sessionFiles(root, session)
	if err != nil {
		return err
	}
	full := func(string) domain.Tier { return domain.TierFull }
	rep := cost.Report{Source: "transcript rows, the rows the split sums: only write is independent (TTL split vs cache_creation)"}
	var want cost.Totals
	seen := map[string]bool{}
	for _, p := range files {
		rows, _, err := usageadapter.AttributeTranscript(p, 0, full)
		if err != nil {
			return err
		}
		for _, r := range rows {
			if seen[r.MessageID] {
				continue
			}
			seen[r.MessageID] = true
			rep.AddRow(r)
			want.Input += r.Input
			want.Output += r.Output
			want.CacheRead += r.CacheRead
			want.CacheWrite += r.CacheCreation
		}
	}
	if err := readAssistant(files, &rep); err != nil {
		return err
	}
	return rep.Check(out, want)
}

// costCheck splits the usage the brain stored for a session, checks it
// against the brain's run totals (a second query), and adds the assistant
// split from the local transcripts when they are there.
func costCheck(ctx context.Context, home, brain, root, session string, out io.Writer) error {
	tok, err := config.ReadSecret(agentTokenFile(home))
	if err != nil {
		return fmt.Errorf("read token: %w", err)
	}
	c := &brainclient.Client{BaseURL: brain, Token: tok}
	buckets, err := c.SessionUsage(ctx, session)
	if err != nil {
		return err
	}
	runs, err := c.SessionRuns(ctx, session)
	if err != nil {
		return err
	}
	rep := cost.Report{Source: "brain run totals (" + api.RunsPath + "), a query apart from the buckets"}
	for _, b := range buckets {
		rep.Add(b)
	}
	var want cost.Totals
	for _, r := range runs {
		want.Input += r.Tokens.Input
		want.Output += r.Tokens.Output
		want.CacheRead += r.Tokens.CacheRead
		want.CacheWrite += r.Tokens.CacheWrite
	}
	if files, err := sessionFiles(root, session); err != nil {
		fmt.Fprintf(out, "assistant: %v\n", err)
	} else if err := readAssistant(files, &rep); err != nil {
		return err
	}
	return rep.Check(out, want)
}
