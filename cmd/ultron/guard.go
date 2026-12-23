package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge/guard"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

// denyExit is the exit code a PreToolUse hook refuses a call with. Any
// other non-zero code lets the call through, so every failure of the guard
// itself must end in this one.
const denyExit = 2

// guardMain returns the exit code. Unlike runHook it fails closed.
func guardMain(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	verb := ""
	if len(args) > 0 && slices.Contains([]string{"check", "approve", "aliases", "diff", "observe", "compare"}, args[0]) {
		verb, args = args[0], args[1:]
	}
	switch verb {
	case "diff":
		guardDiff(args, stdin, stdout, stderr)
		return 0
	case "observe":
		guardObserve(args, stdin)
		return 0
	case "compare":
		return guardCompare(args, stdout, stderr)
	case "aliases":
		if err := guardAliases(args, stdout, stderr); err != nil {
			fmt.Fprintln(stderr, "ultron: guard aliases: "+err.Error())
			return 1
		}
		return 0
	case "approve":
		if err := guardApprove(args, stdout, stderr); err != nil {
			fmt.Fprintln(stderr, "ultron: guard approve: "+err.Error())
			return 1
		}
		return 0
	}
	o, _, err := guardOptions(args, stderr, verb == "")
	if err != nil {
		fmt.Fprintln(stderr, "BLOCKED by guard: "+err.Error())
		return denyExit
	}
	if verb == "check" {
		g, err := o.Open()
		if err == nil {
			err = g.CheckProject()
		}
		if err != nil {
			fmt.Fprintln(stderr, "ultron: "+err.Error())
			return 1
		}
		home, err := config.Home()
		var found guard.Found
		if err == nil {
			found, err = guard.State(home, o.Rules, !g.General())
		}
		if err != nil {
			fmt.Fprintln(stderr, "ultron: the approval cannot be read: "+err.Error())
			return 1
		}
		defer func() { fmt.Fprintln(stdout, lastObserved(home)) }()
		switch {
		case found.State != guard.Approved:
			does := "lets calls only look"
			if found.Approved != nil {
				does = "follows the rules approved before"
			}
			fmt.Fprintf(stderr, "ultron: the rules are sound, but %s is %s: the guard %s. In your own terminal: ultron guard approve --rules '%s'\n", o.Rules, found.State, does, o.Rules)
			return 1
		case g.General():
			fmt.Fprintln(stdout, "ok the general rules, there is no "+o.Rules)
		default:
			fmt.Fprintln(stdout, "ok approved "+o.Rules)
		}
		return 0
	}
	v := guard.Run(stdin, o)
	if v.Note != "" {
		// The owner reads the note of an allowed call, the model that of a
		// refusal: each is told once.
		thing := v.Note
		if v.Denied() {
			thing = "refused: " + thing
		}
		if home, err := config.Home(); err == nil && !guard.FirstTime(home, v.Session, thing, time.Now()) {
			v.Note = ""
		}
	}
	if v.Denied() {
		fmt.Fprintln(stderr, strings.TrimSpace(v.Sentence()+"\n"+v.Note))
		return denyExit
	}
	answerGuard(v.Note, stdout)
	return 0
}

// lastObserved says when guard observe was called last: a log that does not
// grow says the same for a hook that is gone and for nothing to refuse.
func lastObserved(home string) string {
	at, asked, denied, err := guard.LastBeat(home)
	switch {
	case err != nil:
		return "guard observe: its last call cannot be read: " + err.Error()
	case at.IsZero():
		return "guard observe was never called"
	}
	return fmt.Sprintf("guard observe was last called at %s: %d asked, %d refused that day", at.UTC().Format(time.RFC3339), asked, denied)
}

// guardAliases prints the shortcuts of the owner's shell as the "aliases" of
// a rules file, for the owner to read and paste: the start files of the shell
// run, and a text of theirs may hold a secret.
func guardAliases(args []string, stdout, stderr io.Writer) error {
	if len(args) > 0 {
		return fmt.Errorf("unknown argument %q", args[0])
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "zsh", "-ic", "alias -L")
	cmd.WaitDelay = time.Second
	printed, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("zsh -ic 'alias -L': %w", err)
	}
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("  ", "  ")
	aliases, unread := guard.ParseAliases(string(printed))
	if len(unread) > 0 {
		fmt.Fprintf(stderr, "ultron: guard aliases: not read: %s. The guard does not know them: write them into the list yourself.\n", strings.Join(unread, ", "))
	}
	if err := enc.Encode(aliases); err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, `  "aliases": `+strings.TrimSpace(b.String()))
	return err
}

// ownerTerminal is where a person can answer. The shell of an agent has none.
var ownerTerminal = func() (io.ReadWriteCloser, error) { return os.OpenFile("/dev/tty", os.O_RDWR, 0) }

