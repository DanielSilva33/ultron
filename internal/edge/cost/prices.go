package cost

import "github.com/DanielSilva33/ultron/internal/api"

// Price is a model's list price in USD per million tokens.
type Price struct{ In, W5m, W1h, Hit, Out float64 }

// PriceSource and PriceRetrieved date the table: update both together, and
// never add a model whose price is not on the page.
const (
	PriceSource    = "https://platform.claude.com/docs/en/about-claude/pricing"
	PriceRetrieved = "2026-12-22"
)

type modelPrice struct {
	Price
	long *Price // the price of a call whose prompt is over api.LongPrompt
}

var prices = map[string]modelPrice{
	"claude-fable-5-2":  {Price: Price{In: 8, W5m: 10, W1h: 16, Hit: 0.20, Out: 40}},
	"claude-opus-5-6":   {Price: Price{In: 4, W5m: 5, W1h: 8, Hit: 0.20, Out: 20}},
	"claude-opus-5-5":   {Price: Price{In: 4, W5m: 5, W1h: 8, Hit: 0.20, Out: 20}},
	"claude-sonnet-5-6": {Price: Price{In: 2, W5m: 2.5, W1h: 4, Hit: 0.10, Out: 10}},
	"claude-sonnet-5-5": {Price: Price{In: 2, W5m: 2.5, W1h: 4, Hit: 0.10, Out: 10}},
	"claude-haiku-5-5": {Price: Price{In: 0.10, W5m: 0.125, W1h: 0.20, Hit: 0.01, Out: 0.50},
		long: &Price{In: 0.50, W5m: 0.625, W1h: 1, Hit: 0.05, Out: 2.50}},
}

// PriceOf is the price of a model's calls; ok is false for a model the
// table does not list (unpriced, never 0).
func PriceOf(model string, long bool) (Price, bool) {
	p, ok := prices[model]
	if long && p.long != nil {
		return *p.long, true
	}
	return p.Price, ok
}

// Tiered reports whether a model's price depends on the prompt size, so
// its long and short calls stay apart.
func Tiered(model string) bool { return prices[model].long != nil }

// IsLong classifies one call by its prompt size.
func IsLong(input, cacheRead, cacheWrite int64) bool {
	return input+cacheRead+cacheWrite > api.LongPrompt
}
