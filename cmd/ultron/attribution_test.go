package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/edge/attr/attrfix"
)

var hashRe = regexp.MustCompile(`[0-9a-f]{64}`)

// The dry run's share histogram counts the calls the gate dropped: a hash
// scheme drift resolves nothing, ships no chain row, and must still show 0%.
func TestAttributionDryShowsBelowGateShares(t *testing.T) {
	root := t.TempDir()
	var lines []string
	for _, l := range attrfix.Demo("s1", "/Users/alice/code/demo-app") {
		lines = append(lines, hashRe.ReplaceAllStringFunc(l, func(h string) string {
			d := sha256.Sum256([]byte(h))
			return hex.EncodeToString(d[:])
		}))
	}
	dir := filepath.Join(root, "demo-app")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "s1.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err := attributionDry(root, "s1", &out)
	if err == nil || !strings.Contains(out.String(), "unattributed unresolved=4\n") ||
		!strings.Contains(out.String(), "resolved min=0% p1=0% p5=0% median=0%\n") {
		t.Fatalf("err=%v\n%s", err, out.String())
	}
}
