// Package guardcmp gives the calls of the local transcripts to two guards
// and counts where they differ. It runs no call: the command is data here.
package guardcmp

import (
	"bufio"
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/edge/guard"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

// Call is one tool call as the hook would see it, and how often it was made.
type Call struct {
	Tool, Command, Who, Cwd string
	Input                   string // the whole input, when it holds no command that is a text

	N     int
	Where string // file:line of the first one
}

// Payload is the hook payload of the call.
func (c Call) Payload() []byte {
	var in any = map[string]string{"command": c.Command}
	switch {
	case c.Input != "":
		in = json.RawMessage(c.Input)
	case c.Command == "": // an MCP call is judged by its name
		in = map[string]string{}
	}
	p := map[string]any{"hook_event_name": "PreToolUse", "tool_name": c.Tool, "tool_input": in, "cwd": c.Cwd}
	if c.Who != "" {
		p["agent_type"], p["agent_id"] = c.Who, "compared"
	}
	b, _ := json.Marshal(p)
	return b
}

// Sum names a call in a list of known ones, without a word of it.
func (c Call) Sum() string {
	s := sha256.Sum256(c.Payload())
	return hex.EncodeToString(s[:])
}

var knownLine = regexp.MustCompile(`^([0-9a-f]{64})\s+(\S.*)$`)

// Known reads the calls somebody looked at and found to be a fault of the
// other guard: a line each, the sum and the reason. # starts a comment.
func Known(text string) (map[string]string, error) {
	out := map[string]string{}
	n := 0
	for line := range strings.Lines(text) {
		n++
		if line = strings.TrimSpace(line); line == "" || line[0] == '#' {
			continue
		}
		m := knownLine.FindStringSubmatch(line)
		if m == nil {
			return nil, fmt.Errorf("line %d is no sha256 and a reason", n)
		}
		out[m[1]] = m[2]
	}
	return out, nil
}

// UnknownAgent is the role of a subagent whose transcript names none.
const UnknownAgent = "unknown-subagent"

// Calls reads the transcripts below dirs. want picks the tools; an MCP call
// is judged by its name, so its input is left out. skipped names each thing
// that could not be read: a call may hide in it.
func Calls(dirs []string, since time.Time, want func(tool string) bool) (calls []Call, skipped []string, err error) {
	at := map[Call]int{} // by the call without N and Where
	for _, dir := range dirs {
		dir, err := filepath.EvalSymlinks(dir) // a walk does not follow a link it starts on
		if err != nil {
			return nil, skipped, err
		}
		skip := func(p, why string) {
			if rel, err := filepath.Rel(dir, p); err == nil {
				p = rel
			}
			skipped = append(skipped, p+": "+why)
		}
		err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if p == dir {
					return err
				}
				skip(p, "cannot be read")
				return nil
			}
			fi, err := os.Stat(p)
			linked := d.Type()&fs.ModeSymlink != 0
			switch {
			case d.IsDir():
				return nil
			case linked && (err != nil || fi.IsDir()):
				skip(p, "a link is not followed")
				return nil
			case !strings.HasSuffix(p, ".jsonl"):
				return nil
			case err != nil || !fi.Mode().IsRegular():
				skip(p, "not a file that can be read")
				return nil
			case fi.ModTime().Before(since):
				return nil
			}
			err = read(p, since, want, func(line int, why string) { skip(fmt.Sprintf("%s:%d", p, line), why) }, func(c Call, where string) {
				i, ok := at[c]
				if !ok {
					i, at[c] = len(calls), len(calls)
					c.Where = where
					calls = append(calls, c)
				}
				calls[i].N++
			})
			if err != nil {
				skip(p, "cannot be read")
			}
			return nil
		})
		if err != nil {
			return nil, skipped, err
		}
	}
	return calls, skipped, nil
}

