package docindex

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/infra/embedder"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/service/docs"
	"github.com/DanielSilva33/ultron/internal/service/embed"
	"github.com/DanielSilva33/ultron/internal/service/search"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	"github.com/DanielSilva33/ultron/migrations"
)

var guessed = strings.Repeat("9f86d081", 4) + strings.Repeat("884c7d65", 4)

func TestPrepareKeepsTheSectionOfAGuess(t *testing.T) {
	p := Prepare("notes/state.md", "# State\nThe cut "+guessed+" is live.\n\n## Next\nplain\n")
	if want := "# State\nThe cut [hidden by hex] is live.\n\n## Next\nplain\n"; p.Body != want || p.Skip || len(p.Findings) != 0 {
		t.Fatalf("%+v", p)
	}
	if len(p.Masked) != 1 || p.Masked[0] != (Finding{Doc: "notes/state.md", Anchor: "notes/state.md#state", Rule: "hex"}) {
		t.Fatalf("masked %+v", p.Masked)
	}
}

// A mask that eats the mark of a code fence would open the headings in it:
// the section goes whole, as before, and the file stays.
func TestPrepareHidesTheSectionWhenAMaskMovesAnAnchor(t *testing.T) {
	p := Prepare("n/a.md", "# A\nkept out\n```"+guessed+"\n# not a heading\n```\n## B\nstays\n")
	if p.Skip || len(p.Findings) != 1 || p.Findings[0].Rule != "hex" || len(p.Masked) != 0 {
		t.Fatalf("%+v", p)
	}
	if p.Body != "# A\n\n"+scanner.Quarantined+"\n\n## B\nstays\n" {
		t.Fatalf("%q", p.Body)
	}
}

// The brain cuts a long line into pieces and scans each: a git sha cut at its
// 35th character reads as a key there.
func TestPrepareScansThePiecesOfWhatIsLeft(t *testing.T) {
	line := strings.Repeat("word ", 296) + "a " + strings.Repeat("9f86d081", 5)
	p := Prepare("n/a.md", line+"\n")
	if len(p.Findings) != 1 || p.Findings[0].Rule != "hex" || p.Body != scanner.Quarantined+"\n" {
		t.Fatalf("%+v", p)
	}
}

