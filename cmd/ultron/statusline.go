package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/governor"
	"github.com/DanielSilva33/ultron/internal/edge/limits"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

// statuslineMain never fails loud: on a non-zero exit, or with nothing
// printed, Claude Code blanks the line.
func statuslineMain(in io.Reader, out io.Writer) {
	defer func() {
		if recover() != nil {
			fmt.Fprintln(out, "ultron")
		}
	}()
	statusline(in, out, time.Now())
}

// statusline reads the documented JSON of the status line, field by field, so
// that one of an odd type does not hide the others. It asks no one: the
// agents at work are the ones the edge agent last wrote down.
func statusline(in io.Reader, out io.Writer, now time.Time) {
	var raw map[string]json.RawMessage
	// One value, not all of stdin: the writer may leave it open.
	if json.NewDecoder(io.LimitReader(in, 1<<20)).Decode(&raw) != nil || len(raw) == 0 {
		fmt.Fprintln(out, "ultron: no session on stdin")
		return
	}
	var parts []string
	var model struct {
		Name string `json:"display_name"`
	}
	if _ = json.Unmarshal(raw["model"], &model); model.Name != "" {
		parts = append(parts, scanner.Truncate(plain(model.Name), 40))
	}
	var ctx struct {
		Used *float64 `json:"used_percentage"`
	}
	if _ = json.Unmarshal(raw["context_window"], &ctx); ctx.Used != nil {
		parts = append(parts, "ctx "+tint(*ctx.Used, fmt.Sprintf("%.0f%%", *ctx.Used)))
	}
	var rate map[string]json.RawMessage
	_ = json.Unmarshal(raw["rate_limits"], &rate)
	home, homeErr := config.Home()
	path := ""
	if homeErr == nil {
		path = statuslineFile(home)
	}
	windows, _ := limits.Keep(path, rate, now) // `ultron doctor` says that none is kept
	for _, w := range windows {
		parts = append(parts, meterPart(w, now))
	}
	var cost struct {
		USD *float64 `json:"total_cost_usd"`
	}
	if _ = json.Unmarshal(raw["cost"], &cost); cost.USD != nil {
		parts = append(parts, fmt.Sprintf("$%.2f", *cost.USD))
	}
	if homeErr == nil {
		if st, fail := governor.Load(governor.StatePath(home), now); fail == "" && st.Board != nil && len(st.Board.Agents) > 0 {
			parts = append(parts, agentCount(len(st.Board.Agents)))
		}
	}
	if len(parts) == 0 {
		parts = []string{"ultron"}
	}
	fmt.Fprintln(out, strings.Join(parts, " │ "))
}

// statuslineFile is the first source the status line itself feeds, "" for
// none: a file of another shape or plan has another writer.
func statuslineFile(home string) string {
	u, err := config.LoadUser(home)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	srcs, _ := u.LimitSources(home)
	for _, s := range srcs {
		if s.Shape != domain.ShapeClaudeStatusline || s.Meter != domain.MeterAnthropicPlan {
			continue
		}
		if filepath.Dir(s.Path) == home && !config.Exists(home) {
			return "" // a line of the settings is no reason to make a home
		}
		return s.Path
	}
	return ""
}

func meterPart(w api.LimitWindowIn, now time.Time) string {
	full := int(math.Round(min(w.Utilization, 100) / 100 * 8))
	s := windowName(w.Minutes) + " " + tint(w.Utilization, strings.Repeat("█", full)+strings.Repeat("░", 8-full)+fmt.Sprintf(" %.0f%%", w.Utilization))
	if at, err := time.Parse(time.RFC3339, w.ResetsAt); err == nil {
		s += " ↻" + span(at.Sub(now))
	}
	return s
}

func windowName(minutes int) string {
	if minutes%1440 == 0 {
		return fmt.Sprintf("%dd", minutes/1440)
	}
	return fmt.Sprintf("%dh", minutes/60)
}

// span is a duration in at most two units: 45s, 12m, 2h05m, 3d4h.
func span(d time.Duration) string {
	m := int(d / time.Minute)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", max(0, int(d/time.Second)))
	case m < 60:
		return fmt.Sprintf("%dm", m)
	case m < 1440:
		return fmt.Sprintf("%dh%02dm", m/60, m%60)
	case m%1440 < 60:
		return fmt.Sprintf("%dd", m/1440)
	}
	return fmt.Sprintf("%dd%dh", m/1440, m%1440/60)
}

// tint colours by how full it is, unless NO_COLOR is set (no-color.org).
func tint(pct float64, s string) string {
	if os.Getenv("NO_COLOR") != "" {
		return s
	}
	c := "32"
	if pct >= 80 {
		c = "31"
	} else if pct >= 50 {
		c = "33"
	}
	return "\033[" + c + "m" + s + "\033[0m"
}

func agentCount(n int) string {
	if n == 1 {
		return "1 agent"
	}
	return fmt.Sprintf("%d agents", n)
}

// plain drops what would move a terminal's cursor or its text.
func plain(s string) string {
	return strings.Map(func(r rune) rune {
		if scanner.Control(r) || scanner.Bidi(r) {
			return -1
		}
		return r
	}, s)
}
