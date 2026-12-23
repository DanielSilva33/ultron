package embed

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// slowEmbedder takes the measured time of granite on the CPU (ADR-0004): a
// full piece 230 ms, a question 18 ms. slots requests run at once, the others
// wait in line. Run it in a synctest bubble: the time is not waited for.
type slowEmbedder struct {
	slots chan struct{}
	mu    sync.Mutex
	// asking counts the questions inside; crossed the batches of the pass
	// that started beside one.
	asking, crossed int
	question        time.Duration
}

func newSlow(slots int) *slowEmbedder {
	return &slowEmbedder{slots: make(chan struct{}, slots), question: 3 * time.Millisecond}
}

const (
	perRequest = 15 * time.Millisecond
	perByte    = 150 * time.Microsecond
)

func (f *slowEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	d := perRequest
	question := texts[0] == "question"
	f.mu.Lock()
	if question {
		d += f.question
		f.asking++
		defer func() { f.mu.Lock(); f.asking--; f.mu.Unlock() }()
	} else {
		d += time.Duration(len(strings.Join(texts, ""))) * perByte
		if f.asking > 0 {
			f.crossed++
		}
	}
	f.mu.Unlock()
	select {
	case f.slots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-f.slots }()
	select {
	case <-time.After(d):
		return make([][]float32, len(texts)), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type noSearch struct{}

func (noSearch) SearchVector(context.Context, domain.VectorQuery) ([]domain.LexicalHit, error) {
	return nil, nil
}

var full, short = []int{1500, 1500, 1200, 200, 90}, []int{1500, 200, 90, 90, 200}

// pieces is a corpus of n pieces of these sizes in turn, and what one pass
// over it takes with whole pages and nobody asking.
func pieces(n int, sizes []int) (cs []domain.EmbedChunk, whole time.Duration) {
	for i := range n {
		size := sizes[i%len(sizes)]
		cs = append(cs, domain.EmbedChunk{ID: int64(i + 1), Header: "h", Body: strings.Repeat("x", size)})
		whole += time.Duration(size+2) * perByte
	}
	return cs, whole + time.Duration((n+page-1)/page)*perRequest
}

func TestAQuestionDoesNotWaitForThePass(t *testing.T) {
	t.Run("full pieces", func(t *testing.T) { askDuringAPass(t, 400, full) })
	t.Run("short pieces", func(t *testing.T) { askDuringAPass(t, 800, short) })
}

func askDuringAPass(t *testing.T, n int, sizes []int) {
	synctest.Test(t, func(t *testing.T) {
		cs, whole := pieces(n, sizes)
		s := &Service{Queries: newSlow(1), Store: &fakeStore{chunks: cs, rest: 100_000}, Search: noSearch{}, Space: space}
		start := time.Now()
		var took time.Duration
		over := make(chan struct{})
		go func() {
			defer close(over)
			if st, err := s.Sync(t.Context()); err != nil || st.Embedded != len(cs) {
				t.Errorf("the pass: %+v, %v: want all %d embedded", st, err, len(cs))
			}
			took = time.Since(start)
		}()
		var waits []time.Duration
		for asking := true; asking; {
			select {
			case <-over:
				asking = false
			case <-time.After(time.Duration(900+len(waits)*37%240) * time.Millisecond): // at any point of a batch
				at := time.Now()
				if _, err := s.Query(t.Context(), domain.LexicalQuery{Text: "question"}); err != nil {
					t.Errorf("a question at %v: %v", at.Sub(start), err)
				}
				waits = append(waits, time.Since(at))
			}
		}
		slices.Sort(waits)
		if p95 := waits[len(waits)*95/100]; len(waits) < 40 || p95 >= 300*time.Millisecond {
			t.Errorf("p95 of %d questions during the pass: %v, want under 300ms", len(waits), p95)
		}
		t.Logf("%d questions, p95 %v; the pass %v, alone with whole pages %v", len(waits), waits[len(waits)*95/100], took, whole)
		if took > whole*6/5 {
			t.Errorf("the pass took %v, want at most a fifth over %v", took, whole)
		}
	})
}

// An embedder with room for both would still make the question share its CPU.
func TestThePassAsksForNothingWhileAQuestionWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cs, _ := pieces(64, full)
		em := newSlow(4)
		em.question = 700 * time.Millisecond
		s := &Service{Queries: em, Store: &fakeStore{chunks: cs, rest: 100_000}, Search: noSearch{}, Space: space}
		over := make(chan struct{})
		go func() { defer close(over); _, _ = s.Sync(t.Context()) }()
		var asked sync.WaitGroup
		for i := range 6 { // in pairs that overlap
			time.Sleep([]time.Duration{time.Second, 300 * time.Millisecond}[i%2])
			asked.Go(func() { _, _ = s.Query(t.Context(), domain.LexicalQuery{Text: "question"}) })
		}
		asked.Wait()
		<-over
		if em.crossed != 0 {
			t.Errorf("%d batches started beside a question, want none", em.crossed)
		}
	})
}

func TestQuestionsWithoutEndDoNotStopThePass(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cs, _ := pieces(2, full)
		em := newSlow(4)
		em.question = 1500 * time.Millisecond
		s := &Service{Queries: em, Store: &fakeStore{chunks: cs, rest: 100_000}, Search: noSearch{}, Space: space}
		ctx, stop := context.WithCancel(t.Context())
		var asked sync.WaitGroup
		for i := range 2 { // one of them is always there
			asked.Go(func() {
				time.Sleep(time.Duration(i) * 700 * time.Millisecond)
				for ctx.Err() == nil {
					_, _ = s.Query(ctx, domain.LexicalQuery{Text: "question"})
				}
			})
		}
		time.Sleep(time.Second)
		limit, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		if st, err := s.Sync(limit); err != nil || st.Embedded != len(cs) {
			t.Errorf("the pass under questions without end: %+v, %v: want it done", st, err)
		}
		stop()
		asked.Wait()
	})
}

