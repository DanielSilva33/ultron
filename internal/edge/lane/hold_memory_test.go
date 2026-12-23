package lane

import (
	"context"
	"fmt"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
	"time"
)

// TestHeldForgetsAFileItIsDoneWith: a head may bring in hundreds of MB, and
// each file's text goes once its path is judged. Not parallel: it reads the
// heap of the whole process.
func TestHeldForgetsAFileItIsDoneWith(t *testing.T) {
	const files, size = 32, 1 << 20
	r, tip := project(t)
	for i := range files {
		write(t, r.Path, fmt.Sprintf("src/%d.css", i), strings.Repeat("a", size)+fmt.Sprint(i))
	}
	head := commit(t, r.Path, "a.txt", "two\n", "Many sheets")
	defer debug.SetGCPercent(debug.SetGCPercent(10))
	live := func() uint64 {
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	runtime.GC()
	before, most := live(), uint64(0)
	done, seen := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(seen)
		for {
			most = max(most, live())
			select {
			case <-done:
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()
	held, err := r.Held(context.Background(), Merge{Tip: tip, SHA: head}, nil)
	close(done)
	<-seen
	if err != nil || len(held) != 0 {
		t.Fatalf("held %v, %v", held, err)
	}
	if most < before+size {
		t.Fatalf("the heap grew by %d bytes: no file was read, this proves nothing", int64(most)-int64(before))
	}
	if grew := most - before; grew > files*size/2 {
		t.Errorf("the heap grew by %d MB for %d files of 1 MB: they are all kept to the end", grew>>20, files)
	}
}
