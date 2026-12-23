// Package searchlog records answered searches and gets, off the request
// path: Search and Get only queue, one worker scans and writes. A full queue
// or a failing store loses entries and counts them; no caller ever waits.
package searchlog

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

type Store interface {
	AddSearch(ctx context.Context, e domain.SearchEntry) error
	AddGet(ctx context.Context, e domain.GetEntry) error
	Hit(ctx context.Context, memoryID string) error
}

const (
	// QueueSize is far above what three agents search in one writeTimeout.
	QueueSize    = 256
	writeTimeout = 5 * time.Second
	drainTimeout = 2 * time.Second
	// warnEvery bounds the log lines of a store that keeps failing.
	warnEvery = time.Minute
)

// Recorder is the queue and its worker.
type Recorder struct {
	store           Store
	log             *slog.Logger
	queue           chan any // domain.SearchEntry or domain.GetEntry
	stop            chan struct{}
	done            chan struct{}
	once            sync.Once
	dropped, failed atomic.Int64
	warned          time.Time // the worker's
}

// New starts the worker; Close ends it.
func New(store Store, log *slog.Logger, size int) *Recorder {
	r := &Recorder{store: store, log: log, queue: make(chan any, size), stop: make(chan struct{}), done: make(chan struct{})}
	go r.run()
	return r
}

// Search queues one answered search and reports whether it had room.
func (r *Recorder) Search(e domain.SearchEntry) bool { return r.push(e) }

// Get queues one answered get and reports whether it had room.
func (r *Recorder) Get(e domain.GetEntry) bool { return r.push(e) }

// Lost counts what this process did not record: entries the full queue
// refused, and entries the store failed to write.
func (r *Recorder) Lost() (dropped, failed int64) {
	return r.dropped.Load(), r.failed.Load()
}

func (r *Recorder) push(e any) bool {
	select {
	case r.queue <- e:
		return true
	default:
		r.dropped.Add(1)
		return false
	}
}

// Close writes what is queued, for at most drainTimeout, and stops the
// worker. An entry pushed later is never written.
func (r *Recorder) Close() {
	r.once.Do(func() { close(r.stop) })
	<-r.done
}

func (r *Recorder) run() {
	defer close(r.done)
	for {
		select {
		case e := <-r.queue:
			r.write(context.Background(), e)
		case <-r.stop:
			ctx, cancel := context.WithTimeout(context.Background(), drainTimeout)
			defer cancel()
			for {
				select {
				case e := <-r.queue:
					r.write(ctx, e)
				default:
					return
				}
			}
		}
	}
}

func (r *Recorder) write(ctx context.Context, e any) {
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	var err error
	switch e := e.(type) {
	case domain.SearchEntry:
		err = r.store.AddSearch(ctx, scrub(e))
	case domain.GetEntry:
		// Being opened is a use of a memory; being listed is not. No quota
		// holds here: cap it before anything ranks by hits or last_used_at.
		if e.Class == domain.ResultMemory {
			err = r.store.Hit(ctx, e.What)
		}
		err = errors.Join(err, r.store.AddGet(ctx, e))
	}
	if err == nil {
		return
	}
	n := r.failed.Add(1)
	if now := time.Now(); now.Sub(r.warned) >= warnEvery {
		r.warned = now
		r.log.Warn("search_log_failed", "error", errorClass(err), "failed", n, "dropped", r.dropped.Load())
	}
}

// scrub keeps a query the scanner flags as the rule's name only. A query is
// typed or dictated, so a password said in a sentence counts too.
func scrub(e domain.SearchEntry) domain.SearchEntry {
	if rule := scanner.ScanTalk(e.Query); rule != "" {
		e.Query, e.Flagged = rule, true
	}
	e.Key = domain.QueryKey(e.Query)
	return e
}

// errorClass never quotes the error: a store's text can hold the row.
func errorClass(err error) string {
	if pg, ok := errors.AsType[*pgconn.PgError](err); ok {
		return "sqlstate " + pg.Code
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	return "store"
}
