package install

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// placed keeps the names of what an install put outside Root: what is not
// there any more was taken out by hand, and no install puts it back unasked.
func (l Layout) placed() string { return filepath.Join(l.Root, "placed") }

// Placed is empty before the first install that notes it, and where no
// install is any more: its note says nothing of the next one.
func (l Layout) Placed() []string {
	if !l.BinIsOurs() {
		return nil
	}
	return l.readPlaced()
}

func (l Layout) readPlaced() []string {
	b, _ := os.ReadFile(l.placed())
	return strings.Fields(string(b))
}

func (l Layout) NotePlaced(names []string) error {
	if slices.Equal(names, l.readPlaced()) {
		return nil
	}
	if err := os.MkdirAll(l.Root, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(l.placed()+".new", []byte(strings.Join(names, "\n")+"\n"), 0o644); err != nil {
		return err
	}
	return os.Rename(l.placed()+".new", l.placed())
}

// ForgetPlaced is for an uninstall: what it takes out is no choice to keep it out.
func (l Layout) ForgetPlaced() error {
	if err := os.Remove(l.placed()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
