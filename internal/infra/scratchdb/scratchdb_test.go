package scratchdb

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// A home may give its live database any port, the test server's too.
func TestCheckURLReadsThePortsOfTheHomes(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ULTRON_HOME", home)
	const url = "postgres://ultron@127.0.0.1:5441/ultron?sslmode=disable"
	for block, want := range map[string]error{`{"postgres_port": 5441}`: ErrLiveServer, `{"postgres_port": 5540}`: nil, `{"prot": 1}`: nil} {
		if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(`{"brain": `+block+`}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := CheckURL(url); !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", block, err, want)
		}
	}
}

func TestCheckURLTakesOnlyTheTestServer(t *testing.T) {
	for _, ok := range []string{
		"postgres://ultron@127.0.0.1:5441/ultron?sslmode=disable",
		"postgresql://ultron@localhost:5441/ultron",
		"postgres://ultron@[::1]:5441/ultron",
	} {
		if err := CheckURL(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, live := range []string{
		"postgres://ultron@127.0.0.1:5440/ultron?sslmode=disable",
		"postgres://ultron@localhost:5440/x",
		"postgres://ultron@127.0.0.1:5441,127.0.0.1:5440/ultron",
	} {
		if err := CheckURL(live); !errors.Is(err, ErrLiveServer) {
			t.Errorf("%s: %v, want ErrLiveServer", live, err)
		}
	}
	for _, bad := range []string{
		"",
		"postgres://ultron@127.0.0.1:5432/x",
		"postgres://ultron@127.0.0.1/x",
		"postgres://ultron@10.0.0.2:5441/x",
		"postgres://ultron@host.docker.internal:5441/x",
		"postgres://ultron@127.0.0.1:5440,127.0.0.1:5441/ultron",
		"postgres://ultron@127.0.0.1:5441/x?port=5440",
		"postgres://ultron@127.0.0.1:5441/x?host=10.0.0.2",
		"postgres://ultron@127.0.0.1:5441/x?hostaddr=10.0.0.2",
		"postgres://ultron@127.0.0.1:5441/x?service=live",
		"mysql://ultron@127.0.0.1:5441/x",
		"host=127.0.0.1 port=5441",
	} {
		if err := CheckURL(bad); err == nil {
			t.Errorf("%q: accepted", bad)
		}
	}
}

func TestCheckPasswordFileRefusesLiveSecrets(t *testing.T) {
	write := func(p string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("pw\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	home := t.TempDir()
	t.Setenv("ULTRON_HOME", home)
	live := write(filepath.Join(home, "pg_password"))
	elsewhere := t.TempDir()
	link := filepath.Join(elsewhere, "symlinked")
	if err := os.Symlink(live, link); err != nil {
		t.Fatal(err)
	}
	hard := filepath.Join(elsewhere, "hardlinked")
	if err := os.Link(live, hard); err != nil {
		t.Fatal(err)
	}
	dirLink := filepath.Join(elsewhere, "home")
	if err := os.Symlink(home, dirLink); err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]string{
		"live password":           live,
		"any file in the home":    write(filepath.Join(home, "sub", "test_pw")),
		"symlink to it":           link,
		"hard link to it":         hard,
		"through a symlinked dir": filepath.Join(dirLink, "pg_password"),
	} {
		if err := CheckPasswordFile(p); !errors.Is(err, ErrLivePassword) {
			t.Errorf("%s: %v, want ErrLivePassword", name, err)
		}
	}
	for name, p := range map[string]string{
		"own file": write(filepath.Join(elsewhere, "utest", "password")),
		"unset":    "",
	} {
		if err := CheckPasswordFile(p); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}

	// No ULTRON_HOME: the default home under HOME is live too.
	h := t.TempDir()
	t.Setenv("ULTRON_HOME", "")
	t.Setenv("HOME", h)
	if err := CheckPasswordFile(write(filepath.Join(h, ".config", "ultron", "pg_password"))); !errors.Is(err, ErrLivePassword) {
		t.Errorf("default home: %v, want ErrLivePassword", err)
	}
}

type fakeServer struct {
	cluster string
	sqls    []string
}

func (f *fakeServer) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	f.sqls = append(f.sqls, sql)
	if strings.HasPrefix(sql, "DO ") && f.cluster != ClusterName {
		return pgconn.CommandTag{}, &pgconn.PgError{Code: "P0001", Message: `cluster_name is "` + f.cluster + `"`}
	}
	return pgconn.CommandTag{}, nil
}

func TestCreateAsksTheServerWhoItIs(t *testing.T) {
	url := "postgres://ultron@127.0.0.1:5441/ultron"
	live := &fakeServer{cluster: ""}
	if _, err := Create(context.Background(), live, url, "ultron_test_"); !errors.Is(err, ErrNotTestServer) {
		t.Fatalf("live cluster: %v, want ErrNotTestServer", err)
	}
	if len(live.sqls) != 1 {
		t.Fatalf("ran %q after the identity check failed", live.sqls[1:])
	}
	test := &fakeServer{cluster: ClusterName}
	db, err := Create(context.Background(), test, url, "ultron_test_")
	if err != nil || !strings.HasPrefix(db.Name, "ultron_test_") || len(test.sqls) != 2 || test.sqls[1] != "CREATE DATABASE "+db.Name {
		t.Fatalf("test cluster: %+v %v %q", db, err, test.sqls)
	}
}

// The identity check on a real server: utest-pg passes as itself and is
// refused under any other name.
func TestCheckServerReadsTheRealClusterName(t *testing.T) {
	url, pwFile := os.Getenv(EnvURL), os.Getenv(EnvPassword)
	if url == "" {
		t.Skip(EnvURL + " not set")
	}
	if err := Check(url, pwFile); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	if pwFile != "" {
		b, err := os.ReadFile(pwFile)
		if err != nil {
			t.Fatal(err)
		}
		cfg.Password = strings.TrimSpace(string(b))
	}
	ctx := context.Background()
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if err := checkServer(ctx, conn, ClusterName); err != nil {
		t.Fatalf("utest-pg as itself: %v", err)
	}
	if err := checkServer(ctx, conn, "ultron-pg"); !errors.Is(err, ErrNotTestServer) {
		t.Fatalf("utest-pg as another server: %v, want ErrNotTestServer", err)
	}
}
