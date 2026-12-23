package e2e

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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
	httpapi "github.com/DanielSilva33/ultron/internal/transport/http"
	"github.com/DanielSilva33/ultron/migrations"
)

var memIDRe = regexp.MustCompile(`mem_[0-9A-Z]{26}`)

// ULT-22b2a Accept, end to end (real binary, real brain routes, real
// Postgres): the inbox verbs are the operator's alone, a promotion made
// with the bearer token is stored unattested and listed, no flag or tier
// reaches shared or global, and a link the proposer chose is never followed.
func TestMemoryInboxIsTheOperators(t *testing.T) {
	ctx := context.Background()
	db := pgtest.New(t)
	if _, err := postgres.Migrate(ctx, db.Pool(t, ""), migrations.FS); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool(t, "").Exec(ctx, `INSERT INTO project (slug) VALUES ('Demo-App')`); err != nil {
		t.Fatal(err)
	}
	app := db.Pool(t, "ultron_app")
	opTok, _ := auth.Generate(domain.ClassOperator)
	agTok, _ := auth.Generate(domain.ClassAgent)
	hashes := map[domain.Class]string{domain.ClassOperator: auth.Hash(opTok), domain.ClassAgent: auth.Hash(agTok)}
	authn, err := auth.NewAuthenticator(hashes)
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
	if err := config.WriteTokenHashes(config.TokenHashesPath(home), hashes); err != nil {
		t.Fatal(err)
	}
	// The only token an agent could put in the operator's file is its own.
	opFile := config.TokenPath(home, domain.ClassOperator)
	if err := os.WriteFile(opFile, []byte(agTok+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (int, string, string) {
		cmd := exec.Command(bin, args...)
		cmd.Dir = t.TempDir()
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
	propose := func(title, body string, more ...string) string {
		t.Helper()
		code, out, errOut := run(append([]string{"memory", "propose", "--kind", "lesson", "--scope", "project:demo-app",
			"--title", title, "--body", body}, more...)...)
		id := memIDRe.FindString(out)
		if code != 0 || id == "" || !strings.Contains(out, "proposed (quarantined") {
			t.Fatalf("propose %q: exit %d\n%s%s", title, code, out, errOut)
		}
		return id
	}
	row := func(id string) domain.Memory {
		t.Helper()
		m, ok, err := postgres.Memory{Pool: app}.Get(ctx, id)
		if err != nil || !ok {
			t.Fatalf("row %s: %v %v", id, ok, err)
		}
		return m
	}
	p1 := propose("Gates run before the merge", "The gate script runs before every merge of an item branch.")
	p2 := propose("Tabs in the makefile", "A recipe line in the makefile starts with a tab, never spaces.")
	const other = "mem_01JFA0000000000000000000BB"

	// Refused: the operator file holds the agent token, and the brain
	// refuses that token on every inbox route.
	verbs := [][]string{{"memory", "inbox"}, {"memory", "accept", p1, "--tier", "curated"}, {"memory", "reject", p1, "--reason", "no"},
		{"memory", "merge", p1, "--into", p2}, {"memory", "supersede", p2, "--by", p1}}
	for _, args := range verbs {
		code, out, errOut := run(args...)
		want := "memory " + args[1] + " needs the operator token"
		if code == 0 || !strings.Contains(errOut, want) || !strings.Contains(errOut, "not the operator token") || strings.Contains(out+errOut, agTok) {
			t.Errorf("%v with the agent token in the operator file: exit %d\n%s%s", args[:2], code, out, errOut)
		}
	}
	agent := &brainclient.Client{BaseURL: srv.URL, Token: agTok}
	var se *brainclient.StatusError
	if _, err := agent.Inbox(ctx); !errors.As(err, &se) || se.Status != 403 {
		t.Errorf("inbox with the agent token: %v", err)
	}
	for _, verb := range []string{"accept", "reject", "merge"} {
		a := api.MemoryAction{Tier: "curated", Reason: "no", Into: p2}
		if _, err := agent.MemoryAction(ctx, api.MemoryPath+"/"+p1+"/"+verb, a); !errors.As(err, &se) || se.Status != 403 {
			t.Errorf("%s with the agent token: %v", verb, err)
		}
	}
	if st := svc.Status(ctx); st.JournalSeq != 2 || row(p1).Status != domain.MemoryProposed || row(p2).Status != domain.MemoryProposed {
		t.Fatalf("a refused caller decided: %+v", st)
	}

	// Anchor: the same commands work with the operator's token.
	if err := os.WriteFile(opFile, []byte(opTok+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := run("memory", "inbox")
	if code != 0 || !strings.Contains(out, "proposed (2)") || !strings.Contains(out, p1+"  lesson  demo-app  origin agent  0d") ||
		strings.Index(out, p1) > strings.Index(out, p2) || !strings.Contains(out, "unattested above record (0)") {
		t.Fatalf("inbox: exit %d\n%s%s", code, out, errOut)
	}

	// No verb reaches shared or global, and no tier above curated.
	for _, c := range []struct {
		want string // in stderr
		args []string
	}{
		{"flag provided but not defined", []string{"accept", p1, "--scope", "global"}},
		{"flag provided but not defined", []string{"accept", p1, "--scope", "shared:all"}},
		{"flag provided but not defined", []string{"accept", p1, "--attested"}},
		{"invalid_memory", []string{"accept", p1, "--tier", "operator"}},
		{"invalid_memory", []string{"accept", p1, "--tier", "global"}},
		{"--reason is required", []string{"reject", p1}},
		{"--into wants a mem_<ULID> id", []string{"merge", p1}},
		{"--into wants a mem_<ULID> id", []string{"merge", p1, "--into", "../status"}},
		{"--by wants a mem_<ULID> id", []string{"supersede", p2, "--by", "../../healthz"}},
		{"drop the remember flags", []string{"supersede", p2, "--by", p1, "--body", "x"}},
		{"--tier goes with --by", []string{"supersede", p2, "--tier", "curated", "--body", "x"}},
		{"not_found", []string{"accept", other}},
	} {
		if code, out, errOut := run(append([]string{"memory"}, c.args...)...); code == 0 || !strings.Contains(errOut, c.want) {
			t.Errorf("%v: exit %d, want %q in\n%s%s", c.args, code, c.want, out, errOut)
		}
	}
	if m := row(p1); m.Status != domain.MemoryProposed || m.Scope != "project:demo-app" || svc.Status(ctx).JournalSeq != 2 {
		t.Fatalf("a refused decision wrote: %+v", m)
	}

	// A bearer-only promotion: curated, stored unattested, and listed.
	code, out, errOut = run("memory", "accept", p1, "--tier", "curated")
	if code != 0 || !strings.Contains(out, p1+" accepted") || !strings.Contains(out, "tier curated, unattested") {
		t.Fatalf("accept: exit %d\n%s%s", code, out, errOut)
	}
	if m := row(p1); m.Status != domain.MemoryActive || m.Tier != domain.TierCurated || m.Attested || m.Origin != "agent" || m.Scope != "project:demo-app" {
		t.Fatalf("accepted row: %+v", m)
	}
	_, out, _ = run("memory", "inbox")
	if !strings.Contains(out, "proposed (1)") || !strings.Contains(out, "unattested above record (1)") ||
		!strings.Contains(out, p1+"  lesson  demo-app  tier curated  origin agent") {
		t.Fatalf("inbox after a promotion:\n%s", out)
	}
	if code, _, errOut := run("memory", "accept", p1); code == 0 || !strings.Contains(errOut, "not proposed") {
		t.Errorf("a second accept: exit %d\n%s", code, errOut)
	}
	if code, out, errOut := run("memory", "reject", p2, "--reason", "not durable"); code != 0 || !strings.Contains(out, p2+" rejected") || row(p2).Status != "rejected" {
		t.Fatalf("reject: exit %d\n%s%s", code, out, errOut)
	}

	// A link the proposer chose is shown, and followed only when the
	// operator names the same target.
	p3 := propose("Gates run before the merge and the push", "The gate script runs before every merge and before every push.", "--supersedes", p1)
	_, out, _ = run("memory", "inbox")
	if !strings.Contains(out, "claims supersedes "+p1+" (active, same scope)") {
		t.Fatalf("inbox does not show the claimed link:\n%s", out)
	}
	if code, _, errOut := run("memory", "accept", p3); code == 0 || !strings.Contains(errOut, "claims to supersede") ||
		row(p3).Status != domain.MemoryProposed || row(p1).Status != domain.MemoryActive {
		t.Fatalf("a plain accept followed or dropped the link: exit %d\n%s", code, errOut)
	}
	code, out, errOut = run("memory", "supersede", p1, "--by", p3)
	if code != 0 || !strings.Contains(out, p3+" accepted") || !strings.Contains(out, p1+" superseded") ||
		row(p1).Status != domain.MemorySuperseded || row(p3).Status != domain.MemoryActive || row(p3).Tier != domain.TierRecord || row(p3).Attested {
		t.Fatalf("supersede --by: exit %d\n%s%s", code, out, errOut)
	}
	p4 := propose("Push only after the gate", "Nothing is pushed before the gate script is green on the branch.", "--run", "run-b")
	if code, _, errOut := run("memory", "merge", p4, "--into", p1); code == 0 || !strings.Contains(errOut, "not active") {
		t.Errorf("merge into a superseded memory: exit %d\n%s", code, errOut)
	}
	hits := func() (n int) {
		t.Helper()
		if err := app.QueryRow(ctx, `SELECT hits FROM memory WHERE id = $1`, p3).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before, hitsBefore := row(p3), hits()
	code, out, errOut = run("memory", "merge", p4, "--into", p3)
	if code != 0 || !strings.Contains(out, "duplicate of "+p3) || row(p4).Status != "rejected" {
		t.Fatalf("merge: exit %d\n%s%s", code, out, errOut)
	}
	if after := row(p3); after.Body != before.Body || hits() != hitsBefore || after.Tier != before.Tier || after.Status != domain.MemoryActive {
		t.Fatalf("merge changed its target: %+v", after)
	}

	// The journal alone rebuilds the same rows.
	st := svc.Status(ctx)
	if code, out, errOut := run("memory", "replay", "--force"); code != 0 || !strings.Contains(out, "row hash "+st.RowHash) {
		t.Fatalf("replay changed the rows (hash %s): exit %d\n%s%s", st.RowHash, code, out, errOut)
	}
	if code, out, _ := run("doctor", "--memory"); code != 0 || !strings.Contains(out, "memory ok") {
		t.Errorf("doctor --memory: exit %d\n%s", code, out)
	}
}
