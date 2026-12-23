package guard

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// A refusal is counted by the name of its rule, so every one needs a name,
// and the name must not carry a word of the call.
func TestEveryRefusalHasAName(t *testing.T) {
	cases, root := loadCases(t)
	g := newGuard(t, exampleRules(t), root)
	names := NewNames(g.Rules)
	texts := map[string]bool{}
	for _, s := range append(g.reasons(), sentences...) {
		texts[s] = true
	}
	found := map[string]bool{}
	name := func(what string, v Verdict) {
		if !v.Denied() {
			return
		}
		n := names.Of(v.Sentence())
		if n == OtherRule || !texts[n] {
			t.Errorf("%s: no name for %q", what, v.Reason)
		}
		if n != names.Of(v.Reason) {
			t.Errorf("%s: another name without the head", what)
		}
		found[n] = true
	}
	for _, c := range cases {
		v, _ := g.Check(c.Payload)
		name(c.Name, v)
	}
	for _, c := range reviewCases {
		v, _ := g.Check(bashCall(c.command, c.agent, filepath.Join(root, c.cwd)))
		name(c.command, v)
	}
	if len(found) < 40 {
		t.Errorf("only %d rules were named", len(found))
	}
	for _, open := range []func() (*Guard, error){
		func() (*Guard, error) { return nil, errors.New("torn {file}") },
		func() (*Guard, error) { panic("no") },
		func() (*Guard, error) { time.Sleep(time.Second); return g, nil },
	} {
		o := options(open)
		o.Timeout = 50 * time.Millisecond
		name("a broken guard", Run(bytes.NewReader(bashCall("ls", "", root)), o))
	}
	name("a broken payload", Run(strings.NewReader("{"), options(func() (*Guard, error) { return g, nil })))
	if got := NewNames(nil).Of("the word swordfish"); got != OtherRule {
		t.Errorf("an unknown sentence is named %q", got)
	}
}

func TestObservedFileIsBounded(t *testing.T) {
	file := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	line := func(i int) []byte { return []byte(strings.Repeat(string(rune('a'+i%26)), 49) + "\n") }
	for i := range 100 {
		if err := appendBounded(file, line(i), 1000); err != nil {
			t.Fatal(err)
		}
		b, _ := os.ReadFile(file)
		if len(b) > 1000 || len(b)%50 != 0 || !bytes.HasSuffix(b, line(i)) || i > 30 && len(b) < 400 {
			t.Fatalf("after %d lines: %d bytes", i+1, len(b))
		}
	}
	if fi, _ := os.Stat(file); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode())
	}
	link := filepath.Join(t.TempDir(), "l")
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	if appendBounded(link, line(0), 1000) == nil {
		t.Error("wrote through a link")
	}
	pipe := filepath.Join(t.TempDir(), "p")
	if err := syscall.Mkfifo(pipe, 0o644); err != nil {
		t.Fatal(err)
	}
	if appendBounded(pipe, line(0), 1000) == nil {
		t.Error("wrote to a pipe")
	}
	if fi, _ := os.Lstat(pipe); fi.Mode().Perm() != 0o644 {
		t.Error("changed a pipe")
	}
}

// A hook that is killed while it trims leaves every line it found: the trim
// is seen whole or not at all.
func TestATrimIsNeverSeenHalf(t *testing.T) {
	file := filepath.Join(t.TempDir(), "f")
	line := []byte(strings.Repeat("a", 99) + "\n")
	if err := os.WriteFile(file, bytes.Repeat(line, 40), 0o600); err != nil {
		t.Fatal(err)
	}
	stop, small := make(chan struct{}), make(chan int)
	go func() {
		least := 4000
		for {
			select {
			case <-stop:
				small <- least
				return
			default:
				b, _ := os.ReadFile(file)
				least = min(least, len(b))
			}
		}
	}()
	for range 3000 {
		if err := appendBounded(file, line, 4000); err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	if least := <-small; least < 1900 {
		t.Errorf("a reader saw %d bytes", least)
	}
}

// Another hook that holds the lock for too long costs the trim, not the line.
func TestALineIsNotLostToTheLock(t *testing.T) {
	file := filepath.Join(t.TempDir(), "f")
	f, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	if err := appendBounded(file, []byte("x\n"), 1000); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(file); string(b) != "x\n" {
		t.Errorf("%q", b)
	}
}

// The hooks of one turn run side by side, the very first ones too.
func TestObserveInParallel(t *testing.T) {
	home := t.TempDir()
	var wg sync.WaitGroup
	for range 40 {
		wg.Go(func() {
			if err := Observe(home, bashCall("x", "", "/"), Verdict{Reason: "nested shell too deep to verify."}, nil, time.Unix(0, 0)); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	b, _ := os.ReadFile(filepath.Join(home, ObservedName))
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 40 {
		t.Fatalf("%d lines", len(lines))
	}
	for _, l := range lines {
		if l != lines[0] {
			t.Fatalf("two keys were in use:\n%s\n%s", l, lines[0])
		}
	}
	if left, _ := filepath.Glob(filepath.Join(home, "*")); len(left) != 2 {
		t.Errorf("left in the home: %v", left)
	}
}

// Beat leaves one line on the first call of a day, with the counts of the
// days before it, and loses no call of many at once.
func TestBeat(t *testing.T) {
	home := t.TempDir()
	day := time.Date(2026, 12, 22, 23, 59, 0, 0, time.UTC)
	if at, _, _, err := LastBeat(home); err != nil || !at.IsZero() {
		t.Errorf("never called: %v %v", at, err)
	}
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := Beat(home, i%4 == 0, day); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if at, asked, denied, err := LastBeat(home); err != nil || time.Since(at) > time.Minute || asked != 40 || denied != 10 {
		t.Errorf("the last call: %v %d %d %v", at, asked, denied, err)
	}
	for _, later := range []time.Duration{2 * time.Minute, 3 * time.Minute, 72 * time.Hour} {
		if err := Beat(home, true, day.Add(later)); err != nil {
			t.Fatal(err)
		}
	}
	b, _ := os.ReadFile(filepath.Join(home, ObservedName))
	want := `{"ts":"2026-12-22T23:59:00Z","called":true,"asked":0,"refused":0}
{"ts":"2026-12-23T00:01:00Z","called":true,"asked":40,"refused":10,"since":"2026-12-22"}
{"ts":"2026-12-25T23:59:00Z","called":true,"asked":2,"refused":2,"since":"2026-12-23"}
`
	if string(b) != want {
		t.Errorf("%s", b)
	}
	if left, _ := filepath.Glob(filepath.Join(home, "guard-asked-*")); len(left) != 1 {
		t.Errorf("left %v", left)
	}
	if err := Beat(filepath.Join(home, "gone"), true, day); err == nil {
		t.Error("it made a home")
	}
}
