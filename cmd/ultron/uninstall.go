package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/install"
)

func uninstallMain(args []string) error {
	ctx, stop := untilStopped()
	defer stop()
	return uninstallCmd(ctx, args, launchctl, os.Stdout)
}

// uninstall is what is here to take away, and what is in the way of it.
type uninstall struct {
	home, userHome string
	place          config.Place
	layout         install.Layout
	brain          install.Brain
	out            io.Writer

	edit   *install.Edit
	jobs   []service
	hints  []string // what goes with the jobs and is the operator's
	logs   []string
	found  install.InDocker
	parts  []string // of the versions folder
	others []string // beside them, not an install's
	left   []error  // what cannot go, known before the question
	unseen error    // why Docker did not say what is there
	engine string   // the Docker whose volume goes
	called bool     // the settings go on calling the command
}

// uninstallCmd takes away what `install` and `brain up` put on this Mac. The
// data stays without --data. It needs no brain, no Docker and no whole
// install: each part that cannot go is named and holds up no other.
func uninstallCmd(ctx context.Context, args []string, launchctl func(...string) error, out io.Writer) error {
	fl := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	yes := fl.Bool("yes", false, "do not ask")
	plan := fl.Bool("plan", false, "show what would go and what would stay, and stop")
	name := fl.String("data", "", "also delete the database, the memories, the config and the tokens; the home's name must follow")
	volumeGone := fl.String("volume-gone", "", "with --data, where Docker does not show the database's volume: your word that it is gone; the volume's name must follow")
	if err := fl.Parse(args); err != nil {
		return err
	}
	if fl.NArg() > 0 {
		return fmt.Errorf("uninstall: unexpected argument %q", fl.Arg(0))
	}
	data := false
	fl.Visit(func(f *flag.Flag) { data = data || f.Name == "data" })
	if *volumeGone != "" && !data {
		return errors.New("--volume-gone goes with --data")
	}
	u := &uninstall{out: out}
	var err error
	if u.home, err = config.Home(); err != nil {
		return err
	}
	if u.userHome, err = os.UserHomeDir(); err != nil {
		return err
	}
	if !config.IsDefaultHome(u.home) && !config.Exists(u.home) {
		fmt.Fprintf(out, "there is no %s, so nothing of an install is known here\n", u.home)
		return nil
	}
	if u.place, err = config.LoadPlace(u.home); err != nil {
		return fmt.Errorf("nothing was touched, its config names what is this home's: %w", err)
	}
	if !config.IsDefaultHome(u.home) && u.place.Project == config.DefaultPlace.Project {
		return fmt.Errorf("nothing was touched: %s is not the default home and has the default one's names, so what they lead to may be that one's", u.home)
	}
	if data && *name != u.place.Project {
		return fmt.Errorf("nothing was touched: --data deletes every run, item and memory of this home for good. To do that, type its name after --data: %s", u.place.Project)
	}
	if _, err := operatorToken(u.home, "uninstall"); err != nil && !errors.Is(err, fs.ErrNotExist) { // a half install has none
		return err
	}
	u.layout = install.DefaultLayout(u.userHome, u.place.Slug())
	if err := u.layout.OwnedBy(u.home); err != nil {
		return fmt.Errorf("nothing was touched: %w", err)
	}
	u.brain = install.Brain{Layout: u.layout, Place: u.place, Home: u.home, Docker: docker, Out: out}
	noDocker, err := u.look(ctx, launchctl)
	if err != nil {
		return err
	}
	if data {
		if err := u.dataSeen(noDocker, *volumeGone); err != nil {
			return fmt.Errorf("nothing was touched: %w", err)
		}
		if u.found.Volume {
			if u.engine, err = u.brain.Engine(ctx); err != nil {
				return fmt.Errorf("nothing was touched: %w", err)
			}
		}
	}
	nothing := u.show(noDocker, data)
	if *plan || nothing {
		return nil
	}
	if !*yes {
		if ok, err := confirm(ctx, out, "take this away?"); !ok {
			return err
		}
	}
	release, err := u.layout.Hold()
	if err != nil {
		return err
	}
	defer release()
	return u.remove(ctx, data)
}

