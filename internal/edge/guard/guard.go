// Package guard decides a PreToolUse call: may this shell command, file
// write or MCP call run. The rules are data (guard.json, one per project);
// the code knows shells, git and gh, and no project.
//
// It fails closed: what it cannot read, load or finish is refused. It reads
// the command as it was written, not what the shell will do with it, so it
// is a guard rail and not a security boundary.
package guard

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// MaxPayload bounds what the guard reads; a larger payload is refused.
const MaxPayload = 32 << 20

// Timeout is how long one check may take, under the 10 s a hook is given.
const Timeout = 5 * time.Second

// Verdict of one call. The reason is for the model that made the call.
type Verdict struct {
	Hook     string // guard_bash, guard_write or guard_mcp; "" for a tool no rule covers
	Reason   string // "" allows
	Snapshot string // a doc to copy before the write
	Fault    string // the guard could not judge the call, which is refused: why
	Note     string // what the session has to be told once, refused or not
	Session  string // of the call, when there is a note
}

func (v Verdict) Denied() bool { return v.Reason != "" }

// Sentence is what the caller prints for a refusal.
func (v Verdict) Sentence() string {
	hook := v.Hook
	if hook == "" {
		hook = "guard"
	}
	return "BLOCKED by " + hook + ": " + v.Reason
}

// Guard is one project's rules over its folder.
type Guard struct {
	*Rules
	Root       string
	home       string
	ultronHome string // the folder that holds the approvals
}

// New binds the rules to the project folder.
func New(r *Rules, root string) (*Guard, error) {
	if !path.IsAbs(root) {
		return nil, fmt.Errorf("the project folder %q is not an absolute path", root)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("the home folder is not known, so no rule on ~ can hold: %w", err)
	}
	approvals, err := config.Home()
	if err != nil {
		return nil, fmt.Errorf("the folder of the approvals is not known: %w", err)
	}
	return &Guard{Rules: r, Root: path.Clean(root), home: home, ultronHome: approvals}, nil
}

// Options of a run. Open loads the guard, inside the deadline.
type Options struct {
	Open    func() (*Guard, error)
	Root    string // the project folder
	Rules   string // the rules file, named in the refusal of a broken one
	Timeout time.Duration
	Now     func() time.Time
	DryRun  bool // take no snapshot
}

// Run reads one payload, decides it and takes the snapshot it asks for.
// Whatever goes wrong is a refusal that says how to get out.
func Run(stdin io.Reader, o Options) Verdict {
	done := make(chan Verdict, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				done <- broken(o, fmt.Sprintf("the guard crashed (%v)", p))
			}
		}()
		done <- run(stdin, o)
	}()
	t := time.NewTimer(o.Timeout)
	defer t.Stop()
	select {
	case v := <-done:
		return v
	case <-t.C:
		return broken(o, "no answer in "+o.Timeout.String())
	}
}

func run(stdin io.Reader, o Options) Verdict {
	g, err := o.Open()
	if err != nil {
		return broken(o, "the rules cannot be used: "+err.Error())
	}
	raw, err := io.ReadAll(io.LimitReader(stdin, MaxPayload+1))
	if err == nil && len(raw) > MaxPayload {
		err = fmt.Errorf("it is over %d bytes", MaxPayload)
	}
	var v Verdict
	if err == nil {
		v, err = g.Check(raw)
	}
	if g.note != "" {
		var p struct {
			Session string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &p)
		v.Note, v.Session = g.note, p.Session
	}
	if err != nil {
		return broken(o, "the hook payload cannot be read: "+err.Error())
	}
	if v.Snapshot != "" && !o.DryRun {
		if err := g.TakeSnapshot(v.Snapshot, o.Now()); err != nil {
			return broken(o, "the doc could not be copied before the write: "+err.Error())
		}
	}
	return v
}

const brokenTail = ". Every guarded call is refused until this is fixed."

func broken(o Options, what string) Verdict {
	return Verdict{Fault: what, Reason: strings.ReplaceAll(what, "\n", " ") + brokenTail + " In your own terminal: " +
		"`ultron guard check --rules '" + o.Rules + "'` names a fault in the rules; taking the guard hook out of the project's settings.json " +
		"switches it off. `ultron rollback` helps only when the previous binary has `ultron guard`: one without it refuses every call too."}
}

type call struct {
	who string // "" for the main session, the agent type for a subagent
	cwd string
}

func (c call) agent() bool { return c.who != "" }