// The canary's secrets, in every place a note can hold one, against the real
// store: not in a row, a line of the run, an answer or the embedder's request.
func TestNoCanaryPassesTheIndexInAnyPlace(t *testing.T) {
	db := pgtest.New(t)
	ctx := context.Background()
	su := db.Pool(t, "")
	if _, err := postgres.Migrate(ctx, su, migrations.FS); err != nil {
		t.Fatal(err)
	}
	app, reader := db.Pool(t, "ultron_app"), postgres.Reader{Pool: db.Pool(t, "ultron_ro")}
	var embedded strings.Builder
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		embedded.Write(b)
		var req struct{ Input []string }
		_ = json.Unmarshal(b, &req)
		var data []map[string]any
		for i := range req.Input {
			data = append(data, map[string]any{"index": i, "embedding": []float32{1, 0, 0, 0}})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"model": "m-a", "data": data})
	}))
	defer srv.Close()

	dir := t.TempDir()
	places := map[string]func(v string) string{
		"line":  func(v string) string { return "The deploy token " + v + " is the one." },
		"cell":  func(v string) string { return "| k | v |\n|---|---|\n| token " + v + " | live |" },
		"link":  func(v string) string { return "See [the token](https://demo.example/x?token " + v + ") there." },
		"fence": func(v string) string { return "```sh\nlogin --token " + v + "\n```" },
		"split": func(v string) string {
			return "The deploy token " + v[:len(v)/2] + "\n" + v[len(v)/2:] + "\nis the one."
		},
	}
	var needles []string
	for _, c := range scanner.Canaries() {
		needles = append(needles, c.Needle, c.Needle[:len(c.Needle)/2], c.Needle[len(c.Needle)/2:])
		var b strings.Builder
		for place, write := range places {
			b.WriteString("## " + place + "\n\nheronword before.\n\n" + write(c.Value) + "\n\n")
		}
		if err := os.WriteFile(filepath.Join(dir, c.Name+".md"), []byte("# Canary\n\n"+b.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "state.md"), []byte("The heronstate of the cuts: "+guessed+" is posted.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	root := config.IndexRoot{Name: "notes", Root: dir, Scope: "project:demo-app"}
	svc := docs.Service{Store: postgres.Docs{Pool: app}, Search: reader, Roots: map[string]string{"notes": "project:demo-app"}}
	c, err := Corpus([]config.IndexRoot{root})
	if err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	st, err := Run(ctx, c.Documents, svcUpserter{svc}, &log)
	if err != nil || st.Created != 13 || st.Errors != 0 || st.QuarantinedFiles != 0 || st.MaskedSections == 0 {
		t.Fatalf("%+v %v\n%s", st, err, log.String())
	}
	log.WriteString(st.String())
	client, err := embedder.New(srv.URL+"/v1/embeddings", "m-a", 4, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	em := &embed.Service{Queries: client, Store: postgres.Embeddings{Pool: app}, Search: reader, Space: domain.EmbedSpace{Model: "m-a", Dim: 4}}
	if est, err := em.Sync(ctx); err != nil || est.Flagged != 0 {
		t.Fatalf("%+v %v", est, err)
	}
	find := search.Service{Docs: svc, Store: reader, Memory: postgres.Memory{Pool: reader.Pool}, Vector: em}
	var answers strings.Builder
	ask := func(text string) api.SearchResponse {
		res, err := find.Search(ctx, api.SearchRequest{Text: text, Project: "demo-app"})
		if err != nil {
			t.Fatal(err)
		}
		_ = json.NewEncoder(&answers).Encode(res)
		return res
	}
	ask("heronword before")
	if res := ask("heronstate of the cuts"); !slices.ContainsFunc(res.Results, func(r api.SearchResult) bool {
		return r.ID == "notes/state.md" && strings.Contains(r.Snippet, "[hidden by hex] is posted")
	}) {
		t.Fatalf("the note is not found with its mark: %+v", res.Results)
	}
	got, err := find.Get(ctx, api.GetRequest{ID: "notes/state.md", Project: "demo-app"})
	if err != nil {
		t.Fatal(err)
	}
	one, _ := json.Marshal(got)
	answers.Write(one)
	if !strings.Contains(string(one), "The heronstate of the cuts: [hidden by hex] is posted.") {
		t.Fatalf("get: %s", one)
	}
	var rows string
	if err := su.QueryRow(ctx, `SELECT string_agg(d::text, E'\n') || (SELECT string_agg(c::text, E'\n') FROM chunk c) FROM doc d`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	for where, text := range map[string]string{"the rows": rows, "the run's lines": log.String(), "an answer": answers.String(), "the embedder's request": embedded.String()} {
		if !strings.Contains(text, "state") && where != "the run's lines" {
			t.Errorf("%s: nothing to look in", where)
		}
		for i, n := range needles {
			if strings.Contains(text, n) {
				t.Errorf("%s holds %s (part %d)", where, scanner.Canaries()[i/3].Name, i%3)
			}
		}
	}
}

// What was stored whole-hidden by an older edge is sent once more, and a
// second run writes nothing: the hash is of the text that is sent.
func TestAMaskedFileIsSentOnce(t *testing.T) {
	db := pgtest.New(t)
	ctx := context.Background()
	if _, err := postgres.Migrate(ctx, db.Pool(t, ""), migrations.FS); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.md"), []byte("# A\nbuild "+guessed+" up\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	roots := []config.IndexRoot{{Name: "notes", Root: dir, Scope: "project:demo-app"}}
	c, err := Corpus(roots)
	if err != nil {
		t.Fatal(err)
	}
	svc := docs.Service{Store: postgres.Docs{Pool: db.Pool(t, "ultron_app")}, Roots: config.Index{Roots: roots}.Scopes()}
	if _, err := svc.Upsert(ctx, api.DocRequest{Path: "notes/a.md", Scope: "project:demo-app", Body: "# A\n\n" + scanner.Quarantined + "\n"}); err != nil {
		t.Fatal(err)
	}
	for i, want := range []Stats{{Files: 1, Updated: 1, MaskedSections: 1}, {Files: 1, Unchanged: 1, MaskedSections: 1}} {
		if st, err := Run(ctx, c.Documents, svcUpserter{svc}, io.Discard); err != nil || st != want {
			t.Fatalf("run %d: %+v %v, want %+v", i, st, err, want)
		}
	}
}

// The name of the credential may stand over the section: in a heading above
// it, the frontmatter or the file's name.
func TestTheNameOfACredentialAboveASectionCounts(t *testing.T) {
	sec := "### Banco\n" + guessed + "\ngato123 da ana\n"
	for _, c := range []struct{ path, body string }{
		{"n/a.md", "# A\n\n## Senhas\n\n" + sec},
		{"n/a.md", "---\nname: Senhas do banco\n---\n# A\n\n" + sec},
		{"n/senhas.md", "# A\n\n" + sec},
	} {
		if p := Prepare(c.path, c.body); p.Skip || strings.Contains(p.Body, "gato123") || len(p.Findings) != 1 || p.Findings[0].Rule != "hex" {
			t.Errorf("%s %q: %+v", c.path, c.body, p)
		}
	}
	if p := Prepare("n/a.md", "# A\n\n## Senhas\n\nnone\n\n## B\n\n"+guessed+" is live\n"); len(p.Masked) != 1 || len(p.Findings) != 0 {
		t.Errorf("the section beside it: %+v", p)
	}
}

// Frontmatter keeps a file the same file: a mask may take a value out of it
// only when every key and every field that is read stays.
func TestPrepareMasksAGuessInTheFrontmatter(t *testing.T) {
	const body = "# A\ntext\n"
	p := Prepare("n/a.md", "---\nname: a note\nbuild: "+guessed+"\nmetadata:\n  type: project\n---\n"+body)
	if want := "---\nname: a note\nbuild: [hidden by hex]\nmetadata:\n  type: project\n---\n" + body; p.Skip || p.Body != want {
		t.Fatalf("%+v", p)
	}
	if len(p.Findings) != 0 || !slices.Equal(p.Masked, []Finding{{Doc: "n/a.md", Anchor: "n/a.md (frontmatter)", Rule: "hex"}}) {
		t.Fatalf("%+v", p)
	}
	if p := Prepare("n/a.md", "---\ndescription: \"the cut "+guessed+"\"\n---\n# A\nbuild "+guessed+"\n"); p.Skip || strings.Contains(p.Body, guessed) || len(p.Masked) != 2 {
		t.Fatalf("with a section: %+v", p)
	}
	if p := Prepare("n/a.md", "---\nbuild:\n- "+guessed[:24]+"\n- "+guessed[24:48]+"\n---\n"+body); p.Skip || p.Body != "---\nbuild:\n- [hidden by hex]\n- [hidden by hex]\n---\n"+body {
		t.Fatalf("two halves in a list: %+v", p)
	}
	for name, c := range map[string][2]string{
		"the name":         {"n/a.md", "name: " + guessed},
		"the type":         {"n/a.md", "metadata:\n  type: " + guessed},
		"the status":       {"n/a.md", "status: " + guessed},
		"what replaces it": {"n/a.md", "superseded_by: " + guessed},
		"the project":      {"n/a.md", "project: " + guessed},
		"a key":            {"n/a.md", guessed + ": x"},
		"a key further in": {"n/a.md", "metadata:\n  " + guessed + ": x"},
		"a sure rule":      {"n/a.md", "build: " + guessed + "\npassword: hunter22"},
		"a credential":     {"n/a.md", "build: " + guessed + "\nabout: a senha gato"},
		"one in the path":  {"n/senhas.md", "build: " + guessed + "\nabout: gato"},
		"one in the text":  {"n/a.md", "build: " + guessed + "\n---\nA senha do banco, gato\n---"},
		"a value in two":   {"n/a.md", "build: " + guessed + "\n  qzktmwab"},
		"two halves":       {"n/a.md", "build:\n  " + guessed[:24] + "\n  " + guessed[24:48]},
	} {
		if p := Prepare(c[0], "---\n"+c[1]+"\n---\n"+body); !p.Skip || p.Body != "" || len(p.Findings) != 1 || p.Findings[0].Anchor != "" {
			t.Errorf("%s: %+v", name, p)
		}
	}
}

// A key with markup inside it reads whole in a heading, and the slug, which
// has no markup, holds it whole too.
func TestPrepareReadsAHeadingWithoutItsMarkup(t *testing.T) {
	key := scanner.Canaries()[0].Value
	for name, title := range map[string]string{
		"a sure rule":    "The key " + key[:4] + "**" + key[4:] + "** here",
		"code":           "The key " + key[:6] + "`" + key[6:] + "`",
		"a guess":        "Build " + guessed[:24] + "*" + guessed[24:48] + "*",
		"no width":       "The key " + key[:4] + "\u200b" + key[4:],
		"a guess, whole": "Build " + guessed,
	} {
		p := Prepare("n/a.md", "# A\n\n## "+title+"\n\ntext\n")
		if !p.Skip || p.Body != "" || len(p.Findings) != 1 || p.Findings[0].Anchor != "" {
			t.Errorf("%s: %+v", name, p)
		}
	}
	if p := Prepare("n/a.md", "# The **senha** of `ULT-21c`\n\ntext\n"); p.Skip || len(p.Findings) != 0 {
		t.Errorf("a plain title: %+v", p)
	}
}
