// Package waste finds token waste in Claude Code transcripts and prices each
// finding at list price. It reads local files only and keeps what it
// needs to detect: sizes, counts, tool names, file paths and command text.
// A finding carries sizes, counts, a file path or a command head, never
// content.
package waste

import (
	"bufio"
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge"
)

// Tool is one tool call and the size of its result.
type Tool struct {
	ID, Name string
	Path     string // Read: file_path
	Lo, Hi   int    // Read: the line window, Hi MaxInt when it runs to the end
	Cmd      string // Bash: the command, in memory only
	To       string // SendMessage: the agent it wakes
	Desc     string // Agent: its description
	Agent    string // Agent: the run it launched
	Result   int64  // bytes of result text
	Done     bool   // a result was logged
}

// Call is one API call: a message id with its usage and tool calls.
type Call struct {
	ID, Model                            string
	TS                                   time.Time
	Input, Output, Read, Write, W5m, W1h int64
	Tools                                []*Tool
	Skip                                 bool // outside the scope: kept for turn order only
}

// Ctx is the call's prompt size.
func (c *Call) Ctx() int64 { return c.Input + c.Read + c.Write }

// Run is one transcript: the main thread (Agent "") or a subagent.
type Run struct {
	Project, Session, Agent string
	Calls                   []*Call
	Orchestrator            bool // ran the item's agents, is not of the item
	ends                    []int
}

// Label names the run in a finding.
func (r *Run) Label() string {
	if r.Agent == "" {
		return "main"
	}
	return r.Agent
}

// last is the last call whose context still holds what call i added. A
// call with under half the context of the one before starts over (a
// compaction), and what came before it is gone.
func (r *Run) last(i int) int {
	if r.ends == nil {
		r.ends = make([]int, len(r.Calls))
		for j := len(r.Calls) - 1; j >= 0; j-- {
			r.ends[j] = j
			if j+1 < len(r.Calls) && 2*r.Calls[j+1].Ctx() >= r.Calls[j].Ctx() {
				r.ends[j] = r.ends[j+1]
			}
		}
	}
	return r.ends[i]
}

// w1h reports whether the run writes its cache with the 1h TTL.
func (r *Run) w1h() bool {
	for _, c := range r.Calls {
		if c.W1h > 0 {
			return true
		}
	}
	return false
}

// Reader reads transcripts with doctor --attribution's rules: a message id
// counts once, its block lines merge (usage only grows), and the first
// transcript to log an id owns it, so a resumed session's copies are dropped.
type Reader struct {
	owner map[string]string
	tools map[string]*Tool
}

func NewReader() *Reader {
	return &Reader{owner: map[string]string{}, tools: map[string]*Tool{}}
}

