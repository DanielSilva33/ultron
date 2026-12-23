package research

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const publicIP = "93.184.216.34"

// web is one local TLS server that stands for every public address, and the
// resolver and dialer that lead to it. No test leaves this machine.
type web struct {
	Checker
	mu     sync.Mutex
	dialed []string
	asked  map[string]int
	names  map[string][]string // host to its answers, one per lookup, the last one again
}

// testCert names the hosts of these tests, YouTube's too.
var testCert = sync.OnceValue(func() tls.Certificate {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	c := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, DNSNames: []string{"*.example.com", "example.com", "www.youtube.com", "www.khanacademy.org"}}
	der, err := x509.CreateCertificate(rand.Reader, c, c, key.Public(), key)
	if err != nil {
		panic(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
})

func newWeb(t *testing.T, h http.HandlerFunc) *web {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{testCert()}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	w := &web{asked: map[string]int{}, names: map[string][]string{}}
	w.roots = x509.NewCertPool()
	w.roots.AddCert(srv.Certificate())
	w.resolve = func(_ context.Context, host string) ([]netip.Addr, error) {
		w.mu.Lock()
		defer w.mu.Unlock()
		n := w.asked[host]
		w.asked[host]++
		answers := w.names[host]
		if len(answers) == 0 {
			return []netip.Addr{netip.MustParseAddr(publicIP)}, nil
		}
		var out []netip.Addr
		for _, a := range strings.Fields(answers[min(n, len(answers)-1)]) {
			out = append(out, netip.MustParseAddr(a))
		}
		return out, nil
	}
	w.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		w.mu.Lock()
		w.dialed = append(w.dialed, addr)
		w.mu.Unlock()
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
	return w
}

func page(title string) string {
	return "<!doctype html><html><head><title>" + title + "</title></head><body>text</body></html>"
}

func link(url string) Link { l := good(); l.URL = url; return l }

func (w *web) one(t *testing.T, l Link) (Checked, Dropped) {
	t.Helper()
	kept, dropped, err := w.Check(t.Context(), []Link{l})
	if err != nil || len(kept)+len(dropped) != 1 {
		t.Fatalf("kept %v, dropped %v, %v", kept, dropped, err)
	}
	if len(kept) == 1 {
		return kept[0], Dropped{}
	}
	return Checked{}, dropped[0]
}

func (w *web) wantDropped(t *testing.T, l Link, status int, why string) {
	t.Helper()
	k, d := w.one(t, l)
	if d.Status != status || !strings.Contains(d.Why, why) || d.URL != l.URL || d.CheckedAt.IsZero() {
		t.Errorf("%s: kept %+v, dropped %+v, want status %d and %q", l.URL, k, d, status, why)
	}
}

func TestCheckRecordsWhatThePageSaid(t *testing.T) {
	w := newWeb(t, func(rw http.ResponseWriter, r *http.Request) {
		// One site of the answer is not told which page of another was read.
		if from := r.Header.Get("Referer"); from != "" {
			t.Errorf("%s: Referer %q", r.URL.Path, from)
		}
		switch r.URL.Path {
		case "/old":
			http.Redirect(rw, r, "https://b.example.com/new?x=1&y=2", http.StatusMovedPermanently)
		case "/new":
			fmt.Fprint(rw, page("Attention Is All You Need | Example"))
		}
	})
	k, d := w.one(t, link("https://a.example.com/old"))
	if k.Status != 200 || k.FinalURL != "https://b.example.com/new?x=1&y=2" || k.PageTitle != "Attention Is All You Need | Example" ||
		k.TitleCheck != TitleMatches || k.CheckedBy != ByPage || k.AuthorChecked || k.PageAuthor != "" || time.Since(k.CheckedAt) > time.Minute {
		t.Errorf("kept %+v, dropped %+v", k, d)
	}
	if !slices.Equal(w.dialed, []string{publicIP + ":443", publicIP + ":443"}) {
		t.Errorf("dialed %v", w.dialed)
	}
}

func TestCheckRefusesAPrivateHost(t *testing.T) {
	for _, addr := range []string{"127.0.0.1", "10.0.0.5", "192.168.1.1", "169.254.169.254", "100.100.100.200", "::1", "fe80::1", "fd00::1", "::ffff:127.0.0.1",
		publicIP + " 10.0.0.5"} {
		w := newWeb(t, func(rw http.ResponseWriter, _ *http.Request) { fmt.Fprint(rw, page("Attention Is All You Need")) })
		w.names["in.example.com"] = []string{addr}
		w.wantDropped(t, link("https://in.example.com/"), 0, "not a public address")
		// The reason goes to the writer's clone: not where an internal name leads.
		_, d := w.one(t, link("https://in.example.com/"))
		for _, a := range strings.Fields(addr) {
			if strings.Contains(d.Why, a) {
				t.Errorf("%s: the reason names the address: %q", addr, d.Why)
			}
		}
		if len(w.dialed) != 0 {
			t.Errorf("%s: dialed %v", addr, w.dialed)
		}
	}
	w := newWeb(t, func(http.ResponseWriter, *http.Request) {})
	w.wantDropped(t, link("https://127.0.0.1/"), 0, "not a public address")
	w.wantDropped(t, link("https://[::1]/"), 0, "not a public address")
	if len(w.dialed) != 0 {
		t.Errorf("dialed %v", w.dialed)
	}
}

func TestCheckRefusesARedirectToAPrivateAddress(t *testing.T) {
	for to, why := range map[string]string{
		"https://in.example.com/":  "not a public address",
		"https://169.254.169.254/": "not a public address",
		"http://www.example.com/":  "redirected: the url is not https",
		"https://a.example.com:22": "redirected: the url names a port other than 443",
		"https://u@a.example.com/": "redirected: the url carries a user name",
	} {
		w := newWeb(t, func(rw http.ResponseWriter, r *http.Request) {
			if r.Host == "www.example.com" && r.URL.Path == "/go" {
				http.Redirect(rw, r, to, http.StatusFound)
				return
			}
			fmt.Fprint(rw, page("Attention Is All You Need"))
		})
		w.names["in.example.com"] = []string{"10.0.0.5"}
		status := 302
		if strings.Contains(why, "address") {
			status = 0
		}
		w.wantDropped(t, link("https://www.example.com/go"), status, why)
		if len(w.dialed) != 1 {
			t.Errorf("%s: dialed %v", to, w.dialed)
		}
	}
}

func TestCheckDialsTheAddressItChecked(t *testing.T) {
	w := newWeb(t, func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/twice" {
			http.Redirect(rw, r, "/", http.StatusFound)
			return
		}
		fmt.Fprint(rw, page("Attention Is All You Need"))
	})
	w.names["turn.example.com"] = []string{publicIP, "127.0.0.1"}
	if k, d := w.one(t, link("https://turn.example.com/")); k.Status != 200 {
		t.Errorf("dropped %+v", d)
	}
	if w.asked["turn.example.com"] != 1 || !slices.Equal(w.dialed, []string{publicIP + ":443"}) {
		t.Errorf("asked %v, dialed %v", w.asked, w.dialed)
	}
	// The same host again after a redirect is a new lookup, and a new check.
	w.asked, w.dialed = map[string]int{}, nil
	w.wantDropped(t, link("https://turn.example.com/twice"), 0, "not a public address")
	if len(w.dialed) != 1 {
		t.Errorf("dialed %v", w.dialed)
	}
}

