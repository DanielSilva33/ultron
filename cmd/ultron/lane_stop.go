package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge/governor"
	"github.com/DanielSilva33/ultron/internal/edge/lane"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// laneFiles are the verbs that need no brain: stop, resume and status read
// and write the project's folder alone. launchctl and wait are for a stop
// whose file cannot be written.
func laneFiles(home string, args []string, now time.Time, launchctl func(...string) error, wait func(time.Duration), out io.Writer) error {
	verb := args[0]
	fl := flag.NewFlagSet("lane "+verb, flag.ContinueOnError)
	reason := ""
	if verb == "stop" {
		fl.StringVar(&reason, "reason", "", "why, one line")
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
	if len(slugs) > 1 || len(slugs) == 0 && verb != "status" {
		return errors.New(laneUsage)
	}
	if verb == "resume" {
		if _, err := operatorToken(home, "lane resume"); err != nil {
			return err
		}
	}
	if verb == "stop" { // whatever lane.json says
		if err := laneStop(home, slugs[0], or(reason, "by hand"), launchctl, wait, out); err != nil {
			return fmt.Errorf("lane stop: %w", err)
		}
		return nil
	}
	l, err := config.LoadLane(config.LanePath(home))
	if err != nil {
		return fmt.Errorf("lane %s: %w", verb, err)
	}
	if len(slugs) == 0 {
		slugs = l.Slugs()
		for _, p := range l.Refused() {
			fmt.Fprintln(out, l.Takes(p))
		}
	}
	for _, p := range slugs {
		if err := l.Takes(p); err != nil {
			return fmt.Errorf("lane %s: %w", verb, err)
		}
		dir := filepath.Join(l.Root, p)
		switch verb {
		case "resume":
			was, err := lane.Resume(dir, now)
			switch {
			case err != nil:
				return fmt.Errorf("lane resume: %w", err)
			case was == "":
				fmt.Fprintf(out, "%s was not stopped\n", p)
			default:
				fmt.Fprintf(out, "%s may go on (it was stopped: %s)\n", p, was)
			}
		case "status":
			lines, err := lane.Status(p, dir, now)
			if err != nil {
				return fmt.Errorf("lane status: %w", err)
			}
			if governor.ReadHalt(home) != nil {
				lines[0] += " · halted"
			}
			if address, err := l.Publish(p); err != nil {
				lines = slices.Insert(lines, 1, "  publish: nothing works until this is mended: "+err.Error())
			} else if address != "" {
				live, liveErr := l.Live(p)
				line, err := lane.PublishStatus(p, dir, live != nil || liveErr != nil)
				if err != nil {
					return fmt.Errorf("lane status: %w", err)
				}
				more := []string{line}
				if never, err := config.NeverPublish(home); err == nil {
					more = append(more, "  never published to: "+strings.Join(never, ", ")+" (config.json)")
				}
				if liveErr != nil {
					more = append(more, "  live: nothing is published by itself until this is mended: "+liveErr.Error())
				} else if live != nil {
					if line, err = lane.LiveStatus(dir, p); err != nil {
						return fmt.Errorf("lane status: %w", err)
					}
					more = append(more, line)
				}
				lines = slices.Insert(lines, 1, more...)
			}
			fmt.Fprintln(out, strings.Join(lines, "\n"))
		}
	}
	if verb == "status" {
		laneFull(home, now, out)
	}
	return nil
}

// laneStop writes the stop file in every folder the project's executor may
// run from. Where that fails, as on a full disk, it ends the executor.
func laneStop(home, project, reason string, launchctl func(...string) error, wait func(time.Duration), out io.Writer) error {
	all, bad := laneDirs(home)
	dirs := all[project]
	if len(dirs) == 0 {
		return errors.Join(fmt.Errorf("%q is not a project of lane.json, and no executor of it ever ran here", project), bad)
	}
	var errs []error
	for _, dir := range dirs {
		if err := lane.WriteStop(dir, reason); err != nil {
			if why, rerr := lane.Stopped(dir); why == "" || rerr != nil {
				errs = append(errs, err)
			} // else the file is there: only its words are cut
		}
	}
	if len(errs) == 0 {
		fmt.Fprintf(out, "%s is stopped: its executor ends what runs within seconds and starts nothing. `ultron lane resume %s` (operator token) lifts it; `ultron halt --hard` does not wait for the executor\n", project, project)
		return nil
	}
	kill := func() error {
		var errs []error
		for _, dir := range dirs {
			killed, err := lane.Kill(context.Background(), dir, laneKillGrace)
			if errs = append(errs, err); len(killed) > 0 {
				fmt.Fprintf(out, "%s: ended %s\n", project, strings.Join(killed, ", "))
			}
		}
		return errors.Join(errs...)
	}
	kerr := kill() // first: launchd may take a minute to say that the service is off
	held := "nothing keeps it from a new start"
	userHome, err := os.UserHomeDir()
	if err != nil {
		errs = append(errs, err)
	} else if s := (laneService{home: home, userHome: userHome, project: project, dir: dirs[0], launchctl: launchctl, wait: wait, now: time.Now, out: out}); s.mayRun() || config.Exists(s.plist()) {
		off, err := s.off()
		if errs = append(errs, err); off {
			held = "its service is off until ultron lane service start " + project
		}
		kerr = kill() // the one launchd started meanwhile
	}
	errs = append(errs, kerr)
	return fmt.Errorf("the stop could not be written, so what ran was ended instead; %s: %w", held, errors.Join(errs...))
}

// lanesStopped names each project whose lane is stopped, and why.
func lanesStopped(home string, out io.Writer) error {
	l, err := config.LoadLane(config.LanePath(home))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	for _, p := range l.Slugs() {
		if why, _ := lane.Stopped(filepath.Join(l.Root, p)); why != "" {
			fmt.Fprintf(out, "lane %s: stopped (warning): %s; ultron lane resume %s\n", p, why, p)
		}
	}
	return err
}

// laneKillGrace is what a session gets to end by itself: `halt --hard` is
// over within five seconds.
const laneKillGrace = 2500 * time.Millisecond

// haltLanes kills what the lane runs, in every project at once, those that
// lane.json does not name any more too.
func haltLanes(ctx context.Context, home string, out io.Writer) error {
	dirs, err := laneDirs(home)
	if len(dirs) == 0 {
		if err == nil || errors.Is(err, fs.ErrNotExist) {
			fmt.Fprintln(out, "no project in lane.json: the lane runs nothing here")
			return nil
		}
		return fmt.Errorf("the lane's sessions could not be looked for: %w", err)
	}
	if err != nil {
		fmt.Fprintf(out, "lane.json does not load, so what runs is looked for where the executors started: %v\n", err)
	}
	type place struct{ project, dir string }
	var all []place
	for _, p := range slices.Sorted(maps.Keys(dirs)) {
		for _, dir := range dirs[p] {
			all = append(all, place{p, dir})
		}
	}
	killed, errs := make([][]string, len(all)), make([]error, len(all))
	var wg sync.WaitGroup
	for i, at := range all {
		wg.Go(func() { killed[i], errs[i] = lane.Kill(ctx, at.dir, laneKillGrace) })
	}
	wg.Wait()
	for i, at := range all {
		if len(killed[i]) == 0 {
			fmt.Fprintf(out, "lane %s: nothing was running\n", at.project)
		} else {
			fmt.Fprintf(out, "lane %s: killed %s\n", at.project, strings.Join(killed[i], ", "))
		}
		if errs[i] != nil {
			errs[i] = fmt.Errorf("lane %s: %w", at.project, errs[i])
		}
	}
	return errors.Join(errs...)
}
