package main

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/edge/discover"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// L3: a name in enable that discovery does not find is reported and fails the
// run, keeps its entry in the roots file and is never purged. One that is
// excluded leaves the file without a word.
func TestIndexKeepsAnEnabledRootThatIsGone(t *testing.T) {
	home, code, vault := indexHome(t), realDir(t), realDir(t)
	file := config.IndexRootsPath(home)
	put := func(p, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put(filepath.Join(code, "shop/.git/HEAD"), "ref\n")
	put(filepath.Join(code, "demo-app/.git/HEAD"), "ref\n")
	put(filepath.Join(vault, "30-Notes/n.md"), "# N\ntext\n")
	tok := filepath.Join(t.TempDir(), "edge")
	put(tok, "t\n")
	var sent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		sent += string(b)
		_, _ = w.Write([]byte(`{"status":"created"}`))
	}))
	defer srv.Close()
	run := func(deny, enable string, args ...string) (string, error) {
		t.Helper()
		sent = ""
		put(filepath.Join(home, "config.json"), `{"version":1,"roots":["`+code+`"],"host":{"name":"mac-1","kind":"mac"},"default_tier":"telemetry",
 "index":{"roots":[],"discover":{"repos":true,"vault":"`+vault+`","enable":[`+enable+`]},"deny":[`+deny+`]}}`)
		return captureStdout(t, func() error { return indexCmd(append([]string{"--brain", srv.URL, "--token-file", tok}, args...)) })
	}
	listed := func() string {
		t.Helper()
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	const all = `"docs-demo-app","docs-shop","vault"`
	if out, err := run("", all); err != nil || !strings.Contains(sent, "docs-shop") {
		t.Fatalf("%v\n%s", err, out)
	}
	first := listed()

	if err := os.RemoveAll(filepath.Join(code, "shop")); err != nil {
		t.Fatal(err)
	}
	out, err := run("", all)
	if err == nil || err.Error() != "index: 1 enabled roots not found" || !strings.Contains(out, "not found: root=docs-shop is enabled") || !strings.Contains(out, "its docs stay") {
		t.Errorf("a repository that is gone: %v\n%s", err, out)
	}
	if !strings.Contains(listed(), `"docs-shop"`) || strings.Contains(sent, "docs-shop") || !strings.Contains(sent, "docs-demo-app") {
		t.Errorf("roots file:\n%s\nsent:\n%s", listed(), sent)
	}
	for _, name := range []string{"docs-shop", "docs-shpo"} { // gone, and a typo
		out, err = run("", all+`,"docs-shpo"`, "--purge", name)
		if err == nil || !strings.Contains(err.Error(), "still enabled") || sent != "" {
			t.Errorf("--purge %s: %v, sent %q\n%s", name, err, sent, out)
		}
	}
	out, err = run("", `"docs-demo-app","docs-dmeo-app"`)
	if err == nil || !strings.Contains(out, "not found: root=docs-dmeo-app is enabled") || !strings.Contains(out, "never indexed") || strings.Contains(listed(), "dmeo") {
		t.Errorf("a typo: %v\n%s\n%s", err, out, listed())
	}

	put(file, first)
	if out, err = run(`"shop"`, all); err != nil || strings.Contains(out, "not found") || strings.Contains(listed(), "docs-shop") {
		t.Errorf("gone and denied: %v\n%s\n%s", err, out, listed())
	}
	put(file, "{")
	if _, err = run("", all); err == nil || !strings.Contains(err.Error(), "last entries cannot be read") || listed() != "{" {
		t.Errorf("an unreadable roots file: %v\n%s", err, listed())
	}

	put(file, first)
	if err := os.RemoveAll(vault); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{nil, {"--purge", "vault"}} {
		if out, err = run("", all, args...); err == nil || !strings.Contains(err.Error(), vault) || listed() != first || sent != "" {
			t.Errorf("no vault, %v: %v\n%s\nsent %q", args, err, out, sent)
		}
	}
}

