package e2e

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/edge/attr/attrfix"
	"github.com/DanielSilva33/ultron/internal/edge/backfill"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// ULT-H3 Accept: with the operator file unreadable or absent, the agent
// verbs run against a brain that knows only the edge and agent tokens, and
// an operator verb (project tier) exits non-zero with a clear error.
func TestAgentVerbsWithoutOperatorToken(t *testing.T) {
	b, cancel := readBrainFor(t)
	defer cancel()
	ctx := context.Background()

	code := filepath.Join(t.TempDir(), "code")
	if err := os.MkdirAll(filepath.Join(code, edge.FixtureProject), 0o700); err != nil {
		t.Fatal(err)
	}
	cwd := filepath.Join(edge.ExpandRoots([]string{code})[0], edge.FixtureProject)
	const session = "0b6c7e0e-1111-2222-3333-444455556666"
	transcripts := filepath.Join(t.TempDir(), "projects")
	path := filepath.Join(transcripts, strings.NewReplacer("/", "-").Replace(cwd), session+".jsonl")
	writeFile(t, path, attrfix.Demo(session, cwd)...)
	// Backfill ships the session's events and usage, so the brain holds the
	// run that runs, card, attribution and parity read back.
	bf := bfClient{edge: b.edge, read: &brainclient.Client{BaseURL: b.srv.URL, Token: b.read}}
	o := backfill.Options{Root: transcripts, Sessions: []string{session}, Roots: []string{code},
		Policy: domain.Policy{Default: domain.TierStandard}, Host: "mac-1", HostKind: "mac", Client: bf,
		Log: slog.New(slog.NewJSONHandler(io.Discard, nil))}
	if _, err := backfill.Backfill(ctx, o); err != nil {
		t.Fatal(err)
	}
	if got, err := bf.SessionRuns(ctx, session); err != nil || len(got) != 1 || got[0].Tokens.Input == 0 {
		t.Fatalf("anchor: session runs %+v %v", got, err)
	}

	bin := filepath.Join(t.TempDir(), "ultron")
	if out, err := exec.Command("go", "build", "-o", bin, "github.com/DanielSilva33/ultron/cmd/ultron").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	home := filepath.Join(t.TempDir(), "ultron")
	u := config.User{Version: 1, Roots: []string{code}, Host: config.Host{Name: "mac-1", Kind: "mac"}, DefaultTier: domain.TierStandard}
	if err := config.SaveUser(home, u); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteSecret(config.TokenPath(home, domain.ClassAgent), []byte(b.read+"\n")); err != nil {
		t.Fatal(err)
	}
	op := config.TokenPath(home, domain.ClassOperator)
	run := func(args ...string) (int, string, string) {
		cmd := exec.Command(bin, args...)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "ULTRON_HOME=" + home, "ULTRON_BRAIN_URL=" + b.srv.URL}
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		var ee *exec.ExitError
		if err != nil && !errors.As(err, &ee) {
			t.Fatal(err)
		}
		return cmd.ProcessState.ExitCode(), stdout.String(), stderr.String()
	}

	for _, state := range []string{"unreadable", "absent"} {
		_ = os.Remove(op)
		if state == "unreadable" {
			if err := os.WriteFile(op, []byte("ult_operator_never_read\n"), 0); err != nil {
				t.Fatal(err)
			}
		}
		runs := []string{"runs"}
		for _, args := range [][]string{runs, {"project", "ls"}, {"doctor", "--attribution", session},
			{"doctor", "--attribution", session, "--cost"},
			{"doctor", "--parity", session, "--transcripts", transcripts}} {
			code, out, errOut := run(args...)
			if code != 0 || errOut != "" {
				t.Errorf("%s %v: exit %d\n%s%s", state, args, code, out, errOut)
			}
			if args[0] == "runs" {
				if f := strings.Fields(strings.Split(strings.TrimSpace(out), "\n")[len(strings.Split(strings.TrimSpace(out), "\n"))-1]); len(f) > 0 {
					runs = append(runs[:0], f[0])
				}
			}
		}
		if len(runs) != 1 || runs[0] == "runs" {
			t.Fatalf("%s: no run listed", state)
		}
		if code, out, errOut := run("card", runs[0], "--no-snapshot"); code != 0 || !strings.Contains(out, "run "+runs[0]) {
			t.Errorf("%s card: exit %d\n%s%s", state, code, out, errOut)
		}
		code, out, errOut := run("project", "tier", edge.FixtureProject, "off")
		if code == 0 || !strings.Contains(errOut, "project tier needs the operator token") ||
			strings.Contains(errOut, "goroutine") || strings.Contains(errOut, "ult_operator_never_read") {
			t.Errorf("%s project tier: exit %d\n%s%s", state, code, out, errOut)
		}
		if got, err := config.LoadUser(home); err != nil || got.Tiers[edge.FixtureProject] != "" {
			t.Errorf("%s: tier written %v %v", state, got.Tiers, err)
		}
	}
}
