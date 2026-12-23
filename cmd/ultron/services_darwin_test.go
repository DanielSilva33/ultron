package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/deploy/launchd"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// launchd itself takes the job, runs it and lets it go. The label is this
// test's own.
func TestServiceUnderLaunchd(t *testing.T) {
	if launchctl("print", guiDomain()) != nil {
		t.Skip("no login session")
	}
	user := filepath.Join(t.TempDir(), "Alice & Doe")
	slug := fmt.Sprintf("ultron-trial%d", os.Getpid())
	s := serviceOf(user, slug, "agent", launchctl)
	t.Cleanup(func() { _ = launchctl("bootout", s.target()) })
	bin, ran := filepath.Join(user, "bin", "trial"), filepath.Join(user, "ran")
	putFile(t, bin, "#!/bin/sh\necho \"$1 $ULTRON_HOME\" > '"+ran+"'\nexec sleep 60\n", 0o755)
	var err error
	s.want, err = launchd.Fill(launchd.Agent, map[string]string{"__ULTRON_BIN__": bin, "__HOME__": user, "__NAME__": slug, "__ULTRON_HOME__": "/tmp/a <b> & c"})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 { // the second one replaces a job that runs
		_ = os.Remove(ran)
		s.write, s.start = true, true
		if err := s.apply(&bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 100 && !config.Exists(ran); i++ {
			time.Sleep(100 * time.Millisecond)
		}
		if b, _ := os.ReadFile(ran); strings.TrimSpace(string(b)) != "agent /tmp/a <b> & c" {
			t.Fatalf("the job ran as %q", b)
		}
	}
	err = s.end()
	if on, lerr := s.loaded(); err != nil || on || lerr != nil {
		t.Fatalf("after the end: %v, loaded %v, %v", err, on, lerr)
	}
}
