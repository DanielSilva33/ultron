package card

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

// MaxBytes caps a card: it is pasted into a successor's brief.
const MaxBytes = 1536

const (
	maxCommits = 10
	maxDirty   = 12
	maxSubject = 72
)

// WIP is the snapshot line: Ref and SHA on success, else Note.
type WIP struct{ Ref, SHA, Note string }

// Options drive Build. Cwd, an absolute path from the operator, overrides
// the run's recorded cwd; it must still be in the run's project folder
// (see resolveDir).
type Options struct {
	Cwd        string
	NoSnapshot bool
	Now        time.Time
	Local      Local
}

// Build reads the brain, resolves and reads the worktree's git state, then
// snapshots it and renders the card. Only a brain error fails it: an
// unknown or refused cwd is a card line.
func Build(ctx context.Context, c *brainclient.Client, run string, o Options) (string, error) {
	d, err := c.GetRun(ctx, run)
	if err != nil {
		return "", err
	}
	var g Git
	var w WIP
	switch dir, refusal := resolveDir(ctx, d, o); {
	case refusal != "":
		g, w = Git{Err: refusal}, WIP{Note: "skipped"}
	default:
		if g = ReadGit(ctx, dir, o.Local); g.Err != "" {
			w = WIP{Note: "skipped"}
		} else if o.NoSnapshot {
			w = WIP{Note: "skipped (--no-snapshot)"}
		} else if sha, err := Snapshot(ctx, dir, run, o.Local); err != nil {
			w = WIP{Note: "failed: " + err.Error()}
		} else {
			w = WIP{Ref: "refs/wip/" + run, SHA: sha}
		}
	}
	return Render(d, g, w, o.Now), nil
}

// Render is deterministic: the same inputs give the same bytes, at most
// MaxBytes of them. Events show the tool and its outcome, never content.
func Render(d api.RunDetail, g Git, w WIP, now time.Time) string {
	r := d.Run
	var b strings.Builder
	at := r.LastSeen
	if r.EndedAt != nil {
		at = *r.EndedAt
	}
	fmt.Fprintf(&b, "%s %s · %s/%s · %s %s (%s ago) after %s · %s in / %s out\n",
		opt(r.Item), printable(r.Agent), opt(r.Model), opt(r.Effort), printable(r.Status), at.UTC().Format("15:04Z"),
		dur(now.Sub(at)), dur(at.Sub(r.StartedAt)),
		count(r.Tokens.Input+r.Tokens.CacheRead+r.Tokens.CacheWrite), count(r.Tokens.Output))
	fmt.Fprintf(&b, "run %s · project %s\n", printable(r.ID), printable(r.ProjectSlug))
	switch {
	case g.Err != "":
		fmt.Fprintf(&b, "git: %s\n", clip(g.Err, 160))
	case g.Head == "":
		b.WriteString("git: no commits yet\n")
	case g.Base == "":
		fmt.Fprintf(&b, "base ? (no default branch) → head %s\n", g.Head)
	default:
		fmt.Fprintf(&b, "base %s (%s) → head %s · %d commits\n", g.Base, printable(g.Branch), g.Head, len(g.Commits))
		for i, c := range g.Commits {
			if i == maxCommits {
				fmt.Fprintf(&b, "  … +%d more\n", len(g.Commits)-maxCommits)
				break
			}
			fmt.Fprintf(&b, "  %s %s\n", c.SHA, clip(c.Subject, maxSubject))
		}
	}
	if g.Err == "" {
		dirty := g.Dirty
		more := ""
		if len(dirty) > maxDirty {
			dirty, more = dirty[:maxDirty], fmt.Sprintf(" · +%d more", len(g.Dirty)-maxDirty)
		}
		fmt.Fprintf(&b, "dirty (%d): %s%s\n", len(g.Dirty), or(printable(strings.Join(dirty, " · ")), "none"), more)
	}
	if w.Ref != "" {
		fmt.Fprintf(&b, "wip: %s %s\n", w.Ref, w.SHA)
	} else {
		fmt.Fprintf(&b, "wip: %s\n", clip(w.Note, 120))
	}
	if m := d.LastMark; m != nil {
		fmt.Fprintf(&b, "last mark: %q (%s)\n", clip(m.Text, 200), m.TS.UTC().Format("15:04Z"))
	} else {
		b.WriteString("last mark: none\n")
	}
	evs := make([]string, 0, len(d.Events))
	for _, e := range d.Events {
		evs = append(evs, event(e))
	}
	fmt.Fprintf(&b, "last events: %s\n", or(strings.Join(evs, " · "), "none"))
	return capBytes(b.String(), MaxBytes)
}

func event(e api.RunEvent) string {
	tool := opt(e.Tool)
	switch {
	case e.Type == "tool_denied":
		return tool + " denied"
	case e.Type == "commit":
		return tool + " commit"
	case e.ExitCode != nil:
		return fmt.Sprintf("%s exit %d", tool, *e.ExitCode)
	case e.Type == "tool_fail":
		return tool + " failed"
	}
	return tool
}

func opt(s *string) string {
	if s == nil || *s == "" {
		return "-"
	}
	return printable(*s)
}

func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func dur(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%dd%02dh", int(d.Hours())/24, int(d.Hours())%24)
}

func count(n int64) string {
	switch {
	case n < 1000:
		return fmt.Sprint(n)
	case n < 1_000_000:
		return fmt.Sprintf("%dk", n/1000)
	}
	return fmt.Sprintf("%.1fM", float64(n)/1e6)
}

// clip makes agent-authored text safe for a terminal, then caps it.
func clip(s string, max int) string {
	if s = printable(s); len(s) <= max {
		return s
	}
	return capBytes(s, max)
}

// capBytes cuts s to max bytes on a rune boundary, ending in "…".
func capBytes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max - len("…")
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

// printable drops C0, DEL and C1 controls (ESC included), so a commit
// subject cannot drive the terminal the card prints to (OSC 52, CSI), and
// format characters, line/paragraph separators and the other default
// ignorables (bidi overrides, zero-width, Hangul fillers, variation
// selectors, CGJ), so it cannot reorder or hide what the card shows. Each
// run of dropped characters shows as one U+FFFD, so the operator sees the
// text carried them.
func printable(s string) string {
	var b strings.Builder
	dropped := false
	for _, r := range s {
		if scanner.Control(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp,
			unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector) {
			if !dropped {
				b.WriteRune(utf8.RuneError)
			}
			dropped = true
			continue
		}
		dropped = false
		b.WriteRune(r)
	}
	return b.String()
}
