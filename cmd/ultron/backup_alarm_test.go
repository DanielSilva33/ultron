package main

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/deploy/launchd"
	"github.com/DanielSilva33/ultron/internal/backup"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
)

// backupBlock opens no real repository and no Keychain entry.
func backupBlock(home string) []byte {
	return []byte(`{"repository":"` + filepath.Join(home, "repo") + `","keychain_service":"utest-no-such-service","sets":[{"name":"notes","paths":["` + home + `"]}]}`)
}

func withBackup(t *testing.T, home string) {
	t.Helper()
	u, err := config.LoadUser(home)
	if err != nil {
		t.Fatal(err)
	}
	u.Backup = backupBlock(home)
	if err := config.SaveUser(home, u); err != nil {
		t.Fatal(err)
	}
}

// ranBackup leaves the state of one run that ended at: good for the sets in
// good, failed with err.
func ranBackup(t *testing.T, home string, at time.Time, err error, good ...string) {
	t.Helper()
	r := backup.Begin(home, func() time.Time { return at })
	for _, s := range good {
		r.Good(s)
	}
	if err := r.End(err); err != nil {
		t.Fatal(err)
	}
}

func ago(d time.Duration) time.Time { return wallNow().Add(-d) }

func TestDoctorTellsOfTheBackup(t *testing.T) {
	for name, c := range map[string]struct {
		set  func(*testing.T, *mac)
		want string // the jobs line
		also string // the mend
	}{
		"not run yet": {func(*testing.T, *mac) {}, "wait  jobs      dev.ultron.backup is loaded, with no good copy yet of db, notes: the next run makes it", ""},
		"good": {func(t *testing.T, m *mac) { ranBackup(t, m.home, ago(time.Hour), nil, "db", "notes") },
			"ok    jobs      dev.ultron.backup is loaded, last good copies 1h", ""},
		"failed": {func(t *testing.T, m *mac) {
			ranBackup(t, m.home, ago(7*time.Hour), nil, "db", "notes")
			ranBackup(t, m.home, ago(time.Hour), errors.New("dump: connection refused"), "notes")
		}, "RED   jobs      the last backup run, of ", "-> tail -n 20 '%s/Library/Logs/ultron-backup.log'"},
		"cut": {func(t *testing.T, m *mac) {
			ranBackup(t, m.home, ago(time.Hour), nil, "db", "notes")
			backup.Begin(m.home, wallNow)
		}, "is no good: it was cut before its end", "-> tail -n 20 "},
		"a block no run can use": {func(t *testing.T, m *mac) {
			u, _ := config.LoadUser(m.home)
			u.Backup = []byte(`{}`)
			if err := config.SaveUser(m.home, u); err != nil {
				t.Fatal(err)
			}
		}, "or an absolute path; backup.sets: at least one set is required\n", "-> correct the `backup` block of '%s/.config/ultron/config.json'"},
		"unreadable state": {func(t *testing.T, m *mac) { putFile(t, backup.StatePath(m.home), "{", 0o600) },
			"RED   jobs      what the last backup run left cannot be read", "backup run"},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMac(t)
			withBackup(t, m.home)
			all, err := planServices(m.home, m.user, m.layout(), func(...string) error { return nil }, asked{})
			if err != nil {
				t.Fatal(err)
			}
			putFile(t, all[2].plist, string(all[2].want), 0o644)
			c.set(t, m)
			out, err := m.doctor(t)
			if red := strings.Contains(out, "RED   jobs"); !strings.Contains(out, c.want) || red != (err != nil) ||
				!strings.Contains(out, strings.ReplaceAll(c.also, "%s", m.user)) {
				t.Errorf("%v, want %q and %q in\n%s", err, c.want, c.also, out)
			}
		})
	}
}

