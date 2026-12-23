package domain

import "testing"

func TestQueryKeyFoldsCaseAndPunctuation(t *testing.T) {
	for in, want := range map[string]string{
		"Where do sessions LIVE?":   "where do sessions live",
		"  where do, sessions-live": "where do sessions live",
		"ULT-21b2: Rollback":        "ult 21b2 rollback",
		"Onde está a CHAVE?!":       "onde está a chave",
		"Onde esta\u0301 a chave":   "onde está a chave", // a decomposed á is the same letter
		"?!":                        "",
	} {
		if got := QueryKey(in); got != want {
			t.Errorf("QueryKey(%q) = %q, want %q", in, got, want)
		}
	}
	if QueryKey("onde está") == QueryKey("onde esta") {
		t.Error("an accent is a letter, not punctuation")
	}
}

func TestResultClass(t *testing.T) {
	for kind, want := range map[string]string{KindDoc: ResultDoc, KindLesson: ResultMemory, KindEpisode: ResultMemory, "turn": ResultTurn} {
		if got := ResultClass(kind); got != want {
			t.Errorf("%s: %s, want %s", kind, got, want)
		}
	}
}
