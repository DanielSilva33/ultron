package backup

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestBackupArgsAlwaysExcludeEnvFiles(t *testing.T) {
	args := BackupArgs("ws", "mac-1", []string{"/Users/alice/ultron-home", "/Volumes/x/ultron"}, []string{"node_modules"}, []string{"/Users/alice/notes", "--weird"})
	dash := slices.Index(args, "--")
	if dash < 0 || !slices.Equal(args[dash+1:], []string{"/Users/alice/notes", "--weird"}) {
		t.Fatalf("paths must follow --: %q", args)
	}
	for _, x := range []string{".env*", "*.env"} {
		if i := slices.Index(args, x); i < 1 || i > dash || args[i-1] != "--iexclude" {
			t.Fatalf("no --iexclude %s before the paths: %q", x, args)
		}
	}
	for _, want := range [][2]string{{"--tag", "ws"}, {"--host", "mac-1"}, {"--exclude", "node_modules"},
		{"--iexclude", "/Users/alice/ultron-home/tokens"}, {"--iexclude", "/Users/alice/ultron-home/pg_*password*"},
		{"--iexclude", "/Volumes/x/ultron/tokens"}, {"--iexclude", "/Volumes/x/ultron/pg_*password*"},
		{"--iexclude", "ultron-home/tokens"}, {"--iexclude", "ultron/tokens"}, {"--iexclude", "pg_*password*"}} {
		if !hasPair(args[:dash], want[0], want[1]) {
			t.Fatalf("missing %v before --: %q", want, args)
		}
	}
}

func TestBackupRefusesAnUnusableHome(t *testing.T) {
	for _, h := range []string{"", "relative/ultron", "/Users/alice/ultron-home/", "/Users/alice/[x]/ultron", "/Users/alice/*/ultron"} {
		r := Repo{Bin: "/nonexistent/restic", Repository: "/r", Host: "mac-1", Home: h, CacheDir: t.TempDir(), Secrets: Secrets{Password: "p"}}
		if _, err := r.Backup(context.Background(), "x", nil, []string{t.TempDir()}); err == nil || !strings.Contains(err.Error(), "ULTRON_HOME") {
			t.Errorf("home %q: err %v", h, err)
		}
	}
}