func TestCheckBoundsRedirects(t *testing.T) {
	w := newWeb(t, func(rw http.ResponseWriter, r *http.Request) {
		if n := len(r.URL.Path); n > 2 {
			http.Redirect(rw, r, r.URL.Path[:n-1], http.StatusFound)
			return
		}
		fmt.Fprint(rw, page("Attention Is All You Need"))
	})
	if k, d := w.one(t, link("https://www.example.com/123456")); k.Status != 200 {
		t.Errorf("five redirects: %+v", d)
	}
	w.wantDropped(t, link("https://www.example.com/1234567"), 302, "over 5 redirects")
}

func TestCheckBoundsAHugePage(t *testing.T) {
	var sent int
	done := make(chan struct{}, 1)
	w := newWeb(t, func(rw http.ResponseWriter, r *http.Request) {
		defer func() { done <- struct{}{} }()
		rw.Header().Set("Content-Type", "text/html")
		if r.URL.Path == "/early" {
			io.WriteString(rw, page("Attention Is All You Need"))
		}
		sent = 0
		for chunk := bytes.Repeat([]byte("x"), 1<<20); sent < 64; sent++ {
			if _, err := rw.Write(chunk); err != nil {
				return
			}
		}
		io.WriteString(rw, page("Attention Is All You Need"))
	})
	w.wantDropped(t, link("https://www.example.com/late"), 200, "the page has no title")
	if <-done; sent > 32 {
		t.Errorf("took %d MiB", sent)
	}
	if k, d := w.one(t, link("https://www.example.com/early")); k.TitleCheck != TitleMatches {
		t.Errorf("a title inside the bound: %+v", d)
	}
	<-done
}