// dataSeen refuses to delete a home whose volume was not seen: the home has
// the only password that opens it. A Docker that is down can be asked later,
// so only one that is not here, or has no such volume, leaves it to the operator's word.
func (u *uninstall) dataSeen(noDocker bool, gone string) error {
	v := u.place.Volume
	switch {
	case u.found.Astray != nil:
		return u.found.Astray
	case u.found.Volume && gone != "":
		return fmt.Errorf("the volume %s is there: leave --volume-gone out to delete it too", v)
	case u.found.Volume || len(u.dataParts()) == 0:
		return nil
	case u.unseen != nil:
		err := fmt.Errorf("%s has the only password that opens the volume %s, and Docker did not show that volume: start Docker, or mend what it says, and run it again: %w", u.home, v, u.unseen)
		if errors.Is(err, install.ErrDockerDown) {
			err = fmt.Errorf("%w\nIf Docker was taken off this Mac and only its command is left: delete the file that `command -v docker` names, then run it again with --volume-gone %s", err, v)
		}
		return err
	case gone == v:
		return nil
	}
	why := "Docker shows no volume of that name: it may be in another Docker context (`docker context ls`)"
	if noDocker {
		why = "there is no docker command here to look for it"
	}
	return fmt.Errorf("%s has the only password that opens the volume %s, and %s. If that database is gone, or never was, say so: add --volume-gone %s", u.home, v, why, v)
}

// dataParts are the names of what Ultron wrote into the home and is there.
func (u *uninstall) dataParts() (names []string) {
	for _, p := range homeParts {
		if _, err := os.Lstat(filepath.Join(u.home, p)); err == nil {
			names = append(names, p)
		}
	}
	return names
}

func (u *uninstall) look(ctx context.Context, launchctl func(...string) error) (noDocker bool, err error) {
	hooks := hooksOf(u.home, u.userHome, u.layout)
	if u.edit, err = hooks.Unwire(); err != nil {
		u.called = true
		u.left = append(u.left, fmt.Errorf("the hooks: %w", err))
	} else {
		for _, c := range u.edit.Edited {
			u.called = true
			u.left = append(u.left, fmt.Errorf("a hook in %s that is not as ultron writes it, take it out by hand: %s", hooks.Path, c))
		}
	}
	names := slices.Clone(jobNames)
	pre := filepath.Join(u.userHome, "Library", "LaunchAgents", "dev."+u.place.Slug()+".")
	dir, _ := os.ReadDir(filepath.Dir(pre))
	for _, e := range dir {
		if n, ok := strings.CutPrefix(e.Name(), filepath.Base(pre)+"lane."); ok && strings.HasSuffix(n, ".plist") {
			names = append(names, "lane."+strings.TrimSuffix(n, ".plist"))
		}
	}
	lanes, _ := laneDirs(u.home) // their logs outlast `lane service remove`
	for p := range lanes {
		if !slices.Contains(names, "lane."+p) {
			names = append(names, "lane."+p)
		}
	}
	slices.Sort(names[3:])
	want := map[string][]byte{} // what an install writes, by label
	if all, err := planServices(u.home, u.userHome, u.layout, launchctl, asked{}); err == nil {
		for _, s := range all {
			want[s.label] = s.want
		}
	}
	for _, n := range names {
		s := serviceOf(u.userHome, u.place.Slug(), n, launchctl)
		project, isLane := strings.CutPrefix(n, "lane.")
		if isLane {
			want[s.label], _ = laneService{home: u.home, userHome: u.userHome, project: project}.filled(u.layout.Bin)
		}
		if on, err := s.loaded(); on || config.Exists(s.plist) {
			u.jobs = append(u.jobs, s)
			if b, err := os.ReadFile(s.plist); err == nil && want[s.label] != nil && !samePlist(b, want[s.label]) && !lacksHome(b, want[s.label]) {
				u.hints = append(u.hints, "somebody changed "+s.plist+": it goes too, with no copy")
			}
			if on && isLane {
				u.hints = append(u.hints, s.label+" runs: a session at work in it is ended, its clone stays")
			}
		} else if err != nil {
			u.left = append(u.left, s.unsaid(err))
		}
		for _, l := range []string{s.log, s.log + ".1"} {
			if config.Exists(l) {
				u.logs = append(u.logs, l)
			}
		}
	}
	if u.parts, u.others, err = u.layout.Installed(); err != nil {
		return false, err
	}
	u.found, err = u.brain.Find(ctx)
	if errors.Is(err, exec.ErrNotFound) {
		return true, nil
	}
	if err != nil {
		if errors.Is(err, install.ErrDockerDown) {
			err = fmt.Errorf("%w. Its containers, networks and images may still be there; once it is up:\n    %s", err, strings.Join(u.brain.ByHand(), "\n    "))
		}
		u.unseen = err
		u.left = append(u.left, err)
	}
	return false, nil
}