type rawLine struct {
	Type      string `json:"type"`
	Timestamp string `json:"timestamp"`
	Message   struct {
		ID    string `json:"id"`
		Model string `json:"model"`
		Usage *struct {
			Input         int64 `json:"input_tokens"`
			Output        int64 `json:"output_tokens"`
			CacheCreation int64 `json:"cache_creation_input_tokens"`
			CacheRead     int64 `json:"cache_read_input_tokens"`
			Split         *struct {
				W5m int64 `json:"ephemeral_5m_input_tokens"`
				W1h int64 `json:"ephemeral_1h_input_tokens"`
			} `json:"cache_creation"`
		} `json:"usage"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	Result json.RawMessage `json:"toolUseResult"`
}

type rawBlock struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Text      string          `json:"text"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
}

type rawInput struct {
	FilePath    string          `json:"file_path"`
	Offset      json.RawMessage `json:"offset"`
	Limit       json.RawMessage `json:"limit"`
	Command     string          `json:"command"`
	Description string          `json:"description"`
	To          string          `json:"to"`
	Recipient   string          `json:"recipient"`
}

var (
	toolUseKey    = []byte(`"tool_use"`)
	toolResultKey = []byte(`"tool_result"`)
	usageKey      = []byte(`"usage"`)
)

// Read parses one transcript into a run. project and session come from the
// path: <root>/<project>/<session>.jsonl, or
// <root>/<project>/<session>/subagents/agent-<id>.jsonl.
func (rd *Reader) Read(path string) (*Run, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	run := runOf(path)
	calls := map[string]*Call{}
	r := bufio.NewReaderSize(f, 1<<20)
	for {
		b, _, skipped, partial, err := edge.ReadLine(r, edge.MaxTranscriptLine)
		if err != nil {
			return nil, err
		}
		if !skipped && (bytes.Contains(b, toolUseKey) || bytes.Contains(b, toolResultKey) || bytes.Contains(b, usageKey)) {
			rd.line(path, b, run, calls)
		}
		if partial {
			return run, nil
		}
	}
}

func runOf(path string) *Run {
	base := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	dir := filepath.Dir(path)
	if id, ok := strings.CutPrefix(base, "agent-"); ok && filepath.Base(dir) == "subagents" {
		sess := filepath.Dir(dir)
		return &Run{Project: filepath.Base(filepath.Dir(sess)), Session: filepath.Base(sess), Agent: id}
	}
	return &Run{Project: filepath.Base(dir), Session: base}
}

func (rd *Reader) line(path string, b []byte, run *Run, calls map[string]*Call) {
	var l rawLine
	if json.Unmarshal(b, &l) != nil || len(l.Message.Content) == 0 || l.Message.Content[0] != '[' {
		return
	}
	var blocks []rawBlock
	switch l.Type {
	case "assistant":
		u := l.Message.Usage
		id := l.Message.ID
		if u == nil || id == "" || strings.HasPrefix(l.Message.Model, "<") {
			return
		}
		if p, ok := rd.owner[id]; ok && p != path {
			return
		}
		rd.owner[id] = path
		c := calls[id]
		if c == nil {
			c = &Call{ID: id, Model: l.Message.Model}
			c.TS, _ = time.Parse(time.RFC3339Nano, l.Timestamp)
			calls[id] = c
			run.Calls = append(run.Calls, c)
		}
		c.Input, c.Output = max(c.Input, u.Input), max(c.Output, u.Output)
		c.Read, c.Write = max(c.Read, u.CacheRead), max(c.Write, u.CacheCreation)
		if s := u.Split; s != nil {
			c.W5m, c.W1h = max(c.W5m, s.W5m), max(c.W1h, s.W1h)
		}
		if json.Unmarshal(l.Message.Content, &blocks) != nil {
			return
		}
		for _, k := range blocks {
			if k.Type != "tool_use" || k.ID == "" || rd.tools[k.ID] != nil {
				continue
			}
			t := &Tool{ID: k.ID, Name: k.Name}
			var in rawInput
			if json.Unmarshal(k.Input, &in) == nil {
				t.Path, t.Cmd, t.Desc = in.FilePath, in.Command, in.Description
				t.Lo, t.Hi = window(in.Offset, in.Limit)
				t.To = in.To
				if t.To == "" {
					t.To = in.Recipient
				}
			}
			rd.tools[k.ID] = t
			c.Tools = append(c.Tools, t)
		}
	case "user":
		if json.Unmarshal(l.Message.Content, &blocks) != nil {
			return
		}
		for _, k := range blocks {
			t := rd.tools[k.ToolUseID]
			if k.Type != "tool_result" || t == nil || t.Done {
				continue
			}
			t.Done, t.Result = true, resultLen(k.Content)
			var res struct {
				AgentID string `json:"agentId"`
			}
			if (t.Name == "Agent" || t.Name == "Task") && json.Unmarshal(l.Result, &res) == nil {
				t.Agent = res.AgentID
			}
		}
	}
}

// window is the line range of a Read: offset (1-based, default 1) for limit
// lines, or to the end of the file when there is no limit.
func window(offset, limit json.RawMessage) (lo, hi int) {
	lo, hi = 1, math.MaxInt
	var n int
	if json.Unmarshal(offset, &n) == nil && n > 1 {
		lo = n
	}
	if json.Unmarshal(limit, &n) == nil && n > 0 && n < math.MaxInt/2 {
		hi = lo + n - 1
	}
	return lo, hi
}

// resultLen is the text size of a tool result: a string, or its text
// blocks; an image counts 0 and any other block its JSON size.
func resultLen(c json.RawMessage) int64 {
	var s string
	if json.Unmarshal(c, &s) == nil {
		return int64(len(s))
	}
	var parts []json.RawMessage
	if json.Unmarshal(c, &parts) != nil {
		return 0
	}
	var n int64
	for _, p := range parts {
		var k rawBlock
		switch {
		case json.Unmarshal(p, &k) != nil:
		case k.Type == "text":
			n += int64(len(k.Text))
		case k.Type != "image":
			n += int64(len(p))
		}
	}
	return n
}
