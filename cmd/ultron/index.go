package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/discover"
	"github.com/DanielSilva33/ultron/internal/edge/docindex"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// indexCmd sends every allowlisted markdown file to the doc index. The
// brain dedups by content hash, so a second run writes no row.
func indexCmd(args []string) error {
	began := time.Now()
	home, err := config.Home()
	if err != nil {
		return err
	}
	fl := flag.NewFlagSet("index", flag.ContinueOnError)
	brain := brainFlag(fl)
	tokenFile := fl.String("token-file", config.TokenPath(home, domain.ClassEdge), "edge token file")
	dry := fl.Bool("dry-run", false, "print one line per root (counts and refused paths) and write nothing")
	disc := fl.Bool("discover", false, "with --dry-run, also list the discovered roots that config.json's index.discover.enable does not name yet")
	accept := fl.String("accept-deletes", "", "let this run delete most of one root's docs: its files were removed on purpose (a root whose walk fails still deletes nothing)")
	purge := fl.String("purge", "", "empty the index of one root that is no longer enabled, or that index.deny excludes, and index nothing else in this run")
	var only multiFlag
	fl.Var(&only, "root", "index only this root name (repeatable; default: every root)")
	if err := fl.Parse(args); err != nil {
		return err
	}
	if err := brainclient.CheckURL(*brain); err != nil {
		return fmt.Errorf("ULTRON_BRAIN_URL: %w", err)
	}
	if *purge != "" && (*dry || len(only) > 0 || *accept != "") {
		return fmt.Errorf("--purge runs alone: it takes no --dry-run, --root or --accept-deletes")
	}
	if !*dry {
		// One run at a time: a scheduled run that finds another one exits.
		// Before the config is read, or a run that waited would write the
		// roots of an older config back.
		unlock, err := lockIndex(home)
		if err != nil {
			return err
		}
		defer unlock()
	}
	u, err := userConfig(home)
	if err != nil {
		return err
	}
	x, err := u.IndexConfig()
	if err != nil {
		return err
	}
	var d config.Discover
	if x.Discover != nil {
		d = *x.Discover
	} else if *disc {
		return fmt.Errorf("--discover: config.json has no index.discover block (see deploy/config.example.json)")
	}
	sr := make([]docindex.SyncRoot, len(x.Roots))
	for i, r := range x.Roots {
		sr[i] = docindex.SyncRoot{IndexRoot: r}
	}
	// Enabled discovered roots are part of every run, so a run without
	// --discover never takes them off the brain's list.
	var got discover.Found
	if *disc || len(d.Enable) > 0 {
		known, kerr := config.LoadIndexRoots(config.IndexRootsPath(home))
		if got, err = discover.Roots(discover.Input{Conf: d, Deny: x.Deny, Configured: x.Roots, Roots: u.Roots, Policy: u.Policy(), All: *disc && *dry, Known: known.Roots}); err != nil {
			if *dry || !errors.Is(err, discover.ErrUnreadable) {
				return err
			}
			if kerr != nil {
				return errors.Join(err, fmt.Errorf("index: the last roots cannot be read, so no deny or disabled root took effect: %w", kerr))
			}
			err = errors.Join(err, revokeRoots(home, known.Roots, got.Standing))
			if *purge != "" {
				err = errors.Join(err, purgeUnseen(*brain, *tokenFile, *purge, x, got))
			}
			return err
		}
		if len(got.Missing) > 0 && kerr != nil { // or the run would drop their entries
			return fmt.Errorf("index: enabled roots not found (%s), and their last entries cannot be read: %w", strings.Join(got.Missing, ", "), kerr)
		}
	}
	// Listed for the brain and not indexed: their docs stay as they are.
	x.Roots = append(x.Roots, got.Kept...)
	for _, r := range got.Roots {
		if !r.Off {
			x.Roots = append(x.Roots, r.IndexRoot)
		}
		sr = append(sr, r)
	}
	for _, slug := range docindex.NameStateNotes(sr, x.State) {
		fmt.Println(docindex.Printable("", "state note: project="+slug+": "+stateNoteLost))
	}
	deny := docindex.DenyList(x.Deny)
	if *dry && *disc {
		// Before the token and the brain, so discovery is checked offline.
		for _, r := range got.Roots {
			on, files := "yes", "unreadable"
			if r.Off {
				on = "no"
			}
			if ds, err := docindex.Walk(r, deny); err == nil {
				files = strconv.Itoa(len(ds))
			}
			fmt.Println(docindex.Printable(r.Name, fmt.Sprintf("found: root=%s scope=%s class=%s files=%s covered=%d enabled=%s", r.Name, r.Scope, r.Class, files, r.Covered, on)))
		}
		for _, n := range got.Notes {
			fmt.Println(docindex.Printable("", n))
		}
	}
	if *dry {
		for _, n := range got.Strays {
			fmt.Println(docindex.Printable("", n))
		}
	}
	for _, n := range got.Unread {
		fmt.Println(docindex.Printable("", n))
	}
	if n := len(got.Unread); n > 0 {
		fmt.Printf("excluded: notes=%d\n", n)
	}
	for _, n := range got.Dropped {
		fmt.Println(docindex.Printable("", n))
	}
	for _, n := range got.Missing {
		state := "it was never indexed"
		if slices.ContainsFunc(got.Kept, func(r config.IndexRoot) bool { return strings.EqualFold(r.Name, n) }) {
			state = "its docs stay as they are"
		}
		fmt.Println(docindex.Printable("", fmt.Sprintf("not found: root=%s is enabled and has no folder or files (%s); check the name, or take it out of index.discover.enable", n, state)))
	}
	if *purge != "" {
		if slices.ContainsFunc(got.Missing, func(n string) bool { return strings.EqualFold(n, *purge) }) {
			return fmt.Errorf("--purge: root %q is still enabled and was not found; take it out of index.discover.enable first", *purge)
		}
		// A listed root that index.deny excludes leaves the brain's list for the
		// purge; the next run lists it again, without a file.
		if i := slices.IndexFunc(x.Roots, func(r config.IndexRoot) bool { return r.Name == *purge }); i >= 0 {
			if !docindex.Denied(x.Roots[i].Root, deny) {
				return fmt.Errorf("--purge: root %q is still enabled; take it out of index.roots or index.discover.enable first", *purge)
			}
			x.Roots = slices.Delete(slices.Clone(x.Roots), i, i+1)
		}
	}
	if !*dry {
		// The brain follows this file; no restart.
		if _, err := config.WriteIndexRoots(config.IndexRootsPath(home), x); err != nil {
			return fmt.Errorf("index roots: %w", err)
		}
	}
	if len(only) > 0 {
		sr = slices.DeleteFunc(sr, func(r docindex.SyncRoot) bool { return !slices.Contains(only, r.Name) })
		if len(sr) != len(only) {
			return fmt.Errorf("--root: want names from config.json's index block or from a --discover dry run")
		}
	}
	if *accept != "" {
		i := slices.IndexFunc(sr, func(r docindex.SyncRoot) bool { return r.Name == *accept })
		if i < 0 {
			return fmt.Errorf("--accept-deletes: %q is not a root of this run", *accept)
		}
		sr[i].AcceptDeletes = true
	}
	// A root that lost its name fails the run, whatever comes next: the
	// name now holds another folder's files. A real run sees enabled roots
	// only. An enabled root that is not there fails it too.
	var lost error
	if n := len(got.Dropped); n > 0 {
		lost = fmt.Errorf("index: %d discovered roots dropped, their names are taken", n)
	}
	if n := len(got.Missing); n > 0 {
		lost = errors.Join(lost, fmt.Errorf("index: %d enabled roots not found", n))
	}
	if *purge != "" {
		return errors.Join(purgeRoot(*brain, *tokenFile, *purge), lost)
	}
	if len(sr) == 0 {
		return errors.Join(fmt.Errorf("index: no roots in config.json's index block"), lost)
	}
	tok, err := edgeToken(*tokenFile)
	if err != nil {
		return errors.Join(err, lost)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	lines, err := docindex.Sync(ctx, sr, deny, &brainclient.Client{BaseURL: *brain, Token: tok}, *dry, os.Stdout)
	fmt.Println("index:", docindex.Total(lines))
	if !*dry {
		files, done, notes := map[string]int{}, []string{}, map[string][]domain.StateNote{}
		for _, l := range lines {
			files[l.Root] = l.QuarantinedFiles
			if !l.WalkFailed {
				notes[l.Root] = l.State
			}
			if l.Errors == 0 && !l.WalkFailed { // else a file it could not send has not had its turn
				done = append(done, l.Root)
			}
		}
		err = errors.Join(err, config.WriteQuarantines(config.QuarantinesPath(home), began, time.Now(), files, done, len(got.Unread), x.Roots))
		err = errors.Join(err, config.WriteStateNotes(config.StateNotesPath(config.IndexRootsPath(home)), notes, x.Roots))
	}
	return errors.Join(err, lost)
}

const stateNoteLost = "config.json's index.state names a file under no root of that project"

// errIndexBusy: another `ultron index` holds the lock.
var errIndexBusy = errors.New("index: another run is active")

func lockIndex(home string) (func(), error) {
	return lockFile(filepath.Join(filepath.Dir(config.IndexRootsPath(home)), "lock"), errIndexBusy)
}

// lockFile takes the lock at path or answers busy; it never waits.
func lockFile(path string, busy error) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, busy
	}
	return func() { f.Close() }, nil
}