// L2: a folder that is away stops new content and never a revocation. The
// same run takes a denied, disabled or opted-out root off the list, and
// --purge empties one, while every other root keeps its entry.
func TestIndexRevokesWhileAFolderIsAway(t *testing.T) {
	home, code, vault, listedDir := indexHome(t), realDir(t), realDir(t), realDir(t)
	file := config.IndexRootsPath(home)
	put := func(p, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"shop", "demo-app", "hushco-api"} {
		put(filepath.Join(code, name, ".git/HEAD"), "ref\n")
	}
	put(filepath.Join(vault, "30-Notes/n.md"), "# N\ntext\n")
	put(filepath.Join(vault, "10-Projects/shop/p.md"), "# P\ntext\n")
	put(filepath.Join(listedDir, "a.md"), "# A\ntext\n")
	tok := filepath.Join(t.TempDir(), "edge")
	put(tok, "t\n")
	var sent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		sent += string(b)
		_, _ = w.Write([]byte(`{"status":"created"}`))
	}))
	defer srv.Close()
	listed := `{"name":"runbooks","root":"` + listedDir + `","scope":"global"}`
	run := func(roots, deny, tiers, enable string, args ...string) (string, error) {
		t.Helper()
		sent = ""
		put(filepath.Join(home, "config.json"), `{"version":1,"roots":["`+code+`"],"host":{"name":"mac-1","kind":"mac"},"default_tier":"telemetry","tiers":{`+tiers+`},
 "index":{"roots":[`+roots+`],"discover":{"repos":true,"vault":"`+vault+`","enable":[`+enable+`]},"deny":[`+deny+`]}}`)
		return captureStdout(t, func() error { return indexCmd(append([]string{"--brain", srv.URL, "--token-file", tok}, args...)) })
	}
	names := func() string {
		t.Helper()
		x, err := config.LoadIndexRoots(file)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range x.Roots {
			out = append(out, r.Name)
		}
		return strings.Join(out, " ")
	}
	const all = `"docs-demo-app","docs-hushco-api","docs-shop","vault","vault-shop"`
	if out, err := run(listed, "", "", all); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	first := string(b)
	const every = "runbooks docs-demo-app docs-hushco-api docs-shop vault vault-shop"
	if names() != every {
		t.Fatalf("listed %q", names())
	}

	away := func(what string) {
		for _, c := range []struct {
			what, roots, deny, tiers, enable string
			args                             []string
			want, purged                     string
		}{
			{"nothing new", listed, "", "", all, nil, every, ""},
			{"nothing new, *", listed, "", "", `"*"`, nil, every, ""},
			{"new deny", listed, `"hushco"`, "", all, nil, "runbooks docs-demo-app docs-shop vault vault-shop", ""},
			{"new deny, *", listed, `"hushco"`, "", `"*"`, nil, "runbooks docs-demo-app docs-shop vault vault-shop", ""},
			{"denied path", listed, `"shop"`, "", all, nil, "runbooks docs-demo-app docs-hushco-api vault", ""},
			{"tier off", listed, "", `"shop":"off"`, all, nil, "runbooks docs-demo-app docs-hushco-api vault", ""},
			{"disabled", listed, "", "", `"docs-shop"`, nil, "runbooks docs-shop", ""},
			{"unlisted, *", "", "", "", `"*"`, nil, "docs-demo-app docs-hushco-api docs-shop vault vault-shop", ""},
			{"listed and denied", listed, `"` + filepath.Base(listedDir) + `"`, "", all, nil, "docs-demo-app docs-hushco-api docs-shop vault vault-shop", ""},
			{"one root only", listed, `"hushco"`, "", all, []string{"--root", "runbooks"}, "runbooks docs-demo-app docs-shop vault vault-shop", ""},
			{"dry run", listed, `"hushco"`, "", all, []string{"--dry-run"}, every, ""},
			{"purge, disabled", listed, "", "", `"docs-shop"`, []string{"--purge", "docs-demo-app"}, "runbooks docs-shop", "docs-demo-app"},
			{"purge, denied", listed, `"hushco"`, "", all, []string{"--purge", "docs-hushco-api"}, "runbooks docs-demo-app docs-shop vault vault-shop", "docs-hushco-api"},
			{"purge, enabled", listed, "", "", all, []string{"--purge", "docs-shop"}, every, ""},
			{"purge, enabled and never listed", listed, "", "", all + `,"docs-new"`, []string{"--purge", "docs-new"}, every, ""},
			{"purge, listed", listed, "", "", all, []string{"--purge", "runbooks"}, every, ""},
		} {
			put(file, first)
			out, err := run(c.roots, c.deny, c.tiers, c.enable, c.args...)
			if !errors.Is(err, discover.ErrUnreadable) {
				t.Errorf("%s, %s: %v\n%s", what, c.what, err, out)
			}
			if got := names(); got != c.want {
				t.Errorf("%s, %s: listed %q, want %q", what, c.what, got, c.want)
			}
			if asked := strings.Contains(sent, `"purge":true`) && strings.Contains(sent, `"`+c.purged+`"`); asked != (c.purged != "") || c.purged == "" && sent != "" {
				t.Errorf("%s, %s: sent %q", what, c.what, sent)
			}
			if refused := err != nil && strings.Contains(err.Error(), "still enabled"); refused != (len(c.args) == 2 && c.args[0] == "--purge" && c.purged == "") {
				t.Errorf("%s, %s: %v", what, c.what, err)
			}
			if strings.Contains(out, "hushco") && c.purged == "" {
				t.Errorf("%s, %s: a denied name is printed:\n%s", what, c.what, out)
			}
		}
		put(file, "{")
		if _, err := run(listed, `"hushco"`, "", all); err == nil || !strings.Contains(err.Error(), "took effect") {
			t.Errorf("%s, an unreadable roots file: %v", what, err)
		}
	}
	if err := os.Rename(vault, vault+"-away"); err != nil {
		t.Fatal(err)
	}
	away("vault missing")
	if err := os.Chmod(code, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(code, 0o755) })
	away("projects closed")
}