// guardApprove writes down the sum of a project's rules file, for its owner
// alone: the operator token, and a yes at a terminal.
func guardApprove(args []string, stdout, stderr io.Writer) error {
	var forget bool
	o, rest, err := guardOptions(args, stderr, false, func(fs *flag.FlagSet) {
		fs.BoolVar(&forget, "forget", false, "take the approval back, for a project that gave up its own rules")
	})
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return fmt.Errorf("unknown argument %q", rest[0])
	}
	home, err := config.Home()
	if err != nil {
		return err
	}
	if _, err := operatorToken(home, "guard approve"); err != nil {
		return err
	}
	var b []byte
	question := "Take back the approval of " + o.Rules + "? "
	if !forget {
		found, err := guard.State(home, o.Rules, true)
		if err != nil {
			return err
		}
		if b = found.Now; b == nil {
			return fmt.Errorf("%s is %s (--forget takes an approval back)", o.Rules, found.State)
		}
		r, err := guard.Parse(b)
		if err != nil {
			return fmt.Errorf("%s: %w", o.Rules, err)
		}
		g, err := guard.New(r, o.Root)
		if err != nil {
			return err
		}
		if err := g.CheckProject(); err != nil {
			return err
		}
		changes := "There are no approved rules to compare with: read the whole file.\n"
		if found.Approved != nil {
			changes = guard.Diff(found.Approved, b)
		}
		question = changes + fmt.Sprintf("%s\nsha256 %x, now %s.\nHave you read it, and may the guard follow it? ", o.Rules, sha256.Sum256(b), found.State)
	}
	tty, err := ownerTerminal()
	if err != nil {
		return fmt.Errorf("it needs a terminal, for the owner's yes: %w", err)
	}
	defer tty.Close()
	fmt.Fprint(tty, question+"Type yes: ")
	if said, _ := bufio.NewReader(tty).ReadString('\n'); strings.TrimSpace(said) != "yes" {
		return errors.New("no yes, nothing changed")
	}
	if err := guard.Approve(home, o.Rules, b, time.Now()); err != nil {
		return err
	}
	if forget {
		fmt.Fprintln(stdout, "taken back "+o.Rules)
	} else {
		fmt.Fprintln(stdout, "approved "+o.Rules)
	}
	return nil
}

// guardOptions finds the project folder and its rules. rest is what
// follows the flags. pinned: the rules count only when the owner approved
// them, as they do in the hook.
func guardOptions(args []string, stderr io.Writer, pinned bool, more ...func(*flag.FlagSet)) (o guard.Options, rest []string, err error) {
	fs := flag.NewFlagSet("guard", flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("root", os.Getenv("CLAUDE_PROJECT_DIR"), "the project folder")
	rules := fs.String("rules", "", "the rules file (default <root>/.claude/guard.json)")
	for _, add := range more {
		add(fs)
	}
	if err := fs.Parse(args); err != nil {
		return o, nil, err
	}
	if *root == "" && *rules == "" {
		return o, nil, errors.New("no project folder: set CLAUDE_PROJECT_DIR or pass --root")
	}
	load, named := guard.Load, *rules != ""
	if !named {
		load = func(file string) (*guard.Rules, error) { return guard.LoadOrGeneral(file, *root) }
		*rules = filepath.Join(*root, ".claude", "guard.json")
	}
	if *root == "" { // `guard check --rules F` from a terminal
		*root = filepath.Dir(filepath.Dir(*rules))
	}
	if *root, err = filepath.Abs(*root); err != nil {
		return o, nil, err
	}
	if *rules, err = filepath.Abs(*rules); err != nil { // an approval is kept by the whole path
		return o, nil, err
	}
	if pinned {
		load = func(file string) (*guard.Rules, error) {
			home, err := config.Home()
			if err != nil {
				return nil, err
			}
			return guard.LoadApproved(home, file, *root, named)
		}
	}
	return guard.Options{Root: *root, Rules: *rules, Timeout: guard.Timeout, Now: time.Now, Open: func() (*guard.Guard, error) {
		r, err := load(*rules)
		if err != nil {
			return nil, err
		}
		return guard.New(r, *root)
	}}, fs.Args(), nil
}

// guardObserve decides one payload and only writes a refusal down. It runs
// beside a live guard for weeks: whatever goes wrong, a broken rules file or
// a missing home, it says nothing and lets the call through. All of it has
// one deadline, the writing too.
func guardObserve(args []string, stdin io.Reader) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() { _ = recover() }()
		observe(args, stdin, time.Now().Add(guard.Timeout))
	}()
	select {
	case <-done:
	case <-time.After(guard.Timeout + time.Second): // the rest is for the line
	}
}

