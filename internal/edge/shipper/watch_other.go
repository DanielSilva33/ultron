//go:build !(darwin || freebsd || netbsd || openbsd)

package shipper

import (
	"errors"
	"log/slog"
)

// watcher is unavailable here: the shipper polls.
type watcher struct{ C chan struct{} }

func newWatcher(string, *slog.Logger) (*watcher, error) {
	return nil, errors.New("kqueue not available")
}
func (w *watcher) Watch(string) {}
func (w *watcher) Close()       {}
