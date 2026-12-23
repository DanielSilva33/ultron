package domain

import (
	"fmt"
	"time"
)

// DefaultCtxNoticeTokens is the main-session context (one call's input +
// cache read + cache write) that raises a checkpoint notice.
const DefaultCtxNoticeTokens = 120_000

// MaxCtxNoticeTokens caps the threshold far above any context window, and
// keeps Rearm (Threshold*5) from overflowing.
const MaxCtxNoticeTokens = 10_000_000

// CtxGauge raises one notice per upward crossing of Threshold and re-arms
// only once a call drops below Rearm, so a session hovering at the line
// raises nothing more until a /clear or a compaction brings it down.
// The zero value is off.
type CtxGauge struct{ Threshold int64 }

// Rearm is 5/6 of Threshold: 100k at the 120k default.
func (g CtxGauge) Rearm() int64 { return g.Threshold * 5 / 6 }

func (g CtxGauge) On() bool { return g.Threshold > 0 }

// Step folds one call into the gauge's state: it returns whether the call
// raises a notice and whether the gauge is armed after it.
func (g CtxGauge) Step(armed bool, ctx int64) (notice, armedAfter bool) {
	switch {
	case !g.On():
		return false, armed
	case armed && ctx > g.Threshold:
		return true, false
	case !armed && ctx < g.Rearm():
		return false, true
	}
	return false, armed
}

// CallCtx is the context one call carried.
func CallCtx(r UsageRow) int64 { return r.Input + r.CacheRead + r.CacheCreation }

// CtxNotice is one upward crossing by a main session's call.
type CtxNotice struct {
	MessageID string
	Session   string
	TS        time.Time
	Ctx       int64
	Threshold int64
}

// CtxNoticeText is the notice as the feed and `ultron runs` print it. It
// carries counts and an id prefix only. ctx rounds up and threshold down,
// so a crossing never prints as "120k > 120k".
func CtxNoticeText(session string, ctx, threshold int64) string {
	return fmt.Sprintf("main %s ctx %dk > %dk: checkpoint + /clear", session[:min(8, len(session))], (ctx+999)/1000, threshold/1000)
}
