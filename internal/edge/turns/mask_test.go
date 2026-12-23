package turns

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	"github.com/DanielSilva33/ultron/migrations"
)

func TestAGuessInATurnHidesTheValueNotTheLine(t *testing.T) {
	f := newFixture(t)
	hash := strings.Repeat("9f86d081", 4) + strings.Repeat("884c7d65", 4)
	f.write("s-1.jsonl",
		f.line("user", "demo-app", "please look at the build "+hash+" and say why it is red", nil),
		f.line("assistant", "demo-app", text("TOO-SHORT "+hash), nil), // the mark is no text
	)
	st := f.run()
	if got := f.brain.texts(); !strings.Contains(got, "please look at the build [hidden by hex] and say why it is red") || strings.Contains(got, "TOO-SHORT") {
		t.Fatalf("stored:\n%s", got)
	}
	if st.Accepted != 1 || st.Redacted != 1 || st.Dropped["secret"] != 1 {
		t.Fatalf("%+v", st)
	}
}

// The canary's secrets, in every place a turn can hold one, from the
// transcript to the real table.
func TestNoCanaryPassesATurnInAnyPlace(t *testing.T) {
	f := newFixture(t)
	places := map[string]func(v string) string{
		"line":  func(v string) string { return "the value is " + v + " and it stays" },
		"cell":  func(v string) string { return "| k | v |\n|---|---|\n| one " + v + " | live |" },
		"link":  func(v string) string { return "see [this](https://demo.example/x?" + v + ") there" },
		"fence": func(v string) string { return "```sh\nlogin " + v + "\n```" },
		"split": func(v string) string { return "it is " + v[:len(v)/2] + "\n" + v[len(v)/2:] + "\nand it stays" },
	}
	var lines []string
	var needles []string
	for _, c := range scanner.Canaries() {
		needles = append(needles, c.Needle, c.Needle[:len(c.Needle)/2], c.Needle[len(c.Needle)/2:])
		for place, write := range places {
			lines = append(lines, f.line("user", "demo-app", fmt.Sprintf("heronword %s %s, words enough to keep the turn\n%s", c.Name, place, write(c.Value)), nil))
		}
	}
	f.write("s-1.jsonl", lines...)
	st := f.run()
	if st.Accepted == 0 || st.Redacted == 0 || st.Dropped["secret"] == 0 {
		t.Fatalf("%+v: want some kept, some with a mark, some dropped", st)
	}

	db := pgtest.New(t)
	ctx := context.Background()
	su := db.Pool(t, "")
	if _, err := postgres.Migrate(ctx, su, migrations.FS); err != nil {
		t.Fatal(err)
	}
	var ts []domain.Turn
	for _, r := range f.brain.rows {
		ts = append(ts, r)
	}
	if n, err := (postgres.Turns{Pool: db.Pool(t, "ultron_app")}).InsertTurns(ctx, ts); err != nil || n != st.Accepted {
		t.Fatalf("%d rows, %v, want %d", n, err, st.Accepted)
	}
	var rows string
	if err := su.QueryRow(ctx, `SELECT string_agg(t::text, E'\n') FROM turn t`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rows, "[hidden by entropy]") || !strings.Contains(rows, "heronword") {
		t.Fatal("no mark in the table")
	}
	said := rows + fmt.Sprintf("%+v", st)
	for i, n := range needles {
		if strings.Contains(said, n) {
			t.Errorf("%s was stored (part %d)", scanner.Canaries()[i/3].Name, i%3)
		}
	}
}

// A mask may take away the value that a rule for spoken passwords needed to
// see, and leave what was said behind it. Such a line goes whole, as it did
// before there was a mask; so does a guess in a turn that names a credential.
func TestALineWithASpokenPasswordIsNotMasked(t *testing.T) {
	random := "Zq8XvR2mN4" + "pL7tK9wY3bC6"
	const more = "\nand here is enough text to keep the turn"
	for _, s := range []string{
		"a senha é " + random + " e o pin 4821" + more,
		"a chave é " + random + " e o resto 4821" + more,
		"o segredo é\n" + random + " e o resto 4821" + more,
		"look at " + random + " e o resto 4821\nthe password is on the wall" + more,
	} {
		out, cut, ok := redact(s)
		if !ok || cut != 1 || strings.Contains(out, "4821") || !strings.Contains(out, "[line removed: entropy]") || !strings.Contains(out, "enough text") {
			t.Errorf("%q: %q %d %v", s, out, cut, ok)
		}
	}
}

// A word alone on the line before a guess may be the head of its value. Both
// lines go and the turn stays.
func TestAWordAloneBesideAGuessGoesWithItsLine(t *testing.T) {
	hash := strings.Repeat("9f86d081", 4) + strings.Repeat("884c7d65", 4)
	random := "Zq8XvR2mN4" + "pL7tK9wY3bC6"
	const rest = "\npode seguir com o plano"
	for s, want := range map[string]string{
		"ok\n" + hash + rest:                           "#hex\n#hex" + rest,
		"certo\nok\n" + hash + rest:                    "#hex\n#hex\n#hex" + rest,
		hash + "\nqzktmwab" + rest:                     "", // as before the mask: a word behind a value may end it
		"- " + random + "\n- a1b2c3d4\n" + rest:        "#entropy\n#entropy\n" + rest,
		random + "\n\nQZKTMWAB\n" + rest:               "#entropy\n\n#entropy\n" + rest,
		"o build\n" + hash + rest:                      "o build\n[hidden by hex]" + rest,
		"ok\n\n" + hash + rest:                         "ok\n\n[hidden by hex]" + rest,
		random[:11] + "\n" + random[11:] + "x9" + rest: "",
	} {
		out, _, ok := redact(s)
		if want = strings.NewReplacer("#hex", "[line removed: hex]", "#entropy", "[line removed: entropy]").Replace(want); out != want && ok || ok != (want != "") {
			t.Errorf("%q: %q %v, want %q", s, out, ok, want)
		}
	}
}
