package scanner

import (
	"slices"
	"testing"
)

// Told is what a caller keeps beyond the talk. A key that its own form gives
// away is refused in any text, so keeping it would only fill the list.
func TestToldIsOnlyWhatACredentialWordStandsBy(t *testing.T) {
	const digest = "9f1c2ab47de05583" + "b6a1f0c2d4e69a7b"
	for said, want := range map[string][]string{
		"a senha é gato1234":                  {"gato1234"},
		"usa gato1234 como senha":             {"gato1234"},
		"the password is swordfish":           nil, // held for its own talk only
		"a senha é gato 1234":                 {"gato 1234"},
		"the password is hunter 22, ok?":      {"hunter 22"},
		"postgres://app:" + "gato1234@db/app": {"gato1234"},
		"the image is " + digest:              nil,
		`the password page says "bad user"`:   nil,
		"the token expires in v2.1.0-rc1":     nil,
		"connect with gato1234":               nil,
	} {
		talk := &Talk{}
		talk.Hear(said)
		if got := talk.Told(); !slices.Equal(got, want) {
			t.Errorf("%q told %q, want %q", said, got, want)
		}
		if said == "the image is "+digest && !talk.Holds(digest) {
			t.Error("anchor: the digest is no value of the talk")
		}
	}
	talk := &Talk{}
	talk.Know("gato1234")
	if talk.Hear("connect with gato1234"); !talk.Holds("gato1234 again") || len(talk.Told()) > 0 {
		t.Errorf("a value known before: told again %q", talk.Told())
	}
}
