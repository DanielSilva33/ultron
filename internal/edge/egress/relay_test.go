package egress

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"
)

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

// relayed serves site as example.com behind a relay. No name is looked up and
// no packet leaves: the resolver and the dialer are the test's.
func relayed(t *testing.T, site http.HandlerFunc, change func(*Site)) (at string, p *Proxy, lines func() []Line) {
	t.Helper()
	srv := httptest.NewTLSServer(site)
	t.Cleanup(srv.Close)
	s := &Site{Host: "example.com", Roots: srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs,
		Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
			if host != "example.com" {
				t.Errorf("a look-up of %s", host)
			}
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		},
		Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if addr != "93.184.216.34:443" {
				t.Errorf("dialed %s", addr)
			}
			return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
		}}
	if change != nil {
		change(s)
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	log := &lockedBuffer{}
	p = &Proxy{Site: s, Journal: log, Run: "live-1"}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Serve(ctx, l) }()
	end := sync.OnceFunc(func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(end)
	return "http://" + l.Addr().String(), p, func() (out []Line) {
		end()
		for b := range bytes.Lines(log.b.Bytes()) {
			var ln Line
			if err := json.Unmarshal(b, &ln); err != nil {
				t.Fatal(err)
			}
			out = append(out, ln)
		}
		return out
	}
}

func relayAsk(t *testing.T, method, url string, change func(*http.Request)) (*http.Response, string, error) {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if change != nil {
		change(req)
	}
	resp, err := (&http.Transport{DisableKeepAlives: true, DisableCompression: true}).RoundTrip(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp, string(b), err
}

func TestRelayPassesTheAnswerOn(t *testing.T) {
	var got http.Header
	at, p, lines := relayed(t, func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		if r.Host != "example.com" || r.TLS.ServerName != "example.com" {
			t.Errorf("asked for %s in %s", r.Host, r.TLS.ServerName)
		}
		w.Header().Set("Content-Security-Policy", "default-src 'self'")
		w.Header().Add("Set-Cookie", "a=1; Secure")
		w.Header().Add("Set-Cookie", "b=2")
		if r.URL.Path == "/moved" {
			w.Header().Set("Location", "https://other.example.com/")
			w.WriteHeader(http.StatusPermanentRedirect)
			return
		}
		w.Header()["Content-Type"] = nil
		w.WriteHeader(http.StatusTeapot)
		fmt.Fprintf(w, "<p>%s", r.URL.RequestURI())
	}, nil)
	resp, body, err := relayAsk(t, "GET", at+"/a%2Fb?c=d", func(r *http.Request) { r.Header["User-Agent"] = nil; r.Header.Set("X-Own", "1") })
	if err != nil {
		t.Fatal(err)
	}
	h := resp.Header
	if resp.StatusCode != http.StatusTeapot || body != "<p>/a%2Fb?c=d" || h.Get("Content-Security-Policy") != "default-src 'self'" || len(h["Set-Cookie"]) != 2 || h["Content-Type"] != nil {
		t.Errorf("%d %q %v", resp.StatusCode, body, h)
	}
	if len(got) != 1 || got.Get("X-Own") != "1" {
		t.Errorf("the site got %v, want the client's own header alone", got)
	}
	if resp, _, err := relayAsk(t, "HEAD", at+"/moved", nil); err != nil || resp.StatusCode != http.StatusPermanentRedirect || resp.Header.Get("Location") != "https://other.example.com/" {
		t.Errorf("a redirect: %v, %v", resp, err)
	}
	if ls := lines(); len(ls) != 2 || ls[0].Verdict != "allow" || ls[0].Status != http.StatusTeapot || ls[0].Host != "example.com" || ls[0].Down != int64(len(body)) || p.Cut() {
		t.Errorf("%+v, cut %v", ls, p.Cut())
	}
}

