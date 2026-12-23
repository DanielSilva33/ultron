package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/DanielSilva33/ultron/internal/backup"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/install"
)

const installBench = 200 // of each binary

// installMain runs `install`; Ctrl-C and SIGTERM cancel it, and a cancelled
// install leaves current as it was.
func installMain(args []string) error {
	ctx, stop := untilStopped()
	defer stop()
	return installCmd(ctx, args, launchctl, installBench, os.Stdout)
}

// untilStopped ends with a Ctrl-C or a SIGTERM. A closed terminal or pipe
// ends nothing: a swap would be left with no watch.
func untilStopped() (context.Context, context.CancelFunc) {
	signal.Notify(make(chan os.Signal, 1), syscall.SIGHUP, syscall.SIGPIPE)
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

type layoutFlags struct{ root, bin *string }

func addLayoutFlags(fl *flag.FlagSet) layoutFlags {
	return layoutFlags{
		root: fl.String("root", "", "the versions folder (default ~/.local/share/ultron, or ultron-<project> for a home with its own names); another one never restarts the agent daemon"),
		bin:  fl.String("bin", "", "the installed command (default ~/.local/bin/ultron, or ultron-<project>)"),
	}
}

// layout also returns the daemon restart, nil for a layout that is not the
// default one: launchd runs only that.
func (f layoutFlags) layout(launchctl func(...string) error, out io.Writer) (install.Layout, func(context.Context) error, error) {
	if (*f.root == "") != (*f.bin == "") {
		return install.Layout{}, nil, errors.New("--root and --bin go together")
	}
	if *f.root != "" {
		root, err := filepath.Abs(*f.root)
		if err != nil {
			return install.Layout{}, nil, err
		}
		bin, err := filepath.Abs(*f.bin)
		return install.Layout{Root: root, Bin: bin}, nil, err
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return install.Layout{}, nil, err
	}
	home, err := config.Home()
	if err != nil {
		return install.Layout{}, nil, err
	}
	l := install.DefaultLayout(userHome, placeOf(home).Slug())
	return l, func(context.Context) error {
		prev, err := l.Previous()
		return restartAgent(launchctl, home, err == nil && prev == "", out)
	}, nil
}

func installCmd(ctx context.Context, args []string, launchctl func(...string) error, bench int, out io.Writer) error {
	fl := flag.NewFlagSet("install", flag.ContinueOnError)
	from := fl.String("from", ".", "the ultron repository; its main branch is what gets built")
	brain := fl.Bool("brain", false, "the brain container instead of the edge binary: print the steps")
	watch := fl.Duration("watch", 0, "after the swap, let the previous binary check the new one for this long (30m) and go back when it is red")
	yes := fl.Bool("yes", false, "do not ask; with --brain: run the steps")
	plan := fl.Bool("plan", false, "show what would change outside Ultron's own folders, and stop")
	force := fl.Bool("force", false, "write a service again that somebody changed by hand")
	allHooks := fl.Bool("all-hooks", false, "add the hook entries too that the install before this one left out")
	var allow, start multiFlag
	fl.Var(&start, "start", "start this job though you stopped or disabled it: agent, index or backup (repeatable)")
	fl.Var(&allow, "allow-migration", "with --brain: apply this pending migration though it is not marked additive (repeatable)")
	lf := addLayoutFlags(fl)
	if err := fl.Parse(args); err != nil {
		return err
	}
	if fl.NArg() > 0 {
		return fmt.Errorf("install: unexpected argument %q", fl.Arg(0))
	}
	if !*brain && len(allow) > 0 {
		return errors.New("--allow-migration goes with --brain")
	}
	for _, name := range start {
		if !slices.Contains(jobNames, name) {
			return fmt.Errorf("--start takes %s, not %q", strings.Join(jobNames, ", "), name)
		}
	}
	if *brain && (*plan || *force || *allHooks || len(start) > 0) {
		return errors.New("--plan, --force, --all-hooks and --start are not for --brain: it prints its steps by itself, without --yes")
	}
	if *watch < 0 || *brain && *watch > 0 {
		return errors.New("--watch takes a duration such as 30m, and not with --brain")
	}
	home, err := config.Home()
	if err != nil {
		return err
	}
	if _, err := operatorToken(home, "install"); err != nil {
		if !config.Exists(config.ConfigPath(home)) {
			err = fmt.Errorf("%w\nnext: %s init", err, invoked())
		}
		return err
	}
	place, err := config.LoadPlace(home) // a typo must not install under other names
	if err != nil {
		return err
	}
	l, restart, err := lf.layout(launchctl, out)
	if err != nil {
		return err
	}
	if restart != nil {
		if err := l.OwnedBy(home); err != nil {
			return fmt.Errorf("nothing was touched: %w", err)
		}
	}
	if *brain {
		sha, err := install.Brain{Layout: l, Place: place, Home: home, Command: commandOf(l), From: *from, Yes: *yes, Allow: allow, Docker: docker,
			LastBackup: func() (time.Time, error) { return lastDump(home) },
			Healthz:    func(ctx context.Context) (string, error) { return brainVersion(ctx, healthzOf(place)) }, Out: out}.Run(ctx)
		if err == nil && *yes {
			fmt.Fprintf(out, "the brain runs %s\n", sha)
		}
		return err
	}
	w := &wiring{} // a layout of its own wires nothing
	if restart != nil {
		userHome, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		if w, err = planWiring(home, userHome, l, launchctl, asked{force: *force, allHooks: *allHooks, start: start}); err != nil {
			return err
		}
		w.show(out)
	}
	if *plan {
		return nil
	}
	if w.changes() && !*yes {
		if ok, err := confirm(ctx, out, "go on?"); !ok {
			return err
		}
	}
	if restart != nil {
		if err := l.Claim(home); err != nil {
			return fmt.Errorf("nothing was touched: %w", err)
		}
	}
	best, err := l.Fastest()
	if err != nil {
		return err
	}
	in := install.Installer{Layout: l, From: *from, Restart: restart, Out: out,
		Check: install.Checker{Setup: writeFixtureConfig, Bench: bench, Current: l.Bin, Best: best, Command: commandOf(l), Out: out}.Check}
	var since time.Time
	if *watch > 0 {
		in.BeforeSwap = l.CanWatch
		in.Swapped = func() { since = time.Now() }
	}
	sha, err := in.Run(ctx)
	if sha == "" {
		return err
	}
	prev, perr := l.Previous()
	if perr != nil {
		return errors.Join(err, perr)
	}
	if err == nil {
		fmt.Fprintf(out, "installed %s, previous %s\n", sha, or(prev, "none"))
	}
	err = errors.Join(err, w.apply(out))
	if *watch > 0 { // a daemon that did not restart is one more reason
		args := []string{"watch", "--expect", sha, "--for", watch.String(), "--every", watchEvery.String(), "--since", since.Format(time.RFC3339Nano)}
		if restart == nil {
			args = append(args, "--root", l.Root, "--bin", l.Bin)
		}
		err = errors.Join(err, runWatch(ctx, l.Binary(prev), args, out))
	}
	if err == nil && restart != nil {
		verb := "doctor"
		if !l.HasBrain() && brainURL() == place.URL() {
			verb = "brain up"
		}
		fmt.Fprintf(out, "next: %s %s\n", commandOf(l), verb)
	}
	return err
}

// lastDump is when the newest local dump was taken.
func lastDump(home string) (time.Time, error) {
	u, err := config.LoadUser(home)
	if err != nil {
		return time.Time{}, err
	}
	cfg, err := u.BackupConfig(home)
	if err != nil {
		return time.Time{}, err
	}
	dumps, err := backup.LocalDumps(cfg.DumpDir)
	if err != nil {
		return time.Time{}, err
	}
	if len(dumps) == 0 {
		return time.Time{}, fmt.Errorf("no dump in %s", cfg.DumpDir)
	}
	m, err := backup.ReadManifest(backup.ManifestPath(dumps[0]))
	return m.TakenAt, err
}

func versionsMain(args []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	return versionsCmd(ctx, args, os.Stdout)
}

// versionsCmd lists what a rollback can reach, and what was set aside by
// hand. Without docker it still lists the binaries.
func versionsCmd(ctx context.Context, args []string, out io.Writer) error {
	fl := flag.NewFlagSet("versions", flag.ContinueOnError)
	prune := fl.Bool("prune-legacy", false, "remove the ultron.pre-* files and pre-* images made by hand (operator token)")
	lf := addLayoutFlags(fl)
	if err := fl.Parse(args); err != nil {
		return err
	}
	if fl.NArg() > 0 {
		return fmt.Errorf("versions: unexpected argument %q", fl.Arg(0))
	}
	l, _, err := lf.layout(nil, out)
	if err != nil {
		return err
	}
	home, err := config.Home()
	if err != nil {
		return err
	}
	b := install.Brain{Layout: l, Place: placeOf(home), Home: home, Docker: docker, Out: out}
	if *prune {
		if _, err := operatorToken(home, "versions --prune-legacy"); err != nil {
			return err
		}
		if err := namesOwned(home); err != nil { // the images have the home's names, whatever --root says
			return fmt.Errorf("nothing was touched: %w", err)
		}
		files, ferr := l.PruneHandCopies()
		images, ierr := b.PruneHandImages(ctx)
		for _, g := range append(files, images...) {
			fmt.Fprintf(out, "removed %s\n", g)
		}
		return errors.Join(ferr, ierr)
	}
	vs, err := l.List()
	if err != nil {
		return err
	}
	for _, v := range vs {
		fmt.Fprintf(out, "binary  %-40s  %s%s\n", v.ID, v.Built.Format(time.RFC3339), marks(v.Current, "current", v.Previous, "previous", v.Red != "", "red"))
	}
	files, err := l.HandCopies()
	if err != nil {
		return err
	}
	for _, f := range files {
		fmt.Fprintf(out, "binary  %s  by hand\n", f)
	}
	images, err := b.Images(ctx)
	if err != nil {
		return fmt.Errorf("brain images: %w", err)
	}
	for _, i := range images {
		fmt.Fprintf(out, "image   %-40s  %s%s\n", i.Tag, i.Created.UTC().Format(time.RFC3339),
			marks(i.Running, "running", i.Previous, "previous", i.ByHand(), "by hand"))
	}
	return nil
}

// namesOwned refuses a home whose names another one installed under.
func namesOwned(home string) error {
	place, err := config.LoadPlace(home)
	if err != nil {
		return err
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	return install.DefaultLayout(userHome, place.Slug()).OwnedBy(home)
}

// marks takes (set, name) pairs.
func marks(pairs ...any) string {
	var s strings.Builder
	for i := 0; i < len(pairs); i += 2 {
		if pairs[i].(bool) {
			s.WriteString("  " + pairs[i+1].(string))
		}
	}
	return s.String()
}

// docker is a variable so that no test reaches the real one.
var docker = install.Docker

// brainHealthz stands in for the port of the home's place, so that no test
// asks the real brain.
var brainHealthz string

// healthzOf ignores ULTRON_BRAIN_URL: it asks what the install started.
func healthzOf(p config.Place) string { return or(brainHealthz, p.URL()+"/healthz") }

// brainVersion is the version /healthz names. It tries for ten seconds: one
// lost answer must not make a good brain look sick.
func brainVersion(ctx context.Context, url string) (v string, err error) {
	for range 5 {
		if v, err = healthVersion(ctx, url); err == nil {
			return v, nil
		}
		select {
		case <-ctx.Done():
			return "", err
		case <-time.After(2 * time.Second):
		}
	}
	return "", err
}

func healthVersion(ctx context.Context, url string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var body struct {
		Version string `json:"version"`
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("healthz: %s", resp.Status)
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&body)
	return body.Version, err
}

// rollbackCmd asks for no token: it is the way out when anything else, the
// home included, is broken.
func rollbackCmd(args []string, launchctl func(...string) error, out io.Writer) error {
	fl := flag.NewFlagSet("rollback", flag.ContinueOnError)
	toRed := fl.Bool("to-red", false, "go back to the previous version though a watch found it red")
	lf := addLayoutFlags(fl)
	if err := fl.Parse(args); err != nil {
		return err
	}
	if fl.NArg() > 0 {
		return fmt.Errorf("rollback: unexpected argument %q", fl.Arg(0))
	}
	l, restart, err := lf.layout(launchctl, out)
	if err != nil {
		return err
	}
	from, to, err := l.Rollback(context.Background(), install.Back{ToRed: *toRed})
	if errors.Is(err, install.ErrRed) {
		return fmt.Errorf("%w\nnothing moved: `%s rollback --to-red` goes back to it anyway", err, commandOf(l))
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "current is %s again; previous is now %s, so a second rollback returns to it\n", to, from)
	if restart == nil {
		return nil
	}
	if err := restart(context.Background()); err != nil {
		return fmt.Errorf("rolled back, but the agent daemon still runs %s: %w", from, err)
	}
	return nil
}

func agentLabel(home string) string { return "dev." + placeOf(home).Slug() + ".agent" }
func agentServiceTarget(home string) string {
	return "gui/" + strconv.Itoa(os.Getuid()) + "/" + agentLabel(home)
}

// restartAgent makes launchd start the new binary. A service that is not
// loaded is not an error: this host may not run the agent. A first install
// says nothing of it, the agent comes later.
func restartAgent(launchctl func(...string) error, home string, first bool, out io.Writer) error {
	label, service := agentLabel(home), agentServiceTarget(home)
	err := launchctl("kickstart", "-k", service)
	if notLoaded(err) {
		if !first {
			fmt.Fprintf(out, "%s is not loaded, nothing to restart\n", label)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("launchctl kickstart -k %s: %w", service, err)
	}
	fmt.Fprintf(out, "restarted %s\n", label)
	return nil
}

func launchctl(args ...string) error {
	cmd := exec.Command("/bin/launchctl", args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // a Ctrl-C must not cut the restart after a rollback
	return cmd.Run()
}
