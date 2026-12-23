package guard

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"time"
)

const (
	toldName = "guard-told"
	toldFor  = 7 * 24 * time.Hour
)

// FirstTime says once that a session was not told a thing yet. A home that
// cannot be written makes it say so every time.
func FirstTime(home, session, thing string, now time.Time) bool {
	dir := filepath.Join(home, toldName)
	if err := os.Mkdir(dir, 0o700); err != nil && !os.IsExist(err) {
		return true
	}
	h := sha256.Sum256([]byte(session + "\x00" + thing))
	f, err := os.OpenFile(filepath.Join(dir, hex.EncodeToString(h[:16])), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return !os.IsExist(err)
	}
	_ = f.Close()
	old, _ := os.ReadDir(dir)
	for _, e := range old {
		if fi, err := e.Info(); err == nil && now.Sub(fi.ModTime()) > toldFor {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
	return true
}
