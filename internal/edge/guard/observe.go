package guard

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
	"time"
)

// ObservedName is the file in the home that holds what `guard observe` would
// have refused; observedKey is the key of its hashes.
const (
	ObservedName = "guard-observed.jsonl"
	observedKey  = "guard-observed.key"
)

// MaxObserved bounds the file: the oldest half goes when a line would pass it.
const MaxObserved = 4 << 20

// observed is one line. It holds no word of the call: a command can carry a
// password no scanner knows.
type observed struct {
	Time    time.Time `json:"ts"`
	Tool    string    `json:"tool"`
	Rules   string    `json:"rules"` // project, edited (the approved bytes of a file that changed), general, unapproved, or none that could be used
	Rule    string    `json:"rule"`
	Call    string    `json:"call"` // HMAC of the command, or of the whole input of another tool
	Session string    `json:"session"`
}

var plainID = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

func plainOr(s string) string {
	if plainID.MatchString(s) {
		return s
	}
	return "?"
}

// Observe writes down the refusal of one payload by g, nil when its rules
// could not be used. It makes no home: without
// one there is nothing to write to, and the caller stays silent.
func Observe(home string, raw []byte, v Verdict, g *Guard, now time.Time) error {
	if !v.Denied() {
		return nil
	}
	var p struct {
		Tool    string          `json:"tool_name"`
		Session string          `json:"session_id"`
		Input   json.RawMessage `json:"tool_input"`
	}
	_ = json.Unmarshal(raw, &p) // an unreadable payload is a refusal too
	var in struct {
		Command string `json:"command"`
	}
	_ = json.Unmarshal(p.Input, &in)
	call := []byte(in.Command)
	if len(call) == 0 {
		call = p.Input
	}
	key, err := hashKey(filepath.Join(home, observedKey))
	if err != nil {
		return err
	}
	rules, names := "none", NewNames(nil)
	if g != nil {
		rules, names = "project", NewNames(g.Rules)
		switch {
		case g.locked != "":
			rules = "unapproved"
		case g.edited:
			rules = "edited"
		case g.General():
			rules = "general"
		}
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(call)
	line, err := json.Marshal(observed{now.UTC(), plainOr(p.Tool), rules, names.Of(v.Reason), hex.EncodeToString(mac.Sum(nil)[:16]), plainOr(p.Session)})
	if err != nil {
		return err
	}
	return appendBounded(filepath.Join(home, ObservedName), append(line, '\n'), MaxObserved)
}

// hashKey reads the key, and makes it once: parallel hooks agree on one,
// because a link never replaces a file.
func hashKey(file string) ([]byte, error) {
	read := func() ([]byte, error) {
		f, err := openPlain(file, os.O_RDONLY)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		b, err := io.ReadAll(io.LimitReader(f, sha256.Size+1))
		if err == nil && len(b) != sha256.Size {
			err = errors.New("the hash key has another size")
		}
		return b, err
	}
	b, err := read()
	if !errors.Is(err, os.ErrNotExist) {
		return b, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), observedKey+".") // 0600
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	key := make([]byte, sha256.Size)
	_, _ = rand.Read(key)
	_, err = tmp.Write(key)
	if err = errors.Join(err, tmp.Close()); err != nil {
		return nil, err
	}
	if err := os.Link(tmp.Name(), file); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	return read()
}

// openPlain opens a file of the home that has to be a regular one: a link, a
// pipe or a folder in its place is left alone, and never waited for.
func openPlain(file string, flags int) (*os.File, error) {
	return openRegular(file, flags|syscall.O_NOFOLLOW)
}

func openRegular(file string, flags int) (*os.File, error) {
	f, err := os.OpenFile(file, flags|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err == nil && !fi.Mode().IsRegular() {
		err = errors.New("not a regular file")
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// lockWait is how long a line waits for the lock of the file.
const lockWait = 500 * time.Millisecond

// openLocked opens the file for one line and locks it. Without the lock the
// line is still added, because an append of one line is whole; the file is
// just not trimmed then.
func openLocked(file string) (f *os.File, locked bool, err error) {
	for until := time.Now().Add(lockWait); ; {
		if f, err = openPlain(file, os.O_RDWR|os.O_APPEND|os.O_CREATE); err != nil {
			return nil, false, err
		}
		if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
			mine, err := f.Stat()
			now, gone := os.Lstat(file)
			if err == nil && gone == nil && os.SameFile(mine, now) {
				return f, true, nil
			}
		} else if time.Now().After(until) {
			return f, false, nil
		}
		f.Close() // locked by another, or trimmed since: the name is another file now
		time.Sleep(5 * time.Millisecond)
	}
}

// appendBounded adds one line. A file that is full is written anew beside
// the old one and takes its name, so a hook killed at any point leaves a
// whole file.
func appendBounded(file string, line []byte, limit int64) error {
	f, locked, err := openLocked(file)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if fi.Mode().Perm() != 0o600 {
		if err := f.Chmod(0o600); err != nil {
			return err
		}
	}
	size := fi.Size()
	if !locked || size+int64(len(line)) <= limit {
		if _, err = f.Write(line); err != nil && locked {
			err = errors.Join(err, f.Truncate(size)) // half a line would spoil the next one
		}
		return err
	}
	kept, err := io.ReadAll(io.NewSectionReader(f, size-min(size, limit/2), limit/2))
	if err != nil {
		return err
	}
	_, kept, _ = bytes.Cut(kept, []byte("\n")) // the first line is cut in two
	next := file + ".new"                      // one name: what a killed hook left is written over
	n, err := openPlain(next, os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
	if err != nil {
		return err
	}
	_, err = n.Write(append(kept, line...))
	if err = errors.Join(err, n.Close()); err != nil {
		return errors.Join(err, os.Remove(next))
	}
	return os.Rename(next, file)
}