func read(file string, since time.Time, want func(string) bool, skip func(int, string), found func(Call, string)) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	who := ""
	if strings.HasPrefix(filepath.Base(file), "agent-") {
		who = agentType(strings.TrimSuffix(file, ".jsonl") + ".meta.json")
	}
	r, ids := bufio.NewReaderSize(f, 1<<16), map[string]bool{}
	for line := 1; ; line++ {
		b, _, long, last, err := edge.ReadLine(r, edge.MaxTranscriptLine)
		if err != nil {
			return err
		}
		if long {
			skip(line, "longer than a line may be")
		}
		if bytes.Contains(b, []byte(`"tool_use"`)) {
			if !parse(b, since, want, ids, func(c Call) {
				if c.Who = who; c.Who == "" && c.N == 1 {
					c.Who = UnknownAgent
				}
				c.N = 0
				found(c, fmt.Sprintf("%s:%d", filepath.Base(file), line))
			}) && !long {
				skip(line, "not in the form of a transcript")
			}
		}
		if last {
			return nil
		}
	}
}

// parse finds the calls of one line; N is 1 for one of a sidechain. ok is
// false for a line it does not understand.
func parse(b []byte, since time.Time, want func(string) bool, ids map[string]bool, found func(Call)) (ok bool) {
	var l struct {
		Time    time.Time `json:"timestamp"`
		Cwd     string    `json:"cwd"`
		Side    bool      `json:"isSidechain"`
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(b, &l) != nil {
		return false
	}
	var blocks []struct {
		Type, ID, Name string
		Input          json.RawMessage
	}
	content := bytes.TrimSpace(l.Message.Content)
	if l.Time.Before(since) || len(content) == 0 || content[0] == '"' { // a content of plain text holds no call
		return true
	}
	if json.Unmarshal(content, &blocks) != nil {
		return false
	}
	for _, t := range blocks {
		if t.Type != "tool_use" || !want(t.Name) || ids[t.ID] {
			continue
		}
		ids[t.ID] = true
		c := Call{Tool: t.Name}
		if !strings.HasPrefix(t.Name, "mcp__") {
			var in struct {
				Command string `json:"command"`
			}
			if c.Cwd = l.Cwd; json.Unmarshal(t.Input, &in) != nil || in.Command == "" {
				c.Input = cmp.Or(string(t.Input), "null")
			}
			c.Command = in.Command
		}
		if l.Side {
			c.N = 1
		}
		found(c)
	}
	return true
}

func agentType(meta string) string {
	var m struct {
		Type string `json:"agentType"`
	}
	if b, err := os.ReadFile(meta); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	return cmp.Or(m.Type, UnknownAgent)
}

// Answer of one guard.
type Answer struct {
	Refused bool
	Reason  string
	Err     error // it gave no answer
}

// Asker asks a guard about one payload; it is called from several goroutines.
type Asker func(payload []byte) Answer

// Count is what one rule refused.
type Count struct {
	Rule            string
	Calls, Distinct int
	Examples        []string
}

// Report of a comparison. Calls are counted as often as they were made.
type Report struct {
	Calls, Distinct       int
	BothAllow, BothRefuse int
	OnlyOther, OnlyThis   []Count
	NoAnswer              int
	NoAnswerWhy           string // of the last one, with the guard that failed
	Skipped               []string
	NoRole                []string // where the calls of agents without a known role begin
	OnlyOtherN, OnlyThisN int
	KnownN                int            // only the other refuses, and somebody said why that is its fault
	Known                 map[string]int // by reason
	other                 bool
	onlyOther, onlyThis   map[string]*Count
}

// Compare asks both guards about every call. Without another guard (nil) it
// counts what this one refuses. known are calls the other one is wrong about.
func Compare(calls []Call, this, other Asker, names guard.Names, jobs, examples int, known map[string]string) Report {
	type pair struct{ this, other Answer }
	answers := make([]pair, len(calls))
	next := make(chan int)
	var wg sync.WaitGroup
	for range max(jobs, 1) {
		wg.Go(func() {
			for i := range next {
				raw := calls[i].Payload()
				answers[i].this = this(raw)
				if other != nil {
					answers[i].other = other(raw)
				}
			}
		})
	}
	for i := range calls {
		next <- i
	}
	close(next)
	wg.Wait()

	r := Report{Distinct: len(calls), other: other != nil, Known: map[string]int{}, onlyOther: map[string]*Count{}, onlyThis: map[string]*Count{}}
	for i, c := range calls {
		a := answers[i]
		r.Calls += c.N
		if c.Who == UnknownAgent {
			r.NoRole = append(r.NoRole, c.Where)
		}
		switch {
		case a.this.Err != nil:
			r.NoAnswer += c.N
			r.NoAnswerWhy = "this guard: " + scanner.OneLine(a.this.Err.Error(), 200)
		case a.other.Err != nil:
			r.NoAnswer += c.N
			r.NoAnswerWhy = "the other guard: " + scanner.OneLine(a.other.Err.Error(), 200)
		case a.this.Refused && a.other.Refused:
			r.BothRefuse += c.N
		case a.this.Refused:
			r.OnlyThisN += c.N
			count(r.onlyThis, c, a.this.Reason, names, examples)
		case a.other.Refused && known[c.Sum()] != "":
			r.KnownN += c.N
			r.Known[known[c.Sum()]] += c.N
		case a.other.Refused:
			r.OnlyOtherN += c.N
			count(r.onlyOther, c, a.other.Reason, names, examples, " · "+c.Sum()) // a list of known calls names it by that
		default:
			r.BothAllow += c.N
		}
	}
	r.OnlyOther, r.OnlyThis = sorted(r.onlyOther), sorted(r.onlyThis)
	return r
}

func count(in map[string]*Count, c Call, reason string, names guard.Names, examples int, more ...string) {
	rule := names.Of(reason)
	k := in[rule]
	if k == nil {
		k = &Count{Rule: rule}
		in[rule] = k
	}
	k.Calls += c.N
	k.Distinct++
	if len(k.Examples) < examples {
		k.Examples = append(k.Examples, fmt.Sprintf("%s · %s · %s", cmp.Or(c.Who, "main"), c.Where, Shorten(c))+strings.Join(more, ""))
	}
}

func sorted(in map[string]*Count) (out []Count) {
	for _, k := range in {
		out = append(out, *k)
	}
	slices.SortFunc(out, func(a, b Count) int { return cmp.Or(b.Calls-a.Calls, strings.Compare(a.Rule, b.Rule)) })
	return out
}

// The places of a command that hold a secret no scanner knows by its form.
// A mask may take too much; file:line finds the call.
var (
	// after these programs, or in such a header, every word may be one
	allValued = regexp.MustCompile(`(?is)\b(mysql\w*|mariadb\w*|sshpass|htpasswd|chpasswd|passwd|redis-cli|ldap\w+|openssl|mongo\w*|smbclient|expect|7z\w*|cookie:|authorization:).+`)
	// after a name that says so, a login, an address with one, -p and -P
	valued = regexp.MustCompile(`(?i)((?:[\w-]*(?:pass|pwd|secret|token|key|auth|credential|bearer|cookie)[\w-]*["']?\s*[=:\s]|(?:^|\s)(?:-u|--user|mkdir -p|-p)[=\s]?|://)\s*)(?:'[^']*'?|"(?:[^"\\]|\\.)*"?|\\.|[^\s"'\\])+`)
)

func masked(s string) string {
	s = allValued.ReplaceAllString(s, "${1} …")
	return valued.ReplaceAllStringFunc(s, func(m string) string {
		if strings.HasPrefix(strings.TrimSpace(m), "mkdir ") {
			return m
		}
		return valued.ReplaceAllString(m, "${1}…")
	})
}

const exampleRunes = 160

// Shorten makes one short line of a call, with every secret masked.
func Shorten(c Call) string {
	if c.Command == "" {
		return scanner.OneLine(c.Tool, exampleRunes)
	}
	s := strings.Join(strings.Fields(strings.ReplaceAll(c.Command, "\\\n", " ")), " ")
	if rule := cmp.Or(scanner.Scan(c.Command), scanner.Scan(s)); rule != "" {
		return scanner.Mark(rule) + " " + guard.Program(c.Command)
	}
	s = masked(s)
	if home, err := os.UserHomeDir(); err == nil && len(home) > 1 {
		s = strings.ReplaceAll(s, home, "~")
	}
	if r := []rune(s); len(r) > exampleRunes {
		s = string(r[:exampleRunes]) + "…"
	}
	return scanner.OneLine(s, 4*exampleRunes+8)
}

// Err is what the comparison found wrong: the other guard refuses a call that
// this one lets through (ErrOpen), or nothing can be said.
func (r Report) Err() error {
	switch {
	case r.OnlyOtherN > 0:
		return ErrOpen
	case r.Calls == 0:
		return errors.New("no call was found")
	case r.NoAnswer > 0:
		return fmt.Errorf("%d calls got no answer: %s", r.NoAnswer, r.NoAnswerWhy)
	case len(r.Skipped) > 0:
		return fmt.Errorf("%d transcript lines, files or folders were not read; a call may be in them", len(r.Skipped))
	}
	return nil
}

// ErrOpen says that the other guard is still needed.
var ErrOpen = errors.New("the other guard refuses calls this one lets through")

const listed = 10

func list(w io.Writer, title string, items []string) {
	if len(items) == 0 {
		return
	}
	fmt.Fprintf(w, "\n%s: %d\n", title, len(items))
	for _, it := range items[:min(len(items), listed)] {
		fmt.Fprintln(w, "  - "+scanner.OneLine(it, 200))
	}
	if len(items) > listed {
		fmt.Fprintf(w, "  - and %d more\n", len(items)-listed)
	}
}

// Print writes the counts, the rules and their examples.
func (r Report) Print(w io.Writer) {
	fmt.Fprintf(w, "%d calls, %d of them different\n", r.Calls, r.Distinct)
	if r.other {
		fmt.Fprintf(w, "both let through   %d\nboth refuse        %d\nonly the other     %d\n", r.BothAllow, r.BothRefuse, r.OnlyOtherN)
	} else {
		fmt.Fprintf(w, "let through        %d\n", r.BothAllow)
	}
	if r.KnownN > 0 {
		fmt.Fprintf(w, "known faults of it %d\n", r.KnownN)
		for _, why := range slices.Sorted(maps.Keys(r.Known)) {
			fmt.Fprintf(w, "  %d: %s\n", r.Known[why], scanner.OneLine(why, 200))
		}
	}
	fmt.Fprintf(w, "only this one      %d", r.OnlyThisN)
	if r.OnlyThisN > 0 {
		fmt.Fprintf(w, " (1 in %d)", r.Calls/r.OnlyThisN)
	}
	fmt.Fprintf(w, "\nno answer          %d\n", r.NoAnswer)
	if r.NoAnswer > 0 {
		fmt.Fprintf(w, "  %s\n", r.NoAnswerWhy)
	}
	list(w, "not read", r.Skipped)
	list(w, "asked as "+UnknownAgent+", because the transcript names no role (a reviewer is judged too mildly)", r.NoRole)
	for _, l := range []struct {
		title string
		rules []Count
	}{{"ONLY THE OTHER refuses", r.OnlyOther}, {"ONLY THIS ONE refuses", r.OnlyThis}} {
		for _, k := range l.rules {
			fmt.Fprintf(w, "\n%s: %d calls, %d different\n  %s\n", l.title, k.Calls, k.Distinct, scanner.OneLine(k.Rule, 200))
			for _, e := range k.Examples {
				fmt.Fprintln(w, "  - "+e)
			}
		}
	}
}
