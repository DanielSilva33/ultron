package scratchdb_test

import (
	"context"
	"os"
	"testing"

	"github.com/DanielSilva33/ultron/internal/infra/scratchdb"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
)

// The gate's env names the test server and nothing else: pointed back at
// the live ultron-pg (port 5440 or its password file) this goes red before
// any connection is made.
func TestGateEnvNamesTheTestServer(t *testing.T) {
	url, pw := os.Getenv(scratchdb.EnvURL), os.Getenv(scratchdb.EnvPassword)
	if url == "" {
		t.Skip(scratchdb.EnvURL + " not set")
	}
	if err := scratchdb.Check(url, pw); err != nil {
		t.Fatal(err)
	}
	db := pgtest.New(t)
	var name string
	if err := db.Pool(t, "").QueryRow(context.Background(), "SHOW cluster_name").Scan(&name); err != nil || name != scratchdb.ClusterName {
		t.Fatalf("cluster_name %q, %v; want %s", name, err, scratchdb.ClusterName)
	}
}
