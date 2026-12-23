package sessionfile

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"
)

// Every change of a record is a locked read-modify-write: none is lost.
func TestUpdateLosesNoChange(t *testing.T) {
	s := Store{Home: t.TempDir()}
	const n = 40
	var wg sync.WaitGroup
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.Update("demo-app", func(st *State) error { st.Gen++; return nil }); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if st, err := s.Load("demo-app"); err != nil || st.Gen != n {
		t.Errorf("gen = %d, want %d (%v)", st.Gen, n, err)
	}
	refused := errors.New("refused")
	if err := s.Update("demo-app", func(st *State) error { st.Gen = 0; return refused }); !errors.Is(err, refused) {
		t.Errorf("err = %v", err)
	}
	if st, _ := s.Load("demo-app"); st.Gen != n {
		t.Errorf("a refused update was saved: gen %d", st.Gen)
	}
}

// n3: the lock is opened as what it is. A symlink is not followed (the
// open would create or lock a file elsewhere) and a FIFO does not hang the
// hook waiting for a writer.
func TestUpdateRefusesALockThatIsNotAFile(t *testing.T) {
	plant := map[string]func(lock, other string) error{
		"a dangling symlink": func(lock, other string) error { return os.Symlink(other, lock) },
		"a symlink to a file": func(lock, other string) error {
			if err := os.WriteFile(other, nil, 0o600); err != nil {
				return err
			}
			return os.Symlink(other, lock)
		},
		"a fifo": func(lock, _ string) error { return syscall.Mkfifo(lock, 0o600) },
	}
	for name, do := range plant {
		s := Store{Home: t.TempDir()}
		if err := s.Update("demo-app", func(st *State) error { st.Gen = 1; return nil }); err != nil {
			t.Fatal(err)
		}
		lock, other := s.base("demo-app")+".lock", filepath.Join(t.TempDir(), "elsewhere")
		if err := os.Remove(lock); err != nil {
			t.Fatal(err)
		}
		if err := do(lock, other); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- s.Update("demo-app", func(st *State) error { st.Gen = 2; return nil }) }()
		select {
		case err := <-done:
			if err == nil || errors.Is(err, ErrBusy) {
				t.Errorf("%s: err = %v, want a refusal", name, err)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("%s: Update is still waiting on the open", name)
		}
		if st, _ := s.Load("demo-app"); st.Gen != 1 {
			t.Errorf("%s: the record changed under a lock that is no file: gen %d", name, st.Gen)
		}
		if name == "a dangling symlink" {
			if _, err := os.Lstat(other); err == nil {
				t.Errorf("%s: the open created the symlink's target", name)
			}
		}
	}
}

// A lock somebody keeps costs a bounded wait, never a hung hook.
func TestUpdateGivesUpOnAKeptLock(t *testing.T) {
	s := Store{Home: t.TempDir()}
	if err := s.Update("demo-app", func(st *State) error { st.Gen = 1; return nil }); err != nil {
		t.Fatal(err)
	}
	lockWait = 50 * time.Millisecond
	t.Cleanup(func() { lockWait = time.Second })
	keep, err := os.Open(s.base("demo-app") + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	defer keep.Close()
	if err := syscall.Flock(int(keep.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	if err := s.Update("demo-app", func(st *State) error { st.Gen = 2; return nil }); !errors.Is(err, ErrBusy) || time.Since(began) > time.Second {
		t.Errorf("err = %v after %s", err, time.Since(began))
	}
	if err := syscall.Flock(int(keep.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	if err := s.Update("demo-app", func(st *State) error { st.Gen = 3; return nil }); err != nil {
		t.Errorf("after the release: %v", err)
	}
	if st, _ := s.Load("demo-app"); st.Gen != 3 {
		t.Errorf("gen = %d", st.Gen)
	}
}