// The bound counts what comes out of the compression, not what goes in.
func TestCheckBoundsACompressedPage(t *testing.T) {
	var bomb bytes.Buffer
	z := gzip.NewWriter(&bomb)
	z.Write(bytes.Repeat([]byte("x"), pageMost))
	io.WriteString(z, page("Attention Is All You Need"))
	z.Close()
	w := newWeb(t, func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Content-Type", "text/html")
		rw.Header().Set("Content-Encoding", "gzip")
		rw.Write(bomb.Bytes())
	})
	w.wantDropped(t, link("https://www.example.com/"), 200, "the page has no title")
}

func TestCheckBoundsASlowPage(t *testing.T) {
	w := newWeb(t, func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Content-Type", "text/html")
		if r.URL.Path == "/drip" { // every read makes progress; only the whole is late
			io.WriteString(rw, page("Attention Is All You Need"))
			for r.Context().Err() == nil {
				io.WriteString(rw, "x")
				rw.(http.Flusher).Flush()
				time.Sleep(5 * time.Millisecond)
			}
			return
		}
		<-r.Context().Done()
	})
	w.wait = 300 * time.Millisecond
	start := time.Now()
	w.wantDropped(t, link("https://www.example.com/silent"), 0, "too slow")
	w.wantDropped(t, link("https://www.example.com/drip"), 200, "too slow")
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %s", d)
	}
}

func TestCheckOpensOnlyA200(t *testing.T) {
	w := newWeb(t, func(rw http.ResponseWriter, r *http.Request) {
		var code int
		fmt.Sscanf(r.URL.Path, "/%d", &code)
		rw.Header().Set("Content-Type", "text/html")
		rw.WriteHeader(code)
		fmt.Fprint(rw, page("Attention Is All You Need"))
	})
	for _, code := range []int{202, 401, 403, 404, 410, 429, 500, 503} {
		w.wantDropped(t, link(fmt.Sprintf("https://www.example.com/%d", code)), code, fmt.Sprintf("not opened: the site answered %d", code))
	}
}

func TestCheckRefusesAPageThatIsNotTheOne(t *testing.T) {
	var body, kind string
	w := newWeb(t, func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Content-Type", kind)
		fmt.Fprint(rw, body)
	})
	video := link("https://www.example.com/")
	video.Kind = kindVideo
	video.Title = "Example"
	for _, c := range []struct {
		body, kind, why string
		link            Link
	}{
		{"<html><body>text</body></html>", "text/html", "the page has no title", link("https://www.example.com/")},
		{page(" \n "), "text/html", "the page has no title", link("https://www.example.com/")},
		{"%PDF-1.7", "application/pdf", "not a web page", link("https://www.example.com/")},
		{"%PDF-1.7", "", "not a web page", link("https://www.example.com/")},
		{page("Page Not Found | Example"), "text/html", "says it is not there", link("https://www.example.com/")},
		{page("Página não encontrada"), "text/html", "says it is not there", link("https://www.example.com/")},
		{page("404 - Example"), "text/html", "says it is not there", link("https://www.example.com/")},
		{page("Just a moment..."), "text/html", "says it is not there", link("https://www.example.com/")},
		{page("Sign in - Example"), "text/html", "says it is not there", link("https://www.example.com/")},
		{page(" - Example"), "text/html", "no title of its own", video},
	} {
		body, kind = c.body, c.kind
		w.wantDropped(t, c.link, 200, c.why)
	}
	body, kind = page("What is a neural network? - Example"), "text/html"
	video.Title = "What is a neural network?"
	if k, d := w.one(t, video); k.TitleCheck != TitleMatches {
		t.Errorf("a video counts by its title: %+v %+v", k, d)
	}
	body = page("500 Lines or Less")
	if k, d := w.one(t, link("https://www.example.com/")); k.TitleCheck != TitleDiffers {
		t.Errorf("a number is no error page: %+v", d)
	}
}

