package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// Lane is lane.json: which projects a fenced process may work on, and what
// each start is given. It is a file of its own because a fenced process
// cannot read it and config.json's readers need nothing in it.
type Lane struct {
	// Root holds a folder per project: run/, cache/, clones, the journal.
	Root     string
	projects map[string]LaneProject
	refused  map[string]LaneProject // named in the file, and nothing of them starts
	home     string                 // of the config.json beside it, whose never_publish Publish reads
}

// LaneProject is one project's grants. Every path is absolute.
type LaneProject struct {
	Repo    string     `json:"repo"`              // the top of its work tree
	Tools   []string   `json:"tools,omitempty"`   // toolchain folders: read and exec
	Path    []string   `json:"path,omitempty"`    // PATH entries inside them
	Read    []string   `json:"read,omitempty"`    // read-only extras
	Dirs    []string   `json:"dirs,omitempty"`    // more folders --dir may be in
	Ports   LanePorts  `json:"ports"`             // loopback ports it may use
	Browser string     `json:"browser,omitempty"` // folder of a headless shell, for the smoke
	Author  LaneAuthor `json:"author"`            // of the commits made there
	Models  LaneModels `json:"models"`
	// Env is what the project's check needs beside the fence's own names: the
	// gate gets it, and the writer, who runs the check too.
	Env map[string]string `json:"env,omitempty"`
	// Research are folders or files of the repository whose content links to
	// the web: an item that touches one gets a research session first.
	Research []string `json:"research,omitempty"`
	// Publish is the GitHub address what lands is sent to, "" for none. It
	// lives here alone: the repository itself has no remote. Unread, because
	// a mistake in it must not keep `lane stop` or a halt from the file:
	// Lane.Publish judges it.
	Publish json.RawMessage `json:"publish,omitempty"`
	// Coauthor is who the lane names on each commit it writes, `Name <address>`,
	// nobody without it. Unread for the same reason: Lane.Coauthor judges it.
	Coauthor json.RawMessage `json:"coauthor,omitempty"`
	// Live is where what is published shows, and how that is checked. Unread
	// for the same reason: Lane.Live judges it.
	Live json.RawMessage `json:"live,omitempty"`
}

// LanePorts is a run of ports, 4310-4319 when the file names none.
type LanePorts struct {
	First int `json:"first"`
	Count int `json:"count"`
}

type LaneAuthor struct {
	Name  string `json:"name,omitempty"`
	Email string `json:"email,omitempty"`
}

// LaneModels are the models of a session, opus when the file names none.
type LaneModels struct {
	Writer   string `json:"writer,omitempty"`
	Reviewer string `json:"reviewer,omitempty"`
	Research string `json:"research,omitempty"`
}