// Check decides one payload and changes nothing. An error means the payload
// could not be read.
func (g *Guard) Check(raw []byte) (Verdict, error) {
	var p map[string]json.RawMessage // exact keys: a struct would fold case
	if err := json.Unmarshal(raw, &p); err != nil {
		return Verdict{}, err
	}
	var bad error
	field := func(m map[string]json.RawMessage, key string) (s string) {
		if v, ok := m[key]; ok {
			if err := json.Unmarshal(v, &s); err != nil && bad == nil {
				bad = fmt.Errorf("%s: %w", key, err)
			}
		}
		return s
	}
	tool, cwd, id := field(p, "tool_name"), field(p, "cwd"), field(p, "agent_id")
	c := call{who: field(p, "agent_type"), cwd: g.Root}
	if c.who == "" && id != "" {
		c.who = "unknown-subagent"
	}
	if cwd != "" {
		c.cwd = g.resolve(cwd, g.Root)
	}
	if bad == nil && tool == "" {
		bad = errors.New("no tool_name")
	}
	if bad != nil {
		return Verdict{}, bad
	}
	if g.locked != "" {
		command := ""
		if slices.Contains(*g.ShellTools, tool) {
			var in map[string]json.RawMessage
			if err := json.Unmarshal(p["tool_input"], &in); err != nil {
				return Verdict{}, fmt.Errorf("tool_input: %w", err)
			}
			if command = field(in, "command"); bad != nil || command == "" {
				return Verdict{}, errors.New("no command in tool_input")
			}
		}
		return g.look(c, tool, command), nil
	}
	if strings.HasPrefix(tool, "mcp__") {
		return Verdict{Hook: "guard_mcp", Reason: g.mcp(c, tool)}, nil
	}
	shell := slices.Contains(*g.ShellTools, tool)
	if !shell && !slices.Contains(*g.WriteTools, tool) {
		return Verdict{}, nil
	}
	var in map[string]json.RawMessage
	if err := json.Unmarshal(p["tool_input"], &in); err != nil {
		return Verdict{}, fmt.Errorf("tool_input: %w", err)
	}
	if shell {
		command := field(in, "command")
		if _, ok := in["command"]; !ok {
			bad = errors.New("no command in tool_input")
		}
		if bad != nil {
			return Verdict{}, bad
		}
		return Verdict{Hook: "guard_bash", Reason: g.shell(c, command)}, nil
	}
	file := field(in, "file_path")
	if file == "" {
		file = field(in, "notebook_path")
	}
	if bad == nil && file == "" {
		bad = errors.New("no file_path in tool_input")
	}
	if bad != nil {
		return Verdict{}, bad
	}
	v := g.write(c, g.resolve(file, c.cwd))
	v.Hook = "guard_write"
	return v, nil
}

// resolve makes a path absolute and clean, `~` and `~name` included.
func (g *Guard) resolve(p, base string) string {
	if strings.HasPrefix(p, "~") {
		name, rest, _ := strings.Cut(p[1:], "/")
		home := g.home
		if name != "" {
			home = ""
			if u, err := user.Lookup(name); err == nil {
				home = u.HomeDir
			}
		}
		if home != "" {
			p = home + "/" + rest
		}
	}
	if !path.IsAbs(p) {
		p = base + "/" + p
	}
	return path.Clean(p)
}

// under compares without regard to case: the disk of a Mac does not tell
// cases apart either.
func under(p, root string) bool {
	p, root = strings.ToLower(p), strings.ToLower(strings.TrimRight(root, "/"))
	return p == root || strings.HasPrefix(p, root+"/")
}

func (g *Guard) worktrees() string { return path.Join(g.Root, *g.Worktrees) }

// top is the folder of a checkout.
func (g *Guard) top(checkout string) string { return g.resolve(checkout, g.Root) }

// checkout names the main checkout a path is in, "" for none.
func (g *Guard) checkout(p string) string {
	if under(p, g.worktrees()) {
		return ""
	}
	for _, c := range *g.Checkouts {
		if under(p, g.top(c)) {
			return c
		}
	}
	return ""
}

// inFolder says whether a path relative to the project is in a folder of
// the rules: `a/b` is that path and all below it, `a/**` only what is
// below, and any other `*` stays inside one path element.
func inFolder(rel, folder string) bool {
	if dir, ok := strings.CutSuffix(folder, "/**"); ok {
		return strings.HasPrefix(rel, dir+"/")
	}
	if strings.ContainsAny(folder, `*?[\`) {
		ok, _ := path.Match(folder, rel)
		return ok
	}
	return under(rel, folder)
}

func fill(reason string, pairs ...string) string {
	return strings.NewReplacer(pairs...).Replace(reason)
}
