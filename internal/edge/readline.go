package edge

import (
	"bufio"
	"io"
)

// MaxTranscriptLine bounds one transcript line. Tool results with inline images
// reach ~10 MiB; anything past 16 MiB is not a usage line worth holding in
// memory, and its usage repeats on the message's other block lines.
const MaxTranscriptLine = 16 << 20

// ReadLine returns the next newline-terminated line without holding more than
// max bytes. A longer line is consumed to its newline and returned as nil with
// its length in n; skipped marks that case. At EOF without a newline, partial
// is true: a short tail is left for later, a tail already over max is consumed
// whole, so it is never re-read (the fragment that follows it fails to parse).
func ReadLine(r *bufio.Reader, max int) (b []byte, n int64, skipped, partial bool, err error) {
	for {
		piece, err := r.ReadSlice('\n')
		n += int64(len(piece))
		if !skipped {
			if len(b)+len(piece) > max {
				b, skipped = nil, true
			} else {
				b = append(b, piece...)
			}
		}
		switch err {
		case nil:
			return b, n, skipped, false, nil
		case bufio.ErrBufferFull:
		case io.EOF:
			return b, n, skipped, true, nil
		default:
			return nil, n, skipped, false, err
		}
	}
}
