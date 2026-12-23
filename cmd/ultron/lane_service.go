package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/deploy/launchd"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/lane"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/install"
)

const laneServiceUsage = "usage: ultron lane service install|start|stop|restart [--now]|remove|status PROJECT"

// laneService is one project's loop as a launchd agent of this user.
type laneService struct {
	home, userHome, project string
	dir                     string // the project's folder under the lane's root
	launchctl               func(...string) error
	wait                    func(time.Duration)
	now                     func() time.Time
	out                     io.Writer
}

// serviceEnds is over the plist's ExitTimeOut.
const serviceEnds = 60 * time.Second

func (s laneService) slug() string   { return placeOf(s.home).Slug() }
func (s laneService) label() string  { return "dev." + s.slug() + ".lane." + s.project }
func (s laneService) domain() string { return "gui/" + strconv.Itoa(os.Getuid()) }
func (s laneService) target() string { return s.domain() + "/" + s.label() }
func (s laneService) plist() string {
	return filepath.Join(s.userHome, "Library", "LaunchAgents", s.label()+".plist")
}

// loaded has an error where launchctl does not say it: the job may run then.
func (s laneService) loaded() (bool, error) {
	on, err := isLoaded(s.launchctl, s.target())
	if err != nil {
		err = unsaid(s.label(), err)
	}
	return on, err
}

func (s laneService) mayRun() bool {
	on, err := s.loaded()
	return on || err != nil
}

func (s laneService) log() string {
	return filepath.Join(s.userHome, "Library", "Logs", s.slug()+"-lane-"+s.project+".log")
}

// serviceOff marks a service the operator stopped, for the edge agent; launchd keeps
// its own mark, which outlives a reboot.
func serviceOff(dir string) string { return filepath.Join(dir, "service.off") }

func (s laneService) filled(bin string) ([]byte, error) {
	text := launchd.Lane
	if !config.IsDefaultHome(s.home) {
		text = launchd.WithHome(text)
	}
	text = inUserHome(text, s.userHome)
	return launchd.Fill(text, map[string]string{"__LABEL__": s.label(), "__ULTRON_BIN__": bin, "__PROJECT__": s.project, "__LOG__": s.log(), "__ULTRON_HOME__": s.home, "__HOME__": s.userHome})
}

