package backup

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Bin is a path that cannot run: an error other than ErrUnreachable means
// the probe let restic start.
func probeRepo(addr string) Repo {
	return Repo{Bin: "/nonexistent/restic", Repository: "rest:http://" + addr + "/mac-1/", RestUser: "mac-1", Host: "mac-1",
		CacheDir: os.TempDir(), Secrets: Secrets{Password: "p", RestPassword: "q"}, ProbeTimeout: 300 * time.Millisecond}
}

func TestUnreachableRepositoryFailsFast(t *testing.T) {
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedAddr := closed.Addr().String()
	closed.Close()

	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	done := make(chan struct{})
	defer close(done)
	go func() {
		for {
			c, err := silent.Accept()
			if err != nil {
				return
			}
			go func() { <-done; c.Close() }() // accepted, never answered
		}
	}()

	for name, addr := range map[string]string{"closed port": closedAddr, "silent listener": silent.Addr().String()} {
		start := time.Now()
		_, err := probeRepo(addr).Snapshots(context.Background())
		if !errors.Is(err, ErrUnreachable) || err.Error() != "repository unreachable: "+addr {
			t.Errorf("%s: err %v", name, err)
		}
		if d := time.Since(start); d > 3*time.Second {
			t.Errorf("%s: took %s", name, d)
		}
	}
}

// Any HTTP answer, a 401 included, is a reachable server.
func TestProbeAcceptsAnyAnswer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("the probe sent credentials")
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	r := probeRepo(strings.TrimPrefix(srv.URL, "http://"))
	if err := r.Probe(context.Background()); err != nil {
		t.Fatalf("probe: %v", err)
	}
	if _, err := r.Snapshots(context.Background()); err == nil || errors.Is(err, ErrUnreachable) {
		t.Fatalf("restic should have been started: %v", err)
	}
}

