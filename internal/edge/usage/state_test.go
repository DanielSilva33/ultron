package usage

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/domain"
)

func stateKeys(t *testing.T, state string) map[string]int64 {
	t.Helper()
	b, err := os.ReadFile(state)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]int64
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("state %s: %v", b, err)
	}
	return m
}

// A .tmp left wider than 0600 is narrowed on write: the rename would
// otherwise publish its mode as the state file's. One transcript means one
// save: a second would create a fresh .tmp and hide the leftover.
func TestStateWriteResetsTmpMode(t *testing.T) {
	root, state, _ := oneFile(t, mainLines...)
	if err := os.MkdirAll(filepath.Dir(state), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(state+".tmp", []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(state+".tmp", 0o644); err != nil {
		t.Fatal(err)
	}
	if err := (&Adapter{Root: root, StatePath: state, Client: &recorder{}, Policy: demoPolicy}).Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(state)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("state file mode %v (%v), want 0600", fi.Mode().Perm(), err)
	}
	if len(stateKeys(t, state)) != 1 {
		t.Errorf("state %v", stateKeys(t, state))
	}
}

// An unreadable or corrupt state file never backfills: every transcript
// starts at its current size, under its hashed key, and only lines written
// afterwards ship. The warning is logged once.
func TestUnreadableStateStartsAtCurrentSize(t *testing.T) {
	cases := map[string]func(state string) error{
		"garbage":  func(s string) error { return os.WriteFile(s, []byte("{{"), 0o600) },
		"null":     func(s string) error { return os.WriteFile(s, []byte("null"), 0o600) },
		"negative": func(s string) error { return os.WriteFile(s, []byte(`{"/Users/alice/x.jsonl":-1}`), 0o600) },
		"unreadable": func(s string) error {
			if err := os.WriteFile(s, []byte("{}"), 0o600); err != nil {
				return err
			}
			return os.Chmod(s, 0)
		},
	}
	for name, corrupt := range cases {
		t.Run(name, func(t *testing.T) {
			if name == "unreadable" && os.Getuid() == 0 {
				t.Skip("root reads a 0000 file")
			}
			root, state, main := setup(t)
			if err := os.MkdirAll(filepath.Dir(state), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := corrupt(state); err != nil {
				t.Fatal(err)
			}
			var logs bytes.Buffer
			rec := &recorder{}
			a := &Adapter{Root: root, StatePath: state, Client: rec, Policy: demoPolicy,
				Log: slog.New(slog.NewJSONHandler(&logs, nil))}
			ctx := context.Background()
			if err := a.Sweep(ctx); err != nil {
				t.Fatal(err)
			}
			if len(rec.rows) != 0 {
				t.Fatalf("backfilled %v", ids(rec.rows))
			}
			appendRaw(t, main, strings.Replace(subLines[0], "msg_C", "msg_new", 1)+"\n")
			late := filepath.Join(root, "-Users-alice-code-demo-app", "late.jsonl")
			writeLines(t, late, []string{strings.Replace(subLines[0], "msg_C", "msg_late", 1)}, os.O_TRUNC)
			if err := a.Sweep(ctx); err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(ids(rec.rows), ","); got != "msg_late,msg_new" {
				t.Errorf("shipped %q, want msg_late,msg_new", got)
			}
			if n := strings.Count(logs.String(), "usage_state_unreadable"); n != 1 {
				t.Errorf("unreadable logged %d times\n%s", n, logs.String())
			}
			for k := range stateKeys(t, state) {
				if k != offKey(main) && strings.HasSuffix(k, sess+".jsonl") {
					t.Errorf("state names a pre-existing transcript: %s", k)
				}
			}
		})
	}
}

// Cursors of transcripts gone from a complete walk are dropped, by path and
// by hashed key; a walk that could not read a directory prunes nothing.
func TestCursorsOfDeletedTranscriptsArePruned(t *testing.T) {
	root, state, main := setup(t)
	sub := filepath.Join(root, "-Users-alice-code-demo-app", sess, "subagents", "agent-a0123456789abcdef.jsonl")
	offDir := filepath.Join(root, "-Users-alice-code-secret-lab")
	off := filepath.Join(offDir, "off.jsonl")
	writeLines(t, off, []string{strings.Replace(subLines[0], "demo-app", "secret-lab", 1)}, os.O_TRUNC)
	pol := func() ([]string, domain.Policy, error) {
		r, p, err := demoPolicy()
		p.Tiers = map[string]domain.Tier{"secret-lab": domain.TierOff}
		return r, p, err
	}
	a := &Adapter{Root: root, StatePath: state, Client: &recorder{}, Policy: pol}
	ctx := context.Background()
	if err := a.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	keys := stateKeys(t, state)
	if _, ok := keys[offKey(off)]; !ok || len(keys) != 3 {
		t.Fatalf("state %v, want main, sub and the hashed off cursor", keys)
	}

	if os.Getuid() != 0 {
		if err := os.Chmod(offDir, 0); err != nil {
			t.Fatal(err)
		}
		if err := a.Sweep(ctx); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(offDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, ok := a.cursors[off]; !ok {
			t.Fatal("a partial walk pruned the cursor of an unread transcript")
		}
	}

	for _, p := range []string{sub, off} {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if keys := stateKeys(t, state); len(keys) != 1 || keys[main] == 0 {
		t.Errorf("state %v, want only the main cursor", keys)
	}
	// A restart reads the pruned file: nothing stale comes back.
	b := &Adapter{Root: root, StatePath: state, Client: &recorder{}, Policy: pol}
	if err := b.load(); err != nil || len(b.cursors) != 1 || len(b.hashed) != 0 {
		t.Errorf("reloaded cursors %v hashed %v (%v)", b.cursors, b.hashed, err)
	}
}

// An absent Root is a partial walk: the off project's cursor survives a sweep
// with the transcript tree moved away, so re-enabling the project later does
// not backfill what was written while it was off.
func TestAbsentRootPrunesNothing(t *testing.T) {
	root, state, _ := setup(t)
	offDir := filepath.Join(root, "-Users-alice-code-secret-lab")
	off := filepath.Join(offDir, "off.jsonl")
	writeLines(t, off, []string{strings.Replace(subLines[0], "demo-app", "secret-lab", 1)}, os.O_TRUNC)
	appendRaw(t, off, strings.Replace(subLines[0], "demo-app", "secret-lab", 1)+"\n")
	isOff := true
	pol := func() ([]string, domain.Policy, error) {
		r, p, err := demoPolicy()
		if isOff {
			p.Tiers = map[string]domain.Tier{"secret-lab": domain.TierOff}
		}
		return r, p, err
	}
	rec := &recorder{}
	a := &Adapter{Root: root, StatePath: state, Client: rec, Policy: pol}
	ctx := context.Background()
	if err := a.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := stateKeys(t, state)[offKey(off)]; !ok {
		t.Fatal("setup: no hashed off cursor")
	}
	moved := root + ".away"
	if err := os.Rename(root, moved); err != nil {
		t.Fatal(err)
	}
	if err := a.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(moved, root); err != nil {
		t.Fatal(err)
	}
	if _, ok := stateKeys(t, state)[offKey(off)]; !ok {
		t.Fatal("a sweep with the root absent pruned the off cursor")
	}
	isOff = false
	before := len(rec.rows)
	b := &Adapter{Root: root, StatePath: state, Client: rec, Policy: pol}
	if err := b.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	for _, r := range rec.rows[before:] {
		if r.MessageID == "msg_C" {
			t.Errorf("off-era row shipped: %v", ids(rec.rows[before:]))
		}
	}
}

// A symlink planted at the .tmp name is refused: following it would truncate
// and chmod whatever it points at.
func TestStateTmpSymlinkRefused(t *testing.T) {
	root, state, _ := oneFile(t, mainLines...)
	if err := os.MkdirAll(filepath.Dir(state), 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(target, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, state+".tmp"); err != nil {
		t.Fatal(err)
	}
	err := (&Adapter{Root: root, StatePath: state, Client: &recorder{}, Policy: demoPolicy}).Sweep(context.Background())
	if err == nil {
		t.Fatal("save through a symlinked .tmp succeeded")
	}
	b, rerr := os.ReadFile(target)
	fi, serr := os.Stat(target)
	if rerr != nil || serr != nil || string(b) != "keep" || fi.Mode().Perm() != 0o644 {
		t.Errorf("target touched: %q mode %v (%v %v)", b, fi.Mode().Perm(), rerr, serr)
	}
}

// A transcript that cannot be opened is warned about without its path, and
// its cursor stays where it was.
func TestUnopenableTranscriptWarnsPathless(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root opens a 0000 file")
	}
	root, state, main := setup(t)
	var logs bytes.Buffer
	rec := &recorder{}
	a := &Adapter{Root: root, StatePath: state, Client: rec, Policy: demoPolicy,
		Log: slog.New(slog.NewJSONHandler(&logs, nil))}
	ctx := context.Background()
	if err := a.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	cursor := a.cursors[main]
	if cursor == 0 {
		t.Fatal("setup: no cursor")
	}
	appendRaw(t, main, strings.Replace(subLines[0], "msg_C", "msg_new", 1)+"\n")
	if err := os.Chmod(main, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(main, 0o600)
	rec.rows = nil
	if err := a.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	out := logs.String()
	if !strings.Contains(out, "usage_transcript_unreadable") {
		t.Fatalf("no warn\n%s", out)
	}
	if strings.Contains(out, root) || strings.Contains(out, filepath.Base(main)) || strings.Contains(out, "demo-app") {
		t.Errorf("warn names the transcript path\n%s", out)
	}
	if a.cursors[main] != cursor || len(rec.rows) != 0 {
		t.Errorf("cursor %d -> %d, shipped %v", cursor, a.cursors[main], ids(rec.rows))
	}
}
