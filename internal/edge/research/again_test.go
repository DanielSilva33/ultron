package research

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadTakesOnlyTheItemsOwnFile(t *testing.T) {
	dir := t.TempDir()
	if _, err := Read(dir, "DEMO-8"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("no file: %v", err)
	}
	f := File{Item: "DEMO-8", Links: []Checked{{Link: good(), PageTitle: "A page"}}}
	if _, err := f.Write(dir); err != nil {
		t.Fatal(err)
	}
	got, err := Read(dir, "DEMO-8")
	if err != nil || len(got.Links) != 1 || got.Links[0].PageTitle != "A page" || got.Links[0].Link != good() {
		t.Fatalf("%+v %v", got, err)
	}
	for _, c := range []struct{ body, want string }{
		{`{"item":"DEMO-9","links":[{"url":"https://a.b/"}]}`, "is not one"},
		{`{"item":"DEMO-8","links":[]}`, "has no link"},
		{`{"item":"DEMO-8","li`, "does not read"},
	} {
		if err := os.WriteFile(filepath.Join(dir, Dir, "DEMO-8.json"), []byte(c.body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Read(dir, "DEMO-8"); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.body, err, c.want)
		}
	}
	if _, err := Read(dir, "../DEMO-8"); err == nil {
		t.Error("a path was read as an item")
	}
}

func TestWithKeepsTheOlderLinksOnce(t *testing.T) {
	old := File{Links: []Checked{{Link: link("https://a.example.com/x/")}, {Link: link("https://b.example.com/y")}}}
	got := Answer{Links: []Link{link("https://A.example.com/x"), link("https://c.example.com/z")}}.With(old)
	urls := ""
	for _, l := range got.Links {
		urls += l.URL + " "
	}
	if urls != "https://A.example.com/x https://c.example.com/z https://b.example.com/y " {
		t.Errorf("got %s", urls)
	}
	short := File{Links: []Checked{{Link: link("https://go.example.com/a"), FinalURL: "https://b.example.com/long"}}}
	if ls := (Answer{Links: []Link{good()}}).With(short).Links; len(ls) != 2 || ls[1].URL != "https://b.example.com/long" {
		t.Errorf("a short link is opened again as %+v", ls)
	}
	if ls := (Answer{Links: []Link{link("https://go.example.com/a")}}).With(short).Links; len(ls) != 1 {
		t.Errorf("one short link twice: %+v", ls)
	}
	for i := range 60 {
		old.Links = append(old.Links, Checked{Link: link(fmt.Sprintf("https://d.example.com/%d", i))})
	}
	if n := len(Answer{Links: []Link{good()}}.With(old).Links); n != linksKept {
		t.Errorf("%d links, want %d", n, linksKept)
	}
}

// TestWithKeepsWhatIsInUse: a list has room for 40, and a link the head has
// that falls out of it makes the head red.
func TestWithKeepsWhatIsInUse(t *testing.T) {
	page := func(i int) string { return fmt.Sprintf("https://d.example.com/%d", i) }
	var old File
	for i := range 40 {
		old.Links = append(old.Links, Checked{Link: link(page(i)), FinalURL: page(i)})
	}
	old.Links[39] = Checked{Link: link("https://go.example.com/39"), FinalURL: page(39)}
	var a Answer
	for i := range 20 {
		a.Links = append(a.Links, link(fmt.Sprintf("https://n.example.com/%d", i)))
	}
	var used []string
	for i := 15; i < 40; i++ {
		used = append(used, page(i))
	}
	urls := func(a Answer) map[string]int {
		m := map[string]int{}
		for i, l := range a.Links {
			m[l.URL] = i + 1
		}
		return m
	}
	got := a.With(old, used...)
	in := urls(got)
	for _, u := range used {
		if in[u] == 0 {
			t.Errorf("%s is in use and fell out", u)
		}
	}
	if len(got.Links) != linksKept || in["https://n.example.com/0"] != 1 || in["https://n.example.com/14"] == 0 || in["https://n.example.com/15"] != 0 || in[page(0)] != 0 {
		t.Errorf("%d links, %v", len(got.Links), in)
	}
	if in := urls(a.With(old, used[20:]...)); len(in) != linksKept || in["https://n.example.com/19"] == 0 || in[page(0)] == 0 || in[page(14)] == 0 || in[page(15)] != 0 {
		t.Errorf("with room left: %v", in)
	}
	// Named again, last of all, and in use: once, and not cut as a new one is.
	a.Links[18], a.Links[19] = link(page(20)), link("https://go.example.com/39")
	if in := urls(a.With(old, used...)); len(in) != linksKept || in[page(20)] == 0 || in["https://go.example.com/39"] == 0 || in["https://n.example.com/14"] == 0 || in["https://n.example.com/15"] != 0 {
		t.Errorf("named again: %v", in)
	}
}

func TestUnreachedIsTheNetworksDoing(t *testing.T) {
	dead := &Checker{resolve: func(context.Context, string) ([]netip.Addr, error) { return nil, &net.DNSError{Err: "no network"} }}
	if f, err := Build(context.Background(), dead, "DEMO-8", Answer{Links: []Link{good()}}); err != nil || len(f.Links) != 0 || !f.Unreached() {
		t.Errorf("with no network: %+v %v", f, err)
	}
	for _, c := range []struct {
		err  error
		want bool
	}{
		{&url.Error{Err: &net.DNSError{Err: "no such host"}}, true},
		{&url.Error{Err: &net.OpError{Op: "dial", Err: errors.New("network is unreachable")}}, true},
		{&url.Error{Err: refusal("the host leads to what is not a public address")}, false},
		{refusal("not opened: the site answered 404"), false},
		{&url.Error{Err: &tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}}, false},
	} {
		if got := unreached(c.err); got != c.want {
			t.Errorf("%v: %v, want %v", c.err, got, c.want)
		}
		if got := (File{Dropped: []Dropped{{}, {Unreached: unreached(c.err)}}}).Unreached(); got != c.want {
			t.Errorf("file of %v: %v, want %v", c.err, got, c.want)
		}
	}
}