func TestCheckRecordsWhereADroppedLinkEnded(t *testing.T) {
	w := newWeb(t, func(rw http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/moved":
			http.Redirect(rw, r, "/", http.StatusFound)
		case "/lost":
			http.Redirect(rw, r, "/gone", http.StatusFound)
		case "/gone":
			rw.WriteHeader(http.StatusNotFound)
		default:
			fmt.Fprint(rw, page("Example"))
		}
	})
	for from, to := range map[string]string{"/moved": "/", "/lost": "/gone"} {
		_, d := w.one(t, link("https://www.example.com"+from))
		if d.FinalURL != "https://www.example.com"+to {
			t.Errorf("%s: %+v", from, d)
		}
	}
}

// A removed page or a wall often comes with a 200 and a title that names the
// site, as the claim did. Each row is a title and the verdict it must get.
func TestCheckSeesThroughAWallAndARemovedPage(t *testing.T) {
	var title, moved string
	w := newWeb(t, func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/deep/page" && moved != "" {
			http.Redirect(rw, r, moved, http.StatusFound)
			return
		}
		fmt.Fprint(rw, page(title))
	})
	const khan, other = "https://www.khanacademy.org/deep/page", "https://www.example.com/deep/page"
	const algebra = "Linear Algebra | Khan Academy"
	const front, wall = "the site's front page", "says it is not there"
	for _, c := range []struct{ url, claim, page, moved, want string }{
		{khan, algebra, "Khan Academy | Free Online Courses", "", TitleDiffers},
		{khan, algebra, "Khan Academy | Free Online Courses", "/", front},
		{khan, algebra, "Khan Academy | Free Online Courses", "/pt-br/", front},
		{khan, algebra, "Entrar | Khan Academy", "", wall},
		{other, "CS50x: Introduction to Computer Science", "CS50x: Log in", "", wall},
		{other, "Some video", "Before you continue to YouTube", "", wall},
		{other, "Some article", "Pardon Our Interruption", "", wall},
		{other, "Some article", "Robot Check", "", wall},
		{other, "Some article", "Um momento…", "", wall},
		{other, "Some article", "Some article | Log in", "", wall},
		{other, "Some article", "Some article - Sign in", "", wall},
		{other, "Some article", "Página no encontrada", "", wall},
		{other, "Some article", "Welcome back", "/login?next=%2Fdeep%2Fpage", "leads to a login"},
		{other, "Some article", "Welcome back", "/accounts/signin/", "leads to a login"},
		{other, "Some article", "Welcome back", "https://login.example.com/u/identifier", "leads to a login"},

		// True pairs of the same kind of sites.
		{khan, algebra, "Linear algebra | Math | Khan Academy", "", TitleMatches},
		{khan, "Khan Academy", "Khan Academy | Free Online Courses", "", TitleMatches},
		{other, "CS50x: Introduction to Computer Science | Harvard University", "CS50x 2026", "", TitleMatches},
		{other, "[1706.03762] Attention Is All You Need - arXiv.org", "[1706.03762] Attention Is All You Need", "", TitleMatches},
		{other, "Building effective agents | Anthropic", "Building Effective AI Agents \\ Anthropic", "", TitleMatches},
		{other, "How we built our multi-agent research system | Anthropic Engineering", "How we built our multi-agent research system \\ Anthropic", "", TitleMatches},
		{other, "How to log in to a server", "How to log in to a server | Example", "", TitleMatches},
		{other, "Some article", "Some article", "/blog/some-article", TitleMatches},
		// A short link or a moved site may end on another host's front page.
		{other, "Some article", "Some article", "https://b.example.com/", TitleMatches},
		{other, "Some article", "Some article", "https://b.example.com/ai", TitleMatches},
		{other, "Some article", "Another site", "https://b.example.com/", TitleDiffers},
		{"https://example.com/deep/page", "Some article", "Some article", "https://www.example.com/", front},
	} {
		title, moved = c.page, c.moved
		l := link(c.url)
		l.Title = c.claim
		k, d := w.one(t, l)
		got := k.TitleCheck
		if got == "" {
			got = d.Why
		}
		if !strings.Contains(got, c.want) {
			t.Errorf("%q served %q, moved %q: %q, want %q", c.claim, c.page, c.moved, got, c.want)
		}
	}
}

