package domain

import (
	"math"
	"slices"
	"time"
)

// LimitMeters are the meters that carry plan limits, mirrored by the meter
// CHECK in migration 0008. MeterNone has no limits.
var LimitMeters = []Meter{MeterAnthropicPlan, MeterOpenAIPlan}

func (m Meter) HasLimits() bool { return slices.Contains(LimitMeters, m) }

// MaxWindowMinutes is 31 days, the longest window a plan reports.
const MaxWindowMinutes = 44640

// Limit file shapes the edge can parse.
const (
	ShapePixel            = "pixel"
	ShapeClaudeStatusline = "claude-statusline"
)

var LimitShapes = []string{ShapePixel, ShapeClaudeStatusline}

// LimitSample is one window of one meter as the source reported it.
// Utilization is a percentage and may exceed 100.
type LimitSample struct {
	Meter         Meter
	WindowMinutes int
	Utilization   float64
	ResetsAt      *time.Time
	SampledAt     time.Time
}

// ValidUtilization is finite and non-negative.
func ValidUtilization(u float64) bool { return u >= 0 && !math.IsInf(u, 0) && !math.IsNaN(u) }

// LimitsResult: Changed is true when an inserted sample became the latest of
// its (meter, window).
type LimitsResult struct {
	Accepted  int
	Duplicate int
	Changed   bool
}

// LimitSampleRetention is how long a limit sample is kept.
const LimitSampleRetention = 365 * 24 * time.Hour

// PlanPromotion is a dated period in which a plan meter counts every token
// at Scale of its normal weight. Source is the vendor page that says so.
type PlanPromotion struct {
	Meter    Meter
	From, To time.Time // [From, To)
	Scale    float64
	Source   string
}

// PlanPromotions is the known list. Add a row only from a published page.
var PlanPromotions = []PlanPromotion{{
	Meter:  MeterAnthropicPlan,
	From:   time.Date(2026, 12, 21, 19, 0, 0, 0, time.UTC),
	To:     time.Date(2027, 1, 4, 0, 0, 0, 0, time.UTC),
	Scale:  0.5,
	Source: "https://support.claude.com/en/articles/19096155-holiday-2026-usage-promotion",
}}

// PlanScale is the weight a meter gives usage at a moment: 1 outside every
// promotion.
func PlanScale(ps []PlanPromotion, m Meter, at time.Time) float64 {
	for _, p := range ps {
		if p.Meter == m && !at.Before(p.From) && at.Before(p.To) {
			return p.Scale
		}
	}
	return 1
}
