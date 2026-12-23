package api

import "time"

// MeterStepsPath serves the join of one plan meter's samples with the usage
// recorded between them. Aggregates only: no session, no content.
const MeterStepsPath = "/v1/meter/steps"

// The windows MeterStepsPath takes as ?window=, in minutes; the 5-hour one
// is the default.
const (
	FiveHourMinutes = 300
	SevenDayMinutes = 7 * 24 * 60
)

type MeterSteps struct {
	Meter         string           `json:"meter"`
	WindowMinutes int              `json:"window_minutes"`
	Since         time.Time        `json:"since"`
	Promotions    []MeterPromotion `json:"promotions"`
	Steps         []MeterStep      `json:"steps"`
}

// MeterPromotion is a period whose usage the meter counted at Scale.
type MeterPromotion struct {
	From   time.Time `json:"from"`
	To     time.Time `json:"to"`
	Scale  float64   `json:"scale"`
	Source string    `json:"source"`
}

// MeterStep is two consecutive samples of one window and the usage with
// From <= ts < To. Window is the reset time of the window's first sample.
type MeterStep struct {
	Window  time.Time    `json:"window"`
	From    time.Time    `json:"from"`
	To      time.Time    `json:"to"`
	FromPct float64      `json:"from_pct"`
	ToPct   float64      `json:"to_pct"`
	Usage   []MeterUsage `json:"usage"`
}

// MeterUsage sums the calls of one model in a step, apart per Scale (a step
// that crosses a promotion boundary has two rows for a model). Unsplit is
// the cache write of the calls that carry no TTL split.
type MeterUsage struct {
	Model     string  `json:"model"`
	Scale     float64 `json:"scale"`
	Calls     int64   `json:"calls"`
	Input     int64   `json:"input"`
	Output    int64   `json:"output"`
	CacheRead int64   `json:"cache_read"`
	W5m       int64   `json:"cache_write_5m"`
	W1h       int64   `json:"cache_write_1h"`
	Unsplit   int64   `json:"cache_write_unsplit"`
}

// MeterBucket is the usage of one model with cuts[Bucket-1] <= ts <
// cuts[Bucket], as the store returns it.
type MeterBucket struct {
	Bucket int
	MeterUsage
}
