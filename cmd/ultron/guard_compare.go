package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge/guard"
	"github.com/DanielSilva33/ultron/internal/edge/guardcmp"
)

// guardCompare gives the calls of the last days to this guard and to another
// one, `-- CMD...`. It ends in 0 when the other refuses nothing more (but
// the calls of --known), 1 when it does, and 2 when nothing can be said: a guard without an answer, or a
// transcript that was not read.
func guardCompare(args []string, stdout, stderr io.Writer) int {
	var days, jobs, show int
	var transcripts, tool, knownFile string
	o, argv, err := guardOptions(args, stderr, false, func(fs *flag.FlagSet) {
		fs.IntVar(&days, "days", 7, "how many days back")
		fs.StringVar(&transcripts, "transcripts", "", "a folder of transcripts (default: this project's under ~/.claude/projects)")
		fs.StringVar(&tool, "tool", "shell", "which calls: shell or mcp")
		fs.IntVar(&jobs, "jobs", 4, "calls judged at once")
		fs.StringVar(&knownFile, "known", "", "a file of calls the other guard is wrong about: sha256 and reason, a line each")
		fs.IntVar(&show, "show", 3, "examples per rule")
	})
	fail := func(err error) int {
		fmt.Fprintln(stderr, "ultron: guard compare:", err)
		return denyExit
	}
	switch {
	case err != nil:
		return fail(err)
	case len(argv) > 0 && (len(argv) == len(args) || args[len(args)-len(argv)-1] != "--"):
		return fail(fmt.Errorf("unknown argument %q; the other guard goes after --", argv[0]))
	case days < 1 || jobs < 1 || show < 0:
		return fail(errors.New("--days and --jobs count from 1, --show from 0"))
	case tool != "shell" && tool != "mcp": // the other guard copies a doc before a write
		return fail(errors.New("--tool is shell or mcp; a file write cannot be asked twice"))
	}
	var known map[string]string
	if knownFile != "" {
		b, err := os.ReadFile(knownFile)
		if err == nil {
			known, err = guardcmp.Known(string(b))
		}
		if err != nil {
			return fail(fmt.Errorf("--known: %w", err))
		}
	}
	g, err := o.Open()
	if err != nil {
		return fail(err)
	}
	dirs := []string{transcripts}
	if transcripts == "" {
		if dirs, err = projectTranscripts(o.Root); err != nil {
			return fail(err)
		}
	}
	shell := map[string]bool{}
	for _, t := range *g.ShellTools {
		shell[t] = true
	}
	others := map[string]int{}
	calls, skipped, err := guardcmp.Calls(dirs, time.Now().AddDate(0, 0, -days), func(name string) bool {
		kind := ""
		switch {
		case shell[name]:
			kind = "shell"
		case strings.HasPrefix(name, "mcp__"):
			kind = "mcp"
		case slices.Contains(*g.WriteTools, name):
			kind = "write"
		}
		if kind != tool {
			others[kind]++
		}
		return kind == tool
	})
	if err != nil {
		return fail(err)
	}
	o.Open, o.DryRun = func() (*guard.Guard, error) { return g, nil }, true
	var other guardcmp.Asker
	if len(argv) > 0 {
		other = func(raw []byte) guardcmp.Answer {
			verdict, said := otherGuard(argv, o.Root, raw, time.Now().Add(10*time.Second)) // what a hook is given
			if verdict == "error" {
				return guardcmp.Answer{Err: errors.New(said)}
			}
			return guardcmp.Answer{Refused: verdict == "deny", Reason: said}
		}
	}
	r := guardcmp.Compare(calls, thisGuard(o), other, guard.NewNames(g.Rules), jobs, show, known)
	r.Skipped = skipped
	r.Print(stdout)
	fmt.Fprintf(stdout, "\nNOT ASKED: %d file writes (the other guard copies a doc before one)", others["write"])
	if tool == "mcp" {
		fmt.Fprintf(stdout, " · %d shell calls (--tool shell)", others["shell"])
	} else {
		fmt.Fprintf(stdout, " · %d MCP calls (--tool mcp)", others["mcp"])
	}
	fmt.Fprintf(stdout, " · %d calls of tools no rule covers · calls older than %d days · sessions of other projects", others[""], days)
	if len(argv) > 0 {
		fmt.Fprint(stdout, " · any guard but the one named after --")
	}
	fmt.Fprintln(stdout)
	if err := r.Err(); errors.Is(err, guardcmp.ErrOpen) {
		fmt.Fprintln(stderr, "ultron: guard compare:", err)
		return 1
	} else if err != nil {
		return fail(err)
	}
	return 0
}

// thisGuard asks the guard of the options. A crash, a timeout or a payload it
// cannot read refuses the call in the hook; here it is no answer.
func thisGuard(o guard.Options) guardcmp.Asker {
	return func(raw []byte) guardcmp.Answer {
		v := guard.Run(bytes.NewReader(raw), o)
		if v.Fault != "" {
			return guardcmp.Answer{Err: errors.New(v.Fault)}
		}
		return guardcmp.Answer{Refused: v.Denied(), Reason: v.Reason}
	}
}

var notInFolderName = regexp.MustCompile(`[^A-Za-z0-9]`)

// projectTranscripts are the folders Claude Code keeps for sessions started
// in the project or below it.
func projectTranscripts(root string) (dirs []string, err error) {
	base, err := transcriptsRoot("")
	if err != nil {
		return nil, err
	}
	all, err := os.ReadDir(base)
	if err != nil {
		return nil, err
	}
	name := notInFolderName.ReplaceAllString(root, "-")
	for _, d := range all {
		if (d.IsDir() || d.Type()&os.ModeSymlink != 0) && (d.Name() == name || strings.HasPrefix(d.Name(), name+"-")) {
			dirs = append(dirs, filepath.Join(base, d.Name()))
		}
	}
	if len(dirs) == 0 {
		return nil, fmt.Errorf("no transcripts of %s under %s", root, base)
	}
	return dirs, nil
}
