package install

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// HookEvents are the events of Claude Code that `ultron hook` reads.
var HookEvents = []string{"SessionStart", "SessionEnd", "SubagentStart", "SubagentStop", "Stop", "StopFailure",
	"PreToolUse", "PostToolUse", "PostToolUseFailure", "PreCompact", "PostCompact", "PermissionDenied"}

const hookTimeout = 5 // seconds

// Hooks are one Ultron home's entries in Claude Code's settings.json. The
// file is the owner's: an edit adds or cuts text and formats nothing anew.
type Hooks struct {
	Path     string // settings.json
	Bin      string // the installed command
	UserHome string
	Home     string // the Ultron home
	Now      func() time.Time
	Keep     bool // an install was here: where it left entries, the ones it lacks stay out
	Was      bool // with Keep: they were in once, so none of them left is the operator's choice too
}

// Edit is one change of settings.json, worked out and not yet made.
type Edit struct {
	Events []string // where entries come or go, one name per entry
	Edited []string // "event: command" of calls that are not as Wire writes them
	Out    []string // events with no entry that Keep leaves without one
	Copy   string   // where the file as it was goes, "" without a file

	hooks    Hooks
	plan     func() (*Edit, error)
	old, new []byte // nil is no file
}

// Path is the file the edit is for.
func (e *Edit) Path() string { return e.hooks.Path }

// myUID is a variable so that a test can be another user.
var myUID = os.Getuid

// Wire adds the entry to each event that has none.
func (h Hooks) Wire() (*Edit, error) {
	e, err := h.edit(h.Wire, h.wire)
	if err != nil || !h.Keep || len(e.Events) > 0 {
		return e, err
	}
	b := e.old
	if b == nil {
		b = []byte(noSettings)
	}
	root, err := parseSettings(b)
	if err != nil {
		return nil, err
	}
	e.Out, _ = h.lacks(b, root)
	return e, nil
}

// Unwire takes the entries out that are as Wire writes them, wherever the
// owner moved them.
func (h Hooks) Unwire() (*Edit, error) { return h.edit(h.Unwire, h.takeOut) }

