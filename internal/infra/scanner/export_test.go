package scanner

// Disable turns every check off until the returned func runs.
func Disable() (restore func()) {
	off.Store(true)
	return func() { off.Store(false) }
}
