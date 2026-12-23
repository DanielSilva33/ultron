package main

import (
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

// A try sends the newest turns only, and still hears the older ones: a password
// told in one would leave in the agent's words before the next.
func TestATryStillHearsTheOlderTurns(t *testing.T) {
	row := func(role, ts, text, withheld string) api.TurnRow {
		return api.TurnRow{Role: role, TS: "2026-12-01T12:00:0" + ts + "Z", Text: text, Withheld: withheld}
	}
	reqs := []api.TurnsRequest{
		{Turns: []api.TurnRow{row(domain.TurnHuman, "1", "an old session", "")}},
		{Turns: []api.TurnRow{row(domain.TurnHuman, "2", "a senha é gato1234", "secret"), row(domain.TurnHuman, "3", "usa gato1234 como senha", ""),
			row(domain.TurnFinal, "4", "Conectei com gato1234.", ""), row(domain.TurnHuman, "5", "boa", "")}},
	}
	out, n := newest(reqs, 1)
	if n != 1 || len(out) != 1 || len(out[0].Turns) != 4 {
		t.Fatalf("%d turns, %+v", n, out)
	}
	for i, want := range []string{"secret", "older", "", ""} {
		if got := out[0].Turns[i]; got.Withheld != want || got.Text != reqs[1].Turns[i].Text {
			t.Errorf("turn %d: %+v, want withheld %q", i, got, want)
		}
	}
	if reqs[1].Turns[1].Withheld != "" {
		t.Error("the caller's turns were changed")
	}
}
