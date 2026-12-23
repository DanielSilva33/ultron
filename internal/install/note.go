package install

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// note is on disk from before a brain install's `compose up` until the
// new image or the old one answered: a cut in between leaves it for the doctor.
type note struct {
	SHA    string     `json:"sha"`
	Back   string     `json:"back"` // the image :previous names
	At     time.Time  `json:"at"`
	Repair [][]string `json:"repair"` // docker arguments, in order
}

func (l Layout) notePath() string { return filepath.Join(l.Root, "brain-install.json") }

func (l Layout) leaveNote(n note) error {
	b, err := json.Marshal(n)
	if err != nil {
		return err
	}
	tmp := l.notePath() + ".new"
	if err := os.RemoveAll(tmp); err != nil {
		return err
	}
	if err := writeSynced(tmp, strings.NewReader(string(b)), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, l.notePath()); err != nil {
		return err
	}
	return syncPath(l.Root)
}

// dropNote fails nothing: with a brain that answers, the doctor drops a note
// left over.
func (l Layout) dropNote() { _ = os.Remove(l.notePath()) }

// CutBrainInstall prints what a cut brain install left and the command that
// repairs it. Nothing is printed without a note, while an install still
// runs, or while the brain answers. command is how the person calls ultron:
// the file that is started has the harvest switch of the day of the cut, and
// a brain up behind it sets the one of now.
func (l Layout) CutBrainInstall(ctx context.Context, healthz func(context.Context) (string, error), command string, out io.Writer) error {
	if _, err := os.Lstat(l.notePath()); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	release, err := l.lock("install.lock", 0)
	if err != nil {
		return nil // the install that wrote it is still at work
	}
	defer release()
	b, err := os.ReadFile(l.notePath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var n note
	if err := json.Unmarshal(b, &n); err != nil {
		return fmt.Errorf("%s: %w", l.notePath(), err)
	}
	_, sick := healthz(ctx)
	if sick == nil {
		// Killing the install does not kill its `compose up`: the old brain may
		// answer for a while before the new one replaces it.
		if time.Since(n.At) > goBackWait {
			l.dropNote()
		}
		return nil
	}
	var cmds []string
	for _, args := range n.Repair {
		if len(args) == 0 { // a damaged note
			continue
		}
		line := "docker " + shellLine(args)
		if args[0] == "compose" { // off until brain up has read the switch of now, also when this start fails
			line = "ULTRON_HARVEST=off " + line
		}
		cmds = append(cmds, line)
	}
	cmds = append(cmds, command+" brain up")
	fmt.Fprintf(out, "the brain install of %s was cut at %s while its container started, and the brain does not answer (%v)\nstart %s again with:\n  %s\n",
		n.SHA, n.At.Local().Format(time.DateTime), sick, n.Back, strings.Join(cmds, " && "))
	return nil
}

// shellLine quotes what a shell would split or expand.
func shellLine(args []string) string {
	q := make([]string, len(args))
	for i, a := range args {
		q[i] = a
		if a == "" || strings.ContainsFunc(a, func(r rune) bool {
			return !strings.ContainsRune("-_./:=@%+,", r) && (r < '0' || r > '9') && (r < 'A' || r > 'Z') && (r < 'a' || r > 'z')
		}) {
			q[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		}
	}
	return strings.Join(q, " ")
}