// A resolved home restic would read as a pattern, or a home that does not
// resolve, is refused, not skipped.
func TestBackupRefusesAnUnresolvableHome(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	odd := filepath.Join(root, "odd[1]")
	if err := os.MkdirAll(odd, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(odd, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{filepath.Join(root, "link"), filepath.Join(root, "missing")} {
		r := Repo{Bin: "/nonexistent/restic", Repository: "/r", Host: "mac-1", Home: h, CacheDir: t.TempDir(), Secrets: Secrets{Password: "p"}}
		if _, err := r.Backup(context.Background(), "x", nil, []string{t.TempDir()}); err == nil || !strings.Contains(err.Error(), "ULTRON_HOME") {
			t.Errorf("home %s: err %v", filepath.Base(h), err)
		}
	}
}

func hasPair(args []string, k, v string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == k && args[i+1] == v {
			return true
		}
	}
	return false
}

func TestDumpArgsLeaveRawDataOut(t *testing.T) {
	args := DumpArgs("postgres://ultron@host.docker.internal:5440/ultron", "00000003-1")
	for _, want := range []string{"pg_dump", "--format=custom", "--exclude-table-data=tool_output*", "--snapshot=00000003-1", "--no-password"} {
		if !slices.Contains(args, want) {
			t.Fatalf("pg_dump args lack %q: %q", want, args)
		}
	}
	for _, a := range args {
		if strings.HasPrefix(a, "--exclude-table=") || strings.HasPrefix(a, "-T") {
			t.Fatalf("raw tables must keep their schema, only lose data: %q", a)
		}
	}
}

func TestContainerURL(t *testing.T) {
	for _, c := range []struct{ in, db, want string }{
		{"postgres://ultron:pw@127.0.0.1:5440/ultron?sslmode=disable", "", "postgres://ultron@host.docker.internal:5440/ultron?sslmode=disable"},
		{"postgres://ultron@localhost/ultron", "scratch", "postgres://ultron@host.docker.internal:5432/scratch"},
		{"postgres://ultron@[::1]:5440/ultron", "", "postgres://ultron@host.docker.internal:5440/ultron"},
		{"postgres://ultron@db.internal:5432/ultron", "", "postgres://ultron@db.internal:5432/ultron"},
	} {
		got, err := ContainerURL(c.in, c.db)
		if err != nil || got != c.want {
			t.Errorf("ContainerURL(%q, %q) = %q, %v; want %q", c.in, c.db, got, err, c.want)
		}
	}
}

// A secret reaches the container on stdin only: never in argv, which `ps`
// and `docker inspect` show.
func TestContainerSecretsNeverInArgv(t *testing.T) {
	canary := "pw-" + "c4n4ry-91f2"
	c := Container{Image: PGImage, Env: []string{"RESTIC_REPOSITORY=/r"}, Secrets: []Secret{{"RESTIC_PASSWORD", canary}}, Args: []string{"restic", "snapshots"}}
	argv := strings.Join(c.Argv(), " ")
	if strings.Contains(argv, canary) {
		t.Fatalf("secret in argv: %s", argv)
	}
	if !strings.Contains(argv, "IFS= read -r RESTIC_PASSWORD") || !strings.HasSuffix(argv, PGImage+` -c IFS= read -r RESTIC_PASSWORD || exit 70; export RESTIC_PASSWORD; exec "$@" sh restic snapshots`) {
		t.Fatalf("argv: %s", argv)
	}
	in, err := c.stdin()
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(in); string(b) != canary+"\n" {
		t.Fatalf("stdin = %q", b)
	}
	for _, bad := range []string{"", "two\nlines"} {
		c.Secrets[0].Value = bad
		if _, err := c.stdin(); err == nil {
			t.Fatalf("secret %q accepted", bad)
		}
	}
}

func TestExpandPathsDropsEnvFilesAndFailsOnMissing(t *testing.T) {
	d := t.TempDir()
	for _, n := range []string{"a.md", "b.md", ".env.md", ".ENV.md", "c.txt", "app.qa.ENV"} {
		if err := os.WriteFile(filepath.Join(d, n), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ExpandPaths([]string{filepath.Join(d, "*.md"), filepath.Join(d, "c.txt"), filepath.Join(d, "a.md"), filepath.Join(d, "*.ENV")})
	want := []string{filepath.Join(d, "a.md"), filepath.Join(d, "b.md"), filepath.Join(d, "c.txt")}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("ExpandPaths = %q, %v; want %q", got, err, want)
	}
	for _, p := range []string{filepath.Join(d, "gone"), filepath.Join(d, "*.none")} {
		if _, err := ExpandPaths([]string{p}); err == nil {
			t.Fatalf("%s: want an error", p)
		}
	}
}

func TestPruneDumpsKeepsNewest(t *testing.T) {
	d := t.TempDir()
	names := []string{"ultron-20261201T000000Z", "ultron-20261201T010000Z", "ultron-20261201T020000Z"}
	for _, n := range names {
		for _, ext := range []string{".dump", ".json"} {
			if err := os.WriteFile(filepath.Join(d, n+ext), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	tmp := filepath.Join(d, ".ultron-20261201T030000Z.dump.tmp-123")
	if err := os.WriteFile(tmp, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if n, err := PruneDumps(d, 2); err != nil || n != 1 {
		t.Fatalf("PruneDumps = %d, %v", n, err)
	}
	got, err := LocalDumps(d)
	if err != nil || !slices.Equal(got, []string{filepath.Join(d, names[2]+".dump"), filepath.Join(d, names[1]+".dump")}) {
		t.Fatalf("LocalDumps = %q, %v", got, err)
	}
	for _, gone := range []string{names[0] + ".json", filepath.Base(tmp)} {
		if _, err := os.Stat(filepath.Join(d, gone)); !os.IsNotExist(err) {
			t.Fatalf("%s survived the prune", gone)
		}
	}
}

func TestCompareCounts(t *testing.T) {
	got := CompareCounts(map[string]int64{"public.a": 2, "public.b": 0, "public.c": 1}, map[string]int64{"public.a": 2, "public.b": 1, "public.d": 0})
	want := []string{"public.b want=0 got=1", "public.c missing", "public.d unexpected"}
	if !slices.Equal(got, want) {
		t.Fatalf("CompareCounts = %q, want %q", got, want)
	}
	if got := CompareCounts(map[string]int64{"public.a": 2}, map[string]int64{"public.a": 2}); len(got) != 0 {
		t.Fatalf("equal counts: %q", got)
	}
}

func TestStatusAgesEverySet(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	snaps := []Snapshot{
		{Short: "old", Time: now.Add(-3 * time.Hour), Tags: []string{"db"}},
		{Short: "new", Time: now.Add(-10 * time.Minute), Tags: []string{"db"}},
		{Short: "v", Time: now.Add(-time.Hour), Tags: []string{"vault"}},
	}
	got := Status(snaps, []string{"vault", "repo"}, now)
	want := []SetAge{{Set: "db", Snapshot: "new", Age: 10 * time.Minute}, {Set: "vault", Snapshot: "v", Age: time.Hour}, {Set: "repo", Missing: true, Age: got[2].Age}}
	if !slices.Equal(got, want) {
		t.Fatalf("Status = %+v", got)
	}
}

func TestLatestDumpPaths(t *testing.T) {
	a, m, err := LatestDumpPaths(Snapshot{Paths: []string{"/d/ultron-1.json", "/d/ultron-1.dump"}})
	if err != nil || a != "/d/ultron-1.dump" || m != "/d/ultron-1.json" {
		t.Fatalf("LatestDumpPaths = %q %q %v", a, m, err)
	}
	if _, _, err := LatestDumpPaths(Snapshot{Paths: []string{"/d/ultron-1.dump"}}); err == nil {
		t.Fatal("a dump snapshot without its manifest must fail")
	}
}

// The pg tools must be the server's own image, and the homelab must run the
// rest-server the append-only test proves.
func TestPinnedImagesMatchCompose(t *testing.T) {
	for file, wants := range map[string][]string{
		"../../deploy/compose.yaml":         {"image: " + PGImage},
		"../../deploy/homelab/compose.yaml": {"image: " + RestServerImage, `OPTIONS: "--append-only --private-repos --max-size ${ULTRON_BACKUP_MAX_SIZE:-53687091200}"`, "${ULTRON_BACKUP_BIND:?"},
	} {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range wants {
			if !strings.Contains(string(b), w) {
				t.Errorf("%s lacks %q", file, w)
			}
		}
	}
}

// A cancelled named container is removed by name: killing the docker CLI
// alone leaves `docker run --rm` running.
func TestCancelRemovesTheNamedContainer(t *testing.T) {
	d := t.TempDir()
	bin, calls := filepath.Join(d, "docker"), filepath.Join(d, "calls")
	write(t, bin, "#!/bin/sh\necho \"$*\" >> "+calls+"\n[ \"$1\" = run ] && exec sleep 20\nexit 0\n")
	if err := os.Chmod(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	name := RunName("dump")
	if !strings.HasPrefix(name, "ultron-backup-dump-") || name == RunName("dump") {
		t.Fatalf("name %q is not a unique per-run name", name)
	}
	// Cancel only once the fake has logged its run call: a fixed timeout can
	// fire before the shell starts, and then there is nothing to remove.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			if b, _ := os.ReadFile(calls); strings.Contains(string(b), " --name="+name+" ") {
				cancel()
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	start := time.Now()
	err := Runner{Docker: bin}.Run(ctx, Container{Name: name, Image: "img", Args: []string{"pg_dump"}}, io.Discard)
	if err == nil {
		t.Fatal("a cancelled run succeeded")
	}
	if el := time.Since(start); el > 4*time.Second {
		t.Fatalf("took %s", el)
	}
	b, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], " --name="+name+" ") || lines[1] != "rm -f "+name {
		t.Fatalf("docker calls: %q", lines)
	}
}

// A Keychain call that never answers fails at KeychainTimeout, whatever
// the caller's context.
func TestKeychainCallIsBounded(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "security")
	write(t, bin, "#!/bin/sh\nexec sleep 20\n")
	if err := os.Chmod(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	oldBin, oldTimeout := securityBin, KeychainTimeout
	securityBin, KeychainTimeout = bin, 300*time.Millisecond
	t.Cleanup(func() { securityBin, KeychainTimeout = oldBin, oldTimeout })
	start := time.Now()
	if _, err := KeychainSecrets(context.Background(), "svc", false); err == nil {
		t.Fatal("a hung Keychain call succeeded")
	}
	if el := time.Since(start); el > 4*time.Second {
		t.Fatalf("took %s", el)
	}
}
