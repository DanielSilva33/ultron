// Package turns reads session transcripts on the host and ships the raw
// sanitized turns: what a person typed, the agent's final text of each
// exchange and subagent handbacks. Tool calls, tool results, thinking and
// harness blocks are never read into a turn. No path leaves the host.
package turns

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"io"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
	turnsvc "github.com/DanielSilva33/ultron/internal/service/turns"
)

type line struct {
	Type      string `json:"type"`
	Timestamp string `json:"timestamp"`
	SessionID string `json:"sessionId"`
	AgentID   string `json:"agentId"`
	Cwd       string `json:"cwd"`
	Meta      bool   `json:"isMeta"`
	Compact   bool   `json:"isCompactSummary"`
	Sidechain bool   `json:"isSidechain"`
	Message   struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	Attachment json.RawMessage `json:"attachment"`
	Origin     json.RawMessage `json:"origin"`       // raw: an odd shape must not cost the line its cwd
	Source     json.RawMessage `json:"promptSource"` // raw, as Origin
}

type block struct {
	Type  string `json:"type"`
	Text  string `json:"text"`
	Name  string `json:"name"`
	Input struct {
		Message string `json:"message"`
	} `json:"input"`
}

// cand is a turn as the transcript holds it, before any sanitizing.
type cand struct {
	off                               int64
	role, text, ts, session, run, cwd string
	item                              string // a worker's
	denied                            bool
	sidechain                         bool // only for a dry run's count: no text

	queued string // who queued it, as a count names them; "" for a message line
	sender string // the same for a user line
	typed  bool   // the harness says a person typed it
	drop   string // why a message is only counted; it holds no text then
}

// fileState is one transcript's watermark. Off is where the next read
// starts: the end of the last whole line, or the line of a final text that
// may still be replaced. Sent is the offset after the last emitted turn.
// Mark hashes the bytes just before Off: a file rewritten in place and grown
// past Off keeps its inode and its size check, and fails this one.
// Denied is one past the offset of the first line said in a folder that
// keeps no turns, DeniedAt its time: from there on the session, whatever
// folder it goes on in, gives no turn.
type fileState struct {
	Off     int64  `json:"off"`
	Sent    int64  `json:"sent"`
	Size    int64  `json:"size"`
	Mtime   int64  `json:"mtime_ns"`
	Ino     uint64 `json:"ino"`
	Pending bool   `json:"pending,omitempty"`
	Mark    string `json:"mark"`

	Noted int64   `json:"noted,omitempty"` // the offset after the last queued message counted as dropped
	Heard []heard `json:"heard,omitempty"` // human turns a second copy may still follow

	Refused time.Time `json:"refused,omitzero"` // the brain took no batch of it; left alone for a day

	Denied   int64     `json:"denied,omitempty"`
	DeniedAt time.Time `json:"denied_at,omitzero"`
}

// restart is the state of a file to read again from the start. A denied
// session stays denied: its file was rewritten, not its folders.
func (s fileState) restart() fileState {
	if s.Denied == 0 {
		return fileState{}
	}
	return fileState{Denied: 1, DeniedAt: s.DeniedAt}
}

func blocks(raw json.RawMessage) []block {
	raw = bytes.TrimSpace(raw)
	if len(raw) > 0 && raw[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return nil
		}
		return []block{{Type: "text", Text: s}}
	}
	var bs []block
	_ = json.Unmarshal(raw, &bs)
	return bs
}

type readOpts struct {
	maxLine int
	agent   bool          // a subagent's file
	closed  bool          // untouched for idle: the last text is a final answer
	idle    time.Duration // the silence after which a text is a final answer
	allowed func(cwd string) bool
	tally   *tally // a dry run's, else nil
}

