// Package sessionid makes session ids for tests in the shape Claude Code
// writes. The scanner takes one for a vendor's token, which a fixture named
// "s-1" hides.
package sessionid

import (
	"crypto/rand"
	"fmt"
)

// New is a random version 4 UUID.
func New() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}
