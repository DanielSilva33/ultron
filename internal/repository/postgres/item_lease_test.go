package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// The lease verbs pass the journal's CHECK as ultron_app, attempts survives
// the row, and the fold agrees with it.
func TestItemLeaseJournal(t *testing.T) {
	svc, _, _ := itemDB(t)
	at := itemT0
	svc.Now = func() time.Time { return at }
	itemAdd(t, svc, "DEMO-1", itemSpec(), domain.ItemReady)
	lease := domain.ItemData{LeaseS: int64(domain.DefaultItemLease / time.Second)}
	step := func(op domain.ItemOp, want domain.ItemState, attempts int) {
		t.Helper()
		at = at.Add(domain.DefaultItemLease)
		if it := itemMove(t, svc, itBrain, "DEMO-1", op, lease, want); it.Attempts != attempts {
			t.Errorf("%s: %d attempts, want %d", op, it.Attempts, attempts)
		}
		if it, err := svc.Get(context.Background(), "DEMO-1"); err != nil || it.State != want || it.Attempts != attempts {
			t.Errorf("%s: the row holds %s, %d attempts, %v; want %s, %d", op, it.State, it.Attempts, err, want, attempts)
		}
	}
	itemClaim(t, svc, "DEMO-1")
	step(domain.OpRenew, domain.ItemRunning, 0)
	step(domain.OpExpire, domain.ItemReady, 1)
	itemClaim(t, svc, "DEMO-1")
	step(domain.OpExpire, domain.ItemReady, 2)
	itemClaim(t, svc, "DEMO-1")
	step(domain.OpExpire, domain.ItemBlocked, 3)
	if err := svc.Verify(context.Background()); err != nil {
		t.Error(err)
	}
}
