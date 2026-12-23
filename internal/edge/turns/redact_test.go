package turns

import (
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

// A value cut by a line break leaves its tail on the next line.
func TestAWrappedSecretDropsTheTurn(t *testing.T) {
	c := scanner.Canaries()[0].Value
	const pad = "deploy the worker to the new host first\n"
	for name, tc := range map[string]struct {
		in   string
		keep bool
	}{
		"digits":                     {"key " + c + "\nAb3dEf6hIj", false},
		"letters only":               {"key " + c + "\nQwErTyUi", false},
		"short":                      {"key " + c + "\nx9K", false},
		"one word alone":             {"key " + c + "\nbatata", false},
		"tail, then words":           {"key " + c + "\nx9KpQ and restart the worker", false},
		"mixed case, then words":     {"key " + c + "\nQwErTy and restart the worker", false},
		"assignment, letters":        {"password: hunter\nQwErTy and restart it", false},
		"prose after":                {"key " + c + "\nand restart the worker", true},
		"a bullet after":             {"key " + c + "\n- x9K is the host", true},
		"a blank line after":         {"key " + c + "\n\nx9K is the host", true},
		"the hit ends before":        {"use " + c + " for the worker\nx9K is the host", true},
		"another flagged line after": {"key " + c + "\nkey " + c, true},
	} {
		if _, _, ok := redact(pad + tc.in); ok != tc.keep {
			t.Errorf("%s: kept = %v, want %v", name, ok, tc.keep)
		}
	}
}

// A password said in a sentence is cut like any other, and so is the turn
// when the value goes on in the next line or the prompt is that one line.
func TestASpokenPasswordNeverLeaves(t *testing.T) {
	f := newFixture(t)
	const pad = "sobe o banco de teste e roda a suite inteira\n"
	f.write("s-1.jsonl",
		f.line("user", "demo-app", pad+"a senha do banco é VALUE-1\ndepois me avisa", nil),
		f.line("assistant", "demo-app", text(pad+"A senha é VALUE-2."), nil),
		f.line("user", "demo-app", "abre o painel com o usuário alice, a senha é VALUE-3 e me avisa", nil),
		f.line("user", "demo-app", pad+"a senha é:\nVALUE-4", nil),
		f.line("user", "demo-app", pad+"a senha é obrigatória no KEPT-5", nil))
	st := f.run()
	got := f.brain.texts()
	if strings.Contains(got, "VALUE-") || !strings.Contains(got, "KEPT-5") || !strings.Contains(got, "[line removed: spoken]") {
		t.Fatalf("stored:\n%s", got)
	}
	if st.Redacted != 2 || st.Dropped["secret"] != 2 {
		t.Fatalf("stats %+v, want 2 lines and 2 turns out", st)
	}
}