var (
	laneModel = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,63}$`) // it goes on a command line
	// Where a project's check finds its browser, under the name the check reads.
	laneEnv = regexp.MustCompile(`^[A-Z][A-Z0-9_]*_(?:CHROME|PLAYWRIGHT)$`)

	// Plain on purpose: no user, token, port, query or escape fits in it.
	publishAddress = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9-]{1,39})/([A-Za-z0-9._-]{1,100})$`)
	publishOwner   = regexp.MustCompile(`^[A-Za-z0-9-]{1,39}$`)
	// One line of ASCII, one space before the address: it ends a public message.
	coauthor = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9.'-]{0,39}( [A-Za-z0-9.'-]{1,40}){0,3} <[A-Za-z0-9._+-]{1,64}@[A-Za-z0-9-]{1,63}(\.[A-Za-z0-9-]{1,63}){1,4}>$`)
)

// LanePath is the default file, LaneLoginPath the lane's Claude login: a
// token of its own, never the user's.
func LanePath(home string) string      { return filepath.Join(home, "lane.json") }
func LaneLoginPath(home string) string { return filepath.Join(home, "tokens", "lane-login") }

// IsLane reports whether an executor may run from dir, for a stop and a
// kill: one that cannot be looked at counts, and so does a name with a dot,
// which an older ultron took. A file is none, nor is a lock that is gone.
func IsLane(dir string) bool {
	st, err := os.Stat(dir)
	if err != nil {
		return domain.IsItemProject(filepath.Base(dir)) && !strings.HasSuffix(dir, ".lock")
	}
	return domain.IsItemProject(filepath.Base(dir)) && st.IsDir()
}

// LoadLane reads the file with the checks of ReadSecret: it decides what a
// fenced process reaches. An unknown key is an error, so a misspelt grant
// is never silently dropped.
func LoadLane(path string) (Lane, error) {
	b, err := readSecret(path)
	if err != nil {
		return Lane{}, err
	}
	l, err := decodeLane(b)
	if err != nil {
		return Lane{}, fmt.Errorf("%s: %w", path, err)
	}
	l.home = filepath.Dir(path)
	return l, nil
}

// LaneRoot is the root that a lane.json which does not load still names, ""
// when that cannot be read either. A stop and a kill look under it.
func LaneRoot(path string) string {
	b, err := readSecret(path)
	if err != nil {
		return ""
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return ""
	}
	for dec.More() {
		key, err := dec.Token()
		var v any
		if err != nil || dec.Decode(&v) != nil {
			return ""
		}
		if root, ok := v.(string); key == "root" && ok && absClean(root) {
			return root
		}
	}
	return ""
}

func decodeLane(b []byte) (Lane, error) {
	var f struct {
		Root     string                 `json:"root"`
		Projects map[string]LaneProject `json:"projects"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return Lane{}, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return Lane{}, errors.New("trailing data after the object")
	}
	if !absClean(f.Root) {
		return Lane{}, fmt.Errorf("root: %q is not a clean absolute path", f.Root)
	}
	slugs := sortedKeys(f.Projects)
	for i, slug := range slugs {
		p, at := f.Projects[slug], "projects."+slug
		if !domain.IsItemProject(slug) {
			return Lane{}, fmt.Errorf("projects: %q is not a project slug", slug)
		}
		if p.Ports == (LanePorts{}) {
			p.Ports = LanePorts{First: 4310, Count: 10}
		}
		for _, m := range []*string{&p.Models.Writer, &p.Models.Reviewer, &p.Models.Research} {
			if *m == "" {
				*m = "opus"
			}
			if !laneModel.MatchString(*m) {
				return Lane{}, fmt.Errorf("%s.models: %q is not a model name", at, *m)
			}
		}
		for _, v := range p.Research {
			if !filepath.IsLocal(v) || filepath.Clean(v) != v || v == "." || !cacheSafe(v, 256) {
				return Lane{}, fmt.Errorf("%s.research: %q is not a clean path below the repository", at, v)
			}
		}
		for _, name := range sortedKeys(p.Env) {
			if v := p.Env[name]; !laneEnv.MatchString(name) {
				return Lane{}, fmt.Errorf("%s.env: %q does not end in _CHROME or _PLAYWRIGHT", at, name)
			} else if !absClean(v) {
				return Lane{}, fmt.Errorf("%s.env.%s: %q is not a clean absolute path", at, name, v)
			}
		}
		paths := map[string][]string{"repo": {p.Repo}, "tools": p.Tools, "path": p.Path, "read": p.Read, "dirs": p.Dirs}
		if p.Browser != "" {
			paths["browser"] = []string{p.Browser}
		}
		for _, key := range sortedKeys(paths) {
			for _, v := range paths[key] {
				if !absClean(v) {
					return Lane{}, fmt.Errorf("%s.%s: %q is not a clean absolute path", at, key, v)
				}
			}
		}
		for _, v := range []string{p.Author.Name, p.Author.Email} {
			if v != "" && !cacheSafe(v, 256) {
				return Lane{}, fmt.Errorf("%s.author: %q holds a control character or is too long", at, v)
			}
		}
		for _, other := range slugs[:i] {
			if q := f.Projects[other].Ports; p.Ports.First < q.First+q.Count && q.First < p.Ports.First+p.Ports.Count {
				return Lane{}, fmt.Errorf("%s.ports: shared with %s, which could then talk to it", at, other)
			}
		}
		f.Projects[slug] = p
	}
	l := Lane{Root: f.Root, projects: f.Projects, refused: map[string]LaneProject{}}
	for _, slug := range slugs {
		if strings.Contains(slug, ".") { // <project>.lock lies beside the folders
			l.refused[slug] = f.Projects[slug]
			delete(l.projects, slug)
		}
	}
	return l, nil
}

// placeholderOwner is the company of deploy/config.example.json.
const placeholderOwner = "example-org"

