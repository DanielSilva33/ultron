package postgres

import (
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io/fs"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const scramIterations = 4096

// SetRolePassword stores a SCRAM-SHA-256 verifier computed here, so the
// plaintext never reaches the server or its statement log.
func SetRolePassword(ctx context.Context, pool *pgxpool.Pool, role, password string) error {
	if password == "" {
		return fmt.Errorf("empty password for role %s", role)
	}
	v, err := scramVerifier(password, scramIterations)
	if err != nil {
		return err
	}
	// ALTER ROLE takes no bind parameters; the verifier is base64 plus "$:".
	_, err = pool.Exec(ctx, "ALTER ROLE "+pgx.Identifier{role}.Sanitize()+" PASSWORD '"+v+"'")
	return err
}

func scramVerifier(password string, iter int) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	salted, err := pbkdf2.Key(sha256.New, password, salt, iter, sha256.Size)
	if err != nil {
		return "", err
	}
	clientKey := hmacSHA256(salted, "Client Key")
	stored := sha256.Sum256(clientKey)
	serverKey := hmacSHA256(salted, "Server Key")
	b64 := base64.StdEncoding.EncodeToString
	return fmt.Sprintf("SCRAM-SHA-256$%d:%s$%s:%s", iter, b64(salt), b64(stored[:]), b64(serverKey)), nil
}

func hmacSHA256(key []byte, msg string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(msg))
	return m.Sum(nil)
}

// CheckSchema fails unless every embedded migration is applied unchanged.
// The brain runs as ultron_app, which cannot migrate.
func CheckSchema(ctx context.Context, pool *pgxpool.Pool, fsys fs.FS) error {
	ms, err := load(fsys)
	if err != nil {
		return err
	}
	done := map[int]string{}
	rows, err := pool.Query(ctx, `SELECT version, checksum FROM schema_migrations`)
	if err != nil {
		return fmt.Errorf("schema check (run `ultron migrate`): %w", err)
	}
	for rows.Next() {
		var v int
		var s string
		if err := rows.Scan(&v, &s); err != nil {
			rows.Close()
			return err
		}
		done[v] = s
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var pending []string
	for _, m := range ms {
		switch sum, ok := done[m.version]; {
		case !ok:
			pending = append(pending, m.name)
		case sum != m.sum:
			return fmt.Errorf("migration %s changed after it was applied", m.name)
		}
	}
	if len(pending) > 0 {
		return fmt.Errorf("pending migrations %s (run `ultron migrate`)", strings.Join(pending, ", "))
	}
	return nil
}

// Count is one line of `ultron doctor --counts`.
type Count struct {
	Name string
	N    int64
}

// Counts are the row counts and run counters a replay must leave unchanged.
func Counts(ctx context.Context, pool *pgxpool.Pool) ([]Count, error) {
	names := []string{"host", "project", "session", "agent_run", "run_event", "ingest_cursor",
		"tool_calls", "tool_failures", "tool_denied", "compactions", "runs_done", "api_usage"}
	vals := make([]int64, len(names))
	ptrs := make([]any, len(vals))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	err := pool.QueryRow(ctx, `SELECT
	(SELECT count(*) FROM host), (SELECT count(*) FROM project), (SELECT count(*) FROM session),
	(SELECT count(*) FROM agent_run), (SELECT count(*) FROM run_event), (SELECT count(*) FROM ingest_cursor),
	(SELECT coalesce(sum(tool_calls), 0) FROM agent_run), (SELECT coalesce(sum(tool_failures), 0) FROM agent_run),
	(SELECT coalesce(sum(tool_denied), 0) FROM agent_run),
	(SELECT coalesce(sum(compactions), 0) FROM agent_run), (SELECT count(*) FROM agent_run WHERE status = 'done'),
	(SELECT count(*) FROM api_usage)`).Scan(ptrs...)
	if err != nil {
		return nil, err
	}
	out := make([]Count, len(names))
	for i, n := range names {
		out[i] = Count{n, vals[i]}
	}
	return out, nil
}
