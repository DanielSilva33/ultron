package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/service/auth"
	"github.com/DanielSilva33/ultron/internal/service/memory"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	"github.com/DanielSilva33/ultron/internal/testutil/sessionid"
	httpapi "github.com/DanielSilva33/ultron/internal/transport/http"
	"github.com/DanielSilva33/ultron/migrations"
)

// ULT-22a Accept: an agent-token `remember` is refused with the operator
// file unreadable to the caller. The file holds the real operator token, so
// only its mode stands between the caller and the write; the caller's own
// agent token is refused by the brain. Then the journal checks of doctor.
func TestMemoryRememberNeedsTheOperator(t *testing.T) {
	ctx := context.Background()
	db := pgtest.New(t)
	if _, err := postgres.Migrate(ctx, db.Pool(t, ""), migrations.FS); err != nil {
		t.Fatal(err)
	}
	// The project row the projector makes from the hook's first event.
	if _, err := db.Pool(t, "").Exec(ctx, `INSERT INTO project (slug) VALUES ('Demo-App')`); err != nil {
		t.Fatal(err)
	}
	app := db.Pool(t, "ultron_app")
	opTok, _ := auth.Generate(domain.ClassOperator)
	agTok, _ := auth.Generate(domain.ClassAgent)
	authn, err := auth.NewAuthenticator(map[domain.Class]string{domain.ClassOperator: auth.Hash(opTok), domain.ClassAgent: auth.Hash(agTok)})
	if err != nil {
		t.Fatal(err)
	}
	memDir := t.TempDir()
	svc := &memory.Service{Store: postgres.Memory{Pool: app}, Dir: memDir}
	if err := svc.Open(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)
	srv := httptest.NewUnstartedServer(nil)
	srv.Start()
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	srv.Config.Handler = httpapi.NewRouter(httpapi.Deps{Log: slog.New(slog.NewJSONHandler(io.Discard, nil)), Auth: authn,
		DB: postgres.Pinger{Pool: app}, AllowedHosts: []string{u.Host}, AllowedOrigins: []string{srv.URL}, Memory: svc})

	bin := filepath.Join(t.TempDir(), "ultron")
	if out, err := exec.Command("go", "build", "-o", bin, "github.com/DanielSilva33/ultron/cmd/ultron").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	home := filepath.Join(t.TempDir(), "ultron")
	if err := config.WriteSecret(config.TokenPath(home, domain.ClassAgent), []byte(agTok+"\n")); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteTokenHashes(config.TokenHashesPath(home), map[domain.Class]string{domain.ClassOperator: auth.Hash(opTok), domain.ClassAgent: auth.Hash(agTok)}); err != nil {
		t.Fatal(err)
	}
	opFile := config.TokenPath(home, domain.ClassOperator)
	if err := os.WriteFile(opFile, []byte(opTok+"\n"), 0); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (int, string, string) {
		cmd := exec.Command(bin, args...)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "ULTRON_HOME=" + home,
			"ULTRON_BRAIN_URL=" + srv.URL, "ULTRON_MEMORY_DIR=" + memDir}
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		var ee *exec.ExitError
		if err != nil && !errors.As(err, &ee) {
			t.Fatal(err)
		}
		return cmd.ProcessState.ExitCode(), stdout.String(), stderr.String()
	}
	journalFile := filepath.Join(memDir, "journal", "*.jsonl")
	lines := func() int {
		n := 0
		names, _ := filepath.Glob(journalFile)
		for _, f := range names {
			b, _ := os.ReadFile(f)
			n += bytes.Count(b, []byte("\n"))
		}
		return n
	}
	const id = "mem_01JFA0000000000000000000AA"
	// A real work tree: the edge reads the file and the HEAD commit object,
	// the brain derives the sha and the anchor hash from them.
	repo, _ := filepath.EvalSymlinks(t.TempDir())
	gitc := func(args ...string) string {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", repo}, args...)...)
		c.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=Alice", "GIT_AUTHOR_EMAIL=alice@example.com", "GIT_COMMITTER_NAME=Alice", "GIT_COMMITTER_EMAIL=alice@example.com"}
		out, err := c.Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	readme := []byte("# Demo\n\nRun the gate.\n")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), readme, 0o600); err != nil {
		t.Fatal(err)
	}
	gitc("init", "-q")
	gitc("add", "README.md")
	gitc("commit", "-q", "-m", "init")
	head := gitc("rev-parse", "HEAD")
	readmeHash := sha256.Sum256(readme)
	session := sessionid.New()
	remember := []string{"memory", "remember", "--kind", "lesson", "--scope", "project:demo-app", "--title", "From the CLI",
		"--body", "Written through the operator verb.", "--run", session, "--source", filepath.Join(repo, "README.md") + ":L1-L3"}

	for _, args := range [][]string{remember, {"memory", "supersede", id, "--body", "x"}, {"memory", "forget", id},
		{"memory", "purge", id}, {"memory", "replay", "--force"}, {"memory", "export"}, {"memory", "import"}} {
		code, out, errOut := run(args...)
		if code == 0 || !strings.Contains(errOut, "memory "+args[1]+" needs the operator token") ||
			strings.Contains(out+errOut, opTok) || strings.Contains(errOut, "goroutine") {
			t.Errorf("%v with the operator file unreadable: exit %d\n%s%s", args[:2], code, out, errOut)
		}
	}
	// The token the caller can read is the agent's: the brain refuses it.
	agentClient := &brainclient.Client{BaseURL: srv.URL, Token: agTok}
	var se *brainclient.StatusError
	if _, err := agentClient.Remember(ctx, api.MemoryRequest{Kind: "lesson", Scope: "global", Title: "T", Body: "An agent write."}); !errors.As(err, &se) || se.Status != 403 {
		t.Errorf("remember with the agent token: %v", err)
	}
	if _, err := agentClient.MemoryAction(ctx, api.MemoryReplayPath, api.MemoryAction{Force: true}); !errors.As(err, &se) || se.Status != 403 {
		t.Errorf("replay with the agent token: %v", err)
	}
	if st := svc.Status(ctx); lines() != 0 || st.Rows != 0 || st.JournalSeq != 0 {
		t.Fatalf("a refused caller wrote: %d journal lines, %+v", lines(), st)
	}
	if code, out, errOut := run("memory", "status"); code != 0 || !strings.Contains(out, "state     ok") {
		t.Errorf("status with the agent token: exit %d\n%s%s", code, out, errOut)
	}

	// Anchor: the same command writes once the file is readable.
	if err := os.Chmod(opFile, 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := run(remember...)
	if code != 0 || !strings.HasPrefix(out, "mem_") || !strings.Contains(out, "unattested") || lines() != 1 {
		t.Fatalf("remember with the operator token: exit %d, %d lines\n%s%s", code, lines(), out, errOut)
	}
	rows, _ := postgres.Memory{Pool: app}.Dump(ctx)
	if len(rows) != 1 || rows[0].AuthorPrincipal != "class:operator" || rows[0].Attested || rows[0].SourceRunID != session[:8] ||
		rows[0].SourceRef != "README.md@"+head+":L1-L3" || rows[0].AnchorPath != "README.md" ||
		rows[0].AnchorHash != hex.EncodeToString(readmeHash[:]) {
		t.Fatalf("row: %+v (HEAD %s)", rows, head)
	}

	// ULT-22b1: propose and flag are agent verbs, from the agent token file.
	code, out, errOut = run("memory", "propose", "--kind", "lesson", "--scope", "project:Demo-App", "--title", "Proposed from the CLI",
		"--body", "An agent proposal through the edge.", "--run", sessionid.New(), "--source", filepath.Join(repo, "README.md"))
	if code != 0 || !strings.Contains(out, "proposed (quarantined, unattested") || lines() != 2 {
		t.Fatalf("propose with the agent token: exit %d, %d lines\n%s%s", code, lines(), out, errOut)
	}
	rows, _ = postgres.Memory{Pool: app}.Dump(ctx)
	if len(rows) != 2 || rows[1].Origin != "agent" || rows[1].Tier != "quarantined" || rows[1].Status != "proposed" ||
		rows[1].AuthorPrincipal != "class:agent" || rows[1].SourceRef != "README.md@"+head || rows[1].AnchorHash != hex.EncodeToString(readmeHash[:]) {
		t.Fatalf("proposal row: %+v", rows)
	}
	code, out, errOut = run("memory", "flag", rows[0].ID, "stale", "--note", "The gate moved.", "--project", "demo-app")
	if code != 0 || !strings.HasPrefix(out, "rev_") || lines() != 3 {
		t.Fatalf("flag with the agent token: exit %d, %d lines\n%s%s", code, lines(), out, errOut)
	}
	if code, out, errOut := run("memory", "propose", "--kind", "lesson", "--scope", "project:demo-app", "--title", "Env",
		"--body", "An env file as a source.", "--source", filepath.Join(repo, ".env")); code == 0 || !strings.Contains(errOut, "env file") || lines() != 3 {
		t.Errorf("propose with an env file source: exit %d\n%s%s", code, out, errOut)
	}
	if code, out, errOut := run("doctor", "--memory"); code != 0 || !strings.Contains(out, "memory ok") || !strings.Contains(out, "3 lines verified") {
		t.Errorf("doctor --memory on a sound journal: exit %d\n%s%s", code, out, errOut)
	}
	// A direct write moves no head: doctor replays the journal beside the
	// rows and names the first one that differs (ULT-22b2b, L4).
	if code, out, _ := run("doctor", "--memory"); code != 0 || !strings.Contains(out, "rows match a replay of the journal") {
		t.Errorf("doctor --memory: no row comparison: exit %d\n%s", code, out)
	}
	if _, err := app.Exec(ctx, `UPDATE memory SET tier = 'operator' WHERE id = $1 AND tier = 'record'`, rows[0].ID); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := run("doctor", "--memory"); code != 1 || !strings.Contains(errOut, "rows diverged from the journal, first at "+rows[0].ID+": tier") {
		t.Errorf("doctor --memory after a tier raised in SQL: exit %d\n%s%s", code, out, errOut)
	}
	if _, err := app.Exec(ctx, `UPDATE memory SET tier = 'record' WHERE id = $1 AND tier = 'operator'`, rows[0].ID); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := run("doctor", "--memory"); code != 0 || !strings.Contains(out, "memory ok") {
		t.Errorf("doctor --memory after the tier was put back: exit %d\n%s%s", code, out, errOut)
	}

	// Doctor reports a cut tail, then a journal shorter than the database.
	names, _ := filepath.Glob(journalFile)
	whole, _ := os.ReadFile(names[0])
	if err := os.Truncate(names[0], int64(len(whole)-20)); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := run("doctor", "--memory"); code != 1 || !strings.Contains(errOut, "truncated tail") {
		t.Errorf("doctor --memory on a torn tail: exit %d\n%s", code, errOut)
	}
	if err := os.Truncate(names[0], 0); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := run("doctor", "--memory"); code != 1 || !strings.Contains(errOut, "journal truncated: it ends at seq 0, the database is at seq 3") {
		t.Errorf("doctor --memory on a cut journal: exit %d\n%s", code, errOut)
	}
}