func TestRelayRefuses(t *testing.T) {
	asked := 0
	at, p, lines := relayed(t, func(http.ResponseWriter, *http.Request) { asked++ }, nil)
	for name, c := range map[string]struct {
		method string
		change func(*http.Request)
		status int
	}{
		"POST":             {"POST", nil, http.StatusMethodNotAllowed},
		"DELETE":           {"DELETE", nil, http.StatusMethodNotAllowed},
		"another host":     {"GET", func(r *http.Request) { r.Host = "other.example.com" }, http.StatusForbidden},
		"the site by name": {"GET", func(r *http.Request) { r.Host = "example.com" }, http.StatusForbidden},
		"a body":           {"GET", func(r *http.Request) { r.Body, r.ContentLength = io.NopCloser(strings.NewReader("x")), 1 }, http.StatusBadRequest},
	} {
		if resp, _, err := relayAsk(t, c.method, at+"/", c.change); err != nil || resp.StatusCode != c.status {
			t.Errorf("%s: %v, %v, want %d", name, resp, err, c.status)
		}
	}
	for _, line := range []string{"CONNECT example.com:443", "GET http://other.example.com/"} {
		conn, err := net.Dial("tcp", strings.TrimPrefix(at, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(conn, "%s HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", line, strings.TrimPrefix(at, "http://"))
		b, _ := io.ReadAll(conn)
		conn.Close()
		if s := string(b); !strings.HasPrefix(s, "HTTP/1.1 405") && !strings.HasPrefix(s, "HTTP/1.1 403") {
			t.Errorf("%s: %q", line, s)
		}
	}
	for _, ln := range lines() {
		if ln.Verdict != "refuse" {
			t.Errorf("%+v", ln)
		}
	}
	if asked != 0 || p.Cut() {
		t.Errorf("%d requests went out, cut %v", asked, p.Cut())
	}
}

func TestRelayTellsTheSiteFromTheNetwork(t *testing.T) {
	ok := func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "ok") }
	for name, c := range map[string]struct {
		site   http.HandlerFunc
		change func(*Site)
		status int // 0: the answer breaks off
		why    string
		cut    bool
	}{
		"the site's own 500": {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }, nil, 500, "", false},
		"a private address": {ok, func(s *Site) {
			s.Resolve = func(context.Context, string) ([]netip.Addr, error) {
				return []netip.Addr{netip.MustParseAddr("93.184.216.34"), netip.MustParseAddr("10.0.0.1")}, nil
			}
		}, 403, "not public", true},
		"a certificate nobody signed": {ok, func(s *Site) { s.Roots = nil }, 502, "certificate", true},
		"no way to it": {ok, func(s *Site) {
			s.Dial = func(context.Context, string, string) (net.Conn, error) { return nil, io.ErrUnexpectedEOF }
		}, 502, "could not be reached", true},
		"an answer that is cut": {func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			fmt.Fprint(w, "half")
			_ = http.NewResponseController(w).Flush()
			panic(http.ErrAbortHandler)
		}, nil, 0, "was cut", true},
	} {
		t.Run(name, func(t *testing.T) {
			at, p, lines := relayed(t, c.site, c.change)
			resp, _, err := relayAsk(t, "GET", at+"/", nil)
			if c.status == 0 && err == nil || c.status != 0 && (err != nil || resp.StatusCode != c.status) {
				t.Errorf("%v, %v, want %d", resp, err, c.status)
			}
			ls := lines()
			if p.Cut() != c.cut || len(ls) != 1 || !strings.Contains(ls[0].Why, c.why) {
				t.Errorf("cut %v, %+v", p.Cut(), ls)
			}
		})
	}
}

// TestRelayAClientThatLeavesFirst: a check gives up before the relay does, so
// what it says then is no word about the site.
func TestRelayAClientThatLeavesFirst(t *testing.T) {
	over := make(chan struct{})
	defer close(over)
	hang := func(ctx context.Context) {
		select {
		case <-ctx.Done():
		case <-over:
		}
	}
	for name, c := range map[string]struct {
		site   http.HandlerFunc
		change func(*Site)
	}{
		"in the look-up": {nil, func(s *Site) {
			s.Resolve = func(ctx context.Context, _ string) ([]netip.Addr, error) { hang(ctx); return nil, ctx.Err() }
		}},
		"in the dial": {nil, func(s *Site) {
			s.Dial = func(ctx context.Context, _, _ string) (net.Conn, error) { hang(ctx); return nil, ctx.Err() }
		}},
		"before the headers": {func(_ http.ResponseWriter, r *http.Request) { hang(r.Context()) }, nil},
		"in the body": {func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, "half")
			_ = http.NewResponseController(w).Flush()
			hang(r.Context())
		}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			at, p, lines := relayed(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/fine" {
					fmt.Fprint(w, "ok")
				} else if c.site != nil {
					c.site(w, r)
				}
			}, nil)
			if _, _, err := relayAsk(t, "GET", at+"/fine", nil); err != nil || p.Cut() {
				t.Fatalf("%v, cut %v", err, p.Cut())
			}
			if c.change != nil {
				at, p, lines = relayed(t, nil, c.change)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			if _, _, err := relayAsk(t, "GET", at+"/", func(r *http.Request) { *r = *r.WithContext(ctx) }); err == nil {
				t.Fatal("it was answered")
			}
			if !p.Cut() { // at once: the check's exit code is read next
				t.Error("not cut while the site is still waited for")
			}
			if lines(); !p.Cut() {
				t.Error("not cut once the relay let go")
			}
		})
	}
}

func TestRelayWithNoJournal(t *testing.T) {
	at, p, _ := relayed(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "ok") }, nil)
	p.Journal = fullDisk{}
	if _, _, err := relayAsk(t, "GET", at+"/", nil); err != nil {
		t.Fatal(err)
	}
	if resp, _, err := relayAsk(t, "GET", at+"/", nil); err != nil || resp.StatusCode != http.StatusServiceUnavailable || !p.Cut() {
		t.Errorf("%v, %v, cut %v: the 503 is this Mac's", resp, err, p.Cut())
	}
}
