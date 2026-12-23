package egress

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"strconv"
	"time"
)

// blockMarks are the headers by which a known host says that it answered in
// the site's place, whatever the status.
var blockMarks = []string{
	"X-Vercel-Mitigated",
	"Cf-Mitigated",
}

// A block is not fed: BlockLeast is the shortest wait after one, BlockMost
// the longest that a host is believed.
const (
	BlockLeast = 15 * time.Minute
	BlockMost  = 24 * time.Hour
)

// Blocked says until when to leave a host alone that took this Mac for an
// attack and answered in the site's place; zero for an answer of the site. A
// plain 403 or 503 is the site's.
func Blocked(status int, h http.Header, now time.Time) time.Time {
	after := h.Get("Retry-After")
	hit := status == http.StatusTooManyRequests || after != "" && (status == http.StatusForbidden || status == http.StatusServiceUnavailable)
	for _, name := range blockMarks {
		hit = hit || h.Get(name) != ""
	}
	if !hit {
		return time.Time{}
	}
	wait := time.Duration(0)
	if n, err := strconv.ParseUint(after, 10, 31); err == nil {
		wait = time.Duration(n) * time.Second
	} else if at, err := http.ParseTime(after); err == nil {
		wait = at.Sub(now)
	}
	return now.Add(min(max(wait, BlockLeast), BlockMost)).UTC().Round(0)
}

const (
	whyBlocked = "the host blocks this Mac's checks"
	whyFlooded = "the smoke asks too much of the site"
)

// Word is what a relay's journal says of a check beside its exit code.
type Word struct {
	Until   time.Time // the host blocked it, and is left alone until then
	Flooded bool      // it asked for more than RelayMost
}

// wordTail is far more than a relay writes in one start.
const wordTail = 1 << 20

// ReadWord reads what the relay of host wrote at path since from.
func ReadWord(path, host string, from time.Time) (w Word, err error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return w, nil
	} else if err != nil {
		return w, err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil {
		return w, err
	} else if _, err := f.Seek(max(0, fi.Size()-wordTail), io.SeekStart); err != nil {
		return w, err
	}
	b, err := io.ReadAll(io.LimitReader(f, 2*wordTail))
	for line := range bytes.Lines(b) {
		var ln Line
		if json.Unmarshal(line, &ln) != nil || ln.Host != host || ln.TS.Before(from) {
			continue // the first may be half a line
		}
		if ln.Until.After(w.Until) {
			w.Until = ln.Until
		}
		w.Flooded = w.Flooded || ln.Why == whyFlooded
	}
	return w, err
}
