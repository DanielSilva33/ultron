package main

import (
	"path/filepath"
	"testing"

	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// doctor and search leave a lock beside probes.jsonl; an uninstall that calls
// it "not Ultron's" keeps the whole home for it.
func TestUninstallDataTakesTheProbesLock(t *testing.T) {
	m, j, _ := installed(t)
	putFile(t, probesPath(m.home)+".lock", "", 0o600)
	kept := filepath.Join(m.home, "my notes.md")
	putFile(t, kept, "his", 0o600)
	out, err := m.uninstall(t, j, "--yes", "--data", "ultron")
	if err != nil || config.Exists(probesPath(m.home)+".lock") {
		t.Errorf("the lock of probes.jsonl stays: %v\n%s", err, out)
	}
	if !config.Exists(kept) {
		t.Error("a file that is not Ultron's went with the home")
	}
}