// read walks the whole lines from st.Off. A text is a final answer when a
// message follows it, or idle time with nothing written; a tool call after it
// makes it a remark. The silence is read from the lines too, so one read of a
// file finds what the many reads of a live one stored.
func read(f io.ReadSeeker, st fileState, o readOpts) (out []cand, next fileState, err error) {
	next = st
	if _, err := f.Seek(st.Off, io.SeekStart); err != nil {
		return nil, st, err
	}
	r := bufio.NewReaderSize(f, 64<<10)
	pos := st.Off
	var pending *cand
	var last time.Time // the newest line since pending
	emit := func(c cand) {
		if c.off >= next.Sent {
			out = append(out, c)
			next.Sent = c.off + 1
		}
	}
	flush := func() {
		if pending != nil {
			emit(*pending)
			pending = nil
		}
	}
	for {
		b, n, skipped, partial, err := edge.ReadLine(r, o.maxLine)
		if err != nil {
			return nil, st, err
		}
		if partial && !skipped {
			break
		}
		off := pos
		pos += n
		if skipped {
			if partial {
				break
			}
			o.tally.line("too-long")
			continue
		}
		if n == 0 {
			break
		}
		user, asst := bytes.Contains(b, []byte(`"user"`)), bytes.Contains(b, []byte(`"assistant"`))
		if !user && !asst && !bytes.Contains(b, []byte(`"cwd"`)) && !bytes.Contains(b, []byte(queuedType)) && o.tally == nil {
			continue
		}
		var l line
		if json.Unmarshal(b, &l) != nil {
			o.tally.line("unreadable")
			continue
		}
		o.tally.line(plain(l.Type))
		if next.Denied == 0 && l.Cwd != "" && !o.allowed(l.Cwd) {
			next.Denied = off + 1
			next.DeniedAt, _ = time.Parse(time.RFC3339Nano, l.Timestamp) // no time: since ever
		}
		ts, _ := time.Parse(time.RFC3339Nano, l.Timestamp)
		if pending != nil && ts.Sub(last) >= o.idle {
			flush()
		} else if ts.After(last) { // a copied line may carry an older time
			last = ts
		}
		c := cand{off: off, ts: l.Timestamp, session: l.SessionID, run: cmpOr(l.AgentID, l.SessionID), cwd: l.Cwd,
			denied: l.Cwd == "" || next.Denied > 0 && next.Denied <= off+1}
		if l.Sidechain && l.AgentID == "" {
			// A subagent's line that does not name its run: nobody typed it,
			// and it is not the main run's answer either.
			out = append(out, cand{off: off, denied: c.denied, cwd: l.Cwd, sidechain: true})
			continue
		}
		switch l.Type {
		case "attachment":
			q, ok := queuedMessage(l.Attachment)
			if !ok {
				continue
			}
			c.queued, c.drop = q.judge(o.agent || l.AgentID != "")
			if c.drop != "" { // the exchange goes on
				if off >= next.Noted {
					out, next.Noted = append(out, c), off+1
				}
				continue
			}
			flush()
			c.typed = true // judge let through a person's prompt only
			c.role, c.text = domain.TurnHuman, q.text()
			emit(c)
		case "user":
			var texts []string
			tool := false
			for _, bl := range blocks(l.Message.Content) {
				switch bl.Type {
				case "text":
					texts = append(texts, bl.Text)
				case "tool_result":
					tool = true
				}
			}
			if tool || len(texts) == 0 {
				continue // a tool result continues the exchange
			}
			if l.Meta || l.Compact {
				continue // a harness's note: the exchange goes on
			}
			flush()
			if o.agent || l.AgentID != "" {
				continue // written by an orchestrator, not typed
			}
			if c.sender, c.drop = userSender(l.Origin); c.drop != "" {
				emit(c)
				continue
			}
			c.typed = c.sender == "human" && typedSource(l.Source)
			c.role, c.text = domain.TurnHuman, strings.Join(texts, "\n")
			emit(c)
		case "assistant":
			for _, bl := range blocks(l.Message.Content) {
				switch {
				case bl.Type == "text" && strings.TrimSpace(bl.Text) != "":
					c.role, c.text = domain.TurnFinal, bl.Text
					p := c
					pending, last = &p, ts
				case bl.Type == "tool_use" && bl.Name == "SubagentHandback" && bl.Input.Message != "":
					c.role, c.text = domain.TurnHandback, bl.Input.Message
					pending = nil // the handback is the run's final answer
					emit(c)
				case bl.Type == "tool_use":
					pending = nil // said on the way to a tool, not at the end
				}
			}
		}
	}
	next.Off, next.Pending = pos, false
	if pending != nil {
		if o.closed {
			flush()
		} else {
			next.Off, next.Pending = pending.off, true
		}
	}
	return out, next, nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// messageBlock opens a message another agent or an outside channel sent into
// the session. The harness writes the words around it too, so the whole turn
// goes, not the block alone.
var messageBlock = regexp.MustCompile(`(?i)<(?:` + strings.Join(turnsvc.MessageTags, "|") + `)(?:[\s>]|$)`)

// noticeLead opens a user line a harness or a local command wrote: all of the
// line goes, since what follows the block is the harness's too.
var noticeLead = regexp.MustCompile(`(?i)^\s*<(?:` + strings.Join(turnsvc.NoticeTags, "|") + `)(?:[\s>]|$)`)

// leadTag names the tag a text starts with, for a dry run's count: how a
// harness shape nobody listed shows up. A name that is not a plain word is
// "other", so no text gets out this way.
var leadTag = regexp.MustCompile(`^\s*<([^\s>/]+)`)
var plainTag = regexp.MustCompile(`^[a-z][a-z_-]{1,31}$`)

func leading(s string) string {
	if m := leadTag.FindStringSubmatch(s); m != nil {
		return plain(m[1])
	}
	return ""
}

// plain is a name as a count may print it.
func plain(s string) string {
	switch {
	case s == "":
		return "none"
	case !plainTag.MatchString(s) || scanner.Suspicious(s):
		return "other"
	}
	return s
}

const (
	pasteLines     = 8   // a run of this many non-blank lines was pasted
	pasteHead      = 3   // lines kept of a pasted run
	pasteLineRunes = 200 // per kept line
)

var (
	tagNames   = strings.Join(turnsvc.HarnessTags, "|")
	harnessTag = regexp.MustCompile("(?i)<(/?(?:" + tagNames + "))(>?)")
	// harnessMark splits a mark into slash, name and the bracket of a close.
	harnessMark   = regexp.MustCompile("(?i)<(/?)(" + tagNames + ")(\\s*>)?")
	harnessBlocks = func() (rs []*regexp.Regexp) { // a whole block that starts a line
		for _, tag := range turnsvc.HarnessTags {
			rs = append(rs, regexp.MustCompile("(?ims)^[ \t]*<"+tag+"[^>]*>.*?</"+tag+">"))
		}
		return rs
	}()
)

// strip removes every harness block in one pass. A block with no close takes
// the rest of the text with it. A close with no open means the text before
// it was the block's body (a reminder that quotes its own closing tag ends
// early), so everything up to it goes, a person's words included.
func strip(s string) string { return stripTo(s, "", "\n") }

// stripTo leaves gap where a block stood and torn where one took an end of
// the text with it.
func stripTo(s, torn, gap string) string {
	var out strings.Builder
	in, from := "", 0 // the open block, and where the text outside one starts
	for _, m := range harnessMark.FindAllStringSubmatchIndex(s, -1) {
		shut, name := m[2] < m[3], strings.ToLower(s[m[4]:m[5]])
		switch {
		case in == "" && !shut:
			out.WriteString(s[from:m[0]])
			in = name
		case in == "":
			out.Reset()
			out.WriteString(torn)
			from = m[1]
		case shut && name == in && m[6] >= 0:
			out.WriteString(gap)
			in, from = "", m[1]
		}
	}
	if in == "" {
		out.WriteString(s[from:])
	} else {
		out.WriteString(torn)
	}
	return out.String()
}

// neutralise keeps an agent's words about a harness tag and breaks the tag:
// <system-reminder> becomes [system-reminder]. A whole block that starts a
// line is a copy of what the harness wrote, and goes.
func neutralise(s string) string {
	for _, b := range harnessBlocks {
		s = b.ReplaceAllString(s, "")
	}
	return harnessTag.ReplaceAllStringFunc(s, func(m string) string {
		if strings.HasSuffix(m, ">") {
			return "[" + m[1:len(m)-1] + "]"
		}
		return "[" + m[1:]
	})
}

// minLeft is the least text, in runes, a turn keeps once its flagged lines
// are gone; under it the turn is dropped.
const minLeft = 20

// redact masks the values that only a guess flags, unless the turn tells a
// secret, and replaces any other line the scanner flags with a marker; both
// hold the rule name, and cut counts their lines. ok is false when the hit is
// not confined to its lines or too little text is left.
func redact(s string) (out string, cut int, ok bool) {
	torn, halves := scanner.Torn(s)
	if torn != "" {
		return "", 0, false
	}
	if len(halves) == 0 && scanner.ScanTalk(s) == "" {
		return s, 0, true
	}
	lines := strings.Split(s, "\n")
	left, told := 0, scanner.TellsSecret(s)
	for i, l := range lines {
		flagged := scanner.ScanTalk(l)
		rule := cmp.Or(flagged, halves[i])
		if rule == "" {
			left += utf8.RuneCountInString(strings.TrimSpace(l))
			continue
		}
		// A PEM header names a body below it, and a long value may wrap.
		if rule == "pem" || flagged != "" && i+1 < len(lines) && wraps(l, lines[i+1]) {
			return "", 0, false
		}
		if m, ok := scanner.MaskLine(l); ok && !told && halves[i] == "" {
			lines[i] = m
			left += utf8.RuneCountInString(strings.TrimSpace(m)) - scanner.MarkRunes(m)
		} else {
			lines[i] = "[line removed: " + rule + "]"
		}
		cut++
	}
	out = strings.Join(lines, "\n")
	// Still flagged: the hit needs two lines to show.
	return out, cut, left >= minLeft && scanner.ScanTalk(out) == ""
}

// wraps reports a flagged line whose value may go on in the next one: the
// hit reaches the end of the line and the next starts in the middle of a
// token. A tail of lower-case letters followed by more words cannot be told
// from prose and is kept.
func wraps(l, next string) bool {
	f := strings.Fields(next)
	if len(f) == 0 || scanner.ScanTalk(next) != "" { // a flagged line goes on its own
		return false
	}
	if len(f) == 1 && len(f[0]) >= 8 && strings.ContainsAny(f[0], "0123456789=") {
		return true
	}
	return reachesEnd(l) && !bullet.MatchString(f[0]) && !(len(f) > 1 && plainWord.MatchString(f[0]))
}

var (
	bullet    = regexp.MustCompile("^(?:[-*+>|#]+|\\d{1,3}[.)]|```\\w*)$")
	plainWord = regexp.MustCompile(`^["'(]*(?:\p{Lu}?\p{Ll}+|\p{Lu}+)[.,;:!?)"']*$`)
)

func reachesEnd(l string) bool {
	l = strings.TrimSpace(l)
	i := strings.LastIndexAny(l, " \t") + 1
	return !plainWord.MatchString(l[i:]) || scanner.ScanTalk(l[:i]) == ""
}

// cutPastes keeps the head of what was pasted: a long run of non-blank lines,
// a run of code with blank lines in it, a long line that does not read as
// words, and any text too long to have been typed. A long line alone proves
// nothing: a dictated prompt is one line of thousands of characters.
func cutPastes(s string) (string, bool) {
	lines := strings.Split(s, "\n")
	cut := false
	for i, l := range lines {
		if dense(l) {
			lines[i], cut = scanner.Truncate(l, pasteLineRunes)+"\n"+pasteMark, true
		}
	}
	lines, a := cutRuns(lines, 0, pasteLines, pasteHead, anyLine)
	lines, b := cutRuns(lines, codeGap, pasteLines, pasteHead, codeLine)
	s = strings.Join(lines, "\n")
	if utf8.RuneCountInString(s) > domain.MaxTurnText {
		return scanner.Truncate(s, pasteMax) + "\n" + pasteMark, true
	}
	return s, cut || a || b
}

// pasteTag is the harness's own mark around what was pasted, however short.
var pasteTag = regexp.MustCompile(`(?i)<pasted_content(?:[\s/>]|$)`)

const (
	pasteMark = "[pasted block cut]"
	pasteMax  = 2000 // runes kept of a text over domain.MaxTurnText
	codeGap   = 2    // other lines a run of code may hold in a row
	denseLine = 400  // bytes from which a line is judged by its characters
)

func anyLine(string) bool { return true }

// cutRuns cuts each run of least or more non-blank lines to its head. A
// run starts and ends on a line in takes and holds at most gap others in a
// row; with a gap, blank lines do not end it.
func cutRuns(lines []string, gap, least, head int, in func(string) bool) (out []string, cut bool) {
	for i := 0; i < len(lines); {
		n, end, other, j := 0, i, 0, i
		for ; j < len(lines); j++ {
			if strings.TrimSpace(lines[j]) == "" {
				if gap == 0 || j == i {
					break
				}
				continue
			}
			if in(lines[j]) {
				n, end, other = n+other+1, j+1, 0
			} else if other++; other > gap || j == i {
				break
			}
		}
		if n < least {
			out = append(out, lines[i])
			i++
			if gap == 0 { // no run starts inside a short one
				out, i = append(out, lines[i:max(i, end)]...), max(i, end)
			}
			continue
		}
		for _, l := range lines[i : i+head] {
			out = append(out, scanner.Truncate(l, pasteLineRunes))
		}
		out, cut, i = append(out, pasteMark), true, end
	}
	return out, cut
}

var codeEnd = regexp.MustCompile(`(?:[{}();\[\]]|\):|=>|"),?$`)

// codeLine reports a line that reads as code, markup or a log.
func codeLine(l string) bool {
	t := strings.TrimSpace(l)
	switch {
	case t == "":
		return false
	case strings.HasPrefix(l, "\t"), strings.HasPrefix(l, "  ") && !bullet.MatchString(strings.Fields(t)[0]):
		return true
	case strings.IndexByte("|<{}#/@$", t[0]) >= 0, codeEnd.MatchString(t):
		return true
	}
	_, sym := shape(t)
	return sym*6 > utf8.RuneCountInString(t)
}

// dense reports a long line with too few spaces or too many symbols for
// words: minified code, one-line JSON.
func dense(l string) bool {
	if len(l) < denseLine {
		return false
	}
	n := utf8.RuneCountInString(l)
	space, sym := shape(l)
	return space*12 < n || sym*8 > n
}

func shape(s string) (space, sym int) {
	for _, r := range s {
		switch {
		case unicode.IsSpace(r):
			space++
		case !unicode.IsLetter(r) && !unicode.IsDigit(r):
			sym++
		}
	}
	return space, sym
}

func printable(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case scanner.Bidi(r):
			return -1
		case scanner.Control(r) || r == utf8.RuneError:
			return ' '
		}
		return r
	}, s)
}

