package auth

import (
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/domain"
)

func TestAuthenticate(t *testing.T) {
	tokens := map[domain.Class]string{}
	hashes := map[domain.Class]string{}
	for _, c := range domain.Classes {
		tok, err := Generate(c)
		if err != nil {
			t.Fatal(err)
		}
		tokens[c], hashes[c] = tok, Hash(tok)
	}
	a, err := NewAuthenticator(hashes)
	if err != nil {
		t.Fatal(err)
	}
	for c, tok := range tokens {
		got, err := a.Authenticate(tok)
		if err != nil || got != c {
			t.Errorf("Authenticate(%s token) = %q, %v", c, got, err)
		}
	}
	// A forged class prefix must not change the outcome.
	forged := strings.Replace(tokens[domain.ClassEdge], "ult_edge_", "ult_operator_", 1)
	for _, bad := range []string{"", "x", forged, tokens[domain.ClassAgent] + "x", hashes[domain.ClassAgent]} {
		if _, err := a.Authenticate(bad); err == nil {
			t.Errorf("Authenticate(%q) accepted", bad)
		}
	}
}

func TestNewAuthenticatorRejectsBadInput(t *testing.T) {
	if _, err := NewAuthenticator(map[domain.Class]string{"root": Hash("x")}); err == nil {
		t.Error("unknown class accepted")
	}
	if _, err := NewAuthenticator(map[domain.Class]string{domain.ClassEdge: "abc"}); err == nil {
		t.Error("short hash accepted")
	}
}
