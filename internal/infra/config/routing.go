package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// Routing is the providers and routing part of config.json: what dispatch
// reads. It is validated apart from the capture keys, so a routing mistake
// never stops the hook.
type Routing struct {
	Providers map[string]domain.Provider
	Routing   domain.Routing
}

// RoutingFile is the file serve and doctor read providers and routing from.
func RoutingFile(getenv func(string) string, home string) string {
	if f := getenv("ULTRON_CONFIG_FILE"); f != "" {
		return f
	}
	return ConfigPath(home)
}

// Dispatch decodes providers and routing strictly, without validating them.
func (u User) Dispatch() (Routing, error) { return decodeDispatch(u.Providers, u.Routing) }

// ValidateRouting checks providers and routing against the static grants.
func (u User) ValidateRouting() error {
	r, err := u.Dispatch()
	if err != nil {
		return err
	}
	return domain.ValidateRouting(r.Providers, r.Routing)
}

func decodeDispatch(providers, routing json.RawMessage) (Routing, error) {
	var r Routing
	for _, k := range []struct {
		name string
		raw  json.RawMessage
		dst  any
	}{{"providers", providers, &r.Providers}, {"routing", routing, &r.Routing}} {
		if len(k.raw) == 0 {
			continue
		}
		dec := json.NewDecoder(bytes.NewReader(k.raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(k.dst); err != nil {
			return Routing{}, fmt.Errorf("%s: %w", k.name, err)
		}
	}
	return r, nil
}

// LoadRouting reads only providers and routing from a config file, strictly;
// the other keys belong to capture. A missing file is no routing at all.
func LoadRouting(path string) (Routing, error) {
	b, err := readPrivate(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Routing{}, nil
	}
	if err != nil {
		return Routing{}, err
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(b, &top); err != nil {
		return Routing{}, fmt.Errorf("%s: %w", path, err)
	}
	r, err := decodeDispatch(top["providers"], top["routing"])
	if err != nil {
		return Routing{}, fmt.Errorf("%s: %w", path, err)
	}
	if err := domain.ValidateRouting(r.Providers, r.Routing); err != nil {
		return Routing{}, fmt.Errorf("%s: %w", path, err)
	}
	return r, nil
}