func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	const mark = "\n[cut]"
	return strings.TrimSpace(string([]rune(s)[:n-len(mark)])) + mark
}

// maxRawText bounds, in bytes, what the rules run on: a line may hold 16 MiB,
// and one such prompt would hold up every file after it. A longer text goes
// whole. A cut could take the closing tag that marks a harness body.
const maxRawText = 256 << 10

// build sanitizes one candidate. A non-empty reason is a fixed word: the
// turn is dropped and only counted. redacted counts the lines taken out.
func build(c cand, project string, maxTS time.Time) (row api.TurnRow, t domain.Turn, redacted int, reason string) {
	if len(c.text) > maxRawText {
		return api.TurnRow{}, domain.Turn{}, 0, "too-long"
	}
	text := printable(strings.ToValidUTF8(c.text, " "))
	if c.role == domain.TurnHuman {
		if messageBlock.MatchString(text) {
			return api.TurnRow{}, domain.Turn{}, 0, "message"
		}
		if noticeLead.MatchString(text) {
			return api.TurnRow{}, domain.Turn{}, 0, "notice"
		}
		text = strip(text)
	} else {
		text = neutralise(text)
	}
	if strings.TrimSpace(text) == "" || strings.HasPrefix(strings.TrimSpace(text), "[Request interrupted") {
		return api.TurnRow{}, domain.Turn{}, 0, "notice"
	}
	marked := pasteTag.MatchString(text) // asked before a flagged line takes the tag with it
	// The whole text is scanned, the part a paste cut takes out too.
	text, cut, ok := redact(text)
	if !ok {
		return api.TurnRow{}, domain.Turn{}, 0, "secret"
	}
	origin := domain.OriginAgent
	if c.role == domain.TurnHuman {
		origin = domain.OriginTyped
		var pasted bool
		if text, pasted = cutPastes(text); pasted || marked {
			origin = domain.OriginPasted
		}
	}
	text = clip(strings.TrimSpace(text), domain.MaxTurnText)
	row = api.TurnRow{Project: project, Session: c.session, Run: c.run, Seq: c.off, Role: c.role, Origin: origin,
		TS: c.ts, Text: text, SHA: domain.TextSHA(text), Item: c.item}
	t, reason = turnsvc.Check(row, maxTS)
	return row, t, cut, reason
}