// net/http dials without the request's deadline: each step of a dial needs its
// own, or a silent host keeps a socket and goroutines for as long as the check
// runs. The link's own time is set far off, so only a step's bound can end it.
func TestCheckLeavesNoDialBehind(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0") // takes a connection, never answers TLS
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	closed := make(chan struct{})
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		io.Copy(io.Discard, conn) // until the other side closes
		close(closed)
	}()
	w := newWeb(t, func(http.ResponseWriter, *http.Request) {})
	w.wait, w.step = 10*time.Second, 300*time.Millisecond
	start := time.Now()
	w.dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, ln.Addr().String())
	}
	w.wantDropped(t, link("https://www.example.com/"), 0, "too slow")
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Error("the connection of a silent host is still open")
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("the handshake took %s", d)
	}

	ended := make(chan struct{})
	w.resolve = func(ctx context.Context, _ string) ([]netip.Addr, error) {
		defer close(ended)
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
			t.Error("the lookup has no deadline")
		}
		return nil, ctx.Err()
	}
	start = time.Now()
	w.wantDropped(t, link("https://www.example.com/"), 0, "too slow")
	<-ended
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("the lookup took %s", d)
	}
}

// A handshake that ends after its link was given up leaves an HTTP/2
// connection nobody uses.
func TestCheckClosesALateConnection(t *testing.T) {
	closed := make(chan struct{}, 1)
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.EnableHTTP2 = true
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateClosed {
			closed <- struct{}{}
		}
	}
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{testCert()}, NextProtos: []string{"h2"},
		GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
			time.Sleep(300 * time.Millisecond)
			return nil, nil
		}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	w := newWeb(t, func(http.ResponseWriter, *http.Request) {})
	w.roots.AddCert(srv.Certificate())
	w.wait = 100 * time.Millisecond
	w.dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
	w.wantDropped(t, link("https://www.example.com/"), 0, "too slow")
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Error("the late connection is still open")
	}
}

func TestCheckRefusesABadCertificate(t *testing.T) {
	w := newWeb(t, func(rw http.ResponseWriter, _ *http.Request) { fmt.Fprint(rw, page("Attention Is All You Need")) })
	w.wantDropped(t, link("https://www.example.org/"), 0, "certificate is not valid")
}

// A server's own words never reach the file through an error.
func TestDroppedKeepsTheServersWordsOut(t *testing.T) {
	w := newWeb(t, func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Location", "https://a.example.com/%zzKEEPOUT")
		rw.WriteHeader(http.StatusFound)
	})
	_, d := w.one(t, link("https://www.example.com/"))
	if d.Why == "" || strings.Contains(d.Why, "KEEPOUT") {
		t.Errorf("dropped %+v", d)
	}
}

func TestCheckKeepsTheOrderAndStopsWithItsContext(t *testing.T) {
	w := newWeb(t, func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/0" {
			time.Sleep(50 * time.Millisecond)
		}
		if r.URL.Path == "/3" {
			rw.WriteHeader(http.StatusForbidden)
		}
		fmt.Fprint(rw, page("Attention Is All You Need"))
	})
	var links []Link
	for i := range 8 {
		links = append(links, link(fmt.Sprintf("https://www.example.com/%d", i)))
	}
	f, err := Build(t.Context(), &w.Checker, "DEMO-8", Answer{Links: links})
	if err != nil || len(f.Links) != 7 || len(f.Dropped) != 1 {
		t.Fatalf("%+v, %v", f, err)
	}
	for i, l := range f.Links {
		if want := links[i+i/3-i/6].URL; l.URL != want {
			t.Errorf("place %d: %s, want %s", i, l.URL, want)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Build(ctx, &w.Checker, "DEMO-8", Answer{Links: links}); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
}
