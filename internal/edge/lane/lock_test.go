package lane

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// TestALockIsGivenBackAtOnce: a child that is being started has a copy of
// every open file until it runs its program, the lock's too. The next
// executor must not find the project taken for that.
func TestALockIsGivenBackAtOnce(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "demo-app.lock")
	open := func() *os.File {
		f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	held, next := open(), open()
	defer next.Close()
	if err := syscall.Flock(int(held.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	copied, err := syscall.Dup(int(held.Fd())) // as fork does
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(copied)
	if err := syscall.Flock(int(next.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
		t.Fatal("the lock holds nobody back: this proves nothing")
	}
	unlock(held)
	if err := syscall.Flock(int(next.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Errorf("the lock outlived its holder: %v", err)
	}
}