func observe(args []string, stdin io.Reader, deadline time.Time) {
	home, err := config.Home()
	if err != nil {
		return
	}
	raw, err := readBy(stdin, deadline)
	o, _, bad := guardOptions(args, io.Discard, true)
	if err == nil {
		err = bad
	}
	open := o.Open
	var opened atomic.Pointer[guard.Guard]
	o.Open = func() (*guard.Guard, error) {
		if err != nil {
			return nil, err
		}
		g, err := open()
		if err == nil {
			opened.Store(g)
		}
		return g, err
	}
	o.DryRun, o.Timeout = true, time.Until(deadline)
	v := guard.Run(bytes.NewReader(raw), o)
	_ = guard.Beat(home, v.Denied(), time.Now())
	if v.Denied() {
		_ = guard.Observe(home, raw, v, opened.Load(), time.Now())
	}
}

// guardDiff gives one payload to this guard and to another one, and prints a
// line when they differ. It is registered beside the live guard, where any
// other exit code would refuse the call, so it always ends in 0. Both guards
// share one deadline, under the 10 s a hook is given.
func guardDiff(args []string, stdin io.Reader, stdout, stderr io.Writer) {
	defer func() {
		if p := recover(); p != nil {
			fmt.Fprintln(stderr, "ultron: guard diff:", p)
		}
	}()
	deadline := time.Now().Add(guard.Timeout)
	o, other, err := guardOptions(args, stderr, false)
	if err == nil && len(other) == 0 {
		err = errors.New("name the other guard: guard diff [flags] -- CMD")
	}
	var raw []byte
	if err == nil {
		raw, err = readBy(stdin, deadline)
	}
	if err != nil {
		fmt.Fprintln(stderr, "ultron: guard diff:", err)
		return
	}
	var p struct {
		Tool  string `json:"tool_name"`
		Agent string `json:"agent_type"`
		Input struct {
			Command  string `json:"command"`
			File     string `json:"file_path"`
			Notebook string `json:"notebook_path"`
		} `json:"tool_input"`
	}
	_ = json.Unmarshal(raw, &p)
	if p.Input.File != "" || p.Input.Notebook != "" {
		return // the other guard copies a doc before a write; asked twice, it would copy twice
	}
	o.DryRun, o.Timeout = true, time.Until(deadline)
	mine := guard.Run(bytes.NewReader(raw), o)
	sentence, verdict := "", "allow"
	if mine.Denied() {
		sentence, verdict = mine.Sentence(), "deny"
	}
	theirs, said := otherGuard(other, o.Root, raw, deadline)
	kind := "sentence"
	if theirs != verdict {
		kind = "verdict"
	} else if said == sentence {
		return
	}
	program := ""
	if p.Input.Command != "" {
		program = " program=" + guard.Program(p.Input.Command)
	}
	fmt.Fprintf(stdout, "guard diff: %s tool=%s agent=%s%s sha=%x ultron=%s %q other=%s %q\n", kind, scanner.OneLine(p.Tool, 80), scanner.OneLine(p.Agent, 80),
		program, sha256.Sum256(raw), verdict, withoutWordsOf(p.Input.Command, sentence), theirs, withoutWordsOf(p.Input.Command, said))
}

// readBy reads one payload until the deadline.
func readBy(r io.Reader, deadline time.Time) ([]byte, error) {
	type read struct {
		raw []byte
		err error
	}
	done := make(chan read, 1)
	go func() {
		raw, err := io.ReadAll(io.LimitReader(r, guard.MaxPayload))
		done <- read{raw, err}
	}()
	select {
	case got := <-done:
		return got.raw, got.err
	case <-time.After(time.Until(deadline)):
		return nil, errors.New("the payload does not end")
	}
}

func otherGuard(argv []string, root string, payload []byte, deadline time.Time) (verdict, said string) {
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	var errOut bytes.Buffer
	cmd.Stdin, cmd.Stderr = bytes.NewReader(payload), &errOut
	cmd.Env = append(os.Environ(), "CLAUDE_PROJECT_DIR="+root)
	cmd.WaitDelay = 100 * time.Millisecond
	err := cmd.Run()
	switch {
	case err == nil:
		return "allow", strings.TrimSpace(errOut.String())
	case cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == denyExit:
		return "deny", strings.TrimSpace(errOut.String())
	}
	return "error", err.Error()
}

var word = regexp.MustCompile(`[\pL\pN_]+`)

// withoutWordsOf cuts every word of the command out of a sentence that may
// quote it: a command can carry a password that no scanner knows. The
// payload's hash finds the call.
func withoutWordsOf(command, sentence string) string {
	quoted := map[string]bool{}
	for _, w := range word.FindAllString(command, -1) {
		quoted[w] = true
	}
	return scanner.OneLine(word.ReplaceAllStringFunc(sentence, func(w string) string {
		if quoted[w] {
			return "…"
		}
		return w
	}), 400)
}
