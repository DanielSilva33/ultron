package domain

import (
	"strings"
	"testing"
)

func TestValidHarnessVersion(t *testing.T) {
	for v, want := range map[string]bool{
		"2.1.339": true, "2.1.345-beta+3": true, "A9": true, strings.Repeat("9", 32): true,
		"": false, strings.Repeat("9", 33): false, "2.1 339": false, "2.1;x": false, "2/1": false,
		"2.1_3": false, "2.1.3\n": false, "2.1.é": false,
	} {
		if got := ValidHarnessVersion(v); got != want {
			t.Errorf("%q: %v, want %v", v, got, want)
		}
	}
}

func TestCtxValidResolvedPM(t *testing.T) {
	pm := func(n int64) *int64 { return &n }
	for name, c := range map[string]struct {
		ctx  Ctx
		want bool
	}{
		"chain no share":  {Ctx{Method: CtxChain}, true},
		"chain 0":         {Ctx{Method: CtxChain, ResolvedPM: pm(0)}, true},
		"chain 1000":      {Ctx{Method: CtxChain, ResolvedPM: pm(1000)}, true},
		"chain 1001":      {Ctx{Method: CtxChain, ResolvedPM: pm(1001)}, false},
		"chain -1":        {Ctx{Method: CtxChain, ResolvedPM: pm(-1)}, false},
		"none with share": {Ctx{Method: CtxNone, ResolvedPM: pm(500)}, false},
		"none, no share":  {Ctx{Method: CtxNone}, true},
	} {
		if got := c.ctx.Valid(); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}
