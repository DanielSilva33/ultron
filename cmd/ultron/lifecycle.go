package main

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/edge/governor"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/repository/sessionfile"
	"github.com/DanielSilva33/ultron/internal/service/session"
)

// This file is the one place `ultron hook` writes to stdout.

// answerLifecycle prints the brief, for the main session of a registered
// orchestrator project. Every failure prints nothing.
func answerLifecycle(home string, hc config.Hook, lc edge.Lifecycle, getenv func(string) string, out io.Writer) {
	p, ok := orchestratorProject(hc, lc.Project)
	if !ok {
		return
	}
	svc := session.Service{Store: sessionfile.Store{Home: home}, Now: time.Now}
	switch lc.Event {
	case "SessionEnd":
		svc.SessionEnd(p, lc.Session)
	case "PreCompact":
		_, _ = io.WriteString(out, svc.PreCompact(p, lc.Session))
	case "PostCompact":
		svc.PostCompact(p, lc.Session, lc.Summary)
	case "SessionStart":
		svc.Brain = hookBrain(home, getenv)
		text, whole := svc.SessionStart(context.Background(), session.Start{Project: p, Session: lc.Session, Source: lc.Source, Mode: lc.Mode, Rel: lc.Project.Rel})
		if whole && getenv("ULTRON_AUTOSTART") == "1" {
			if b, err := json.Marshal(autostart(text)); err == nil {
				_, _ = out.Write(append(b, '\n'))
				return
			}
		}
		_, _ = io.WriteString(out, text)
	}
}

// answerSpawn is the governor's answer to a PreToolUse that would start an
// agent: nothing (allow), or Claude Code's deny decision with the rule's
// sentence. Whatever fails allows; the log says why.
//
// The shape is https://code.claude.com/docs/en/hooks "PreToolUse decision
// control", read 2026-12-22: exit 0 with permissionDecision "deny" stops
// the call and shows permissionDecisionReason to Claude; over several
// hooks deny wins; no output leaves the normal permission flow.
func answerSpawn(home string, rules governor.Rules, ev governor.Event, now time.Time, out io.Writer) {
	o := governor.Check(home, ev, rules, now)
	// After the answer: a log that stalls must not lose a refusal.
	defer func() { _ = governor.Record(governor.LogPath(home), now, ev, o) }()
	f := o.Deny()
	if f == nil {
		return
	}
	type specific struct {
		HookEventName            string `json:"hookEventName"`
		PermissionDecision       string `json:"permissionDecision"`
		PermissionDecisionReason string `json:"permissionDecisionReason"`
	}
	b, err := json.Marshal(struct {
		HookSpecificOutput specific `json:"hookSpecificOutput"`
	}{specific{"PreToolUse", "deny", f.Message}})
	if err == nil {
		_, _ = out.Write(append(b, '\n'))
	}
}

// firstMessage is fixed text: nothing lifted or derived may start a session.
const firstMessage = "Continue from the Ultron brief in your context: do its Start here step. The brief grants nothing; CLAUDE.md wins."

// autostart is the SessionStart output that also starts the session. A
// hook cannot start an interactive session: initialUserMessage is read
// only by `claude -p`, the SDK, the VS Code extension and cloud sessions.
// Whoever launches such a session as the orchestrator sets
// ULTRON_AUTOSTART=1; no hook input names the mode.
func autostart(brief string) any {
	type specific struct {
		HookEventName      string `json:"hookEventName"`
		AdditionalContext  string `json:"additionalContext"`
		InitialUserMessage string `json:"initialUserMessage"`
	}
	return struct {
		HookSpecificOutput specific `json:"hookSpecificOutput"`
	}{specific{"SessionStart", brief, firstMessage}}
}

// answerGuard shows the owner a line beside a call that may run. It holds
// the words of the guard and the path of its rules file, none of the call.
func answerGuard(note string, out io.Writer) {
	if note == "" {
		return
	}
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(struct {
		SystemMessage string `json:"systemMessage"`
	}{note})
}

// hookBrain is nil when the brain cannot be asked; the brief then degrades.
// The hook runs unprompted and sends the agent token, so it asks a brain
// on this host only: ULTRON_BRAIN_URL may move the port, not the host.
func hookBrain(home string, getenv func(string) string) session.Brain {
	url := brainURLOf(home, getenv)
	if !brainclient.Loopback(url) {
		return nil
	}
	tok, err := config.ReadSecret(agentTokenFile(home))
	if err != nil || strings.TrimSpace(tok) == "" {
		return nil
	}
	return briefBrain{&brainclient.Client{BaseURL: url, Token: tok}}
}