// NeverPublish are the owners no landing may go to: a push there deploys a
// company's product. Closed: a list that is missing, empty or unclear is an
// error, never "no company".
func NeverPublish(home string) ([]string, error) {
	if home == "" {
		return nil, errors.New("no config.json to read never_publish from")
	}
	u, err := LoadUser(home)
	if err != nil {
		return nil, fmt.Errorf("never_publish cannot be read: %w", err)
	}
	var owners []string
	if len(u.NeverPublish) > 0 && json.Unmarshal(u.NeverPublish, &owners) != nil ||
		slices.ContainsFunc(owners, func(o string) bool { return !publishOwner.MatchString(o) }) {
		return nil, errors.New("config.json: never_publish: want a list of GitHub owners, each the bare name")
	}
	if len(owners) == 0 {
		return nil, errors.New("config.json: never_publish names no company: fill it with the GitHub owners Ultron must never publish to, for example your employer's")
	}
	if !slices.ContainsFunc(owners, func(o string) bool { return !strings.EqualFold(o, placeholderOwner) }) {
		return nil, errors.New("config.json: never_publish still has the example's name: put the GitHub owners Ultron must never publish to there, for example your employer's")
	}
	return owners, nil
}

// checkPublish takes only the project's own repository: one of its name.
func checkPublish(home, slug, address string) error {
	if address == "" {
		return nil
	}
	m := publishAddress.FindStringSubmatch(address)
	if m == nil { // it may hold a token: not repeated
		return errors.New("want https://github.com/OWNER/REPO, with no user, token or port")
	}
	companies, err := NeverPublish(home)
	switch {
	case err != nil:
		return err
	case slices.ContainsFunc(companies, func(o string) bool { return strings.EqualFold(o, m[1]) }):
		return fmt.Errorf("%s is the company's organisation: Ultron never publishes there", m[1])
	case !strings.EqualFold(strings.TrimSuffix(m[2], ".git"), slug):
		return fmt.Errorf("the repository %q is not the project's own: want one named %s", m[2], slug)
	}
	return nil
}

// Publish is where slug's landings are sent, "" for nowhere. The error is for
// an address no landing may go to.
func (l Lane) Publish(slug string) (address string, err error) {
	raw := l.projects[slug].Publish
	if len(raw) == 0 {
		return "", nil
	}
	if json.Unmarshal(raw, &address) != nil { // it may hold a token: not repeated
		err = errors.New("want a string")
	} else {
		err = checkPublish(l.home, slug, address)
	}
	if err != nil {
		return "", fmt.Errorf("lane.json: projects.%s.publish: %w", slug, err)
	}
	return address, nil
}

// Coauthor is who slug's commits name beside their author, "" for nobody.
func (l Lane) Coauthor(slug string) (who string, err error) {
	raw := l.projects[slug].Coauthor
	if len(raw) == 0 {
		return "", nil
	}
	if json.Unmarshal(raw, &who) != nil || who != "" && !coauthor.MatchString(who) {
		return "", fmt.Errorf("lane.json: projects.%s.coauthor: want one `Name <address>` in plain letters", slug)
	}
	return who, nil
}

// Slugs are the projects of the file that the lane works on, sorted.
func (l Lane) Slugs() []string { return sortedKeys(l.projects) }

// Refused are the projects of the file that it does not work on, sorted. An
// executor of an older ultron may still run there.
func (l Lane) Refused() []string { return sortedKeys(l.refused) }

// Takes is why nothing of slug starts, nil for a project of the lane.
func (l Lane) Takes(slug string) error {
	if _, ok := l.refused[slug]; ok {
		return fmt.Errorf("lane.json: projects: %q has a dot, which a lane's name cannot have: nothing of it starts until it has another name", slug)
	}
	if !l.Has(slug) {
		return fmt.Errorf("%q is not a project of lane.json", slug)
	}
	return nil
}

// Repo is the folder of a project's repository, a refused one's too, for a
// reader that starts nothing there; Project is what judges it.
func (l Lane) Repo(slug string) string { return or(l.projects[slug].Repo, l.refused[slug].Repo) }

// Has says whether slug is a project of the lane.
func (l Lane) Has(slug string) bool { _, ok := l.projects[slug]; return ok }

// Project is slug's entry. Its repository must have no remote, asked of
// remotes each time: what lands there lands on a local main, and a remote
// is one push away from a deploy.
func (l Lane) Project(ctx context.Context, slug string, remotes func(ctx context.Context, repo string) ([]string, error)) (LaneProject, error) {
	p, ok := l.projects[slug]
	if _, dotted := l.refused[slug]; dotted {
		return p, l.Takes(slug)
	}
	if !ok {
		return p, fmt.Errorf("lane.json has no project %q", slug)
	}
	names, err := remotes(ctx, p.Repo)
	if err != nil {
		return LaneProject{}, fmt.Errorf("projects.%s.repo: %w", slug, err)
	}
	if len(names) > 0 {
		return LaneProject{}, fmt.Errorf("projects.%s.repo: %s has a remote (%s): the lane works only on a repository with none", slug, p.Repo, strings.Join(names, ", "))
	}
	return p, nil
}
