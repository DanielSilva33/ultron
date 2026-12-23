package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	neturl "net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// RawPrefix names the tables whose data no dump carries: raw tool output is
// large, re-derivable from nothing and not worth an off-device copy.
const RawPrefix = "tool_output"

// DB is the database to dump, reached as a superuser.
type DB struct {
	URL      string // no password
	Password string
}

func (d DB) connect(ctx context.Context, dbname string) (*pgx.Conn, error) {
	cfg, err := pgx.ParseConfig(d.URL)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}
	cfg.Password = d.Password
	if dbname != "" {
		cfg.Database = dbname
	}
	cfg.RuntimeParams["application_name"] = "ultron-backup"
	return pgx.ConnectConfig(ctx, cfg)
}

func (d DB) secrets() []Secret {
	if d.Password == "" {
		return nil
	}
	return []Secret{{"PGPASSWORD", d.Password}}
}

// ContainerURL is the URL a pg tool container uses: no password, and a
// loopback host becomes the Docker host.
func ContainerURL(raw, dbname string) (string, error) {
	u, err := neturl.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("parse database url: %w", err)
	}
	if u.User != nil {
		u.User = neturl.User(u.User.Username())
	}
	switch h := u.Hostname(); {
	case h == "localhost" || net.ParseIP(h) != nil && net.ParseIP(h).IsLoopback():
		u.Host = net.JoinHostPort("host.docker.internal", or(u.Port(), "5432"))
	}
	if dbname != "" {
		u.Path = "/" + dbname
	}
	return u.String(), nil
}

// DumpArgs is the pg_dump command line: custom format, uncompressed so restic
// deduplicates consecutive dumps (its repository compresses), raw tables
// schema-only, and the exported snapshot the row counts were taken in.
func DumpArgs(containerURL, snapshot string) []string {
	return []string{"pg_dump", "--format=custom", "--compress=0", "--no-password",
		"--exclude-table-data=" + RawPrefix + "*", "--snapshot=" + snapshot, "--dbname=" + containerURL}
}

// RestoreArgs is the pg_restore command line of the drill.
func RestoreArgs(containerURL, archive string) []string {
	return []string{"pg_restore", "--exit-on-error", "--no-owner", "--no-password", "--dbname=" + containerURL, archive}
}

// Manifest sits next to each dump: the row counts of the snapshot it holds.
type Manifest struct {
	Dump    string           `json:"dump"`
	TakenAt time.Time        `json:"taken_at"`
	Counts  map[string]int64 `json:"counts"` // schema.table, raw tables left out
}

// Dump is one pg_dump run: the archive path, its manifest and its size.
type Dump struct {
	Path, ManifestPath string
	Bytes              int64
	Manifest           Manifest
}

const dumpPrefix, dumpExt = "ultron-", ".dump"

// TakeDump writes <dir>/ultron-<UTC>.dump and its .json manifest. The counts
// and pg_dump read one exported snapshot, so the drill can demand equality.
func TakeDump(ctx context.Context, r Runner, db DB, dir string, now time.Time) (Dump, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Dump{}, err
	}
	curl, err := ContainerURL(db.URL, "")
	if err != nil {
		return Dump{}, err
	}
	conn, err := db.connect(ctx, "")
	if err != nil {
		return Dump{}, err
	}
	defer conn.Close(context.Background())
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return Dump{}, err
	}
	defer tx.Rollback(context.Background())
	var snap string
	if err := tx.QueryRow(ctx, `SELECT pg_export_snapshot()`).Scan(&snap); err != nil {
		return Dump{}, err
	}
	counts, err := tableCounts(ctx, tx)
	if err != nil {
		return Dump{}, err
	}
	name := dumpPrefix + now.UTC().Format("20060102T150405Z") + dumpExt
	d := Dump{Path: filepath.Join(dir, name), ManifestPath: filepath.Join(dir, strings.TrimSuffix(name, dumpExt)+".json"),
		Manifest: Manifest{Dump: name, TakenAt: now.UTC(), Counts: counts}}
	if d.Bytes, err = writeFile(d.Path, func(f *os.File) error {
		return r.Run(ctx, Container{Name: RunName("dump"), Image: PGImage, Secrets: db.secrets(), Args: DumpArgs(curl, snap)}, f)
	}); err != nil {
		return Dump{}, err
	}
	b, err := json.MarshalIndent(d.Manifest, "", "  ")
	if err != nil {
		return Dump{}, err
	}
	if err := config.WriteSecret(d.ManifestPath, append(b, '\n')); err != nil {
		return Dump{}, err
	}
	return d, tx.Commit(ctx)
}