// show prints the plan and reports whether there is nothing to take away.
func (u *uninstall) show(noDocker, data bool) (nothing bool) {
	var gone []string
	add := func(what string, list []string) {
		if len(list) > 0 {
			gone = append(gone, what+strings.Join(list, ", "))
		}
	}
	if u.edit != nil && len(u.edit.Events) > 0 {
		gone = append(gone, fmt.Sprintf("hooks       %d entries go out of %s; the file as it is now stays as %s", len(u.edit.Events), u.edit.Path(), filepath.Base(u.edit.Copy)))
	}
	var labels []string
	for _, s := range u.jobs {
		labels = append(labels, s.label)
	}
	add("services    ", labels)
	for _, h := range u.hints {
		gone = append(gone, "            "+h)
	}
	add("logs        ", u.logs)
	add("containers  ", u.found.Containers)
	add("networks    ", u.found.Networks)
	add("images      ", u.found.Images)
	if !u.called {
		if u.layout.BinIsOurs() {
			gone = append(gone, "command     "+u.layout.Bin)
		}
		add("versions    ", u.parts)
	}
	parts := u.dataParts()
	if data && u.found.Volume {
		gone = append(gone, "FOR GOOD    the database (volume "+u.place.Volume+"), with every run, item and memory", "            it is in Docker's "+u.engine)
		if len(u.found.Containers) == 0 {
			gone = append(gone, "            no container uses it here: if yours is in another context (`docker context ls`), this is a copy, and the password of yours goes with it")
		}
	}
	if data && len(parts) > 0 {
		gone = append(gone, "FOR GOOD    in "+u.home+": "+strings.Join(parts, ", "))
	}
	if es, err := os.ReadDir(u.home); data && err == nil && len(es) == 0 {
		gone = append(gone, "folder      "+u.home+", it is empty")
	}
	if len(gone) == 0 {
		fmt.Fprintln(u.out, "nothing of an install is here to take away")
	} else {
		fmt.Fprintln(u.out, "goes away:\n  "+strings.Join(gone, "\n  "))
	}
	var stay []string
	if !data {
		if u.found.Volume {
			stay = append(stay, "the database: volume "+u.place.Volume)
		}
		if u.found.Astray != nil {
			stay = append(stay, "the data: "+strings.ReplaceAll(u.found.Astray.Error(), "\n", "; "))
		}
		if config.Exists(u.home) {
			stay = append(stay, u.home+": config, tokens, passwords")
		}
		if journal := filepath.Join(u.home, "memory"); config.Exists(journal) {
			stay = append(stay, journal+": the memory journal")
		}
		if len(stay) > 0 {
			stay = append(stay, "  to delete these too: "+u.again()+" --data "+u.place.Project)
		}
	}
	if d := u.dumpsOutside(); d != "" {
		stay = append(stay, d)
	}
	for _, p := range u.others {
		stay = append(stay, p+": an install did not make it, and a lane's clones may hold work that has not landed")
	}
	if hand, _ := u.layout.HandCopies(); len(hand) > 0 {
		stay = append(stay, strings.Join(hand, ", ")+": made by hand")
	}
	if config.Exists(u.layout.Bin) && !u.layout.BinIsOurs() {
		stay = append(stay, u.layout.Bin+" is not the link an install makes")
	}
	if copies := u.copies(); len(copies) > 0 {
		stay = append(stay, strings.Join(copies, ", ")+": copies of your settings")
	}
	settings := hooksOf(u.home, u.userHome, u.layout).Path
	if cmd, _ := statusLineOf(settings); !u.called && callsStatusLine(cmd, u.layout.Bin) {
		stay = append(stay, `the "statusLine" entry of `+settings+": delete it by hand, the command it calls goes")
	}
	if noDocker {
		stay = append(stay, "no Docker on this Mac, so nothing was looked for in it")
	} else if len(u.found.Images) > 0 {
		stay = append(stay, "the images of Postgres and of the embedder: other programs may use them",
			"Docker's build cache, of every build on this Mac: `docker builder prune -a` clears it")
	}
	if len(gone) > 0 {
		stay = append(stay, "Go's caches, of every Go project on this Mac: `go clean -cache` clears the builds, `go clean -modcache` the modules and the fetched Go versions")
	}
	if len(stay) > 0 {
		fmt.Fprintln(u.out, "stays:\n  "+strings.Join(stay, "\n  "))
	}
	if len(u.left) > 0 {
		fmt.Fprintln(u.out, "cannot go:")
		for _, err := range u.left {
			fmt.Fprintf(u.out, "  %v\n", err)
		}
		if u.called {
			fmt.Fprintf(u.out, "  %s and its versions: %s\n", u.layout.Bin, stillCalled)
		}
	}
	return len(gone) == 0 && len(u.left) == 0
}

