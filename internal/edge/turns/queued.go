package turns

import (
	"encoding/json"
	"slices"
	"strings"
	"time"
)

const queuedType = `"queued_command"`

// queued is a message that reached a session while the agent worked. The
// transcript holds it as an attachment, not as a user line, and other agents'
// messages and task notices come the same way.
type queued struct {
	Type   string          `json:"type"`
	Prompt json.RawMessage `json:"prompt"`
	Mode   string          `json:"commandMode"`
	Meta   bool            `json:"isMeta"`
	Origin struct {
		Kind string `json:"kind"`
	} `json:"origin"`
}

func queuedMessage(raw json.RawMessage) (q queued, ok bool) {
	if json.Unmarshal(raw, &q) != nil {
		return queued{}, q.Type == "queued_command" // a shape nobody knows: counted
	}
	return q, q.Type == "queued_command"
}

// judge names the sender for a count, and why the message is no human turn.
// Only what the harness marks as a person's prompt is one.
func (q queued) judge(toAgent bool) (kind, drop string) {
	switch {
	case q.Mode == noticeKind:
		return noticeKind, "notice"
	case q.Origin.Kind != "human":
		return notHuman(q.Origin.Kind, "queued")
	case q.Mode != "prompt" || q.Meta:
		return "human-not-a-prompt", "queued"
	case toAgent:
		return "human-to-an-agent", "queued"
	}
	return "human", ""
}

const noticeKind = "task-notification"

// notHuman names a sender that is no person, and the reason its message is
// dropped for: other when no rule knows the kind.
func notHuman(kind, other string) (name, drop string) {
	switch kind {
	case noticeKind:
		return kind, "notice"
	case "peer":
		return kind, "message"
	}
	return plain(kind), other
}

// userSender judges a user line by its origin. Older versions of the harness
// wrote none: such a line is kept, and counted as "none". An origin that is
// there and does not say human is not a person's.
func userSender(raw json.RawMessage) (name, drop string) {
	if len(raw) == 0 || string(raw) == "null" {
		return "none", ""
	}
	var o struct {
		Kind string `json:"kind"`
	}
	if json.Unmarshal(raw, &o) != nil || o.Kind == "" {
		return "other", "origin"
	}
	if o.Kind == "human" {
		return o.Kind, ""
	}
	return notHuman(o.Kind, "origin")
}

// typedSource reports a prompt that came from the keyboard. "sdk" is a
// script's or an agent's `claude -p`, and "suggestion_accepted" is a person's
// yes to words a model wrote. A line that names no source proves nothing.
func typedSource(raw json.RawMessage) bool {
	var s string
	return json.Unmarshal(raw, &s) == nil && (s == "typed" || s == "queued")
}

func (q queued) text() string {
	var ts []string
	for _, b := range blocks(q.Prompt) {
		if b.Type == "text" {
			ts = append(ts, b.Text)
		}
	}
	return strings.Join(ts, "\n")
}

// heard is a human turn already taken, by the hash of its text.
type heard struct {
	SHA    string    `json:"sha"`
	TS     time.Time `json:"ts"`
	Queued bool      `json:"queued,omitempty"`
}

const (
	repeatWithin = time.Hour // a tool, and with it the queue, may run that long
	maxHeard     = 64
)

// repeat reports the second copy of a message the transcript holds in both
// forms, queued and as a user line. A copy answers for one message: the same
// words said again in the same form are a new turn.
func (s *fileState) repeat(h heard) bool {
	near := slices.DeleteFunc(slices.Clone(s.Heard), func(o heard) bool { return h.TS.Sub(o.TS).Abs() > repeatWithin })
	i := slices.IndexFunc(near, func(o heard) bool { return o.SHA == h.SHA && o.Queued != h.Queued })
	if i >= 0 {
		s.Heard = slices.Delete(near, i, i+1)
		return true
	}
	near = append(near, h)
	s.Heard = near[max(0, len(near)-maxHeard):]
	return false
}

// tally counts, for a dry run, the lines of each type.
type tally struct{ lines map[string]int }

func (t *tally) line(typ string) {
	if t != nil {
		t.lines[typ]++
	}
}
