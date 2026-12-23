package turns

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/edge/discover"
)

// ErrWithheld: the project does not keep turns today, so what it kept when
// it did is not shown either.
var ErrWithheld = errors.New("this project's turns are withheld: its tier, the denylist or an ignore file keeps them out")

// Readable asks the capture's own gate whether slug's stored turns may be
// shown. Every folder that resolves to slug has to pass, and so does the
// name itself, which is all that is left of a folder that is gone.
func Readable(in discover.Input, tiers []domain.Tier, slug string) error {
	gate, err := NewGate(in, tiers)
	if err != nil {
		return err
	}
	roots := edge.ExpandRoots(in.Roots)
	if len(roots) == 0 {
		return ErrWithheld
	}
	for _, root := range roots {
		es, err := os.ReadDir(root)
		if err != nil {
			return pathless(err)
		}
		found := false
		for _, e := range es {
			dir := filepath.Join(root, e.Name())
			if e.Type().IsRegular() || !strings.EqualFold(edge.ResolveProject(dir, roots, in.Policy).Slug, slug) {
				continue
			}
			found = true
			if _, _, ok := gate(dir); !ok {
				return ErrWithheld
			}
		}
		if _, _, ok := gate(filepath.Join(root, slug)); !found && !ok {
			return ErrWithheld
		}
	}
	return nil
}