// callsStatusLine reports whether a status line runs this install's command,
// not the one of another home (`ultron-<project>`).
func callsStatusLine(cmd, bin string) bool {
	return regexp.MustCompile(`(?:^|[\s"'/])` + regexp.QuoteMeta(filepath.Base(bin)) + `["']?\s+statusline(?:[\s"';|&)]|$)`).MatchString(cmd)
}

// dumpsOutside names the full copies of the database that are not in the home.
func (u *uninstall) dumpsOutside() string {
	cfg, err := config.LoadUser(u.home)
	if err != nil || len(cfg.Backup) == 0 {
		return ""
	}
	b, _ := cfg.BackupConfig(u.home) // a mistake elsewhere in the block moves no dump
	if b.DumpDir == "" {
		return "the dumps, wherever backup.dump_dir says: that block of config.json cannot be read"
	}
	if !config.Exists(b.DumpDir) {
		return ""
	}
	real, home := b.DumpDir, u.home
	if r, err := filepath.EvalSymlinks(real); err == nil {
		real = r
	}
	if r, err := filepath.EvalSymlinks(home); err == nil {
		home = r
	}
	if rel, err := filepath.Rel(home, real); err == nil && filepath.IsLocal(rel) {
		return ""
	}
	return b.DumpDir + ": the full dumps of the database"
}

const stillCalled = "Claude Code still calls it, and without it every session would run a command that is not there"

// copies are the ones of settings.json that installs and uninstalls made.
func (u *uninstall) copies() (names []string) {
	path := hooksOf(u.home, u.userHome, u.layout).Path
	es, _ := os.ReadDir(filepath.Dir(path))
	for _, e := range es {
		if strings.HasPrefix(e.Name(), filepath.Base(path)+".ultron-") {
			names = append(names, filepath.Join(filepath.Dir(path), e.Name()))
		}
	}
	return names
}

