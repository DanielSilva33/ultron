//go:build darwin || freebsd || netbsd || openbsd

package shipper

import (
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

// watcher wakes C on any write to the spool directory (a new day file) or
// to the watched day file. Descriptors are opened read-only for events only.
type watcher struct {
	C chan struct{}

	log      *slog.Logger
	kq       int
	dir      int
	mu       sync.Mutex
	file     string
	fd       int
	dev, ino uint64 // identity of the watched file
	done     chan struct{}
	wg       sync.WaitGroup
}

type keventFunc func(kq int, changes, events []syscall.Kevent_t, timeout *syscall.Timespec) (int, error)

func newWatcher(dir string, log *slog.Logger) (*watcher, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	kq, err := syscall.Kqueue()
	if err != nil {
		return nil, err
	}
	w := &watcher{C: make(chan struct{}, 1), log: log, kq: kq, dir: -1, fd: -1, done: make(chan struct{})}
	if w.dir, err = w.add(dir); err != nil {
		syscall.Close(kq)
		return nil, err
	}
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		w.loop(syscall.Kevent)
	}()
	return w, nil
}

func (w *watcher) add(path string) (int, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|evtOnly, 0)
	if err != nil {
		return -1, err
	}
	ev := syscall.Kevent_t{}
	syscall.SetKevent(&ev, fd, syscall.EVFILT_VNODE, syscall.EV_ADD|syscall.EV_CLEAR)
	ev.Fflags = syscall.NOTE_WRITE | syscall.NOTE_EXTEND
	if _, err := syscall.Kevent(w.kq, []syscall.Kevent_t{ev}, nil, nil); err != nil {
		syscall.Close(fd)
		return -1, err
	}
	return fd, nil
}

// Watch moves the file watch to path, or re-arms it when path now names
// another file; closing a descriptor drops its event.
func (w *watcher) Watch(path string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	var st syscall.Stat_t
	if path == w.file && (syscall.Stat(path, &st) != nil || (uint64(st.Dev) == w.dev && st.Ino == w.ino)) {
		return
	}
	fd, err := w.add(path)
	if err == nil {
		if err = syscall.Fstat(fd, &st); err != nil {
			syscall.Close(fd)
		}
	}
	if err != nil {
		w.log.Debug("shipper_watch_failed", "file", filepath.Base(path), "error", err.Error())
		return // the safety poll still covers it
	}
	if w.fd >= 0 {
		syscall.Close(w.fd)
	}
	w.file, w.fd, w.dev, w.ino = path, fd, uint64(st.Dev), st.Ino
}

func (w *watcher) loop(kevent keventFunc) {
	evs := make([]syscall.Kevent_t, 4)
	timeout := syscall.NsecToTimespec(int64(200e6))
	for {
		select {
		case <-w.done:
			return
		default:
		}
		n, err := kevent(w.kq, nil, evs, &timeout)
		if err != nil && err != syscall.EINTR {
			w.log.Warn("shipper_watch_stopped", "error", err.Error())
			return
		}
		if n > 0 {
			select {
			case w.C <- struct{}{}:
			default:
			}
		}
	}
}

func (w *watcher) Close() {
	close(w.done)
	w.wg.Wait()
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.fd >= 0 {
		syscall.Close(w.fd)
	}
	syscall.Close(w.dir)
	syscall.Close(w.kq)
}
