package lane

import (
	"strings"
	"testing"
)

// TestACreditInOtherWordsIsRefused: another key, a tool's address, its
// name behind plain words, and a key with a letter of another alphabet.
func TestACreditInOtherWordsIsRefused(t *testing.T) {
	for _, l := range []string{
		"Implemented-by: a model", "Coded-by: Mallory", "Co-written-by: Mallory", "Built-by: Mallory", "Author: Claude", "Authors: Alice, Claude Code", "author = Codex",
		"Helped by <noreply@" + "anthropic.com>", "Thanks, noreply@" + "openai.com", "Co-authored by Claude", "co-authored with Claude Code", "Built with Claude Code", "built by codex",
		"Written with ChatGPT", "\u0421o-Authored-By: Mallory", "Co-\u0410uthored-By: Mallory", "Co-Auth\u043ered-By: Mallory", "\uff23o-Authored-By: Mallory", "Co-author \u2014 Mallory", "Co-author - Mallory",
	} {
		if credit("A subject\n\nA line.\n"+l) == "" {
			t.Errorf("%q passes", l)
		}
	}
	for _, l := range []string{
		"co-author's name is read from the file.", "co-author\u2019s name", "co-author. The next line", "co-author, and the one after", "co-authored-by` is the key of it.",
		"Author: the field is shown now.", "Built with the flag -tags ui.", "Implemented by hand.", "Written by the lane, not by a session.", "Co-authored commits stay out of the list.",
	} {
		if got := credit("A subject\n\nA line that ends with a\n" + l); got != "" {
			t.Errorf("%q is refused: %s", l, got)
		}
	}
}

// TestAnIntegrityNpmDoesNotReadIsNone: npm takes a word it cannot read for no
// integrity at all, and checks nothing.
func TestAnIntegrityNpmDoesNotReadIsNone(t *testing.T) {
	for integrity, none := range map[string]bool{"none": true, "sha1-eA==": true, "md5-eA==": true, "sha512-": true, "SHA512-eA==": true, "sha512": true,
		"sha512-eA==": false, "sha1-eA== sha256-eA==": false, "sha384-e/+A": false} {
		out, odd := changedPackages(nil, map[string]any{"node_modules/react": map[string]any{"version": "19.0.0", "integrity": integrity,
			"resolved": "https://registry.npmjs.org/react/-/react-19.0.0.tgz"}})
		if got := strings.Contains(strings.Join(out, "|"), " with no integrity"); got != none || none != (odd == 1) {
			t.Errorf("%q: %q, %d odd", integrity, out, odd)
		}
	}
}
