package backup

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	"github.com/DanielSilva33/ultron/migrations"
)

func dockerRunner(t *testing.T) Runner {
	t.Helper()
	d, err := exec.LookPath("docker")
	if err != nil {
		t.Skip("docker not on PATH")
	}
	return Runner{Docker: d}
}

// resticBin is ULTRON_TEST_RESTIC, else restic on PATH.
func resticBin(t *testing.T) string {
	t.Helper()
	if b := os.Getenv("ULTRON_TEST_RESTIC"); b != "" {
		return b
	}
	b, err := exec.LookPath("restic")
	if err != nil {
		t.Skip("restic not installed (docs/operations.md#backup)")
	}
	return b
}

// realDir resolves the macOS /var -> /private/var link, so the bind mount
// and restic's recorded path agree.
func realDir(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (r Repo) lsLatest(t *testing.T, ctx context.Context) []string {
	t.Helper()
	var out bytes.Buffer
	if err := r.run(ctx, &out, []string{"ls", "--json", "latest"}); err != nil {
		t.Fatal(err)
	}
	var paths []string
	sc := bufio.NewScanner(&out)
	for sc.Scan() {
		var n struct {
			Path string `json:"path"`
		}
		if json.Unmarshal(sc.Bytes(), &n) == nil && n.Path != "" {
			paths = append(paths, n.Path)
		}
	}
	return paths
}

// The repository password reaches restic on fd 3 only; the rest-server
// password only in the child's environment.
func TestResticPasswordOnFD3(t *testing.T) {
	d := realDir(t)
	fake := filepath.Join(d, "restic")
	write(t, fake, "#!/bin/sh\nprintf 'pw=%s env=' \"$(cat /dev/fd/3)\"; env | sort | tr '\\n' ' '\n")
	if err := os.Chmod(fake, 0o700); err != nil {
		t.Fatal(err)
	}
	r := Repo{Bin: fake, Repository: "/r", RestUser: "mac-1", Host: "mac-1", CacheDir: filepath.Join(d, "c"),
		Secrets: Secrets{Password: "repo-" + "c4n4ry", RestPassword: "rest-" + "c4n4ry"}}
	var out bytes.Buffer
	if err := r.run(context.Background(), &out, []string{"snapshots"}); err != nil {
		t.Fatal(err)
	}
	pw, env, _ := strings.Cut(out.String(), " env=")
	if pw != "pw=repo-c4n4ry" || strings.Contains(env, "repo-c4n4ry") {
		t.Fatalf("repository password: %q, env %q", pw, env)
	}
	for _, want := range []string{"RESTIC_PASSWORD_FILE=/dev/fd/3", "RESTIC_REST_USERNAME=mac-1", "RESTIC_REST_PASSWORD=rest-c4n4ry", "RESTIC_REPOSITORY=/r"} {
		if !strings.Contains(env, want) {
			t.Fatalf("env lacks %s: %q", want, env)
		}
	}
	if strings.Contains(env, "RESTIC_PASSWORD=") || strings.Contains(env, "PGPASSWORD") {
		t.Fatalf("env carries a password variable: %q", env)
	}
	r.Secrets.Password = "two\nlines"
	if err := r.run(context.Background(), &out, []string{"snapshots"}); err == nil {
		t.Fatal("a multi-line password was accepted")
	}
}

// The real restic, on a local repository: no .env* or *.env file, in any
// case, at any depth is in the snapshot, the set's own excludes apply,
// everything else is there.
func TestResticSnapshotHoldsNoEnvFile(t *testing.T) {
	ctx := context.Background()
	root := realDir(t)
	src := filepath.Join(root, "src")
	for _, f := range []string{"keep.md", ".env", "sub/.env.local", "sub/deep/.env", ".envrc", ".ENV.prod", "x.env", "sub/app.qa.ENV",
		"sub/deep/notes.txt", "node_modules/x.js"} {
		write(t, filepath.Join(src, f), "body of "+f)
	}
	write(t, filepath.Join(root, "home", "config.json"), "{}")
	r := Repo{Bin: resticBin(t), Repository: filepath.Join(root, "repo"), Host: "mac-1", Home: filepath.Join(root, "home"),
		CacheDir: filepath.Join(root, "cache"), Secrets: Secrets{Password: "test-repo-password"}}
	if err := r.Init(ctx); err != nil {
		t.Fatal(err)
	}
	sum, err := r.Backup(ctx, "files", []string{"node_modules"}, []string{src})
	if err != nil {
		t.Fatal(err)
	}
	if sum.SnapshotID == "" || sum.FilesNew != 2 {
		t.Fatalf("summary %+v, want 2 new files", sum)
	}
	got := map[string]bool{}
	for _, p := range r.lsLatest(t, ctx) {
		got[p] = true
		if b := strings.ToLower(filepath.Base(p)); strings.HasPrefix(b, ".env") || strings.HasSuffix(b, ".env") || strings.Contains(p, "node_modules") {
			t.Errorf("snapshot holds %s", strings.TrimPrefix(p, src))
		}
	}
	for _, f := range []string{"keep.md", "sub/deep/notes.txt"} {
		if !got[filepath.Join(src, f)] {
			t.Errorf("snapshot lacks %s", f)
		}
	}
	snaps, err := r.Snapshots(ctx)
	if err != nil || len(snaps) != 1 || LatestBySet(snaps)["files"].ID != sum.SnapshotID {
		t.Fatalf("snapshots %+v, %v", snaps, err)
	}
}

// A set at or above ULTRON_HOME never ships its tokens or pg passwords, with
// the home given as resolved or through a symlink, the set reaching it
// through yet another symlink, or a password hardlinked out of the home.
func TestResticSnapshotHoldsNoUltronSecrets(t *testing.T) {
	ctx := context.Background()
	root := realDir(t)
	if err := os.MkdirAll(filepath.Join(root, "real"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, l := range []string{"link", "other"} {
		if err := os.Symlink(filepath.Join(root, "real"), filepath.Join(root, l)); err != nil {
			t.Fatal(err)
		}
	}
	home := filepath.Join(root, "real", "cfg", "ultron")
	secrets := []string{"tokens/hook", "tokens/read", "pg_password", "pg_app_password", "pg_ro_password"}
	kept := []string{"spool/a.jsonl", "config.json", "pg-notes.md"}
	for _, f := range append(kept, secrets...) {
		write(t, filepath.Join(home, f), "body of "+f)
	}
	if err := os.MkdirAll(filepath.Join(root, "real", "cfg", "stash"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(home, "pg_password"), filepath.Join(root, "real", "cfg", "stash", "pg_password")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, home, set string }{
		{"resolved", home, filepath.Join(root, "real", "cfg")},
		{"symlinked", filepath.Join(root, "link", "cfg", "ultron"), filepath.Join(root, "real", "cfg")},
		{"set through another link", home, filepath.Join(root, "other", "cfg")},
	} {
		r := Repo{Bin: resticBin(t), Repository: filepath.Join(root, "repo-"+strings.ReplaceAll(c.name, " ", "-")), Host: "mac-1", Home: c.home,
			CacheDir: filepath.Join(root, "cache"), Secrets: Secrets{Password: "test-repo-password"}}
		if err := r.Init(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Backup(ctx, "cfg", nil, []string{c.set}); err != nil {
			t.Fatal(err)
		}
		got := map[string]bool{}
		for _, p := range r.lsLatest(t, ctx) {
			got[strings.TrimPrefix(p, filepath.Join(c.set, "ultron")+"/")] = true
			if strings.HasPrefix(filepath.Base(p), "pg_") && strings.Contains(filepath.Base(p), "password") {
				t.Errorf("%s: snapshot holds %s", c.name, strings.TrimPrefix(p, root))
			}
		}
		for _, f := range append(secrets, "tokens") {
			if got[f] {
				t.Errorf("%s: snapshot holds %s", c.name, f)
			}
		}
		for _, f := range kept {
			if !got[f] {
				t.Errorf("%s: snapshot lacks %s", c.name, f)
			}
		}
	}
}

// rest-server with --append-only and --max-size, as deploy/homelab/compose.yaml
// runs it: the client can write snapshots but cannot forget one, and a
// snapshot over the quota fails.
func TestAppendOnlyRestServerRefusesForget(t *testing.T) {
	ctx := context.Background()
	run := dockerRunner(t)
	bin := resticBin(t)
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	name := "restbk-test-" + hex.EncodeToString(b)
	// Docker picks the host port: a port taken from a closed Go listener can
	// be grabbed by another process before docker binds it.
	out, err := exec.Command(run.Docker, "run", "-d", "--rm", "--name", name, "-p", "127.0.0.1::8000",
		"-e", "DISABLE_AUTHENTICATION=1", "-e", "OPTIONS=--append-only --max-size 1048576", RestServerImage).CombinedOutput()
	if err != nil {
		t.Fatalf("start rest-server: %v: %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command(run.Docker, "rm", "-f", name).Run() })
	pout, err := exec.Command(run.Docker, "port", name, "8000/tcp").Output()
	if err != nil {
		t.Fatalf("docker port: %v", err)
	}
	_, ps, err := net.SplitHostPort(strings.TrimSpace(strings.Split(string(pout), "\n")[0]))
	if err != nil {
		t.Fatalf("docker port %q: %v", pout, err)
	}
	port, err := strconv.Atoi(ps)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/", port))
		if err == nil {
			resp.Body.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("rest-server not up: %v", err)
		}
		time.Sleep(200 * time.Millisecond)
	}
	root := realDir(t)
	write(t, filepath.Join(root, "src", "a.md"), "a")
	write(t, filepath.Join(root, "home", "config.json"), "{}")
	r := Repo{Bin: bin, Repository: fmt.Sprintf("rest:http://127.0.0.1:%d/mac-1/", port), Host: "mac-1", Home: filepath.Join(root, "home"),
		CacheDir: filepath.Join(root, "cache"), Secrets: Secrets{Password: "test-repo-password"}}
	if err := r.Init(ctx); err != nil {
		t.Fatal(err)
	}
	sum, err := r.Backup(ctx, "files", nil, []string{filepath.Join(root, "src")})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.run(ctx, nil, []string{"forget", sum.SnapshotID}); err == nil {
		t.Fatal("forget succeeded on an append-only repository")
	}
	if snaps, err := r.Snapshots(ctx); err != nil || len(snaps) != 1 {
		t.Fatalf("after forget: %d snapshots, %v", len(snaps), err)
	}
	big := make([]byte, 2<<20)
	_, _ = rand.Read(big)
	write(t, filepath.Join(root, "big", "b.bin"), string(big))
	qctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	if _, err := r.Backup(qctx, "big", nil, []string{filepath.Join(root, "big")}); err == nil || qctx.Err() != nil {
		t.Fatalf("a snapshot over --max-size: err %v, ctx %v", err, qctx.Err())
	}
}

func testDB(t *testing.T) DB {
	t.Helper()
	db := pgtest.New(t)
	var pw string
	if f := os.Getenv("ULTRON_TEST_DATABASE_PASSWORD_FILE"); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		pw = strings.TrimSpace(string(b))
	}
	pool := db.Pool(t, "")
	ctx := context.Background()
	if _, err := postgres.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO project (slug, root_path, tier) VALUES ('p', '/x/p', 'full'), ('q', '/x/q', 'standard')`,
		`INSERT INTO host (id, name, kind) VALUES ('h', 'h', 'mac')`,
		`CREATE TABLE tool_output_demo (id int PRIMARY KEY, body text)`,
		`GRANT SELECT ON tool_output_demo TO ultron_app`,
		`INSERT INTO tool_output_demo SELECT g, 'raw ' || g FROM generate_series(1, 5) g`,
	} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	pool.Close()
	return DB{URL: db.URL, Password: pw}
}

// The dump leaves raw tool output's data out, keeps its table, and the drill
// restores it with every count equal; a manifest that disagrees fails it.
func TestDumpThenDrill(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	run := dockerRunner(t)
	dir := realDir(t)
	d, err := TakeDump(ctx, run, db, dir, time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(d.Path) != "ultron-20261201T100000Z.dump" || d.Bytes == 0 {
		t.Fatalf("dump %+v", d)
	}
	if d.Manifest.Counts["public.project"] != 2 || d.Manifest.Counts["public.host"] != 1 {
		t.Fatalf("manifest counts %v", d.Manifest.Counts)
	}
	if _, ok := d.Manifest.Counts["public.tool_output_demo"]; ok {
		t.Fatal("the manifest counts a raw table")
	}
	var toc bytes.Buffer
	if err := run.Run(ctx, Container{Image: PGImage, Mounts: []Mount{{Host: d.Path}}, Args: []string{"pg_restore", "--list", d.Path}}, &toc); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(toc.String(), "TABLE DATA public project") || !strings.Contains(toc.String(), "TABLE public tool_output_demo") {
		t.Fatalf("dump lacks project data or the tool_output_demo table:\n%s", toc.String())
	}
	if strings.Contains(toc.String(), "TABLE DATA public tool_output_demo") {
		t.Fatal("dump carries tool_output_demo data")
	}
	m, err := ReadManifest(d.ManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	res, err := Drill(ctx, run, db, d.Path, m)
	if err != nil || len(res.Mismatch) != 0 || res.Rows < 3 {
		t.Fatalf("drill %v, %v", res, err)
	}
	m.Counts["public.project"] = 3
	res, err = Drill(ctx, run, db, d.Path, m)
	if err != nil || len(res.Mismatch) != 1 || res.Mismatch[0] != "public.project want=3 got=2" {
		t.Fatalf("drill on a wrong manifest: %v, %v", res, err)
	}
	conn, err := db.connect(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var left int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM pg_database WHERE datname LIKE 'ultron\_drill\_%'`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d scratch databases left, %v", left, err)
	}
}

// A restore that loses the brain's grants fails the boot check, like a boot.
func TestDrillBootCheckRunsAsTheBrainRole(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	run := dockerRunner(t)
	conn, err := db.connect(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `REVOKE SELECT ON schema_migrations FROM ultron_app`); err != nil {
		t.Fatal(err)
	}
	conn.Close(ctx)
	d, err := TakeDump(ctx, run, db, realDir(t), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Drill(ctx, run, db, d.Path, d.Manifest); err == nil || !strings.Contains(err.Error(), "boot check") {
		t.Fatalf("drill = %v, want a boot check failure", err)
	}
}

// A cancelled drill removes its pg_restore container by name: killing the
// docker CLI alone leaves `docker run --rm` restoring into the scratch
// database. The docker binary is a fake, so only Postgres is needed.
func TestDrillCancelRemovesTheNamedContainer(t *testing.T) {
	db := testDB(t)
	d := t.TempDir()
	bin, calls := filepath.Join(d, "docker"), filepath.Join(d, "calls")
	write(t, bin, "#!/bin/sh\necho \"$*\" >> "+calls+"\n[ \"$1\" = run ] && exec sleep 20\nexit 0\n")
	if err := os.Chmod(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			if b, _ := os.ReadFile(calls); strings.Contains(string(b), "run ") {
				cancel()
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	if _, err := Drill(ctx, Runner{Docker: bin}, db, filepath.Join(d, "a.dump"), Manifest{}); err == nil {
		t.Fatal("a cancelled drill succeeded")
	}
	b, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	name := lastName(lines[0])
	if len(lines) != 2 || !strings.HasPrefix(name, "ultron-backup-drill-") || lines[1] != "rm -f "+name {
		t.Fatalf("docker calls: %q", lines)
	}
}

func lastName(run string) string {
	for _, f := range strings.Fields(run) {
		if strings.HasPrefix(f, "--name=") {
			return strings.TrimPrefix(f, "--name=")
		}
	}
	return ""
}
