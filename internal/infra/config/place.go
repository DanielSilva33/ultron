package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
)

// Place is the brain block of config.json: what this home's brain is called
// on this machine and the ports it answers on. An absent key has the value of
// DefaultPlace, so a home without the block is the one Ultron always had.
type Place struct {
	Project      string `json:"project,omitempty"`          // the compose project; its networks are named after it
	Containers   string `json:"container_prefix,omitempty"` // <prefix>-brain, <prefix>-pg; also the image's name
	Volume       string `json:"volume,omitempty"`
	Subnet       string `json:"subnet,omitempty"` // of the closed network the embedder is on
	Port         int    `json:"port,omitempty"`   // the brain's
	PostgresPort int    `json:"postgres_port,omitempty"`
	// VectorSearch runs the embedder. Absent: on where its model already is.
	VectorSearch *bool `json:"vector_search,omitempty"`
	// Harvest is "on" where the brain takes memories the edge read out of
	// typed words. The harvest block is the edge's own switch.
	Harvest string `json:"harvest,omitempty"`
}

// DefaultPlace is what deploy/compose.yaml says.
var DefaultPlace = Place{Project: "ultron", Containers: "ultron", Volume: "ultron-pgdata", Subnet: "10.221.0.0/28", Port: 7730, PostgresPort: 5440}

// placeName fits a compose project, a container, an image and a file.
var placeName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// Place decodes and checks the brain block.
func (u User) Place() (Place, error) { return decodePlace(u.Brain) }

// LoadPlace reads only the brain block of the home's config.json: a mistake
// elsewhere in the file does not move the brain.
func LoadPlace(home string) (Place, error) {
	b, err := readPrivate(ConfigPath(home))
	if errors.Is(err, fs.ErrNotExist) {
		return DefaultPlace, nil
	}
	if err != nil {
		return Place{}, err
	}
	var u struct {
		Brain json.RawMessage `json:"brain"`
	}
	if err := json.Unmarshal(b, &u); err != nil {
		return Place{}, fmt.Errorf("%s: %w", ConfigPath(home), err)
	}
	p, err := decodePlace(u.Brain)
	if err != nil {
		return Place{}, fmt.Errorf("%s: %w", ConfigPath(home), err)
	}
	return p, nil
}

func decodePlace(raw json.RawMessage) (Place, error) {
	var p Place
	if len(raw) > 0 {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&p); err != nil {
			return Place{}, fmt.Errorf("brain: %w", err)
		}
	}
	d := DefaultPlace
	p.Project = or(p.Project, d.Project)
	if p.Project != d.Project {
		d.Containers, d.Volume = p.Project, p.Project+"-pgdata"
	}
	p.Containers, p.Volume, p.Subnet = or(p.Containers, d.Containers), or(p.Volume, d.Volume), or(p.Subnet, d.Subnet)
	if p.Port == 0 {
		p.Port = d.Port
	}
	if p.PostgresPort == 0 {
		p.PostgresPort = d.PostgresPort
	}
	if err := p.validate(); err != nil {
		return Place{}, err
	}
	return p, nil
}

func (p Place) validate() error {
	var errs []error
	for _, n := range []struct{ key, v string }{{"project", p.Project}, {"container_prefix", p.Containers}, {"volume", p.Volume}} {
		if len(n.v) > 40 || !placeName.MatchString(n.v) {
			errs = append(errs, fmt.Errorf("brain.%s: %q, want up to 40 of [a-z0-9] with single dashes between", n.key, n.v))
		}
	}
	for _, n := range []struct {
		key string
		v   int
	}{{"port", p.Port}, {"postgres_port", p.PostgresPort}} {
		if n.v < 1024 || n.v > 49151 {
			errs = append(errs, fmt.Errorf("brain.%s: %d, want 1024 to 49151", n.key, n.v))
		}
	}
	if p.Harvest != "" && p.Harvest != "on" && p.Harvest != "off" {
		errs = append(errs, fmt.Errorf("brain.harvest: %q, want \"on\" or \"off\"", p.Harvest))
	}
	if p.Port == p.PostgresPort {
		errs = append(errs, fmt.Errorf("brain.postgres_port: %d is the brain's own port", p.Port))
	}
	if n, err := netip.ParsePrefix(p.Subnet); err != nil || !n.Addr().Is4() || !n.Addr().IsPrivate() || n != n.Masked() || n.Bits() < 16 || n.Bits() > 29 {
		errs = append(errs, fmt.Errorf("brain.subnet: %q, want a private IPv4 network such as 10.221.0.16/28", p.Subnet))
	}
	// Half a move would put this brain on the first one's port or data.
	if d := DefaultPlace; p.Project != d.Project {
		for _, n := range []struct {
			key  string
			same bool
			v    any
		}{{"container_prefix", p.Containers == d.Containers, d.Containers}, {"volume", p.Volume == d.Volume, d.Volume},
			{"subnet", p.Subnet == d.Subnet, d.Subnet}, {"port", p.Port == d.Port, d.Port},
			{"postgres_port", p.PostgresPort == d.PostgresPort, d.PostgresPort}} {
			if n.same {
				errs = append(errs, fmt.Errorf("brain.%s: %v is the first Ultron's, project %q needs its own", n.key, n.v, p.Project))
			}
		}
	}
	return errors.Join(errs...)
}

// Slug names what a home has outside its folder: the installed command, the
// versions folder, the launchd labels (dev.<slug>.agent) and the logs.
func (p Place) Slug() string {
	if p.Project == DefaultPlace.Project {
		return "ultron"
	}
	return "ultron-" + p.Project
}

// URL is the brain's address on this machine.
func (p Place) URL() string { return "http://127.0.0.1:" + strconv.Itoa(p.Port) }

// PostgresURL is the brain's database on this machine, for a role.
func (p Place) PostgresURL(role string) string {
	return "postgres://" + role + "@127.0.0.1:" + strconv.Itoa(p.PostgresPort) + "/ultron?sslmode=disable"
}

// EmbedModelPath is the embedder's model file; nothing here fetches it.
func EmbedModelPath(home string) string { return filepath.Join(home, "models", "granite-f16.gguf") }

// Vectors reports whether search by meaning is on in this home, and whether
// the config says so. A home that has the model from before the key keeps it.
func (p Place) Vectors(home string) (on, chosen bool) {
	if p.VectorSearch != nil {
		return *p.VectorSearch, true
	}
	return Exists(EmbedModelPath(home)), false
}

// SetVectorSearch keeps the person's answer in the brain block of
// config.json. Everything else stays as it is written.
func SetVectorSearch(home string, on bool) error {
	u, err := LoadUser(home)
	if err != nil {
		return err
	}
	var p Place // as typed, without the defaults
	if len(u.Brain) > 0 {
		if err := json.Unmarshal(u.Brain, &p); err != nil {
			return fmt.Errorf("%s: brain: %w", ConfigPath(home), err)
		}
	}
	p.VectorSearch = &on
	if u.Brain, err = json.Marshal(p); err != nil {
		return err
	}
	return SaveUser(home, u)
}

// IsDefaultHome reports whether home is the one used without ULTRON_HOME,
// however it is spelled.
func IsDefaultHome(home string) bool {
	d, err := os.UserHomeDir()
	return err == nil && SameDir(home, filepath.Join(d, ".config", "ultron"))
}

// SameDir compares by the folder itself where both exist: the disk folds
// case and links have two names.
func SameDir(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	x, err := os.Stat(a)
	if err != nil {
		return false
	}
	y, err := os.Stat(b)
	return err == nil && os.SameFile(x, y)
}
