package backup

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/migrations"
)

// BootRole is the role the brain runs as; the drill's schema check uses it,
// so a restore that lost the grants fails like a real boot would.
const BootRole = "ultron_app"

// DrillResult is what a restore proved.
type DrillResult struct {
	Tables, Rows int64
	Mismatch     []string // "schema.table want=N got=M"
}

// Drill restores the archive into a throwaway database on the same server,
// runs the brain's boot schema check against it, and compares every table's
// row count with the manifest. The scratch database is always dropped.
func Drill(ctx context.Context, r Runner, db DB, archive string, m Manifest) (res DrillResult, err error) {
	admin, err := db.connect(ctx, "")
	if err != nil {
		return res, err
	}
	defer admin.Close(context.Background())
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	scratch := "ultron_drill_" + hex.EncodeToString(b)
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+scratch); err != nil {
		return res, err
	}
	defer func() {
		if _, derr := admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+scratch+" WITH (FORCE)"); derr != nil && err == nil {
			err = fmt.Errorf("drop %s: %w", scratch, derr)
		}
	}()
	curl, err := ContainerURL(db.URL, scratch)
	if err != nil {
		return res, err
	}
	const in = "/drill/archive.dump"
	c := Container{Name: RunName("drill"), Image: PGImage, Mounts: []Mount{{Host: archive, Container: in}}, Secrets: db.secrets(), Args: RestoreArgs(curl, in)}
	if err := r.Run(ctx, c, nil); err != nil {
		return res, err
	}
	if err := bootCheck(ctx, db, scratch); err != nil {
		return res, fmt.Errorf("boot check: %w", err)
	}
	conn, err := db.connect(ctx, scratch)
	if err != nil {
		return res, err
	}
	defer conn.Close(context.Background())
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return res, err
	}
	defer tx.Rollback(context.Background())
	got, err := tableCounts(ctx, tx)
	if err != nil {
		return res, err
	}
	res.Mismatch = CompareCounts(m.Counts, got)
	for _, n := range got {
		res.Tables++
		res.Rows += n
	}
	return res, nil
}

func bootCheck(ctx context.Context, db DB, scratch string) error {
	cfg, err := pgxpool.ParseConfig(db.URL)
	if err != nil {
		return err
	}
	cfg.ConnConfig.Password = db.Password
	cfg.ConnConfig.Database = scratch
	cfg.ConnConfig.RuntimeParams["role"] = BootRole
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return err
	}
	defer pool.Close()
	return postgres.CheckSchema(ctx, pool, migrations.FS)
}

// CompareCounts names every table whose restored count differs from the
// manifest, including tables only one side has.
func CompareCounts(want, got map[string]int64) []string {
	var out []string
	keys := slices.Sorted(maps.Keys(want))
	for _, k := range keys {
		g, ok := got[k]
		switch {
		case !ok:
			out = append(out, k+" missing")
		case g != want[k]:
			out = append(out, fmt.Sprintf("%s want=%d got=%d", k, want[k], g))
		}
	}
	for _, k := range slices.Sorted(maps.Keys(got)) {
		if _, ok := want[k]; !ok {
			out = append(out, k+" unexpected")
		}
	}
	return out
}

// String is the one-line verdict.
func (d DrillResult) String() string {
	if len(d.Mismatch) == 0 {
		return fmt.Sprintf("drill ok: %d tables, %d rows, counts equal", d.Tables, d.Rows)
	}
	return fmt.Sprintf("drill FAILED: %d of %d tables differ: %s", len(d.Mismatch), d.Tables, strings.Join(d.Mismatch, "; "))
}
