package guard

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
)

// maxRules bounds the rules file.
const maxRules = 1 << 20

// Pattern is a regular expression (RE2) in the rules file. The zero value
// is "not set".
type Pattern struct{ re *regexp.Regexp }

func (p *Pattern) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	if s == "" {
		return errors.New("an empty pattern matches everything; null is no pattern")
	}
	re, err := regexp.Compile(s)
	p.re = re
	return err
}

func (p Pattern) set() bool           { return p.re != nil }
func (p Pattern) match(s string) bool { return p.re != nil && p.re.MatchString(s) }
func (p Pattern) any(list []string) (string, bool) {
	for _, s := range list {
		if p.match(s) {
			return s, true
		}
	}
	return "", false
}

// Rules is one project's guard.json. Paths are relative to the project
// folder. The keys in required must be there, empty or not: a section that
// was lost must not read as "no rule".
type Rules struct {
	Version      *int                `json:"version"`
	ShellTools   *[]string           `json:"shell_tools"` // tools whose input is a shell command
	WriteTools   *[]string           `json:"write_tools"` // tools that write a file
	Worktrees    *string             `json:"worktrees"`   // where agents work
	Checkouts    *[]string           `json:"checkouts"`   // main checkouts, protected
	Roles        *map[string]Role    `json:"roles"`
	Text         *[]TextRule         `json:"text"`
	Attribution  *Attribution        `json:"attribution"`
	ReadOnly     *[]string           `json:"read_only_commands"` // all a read-only role may start
	ReadOnlyArgs *map[string]Pattern `json:"read_only_args"`     // by program: arguments with which it writes or starts another
	SecretFiles  *SecretFiles        `json:"secret_files"`
	Commands     *[]Rule             `json:"commands"`
	HiddenVerbs  *[]string           `json:"hidden_verbs"` // refused after a program whose name is in a variable
	Wrappers     *[]Wrapper          `json:"wrappers"`
	CLIs         *[]CLI              `json:"clis"`
	Git          *Git                `json:"git"`
	GH           *GH                 `json:"gh"`
	Write        *Write              `json:"write"`
	MCP          *map[string]MCP     `json:"mcp"`
	Aliases      *map[string]string  `json:"aliases"` // the shortcuts of the owner's shell; may be left out

	// DataPrograms name files, packages, scripts or processes behind them, and
	// start none; may be left out for the ones the guard knows.
	DataPrograms *[]string `json:"data_programs"`

	general bool   // no project's rules but the built-in ones; no file can say so
	note    string // what a session is told once about these rules; "" for nothing
	edited  bool   // the approved bytes judge, because the file no longer holds them
	locked  string // why these rules only let a call look; "" for rules that count
}

// Role is a named agent. Without Write it falls under write.agents.
type Role struct {
	Write    *[]string `json:"write"`
	ReadOnly bool      `json:"read_only"`
	MCP      bool      `json:"mcp"`
}

// Wrapper is a program of the project that runs the command after it. Skip
// counts its own words before that command. Scratch: the command gets an
// environment of its own, where a build of a guarded program is free.
type Wrapper struct {
	Name    string `json:"name"`
	Skip    int    `json:"skip"`
	Scratch bool   `json:"scratch"`
}

// SecretFiles are the files no command may read. Name finds one anywhere in a
// word and Word when the word is nothing else; what Except finds is cut out
// first. NotRun may name them: it does not read them.
type SecretFiles struct {
	Name         Pattern  `json:"name"`
	Word         Pattern  `json:"word"`
	Except       Pattern  `json:"except"`
	NotRun       []string `json:"not_run"`
	Samples      []string `json:"samples"` // a glob that may end before the name does is tried on these
	Reason       string   `json:"reason"`
	SearchReason string   `json:"search_reason"` // a recursive grep over a checkout that holds one
}

// TextRule refuses a command by its text, quotes and heredocs included.
type TextRule struct {
	Who    string  `json:"who"`
	Match  Pattern `json:"match"`
	Reason string  `json:"reason"`
}

// Attribution refuses a text in a git or gh command and in the message file
// one names.
type Attribution struct {
	Match  Pattern `json:"match"`
	Reason string  `json:"reason"`
}

