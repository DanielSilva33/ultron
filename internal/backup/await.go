package backup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// startingUp is cannot_connect_now, the one refusal that time mends.
const startingUp = "57P03"

// Probe says whether the database answers. One that refuses the login does:
// the dump tells what is wrong with it.
func (d DB) Probe(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, ProbeTimeout)
	defer cancel()
	conn, err := d.connect(ctx, "")
	if err == nil {
		_ = conn.Close(ctx)
		return nil
	}
	if no := (*pgconn.PgError)(nil); errors.As(err, &no) && no.Code != startingUp {
		return nil
	}
	return err
}

// Await looks again after every until all looks are good, for limit at most:
// what is still away then is the run's to tell. Its error is the end of ctx.
func Await(ctx context.Context, log *slog.Logger, every, limit time.Duration, looks ...func(context.Context) error) error {
	most, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	for told := false; ; {
		var away error
		for _, look := range looks {
			if away = look(most); away != nil {
				break
			}
		}
		if away == nil {
			return nil
		}
		if !told {
			told = true
			log.Info("backup_waits", "for", limit.String(), "error", away.Error())
		}
		select {
		case <-most.Done():
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("ended while it waited for the database and the repository: %w", err)
			}
			return nil
		case <-time.After(every):
		}
	}
}