// A question that ran out of time says it was the pass; any other failure,
// and a timeout with no pass, does not.
func TestAQuestionLostToThePassSaysSo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		em := newSlow(1)
		st := &fakeStore{chunks: []domain.EmbedChunk{{ID: 1, Body: "x"}, {ID: 2, Body: strings.Repeat("x", 20_000)}}, rest: 100} // the second: 3 s
		s := &Service{Queries: em, Store: st, Search: noSearch{}, Space: space}
		ask := func(ctx context.Context) error {
			_, err := s.Query(ctx, domain.LexicalQuery{Text: "question"})
			return err
		}
		over := make(chan struct{})
		go func() { defer close(over); _, _ = s.Sync(t.Context()) }()
		time.Sleep(100 * time.Millisecond)
		gone, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		if err := ask(gone); err == nil || errors.Is(err, domain.ErrIndexing) {
			t.Errorf("the caller left: %v, want its own end", err)
		}
		if err := ask(t.Context()); !errors.Is(err, domain.ErrIndexing) || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("behind the pass: %v, want ErrIndexing", err)
		}
		<-over
		em.question = time.Minute
		if err := ask(t.Context()); err == nil || errors.Is(err, domain.ErrIndexing) {
			t.Errorf("after the pass: %v, want a plain timeout", err)
		}
		em.question, st.chunks[0].ID, st.chunks[1].ID = 0, 3, 4
		s.Queries, s.Passages = &fakeEmbedder{}, em
		s.Queries.(*fakeEmbedder).down.Store(true)
		go func() { _, _ = s.Sync(t.Context()) }()
		time.Sleep(100 * time.Millisecond)
		if err := ask(t.Context()); err == nil || errors.Is(err, domain.ErrIndexing) {
			t.Errorf("an embedder that refuses the connection: %v, want its own error", err)
		}
	})
}

// hungEmbedder takes the request and never answers; the client gives up on a
// batch after two minutes, as in serve.
type hungEmbedder struct{ batches atomic.Int32 }

func (h *hungEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if texts[0] != "question" {
		h.batches.Add(1)
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	<-ctx.Done()
	return nil, ctx.Err()
}

// With a tick waiting, one hung pass starts right after the other: nothing is
// being read, and no question may say it is.
func TestAHungEmbedderIsNotAPassThatReads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		em := &hungEmbedder{}
		s := &Service{Queries: em, Store: &fakeStore{chunks: []domain.EmbedChunk{{ID: 1, Body: "x"}}}, Search: noSearch{}, Space: space,
			Log: slog.New(slog.DiscardHandler)}
		s.Init()
		tick := time.NewTicker(time.Minute)
		defer tick.Stop()
		ctx, stop := context.WithCancel(t.Context())
		over := make(chan struct{})
		go func() { defer close(over); s.Run(ctx, tick.C) }()
		time.Sleep(time.Second)
		for i := range 12 {
			if _, err := s.Query(ctx, domain.LexicalQuery{Text: "question"}); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, domain.ErrIndexing) {
				t.Errorf("question %d: %v, want a plain timeout", i, err)
			}
			time.Sleep(30 * time.Second)
		}
		if n := em.batches.Load(); n < 3 {
			t.Errorf("%d batches, want one pass after the other", n)
		}
		stop()
		<-over
	})
}

// While a pass fills a space that lacks more than a tenth, its pieces are no
// ranking: a question goes by words. Any other pass adds to the rest.
func TestAPartFilledSpaceIsNotRanked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cs, _ := pieces(64, full)
		em, st := newSlow(1), &fakeStore{chunks: cs}
		s := &Service{Queries: em, Store: st, Search: noSearch{}, Space: space}
		pass := func(during error) {
			t.Helper()
			over := make(chan struct{})
			go func() { defer close(over); _, _ = s.Sync(t.Context()) }()
			time.Sleep(5 * time.Second)
			start := time.Now()
			if _, err := s.Query(t.Context(), domain.LexicalQuery{Text: "question"}); !errors.Is(err, during) {
				t.Errorf("during the pass: %v, want %v", err, during)
			}
			if took := time.Since(start); during != nil && took != 0 {
				t.Errorf("a question that ranks nothing took %v of the embedder", took)
			}
			select {
			case <-over:
				t.Error("the pass was over before the question")
			default:
			}
			<-over
			if _, err := s.Query(t.Context(), domain.LexicalQuery{Text: "question"}); err != nil {
				t.Errorf("after the pass: %v", err)
			}
		}
		pass(domain.ErrIndexing)
		more, _ := pieces(128, full)
		st.chunks, st.rest = more, 10_000
		pass(nil)
		// An index run replaces most of the chunks while a pass is on.
		more, _ = pieces(160, full)
		st.chunks, st.rest = more, 10_000
		over := make(chan struct{})
		go func() { defer close(over); _, _ = s.Sync(t.Context()) }()
		time.Sleep(time.Second)
		st.mu.Lock()
		st.rest = 0
		st.chunks, _ = pieces(400, full)
		st.mu.Unlock()
		time.Sleep(20 * time.Second)
		if _, err := s.Query(t.Context(), domain.LexicalQuery{Text: "question"}); !errors.Is(err, domain.ErrIndexing) {
			t.Errorf("most of the index was replaced under the pass: %v, want ErrIndexing", err)
		}
		<-over
		st.rest = 10_000
		// A restart with new text to read: the space has the rest already.
		more, _ = pieces(464, full)
		s, st.chunks = &Service{Queries: em, Store: st, Search: noSearch{}, Space: space}, more
		pass(nil)
	})
}