// A real run names a file it quarantined whole, and doctor --config counts
// it: a run of one root keeps the counts of the others.
func TestIndexNamesAndCountsQuarantinedFiles(t *testing.T) {
	home, notes, work := indexHome(t), realDir(t), realDir(t)
	cfg := `{"version":1,"roots":["/Users/alice/code"],"host":{"name":"mac-1","kind":"mac"},"default_tier":"telemetry",
 "index":{"roots":[{"name":"notes","root":"` + notes + `","scope":"global"},{"name":"work","root":"` + work + `","scope":"global"}]}}`
	const leak = "# Key J7Q2X9KD4M8WZ3RT6VBN5C1H\nx\n"
	tok := filepath.Join(home, "edge")
	for p, body := range map[string]string{filepath.Join(home, "config.json"): cfg, tok: "t\n",
		filepath.Join(notes, "a.md"): leak, filepath.Join(notes, "ok.md"): "# A\n", filepath.Join(work, "b.md"): leak} {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("ULTRON_ROUTING_FILE", "")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"status":"created"}`)) }))
	defer srv.Close()
	doctor := func(want string) {
		t.Helper()
		var out strings.Builder
		_ = checkConfig(&out) // the routing file is not part of this test
		if !strings.Contains(out.String(), want) {
			t.Errorf("doctor --config lacks %q:\n%s", want, out.String())
		}
	}
	run := func(want string, args ...string) {
		t.Helper()
		out, err := captureStdout(t, func() error { return indexCmd(append([]string{"--brain", srv.URL, "--token-file", tok}, args...)) })
		if err != nil || !strings.HasPrefix(out, want+"index: roots=") {
			t.Errorf("%v: %v\n%s", args, err, out)
		}
	}
	a, b := "quarantined: notes/a.md, whole file (entropy)\n", "quarantined: work/b.md, whole file (entropy)\n"
	doctor("index: no run recorded\n")
	run(a + b)
	doctor("), left out whole (warning): notes=1 work=1\n")
	if err := os.Remove(filepath.Join(work, "b.md")); err != nil {
		t.Fatal(err)
	}
	run("", "--root", "work")
	doctor("index: quarantined_files=1 (")
	doctor("), left out whole (warning): notes=1\n")
}

// A real run names and counts the vault notes it leaves out because their
// frontmatter cannot be read, a run of one root too, and doctor --config
// shows the count, never a name.
func TestIndexNamesAndCountsUnreadNotes(t *testing.T) {
	home, code, vault := indexHome(t), realDir(t), realDir(t)
	tok := filepath.Join(home, "edge")
	const bad = "---\nproject : demo-app\n---\n# N\ntext\n"
	for p, body := range map[string]string{
		filepath.Join(home, "config.json"): `{"version":1,"roots":["` + code + `"],"host":{"name":"mac-1","kind":"mac"},"default_tier":"telemetry",
 "index":{"roots":[],"discover":{"vault":"` + vault + `","enable":["vault"]},"deny":[]}}`,
		tok: "t\n", filepath.Join(vault, "30-Notes/ok.md"): "# A\ntext\n",
		filepath.Join(vault, "30-Notes/one.md"): bad, filepath.Join(vault, "30-Notes/two.md"): bad,
	} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("ULTRON_ROUTING_FILE", "")
	var sent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		sent += string(b)
		_, _ = w.Write([]byte(`{"status":"created"}`))
	}))
	defer srv.Close()
	step := func(lines []string, line string, args ...string) {
		t.Helper()
		out, err := captureStdout(t, func() error { return indexCmd(append([]string{"--brain", srv.URL, "--token-file", tok}, args...)) })
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		var got []string
		for l := range strings.Lines(out) {
			if strings.HasPrefix(l, "excluded: ") {
				got = append(got, strings.TrimSpace(strings.TrimSuffix(l, " (its frontmatter cannot be read, so it may name an excluded project)\n")))
			}
		}
		if !slices.Equal(got, lines) {
			t.Errorf("%v: %q, want %q", args, got, lines)
		}
		var doc strings.Builder
		_ = checkConfig(&doc) // the routing file is not part of this test
		if !strings.Contains(doc.String(), "\nindex: excluded_notes="+line+"\n") || strings.Contains(doc.String(), "30-Notes") {
			t.Errorf("%v: doctor --config lacks %q:\n%s", args, line, doc.String())
		}
	}
	both := []string{"excluded: 30-Notes/one.md", "excluded: 30-Notes/two.md", "excluded: notes=2"}
	step(both, "2, their frontmatter cannot be read (warning)")
	if strings.Contains(sent, "one.md") || !strings.Contains(sent, "ok.md") {
		t.Errorf("sent %q", sent)
	}
	if err := os.WriteFile(filepath.Join(vault, "30-Notes/two.md"), []byte("# T\ntext\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	step([]string{"excluded: 30-Notes/one.md", "excluded: notes=1"}, "2, their frontmatter cannot be read (warning)", "--dry-run")
	step([]string{"excluded: 30-Notes/one.md", "excluded: notes=1"}, "1, their frontmatter cannot be read (warning)", "--root", "vault")
	if err := os.Remove(filepath.Join(vault, "30-Notes/one.md")); err != nil {
		t.Fatal(err)
	}
	step(nil, "0")
}
