// Package attrfix builds synthetic Claude Code 2.1.339+ transcripts for the
// attribution tests: small made-up shapes, never a real system prompt or
// tool listing.
package attrfix

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/DanielSilva33/ultron/internal/edge/attr"
)

// Builder appends transcript lines in file order.
type Builder struct {
	Session, Cwd, Version, Agent string
	lines                        []string
	n                            int
}

func (b *Builder) add(m map[string]any) {
	b.n++
	m["sessionId"], m["timestamp"] = b.Session, fmt.Sprintf("2026-12-17T10:%02d:%02d.000Z", b.n/60, b.n%60)
	if b.Version != "" {
		m["version"] = b.Version
	}
	if b.Cwd != "" {
		m["cwd"] = b.Cwd
	}
	if b.Agent != "" {
		m["agentId"] = b.Agent
	}
	var buf bytes.Buffer
	e := json.NewEncoder(&buf)
	e.SetEscapeHTML(false) // the harness writes JSON.stringify output
	if err := e.Encode(m); err != nil {
		panic(err)
	}
	b.lines = append(b.lines, strings.TrimSuffix(buf.String(), "\n"))
}

// Lines returns the transcript so far.
func (b *Builder) Lines() []string { return append([]string(nil), b.lines...) }

// Raw appends a line as is.
func (b *Builder) Raw(l string) { b.lines = append(b.lines, l) }

func (b *Builder) Shape(hash, system string, tools []any) {
	b.add(map[string]any{"type": "api-request-shape", "shapeHash": hash,
		"shape": map[string]any{"system": []any{map[string]any{"type": "text", "text": system}}, "tools": tools}})
}

// User logs a user line and returns its hash.
func (b *Builder) User(content any, meta bool) string {
	m := map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": content}}
	if meta {
		m["isMeta"] = true
	}
	b.add(m)
	return attr.MessageHash("user", content)
}

// Blob logs a wire-only message and returns its hash.
func (b *Builder) Blob(role string, content any) string {
	h := attr.MessageHash(role, content)
	b.add(map[string]any{"type": "api-request-blob", "hash": h, "message": map[string]any{"role": role, "content": content}})
	return h
}

func (b *Builder) Attachment(typ, text string) {
	b.add(map[string]any{"type": "attachment", "attachment": map[string]any{"type": typ},
		"rendered": []any{map[string]any{"type": "text", "content": text}}})
}

func (b *Builder) Request(id, base string, keep int, tail []string, source, shape string) {
	m := map[string]any{"type": "api-request", "id": id, "keep": keep, "tail": tail, "querySource": source, "shapeHash": shape}
	if base != "" {
		m["base"] = base
	}
	b.add(m)
}

// Assistant logs a message one line per block, as the harness does, and
// returns the hash of the whole message.
func (b *Builder) Assistant(id, ref string, blocks []any, input, cacheRead int64) string {
	for _, bl := range blocks {
		b.add(map[string]any{"type": "assistant", "requestRef": ref, "message": map[string]any{
			"id": id, "model": "claude-opus-x", "role": "assistant", "content": []any{bl},
			"usage": map[string]any{"input_tokens": input, "output_tokens": 50, "cache_read_input_tokens": cacheRead, "cache_creation_input_tokens": 0}}})
	}
	return attr.MessageHash("assistant", blocks)
}

// Pad repeats a phrase to n bytes.
func Pad(phrase string, n int) string {
	return strings.Repeat(phrase+" ", n/len(phrase)+1)[:n]
}

func text(s string) map[string]any { return map[string]any{"type": "text", "text": s} }

func toolUse(id, name string, in map[string]any) map[string]any {
	return map[string]any{"type": "tool_use", "id": id, "name": name, "input": in}
}

func result(id string, content any) map[string]any {
	return map[string]any{"type": "tool_result", "tool_use_id": id, "content": content}
}

// Calls are the message ids Demo logs, in order.
var Calls = []string{"msg_d1", "msg_d2", "msg_d3", "msg_d4"}

// Demo is a four-call session in cwd that touches every class: a brief, a
// CLAUDE.md attachment and read, a lessons read, a file read, tool output
// with an image, a skill, a subagent handback, a wire-only reminder, and a
// rewind (keep < len(base)). Inputs are recorded within 2% of the estimate.
func Demo(session, cwd string) []string {
	b := &Builder{Session: session, Cwd: cwd, Version: "2.1.345"}
	tools := []any{map[string]any{"name": "Read", "description": Pad("Reads a file of demo-app.", 700),
		"input_schema": map[string]any{"type": "object", "properties": map[string]any{"file_path": map[string]any{"type": "string"}}}}}
	b.Shape("shape-1", Pad("You are a demo coding agent.", 2000), tools)
	brief := b.User(Pad("Ship the demo-app login page.", 600), false)
	rules := Pad("Demo-app rules: keep handlers thin.", 400)
	b.Attachment("instructions", rules)
	meta := b.User([]any{text("<system-reminder>\n" + rules + "\n</system-reminder>")}, true)
	b.Request("req-1", "", 0, []string{brief, meta}, "repl_main_thread", "shape-1")
	a1 := b.Assistant("msg_d1", "req-1", []any{text(Pad("I will read the project rules first.", 1000)),
		toolUse("tu-1", "Read", map[string]any{"file_path": "/Users/alice/code/demo-app/CLAUDE.md"})}, 3, 1525)
	r1 := b.User([]any{result("tu-1", Pad("# demo-app CLAUDE.md", 800))}, false)
	b.Request("req-2", "req-1", 2, []string{a1, r1}, "repl_main_thread", "shape-1")
	a2 := b.Assistant("msg_d2", "req-2", []any{text(Pad("Now the lessons, the code and a skill.", 1500)),
		toolUse("tu-2", "Read", map[string]any{"file_path": "/Users/alice/notes/lessons/app.md"}),
		toolUse("tu-3", "Bash", map[string]any{"command": "go test ./..."}),
		toolUse("tu-4", "Read", map[string]any{"file_path": "/Users/alice/code/demo-app/main.go"}),
		toolUse("tu-5", "Skill", map[string]any{"skill": "demo"}),
		toolUse("tu-6", "Agent", map[string]any{"prompt": "review"})}, 3, 2215)
	r2 := b.User([]any{
		result("tu-2", Pad("Lesson: test the handler.", 700)),
		result("tu-3", []any{text(Pad("ok demo-app 0.2s", 900)), map[string]any{"type": "image", "source": map[string]any{"type": "base64", "data": "iVBORw0K"}}}),
		result("tu-4", Pad("package main", 1200)),
		result("tu-5", Pad("Skill demo: steps.", 500)),
		result("tu-6", Pad("Review done: approve.", 600)),
	}, false)
	reminder := b.Blob("user", []any{text("<system-reminder>\n" + Pad("Harness note for demo-app.", 300) + "\n</system-reminder>")})
	b.Request("req-3", "req-2", 4, []string{a2, r2, reminder}, "repl_main_thread", "shape-1")
	b.Assistant("msg_d3", "req-3", []any{text(Pad("Tests pass; done.", 400))}, 3, 5690)
	again := b.User(Pad("Actually, start over with a smaller page.", 300), false)
	b.Request("req-4", "req-3", 2, []string{again}, "repl_main_thread", "shape-1")
	b.Assistant("msg_d4", "req-4", []any{text("ok")}, 3, 1650)
	return b.Lines()
}