// Late is counted in the job's own interval, also one changed by hand.
func TestBackupIntervalIsTheJobs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "job.plist")
	if got := jobInterval(path, launchd.Backup); got != 6*time.Hour {
		t.Errorf("not installed: %v, want the template's 6h", got)
	}
	putFile(t, path, strings.Replace(launchd.Backup, "21600", "86400", 1), 0o644)
	if got := jobInterval(path, launchd.Backup); got != 24*time.Hour {
		t.Errorf("changed by hand: %v, want 24h", got)
	}
	putFile(t, path, "<plist/>", 0o644)
	if got := jobInterval(path, launchd.Backup); got != 0 {
		t.Errorf("a job with no interval: %v, want 0", got)
	}
}

// The real verb: one that fails before its first set leaves its error too,
// and one that finds another at work leaves that one's state alone.
func TestBackupRunLeavesItsResult(t *testing.T) {
	bin, m := buildUltron(t), newMac(t)
	withBackup(t, m.home)
	tools := t.TempDir()
	putFile(t, filepath.Join(tools, "docker"), "#!/bin/sh\nexit 1\n", 0o700)
	run := func() string {
		cmd := exec.Command(bin, "backup", "run")
		cmd.Env = []string{"ULTRON_HOME=" + m.home, "HOME=" + m.user, "PATH=" + tools}
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("exit 0\n%s", out)
		}
		return string(out)
	}
	run()
	s, err := backup.ReadState(m.home)
	if err != nil || s.Ended.IsZero() || !strings.Contains(s.Error, `"restic": executable file not found`) {
		t.Fatalf("%+v, %v", s, err)
	}
	// The job at a login: young copies, nothing to do and no tool asked for.
	due := func(age time.Duration) string {
		ranBackup(t, m.home, ago(age), nil, "db", "notes")
		cmd := exec.Command(bin, "backup", "run")
		cmd.Env = []string{"ULTRON_HOME=" + m.home, "HOME=" + m.user, "PATH=" + tools, "ULTRON_BACKUP_IF_DUE=1"}
		out, _ := cmd.CombinedOutput()
		return string(out)
	}
	if out := due(2 * time.Hour); out != "" {
		t.Errorf("two hours after a good run: %s", out)
	}
	if out := due(6 * time.Hour); !strings.Contains(out, `"restic": executable file not found`) {
		t.Errorf("six hours after: %q", out)
	}
	ranBackup(t, m.home, ago(time.Minute), nil, "db", "notes")
	run() // by hand it runs all the same
	lock, err := backup.Lock(filepath.Join(m.home, "backup", "dumps"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	was, _ := os.ReadFile(backup.StatePath(m.home))
	if out := run(); !strings.Contains(out, "another backup run holds") {
		t.Errorf("%s", out)
	}
	if now, _ := os.ReadFile(backup.StatePath(m.home)); string(now) != string(was) {
		t.Errorf("a run that did not start wrote %s", now)
	}
}

// At a login the job comes before Docker and the network. While it waits it
// is no run: no state, no lock, and a SIGTERM ends it.
func TestTheJobWaitsForWhatStartsWithTheMac(t *testing.T) {
	bin, m, tools := buildUltron(t), newMac(t), t.TempDir()
	for _, tool := range []string{"docker", "restic"} {
		putFile(t, filepath.Join(tools, tool), "#!/bin/sh\nexit 1\n", 0o700)
	}
	var db atomic.Value // the SQLSTATE a login gets
	var asked atomic.Int32
	url := pgtest.Refusing(t, func() string { asked.Add(1); return db.Load().(string) })
	repo := httptest.NewServer(http.NotFoundHandler())
	defer repo.Close()
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	password := filepath.Join(m.home, "pw")
	putFile(t, password, "x\n", 0o600)
	set := func(repository string) {
		u, err := config.LoadUser(m.home)
		if err != nil {
			t.Fatal(err)
		}
		u.Backup = []byte(`{"repository":"rest:` + repository + `/mac-1/","rest_user":"mac-1","keychain_service":"utest-no-such-service","database_url":"` + url +
			`","database_password_file":"` + password + `","sets":[{"name":"notes","paths":["` + m.home + `"]}]}`)
		if err := config.SaveUser(m.home, u); err != nil {
			t.Fatal(err)
		}
	}
	start := func(env ...string) (*exec.Cmd, *bytes.Buffer, chan error) {
		t.Helper()
		cmd, out, end := exec.Command(bin, "backup", "run"), &bytes.Buffer{}, make(chan error, 1)
		cmd.Env = append([]string{"ULTRON_HOME=" + m.home, "HOME=" + m.user, "PATH=" + tools}, env...)
		cmd.Stdout, cmd.Stderr = out, out
		was := asked.Load()
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill() })
		go func() { end <- cmd.Wait() }()
		if len(env) > 0 {
			for left := 100; asked.Load() == was && left > 0; left-- {
				time.Sleep(50 * time.Millisecond)
			}
			time.Sleep(300 * time.Millisecond) // it has its answer, and looks at the repository
		}
		return cmd, out, end
	}
	dumps := filepath.Join(m.home, "backup", "dumps")
	waits := func(end chan error, out *bytes.Buffer) {
		t.Helper()
		select {
		case err := <-end:
			t.Fatalf("it did not wait: %v\n%s", err, out)
		default:
		}
		if s, err := backup.ReadState(m.home); err != nil || !s.Started.IsZero() {
			t.Fatalf("the wait wrote %+v, %v", s, err)
		}
		if backup.Running(dumps) {
			t.Fatal("the wait holds the lock")
		}
	}
	for name, c := range map[string]struct{ db, repo string }{
		"the database starts up": {"57P03", repo.URL}, "Docker answers for a database that is not there": {"", repo.URL}, "no network": {"28P01", gone.URL},
	} {
		db.Store(c.db)
		set(c.repo)
		cmd, out, end := start("ULTRON_BACKUP_IF_DUE=1")
		t.Log(name)
		waits(end, out)
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case err := <-end:
			if err == nil || !strings.Contains(out.String(), "ended while it waited") {
				t.Errorf("%s: %v\n%s", name, err, out)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("%s: SIGTERM did not end the wait", name)
		}
		if s, _ := backup.ReadState(m.home); !s.Started.IsZero() {
			t.Errorf("%s: the end of the wait wrote %+v", name, s)
		}
	}

	db.Store("57P03")
	set(repo.URL)
	lock, err := backup.Lock(dumps)
	if err != nil {
		t.Fatal(err)
	}
	_, out, end := start() // by hand
	select {
	case <-end:
		if !strings.Contains(out.String(), "another backup run holds") {
			t.Errorf("by hand: %s", out)
		}
	case <-time.After(4 * time.Second):
		t.Error("a run by hand waits")
	}
	lock.Close()

	_, out, end = start("ULTRON_BACKUP_IF_DUE=1")
	waits(end, out)
	if err := os.Remove(filepath.Join(tools, "restic")); err != nil { // so the run ends early, with no Keychain asked
		t.Fatal(err)
	}
	db.Store("28P01")
	select {
	case <-end:
	case <-time.After(20 * time.Second):
		t.Fatal("all is there and it still waits")
	}
	if s, err := backup.ReadState(m.home); err != nil || !strings.Contains(s.Error, `"restic": executable file not found`) {
		t.Errorf("no run after the wait: %+v, %v\n%s", s, err, out)
	}
}

