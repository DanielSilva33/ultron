package backup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// Keychain accounts under the configured service.
const (
	AccountRepo = "restic-password"
	AccountRest = "rest-password"
)

// securityBin and KeychainTimeout are variables for the tests. A Keychain
// that never answers (a locked login keychain prompting) must not hang a
// launchd run outside its cap.
var (
	securityBin     = "/usr/bin/security"
	KeychainTimeout = 10 * time.Second
)

// KeychainSecrets reads the passwords from the login Keychain at run time;
// no file holds them.
func KeychainSecrets(ctx context.Context, service string, rest bool) (Secrets, error) {
	ctx, cancel := context.WithTimeout(ctx, KeychainTimeout)
	defer cancel()
	read := func(account string) (string, error) {
		cmd := exec.CommandContext(ctx, securityBin, "find-generic-password", "-s", service, "-a", account, "-w")
		cmd.WaitDelay = time.Second
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("keychain %s/%s: %w (docs/operations.md#backup)", service, account, err)
		}
		return strings.TrimSuffix(string(out), "\n"), nil
	}
	var s Secrets
	var err error
	if s.Password, err = read(AccountRepo); err != nil {
		return s, err
	}
	if rest {
		s.RestPassword, err = read(AccountRest)
	}
	return s, err
}

// ExpandPaths resolves a set's globs; a path or glob matching nothing is an
// error, so a moved folder fails the run instead of silently dropping out.
func ExpandPaths(paths []string) ([]string, error) {
	var out []string
	for _, p := range paths {
		if !strings.ContainsAny(p, "*?[") {
			if _, err := os.Lstat(p); err != nil {
				return nil, err
			}
			out = append(out, p)
			continue
		}
		m, err := filepath.Glob(p)
		if err != nil {
			return nil, err
		}
		if len(m) == 0 {
			return nil, fmt.Errorf("%s: matches nothing", p)
		}
		out = append(out, m...)
	}
	out = slices.DeleteFunc(out, func(p string) bool { return config.IsEnvFile(filepath.Base(p)) })
	slices.Sort(out)
	return slices.Compact(out), nil
}

// ErrHeld: the run that holds the lock leaves the result, not the one that
// finds it.
var ErrHeld = errors.New("another backup run holds")

// Lock takes the dump directory's lock, so a scheduled run and a manual one
// never interleave. Unlock by closing the file.
func Lock(dir string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("%s: %w", filepath.Join(dir, ".lock"), err)
		}
		return nil, fmt.Errorf("%w %s", ErrHeld, filepath.Join(dir, ".lock"))
	}
	return f, nil
}

// Running says whether a run or a drill holds the lock now.
func Running(dir string) bool {
	f, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	return errors.Is(syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB), syscall.EWOULDBLOCK)
}

// Plan is one `ultron backup run`.
type Plan struct {
	PG        Runner // pg_dump
	Repo      Repo
	DB        DB
	DumpDir   string
	KeepDumps int
	Sets      []config.BackupSet
	Log       *slog.Logger
	Now       func() time.Time
	Good      func(set string) // told of each set whose snapshot was made; may be nil
}

// Run dumps the database, then snapshots the dump and every set. A failing
// set does not stop the others; any failure fails the run.
func (p Plan) Run(ctx context.Context) error {
	start := p.Now()
	var errs []error
	d, err := TakeDump(ctx, p.PG, p.DB, p.DumpDir, start)
	if err != nil {
		p.Log.Error("backup_dump_failed", "error", err.Error())
		errs = append(errs, fmt.Errorf("dump: %w", err))
	} else {
		var rows int64
		for _, n := range d.Manifest.Counts {
			rows += n
		}
		p.Log.Info("backup_dump", "bytes", d.Bytes, "tables", len(d.Manifest.Counts), "rows", rows, "ms", p.Now().Sub(start).Milliseconds())
		errs = append(errs, p.snapshot(ctx, config.DumpSet, nil, []string{d.Path, d.ManifestPath}))
		if n, err := PruneDumps(p.DumpDir, p.KeepDumps); err != nil {
			errs = append(errs, fmt.Errorf("prune dumps: %w", err))
		} else if n > 0 {
			p.Log.Info("backup_dumps_pruned", "removed", n, "kept", p.KeepDumps)
		}
	}
	for _, s := range p.Sets {
		paths, err := ExpandPaths(s.Paths)
		if err != nil {
			p.Log.Error("backup_set_failed", "set", s.Name, "error", err.Error())
			errs = append(errs, fmt.Errorf("set %s: %w", s.Name, err))
			continue
		}
		errs = append(errs, p.snapshot(ctx, s.Name, s.Exclude, paths))
	}
	err = errors.Join(errs...)
	p.Log.Info("backup_run", "ok", err == nil, "sets", len(p.Sets)+1, "ms", p.Now().Sub(start).Milliseconds())
	return err
}

func (p Plan) snapshot(ctx context.Context, set string, exclude, paths []string) error {
	t := p.Now()
	sum, err := p.Repo.Backup(ctx, set, exclude, paths)
	if err != nil {
		p.Log.Error("backup_set_failed", "set", set, "error", err.Error())
		return fmt.Errorf("set %s: %w", set, err)
	}
	if p.Good != nil {
		p.Good(set)
	}
	p.Log.Info("backup_set", "set", set, "snapshot", sum.SnapshotID[:min(8, len(sum.SnapshotID))],
		"files", sum.FilesTotal, "files_new", sum.FilesNew, "files_changed", sum.FilesChanged,
		"bytes", sum.BytesTotal, "data_added", sum.DataAdded, "ms", p.Now().Sub(t).Milliseconds())
	return nil
}

// SetAge is the status line of one set.
type SetAge struct {
	Set      string
	Snapshot string
	Age      time.Duration
	Missing  bool
}

// Status ages the newest snapshot of every set, the dump set first.
func Status(snaps []Snapshot, sets []string, now time.Time) []SetAge {
	latest := LatestBySet(snaps)
	var out []SetAge
	for _, s := range append([]string{config.DumpSet}, sets...) {
		l, ok := latest[s]
		out = append(out, SetAge{Set: s, Snapshot: l.Short, Age: now.Sub(l.Time), Missing: !ok})
	}
	return out
}

// LatestDumpPaths finds the archive and manifest a dump snapshot holds.
func LatestDumpPaths(s Snapshot) (archive, manifest string, err error) {
	for _, p := range s.Paths {
		switch {
		case strings.HasSuffix(p, dumpExt):
			archive = p
		case strings.HasSuffix(p, ".json"):
			manifest = p
		}
	}
	if archive == "" || manifest == "" {
		return "", "", fmt.Errorf("snapshot %s holds no dump and manifest", s.Short)
	}
	return archive, manifest, nil
}
