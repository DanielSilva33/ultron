package postgres

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/service/auth"
)

func TestOwnerCodeIsTradedOnce(t *testing.T) {
	ctx := context.Background()
	_, app, su := itemDB(t)
	now := itemT0
	o := &auth.Owner{Store: Owner{Pool: app}, Now: func() time.Time { return now }}
	code, expires, err := o.Code(ctx)
	if err != nil || !expires.Equal(now.Add(5*time.Minute)) {
		t.Fatalf("code: %v %v", expires, err)
	}
	var won atomic.Int32
	var token atomic.Value
	var wg sync.WaitGroup
	for range 8 { // under the ten wrong ones that tire it
		wg.Go(func() {
			if c, _, err := o.Trade(ctx, code); err == nil {
				won.Add(1)
				token.Store(c)
			} else if err != auth.ErrOwnerCode {
				t.Errorf("trade: %v", err)
			}
		})
	}
	wg.Wait()
	if won.Load() != 1 {
		t.Fatalf("one code opened %d browsers", won.Load())
	}
	c := token.Load().(string)
	if s, ok, err := o.Session(ctx, c); err != nil || !ok || !s.Since.Equal(now) || !s.Until.Equal(now.Add(domain.OwnerSessionTTL)) {
		t.Fatalf("session: %v %v %v", s, ok, err)
	}
	var kept string
	if err := su.QueryRow(ctx, `SELECT string_agg(x, ' ') FROM (SELECT owner_code::text AS x FROM owner_code UNION ALL SELECT owner_session::text FROM owner_session) a`).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(kept, code) || strings.Contains(kept, c) || !strings.Contains(kept, auth.Hash(c)) {
		t.Error("the tables hold more than hashes")
	}

	seen := func() (at time.Time) {
		t.Helper()
		if err := su.QueryRow(ctx, `SELECT last_seen FROM owner_session WHERE hash = $1`, auth.Hash(c)).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at.UTC()
	}
	for _, step := range []struct{ after, want time.Duration }{{30 * time.Second, 0}, {90 * time.Second, 90 * time.Second}} {
		now = itemT0.Add(step.after)
		if _, ok, err := o.Session(ctx, c); !ok || err != nil || !seen().Equal(itemT0.Add(step.want)) {
			t.Errorf("after %s: %v %v, seen %s", step.after, ok, err, seen())
		}
	}

	now = itemT0.Add(domain.OwnerSessionTTL)
	if _, ok, err := o.Session(ctx, c); ok || err != nil {
		t.Errorf("past its end: %v %v", ok, err)
	}
	now = itemT0
	late, _, err := o.Code(ctx)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(domain.OwnerCodeTTL)
	if _, _, err := o.Trade(ctx, late); err != auth.ErrOwnerCode {
		t.Errorf("an old code: %v", err)
	}
}

func TestOwnerEndAll(t *testing.T) {
	ctx := context.Background()
	_, app, su := itemDB(t)
	o := &auth.Owner{Store: Owner{Pool: app}, Now: func() time.Time { return itemT0 }}
	var tokens []string
	for range 3 {
		code, _, err := o.Code(ctx)
		if err != nil {
			t.Fatal(err)
		}
		c, _, err := o.Trade(ctx, code)
		if err != nil {
			t.Fatal(err)
		}
		tokens = append(tokens, c)
	}
	open, _, err := o.Code(ctx)
	if err != nil {
		t.Fatal(err)
	}
	live := func() (n int) {
		for _, c := range tokens {
			if _, ok, err := o.Session(ctx, c); err != nil {
				t.Fatal(err)
			} else if ok {
				n++
			}
		}
		return n
	}
	if err := o.End(ctx, tokens[0]); err != nil || live() != 2 {
		t.Fatalf("one ended: %v, %d live", err, live())
	}
	if n, err := o.EndAll(ctx); err != nil || n != 2 || live() != 0 {
		t.Fatalf("all ended: %d %v, %d live", n, err, live())
	}
	if _, _, err := o.Trade(ctx, open); err != auth.ErrOwnerCode {
		t.Errorf("a code outlived the close: %v", err)
	}

	for _, c := range []struct {
		role, table, priv string
		want              bool
	}{{"ultron_app", "owner_session", "SELECT", true}, {"ultron_app", "owner_session", "DELETE", false}, {"ultron_app", "owner_session", "UPDATE", false},
		{"ultron_ro", "owner_session", "SELECT", false}, {"ultron_ro", "owner_code", "SELECT", false}} {
		var got bool
		if err := su.QueryRow(ctx, `SELECT has_table_privilege($1, $2, $3)`, c.role, c.table, c.priv).Scan(&got); err != nil || got != c.want {
			t.Errorf("%s %s on %s: %v %v", c.role, c.priv, c.table, got, err)
		}
	}
	for col, want := range map[string]bool{"ended_at": true, "last_seen": true, "expires_at": false, "hash": false} {
		var got bool
		if err := su.QueryRow(ctx, `SELECT has_column_privilege('ultron_app', 'owner_session', $1, 'UPDATE')`, col).Scan(&got); err != nil || got != want {
			t.Errorf("update of %s: %v %v", col, got, err)
		}
	}
}