// laneServiceCmd needs the operator's token where an agent could start what he stopped.
func laneServiceCmd(home string, args []string, launchctl func(...string) error, wait func(time.Duration), out io.Writer) error {
	if len(args) == 0 || !slices.Contains([]string{"install", "start", "stop", "restart", "remove", "status"}, args[0]) {
		return errors.New(laneServiceUsage)
	}
	verb, now := args[0], false
	fl := flag.NewFlagSet("lane service "+verb, flag.ContinueOnError)
	if verb == "restart" {
		fl.BoolVar(&now, "now", false, "do not wait for the end of the step that runs")
	}
	var slugs []string
	for rest := args[1:]; ; {
		if err := fl.Parse(rest); err != nil {
			return err
		}
		if fl.NArg() == 0 {
			break
		}
		slugs, rest = append(slugs, fl.Arg(0)), fl.Args()[1:]
	}
	if len(slugs) != 1 {
		return errors.New(laneServiceUsage)
	}
	if verb == "install" || verb == "start" {
		if _, err := operatorToken(home, "lane service "+verb); err != nil {
			return err
		}
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	if verb != "status" {
		l := install.DefaultLayout(userHome, placeOf(home).Slug())
		ends := (verb == "stop" || verb == "remove") && l.OwnerGone() // nobody else is left to end it
		if err := l.OwnedBy(home); err != nil && !ends {
			return fmt.Errorf("lane service %s: %w", verb, err)
		}
	}
	s := laneService{home: home, userHome: userHome, project: slugs[0], launchctl: launchctl, wait: wait, now: time.Now, out: out}
	if verb == "stop" || verb == "remove" || verb == "status" { // whatever lane.json says
		if !domain.IsItemProject(s.project) {
			return fmt.Errorf("lane service: %q is not a project slug", s.project)
		}
		if dirs, _ := laneDirs(home); len(dirs[s.project]) > 0 {
			s.dir = dirs[s.project][0]
		}
	} else {
		l, err := config.LoadLane(config.LanePath(home))
		if err != nil {
			return fmt.Errorf("lane service: %w", err)
		}
		if err := l.Takes(s.project); err != nil {
			return fmt.Errorf("lane service: %w", err)
		}
		s.dir = filepath.Join(l.Root, s.project)
	}
	do := map[string]func() error{"install": s.install, "start": s.start, "stop": s.stop, "remove": s.remove, "status": s.status,
		"restart": func() error { return s.restart(now) }}
	if err := do[verb](); err != nil {
		return fmt.Errorf("lane service %s: %w", verb, err)
	}
	return nil
}

func (s laneService) install() error {
	// launchd gives the loop none of this shell's environment.
	if os.Getenv("ULTRON_BRAIN_URL") != "" {
		return errors.New("the service asks the brain of its home's config.json: unset ULTRON_BRAIN_URL")
	}
	place, err := config.LoadPlace(s.home)
	if err != nil {
		return err
	}
	if !config.IsDefaultHome(s.home) && place.Project == config.DefaultPlace.Project {
		return errors.New("a home that is not the default one needs a project of its own in config.json's brain block, or its service would take the first one's label")
	}
	if err := s.byHand(); err != nil { // before the plist: a login would load it
		return err
	}
	bin := install.DefaultLayout(s.userHome, s.slug()).Bin
	if fi, err := os.Stat(bin); err != nil || fi.Mode()&0o111 == 0 {
		return fmt.Errorf("%s is not there to run: ultron install first", bin)
	}
	want, err := s.filled(bin)
	if err != nil {
		return err
	}
	if was, err := os.ReadFile(s.plist()); err != nil || !bytes.Equal(was, want) {
		on, err := s.loaded()
		if err != nil {
			return err
		}
		if on {
			return fmt.Errorf("another version of it is loaded: ultron lane service stop %s, then install again", s.project)
		}
		if err := s.write(want); err != nil {
			return err
		}
	}
	return s.start()
}

// byHand refuses beside an executor of the operator's: the two would fight for the lock,
// once a minute.
func (s laneService) byHand() error {
	on, err := s.loaded()
	if err != nil {
		return err
	}
	alive, err := lane.Living(s.dir)
	if err == nil && alive && !on {
		err = errors.New("an executor started by hand runs: end it in its terminal first (Ctrl-C)")
	}
	return err
}

func (s laneService) write(b []byte) error {
	for _, d := range []string{filepath.Dir(s.plist()), filepath.Dir(s.log())} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	tmp := s.plist() + ".new"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.plist())
}