// Rule refuses a command when every condition it sets holds. Who is all
// (the default), main, agents or read_only. In git.rules, run names the
// subcommand.
type Rule struct {
	Who       string   `json:"who"`
	Run       []string `json:"run"`     // the program is one of these
	NotRun    []string `json:"not_run"` // the program is none of these
	Path      Pattern  `json:"path"`    // the program as it was typed
	Arg       Pattern  `json:"arg"`     // an argument matches
	ArgExcept Pattern  `json:"arg_except"`
	NoArg     Pattern  `json:"no_arg"`    // no argument matches
	Arg1      Pattern  `json:"arg1"`      // the first argument matches
	Arg1Not   Pattern  `json:"arg1_not"`  // the first argument is missing or does not match
	MinWords  int      `json:"min_words"` // at least this many arguments are no options
	Bare      bool     `json:"bare"`      // no argument but options: the default of the program runs
	Checkout  []string `json:"checkout"`  // it runs in one of these main checkouts, "*" for any
	DirVar    string   `json:"dir_var"`   // this variable does not name a worktree
	Object    Pattern  `json:"object"`    // docker: a container, network or volume it names matches
	Reason    string   `json:"reason"`
}

// CLI is a program whose verbs agents get one by one.
type CLI struct {
	Name    string  `json:"name"`
	Names   Pattern `json:"names"`   // the base names it goes by
	Package string  `json:"package"` // its Go package folder: `go run` and `go build` of it count
	Module  string  `json:"module"`  // its import path, as in the build info of a renamed binary
	Allow   []Verb  `json:"allow"`
	Reason  string  `json:"reason"`
}

// Verb is what an agent may run: one of Verbs, as one or two words.
type Verb struct {
	Verbs   []string `json:"verbs"`
	NotArg  Pattern  `json:"not_arg"`
	NotArg1 Pattern  `json:"not_arg1"` // the first argument after the verb
	Needs   string   `json:"needs"`
}

type Git struct {
	Read  []string `json:"read"` // all an agent may run in a main checkout, and a read-only role anywhere
	Push  Push     `json:"push"`
	Rules []Rule   `json:"rules"`
}

type Push struct {
	Remote   string   `json:"remote"`
	Branch   Pattern  `json:"branch"`
	Branches string   `json:"branches"` // Branch in words
	Flags    []string `json:"flags"`
	Note     string   `json:"note"`
}

type GH struct {
	Read       []string `json:"read"`
	Main       []string `json:"main"`
	Deny       []string `json:"deny"`
	DenyAPI    Pattern  `json:"deny_api"`
	DenyReason string   `json:"deny_reason"`
}

type Write struct {
	Deny        []WriteDeny `json:"deny"`
	Scratch     []string    `json:"scratch"`      // absolute prefixes open to every agent
	Agents      []string    `json:"agents"`       // folders open to an agent with no write roots of its own
	ShellClosed []string    `json:"shell_closed"` // folders outside the project no agent writes from the shell
	ShellReason string      `json:"shell_reason"`
	Snapshot    Snapshot    `json:"snapshot"`
}

// WriteDeny refuses a file by its base name, to everyone.
type WriteDeny struct {
	Name   Pattern `json:"name"`
	Except Pattern `json:"except"`
	Reason string  `json:"reason"`
}

// Snapshot copies a doc before the main session writes it.
type Snapshot struct {
	Dir  string   `json:"dir"`
	Docs []string `json:"docs"`
}

// MCP is one MCP server. A call that is not a read is a write; an unlisted
// server is open.
type MCP struct {
	Read      Pattern  `json:"read"`
	Never     []string `json:"never"`
	MainOnly  []string `json:"main_only"` // reads refused to every agent
	MainWrite bool     `json:"main_write"`
	Hand      Pattern  `json:"hand"` // writes refused to the main session too
	Reason    string   `json:"reason"`
}

// Load reads and checks a rules file.
func Load(file string) (*Rules, error) {
	b, err := readRules(file)
	if err != nil {
		return nil, err
	}
	r, err := Parse(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return r, nil
}

func readRules(file string) ([]byte, error) {
	fi, err := os.Stat(file)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > maxRules {
		return nil, fmt.Errorf("%s: not a regular file under %d bytes", file, maxRules)
	}
	return os.ReadFile(file)
}

// Parse is strict: an unknown, repeated or missing key, a bad pattern and a
// rule that could never or always hold are errors.
func Parse(b []byte) (*Rules, error) {
	if err := repeatedKey(json.NewDecoder(bytes.NewReader(b)), false); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var r Rules
	if err := dec.Decode(&r); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("text after the rules")
	}
	if err := r.check(); err != nil {
		return nil, err
	}
	return &r, missingKey(b)
}