// writeFile fills path through a 0600 temp file, fsynced and renamed, so a
// failed run never leaves a truncated archive under the final name.
func writeFile(path string, fill func(*os.File) error) (n int64, err error) {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return 0, err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(f.Name())
		}
	}()
	if err = f.Chmod(0o600); err == nil {
		err = fill(f)
	}
	if err == nil {
		err = f.Sync()
	}
	if st, serr := f.Stat(); err == nil && serr == nil {
		n = st.Size()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n == 0 {
		err = errors.New("empty output")
	}
	if err != nil {
		return 0, err
	}
	return n, os.Rename(f.Name(), path)
}

// tableCounts counts every user table but the raw ones, whose data no dump
// carries.
func tableCounts(ctx context.Context, q pgx.Tx) (map[string]int64, error) {
	rows, err := q.Query(ctx, `
		SELECT n.nspname, c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind IN ('r', 'p') AND n.nspname NOT IN ('pg_catalog', 'information_schema')
		  AND n.nspname NOT LIKE 'pg\_toast%' AND n.nspname NOT LIKE 'pg\_temp%'`)
	if err != nil {
		return nil, err
	}
	names, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) ([2]string, error) {
		var t [2]string
		return t, r.Scan(&t[0], &t[1])
	})
	if err != nil {
		return nil, err
	}
	counts := map[string]int64{}
	for _, t := range names {
		if strings.HasPrefix(t[1], RawPrefix) {
			continue
		}
		var n int64
		if err := q.QueryRow(ctx, `SELECT count(*) FROM `+pgx.Identifier{t[0], t[1]}.Sanitize()).Scan(&n); err != nil {
			return nil, err
		}
		counts[t[0]+"."+t[1]] = n
	}
	return counts, nil
}

// LocalDumps lists the archives in dir that have a manifest, newest first.
func LocalDumps(dir string) ([]string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		n := e.Name()
		if !e.Type().IsRegular() || !strings.HasPrefix(n, dumpPrefix) || !strings.HasSuffix(n, dumpExt) {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, manifestName(n))); err == nil {
			out = append(out, filepath.Join(dir, n))
		}
	}
	slices.Sort(out)
	slices.Reverse(out)
	return out, nil
}

// PruneDumps keeps the newest keep archives (with their manifests) and
// removes the rest, plus any leftover temp file of a failed run.
func PruneDumps(dir string, keep int) (removed int, err error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return 0, err
	}
	var dumps []string
	for _, e := range ents {
		n := e.Name()
		switch {
		case strings.HasPrefix(n, "."+dumpPrefix) && strings.Contains(n, ".tmp-"):
			err = errors.Join(err, os.Remove(filepath.Join(dir, n)))
		case strings.HasPrefix(n, dumpPrefix) && strings.HasSuffix(n, dumpExt):
			dumps = append(dumps, n)
		}
	}
	slices.Sort(dumps)
	for len(dumps) > keep {
		n := dumps[0]
		dumps = dumps[1:]
		err = errors.Join(err, os.Remove(filepath.Join(dir, n)), ignoreMissing(os.Remove(filepath.Join(dir, manifestName(n)))))
		removed++
	}
	return removed, err
}

func manifestName(dump string) string { return strings.TrimSuffix(dump, dumpExt) + ".json" }

func ignoreMissing(err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// ReadManifest reads a dump's manifest.
func ReadManifest(path string) (Manifest, error) {
	var m Manifest
	b, err := os.ReadFile(path)
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	if len(m.Counts) == 0 {
		return m, fmt.Errorf("%s: no row counts", filepath.Base(path))
	}
	return m, nil
}

// ManifestPath is the manifest of a dump archive.
func ManifestPath(dump string) string {
	return filepath.Join(filepath.Dir(dump), manifestName(filepath.Base(dump)))
}