// What doctor says and when the board hears, over the life of a laptop.
func TestTheBackupAlarm(t *testing.T) {
	const day = 24 * time.Hour
	all := []string{"db", "notes", "a", "b", "c", "d", "e", "f"} // eight sets
	for name, c := range map[string]struct {
		job       time.Duration // since when it is installed
		ran       func(t *testing.T, home string)
		doctor    string
		now, hour bool // the board hears at once, or once the Mac was awake for an hour
	}{
		"a good day": {30 * day, func(t *testing.T, h string) { ranBackup(t, h, ago(23*time.Hour), nil, all...) },
			"ok    jobs      dev.ultron.backup is loaded, last good copies 23h", false, false},
		"five hours on each day, so no run in a week": {30 * day, func(t *testing.T, h string) { ranBackup(t, h, ago(7*day), nil, all...) },
			"warn  jobs      dev.ultron.backup is loaded, but late is the copy of db, notes, a, b, c, d, e, f, the oldest of ", false, true},
		"a weekend asleep": {30 * day, func(t *testing.T, h string) { ranBackup(t, h, ago(2*day+15*time.Hour), nil, all...) },
			"warn  jobs      dev.ultron.backup is loaded, but late is the copy of ", false, true},
		"a month off": {90 * day, func(t *testing.T, h string) { ranBackup(t, h, ago(31*day), nil, all...) },
			"warn  jobs      dev.ultron.backup is loaded, but late is the copy of ", false, true},
		"never ran": {day + time.Minute, func(*testing.T, string) {},
			"RED   jobs      no set has a good copy on record, and the job is there since ", false, true},
		"killed": {30 * day, func(t *testing.T, h string) {
			ranBackup(t, h, ago(7*time.Hour), nil, all...)
			backup.Begin(h, func() time.Time { return ago(time.Hour) })
		}, "is no good: it was cut before its end\n", true, true},
		"one of eight sets fails": {30 * day, func(t *testing.T, h string) {
			ranBackup(t, h, ago(7*time.Hour), nil, all...)
			ranBackup(t, h, ago(time.Hour), errors.New("set f: matches nothing"), all[:7]...)
		}, "is no good: set f: matches nothing\n", true, true},
		"repository away for a week": {30 * day, func(t *testing.T, h string) {
			ranBackup(t, h, ago(7*day), nil, all...)
			ranBackup(t, h, ago(time.Hour), errors.New("repository unreachable: backup:8000"))
		}, "is no good: repository unreachable: backup:8000; late is the copy of db, ", true, true},
		"state file gone": {30 * day, func(t *testing.T, h string) {
			ranBackup(t, h, ago(time.Hour), nil, all...)
			if err := os.Remove(backup.StatePath(h)); err != nil {
				t.Fatal(err)
			}
		}, "RED   jobs      no set has a good copy on record, ", false, true},
		"clock set back": {30 * day, func(t *testing.T, h string) { ranBackup(t, h, ago(-300*day), nil, all...) },
			"warn  jobs      dev.ultron.backup is loaded, but late is the copy of ", false, true},
		"first hour after install": {30 * time.Minute, func(*testing.T, string) {},
			"wait  jobs      dev.ultron.backup is loaded, with no good copy yet of ", false, false},
		"a set added since": {30 * day, func(t *testing.T, h string) { ranBackup(t, h, ago(time.Hour), nil, all[:7]...) },
			"wait  jobs      dev.ultron.backup is loaded, with no good copy yet of f: the next run makes it", false, false},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMac(t)
			sets := func(home string) {
				u, err := config.LoadUser(home)
				if err != nil {
					t.Fatal(err)
				}
				more := ""
				for _, s := range all[1:] {
					more += `,{"name":"` + s + `","paths":["` + home + `"]}`
				}
				u.Backup = []byte(`{"repository":"` + home + `/repo","keychain_service":"utest-no-such-service","sets":[` + more[1:] + `]}`)
				if err := config.SaveUser(home, u); err != nil {
					t.Fatal(err)
				}
				c.ran(t, home)
			}
			installed := func(home, userHome string) {
				all, err := planServices(home, userHome, m.layout(), func(...string) error { return nil }, asked{})
				if err != nil {
					t.Fatal(err)
				}
				putFile(t, all[2].plist, string(all[2].want), 0o644)
				if err := os.Chtimes(all[2].plist, ago(c.job), ago(c.job)); err != nil {
					t.Fatal(err)
				}
			}
			sets(m.home)
			installed(m.home, m.user)
			out, err := m.doctor(t)
			red := strings.HasPrefix(c.doctor, "RED") || strings.HasPrefix(c.doctor, "is no good")
			if !strings.Contains(out, c.doctor) || red != strings.Contains(out, "RED   jobs") || red != (err != nil) {
				t.Errorf("%v, want %q in\n%s", err, c.doctor, out)
			}
			if strings.HasPrefix(c.doctor, "warn") && !strings.Contains(out, " backup run\n") {
				t.Errorf("no way out in\n%s", out)
			}

			b := newCheckBench(t)
			user := t.TempDir()
			t.Setenv("HOME", user)
			b.now = wallNow()
			sets(b.home)
			installed(b.home, user)
			heard := func(step string, want bool) {
				t.Helper()
				if got := strings.Contains(strings.Join(b.seen, "\n"), `"kind":"backup-failed"`); got != want {
					t.Errorf("%s: the board heard: %v, want %v", step, got, want)
				}
			}
			look := func(d time.Duration) { b.now, b.awake, b.seen = b.now.Add(d), b.awake+d, nil; b.loop.step(t.Context()) }
			look(0)
			heard("at once", c.now)
			if !c.now {
				look(59 * time.Minute)
				heard("within the hour", false)
				b.now = b.now.Add(time.Minute) // asleep
				look(0)
				heard("after a sleep", false)
				look(2 * time.Minute)
				heard("after an hour awake", c.hour)
			}
		})
	}
}

