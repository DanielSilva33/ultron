//go:build !darwin

package fence

import "testing"

// Loud on purpose: off macOS no rule of the fence was tried.
func TestEscapeSuiteNeedsDarwin(t *testing.T) {
	t.Skip("ESCAPE SUITE NOT RUN: the fence is Seatbelt (sandbox-exec), which only macOS has")
}
