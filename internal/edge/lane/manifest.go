package lane

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
)

const packageJSON = "package.json"

// npmReads are the keys of package.json that pick what npm ci installs,
// whatever the lock file says. npm knows the seventh under two names.
var npmReads = []string{"dependencies", "devDependencies", "optionalDependencies", "peerDependencies", "overrides", "workspaces",
	"bundleDependencies", "bundledDependencies"}

// manifest is what package.json tells npm ci beside the lock file.
type manifest struct {
	blob string         // "" when there is none
	keys map[string]any // of npmReads, those it has; nil: the lane cannot say
	raw  []byte
}

func newManifest(raw []byte) manifest {
	m := manifest{blob: blobID(raw), raw: raw}
	if top := object(raw); top != nil {
		m.keys = top
		maps.DeleteFunc(m.keys, func(k string, _ any) bool { return !slices.Contains(npmReads, k) })
	}
	return m
}

// id names the keys: a new script or version in the file is no new question.
func (m manifest) id() string {
	if len(m.keys) == 0 {
		return ""
	}
	b, _ := json.Marshal(m.keys) // a map's keys are sorted, and it came from JSON
	return fmt.Sprintf("%x", sha256.Sum256(b))[:40]
}

// same says whether npm reads the same in both.
func (m manifest) same(as manifest) bool {
	return m.blob == as.blob || m.readable() && as.readable() && m.id() == as.id()
}

func (m manifest) readable() bool { return m.blob == "" || m.keys != nil }

// changed names the keys that are not was's, and in them each package whose
// address is new and not the registry's.
func (m manifest) changed(was manifest) (keys, odd []string) {
	for _, k := range npmReads {
		if reflect.DeepEqual(m.keys[k], was.keys[k]) {
			continue
		}
		keys = append(keys, k)
		if k != "workspaces" && !strings.HasPrefix(k, "bundle") {
			odd = append(odd, addresses(k, m.keys[k], was.keys[k])...)
		}
	}
	return keys, odd
}

// ofRegistry is a version, a range, a tag, or another package's name for one:
// npm takes the first three from the registry, and keeps the locked package
// when only the last differs. What has a slash, a colon or a leading dot, or
// ends as a tarball does, is an address or a file.
var (
	ofRegistry = regexp.MustCompile(`^(npm:(@[\w.~-]+/)?[\w~-][\w.~-]*(@[^/:]*)?|[^./:#@][^/:#@]*|)$`)
	aTarball   = regexp.MustCompile(`(?i)\.(tgz|tar\.gz|tar)\s*$`)
)

// addresses names each package under at whose version is none of the
// registry's and is not was's.
func addresses(at string, v, was any) (out []string) {
	switch v := v.(type) {
	case nil:
	case map[string]any:
		old, _ := was.(map[string]any)
		for _, k := range slices.Sorted(maps.Keys(v)) {
			in := k
			if _, top := v[k].(string); !top || !slices.Contains(npmReads, at) {
				in = at + ">" + k
			}
			out = append(out, addresses(in, v[k], old[k])...)
		}
	case string:
		if v != was && (!ofRegistry.MatchString(strings.TrimSpace(v)) || aTarball.MatchString(v)) {
			s := name(at) + " from " + name(v)
			if strings.Contains(v, "://") {
				s += " (npm ci refuses it)"
			}
			out = append(out, s)
		}
	default:
		if !reflect.DeepEqual(v, was) {
			out = append(out, name(at)+" in no form the lane knows")
		}
	}
	return out
}
