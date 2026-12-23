package httpapi

import (
	"bytes"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/service/stream"
)

const hudClient = "../../../web/src/api/http.ts"

var (
	hudPath  = regexp.MustCompile("[\"`](?:\\$\\{base\\})?(/v1/[^\"`]*)[\"`]")
	hudParam = regexp.MustCompile(`\$\{[^}]*\}`)
	// A method key in any spelling: `method:`, `method :`, shorthand `{...init, method}`.
	hudMethod = regexp.MustCompile(`\bmethod\s*[:,}]`)
	// A call that names its method goes by the owner's token.
	hudOwner = regexp.MustCompile("request(?:<[^(]*>)?\\([\"`](/v1/[^\"`]*)[\"`], \\w+, \\{ method: \"([A-Z]+)\"")
)

// What the page's client calls answers the agent token, but for the calls of
// the owner's browser below: the operator token never sits in a browser tab.
var hudOwners = []string{"GET /v1/owner/session", "POST /v1/owner/session", "DELETE /v1/owner/session", "POST /v1/items/${encodeURIComponent(id)}/answer", "POST /v1/ideas"}

func TestHUDReadsWithAgentToken(t *testing.T) {
	src, err := os.ReadFile(hudClient)
	if err != nil {
		t.Fatal(err)
	}
	var owners []string
	for _, m := range hudOwner.FindAllStringSubmatch(string(src), -1) {
		owners = append(owners, m[2]+" "+m[1])
	}
	if !slices.Equal(owners, hudOwners) {
		t.Fatalf("the page sends %q, want %q and nothing else", owners, hudOwners)
	}
	src = hudOwner.ReplaceAll(src, nil)
	// What is left: the type of the owner's calls, and the one fetch that takes it.
	for _, known := range []string{`owner?: { method: "GET" | "POST" | "DELETE"; body?: unknown }`, `method: owner?.method ?? "GET"`} {
		if bytes.Count(src, []byte(known)) != 1 {
			t.Fatalf("%s: want %q once", hudClient, known)
		}
		src = bytes.Replace(src, []byte(known), nil, 1)
	}
	if hudMethod.Match(src) {
		t.Fatalf("%s sets a request method outside the owner's calls", hudClient)
	}
	var paths []string
	for _, m := range hudPath.FindAllStringSubmatch(string(src), -1) {
		p := strings.Replace(m[1], "/v1/items/${", "/v1/items/DEMO-1${", 1) // an item id, not a slug
		p = strings.ReplaceAll(p, "/${", "/demo-app${")
		paths = append(paths, hudParam.ReplaceAllString(p, ""))
	}
	if len(paths) < 9 {
		t.Fatalf("found %d routes in %s, want the 9 the HUD reads: %v", len(paths), hudClient, paths)
	}
	srv, tokens := streamServer(t, stream.NewHub(8, 8), StreamOptions{}, time.Second)
	for _, p := range paths {
		if p == "/v1/stream" {
			openStream(t, srv, tokens[domain.ClassAgent])
			continue
		}
		r, _ := http.NewRequest(http.MethodGet, srv.URL+p, nil)
		r.Host = host
		r.Header.Set("Authorization", "Bearer "+tokens[domain.ClassAgent])
		r.Header.Set(ClientHeader, "web")
		res, err := srv.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Errorf("GET %s with the agent token: %d", p, res.StatusCode)
		}
	}
}

func TestHUDMethodCheckCatchesEverySpelling(t *testing.T) {
	for src, want := range map[string]bool{
		`fetch(u, { method: "POST" })`:  true,
		`fetch(u, { method : "POST" })`: true,
		`fetch(u, {...init, method})`:   true,
		`fetch(u, { method, headers })`: true,
		`fetch(u, { headers })`:         false,
		`// GET only, no method set`:    false,
		`const methods = []`:            false,
	} {
		if got := hudMethod.MatchString(src); got != want {
			t.Errorf("%s: matched %v, want %v", src, got, want)
		}
	}
}
