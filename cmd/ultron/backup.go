package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"syscall"
	"time"

	"github.com/DanielSilva33/ultron/deploy/launchd"
	"github.com/DanielSilva33/ultron/internal/backup"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

const backupUsage = "usage: ultron backup init | run [--timeout DUR] | status [--max-age DUR] | drill [--local]"

// backupIfDue is "1" in the launchd job. A flag would stop every backup after
// going back to a binary that does not know it.
const backupIfDue = "ULTRON_BACKUP_IF_DUE"

// At a login the job starts before Docker and the network.
const (
	backupLooks = 5 * time.Second
	backupWaits = 10 * time.Minute
)

// backupCmd holds the backup verbs. They run on the host as the operator
// (launchd for run), never inside the brain: they need restic, docker (for
// the pg tools) and the Keychain.
func backupCmd(args []string) error {
	if len(args) == 0 {
		return errors.New(backupUsage)
	}
	verb, rest := args[0], args[1:]
	fl := flag.NewFlagSet("backup "+verb, flag.ContinueOnError)
	maxAge := fl.Duration("max-age", 7*time.Hour, "status: exit 1 if a set's newest snapshot is older")
	timeout := fl.Duration("timeout", 55*time.Minute, "run: kill the run after this long, so scheduled runs never stack")
	local := fl.Bool("local", false, "drill: restore the newest local dump instead of the repository's")
	if err := fl.Parse(rest); err != nil {
		return err
	}
	if fl.NArg() > 0 {
		return errors.New(backupUsage)
	}
	if *timeout <= 0 {
		return fmt.Errorf("backup %s: --timeout must be positive, got %s", verb, *timeout)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if verb == "run" {
		return backupRun(ctx, *timeout, os.Getenv(backupIfDue) == "1")
	}
	env, err := loadBackup(ctx, verb != "drill" || !*local)
	if err != nil {
		return err
	}
	switch verb {
	case "init":
		if err := env.repo.Init(ctx); err != nil {
			return err
		}
		fmt.Println("repository initialised")
		return nil
	case "status":
		snaps, err := env.repo.Snapshots(ctx)
		if err != nil {
			return err
		}
		return printStatus(os.Stdout, backup.Status(snaps, env.setNames(), time.Now()), *maxAge)
	case "drill":
		lock, err := backup.Lock(env.cfg.DumpDir)
		if err != nil {
			return err
		}
		defer lock.Close()
		return drill(ctx, env, *local, os.Stdout)
	}
	return errors.New(backupUsage)
}

// backupRun holds the lock from its first word in the state file to the last,
// and leaves what stops it before the first set there too: launchd tells
// nobody.
func backupRun(ctx context.Context, timeout time.Duration, ifDue bool) error {
	home, err := config.Home()
	if err != nil {
		return err
	}
	_, cfg, err := backupConfig(home)
	if err != nil {
		return err
	}
	if ifDue {
		userHome, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		every, _ := backupJob(home, userHome)
		if s, err := backup.ReadState(home); err == nil && !s.Due(backupEnv{cfg: cfg}.setNames(), every, time.Now()) {
			return nil
		}
		// What cannot be loaded is the run's to tell.
		if env, err := loadBackup(ctx, false); err == nil {
			if err := backup.Await(ctx, env.plan().Log, backupLooks, backupWaits, env.db.Probe, env.repo.Probe); err != nil {
				return err
			}
		}
	}
	lock, err := backup.Lock(cfg.DumpDir)
	if errors.Is(err, backup.ErrHeld) {
		return err
	}
	if err != nil { // a dump_dir on a volume that is not there
		return errors.Join(err, backup.Begin(home, wallNow).End(err))
	}
	defer lock.Close()
	rec := backup.Begin(home, wallNow)
	env, err := loadBackup(ctx, true)
	if err == nil {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		p := env.plan()
		p.Good = rec.Good
		err = p.Run(ctx)
	}
	if werr := rec.End(err, env.repo.Secrets.Password, env.repo.Secrets.RestPassword, env.db.Password); werr != nil {
		err = errors.Join(err, fmt.Errorf("the result was not kept for `ultron doctor`: %w", werr))
	}
	return err
}

func wallNow() time.Time { return time.Now().Round(0) }

func backupConfig(home string) (config.User, config.Backup, error) {
	u, err := config.LoadUser(home)
	if err != nil {
		return u, config.Backup{}, err
	}
	cfg, err := u.BackupConfig(home)
	return u, cfg, err
}

// backupLook is what the last runs say of a home with a backup block.
type backupLook struct {
	backup.State
	backup.Verdict
	fault  string // one line, "" when all is well or it is too soon to say
	atWork bool
}

// lookAtBackup reads files of the two homes only; the job is the installed
// one. running looks at the dump folder, which may be on another volume.
func lookAtBackup(home, userHome string, now time.Time, running func(dumpDir string) bool) (l backupLook, err error) {
	_, cfg, err := backupConfig(home)
	if err != nil {
		return l, err
	}
	if l.State, l.atWork, err = backup.ReadRun(home, func() bool { return running(cfg.DumpDir) }); err != nil {
		return l, fmt.Errorf("what the last backup run left cannot be read: %w", err)
	}
	every, since := backupJob(home, userHome)
	l.Verdict = l.Judge(backupEnv{cfg: cfg}.setNames(), every, since, now, l.atWork)
	l.fault = l.Fault(l.State, func(t time.Time) string {
		age := "in the future, so the clock was set back since"
		if !t.After(now) {
			age = span(now.Sub(t)) + " ago"
		}
		return t.Local().Format("2006-01-02 15:04") + " (" + age + ")"
	})
	return l, nil
}

// backupJob is the interval of the installed job and since when it is there.
// With no job that is the last change of config.json, which asks for one.
func backupJob(home, userHome string) (every time.Duration, since time.Time) {
	plist := serviceOf(userHome, placeOf(home).Slug(), "backup", nil).plist
	for _, p := range []string{plist, config.ConfigPath(home)} {
		if fi, err := os.Stat(p); err == nil {
			since = fi.ModTime()
			break
		}
	}
	return jobInterval(plist, launchd.Backup), since
}

var startInterval = regexp.MustCompile(`<key>StartInterval</key>\s*<integer>(\d{1,8})</integer>`)

// jobInterval is how often launchd starts the job, by its plist or, with
// none there, by the template; 0 when that does not say.
func jobInterval(plist, template string) time.Duration {
	b, err := os.ReadFile(plist)
	if err != nil {
		b = []byte(template)
	}
	m := startInterval.FindSubmatch(b)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(string(m[1]))
	return time.Duration(n) * time.Second
}

type backupEnv struct {
	cfg  config.Backup
	pg   backup.Runner
	repo backup.Repo
	db   backup.DB
}

func loadBackup(ctx context.Context, needRepo bool) (backupEnv, error) {
	home, err := config.Home()
	if err != nil {
		return backupEnv{}, err
	}
	u, cfg, err := backupConfig(home)
	if err != nil {
		return backupEnv{}, err
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		return backupEnv{}, err
	}
	restic, err := exec.LookPath("restic")
	if err != nil {
		return backupEnv{}, fmt.Errorf("%w (docs/operations.md#backup)", err)
	}
	pw, err := config.ReadSecret(cfg.DatabasePasswordFile)
	if err != nil {
		return backupEnv{}, err
	}
	env := backupEnv{cfg: cfg, pg: backup.Runner{Docker: docker}, db: backup.DB{URL: cfg.DatabaseURL, Password: pw},
		repo: backup.Repo{Bin: restic, Repository: cfg.Repository, RestUser: cfg.RestUser, Host: u.Host.Name, Home: home, CacheDir: cfg.CacheDir}}
	if needRepo {
		env.repo.Secrets, err = backup.KeychainSecrets(ctx, cfg.KeychainService, cfg.RestUser != "")
	}
	return env, err
}

func (e backupEnv) plan() backup.Plan {
	return backup.Plan{PG: e.pg, Repo: e.repo, DB: e.db, DumpDir: e.cfg.DumpDir, KeepDumps: e.cfg.KeepDumps, Sets: e.cfg.Sets,
		Log: slog.New(slog.NewJSONHandler(os.Stderr, nil)), Now: time.Now}
}

func (e backupEnv) setNames() []string {
	var out []string
	for _, s := range e.cfg.Sets {
		out = append(out, s.Name)
	}
	return out
}

func printStatus(out io.Writer, ages []backup.SetAge, maxAge time.Duration) error {
	var stale []string
	for _, a := range ages {
		if a.Missing {
			fmt.Fprintf(out, "%-16s no snapshot\n", a.Set)
			stale = append(stale, a.Set)
			continue
		}
		fmt.Fprintf(out, "%-16s %s  age %s\n", a.Set, a.Snapshot, a.Age.Round(time.Second))
		if a.Age > maxAge {
			stale = append(stale, a.Set)
		}
	}
	if len(stale) > 0 {
		return fmt.Errorf("%d set(s) missing or older than %s: %v", len(stale), maxAge, stale)
	}
	return nil
}

// drill restores the repository's newest dump (or the newest local one) and
// fails unless every row count matches its manifest.
func drill(ctx context.Context, e backupEnv, local bool, out io.Writer) error {
	var archive, manifest string
	if local {
		dumps, err := backup.LocalDumps(e.cfg.DumpDir)
		if err != nil {
			return err
		}
		if len(dumps) == 0 {
			return errors.New("no local dump; run `ultron backup run` first")
		}
		archive, manifest = dumps[0], backup.ManifestPath(dumps[0])
		fmt.Fprintf(out, "local dump %s\n", filepath.Base(archive))
	} else {
		snaps, err := e.repo.Snapshots(ctx)
		if err != nil {
			return err
		}
		s, ok := backup.LatestBySet(snaps)[config.DumpSet]
		if !ok {
			return errors.New("the repository has no dump snapshot")
		}
		src, msrc, err := backup.LatestDumpPaths(s)
		if err != nil {
			return err
		}
		tmp, err := os.MkdirTemp(e.cfg.DumpDir, ".drill-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		archive, manifest = filepath.Join(tmp, "archive.dump"), filepath.Join(tmp, "manifest.json")
		if err := e.repo.DumpFile(ctx, s.ID, src, archive); err != nil {
			return err
		}
		if err := e.repo.DumpFile(ctx, s.ID, msrc, manifest); err != nil {
			return err
		}
		fmt.Fprintf(out, "snapshot %s (%s, age %s)\n", s.Short, filepath.Base(src), time.Since(s.Time).Round(time.Second))
	}
	m, err := backup.ReadManifest(manifest)
	if err != nil {
		return err
	}
	res, err := backup.Drill(ctx, e.pg, e.db, archive, m)
	if err != nil {
		return err
	}
	fmt.Fprintln(out, res)
	if len(res.Mismatch) > 0 {
		return errors.New("restore drill: row counts differ")
	}
	return nil
}
