package lane

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestBornIsTheSameUnderEveryLocale: the executor and a halt may be started
// from two terminals, and a start time that differs kills nothing.
func TestBornIsTheSameUnderEveryLocale(t *testing.T) {
	seen := map[string]bool{}
	for _, env := range [][2]string{{"C", "UTC"}, {"pt_BR.UTF-8", "America/Sao_Paulo"}, {"ja_JP.UTF-8", "Asia/Tokyo"}} {
		t.Setenv("LC_ALL", env[0])
		t.Setenv("LANG", env[0])
		t.Setenv("TZ", env[1])
		seen[Born(os.Getpid())] = true
	}
	if len(seen) != 1 || seen[""] {
		t.Errorf("one process, several start times: %v", seen)
	}
}

// brokenPS fails for every process but this one, once it has a child in the
// group it is asked about, and writes down which it was. The caller runs
// beside no other test.
func brokenPS(t *testing.T, childFile string) (asked func() int, mend func()) {
	t.Helper()
	said := filepath.Join(t.TempDir(), "asked")
	fake := filepath.Join(t.TempDir(), "ps")
	script := fmt.Sprintf(`#!/bin/sh
[ "$4" = %d ] && exec /bin/ps "$@"
i=0; while [ ! -s '%s' ] && [ $i -lt 250 ]; do sleep 0.02; i=$((i+1)); done
echo "$4" >'%s'
echo "ps: resource temporarily unavailable" >&2
exit 1
`, os.Getpid(), childFile, said)
	if err := os.WriteFile(fake, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	real := ps
	t.Cleanup(func() { ps = real })
	ps = fake
	return func() int {
		b, _ := os.ReadFile(said)
		pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		return pid
	}, func() { ps = real }
}

// A session with no start time is one that no later executor could end, so it
// does not start: its whole group is gone and the caller has the reason.
func TestSessionWithNoStartTimeIsEnded(t *testing.T) {
	child := filepath.Join(t.TempDir(), "pid")
	asked, mend := brokenPS(t, child)
	s := fake(t, "hang", "PID_OUT="+child)
	s.Wall, s.Idle = 5*time.Second, 5*time.Second
	started := false
	s.Started = func(_ int, born string) error { started = true; return nil }
	o, err := s.Run(context.Background())
	mend()
	if err == nil || !strings.Contains(err.Error(), "start time") || started {
		t.Errorf("got %+v, %v, journaled %v; want a failed start", o, err, started)
	}
	b, _ := os.ReadFile(child)
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if leader := asked(); leader == 0 || pid == 0 {
		t.Fatalf("anchor: leader %d, child %d", leader, pid)
	} else if !gone(pid) || groupLives(leader) {
		t.Errorf("the group of %d, child %d, outlived its failed start", leader, pid)
	}
}

// In the lane it is one failed start in the journal, and the next one runs.
func TestAStartWithNoPSIsTriedAgain(t *testing.T) {
	r, b, _, play := looper(t, "DEMO-1")
	write(t, play, "there", "1")
	_, mend := brokenPS(t, filepath.Join(play, "there"))
	if err := r.Once(context.Background()); err == nil || !strings.Contains(err.Error(), "start time") {
		t.Errorf("the first start: %v", err)
	}
	es := entries(t, r)
	if last := es[len(es)-1]; last.Kind != EntryNotStarted || last.Item != "DEMO-1" || Fold(es, time.Now()).Open != nil {
		t.Errorf("journal %+v", es)
	}
	mend()
	if err := r.Once(context.Background()); err != nil || b.state("DEMO-1") != "review" {
		t.Errorf("the second start: %v, %s", err, b.state("DEMO-1"))
	}
	for _, e := range entries(t, r) {
		if e.Kind == EntryStart && e.Born == "" {
			t.Errorf("a start nobody can end: %+v", e)
		}
	}
}