// required are the keys under the top level that refuse something. (The top
// level has its own list in check, which sees them as nil.)
var required = map[string][]string{
	"attribution": {"match", "reason"},
	// without samples a glob that ends early (.e*) names no secret file
	"secret_files": {"samples"},
	"git":          {"read", "push", "rules"},
	"gh":           {"read", "main", "deny", "deny_api"},
	"write":        {"deny", "scratch", "agents", "snapshot", "shell_closed", "shell_reason"},
}

func missingKey(b []byte) error {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(b, &top); err != nil {
		return err
	}
	for section, keys := range required {
		var in map[string]json.RawMessage
		if err := json.Unmarshal(top[section], &in); err != nil { // the decoder takes "Git" too, this check would not see it
			return fmt.Errorf("key %q is missing under that very name", section)
		}
		for _, k := range keys {
			if _, ok := in[k]; !ok {
				return fmt.Errorf("key %q is missing in %q", k, section)
			}
		}
	}
	var servers map[string]map[string]json.RawMessage
	if err := json.Unmarshal(top["mcp"], &servers); err != nil {
		return errors.New(`key "mcp" is missing under that very name`)
	}
	for name, server := range servers {
		if _, ok := server["main_only"]; !ok {
			return fmt.Errorf("key \"main_only\" is missing in mcp server %q", name)
		}
	}
	return nil
}

// repeatedKey reads one value and refuses an object that names a key twice:
// the decoder would keep the last one, and folds case. exact: the keys are
// names of the owner's shell, where gbd and gbD are two.
func repeatedKey(dec *json.Decoder, exact bool) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	seen, within := map[string]bool{}, false
	for dec.More() {
		if delim == '{' {
			k, err := dec.Token()
			if err != nil {
				return err
			}
			key := k.(string)
			if !exact {
				key = strings.ToLower(key)
			}
			within = key == "aliases"
			if seen[key] {
				return fmt.Errorf("key %q is there twice", k)
			}
			seen[key] = true
		}
		if err := repeatedKey(dec, within); err != nil {
			return err
		}
	}
	_, err = dec.Token()
	return err
}