func (h Hooks) edit(plan func() (*Edit, error), change func([]byte) ([]byte, []string, []string, error)) (*Edit, error) {
	e := &Edit{hooks: h, plan: plan}
	var err error
	if e.old, err = os.ReadFile(h.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	was := e.old
	if err != nil {
		was = []byte(noSettings)
	}
	if e.new, e.Events, e.Edited, err = change(was); err != nil {
		return nil, fmt.Errorf("%s: %w", h.Path, err)
	}
	if string(e.new) == noSettings {
		e.new = nil
	}
	if len(e.Events) == 0 {
		return e, nil
	}
	if err := h.writable(); err != nil {
		return nil, fmt.Errorf("%s %w", h.Path, err)
	}
	if e.old != nil {
		e.Copy = h.Path + ".ultron-" + h.Now().Format("20060102-150405")
		for n, first := 2, e.Copy; config.Exists(e.Copy); n++ {
			e.Copy = fmt.Sprintf("%s-%d", first, n)
		}
	}
	return e, nil
}

// noSettings is what a new settings.json starts from, and what is left of it.
const noSettings = "{\n}\n"

// Apply makes the edit. The file may have changed since the plan: the edit
// is worked out again, and refused unless it is the one that was shown.
func (e *Edit) Apply() error {
	path := e.hooks.Path
	now, err := e.plan()
	if err != nil {
		return err
	}
	if !slices.Equal(now.Events, e.Events) {
		return fmt.Errorf("%s changed after the plan and was not touched: run it again", path)
	}
	mode := fs.FileMode(0o600)
	if now.old != nil {
		st, err := os.Stat(path)
		if err != nil {
			return err
		}
		mode = st.Mode().Perm()
		if e.Copy == "" {
			e.Copy = now.Copy
		}
		if err := writeSynced(e.Copy, bytes.NewReader(now.old), mode); err != nil {
			return fmt.Errorf("the copy of %s was not made, so it was not touched: %w", path, err)
		}
	}
	if now.new == nil {
		if err := now.unchanged(); err != nil {
			return err
		}
		return errors.Join(os.Remove(path), syncPath(filepath.Dir(path)))
	}
	tmp, err := os.MkdirTemp(filepath.Dir(path), ".ultron-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	next := filepath.Join(tmp, filepath.Base(path))
	if err := writeSynced(next, bytes.NewReader(now.new), mode); err != nil {
		return err
	}
	if err := os.Chmod(next, mode); err != nil { // whatever the umask took
		return err
	}
	if err := now.unchanged(); err != nil {
		return err
	}
	if err := os.Rename(next, path); err != nil {
		return err
	}
	return syncPath(filepath.Dir(path))
}

func (e *Edit) unchanged() error {
	b, err := os.ReadFile(e.hooks.Path)
	if errors.Is(err, fs.ErrNotExist) && e.old == nil {
		return nil
	}
	if err == nil && (e.old == nil || !bytes.Equal(b, e.old)) {
		err = fmt.Errorf("%s changes right now and was not touched: run it again", e.hooks.Path)
	}
	return err
}

// writable refuses what a rename would break or could not replace.
func (h Hooks) writable() error {
	st, err := os.Lstat(h.Path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err == nil {
		sys, _ := st.Sys().(*syscall.Stat_t)
		switch {
		case st.Mode()&fs.ModeSymlink != 0:
			return errors.New("is a link: change the file it leads to yourself (docs/install.md#register-the-hook), or put a plain file here")
		case !st.Mode().IsRegular():
			return errors.New("is not a file")
		case sys != nil && int(sys.Uid) != myUID():
			return errors.New("belongs to another user")
		case st.Mode().Perm()&0o200 == 0:
			return errors.New("is read-only: chmod u+w it first")
		case sys != nil && sys.Nlink > 1:
			return errors.New("has a second name (a hard link), which would keep the old text: put a plain file here")
		}
	}
	const w, x = 2, 1
	if err := syscall.Access(filepath.Dir(h.Path), w|x); err != nil {
		return fmt.Errorf("cannot be written, its folder refuses: %w", err)
	}
	return nil
}

// Command is what Claude Code gives to the shell. A hook gets no environment
// of Ultron's, so a home that is not the default one is named.
func (h Hooks) Command() string { return h.Verb("hook") }

// Verb is any command of this home, written the same way.
func (h Hooks) Verb(verb string) string {
	c := h.quoted(h.Bin) + " " + verb
	if !config.IsDefaultHome(h.Home) {
		c = "ULTRON_HOME=" + h.quoted(h.Home) + " " + c
	}
	return c
}

func (h Hooks) quoted(path string) string {
	esc := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`, "`", "\\`")
	if rest, ok := strings.CutPrefix(path, h.UserHome+"/"); ok {
		return `"$HOME/` + esc.Replace(rest) + `"`
	}
	return `"` + esc.Replace(path) + `"`
}

// own reports whether cmd is this home's `ultron hook` and nothing more.
func (h Hooks) own(cmd string) bool {
	w, ok := h.words(cmd)
	if !ok || len(w) == 0 {
		return false
	}
	if home, set := strings.CutPrefix(w[0], "ULTRON_HOME="); set {
		if !config.SameDir(home, h.Home) {
			return false
		}
		w = w[1:]
	} else if !config.IsDefaultHome(h.Home) {
		return false
	}
	return len(w) == 2 && w[1] == "hook" && (w[0] == filepath.Base(h.Bin) || filepath.Clean(w[0]) == h.Bin)
}

// mentions reports whether cmd calls something of the command's name in any
// other way.
func (h Hooks) mentions(cmd string) bool {
	return regexp.MustCompile(`(^|[/\s"'=])` + regexp.QuoteMeta(filepath.Base(h.Bin)) + `["']?\s+hook\b`).MatchString(cmd)
}

// words splits a simple command as sh does. It knows quotes, $HOME and ~/,
// and says no to anything else that sh would act on.
func (h Hooks) words(s string) (words []string, ok bool) {
	var word strings.Builder
	in, quote := false, byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote == '\'':
			if c == quote {
				quote = 0
			} else {
				word.WriteByte(c)
			}
		case c == '\\':
			if i++; i == len(s) || s[i] == '\n' {
				return nil, false
			}
			if quote == '"' && !strings.ContainsRune("\\\"$`", rune(s[i])) {
				word.WriteByte(c)
			}
			word.WriteByte(s[i])
			in = true
		case c == '$':
			name := ""
			for _, n := range []string{"${HOME}", "$HOME"} {
				if name == "" && strings.HasPrefix(s[i:], n) {
					name = n
				}
			}
			end := i + len(name)
			if name == "" || name == "$HOME" && end < len(s) && regexp.MustCompile(`^\w`).MatchString(s[end:]) {
				return nil, false
			}
			word.WriteString(h.UserHome)
			i, in = end-1, true
		case quote == '"':
			switch c {
			case '"':
				quote = 0
			case '`':
				return nil, false
			default:
				word.WriteByte(c)
			}
		case c == '"' || c == '\'':
			quote, in = c, true
		case c == ' ' || c == '\t':
			if in {
				words = append(words, word.String())
				word.Reset()
				in = false
			}
		case c == '~' && !in && strings.HasPrefix(s[i:], "~/"):
			word.WriteString(h.UserHome)
			in = true
		case strings.ContainsRune("\n;|&<>()`*?[]{}#!~", rune(c)):
			return nil, false
		default:
			word.WriteByte(c)
			in = true
		}
	}
	if in {
		words = append(words, word.String())
	}
	return words, quote == 0
}

type handler struct {
	Type    string `json:"type"`
	Command string `json:"command"`
	Timeout int    `json:"timeout"`
}

type group struct {
	Hooks []handler `json:"hooks"`
}

// lacks are the events with no call of ultron, and the calls that are not as
// Wire writes them.
func (h Hooks) lacks(b []byte, root *node) (events, edited []string) {
	has := map[string]bool{}
	for _, c := range h.calls(b, root) {
		has[c.event] = has[c.event] || c.own || c.edited
		if c.edited {
			edited = append(edited, c.event+": "+c.command)
		}
	}
	for _, ev := range HookEvents {
		if !has[ev] {
			events = append(events, ev)
		}
	}
	return events, edited
}

func (h Hooks) wire(b []byte) (out []byte, events, edited []string, err error) {
	root, err := parseSettings(b)
	if err != nil {
		return nil, nil, nil, err
	}
	events, edited = h.lacks(b, root)
	if h.Keep && (h.Was || len(events) < len(HookEvents)) {
		return b, nil, edited, nil
	}
	st := styleOf(b, root)
	for _, ev := range events {
		if _, ok := root.kid("hooks"); !ok {
			b = st.add(b, root, 1, "hooks", json.RawMessage("{}"))
			root, _ = parseSettings(b)
		}
		hooks, _ := root.kid("hooks")
		if _, ok := hooks.kid(ev); !ok {
			b = st.add(b, hooks, 2, ev, json.RawMessage("[]"))
			root, _ = parseSettings(b)
			hooks, _ = root.kid("hooks")
		}
		list, _ := hooks.kid(ev)
		b = st.add(b, list, 3, "", group{[]handler{{"command", h.Command(), hookTimeout}}})
		if root, err = parseSettings(b); err != nil {
			return nil, nil, nil, fmt.Errorf("the new text would not be right, nothing was written: %w", err)
		}
	}
	return b, events, edited, nil
}

// takeOut is unwire, and gives back the very bytes of a copy when the file is
// still what Wire made of it: unwire cannot tell an empty list of the owner's
// from one it emptied.
func (h Hooks) takeOut(b []byte) (out []byte, events, edited []string, err error) {
	if out, events, edited, err = h.unwire(b); err != nil || len(events) == 0 {
		return out, events, edited, err
	}
	copies, _ := filepath.Glob(globQuote(h.Path) + ".ultron-*")
	for _, c := range copies {
		was, err := os.ReadFile(c)
		if err != nil {
			continue
		}
		if wired, added, _, err := h.wire(was); err == nil && len(added) == len(events) && bytes.Equal(wired, b) {
			return was, events, edited, nil
		}
	}
	return out, events, edited, nil
}

func globQuote(s string) string {
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`).Replace(s)
}

func (h Hooks) unwire(b []byte) (out []byte, events, edited []string, err error) {
	root, err := parseSettings(b)
	if err != nil {
		return nil, nil, nil, err
	}
	for _, c := range h.calls(b, root) {
		if c.edited {
			edited = append(edited, c.event+": "+c.command)
		}
	}
	for {
		all := h.calls(b, root)
		i := slices.IndexFunc(all, func(c hookCall) bool { return c.own })
		if i < 0 {
			return b, events, edited, nil
		}
		events = append(events, all[i].event)
		// The way in: hooks, the event, its group, the group's hooks, the
		// handler. What the cut would leave empty goes whole, and a group is
		// worth its hooks: a matcher goes with them.
		path, up := all[i].path, []int{4, 2, 1, 0}
		for len(up) > 1 && len(path[up[0]].in.kids) == 1 {
			up = up[1:]
		}
		b = cut(b, path[up[0]].in, path[up[0]].at)
		if root, err = parseSettings(b); err != nil {
			return nil, nil, nil, fmt.Errorf("the new text would not be right, nothing was written: %w", err)
		}
	}
}

// step is one level of the way from the root to a handler.
type step struct {
	in *node
	at int
}

type hookCall struct {
	event, command string
	own, edited    bool
	path           []step
}

// calls are the handlers that call ultron. Whatever has another shape than
// Claude Code's is not looked into.
func (h Hooks) calls(b []byte, root *node) (out []hookCall) {
	hi := root.index("hooks")
	if hi < 0 {
		return nil
	}
	hooks := root.kids[hi].val
	for ei, ev := range hooks.kids {
		if ev.val.kind != '[' {
			continue
		}
		for gi, g := range ev.val.kids {
			li := g.val.index("hooks")
			if li < 0 || g.val.kids[li].val.kind != '[' {
				continue
			}
			list := g.val.kids[li].val
			for i, c := range list.kids {
				cmd, ok := c.val.kid("command")
				if !ok || cmd.kind != '"' {
					continue
				}
				call := hookCall{event: ev.key, command: unquote(b[cmd.start:cmd.end]),
					path: []step{{root, hi}, {hooks, ei}, {ev.val, gi}, {g.val, li}, {list, i}}}
				call.own = h.own(call.command)
				call.edited = !call.own && h.mentions(call.command)
				if call.own || call.edited {
					out = append(out, call)
				}
			}
		}
	}
	return out
}

// node is where one JSON value lies in the text.
type node struct {
	kind       byte // { [ " or 0
	start, end int
	kids       []kid
}

type kid struct {
	key   string
	start int // of the key, or of a list's value
	val   *node
}

// index finds a member of an object, -1 without it or of anything else.
func (n *node) index(key string) int {
	if n.kind != '{' {
		return -1
	}
	return slices.IndexFunc(n.kids, func(k kid) bool { return k.key == key })
}

func (n *node) kid(key string) (*node, bool) {
	if i := n.index(key); i >= 0 {
		return n.kids[i].val, true
	}
	return nil, false
}

// parseSettings refuses what is not JSON, and the shapes an entry has no
// place in.
func parseSettings(b []byte) (*node, error) {
	var whole json.RawMessage
	if err := json.Unmarshal(b, &whole); err != nil {
		var se *json.SyntaxError
		if errors.As(err, &se) && se.Offset > 0 && int(se.Offset) <= len(b) && b[se.Offset-1] == '/' {
			return nil, errors.New("it has a comment, which JSON does not: Ultron would have to drop it. Take the comments out, then run it again")
		}
		return nil, fmt.Errorf("it is not JSON, correct it first: %w", err)
	}
	root := parseNode(b, skipSpace(b, 0))
	if root.kind != '{' {
		return nil, errors.New("it is not an object")
	}
	hooks, ok := root.kid("hooks")
	if !ok {
		return root, nil
	}
	if hooks.kind != '{' {
		return nil, errors.New("hooks is not an object")
	}
	if n := root.twice(); n == "hooks" {
		return nil, errors.New("hooks is there twice, make it one")
	}
	if n := hooks.twice(); n != "" {
		return nil, fmt.Errorf("hooks.%s is there twice, make it one", n)
	}
	for _, ev := range hooks.kids {
		if slices.Contains(HookEvents, ev.key) && ev.val.kind != '[' {
			return nil, fmt.Errorf("hooks.%s is not a list", ev.key)
		}
	}
	return root, nil
}

// twice is a key the object has two times, "hooks" before any other.
func (n *node) twice() (key string) {
	seen := map[string]bool{}
	for _, k := range n.kids {
		if seen[k.key] && key != "hooks" {
			key = k.key
		}
		seen[k.key] = true
	}
	return key
}

func skipSpace(b []byte, i int) int {
	for i < len(b) && strings.IndexByte(" \t\r\n", b[i]) >= 0 {
		i++
	}
	return i
}

// parseNode reads the value at i of text that is known to be JSON.
func parseNode(b []byte, i int) *node {
	n := &node{start: i}
	switch b[i] {
	case '"':
		n.kind = '"'
		for i++; b[i] != '"'; i++ {
			if b[i] == '\\' {
				i++
			}
		}
		n.end = i + 1
	case '{', '[':
		n.kind = b[i]
		for i = skipSpace(b, i+1); b[i] != '}' && b[i] != ']'; i = skipSpace(b, i) {
			if b[i] == ',' {
				i = skipSpace(b, i+1)
			}
			k := kid{start: i}
			if n.kind == '{' {
				key := parseNode(b, i)
				k.key = unquote(b[key.start:key.end])
				i = skipSpace(b, skipSpace(b, key.end)+1) // the colon
			}
			k.val = parseNode(b, i)
			n.kids = append(n.kids, k)
			i = k.val.end
		}
		n.end = i + 1
	default:
		for i < len(b) && strings.IndexByte(",]} \t\r\n", b[i]) < 0 {
			i++
		}
		n.end = i
	}
	return n
}

func unquote(b []byte) (s string) {
	_ = json.Unmarshal(b, &s)
	return s
}

// cut takes member i and one comma out of a container.
func cut(b []byte, n *node, i int) []byte {
	from, to := n.start+1, n.kids[i].val.end
	switch {
	case i > 0:
		from = n.kids[i-1].val.end
	case len(n.kids) > 1:
		from, to = n.kids[0].start, n.kids[1].start
	}
	return slices.Concat(b[:from], b[to:])
}

// style is how the owner's file breaks its lines.
type style struct {
	nl, unit string // nl is "" for a file on one line
}

func styleOf(b []byte, root *node) style {
	st := style{unit: "  "}
	head := b[root.start+1:]
	if len(root.kids) > 0 {
		head = b[root.start+1 : root.kids[0].start]
	}
	i := bytes.LastIndexByte(head, '\n')
	if i < 0 {
		return st
	}
	st.nl = "\n"
	if len(root.kids) > 0 {
		st.unit = string(head[i+1:])
	}
	if bytes.Contains(head, []byte("\r\n")) {
		st.nl = "\r\n"
	}
	return st
}

// add puts v at the end of a container whose members sit depth steps in. The
// blank space before the closing bracket stays where it is.
func (s style) add(b []byte, n *node, depth int, key string, v any) []byte {
	var text bytes.Buffer
	enc := json.NewEncoder(&text)
	enc.SetEscapeHTML(false)
	sep, end := "", ""
	if s.nl != "" {
		enc.SetIndent(strings.Repeat(s.unit, depth), s.unit)
		sep, end = s.nl+strings.Repeat(s.unit, depth), s.nl+strings.Repeat(s.unit, depth-1)
	}
	_ = enc.Encode(v) // plain structs
	item := strings.ReplaceAll(strings.TrimSuffix(text.String(), "\n"), "\n", s.nl)
	if key != "" {
		colon := ":"
		if s.nl != "" {
			colon = ": "
		}
		item = `"` + key + `"` + colon + item
	}
	at := n.start + 1
	if k := len(n.kids); k > 0 {
		at, sep, end = n.kids[k-1].val.end, ","+sep, ""
	} else if n.end-at > 1 {
		end = ""
	}
	return slices.Concat(b[:at], []byte(sep+item+end), b[at:])
}