// A restic that hangs is killed at the call's timeout and the set is
// logged as failed, so a scheduled run never outlives its slot.
func TestHungResticIsKilled(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "restic")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexec sleep 20\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	p := Plan{Repo: Repo{Bin: bin, Repository: t.TempDir(), Host: "mac-1", Home: t.TempDir(), CacheDir: t.TempDir(),
		Secrets: Secrets{Password: "p"}, Timeout: 300 * time.Millisecond}, Log: slog.New(slog.NewJSONHandler(&log, nil)), Now: time.Now}
	start := time.Now()
	err := p.snapshot(context.Background(), "ws", nil, []string{t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "killed on timeout") {
		t.Fatalf("err %v", err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("took %s", d)
	}
	if !strings.Contains(log.String(), `"msg":"backup_set_failed"`) || !strings.Contains(log.String(), `"set":"ws"`) {
		t.Fatalf("log: %s", log.String())
	}
}

// A set path through an alias of the home is kept by restic as written, so
// the home's absolute excludes would miss its tokens: it is refused.
func TestBackupRefusesAPathThroughAnAliasOfTheHome(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(root, "ultron-home")
	for _, d := range []string{filepath.Join(real, "tokens"), filepath.Join(real, "notes"), filepath.Join(root, "other")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, l := range []string{"h", "configured"} {
		if err := os.Symlink(real, filepath.Join(root, l)); err != nil {
			t.Fatal(err)
		}
	}
	matches, err := ExpandPaths([]string{filepath.Join(root, "h", "tok*")})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		home, path string
		refused    bool
	}{
		{real, filepath.Join(root, "h", "tokens"), true},
		{real, matches[0], true},
		{real, filepath.Join(root, "h"), true},
		{filepath.Join(root, "configured"), filepath.Join(root, "h", "notes"), true},
		{real, filepath.Join(real, "notes"), false},
		{real, filepath.Join(root, "other"), false},
		{filepath.Join(root, "configured"), filepath.Join(root, "configured", "notes"), false},
		{filepath.Join(root, "configured"), filepath.Join(real, "notes"), false},
	} {
		r := Repo{Bin: "/nonexistent/restic", Repository: t.TempDir(), Host: "mac-1", Home: c.home, CacheDir: t.TempDir(), Secrets: Secrets{Password: "p"}}
		_, err := r.Backup(context.Background(), "x", nil, []string{c.path})
		if got := err != nil && strings.Contains(err.Error(), "ULTRON_HOME"); got != c.refused {
			rel, _ := filepath.Rel(root, c.path)
			t.Errorf("home %s, path %s: err %v", filepath.Base(c.home), rel, err)
		}
	}
}

// afterReady is a parent context that expires once the file ready exists,
// so the deadline can never fire before the fake binary is set up. Its Err
// is DeadlineExceeded, as run() tells a timeout from a cancellation by it.
type afterReady struct {
	context.Context
	done chan struct{}
}

func (c *afterReady) Done() <-chan struct{} { return c.done }
func (c *afterReady) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func expireWhenCreated(t *testing.T, ready string) context.Context {
	t.Helper()
	c := &afterReady{Context: context.Background(), done: make(chan struct{})}
	go func() {
		for {
			if _, err := os.Stat(ready); err == nil {
				close(c.done)
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	return c
}

// On timeout restic gets SIGINT first, so it can release its repository
// lock; a SIGKILL would leave the lock for the next prune/check. The fake
// writes "ready" after its trap, and the deadline fires only then: under
// load the shell can start later than any fixed timeout.
func TestTimeoutInterruptsRestic(t *testing.T) {
	d := t.TempDir()
	bin, marker, ready := filepath.Join(d, "restic"), filepath.Join(d, "interrupted"), filepath.Join(d, "ready")
	write(t, bin, "#!/bin/sh\ntrap 'kill $!; echo int > "+marker+"; exit 130' INT\nsleep 20 &\necho ok > "+ready+"\nwait $!\n")
	if err := os.Chmod(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	r := Repo{Bin: bin, Repository: d, Host: "mac-1", CacheDir: filepath.Join(d, "c"), Secrets: Secrets{Password: "p"}}
	start := time.Now()
	err := r.run(expireWhenCreated(t, ready), io.Discard, []string{"snapshots"})
	if err == nil || !strings.Contains(err.Error(), "killed on timeout") {
		t.Fatalf("err %v", err)
	}
	if b, err := os.ReadFile(marker); err != nil || string(b) != "int\n" {
		t.Fatalf("restic saw no SIGINT: %q %v", b, err)
	}
	if el := time.Since(start); el > 4*time.Second {
		t.Fatalf("took %s: restic waited for WaitDelay", el)
	}
}

// A run cap that already expired is reported as such, not as an
// unreachable repository.
func TestExpiredContextIsNotUnreachable(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	<-ctx.Done()
	_, err = probeRepo(addr).Snapshots(ctx)
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrUnreachable) {
		t.Fatalf("err %v", err)
	}
}

// The alias check is by file identity: another spelling of the home that
// the file system accepts (Unicode normalization, firmlink) is inside it,
// so a path written that way is refused. A case variant is accepted, since
// --iexclude folds case.
func TestBackupRefusesAnotherSpellingOfTheHome(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "caf\u00e9")
	for _, d := range []string{filepath.Join(home, "tokens"), filepath.Join(home, "notes")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	nfd := filepath.Join(root, "cafe\u0301")
	upper := filepath.Join(root, "CAF\u00c9")
	firm := "/System/Volumes/Data" + home
	same := func(p string) bool {
		a, err1 := os.Stat(p)
		b, err2 := os.Stat(home)
		return err1 == nil && err2 == nil && os.SameFile(a, b)
	}
	if !same(nfd) {
		t.Skip("the file system is normalization-sensitive")
	}
	if err := os.Symlink(nfd, filepath.Join(root, "alias")); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		path    string
		refused bool
	}{
		{filepath.Join(nfd, "tokens"), true},
		{filepath.Join(root, "alias", "tokens"), true},
		{filepath.Join(home, "notes"), false},
	}
	if same(upper) {
		cases = append(cases, struct {
			path    string
			refused bool
		}{filepath.Join(upper, "notes"), false})
	}
	if same(firm) {
		cases = append(cases, struct {
			path    string
			refused bool
		}{filepath.Join(firm, "tokens"), true})
	} else {
		t.Log("no firmlink spelling of the temp dir; that case is not covered here")
	}
	for _, c := range cases {
		r := Repo{Bin: "/nonexistent/restic", Repository: t.TempDir(), Host: "mac-1", Home: home, CacheDir: t.TempDir(), Secrets: Secrets{Password: "p"}}
		_, err := r.Backup(context.Background(), "x", nil, []string{c.path})
		if got := err != nil && strings.Contains(err.Error(), "ULTRON_HOME"); got != c.refused {
			t.Errorf("path %q: err %v", c.path, err)
		}
		if c.refused && (err == nil || !strings.Contains(err.Error(), "reaches ULTRON_HOME through another spelling (symlink, firmlink or Unicode form)")) {
			t.Errorf("path %q: refusal %v does not name the spellings", c.path, err)
		}
	}
}

// The prefix check lowercases like restic's --iexclude. Go's simple folding
// equates U+00B5 and U+03BC, which --iexclude keeps apart, so the absolute
// excludes would miss a set path spelled that way.
func TestCutDirFoldLowercasesLikeIexclude(t *testing.T) {
	for _, c := range []struct {
		p, dir, rest string
		ok           bool
	}{
		{"/h/\u03bc/tokens", "/h/\u00b5", "", false},
		{"/h/\u00b5/tokens", "/h/\u00b5", "/tokens", true},
		{"/H/CAF\u00c9/Notes", "/h/caf\u00e9", "/notes", true},
		{"/h/ultron-x", "/h/ultron", "", false},
		{"/h/ultron", "/h/ultron", "", true},
	} {
		rest, ok := cutDirFold(c.p, c.dir)
		if ok != c.ok || rest != c.rest {
			t.Errorf("cutDirFold(%q, %q) = %q, %v; want %q, %v", c.p, c.dir, rest, ok, c.rest, c.ok)
		}
	}
}

// A harvest try keeps whole typed turns for a week; a snapshot would keep them
// for as long as it lives.
func TestATryIsLeftOutOfEverySet(t *testing.T) {
	args := BackupArgs("state", "mac-1", []string{"/Users/alice/.ultron"}, nil, []string{"/Users/alice/.ultron"})
	for _, want := range []string{"/Users/alice/.ultron/harvest/try-*.json", ".ultron/harvest/try-*.json"} {
		if i := slices.Index(args, want); i < 1 || args[i-1] != "--iexclude" {
			t.Errorf("no exclude of %s in %v", want, args)
		}
	}
}
