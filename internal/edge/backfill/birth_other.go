//go:build !darwin

package backfill

import (
	"os"
	"time"
)

func birthOf(os.FileInfo) (time.Time, bool) { return time.Time{}, false }
