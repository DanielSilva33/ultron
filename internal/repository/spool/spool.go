// Package spool is the capture write-ahead log: one JSONL file per UTC day.
// Hooks only append; the shipper reads by byte offset.
package spool

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// MaxLine is the hard cap of one line, newline included.
const MaxLine = 4096

var ErrLineTooLong = errors.New("spool line too long")

// writeLine is the one write of Append; tests swap it to simulate ENOSPC.
var writeLine = (*os.File).Write

var flock = syscall.Flock

// Path is the day file for t.
func Path(dir string, t time.Time) string {
	return filepath.Join(dir, t.UTC().Format("2006-01-02")+".jsonl")
}

// Append writes line plus a newline with one O_APPEND write under an
// exclusive flock, so concurrent hooks never interleave. A short write is
// truncated back before the lock is released.
func Append(dir string, t time.Time, line []byte) error {
	if len(line)+1 > MaxLine {
		return ErrLineTooLong
	}
	f, err := os.OpenFile(Path(dir, t), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if errors.Is(err, os.ErrNotExist) {
		if err = os.MkdirAll(dir, 0o700); err == nil {
			f, err = os.OpenFile(Path(dir, t), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
		}
	}
	if err != nil {
		return err
	}
	defer f.Close()
	err = syscall.EINTR
	for errors.Is(err, syscall.EINTR) {
		err = flock(int(f.Fd()), syscall.LOCK_EX)
	}
	if err != nil {
		return err
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	st, err := f.Stat()
	if err != nil {
		return err
	}
	buf := make([]byte, 0, len(line)+1)
	buf = append(append(buf, line...), '\n')
	if n, err := writeLine(f, buf); err != nil {
		if n > 0 {
			_ = f.Truncate(st.Size()) // still under the lock: drop the partial line
		}
		return err
	}
	return nil
}
