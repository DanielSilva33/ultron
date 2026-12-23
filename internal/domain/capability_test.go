package domain

import (
	"slices"
	"testing"
)

func TestClassAllows(t *testing.T) {
	cases := []struct {
		c    Class
		cap  Capability
		want bool
	}{
		{ClassEdge, CapIngest, true},
		{ClassEdge, CapRead, false},
		{ClassEdge, CapCurate, false},
		{ClassEdge, CapPropose, false},
		{ClassEdge, CapSearch, false},
		{ClassAgent, CapSearch, true},
		{ClassOperator, CapSearch, true},
		{Class("root"), CapSearch, false},
		{ClassAgent, CapRead, true},
		{ClassAgent, CapPropose, true},
		{ClassAgent, CapIngest, false},
		{ClassAgent, CapCurate, false},
		{ClassOperator, CapCurate, true},
		{ClassOperator, CapRead, true},
		{ClassOperator, CapIngest, false},
		{Class("root"), CapRead, false},
		{ClassEdge, CapGate, true},
		{ClassOperator, CapGate, true},
		{ClassAgent, CapGate, false},
		{Class("root"), CapGate, false},
		{ClassOperator, CapApprove, true},
		{ClassEdge, CapApprove, false},
		{ClassAgent, CapApprove, false},
		{Class("root"), CapApprove, false},
	}
	for _, tc := range cases {
		if got := tc.c.Allows(tc.cap); got != tc.want {
			t.Errorf("%s.Allows(%s) = %v, want %v", tc.c, tc.cap, got, tc.want)
		}
	}
	// The owner's browser reads, answers and suggests: nothing else, ever.
	owner := map[Capability]bool{CapRead: true, CapSearch: true, CapAnswer: true, CapSuggest: true}
	for _, c := range []Capability{CapIngest, CapRead, CapPropose, CapCurate, CapSearch, CapGate, CapHarvest, CapApprove, CapAnswer, CapSuggest} {
		if got := ClassOwner.Allows(c); got != owner[c] {
			t.Errorf("owner.Allows(%s) = %v", c, got)
		}
		speaks := c == CapAnswer || c == CapSuggest
		if speaks && (ClassAgent.Allows(c) || ClassEdge.Allows(c) || !ClassOperator.Allows(c)) {
			t.Errorf("%s is the owner's word: his browser and his token only", c)
		}
	}
	if _, ok := PrincipalOf(ClassOwner); ok || ClassOwner.Valid() || slices.Contains(Classes, ClassOwner) {
		t.Error("the owner's browser is a token class or moves items by itself")
	}
	if Class("root").Valid() || !ClassEdge.Valid() {
		t.Fatal("Valid is wrong")
	}
}
