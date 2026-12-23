package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestDoctorNamesATornLine(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ULTRON_MEMORY_DIR", filepath.Join(home, "memory"))
	look := func() string {
		var out bytes.Buffer
		_ = memoryCheck(context.Background(), home, "http://127.0.0.1:1", &out) // red: there is no token
		return out.String()
	}
	if out := look(); !strings.Contains(out, "journal   0 lines verified") || strings.Contains(out, "torn") {
		t.Fatalf("anchor:\n%s", out)
	}
	putFile(t, filepath.Join(home, "memory", "journal", "torn-2026-12-5470-0123456789ab.part"), `{"seq":11`, 0o600)
	if out := look(); !strings.Contains(out, "torn      1 last line(s)") || !strings.Contains(out, "torn-2026-12-5470-0123456789ab.part") {
		t.Errorf("got\n%s", out)
	}
}
