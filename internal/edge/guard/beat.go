package guard

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// askedName and a day is a file with one byte for each call of that day.
// Adding a byte needs no lock, and whoever makes the file is the first call.
const askedName = "guard-asked-"

const (
	letThrough = '.'
	refusedOne = '!'
)

// beat is the line of the first call of a day. Without it a log that stops
// growing looks the same as a guard that had nothing to refuse.
type beat struct {
	Time    time.Time `json:"ts"`
	Called  bool      `json:"called"`
	Asked   int       `json:"asked"` // before today, and not told yet
	Refused int       `json:"refused"`
	Since   string    `json:"since,omitempty"`
}

// Beat counts one call. It makes no home.
func Beat(home string, denied bool, now time.Time) error {
	file := filepath.Join(home, askedName+now.UTC().Format(time.DateOnly))
	f, err := openPlain(file, os.O_WRONLY|os.O_APPEND|os.O_CREATE|os.O_EXCL)
	first := err == nil
	if errors.Is(err, os.ErrExist) {
		f, err = openPlain(file, os.O_WRONLY|os.O_APPEND|os.O_CREATE)
	}
	if err != nil {
		return err
	}
	sign := byte(letThrough)
	if denied {
		sign = refusedOne
	}
	_, err = f.Write([]byte{sign})
	if err = errors.Join(err, f.Close()); err != nil || !first {
		return err
	}
	line, before := beat{Time: now.UTC(), Called: true}, askedFiles(home)
	before = slices.DeleteFunc(before, func(b string) bool { return b >= file })
	for _, old := range before {
		asked, denied, err := counted(old)
		if err != nil {
			return err
		}
		line.Asked, line.Refused = line.Asked+asked, line.Refused+denied
	}
	if len(before) > 0 {
		line.Since = strings.TrimPrefix(filepath.Base(before[0]), askedName)
	}
	b, err := json.Marshal(line)
	if err == nil {
		err = appendBounded(filepath.Join(home, ObservedName), append(b, '\n'), MaxObserved)
	}
	if err != nil {
		return err
	}
	for _, old := range before {
		err = errors.Join(err, os.Remove(old))
	}
	return err
}

// askedFiles are the days that were counted, the oldest first.
func askedFiles(home string) []string {
	files, _ := filepath.Glob(filepath.Join(strings.NewReplacer(`\`, `\\`, "*", `\*`, "?", `\?`, "[", `\[`).Replace(home), askedName+"2*"))
	return files
}

func counted(file string) (asked, denied int, err error) {
	f, err := openPlain(file, os.O_RDONLY)
	if err != nil {
		return 0, 0, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, MaxObserved))
	return len(b), bytes.Count(b, []byte{refusedOne}), err
}

// LastBeat is when observe was called last, and the counts of that day; a
// zero time for never.
func LastBeat(home string) (at time.Time, asked, denied int, err error) {
	files := askedFiles(home)
	if len(files) == 0 {
		return at, 0, 0, nil
	}
	last := files[len(files)-1]
	fi, err := os.Lstat(last)
	if err != nil {
		return at, 0, 0, err
	}
	asked, denied, err = counted(last)
	return fi.ModTime(), asked, denied, err
}
