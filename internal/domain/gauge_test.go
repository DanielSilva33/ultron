package domain

import "testing"

func TestCtxGaugeHysteresis(t *testing.T) {
	g := CtxGauge{Threshold: 120_000}
	armed := true
	var raised []int
	for i, ctx := range []int64{90_000, 132_000, 140_000, 110_000, 125_000, 99_000, 121_000, 119_000} {
		var n bool
		n, armed = g.Step(armed, ctx)
		if n {
			raised = append(raised, i)
		}
	}
	// 132k crosses; 140k, and 125k after a dip that stays above 100k, do not;
	// 121k after 99k crosses again.
	if len(raised) != 2 || raised[0] != 1 || raised[1] != 6 {
		t.Fatalf("raised at %v", raised)
	}
	if n, a := (CtxGauge{}).Step(true, 1e9); n || !a {
		t.Fatal("the zero gauge is off")
	}
	if got := CtxNoticeText("0123456789abcdef", 132_400, 120_000); got != "main 01234567 ctx 133k > 120k: checkpoint + /clear" {
		t.Fatal(got)
	}
	if got := CtxNoticeText("sess", 120_500, 120_000); got != "main sess ctx 121k > 120k: checkpoint + /clear" {
		t.Fatal(got)
	}
}
