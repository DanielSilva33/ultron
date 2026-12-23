package cost

// USD prices t tokens.
func (p Price) USD(t Split) Split { return usd(t, p) }

// Units is an amount in USD as the model's uncached input tokens, so costs
// compare across models.
func (p Price) Units(usd float64) float64 {
	if p.In == 0 {
		return 0
	}
	return usd / p.In * 1e6
}

// Carried is what n tokens cost once they sit in a context: one cache write
// at the call that adds them, then a cache read on each of the later calls.
func (p Price) Carried(n float64, w1h bool, reads int) float64 {
	w := p.W5m
	if w1h {
		w = p.W1h
	}
	return n * (w + float64(reads)*p.Hit) / 1e6
}