// again is the uninstall for when the command is gone. It is typed in a new
// terminal, where the Go from Homebrew would not fetch this project's version.
func (u *uninstall) again() string {
	c := "GOTOOLCHAIN=auto go run ./cmd/ultron uninstall"
	if !config.IsDefaultHome(u.home) {
		c = "ULTRON_HOME=" + shellWord(u.home) + " " + c
	}
	return c
}

func (u *uninstall) remove(ctx context.Context, data bool) error {
	left := u.left
	stopped := func() error {
		if ctx.Err() == nil {
			return nil
		}
		return fmt.Errorf("stopped: what is not named above as gone is still here. To go on: %s", u.again())
	}
	if err := stopped(); err != nil {
		return err
	}
	fail := func(err error) bool {
		if err != nil {
			left = append(left, err)
		}
		return err != nil
	}
	fail(u.layout.ForgetPlaced())
	if u.edit != nil && len(u.edit.Events) > 0 {
		if err := u.edit.Apply(); fail(err) {
			u.called = true
		} else {
			fmt.Fprintf(u.out, "hooks: %d entries are out\n", len(u.edit.Events))
		}
	}
	for _, s := range u.jobs {
		if err := stopped(); err != nil {
			return err
		}
		if fail(s.end()) {
			continue // launchd still needs its file
		}
		if err := os.Remove(s.plist); err != nil && !errors.Is(err, fs.ErrNotExist) {
			fail(err)
			continue
		}
		fmt.Fprintf(u.out, "service %s is gone\n", s.label)
	}
	for _, l := range u.logs {
		fail(os.Remove(l))
	}
	if err := stopped(); err != nil {
		return err
	}
	fail(u.brain.Remove(ctx, u.found))
	if err := stopped(); err != nil {
		return err
	}
	if u.called {
		if u.layout.BinIsOurs() {
			fail(fmt.Errorf("%s stays: %s", u.layout.Bin, stillCalled))
		}
	} else {
		fail(u.layout.Remove())
	}
	if len(left) > 0 {
		if data { // half of the data is no use: the password in the home opens the volume
			fail(fmt.Errorf("the volume %s and %s: they go when nothing else is left", u.place.Volume, u.home))
		}
		return fmt.Errorf("this is still here:\n  %w\nmend it, then: %s   (in the folder you cloned ultron into)", errors.Join(left...), u.again())
	}
	if data {
		if err := stopped(); err != nil {
			return err
		}
		return u.removeData(ctx)
	}
	fmt.Fprintln(u.out, "done")
	return nil
}

// homeParts are what Ultron writes into its home. ULTRON_HOME may name a
// folder that has other things in it, and those are not Ultron's to delete.
var homeParts = []string{"config.json", oldConfigs, "hook.cache", "tokens", "token-hashes.json", "pg_password", "pg_app_password", "pg_ro_password",
	"spool", "state", "memory", "index", "models", "backup", "backfill", "eval", "gate", "gate.lock", "harvest", "turns", "halt", "hook-lost", "lane.json", "probes.jsonl", "probes.jsonl.lock"}

func (u *uninstall) removeData(ctx context.Context) error {
	if u.found.Volume {
		if err := u.brain.RemoveVolume(ctx, u.engine); err != nil {
			return fmt.Errorf("the volume %s stays, and with it %s, whose password opens it: %w", u.place.Volume, u.home, err)
		}
	}
	for _, p := range homeParts {
		if p == "config.json" {
			continue // last: it has this home's names
		}
		if err := os.RemoveAll(filepath.Join(u.home, p)); err != nil {
			return err
		}
	}
	if err := os.RemoveAll(config.ConfigPath(u.home)); err != nil {
		return err
	}
	fmt.Fprintf(u.out, "the data of %s is gone for good\n", u.place.Project)
	es, err := os.ReadDir(u.home)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range es {
		fmt.Fprintf(u.out, "stays, it is not Ultron's: %s\n", filepath.Join(u.home, e.Name()))
	}
	if len(es) > 0 {
		return nil
	}
	return os.Remove(u.home)
}
