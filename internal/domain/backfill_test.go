package domain

import "testing"

func TestBackfillEndIsKilled(t *testing.T) {
	ty := TypeOf(BackfillEndHook, "", "")
	if ty != EventBackfillEnd || StatusAfter(ty, "") != RunKilled {
		t.Fatalf("%s -> %s", ty, StatusAfter(ty, ""))
	}
}
