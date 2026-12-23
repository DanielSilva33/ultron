package postgres

import (
	"context"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// TestALiveSignalIsOneItem: beside the loop's own of the same project, and
// each closes by its own word.
func TestALiveSignalIsOneItem(t *testing.T) {
	ctx := context.Background()
	svc, items, app := signalDB(t)
	obs := func(kind, reason string) domain.SignalObs {
		return domain.SignalObs{Project: "demo-app", Kind: kind, Fingerprint: "other-app", Reason: reason, Over: reason == ""}
	}
	res, err := svc.Report(ctx, domain.ClassAgent, obs(domain.SignalLane, domain.LaneNotRunning))
	loop := signalDo(t, res, err, true, "").ItemID
	bad := domain.LiveReason(domain.LiveCheckFailed, strings.Repeat("3f2a", 10))
	res, err = svc.Report(ctx, domain.ClassAgent, obs(domain.SignalLive, bad))
	site := signalDo(t, res, err, true, "").ItemID
	res, err = svc.Report(ctx, domain.ClassAgent, obs(domain.SignalLive, bad))
	signalDo(t, res, err, false, domain.HeldOpen)
	if n := itemCount(t, app, "id = '"+site+"' AND state = 'proposed' AND source_external_id = 'live-failed:other-app' AND title LIKE '%other-app: commit 3f2a3f2a3f2a %'"); n != 1 {
		t.Errorf("the item of the site: %d", n)
	}
	if _, err = svc.Report(ctx, domain.ClassAgent, obs(domain.SignalLive, "")); err != nil {
		t.Fatal(err)
	}
	if n := itemCount(t, app, "id = '"+site+"' AND state = 'dropped'"); n != 1 {
		t.Error("a pass does not close it")
	}
	if n := itemCount(t, app, "id = '"+loop+"' AND state = 'proposed'"); n != 1 {
		t.Error("a pass closed the item of the loop")
	}
	if err := items.Verify(ctx); err != nil {
		t.Errorf("the journal does not fold to the rows: %v", err)
	}
}
