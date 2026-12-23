package backup

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
)

// A server that refuses the login is there; the run says what is wrong.
func TestProbeOfTheDatabase(t *testing.T) {
	for code, there := range map[string]bool{"57P03": false, "": false, "28P01": true, "3D000": true} {
		err := DB{URL: pgtest.Refusing(t, func() string { return code }), Password: "utest-secret"}.Probe(t.Context())
		if (err == nil) != there || err != nil && strings.Contains(err.Error(), "utest-secret") {
			t.Errorf("SQLSTATE %q: %v", code, err)
		}
	}
	silent, err := net.Listen("tcp", "127.0.0.1:0") // the kernel accepts, nobody answers
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if err := (DB{URL: "postgres://ultron@" + silent.Addr().String() + "/ultron?sslmode=disable"}).Probe(ctx); err == nil {
		t.Error("a silent server is there")
	}
}

func TestAwait(t *testing.T) {
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	away := errors.New("away")
	n := 0
	third := func(context.Context) error {
		if n++; n < 3 {
			return away
		}
		return nil
	}
	there := func(context.Context) error { return nil }
	if err := Await(t.Context(), quiet, time.Millisecond, time.Minute, there, third); err != nil || n != 3 {
		t.Errorf("all there at the third look: %v after %d", err, n)
	}
	for name, look := range map[string]func(context.Context) error{
		"away":  func(context.Context) error { return away },
		"hangs": func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() },
	} {
		start := time.Now()
		if err := Await(t.Context(), quiet, time.Millisecond, 100*time.Millisecond, there, look); err != nil {
			t.Errorf("%s: %v, want a run that tells it", name, err)
		}
		if d := time.Since(start); d < 90*time.Millisecond || d > 5*time.Second {
			t.Errorf("%s: over after %s", name, d)
		}
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(20*time.Millisecond, cancel)
		if err := Await(ctx, quiet, time.Hour, time.Hour, look); !errors.Is(err, context.Canceled) {
			t.Errorf("%s, stopped: %v", name, err)
		}
	}
}