// launchd makes up for the sleep in the first hour, and the board hears
// nothing. An item that is open stays so while an agent started anew waits.
func TestALateBackupAndTheBoard(t *testing.T) {
	b := newCheckBench(t)
	t.Setenv("HOME", t.TempDir())
	const bad = `Bearer ult_agent_test {"project":"demo-app","kind":"backup-failed","fingerprint":"backup"}`
	const over = `Bearer ult_agent_test {"project":"demo-app","kind":"backup-failed","fingerprint":"backup","over":true}`
	b.after(0, "no backup block", "probe day=2026-12-21")
	withBackup(t, b.home)
	b.found, b.probe = 5, 200
	good := func() { ranBackup(t, b.home, b.now, nil, "db", "notes") }
	good()
	b.now = b.now.Add(14 * time.Hour)
	b.after(0, "a night asleep")
	b.now = b.now.Add(9*time.Hour + 59*time.Minute)
	b.after(0, "the next day", "probe day=2026-12-22")
	b.after(2*time.Minute, "a day old")
	b.after(50*time.Minute, "within the hour")
	good()
	b.after(20*time.Minute, "the job ran")
	b.after(24*time.Hour, "a day old again", "probe day=2026-12-23")
	b.after(59*time.Minute, "a new hour begins")
	b.after(time.Minute, "an hour awake", bad)
	b.restart()
	b.after(time.Minute, "started anew: not over")
	b.after(40*time.Minute, "nor later")
	good()
	b.after(time.Minute, "a good run", over)
}