func (s laneService) start() error {
	if !config.Exists(s.plist()) {
		return fmt.Errorf("it is not installed: ultron lane service install %s", s.project)
	}
	if err := s.byHand(); err != nil {
		return err
	}
	loaded, err := s.loaded()
	if err != nil {
		return err
	}
	if err := os.Remove(serviceOff(s.dir)); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := s.ctl("enable", s.target()); err != nil {
		return err
	}
	if loaded {
		err = s.ctl("kickstart", s.target()) // one that runs is left alone
	} else {
		err = s.ctl("bootstrap", s.domain(), s.plist())
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(s.out, "%s runs as %s, now and after a login; its log is %s\n", s.project, s.label(), s.log())
	if why, _ := lane.Stopped(s.dir); why != "" {
		fmt.Fprintf(s.out, "its lane is stopped, so it starts nothing: %s. ultron lane resume %s\n", why, s.project)
	}
	return nil
}

func (s laneService) stop() error {
	_, err := s.off()
	return err
}

// off ends the job and keeps it off. No step waits for another to work: a
// full disk takes no mark, and the job must end all the same. gone says that
// launchd has it no more, whatever err says of the marks.
func (s laneService) off() (gone bool, err error) {
	loaded := s.mayRun()
	if !loaded && !config.Exists(s.plist()) {
		return false, errors.New("it is not installed")
	}
	// Both marks come first: whatever fails after them, no login starts it.
	var errs []error
	if err := s.markOff(); err != nil {
		errs = append(errs, fmt.Errorf("that you stopped it could not be noted, so `ultron doctor --lanes` may call it down: %w", err))
	}
	if err := s.ctl("disable", s.target()); err != nil {
		errs = append(errs, fmt.Errorf("the next login may start it again: %w", err))
	}
	if loaded {
		berr := s.ctl("bootout", s.target()) // it fails too while the job takes its time to end
		for left := serviceEnds; ; left -= time.Second {
			on, lerr := s.loaded()
			if !on && lerr == nil {
				break
			}
			if left <= 0 {
				why := fmt.Errorf("it still ends after %s: ultron halt --hard kills it", serviceEnds)
				if lerr != nil {
					why = fmt.Errorf("after %s %w. If it does, ultron halt --hard kills it", serviceEnds, lerr)
				}
				return false, errors.Join(append(errs, berr, why)...)
			}
			s.wait(time.Second)
		}
	}
	if len(errs) > 0 {
		fmt.Fprintf(s.out, "%s runs no more\n", s.label())
		return true, errors.Join(errs...)
	}
	fmt.Fprintf(s.out, "%s is stopped, after a reboot too, until ultron lane service start %s\n", s.project, s.project)
	return true, nil
}

func (s laneService) markOff() error {
	if s.dir == "" {
		return errors.New("no folder of it is known")
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(serviceOff(s.dir), []byte(s.now().UTC().Format(time.RFC3339)+"\n"), 0o600)
}

func (s laneService) restart(now bool) error {
	on, err := s.loaded()
	switch {
	case config.Exists(serviceOff(s.dir)):
		return fmt.Errorf("you stopped it: ultron lane service start %s", s.project)
	case err != nil:
		return err
	case !on:
		return fmt.Errorf("it is not loaded: ultron lane service start %s", s.project)
	}
	alive, err := lane.Living(s.dir)
	switch {
	case err != nil:
		return err
	case now:
		err = s.ctl("kickstart", "-k", s.target())
	case !alive:
		err = s.ctl("kickstart", s.target())
	default:
		if err := os.WriteFile(restartFile(s.dir), []byte(s.now().UTC().Format(time.RFC3339Nano)+"\n"), 0o600); err != nil {
			return err
		}
		fmt.Fprintf(s.out, "%s starts again as soon as the step that runs is over\n", s.project)
		return nil
	}
	if err == nil {
		fmt.Fprintf(s.out, "%s starts again\n", s.project)
	}
	return err
}

func (s laneService) remove() error {
	gone, err := s.off()
	if !gone {
		return err
	}
	if rerr := os.Remove(s.plist()); rerr != nil && !os.IsNotExist(rerr) {
		return errors.Join(err, rerr)
	}
	fmt.Fprintf(s.out, "%s is removed; its log and its journal stay\n", s.plist())
	return err
}

func (s laneService) status() error {
	state := "not installed: ultron lane service install " + s.project
	on, err := s.loaded()
	switch installed := config.Exists(s.plist()); {
	case err != nil:
		state = err.Error()
	case on:
		state = "loaded"
	case installed && config.Exists(serviceOff(s.dir)):
		state = "stopped by you: ultron lane service start " + s.project
	case installed:
		state = "installed, not loaded: ultron lane service start " + s.project
	}
	fmt.Fprintf(s.out, "service %s · %s\n  log %s\n", s.label(), state, s.log())
	return laneFiles(s.home, []string{"status", s.project}, s.now(), s.launchctl, s.wait, s.out)
}

func (s laneService) ctl(args ...string) error {
	if err := s.launchctl(args...); err != nil {
		return fmt.Errorf("launchctl %s: %w", strings.Join(args, " "), err)
	}
	return nil
}
