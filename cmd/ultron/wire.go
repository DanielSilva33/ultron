package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/install"
)

// asked are the flags of an install that change its plan.
type asked struct {
	force    bool
	allHooks bool     // the entries too that an earlier install left out
	start    []string // the jobs to start though they were stopped
}

// wiring is what an install changes outside Ultron's own folders.
type wiring struct {
	layout install.Layout
	hooks  install.Hooks
	edit   *install.Edit // nil when there is no Claude Code to wire
	jobs   []service
	placed []string // what the install before this one noted
	notes  []string
}

func hooksOf(home, userHome string, l install.Layout) install.Hooks {
	return install.Hooks{Path: filepath.Join(userHome, ".claude", "settings.json"), Bin: l.Bin, UserHome: userHome, Home: home, Now: time.Now}
}

// planWiring only reads. Whatever it refuses, it refuses before the build.
func planWiring(home, userHome string, l install.Layout, launchctl func(...string) error, ask asked) (*wiring, error) {
	place, err := config.LoadPlace(home)
	if err != nil {
		return nil, err
	}
	w := &wiring{layout: l, hooks: hooksOf(home, userHome, l), placed: l.Placed()}
	w.hooks.Keep = l.BinIsOurs() && !ask.allHooks
	w.hooks.Was = slices.Contains(w.placed, hooksPlaced)
	if why := leftAlone(home, place); why != "" {
		w.notes = append(w.notes, "hooks and services: left alone. "+why+": give it "+ownNames)
		return w, nil
	}
	if why := neverStarted(w.hooks); why != "" {
		again := "install"
		if w.hooks.Was { // they were in, so a plain one leaves them out
			again += " --all-hooks"
		}
		w.notes = append(w.notes, "hooks: "+why+". Start Claude Code once, then run "+again+" again")
	} else if w.edit, err = w.hooks.Wire(); err != nil {
		return nil, fmt.Errorf("nothing was installed: %w", err)
	}
	if runtime.GOOS != "darwin" {
		w.notes = append(w.notes, "services: only macOS has launchd, run `ultron agent` another way")
		return w, nil
	}
	if w.jobs, err = planServices(home, userHome, l, launchctl, ask); err != nil {
		return nil, fmt.Errorf("nothing was installed: %w", err)
	}
	return w, nil
}

const ownNames = "a `project` of its own in config.json's brain block"

// neverStarted says why there is no place for hooks: Claude Code makes its
// folder itself.
func neverStarted(h install.Hooks) string {
	if _, err := os.Stat(filepath.Dir(h.Path)); errors.Is(err, fs.ErrNotExist) {
		return "no " + filepath.Dir(h.Path) + " yet"
	}
	return ""
}

// leftAlone says why an install puts no hooks and no services in for a home.
func leftAlone(home string, place config.Place) string {
	if config.IsDefaultHome(home) || place.Project != config.DefaultPlace.Project {
		return ""
	}
	return home + " is not the default home and has the default one's names"
}

func (w *wiring) changes() bool {
	return w.edit != nil && len(w.edit.Events) > 0 || slices.ContainsFunc(w.jobs, func(s service) bool { return s.write || s.start || s.enable })
}

func (w *wiring) show(out io.Writer) {
	if e := w.edit; e != nil {
		if len(e.Out) == len(install.HookEvents) {
			fmt.Fprintf(out, "hooks: somebody took every entry out of %s, so Claude Code does not call ultron. They stay out; --all-hooks adds them\n", w.hooks.Path)
		} else if len(e.Out) > 0 {
			fmt.Fprintf(out, "hooks: left out, as the install before this one did: %s. --all-hooks adds them\n", strings.Join(e.Out, ", "))
		} else if len(e.Events) == 0 {
			fmt.Fprintf(out, "hooks: %s calls ultron already, it stays as it is\n", w.hooks.Path)
		} else {
			fmt.Fprintf(out, "hooks: %d entries go into %s\n  on    %s\n  each  %s\n", len(e.Events), w.hooks.Path, strings.Join(e.Events, ", "), w.hooks.Command())
			if e.Copy != "" {
				fmt.Fprintf(out, "  copy  the file as it is now: %s\n", filepath.Base(e.Copy))
			}
		}
		showEdited(out, e)
	}
	for _, s := range w.jobs {
		fmt.Fprintf(out, "service %s: %s\n", s.label, s.reason)
	}
	for _, n := range w.notes {
		fmt.Fprintln(out, n)
	}
}

func showEdited(out io.Writer, e *install.Edit) {
	for _, c := range e.Edited {
		fmt.Fprintf(out, "  stays, it is not as ultron writes it: %s\n", c)
	}
}

// apply comes after the swap: a session calls the command from the moment
// its entry is there. One part that fails does not hold up the others.
func (w *wiring) apply(out io.Writer) error {
	var errs []error
	var placed []string
	for i, s := range w.jobs {
		errs = append(errs, s.apply(out))
		// A name goes only with its block: one that was not seen, or is off, stays.
		if config.Exists(s.plist) || !s.unset && slices.Contains(w.placed, jobNames[i]) {
			placed = append(placed, jobNames[i])
		}
	}
	in := w.hooks.Was || w.edit != nil
	if w.edit != nil && len(w.edit.Events) > 0 {
		if err := w.edit.Apply(); err != nil {
			in, errs = w.hooks.Was, append(errs, fmt.Errorf("the hooks are not in: %w", err))
		} else {
			fmt.Fprintf(out, "hooks: %d entries are in %s, for every session from now on\n", len(w.edit.Events), w.hooks.Path)
		}
	}
	if in {
		placed = append(placed, hooksPlaced)
	}
	if w.edit != nil || w.jobs != nil { // a home that is left alone notes nothing
		if err := w.layout.NotePlaced(placed); err != nil {
			errs = append(errs, fmt.Errorf("what is in now is not noted, so the next install may put back what you take out: %w", err))
		}
	}
	return errors.Join(errs...)
}

// hooksPlaced is the hooks' name in Layout.Placed; a job has its own.
const hooksPlaced = "hooks"

// confirm is a variable so that a test can answer.
var confirm = func(ctx context.Context, out io.Writer, question string) (bool, error) {
	if st, err := os.Stdin.Stat(); err != nil || st.Mode()&os.ModeCharDevice == 0 {
		return false, errors.New("nothing was changed: there is no terminal to ask on. Read the plan, then add --yes")
	}
	return askYes(ctx, os.Stdin, out, question)
}

// readLine ends with ctx too. The read of a terminal does not: it stays
// behind, and the process ends soon after.
func readLine(ctx context.Context, r *bufio.Reader) (line string, err error) {
	read := make(chan struct{})
	var l string
	var lerr error
	go func() {
		defer close(read)
		l, lerr = r.ReadString('\n')
	}()
	select {
	case <-read:
		line, err = l, lerr
	case <-ctx.Done():
	}
	if ctx.Err() != nil {
		return "", fmt.Errorf("stopped, nothing was changed: %w", ctx.Err())
	}
	return line, err
}

func askYes(ctx context.Context, in io.Reader, out io.Writer, question string) (bool, error) {
	fmt.Fprintf(out, "%s [y/N] ", question)
	line, err := readLine(ctx, bufio.NewReader(in))
	if ctx.Err() != nil {
		return false, err
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true, nil
	}
	return false, errors.New("nothing was changed")
}
