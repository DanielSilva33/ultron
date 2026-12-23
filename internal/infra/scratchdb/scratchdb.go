// Package scratchdb creates and drops throwaway databases on the test
// server utest-pg (deploy/test-pg.compose.yaml), for tests (pgtest) and the
// eval lexical leg. It never touches the server URL's own database, and it
// refuses the live ultron-pg by port, by password file and by cluster_name.
package scratchdb

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	neturl "net/url"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// The scratch server: a superuser URL on utest-pg and its password file.
const (
	EnvURL      = "ULTRON_TEST_DATABASE_URL"
	EnvPassword = "ULTRON_TEST_DATABASE_PASSWORD_FILE"

	TestPort    = "5441"
	ClusterName = "utest-pg"
)

var (
	ErrNotScratchServer = errors.New(EnvURL + " must target the test server utest-pg on 127.0.0.1:" + TestPort + " (scripts/test-pg.sh up)")
	ErrLiveServer       = errors.New(EnvURL + " names the port of a live ultron-pg: tests run on utest-pg, 127.0.0.1:" + TestPort)
	ErrLivePassword     = errors.New(EnvPassword + " is a live Ultron secret: use the test server's own password file")
	ErrNotTestServer    = errors.New("scratchdb: the server is not utest-pg")
)

// CheckURL takes only utest-pg's loopback port. A query parameter that could
// redirect the connection (host, port, service) is refused too.
func CheckURL(raw string) error {
	u, err := neturl.Parse(raw)
	if err != nil || u.Scheme != "postgres" && u.Scheme != "postgresql" {
		return ErrNotScratchServer
	}
	if slices.Contains(livePorts(), u.Port()) {
		return ErrLiveServer
	}
	q := u.Query()
	for _, k := range []string{"host", "hostaddr", "port", "service", "servicefile"} {
		if q.Has(k) {
			return ErrNotScratchServer
		}
	}
	switch u.Hostname() {
	case "127.0.0.1", "::1", "localhost":
	default:
		return ErrNotScratchServer
	}
	if u.Port() != TestPort {
		return ErrNotScratchServer
	}
	return nil
}

// livePorts are the default database port and the ones the live homes name. A
// config that cannot be read, as in the fence, adds none: cluster_name still
// tells the servers apart.
func livePorts() []string {
	ports := []string{strconv.Itoa(config.DefaultPlace.PostgresPort)}
	for _, h := range liveHomes() {
		if p, err := config.LoadPlace(h); err == nil {
			ports = append(ports, strconv.Itoa(p.PostgresPort))
		}
	}
	return ports
}

// CheckPasswordFile refuses a file inside a live Ultron home (ULTRON_HOME,
// $HOME/.config/ultron, the account's own home/.config/ultron), or the same
// file as a live password, whatever symlink or hard link names it.
func CheckPasswordFile(path string) error {
	if path == "" {
		return nil
	}
	var homes, secrets []os.FileInfo
	for _, h := range liveHomes() {
		if fi, err := os.Stat(h); err == nil {
			homes = append(homes, fi)
		}
		for _, n := range []string{"pg_password", "pg_app_password", "pg_ro_password"} {
			if fi, err := os.Stat(filepath.Join(h, n)); err == nil {
				secrets = append(secrets, fi)
			}
		}
	}
	p, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	if fi, err := os.Stat(p); err == nil {
		for _, s := range secrets {
			if os.SameFile(fi, s) {
				return ErrLivePassword
			}
		}
	}
	// SameFile, not a path prefix: firmlinks and symlinked parents.
	for dir := filepath.Dir(p); ; dir = filepath.Dir(dir) {
		if fi, err := os.Stat(dir); err == nil {
			for _, h := range homes {
				if os.SameFile(fi, h) {
					return ErrLivePassword
				}
			}
		}
		if filepath.Dir(dir) == dir {
			return nil
		}
	}
}

func liveHomes() []string {
	var hs []string
	if h := os.Getenv("ULTRON_HOME"); h != "" {
		hs = append(hs, h)
	}
	if h, err := os.UserHomeDir(); err == nil {
		hs = append(hs, filepath.Join(h, ".config", "ultron"))
	}
	if u, err := user.Current(); err == nil && u.HomeDir != "" {
		hs = append(hs, filepath.Join(u.HomeDir, ".config", "ultron"))
	}
	return hs
}

// Check runs CheckURL, then CheckPasswordFile.
func Check(url, passwordFile string) error {
	if err := CheckURL(url); err != nil {
		return err
	}
	return CheckPasswordFile(passwordFile)
}

// Execer is a superuser connection to the server serverURL names.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// DB is one scratch database: Name is prefix + 8 hex chars, URL is the
// server URL with its path set to Name.
type DB struct {
	Name string
	URL  string
}

// checkServer raises unless the server's cluster_name is want.
func checkServer(ctx context.Context, admin Execer, want string) error {
	_, err := admin.Exec(ctx, `DO $$ BEGIN
	IF current_setting('cluster_name') <> '`+want+`' THEN
		RAISE EXCEPTION 'cluster_name is "%"', current_setting('cluster_name');
	END IF;
END $$`)
	if pe, ok := errors.AsType[*pgconn.PgError](err); ok && pe.Code == "P0001" { // raise_exception
		return fmt.Errorf("%w: %s", ErrNotTestServer, pe.Message)
	}
	return err
}

// Create first asks the server its cluster_name: a port forward or a
// stray URL cannot make it create a database on another server.
func Create(ctx context.Context, admin Execer, serverURL, prefix string) (DB, error) {
	u, err := neturl.Parse(serverURL)
	if err != nil {
		return DB{}, err
	}
	if err := checkServer(ctx, admin, ClusterName); err != nil {
		return DB{}, err
	}
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	name := prefix + hex.EncodeToString(b)
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		return DB{}, err
	}
	u.Path = "/" + name
	return DB{Name: name, URL: u.String()}, nil
}

// Drop forces out any session still connected.
func (d DB) Drop(ctx context.Context, admin Execer) error {
	_, err := admin.Exec(ctx, "DROP DATABASE IF EXISTS "+d.Name+" WITH (FORCE)")
	return err
}
