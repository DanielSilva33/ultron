package backfill

import (
	"os"
	"syscall"
	"time"
)

// birthOf is when the file was created; ok is false on a file system that
// does not keep it.
func birthOf(fi os.FileInfo) (time.Time, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || st.Birthtimespec.Sec <= 0 {
		return time.Time{}, false
	}
	return time.Unix(st.Birthtimespec.Unix()), true
}