func (r *Rules) check() error {
	for _, k := range []struct {
		name   string
		absent bool
	}{
		{"version", r.Version == nil}, {"shell_tools", r.ShellTools == nil}, {"write_tools", r.WriteTools == nil},
		{"worktrees", r.Worktrees == nil}, {"checkouts", r.Checkouts == nil}, {"roles", r.Roles == nil},
		{"text", r.Text == nil}, {"attribution", r.Attribution == nil}, {"read_only_commands", r.ReadOnly == nil},
		{"commands", r.Commands == nil}, {"wrappers", r.Wrappers == nil}, {"clis", r.CLIs == nil}, {"git", r.Git == nil},
		{"gh", r.GH == nil}, {"write", r.Write == nil}, {"mcp", r.MCP == nil},
		{"hidden_verbs", r.HiddenVerbs == nil},
		{"secret_files", r.SecretFiles == nil},
		{"read_only_args", r.ReadOnlyArgs == nil},
	} {
		if k.absent {
			return fmt.Errorf("key %q is missing", k.name)
		}
	}
	if *r.Version != 1 {
		return fmt.Errorf("version %d is not 1", *r.Version)
	}
	if len(*r.ShellTools) == 0 || len(*r.WriteTools) == 0 {
		return errors.New("shell_tools and write_tools need at least one tool")
	}
	folders := []string{*r.Worktrees}
	for _, c := range *r.Checkouts {
		if rest, home := strings.CutPrefix(c, "~/"); home && path.Clean(rest) == rest || path.IsAbs(c) && path.Clean(c) == c && c != "/" {
			continue // a checkout may stand outside the project
		}
		folders = append(folders, c)
	}
	for name, role := range *r.Roles {
		if name == "" {
			return errors.New("a role has no name")
		}
		if role.Write != nil {
			folders = append(folders, *role.Write...)
		}
	}
	folders = append(append(folders, r.Write.Agents...), r.Write.Snapshot.Docs...)
	if len(r.Write.Snapshot.Docs) > 0 {
		folders = append(folders, r.Write.Snapshot.Dir)
	}
	for _, f := range folders {
		if f == "" || f == "." || path.IsAbs(f) || path.Clean(f) != f || strings.HasPrefix(f, "..") {
			return fmt.Errorf("folder %q is not a clean path below the project folder", f)
		}
		if _, err := path.Match(f, ""); err != nil {
			return fmt.Errorf("folder %q: %w", f, err)
		}
	}
	for _, p := range r.Write.Scratch {
		if !path.IsAbs(p) || strings.Trim(p, "/") == "" {
			return fmt.Errorf("scratch %q is not an absolute prefix", p)
		}
	}
	for _, x := range *r.Wrappers {
		if x.Name == "" || path.Base(x.Name) != x.Name || x.Skip < 0 {
			return fmt.Errorf("wrapper %q needs a bare program name and a skip that counts words", x.Name)
		}
	}
	if s := r.SecretFiles; !s.Name.set() || !s.Word.set() || !s.Except.set() || s.Reason == "" || s.SearchReason == "" {
		return errors.New("secret_files needs name, word, except, reason and search_reason")
	}
	if len(r.Write.ShellClosed) == 0 || r.Write.ShellReason == "" {
		return errors.New("write needs shell_closed and shell_reason")
	}
	for _, f := range r.Write.ShellClosed {
		if !path.IsAbs(f) && !strings.HasPrefix(f, "~/") {
			return fmt.Errorf("shell_closed %q is not an absolute path", f)
		}
	}
	for i, t := range *r.Text {
		if !whos[t.Who] || !t.Match.set() || t.Reason == "" {
			return fmt.Errorf("text rule %d needs who, match and reason", i+1)
		}
	}
	if a := r.Attribution; a.Match.set() != (a.Reason != "") {
		return errors.New("attribution needs both match and reason, or neither")
	}
	for _, list := range []struct {
		name  string
		rules []Rule
	}{{"commands", *r.Commands}, {"git.rules", r.Git.Rules}} {
		for i, c := range list.rules {
			err := c.check(*r.Checkouts)
			for _, name := range slices.Concat(c.Run, c.NotRun) {
				if err == nil && r.neverSeen(name, list.name == "git.rules") {
					err = fmt.Errorf("no rule ever sees %q: name a program by its base name, and not one the guard opens itself", name)
				}
			}
			if err != nil {
				return fmt.Errorf("%s rule %d: %w", list.name, i+1, err)
			}
		}
	}
	for _, c := range *r.CLIs {
		if c.Name == "" || !c.Names.set() || c.Reason == "" || (c.Package == "") != (c.Module == "") {
			return fmt.Errorf("cli %q needs name, names and reason, and package with module", c.Name)
		}
		for _, v := range c.Allow {
			if len(v.Verbs) == 0 {
				return fmt.Errorf("cli %q allows an entry with no verbs", c.Name)
			}
		}
	}
	if p := r.Git.Push; p.Branch.set() && (p.Remote == "" || p.Branches == "") {
		return errors.New("git.push needs remote and branches beside branch")
	}
	if (len(r.GH.Deny) > 0 || r.GH.DenyAPI.set()) && r.GH.DenyReason == "" {
		return errors.New("gh needs a deny_reason")
	}
	for i, d := range r.Write.Deny {
		if !d.Name.set() || d.Reason == "" {
			return fmt.Errorf("write.deny %d needs name and reason", i+1)
		}
	}
	for name, m := range *r.MCP {
		if !m.Read.set() || m.Reason == "" {
			return fmt.Errorf("mcp server %q needs read and reason", name)
		}
	}
	return nil
}

// neverSeen says that the guard handles a name before the rules, or looks for
// it in another form.
func (r *Rules) neverSeen(name string, git bool) bool {
	if git {
		return name == "push" || strings.ContainsAny(name, " /")
	}
	_, wraps := wrapperWords[name]
	return wraps || keywords[name] || name == "cd" || name == "chdir" || name == "pushd" || name == "popd" || name == "eval" || path.Base(name) != name ||
		slices.ContainsFunc(*r.Wrappers, func(x Wrapper) bool { return x.Name == name })
}

var whos = map[string]bool{"": true, "all": true, "main": true, "agents": true, "read_only": true}

func (c Rule) check(checkouts []string) error {
	switch {
	case !whos[c.Who]:
		return fmt.Errorf("who %q is not all, main, agents or read_only", c.Who)
	case c.Reason == "":
		return errors.New("no reason")
	case len(c.Run) == 0 && len(c.NotRun) == 0 && !c.Path.set():
		return errors.New("needs run, not_run or path")
	case c.ArgExcept.set() && !c.Arg.set():
		return errors.New("arg_except without arg")
	}
	for _, k := range c.Checkout {
		if k != "*" && !slices.Contains(checkouts, k) {
			return fmt.Errorf("checkout %q is not in checkouts", k)
		}
	}
	return nil
}