// The run that makes up for a late copy is no news, however long it takes.
func TestALateBackupIsNotToldWhileItRuns(t *testing.T) {
	b := newCheckBench(t)
	t.Setenv("HOME", t.TempDir())
	withBackup(t, b.home)
	b.found, b.probe = 5, 200
	b.after(0, "a new home", "probe day=2026-12-21")
	ranBackup(t, b.home, b.now.Add(-30*time.Hour), nil, "db", "notes")
	b.after(time.Minute, "late")
	lock, err := backup.Lock(filepath.Join(b.home, "backup", "dumps"))
	if err != nil {
		t.Fatal(err)
	}
	backup.Begin(b.home, func() time.Time { return b.now })
	b.after(61*time.Minute, "at work for an hour")
	lock.Close()
	b.after(checkGap, "cut", `Bearer ult_agent_test {"project":"demo-app","kind":"backup-failed","fingerprint":"backup"}`)
}

// A dump folder on a volume that is not there fails the run before its lock.
func TestARunWithNoDumpFolderIsToldOf(t *testing.T) {
	m := newMac(t)
	t.Setenv("ULTRON_HOME", m.home)
	t.Setenv("HOME", m.user)
	putFile(t, filepath.Join(m.user, "volume"), "", 0o600)
	u, err := config.LoadUser(m.home)
	if err != nil {
		t.Fatal(err)
	}
	u.Backup = []byte(strings.Replace(string(backupBlock(m.home)), "{", `{"dump_dir":"`+filepath.Join(m.user, "volume", "dumps")+`",`, 1))
	if err := config.SaveUser(m.home, u); err != nil {
		t.Fatal(err)
	}
	if err := backupRun(t.Context(), time.Minute, false); err == nil {
		t.Fatal("it ran")
	}
	if s, err := backup.ReadState(m.home); err != nil || s.Ended.IsZero() || !strings.Contains(s.Error, "volume: not a directory") {
		t.Errorf("%+v, %v", s, err)
	}
}

