package install

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// hookKinds are the events docs/install.md#register-the-hook lists.
var hookKinds = []string{"SessionStart", "SessionEnd", "SubagentStart", "SubagentStop", "Stop", "StopFailure",
	"PreToolUse", "PostToolUse", "PostToolUseFailure", "PreCompact", "PostCompact", "PermissionDenied"}

const childTimeout = 10 * time.Second

// Checker runs a candidate binary against a scratch home. Setup writes that
// home's config; its fixture project is registered nowhere, so the hook
// contract is exit 0 and no output for every event.
type Checker struct {
	Setup func(home string) error
	Bench int // timed hook runs, 0 for none
	// Current is the binary to compare the hook's time with, if it exists.
	Current string
	Best    string // one more to compare with, see Fastest
	Command string // how messages name ultron, "" for just that
	Out     io.Writer
}

// Check returns the first red one, or the hook's time (0 without Bench).
func (c Checker) Check(ctx context.Context, bin, sha string) (p95 time.Duration, err error) {
	home, err := c.scratch()
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(home)
	v, err := c.run(ctx, home, bin, childTimeout, "version")
	if err != nil {
		return 0, err
	}
	if f := strings.Fields(v); len(f) < 2 || f[0] != sha || f[1] != "dirty=false" {
		return 0, fmt.Errorf("`version` says %q, not a clean %s", v, sha)
	}
	steps := []struct {
		wait time.Duration
		args []string
	}{
		{childTimeout, []string{"doctor", "--config"}},
		{2 * time.Minute, []string{"doctor", "--canary"}},
	}
	for _, s := range steps {
		if _, err := c.run(ctx, home, bin, s.wait, s.args...); err != nil {
			return 0, err
		}
	}
	if c.Bench > 0 {
		cur := c.Current
		if _, err := os.Stat(cur); err != nil {
			cur = ""
		}
		var slow bool
		var said string
		if cur == "" && c.Best == "" {
			p95, slow, said, err = c.firstBench(ctx, bin)
		} else {
			p95, slow, said, err = c.bench(ctx, bin, cur, c.Best)
		}
		if err != nil {
			return 0, err
		}
		if slow {
			return 0, errors.New("too slow: " + said)
		}
		fmt.Fprintf(c.Out, "ok %s\n", said)
	}
	return p95, c.hooks(ctx, home, bin)
}

// Hooks sends one event of each kind through bin into a scratch home.
func (c Checker) Hooks(ctx context.Context, bin string) error {
	home, err := c.scratch()
	if err != nil {
		return err
	}
	defer os.RemoveAll(home)
	return c.hooks(ctx, home, bin)
}

func (c Checker) hooks(ctx context.Context, home, bin string) error {
	payloads, err := payloadPerKind()
	if err != nil {
		return err
	}
	for i, kind := range hookKinds {
		cctx, cancel := context.WithTimeout(ctx, childTimeout)
		cmd := command(cctx, bin, "hook")
		cmd.Dir, cmd.Env, cmd.Stdin = home, scratchEnv(home), bytes.NewReader(payloads[kind])
		out, err := cmd.CombinedOutput()
		cancel()
		if err != nil {
			return fmt.Errorf("hook %s: %w", kind, err)
		}
		if len(out) > 0 {
			return fmt.Errorf("hook %s printed %d bytes, want none", kind, len(out))
		}
		lines, bad, err := spoolLines(config.SpoolDir(home), nil)
		if err != nil {
			return err
		}
		if len(lines) != i+1 || bad > 0 {
			return fmt.Errorf("hook %s: %d spool lines and %d hook errors after %d events", kind, len(lines), bad, i+1)
		}
	}
	fmt.Fprintf(c.Out, "ok hook, %d kinds\n", len(hookKinds))
	return nil
}

func (c Checker) scratch() (string, error) {
	home, err := os.MkdirTemp("", "ultron-check-")
	if err != nil {
		return "", err
	}
	if err := c.Setup(home); err != nil {
		os.RemoveAll(home)
		return "", err
	}
	return home, nil
}

func (c Checker) run(ctx context.Context, home, bin string, wait time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	cmd := command(ctx, bin, args...)
	cmd.Dir, cmd.Env = home, scratchEnv(home)
	out, err := output(cmd)
	name := strings.Join(args, " ")
	if err != nil {
		return "", fmt.Errorf("`%s` failed: %w", name, err)
	}
	fmt.Fprintf(c.Out, "ok %s\n", name)
	return out, nil
}

// scratchEnv points every home at the scratch one and the brain at a closed
// port: a candidate reads no live token and reaches no live brain.
func scratchEnv(home string) []string {
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		return strings.HasPrefix(kv, "ULTRON_") || strings.HasPrefix(kv, "HOME=") || strings.HasPrefix(kv, "ANTHROPIC_")
	})
	return append(env, "HOME="+home, "ULTRON_HOME="+home, "ULTRON_BRAIN_URL=http://127.0.0.1:1")
}

func payloadPerKind() (map[string][]byte, error) {
	out := map[string][]byte{}
	_, ps := edge.Fixtures()
	for _, p := range ps {
		var h struct {
			Name string `json:"hook_event_name"`
		}
		if json.Unmarshal(p, &h) == nil && out[h.Name] == nil {
			out[h.Name] = p
		}
	}
	if out["PostCompact"] == nil { // no capture: PreCompact's fields under its name
		out["PostCompact"] = bytes.Replace(out["PreCompact"], []byte(`"PreCompact"`), []byte(`"PostCompact"`), 1)
	}
	for _, k := range hookKinds {
		if len(out[k]) == 0 {
			return nil, errors.New("no fixture for the hook event " + k)
		}
	}
	return out, nil
}

type spoolLine struct {
	TS     time.Time `json:"ts"`
	Event  string    `json:"event"`
	Err    string    `json:"err"`
	HookUS int64     `json:"hook_us"`
}

// spoolLines reads the complete lines of every day file past from[file],
// moves from (unless nil) past them and counts the hook errors among them.
func spoolLines(dir string, from map[string]int64) (lines []spoolLine, bad int, err error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if err != nil {
		return nil, 0, err
	}
	for _, f := range files {
		b, err := readFrom(f, from[filepath.Base(f)])
		if err != nil {
			return nil, 0, err
		}
		for len(b) > 0 {
			line, rest, whole := bytes.Cut(b, []byte("\n"))
			if !whole {
				break
			}
			b = rest
			if from != nil {
				from[filepath.Base(f)] += int64(len(line)) + 1
			}
			var l spoolLine
			if json.Unmarshal(line, &l) != nil || l.Event == "hook_error" {
				bad++
			}
			lines = append(lines, l)
		}
	}
	return lines, bad, nil
}

func readFrom(path string, off int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return nil, err
	}
	return io.ReadAll(f)
}
