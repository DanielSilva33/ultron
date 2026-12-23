package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"
)

// waiter polls until something is reached. It ends with one word on stdout
// and exit 0; what it says while it waits goes to stderr.
type waiter struct {
	poll      time.Duration
	out, errw io.Writer
	now       func() time.Time
	sleep     func(context.Context, time.Duration) error
}

func newWaiter(poll time.Duration, out, errw io.Writer) *waiter {
	return &waiter{poll: poll, out: out, errw: errw, now: time.Now, sleep: func(ctx context.Context, d time.Duration) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(d):
			return nil
		}
	}}
}

// waitAlive is how often a wait says that it lives.
const waitAlive = time.Hour

// until ends with the first word look has. state is what it sees meanwhile.
func (w *waiter) until(ctx context.Context, look func(now time.Time) (word, state string, err error)) error {
	var said time.Time
	for {
		now := w.now()
		word, state, err := look(now)
		if err != nil {
			return err
		}
		if word != "" {
			fmt.Fprintln(w.out, word)
			return nil
		}
		if said.IsZero() || now.Sub(said) >= waitAlive {
			fmt.Fprintf(w.errw, "%s waiting: %s\n", now.Format("15:04"), state)
			said = now
		}
		if err := w.sleep(ctx, w.poll); err != nil {
			if ctx.Err() != nil {
				return errors.New("stopped by a signal, nothing was reached")
			}
			return err
		}
	}
}

func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
}