// A dead volume under the dump folder stops one bounded check, not the loop.
func TestADeadDumpVolumeHoldsNoOtherCheckUp(t *testing.T) {
	b := newCheckBench(t)
	t.Setenv("HOME", t.TempDir())
	withBackup(t, b.home)
	backup.Begin(b.home, b.loop.Now)
	lock := filepath.Join(b.home, "backup", "dumps", ".lock")
	if err := os.MkdirAll(filepath.Dir(lock), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(lock, 0o600); err != nil { // its open waits for a writer
		t.Fatal(err)
	}
	b.loop.Limit, b.loop.Grace = 50*time.Millisecond, 10*time.Millisecond
	done := make(chan struct{})
	go func() { defer close(done); b.loop.step(t.Context()) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Error("the loop waits for the volume")
	}
	w, err := os.OpenFile(lock, os.O_RDWR, 0) // lets the open go
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	<-done
	if !strings.Contains(b.log.String(), "check=backup error=\"the check did not stop") {
		t.Errorf("log:\n%s", b.log.String())
	}
}

// Without its block of config.json a check has nothing to say, so what it
// told is over.
func TestAnItemEndsWithItsBlock(t *testing.T) {
	b := newCheckBench(t)
	t.Setenv("HOME", t.TempDir())
	withBackup(t, b.home)
	ranBackup(t, b.home, b.now, errors.New("no"), "db")
	b.note("a.md") // the brain does not hold it
	b.ran("notes")
	kind := func(s string) string { return strings.Replace(s, "self-check-failed", "backup-failed", 1) }
	b.after(0, "a file not in the brain yet", "index", "probe day=2026-12-21", kind(failed("backup")))
	b.now = b.now.Add(time.Hour)
	b.ran("notes")
	b.after(0, "left behind", "index", failed("index"))
	b.restart()
	u, err := config.LoadUser(b.home)
	if err != nil {
		t.Fatal(err)
	}
	u.Index, u.Backup = nil, nil
	if err := config.SaveUser(b.home, u); err != nil {
		t.Fatal(err)
	}
	b.after(time.Hour, "no block", passed("index"), kind(passed("backup")))
	b.after(time.Hour, "once")
}

// A failed backup reaches the board once a day until a good run, which closes
// the item. A home without a backup block, or before its first run, says nothing.
func TestAgentSignalsABadBackup(t *testing.T) {
	b := newCheckBench(t)
	t.Setenv("HOME", t.TempDir())
	const bad = `Bearer ult_agent_test {"project":"demo-app","kind":"backup-failed","fingerprint":"backup"}`
	const over = `Bearer ult_agent_test {"project":"demo-app","kind":"backup-failed","fingerprint":"backup","over":true}`
	b.after(0, "no backup block", "probe day=2026-12-21")
	withBackup(t, b.home)
	b.after(time.Minute, "no run yet")
	ranBackup(t, b.home, b.now, errors.New("set notes: exit status 1"), "db")
	b.after(time.Minute, "a failed run", bad)
	if log := b.log.String(); !strings.Contains(log, "set notes: exit status 1") {
		t.Errorf("the log does not say why:\n%s", log)
	}
	b.after(time.Hour, "told today")
	b.signal = 503
	ranBackup(t, b.home, b.now, nil, "db", "notes")
	b.after(time.Hour, "a good run, the brain is down", over)
	b.after(time.Minute, "not at once again")
	b.signal = 200
	b.after(time.Hour, "the brain is back", over)
	b.after(time.Hour, "it is over once")
	b.restart()
	b.after(time.Hour, "a restart knows that nothing is open")
	backup.Begin(b.home, b.loop.Now)
	b.after(time.Hour, "a killed run", bad)
	b.restart()
	ranBackup(t, b.home, b.now, nil, "db", "notes")
	b.after(time.Hour, "a restart knows what is open", over)
}
