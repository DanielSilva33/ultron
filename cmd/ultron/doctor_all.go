package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/backup"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/edge/harvest"
	"github.com/DanielSilva33/ultron/internal/edge/shipper"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
	"github.com/DanielSilva33/ultron/internal/install"
)

// lookPath is a variable so that a test says what this Mac has.
var lookPath = exec.LookPath

// fault is what is wrong and what to do about it.
type fault struct{ what, mend string }

// health is one run of `ultron doctor` with no flag.
type health struct {
	home, userHome string
	u              config.User
	place          config.Place
	layout         install.Layout
	brain          string // the address
	elsewhere      bool   // ULTRON_BRAIN_URL names another machine's brain
	launchctl      func(...string) error
	seen           []api.Project
	waiting        bool // nothing is broken, nothing came yet
	warning        bool // it works, but for a part
}

// doctorAll looks at what a session needs to reach the board, first cause
// first. A check whose cause is already red is not run: its red would send
// the person to the wrong place.
func doctorAll(ctx context.Context, launchctl func(...string) error, out io.Writer) error {
	home, err := config.Home()
	if err != nil {
		return err
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	place := placeOf(home)
	h := &health{home: home, userHome: userHome, place: place, layout: install.DefaultLayout(userHome, place.Slug()),
		brain: brainURL(), launchctl: launchctl}
	h.elsewhere = strings.TrimRight(h.brain, "/") != place.URL()
	red := map[string]bool{}
	n, next := 0, ""
	for _, c := range []struct {
		name  string
		needs []string
		run   func(context.Context) (string, *fault)
	}{
		{"config", nil, h.config},
		{"tokens", []string{"config"}, h.tokens},
		{"docker", nil, h.docker},
		{"brain", []string{"config", "tokens", "docker"}, h.brainUp},
		{"search", []string{"brain"}, h.search},
		{"harvest", []string{"config", "brain"}, h.harvest},
		{"hook", nil, h.hook},
		{"agent", []string{"config", "tokens"}, h.agent},
		{"events", nil, h.events},
		{"jobs", []string{"config"}, h.jobs},
		{"limits", []string{"config", "hook"}, h.limits},
		{"sessions", []string{"brain", "hook", "agent"}, h.sessions},
		{"alarms", []string{"brain", "sessions"}, h.alarms},
	} {
		if i := slices.IndexFunc(c.needs, func(s string) bool { return red[s] }); i >= 0 {
			red[c.name] = true
			fmt.Fprintf(out, "-     %-9s not looked at: %s comes first\n", c.name, c.needs[i])
			continue
		}
		h.waiting, h.warning = false, false
		good, bad := c.run(ctx)
		switch {
		case bad != nil:
			red[c.name] = true
			if n++; n == 1 {
				next = bad.mend
			}
			fmt.Fprintf(out, "RED   %-9s %s\n      %-9s -> %s\n", c.name, bad.what, "", bad.mend)
		case good == "": // this home does not ask for it
		case h.warning:
			fmt.Fprintf(out, "warn  %-9s %s\n", c.name, good)
		case h.waiting:
			fmt.Fprintf(out, "wait  %-9s %s\n", c.name, good)
		default:
			fmt.Fprintf(out, "ok    %-9s %s\n", c.name, good)
		}
	}
	if n > 0 {
		return fmt.Errorf("doctor: %d red; mend the first one, then run `%s doctor` again\nnext: %s", n, h.command(), next)
	}
	fmt.Fprintf(out, "nothing is red. The board: %s (sign in with the token in %s)\n", h.brain, config.TokenPath(home, domain.ClassAgent))
	return nil
}

func (h *health) command() string { return commandOf(h.layout) }

// commandOf is how the person calls ultron: by its path where it is not on
// PATH, and as this run was called where nothing is installed.
func commandOf(l install.Layout) string {
	name := filepath.Base(l.Bin)
	if _, err := lookPath(name); err == nil {
		return name
	}
	if config.Exists(l.Bin) {
		return shellWord(l.Bin)
	}
	return invoked()
}

// shellWord quotes a path the shell would cut.
func shellWord(s string) string {
	if !strings.ContainsAny(s, " \t'\"\\$&;|<>()*?[]#~`!") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func (h *health) config(context.Context) (string, *fault) {
	u, err := config.LoadUser(h.home)
	path := config.ConfigPath(h.home)
	if errors.Is(err, fs.ErrNotExist) {
		return "", &fault{"there is no " + path, h.command() + " init"}
	}
	if err == nil {
		_, err = u.Place()
	}
	if err != nil {
		return "", &fault{strings.ReplaceAll(err.Error(), "\n", "; "), "correct it in " + shellWord(path)}
	}
	h.u = u
	var gone []string
	for _, r := range u.Roots {
		if fi, err := os.Stat(r); err != nil || !fi.IsDir() {
			gone = append(gone, r)
		}
	}
	if len(gone) == len(u.Roots) {
		mend := "correct `roots` in " + shellWord(path)
		if _, err := os.Lstat(gone[0]); errors.Is(err, fs.ErrNotExist) {
			mend = "mkdir -p " + shellWord(gone[0]) + ", or " + mend
		}
		return "", &fault{"no projects folder is there: " + strings.Join(gone, ", "), mend}
	}
	good := fmt.Sprintf("%s: projects in %s, new ones at tier %s", path, strings.Join(u.Roots, ", "), u.DefaultTier)
	if len(gone) > 0 {
		good += "; not there: " + strings.Join(gone, ", ")
	}
	return good, nil
}

// tokens reads no token: that they are there and closed is enough here, and
// the brain says whether it takes them.
func (h *health) tokens(ctx context.Context) (string, *fault) {
	files := append(secretFiles(h.home), config.TokenHashesPath(h.home))
	if h.elsewhere { // the brain's machine has the rest
		files = []string{config.TokenPath(h.home, domain.ClassEdge), config.TokenPath(h.home, domain.ClassAgent)}
	}
	for _, f := range files {
		st, err := os.Stat(f)
		if err != nil && f == config.PGPasswordPath(h.home) {
			if old := (install.Brain{Place: h.place, Home: h.home, Docker: docker, Command: h.command()}).OldVolume(ctx); old != nil {
				what, mend, _ := strings.Cut(old.Error(), ": ")
				return "", &fault{what, mend}
			}
		}
		if err != nil {
			return "", &fault{f + " is missing", h.command() + " token init"}
		}
		if st.Mode().Perm()&0o077 != 0 {
			return "", &fault{"others may read " + f, "chmod 600 " + shellWord(f)}
		}
	}
	return fmt.Sprintf("%d files in %s, only yours to read", len(files), h.home), nil
}

func (h *health) docker(ctx context.Context) (string, *fault) {
	if h.elsewhere {
		return "not needed, the brain is at " + h.brain, nil
	}
	if err := install.DockerReady(ctx, docker); err != nil {
		what, mend, _ := strings.Cut(err.Error(), ": ")
		return "", &fault{what, mend}
	}
	return "running", nil
}

func (h *health) brainUp(ctx context.Context) (string, *fault) {
	version, err := healthVersion(ctx, strings.TrimRight(h.brain, "/")+"/healthz")
	if err != nil {
		if h.elsewhere {
			return "", &fault{h.brain + " does not answer: " + err.Error(), "start the brain on that machine, or correct ULTRON_BRAIN_URL"}
		}
		b := install.Brain{Layout: h.layout, Place: h.place, Home: h.home, Docker: docker}
		state, derr := docker(ctx, "container", "inspect", "--format", "{{.State.Status}}", h.place.Containers+"-brain")
		switch {
		case (derr != nil || state != "running") && portTaken(h.place.Port):
			what, mend, _ := strings.Cut(install.PortError(h.place.Port, "set brain.port in "+config.ConfigPath(h.home)+" and run `"+h.command()+" brain up`").Error(), ": ")
			return "", &fault{what, mend}
		case derr != nil:
			return "", &fault{"it was never started here", h.command() + " brain up   (in the folder you cloned ultron into)"}
		case b.PortsMoved(ctx):
			return "", &fault{"it was started on another port than brain.port, " + h.brain + " does not answer", h.command() + " brain up"}
		case state == "running":
			return "", &fault{"its container runs and " + h.brain + " does not answer", "docker logs --tail 20 " + h.place.Containers + "-brain"}
		}
		return "", &fault{"it is stopped", h.command() + " brain up"}
	}
	tok, err := config.ReadSecret(config.TokenPath(h.home, domain.ClassAgent))
	if err != nil {
		return "", &fault{err.Error(), h.command() + " token init"}
	}
	h.seen, err = (&brainclient.Client{BaseURL: h.brain, Token: tok}).ListProjects(ctx)
	var se *brainclient.StatusError
	if errors.As(err, &se) && se.Status == 401 {
		return "", &fault{"it does not know this home's tokens: it read them before they changed", "docker restart " + h.place.Containers + "-brain"}
	}
	if err != nil {
		return "", &fault{err.Error(), "docker logs --tail 20 " + h.place.Containers + "-brain"}
	}
	return h.brain + " runs " + version, nil
}

func (h *health) search(ctx context.Context) (string, *fault) {
	if h.elsewhere {
		return "not looked at: the embedder is beside the brain, at " + h.brain, nil
	}
	return vectorState(ctx, h.place, h.home, h.command())
}

// harvestStoredNone speaks when the last day's passes found rows and the brain
// kept none: from outside that looks like a day with nothing to remember.
func (h *health) harvestStoredNone(ctx context.Context) string {
	tok, err := config.ReadSecret(agentTokenFile(h.home))
	var bs api.HarvestBatches
	if err == nil {
		bs, err = (&brainclient.Client{BaseURL: h.brain, Token: tok}).HarvestBatches(ctx)
	}
	if err != nil {
		return "what the last day's passes stored is not known: " + scanner.OneLine(err.Error(), 200)
	}
	d, rows, odd := bs.LastDay, 0, false
	for why, n := range d.Dropped {
		rows += n
		// Known already, or past the day's cap: nothing is wrong with either.
		odd = odd || n > 0 && !slices.Contains([]string{domain.ReasonDuplicate, domain.ReasonInDocs, domain.ReasonOverBudget}, why)
	}
	if d.Stored > 0 || !odd {
		return ""
	}
	return fmt.Sprintf("the %d passes of the last day stored none of their %d rows (dropped: %s): `%s harvest try --limit 5` shows what the engine finds; a row it calls a record and the brain drops is a fault to report",
		d.Passes, rows, byReason(d.Dropped), h.command())
}

func byReason(n map[string]int) string {
	var out []string
	for _, k := range slices.Sorted(maps.Keys(n)) {
		out = append(out, fmt.Sprintf("%s %d", scanner.OneLine(k, 32), n[k]))
	}
	return strings.Join(out, ", ")
}

// harvestGaveUp speaks of the turns this Mac never got an answer for: the brain
// has no word of them.
func (h *health) harvestGaveUp() (said string, warn bool) {
	lost, err := harvest.GaveUp(config.HarvestDir(h.home), time.Now())
	if err != nil {
		return "no pass runs: " + err.Error(), true
	}
	n := 0
	for _, k := range lost {
		n += k
	}
	warn = n > lost["pasted"] // a paste stays by design, whole
	switch n {
	case 0:
		return "", false
	case 1:
		return "1 turn of the last day was given up on this Mac (" + byReason(lost) + ") and is not read again: docs/memory.md has the reasons", warn
	}
	return fmt.Sprintf("%d turns of the last day were given up on this Mac (%s) and are not read again: docs/memory.md has the reasons", n, byReason(lost)), warn
}

// harvest looks at the brain's switch. Where this Mac's is on it has to be on
// too, or no memory is stored. And it is the one of the last start: a key that
// was taken out since then has not switched it off.
func (h *health) harvest(ctx context.Context) (string, *fault) {
	c, err := h.u.HarvestConfig()
	if err != nil {
		return "", &fault{err.Error(), "correct it in " + shellWord(config.ConfigPath(h.home))}
	}
	var drift, start, byShell string
	env := os.Getenv("ULTRON_HARVEST")
	if !h.elsewhere { // the key and the container are on the brain's machine
		b := install.Brain{Layout: h.layout, Place: h.place, Home: h.home, Docker: docker, Command: h.command()}
		if drift, start, err = b.HarvestDrift(ctx); err != nil {
			drift = scanner.OneLine(err.Error(), 300)
		} else if drift != "" {
			drift += ": `" + start + "` mends it"
		} else if env == "on" && h.place.Harvest != "on" {
			byShell = "asked for only by ULTRON_HARVEST of this shell: brain.harvest is " + cmp.Or(h.place.Harvest, "not set")
		}
	}
	if !c.Enabled {
		if byShell != "" {
			return "the brain has it on, " + byShell, nil
		}
		h.warning = drift != ""
		return drift, nil
	}
	tok, err := config.ReadSecret(config.TokenPath(h.home, domain.ClassEdge))
	if err != nil {
		return "", &fault{err.Error(), h.command() + " token init"}
	}
	// The switch is looked at before the project: with none, a brain that has
	// it on refuses the question itself.
	_, err = (&brainclient.Client{BaseURL: h.brain, Token: tok}).HarvestState(ctx, "")
	se, ok := errors.AsType[*brainclient.StatusError](err)
	if ok && se.Code == "harvest_off" {
		var steps []string
		if h.place.Harvest != "on" {
			steps = append(steps, "put \"harvest\": \"on\" in the brain block of "+shellWord(config.ConfigPath(h.home)))
		}
		if env != "" && env != "on" { // it comes before the key
			steps = append(steps, "`unset ULTRON_HARVEST` in this shell and its profile")
		}
		mend := strings.Join(append(steps, start), ", then ")
		if h.elsewhere {
			mend = "do this on the brain's machine: put \"harvest\": \"on\" in the brain block of its config.json, then ultron brain up"
		}
		return "", &fault{"config.json has the harvest on, and the brain has it off: it refuses each memory", mend}
	}
	if drift != "" {
		h.warning = true
		return drift, nil
	}
	if err != nil && !(ok && se.Status == http.StatusUnprocessableEntity) {
		h.warning = true
		return "whether the brain takes memories is not known: " + scanner.OneLine(err.Error(), 200), nil
	}
	none := h.harvestStoredNone(ctx)
	lost, warn := h.harvestGaveUp()
	on := "on, here and in the brain"
	if h.warning = none != "" || warn; h.warning {
		on = none
	} else if byShell != "" {
		on += ", there " + byShell
	}
	return strings.Join(slices.DeleteFunc([]string{on, lost}, func(s string) bool { return s == "" }), "; and "), nil
}

// hook reads Claude Code's own settings: no other sign tells a hook that is
// not registered from a day without sessions.
func (h *health) hook(context.Context) (string, *fault) {
	if !claudeThere(h.userHome) {
		return "", &fault{"Claude Code is not on this Mac, there is nothing to record", "install it from https://claude.com/claude-code and start it once"}
	}
	if !config.Exists(h.layout.Bin) {
		return "", &fault{h.layout.Bin + " is not there", "go run ./cmd/ultron install   (in the folder you cloned ultron into)"}
	}
	if why := leftAlone(h.home, h.place); why != "" {
		return "", &fault{why, "give it " + ownNames}
	}
	hooks := hooksOf(h.home, h.userHome, h.layout)
	if why := neverStarted(hooks); why != "" {
		return "", &fault{why, "start Claude Code once, then run the install again: " + h.reinstall()}
	}
	e, err := hooks.Wire() // worked out, not made
	if err != nil {
		return "", &fault{err.Error(), "correct it, then run the install again: " + h.reinstall()}
	}
	mend := h.reinstall()
	if h.layout.BinIsOurs() { // that install leaves them out
		mend = strings.Replace(mend, " install ", " install --all-hooks ", 1)
	}
	switch {
	case len(e.Events) == len(install.HookEvents):
		return "", &fault{"Claude Code does not call ultron", mend}
	case len(e.Events) > 0:
		what := "Claude Code does not call ultron on " + strings.Join(e.Events, ", ")
		if lost := lostWithout(e.Events); len(lost) > 0 {
			return "", &fault{what + ": " + strings.Join(lost, "; "), mend}
		}
		h.warning = true
		return what + ": left out by hand, or new in this version\n                -> to add it: " + mend, nil
	}
	return fmt.Sprintf("Claude Code calls ultron on %d events", len(install.HookEvents)), nil
}

// lostWithout takes an event that the table does not know for a loss.
func lostWithout(events []string) (lost []string) {
	for _, e := range events {
		if loss, known := edge.HookLoss[e]; !known {
			lost = append(lost, "nobody noted what "+e+" is for")
		} else if loss != "" {
			lost = append(lost, loss)
		}
	}
	return lost
}

func (h *health) reinstall() string {
	return h.command() + " install   (in the folder you cloned ultron into)"
}

func claudeThere(userHome string) bool {
	_, err := lookPath("claude")
	return err == nil || config.Exists(filepath.Join(userHome, ".claude"))
}

func (h *health) agent(context.Context) (string, *fault) {
	if runtime.GOOS != "darwin" {
		return "not looked at: only macOS has launchd", nil
	}
	if why := leftAlone(h.home, h.place); why != "" {
		return "not looked at: " + why, nil // the hook's red says it
	}
	return h.service(0, "nothing reaches the brain")
}

// events are the ones of the hook that did not reach the brain. It is silent
// when there is none.
func (h *health) events(context.Context) (string, *fault) {
	var said []string
	mark := config.HookLostPath(h.home)
	if fi, err := os.Stat(mark); err == nil {
		said = append(said, fmt.Sprintf("the hook could not write an event since %s: the board misses it, and maybe later ones. See that the disk has room and that %s is yours to write, then `rm %s`",
			fi.ModTime().Local().Format("2006-01-02 15:04"), config.SpoolDir(h.home), shellWord(mark)))
	}
	refused, err := shipper.ReadRefused(config.SpoolRefusedPath(h.home))
	if err != nil {
		said = append(said, "which day files the brain refuses is not known: "+scanner.OneLine(err.Error(), 200))
	}
	for _, name := range slices.Sorted(maps.Keys(refused)) {
		r := refused[name]
		said = append(said, fmt.Sprintf("the brain refuses a batch of %s since %s (%d %s): the rest of that day waits and is tried each minute, the other days go on",
			name, r.Since.Local().Format("2006-01-02 15:04"), r.Status, scanner.OneLine(r.Code, 40)))
	}
	h.warning = len(said) > 0
	return strings.Join(said, "; "), nil
}

// jobs are the services a home has only with their block of config.json.
func (h *health) jobs(context.Context) (string, *fault) {
	if runtime.GOOS != "darwin" || leftAlone(h.home, h.place) != "" {
		return "", nil
	}
	var good, what, mend []string
	for i, c := range []struct {
		block []byte
		why   string
	}{{h.u.Index, "no document gets into the search"}, {h.u.Backup, "no backup is made"}} {
		if len(c.block) == 0 {
			continue
		}
		ok, bad := h.service(i+1, c.why)
		if bad != nil {
			what = append(what, bad.what)
			mend = append(mend, bad.mend+", or take the `"+jobNames[i+1]+"` block out of config.json")
			continue
		}
		if jobNames[i+1] == "backup" {
			more, bad := h.backups()
			if bad != nil {
				what, mend = append(what, bad.what), append(mend, bad.mend)
				continue
			}
			ok += more
		}
		good = append(good, ok)
	}
	if len(what) > 0 {
		return "", &fault{strings.Join(what, "; "), strings.Join(mend, "; ")}
	}
	return strings.Join(good, ", "), nil
}

// backups is what the job did, once launchd has it.
func (h *health) backups() (string, *fault) {
	if _, _, err := backupConfig(h.home); err != nil {
		return "", &fault{strings.ReplaceAll(err.Error(), "\n", "; "), "correct the `backup` block of " + shellWord(config.ConfigPath(h.home))}
	}
	l, err := lookAtBackup(h.home, h.userHome, time.Now(), backup.Running)
	job := serviceOf(h.userHome, h.place.Slug(), "backup", nil)
	switch {
	case err != nil:
		return "", &fault{err.Error(), h.command() + " backup run"}
	case l.Failed != "":
		return "", &fault{l.fault, "tail -n 20 " + shellWord(job.log) + "   (or run it here: " + h.command() + " backup run)"}
	case l.None:
		return "", &fault{l.fault, h.command() + " backup run"}
	case l.fault != "": // honest on a Monday morning too, when launchd is about to mend it
		h.warning = true
		return ", but " + l.fault + "\n                -> " + h.command() + " backup run", nil
	case len(l.Never) > 0:
		h.waiting = true
		return ", with no good copy yet of " + strings.Join(l.Never, ", ") + ": the next run makes it", nil
	}
	return ", last good copies " + span(time.Since(l.Oldest)) + " ago", nil
}

// service asks what an install would do to the job, and does not do it.
func (h *health) service(i int, so string) (string, *fault) {
	all, err := planServices(h.home, h.userHome, h.layout, h.launchctl, asked{})
	if err != nil {
		return "", &fault{err.Error(), "correct it, then run the install again: " + h.reinstall()}
	}
	switch s := all[i]; {
	case s.unsure != nil:
		return "", &fault{s.unsaid(s.unsure).Error(), "launchctl print " + s.target()}
	case s.off && !config.Exists(s.plist):
		what := " is disabled, so "
		if s.gone {
			what = " has no plist, so "
		}
		return "", &fault{s.label + what + so, h.command() + " install --start " + jobNames[i] + "   (in the folder you cloned ultron into)"}
	case s.off:
		mend := "launchctl bootstrap gui/$(id -u) " + shellWord(s.plist)
		if s.disabled {
			mend = "launchctl enable gui/$(id -u)/" + s.label + " && " + mend
		}
		return "", &fault{s.label + " is not loaded, so " + so, mend}
	case s.homeless:
		return "", &fault{s.label + " does not name this home, so launchd starts it in your login's", h.reinstall()}
	case s.older:
		h.warning = true
		return s.label + " is loaded, of an older install, so a Mac that is on for less than its interval gets no run; to mend that: " + h.reinstall(), nil
	case s.write:
		return "", &fault{s.label + " is not installed, so " + so, h.reinstall()}
	case s.edited:
		return s.label + " is loaded, with changes made by hand", nil
	default:
		return s.label + " is loaded", nil
	}
}

// limitsFresh: past this the file may have lost its writer.
const limitsFresh = 24 * time.Hour

// limits warns and is never red: without the meters all else works.
func (h *health) limits(context.Context) (string, *fault) {
	srcs, bad := h.u.LimitSources(h.home)
	if bad != nil {
		h.warning = true
		return strings.ReplaceAll(bad.Error(), "\n", "; ") + "\n                -> correct it in " + shellWord(config.ConfigPath(h.home)), nil
	}
	if len(srcs) == 0 {
		return "", nil // a choice
	}
	last := ""
	if m := governorMeter(h.home); m != nil {
		age := span(time.Since(m.SampledAt)) + " ago"
		if time.Since(m.SampledAt) < limitsFresh {
			return "the plan limits were read " + age, nil
		}
		last = ", last read " + age
	}
	settings := hooksOf(h.home, h.userHome, h.layout)
	ours := settings.Verb("statusline")
	switch cmd, own := statusLineOf(settings.Path); {
	case own:
		h.waiting = true
		return "none read yet: they come with the first answer in Claude Code, on a plan that has limits", nil
	case cmd != "":
		h.warning = true
		return "the status line of Claude Code does not feed the plan limits" + last +
			"\n                -> put " + ours + " in its place in " + shellWord(settings.Path) + ", or have it pass its stdin on to that", nil
	}
	h.warning = true
	return "no status line feeds the plan limits" + last + ": the board does not show them and the governor does not hold on them" +
		"\n                -> add to " + shellWord(settings.Path) + `: "statusLine": {"type": "command", "command": ` + strconv.Quote(ours) + "}", nil
}

// statusLineOf is the status line command of a Claude Code settings file, and
// whether it is Ultron's.
func statusLineOf(path string) (cmd string, own bool) {
	var claude struct {
		StatusLine struct {
			Command string `json:"command"`
		} `json:"statusLine"`
	}
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &claude)
	}
	cmd = claude.StatusLine.Command
	return cmd, strings.Contains(cmd, "ultron") && strings.Contains(cmd, "statusline")
}

func (h *health) sessions(context.Context) (string, *fault) {
	var last time.Time
	n := 0
	for _, p := range h.seen {
		if !p.LastSeen.IsZero() {
			n++
		}
		if p.LastSeen.After(last) {
			last = p.LastSeen
		}
	}
	if n > 0 {
		return fmt.Sprintf("projects seen: %d, the last event %s", n, last.Local().Format("2006-01-02 15:04")), nil
	}
	lines, _ := filepath.Glob(filepath.Join(config.SpoolDir(h.home), "*.jsonl"))
	if len(lines) > 0 {
		return "", &fault{"the hook wrote events and none reached the brain", "tail -20 ~/Library/Logs/" + h.place.Slug() + "-agent.log"}
	}
	h.waiting = true
	return "none yet: open Claude Code in a folder under " + h.u.Roots[0], nil
}
