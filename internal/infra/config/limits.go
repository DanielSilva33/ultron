package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// LimitSource is one plan-limit file. Its path never leaves the host.
type LimitSource struct {
	Path  string       `json:"path"`
	Shape string       `json:"shape"`
	Meter domain.Meter `json:"meter"`
}

type limitsBlock struct {
	Sources []LimitSource `json:"sources"`
}

// LimitSources decodes the limits block strictly. A bad source is left out
// and named in the error, so the agent still reads the good ones and doctor
// fails. No block is the file `ultron statusline` writes in the home, which
// may not be there; an empty list of sources is none.
func (u User) LimitSources(home string) ([]LimitSource, error) {
	if len(u.Limits) == 0 {
		return []LimitSource{{Path: filepath.Join(home, "limits.json"), Shape: domain.ShapeClaudeStatusline, Meter: domain.MeterAnthropicPlan}}, nil
	}
	var b limitsBlock
	dec := json.NewDecoder(bytes.NewReader(u.Limits))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&b); err != nil {
		return nil, fmt.Errorf("limits: %w", err)
	}
	var ok []LimitSource
	var errs []error
	for i, s := range b.Sources {
		switch {
		case !filepath.IsAbs(s.Path) || !cacheSafe(s.Path, 4096):
			errs = append(errs, fmt.Errorf("limits.sources[%d].path: %q is not an absolute path", i, s.Path))
		case !slices.Contains(domain.LimitShapes, s.Shape):
			errs = append(errs, fmt.Errorf("limits.sources[%d].shape: %q, want one of %s", i, s.Shape, strings.Join(domain.LimitShapes, ", ")))
		case !s.Meter.HasLimits():
			errs = append(errs, fmt.Errorf("limits.sources[%d].meter: %q, want one of %s", i, s.Meter, meterNames()))
		default:
			ok = append(ok, s)
		}
	}
	return ok, errors.Join(errs...)
}

func meterNames() string {
	var out []string
	for _, m := range domain.LimitMeters {
		out = append(out, string(m))
	}
	return strings.Join(out, ", ")
}
