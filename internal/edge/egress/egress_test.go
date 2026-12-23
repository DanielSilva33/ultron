package egress

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// No packet leaves the machine: names resolve from a table, and every dial
// lands on a loopback listener.
type rig struct {
	t      *testing.T
	addr   string
	cancel context.CancelFunc
	done   chan error

	mu       sync.Mutex
	journal  strings.Builder
	resolved []string
	dialed   []string
}

func (r *rig) Write(b []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.journal.Write(b)
}

var names = map[string][]string{
	"api.example.com":  {"93.184.215.14"},
	"open.example.org": {"93.184.215.15"},
	"rebind.example":   {"93.184.215.14", "127.0.0.1"},
	"lan.example":      {"192.168.1.10"},
	"meta.example":     {"169.254.169.254"},
	"dead.example":     {"93.184.215.99"},
	"two.example":      {"93.184.215.99", "93.184.215.14"},
}

func start(t *testing.T, p *Proxy, upstream func(net.Conn)) *rig {
	t.Helper()
	far, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { far.Close() })
	go func() {
		for {
			c, err := far.Accept()
			if err != nil {
				return
			}
			go upstream(c)
		}
	}()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, addr: l.Addr().String(), done: make(chan error, 1)}
	if p.Journal == nil {
		p.Journal = r
	}
	p.Resolve = func(_ context.Context, host string) (out []netip.Addr, err error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.resolved = append(r.resolved, host)
		for _, a := range names[host] {
			out = append(out, netip.MustParseAddr(a))
		}
		return out, nil
	}
	p.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		r.mu.Lock()
		r.dialed = append(r.dialed, addr)
		r.mu.Unlock()
		if strings.HasPrefix(addr, "93.184.215.99") {
			return nil, errors.New("unreachable")
		}
		return (&net.Dialer{}).DialContext(ctx, network, far.Addr().String())
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	go func() { r.done <- p.Serve(ctx, l) }()
	t.Cleanup(cancel)
	return r
}

// ask sends one request line and gives the answer's status and body; an
// open tunnel comes back as conn.
func (r *rig) ask(line, behind string) (status int, body string, conn net.Conn, br *bufio.Reader) {
	r.t.Helper()
	c, err := net.Dial("tcp", r.addr)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { c.Close() })
	conn = c
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(conn, "%s HTTP/1.1\r\nHost: ignored.example\r\n\r\n%s", line, behind)
	br = bufio.NewReader(conn)
	method, _, _ := strings.Cut(line, " ")
	resp, err := http.ReadResponse(br, &http.Request{Method: method})
	if err != nil {
		r.t.Fatalf("%s: %v", line, err)
	}
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, strings.TrimSpace(string(b)), nil, nil
	}
	return 200, "", conn, br
}

// lines ends the proxy and reads its journal.
func (r *rig) lines() (out []Line) {
	r.t.Helper()
	r.cancel()
	select {
	case err := <-r.done:
		if err != nil {
			r.t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		r.t.Fatal("Serve did not return")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range strings.Split(strings.TrimSpace(r.journal.String()), "\n") {
		if s == "" {
			continue
		}
		var l Line
		if err := json.Unmarshal([]byte(s), &l); err != nil {
			r.t.Fatalf("journal line %q: %v", s, err)
		}
		out = append(out, l)
	}
	return out
}

// upper answers each line in upper case and closes at the end of input.
func upper(c net.Conn) {
	defer c.Close()
	sc := bufio.NewScanner(c)
	for sc.Scan() {
		fmt.Fprintln(c, strings.ToUpper(sc.Text()))
	}
	fmt.Fprintln(c, "BYE")
}

// echo answers with what it got.
func echo(c net.Conn) {
	defer c.Close()
	io.Copy(c, c)
}

func TestTunnelToAListedHost(t *testing.T) {
	r := start(t, &Proxy{Hosts: []string{"api.example.com"}, Run: "gate-1"}, echo)
	// The hello rides behind the CONNECT, before the answer to it.
	first := hello(t, "API.example.com") + "early\n"
	status, body, conn, br := r.ask("CONNECT API.example.com.:443", first)
	if status != 200 {
		t.Fatalf("status %d: %s", status, body)
	}
	fmt.Fprint(conn, "late\n")
	conn.(*net.TCPConn).CloseWrite()
	got, err := io.ReadAll(br)
	if err != nil || string(got) != first+"late\n" {
		t.Fatalf("got %q, %v", got, err)
	}
	n := int64(len(got))
	ls := r.lines()
	if len(ls) != 1 {
		t.Fatalf("journal: %+v", ls)
	}
	l := ls[0]
	if l.TS.IsZero() || l.Run != "gate-1" || l.Host != "api.example.com" || l.Port != "443" || l.Verdict != "allow" || l.Why != "" || l.Addr != "93.184.215.14" || l.Up != n || l.Down != n {
		t.Fatalf("journal line %+v", l)
	}
	if !slices.Equal(r.dialed, []string{"93.184.215.14:443"}) || len(r.resolved) != 1 {
		t.Fatalf("resolved %v, dialed %v: want one lookup and the address it gave", r.resolved, r.dialed)
	}
}

// hello is the first flight of a TLS client that asks for sni ("" asks for
// no name), as one record.
func hello(t *testing.T, sni string) string {
	t.Helper()
	near, far := net.Pipe()
	defer far.Close()
	go func() {
		defer near.Close()
		_ = tls.Client(near, &tls.Config{ServerName: sni, InsecureSkipVerify: true}).Handshake()
	}()
	head := make([]byte, 5)
	if _, err := io.ReadFull(far, head); err != nil {
		t.Fatal(err)
	}
	body := make([]byte, int(head[3])<<8|int(head[4]))
	if _, err := io.ReadFull(far, body); err != nil {
		t.Fatal(err)
	}
	return string(head) + string(body)
}

// inRecords cuts the hello's handshake bytes into TLS records of n bytes.
func inRecords(hello string, n int) (out string) {
	for part := range slices.Chunk([]byte(hello[5:]), n) {
		out += hello[:3] + string([]byte{byte(len(part) >> 8), byte(len(part))}) + string(part)
	}
	return out
}

// withExtension adds an extension at the end of the hello.
func withExtension(hello string, id uint16, data string) string {
	b := []byte(hello)
	add := string([]byte{byte(id >> 8), byte(id), byte(len(data) >> 8), byte(len(data))}) + data
	grow := func(at, size int) {
		n := len(add)
		for i := at + size - 1; i >= at; i-- {
			n += int(b[i])
			b[i], n = byte(n), n>>8
		}
	}
	grow(3, 2)                             // the record
	grow(6, 3)                             // the handshake message
	at := 5 + 4 + 2 + 32                   // version and random
	at += 1 + int(b[at])                   // session id
	at += 2 + int(b[at])<<8 + int(b[at+1]) // ciphers
	at += 1 + int(b[at])                   // compression
	grow(at, 2)
	return string(b) + add
}

// The host list is a list of names, and one address serves many: what the
// tunnel asks for inside TLS must be the name it was opened for.
func TestTLSName(t *testing.T) {
	const name = "api.example.com"
	good := hello(t, name)
	for _, tc := range []struct {
		title string
		parts []string
		web   bool
		why   string // "" = it goes through
	}{
		{"the name", []string{good}, false, ""},
		{"cut in two packets", []string{good[:3], good[3:60], good[60:]}, false, ""},
		{"cut in many records", []string{inRecords(good, 40)}, false, ""},
		{"another name", []string{hello(t, "evil.example")}, false, "the TLS hello asks for evil.example"},
		{"another name in many records", []string{inRecords(hello(t, "evil.example"), 40)}, false, "the TLS hello asks for evil.example"},
		{"a longer name", []string{hello(t, name+".evil.example")}, false, "the TLS hello asks for api.example.com.evil.example"},
		{"no name", []string{hello(t, "")}, false, "the TLS hello names no host"},
		{"a second, encrypted hello", []string{withExtension(good, 0xfe0d, "\x00\x00\x01\x00\x01\x07\x00\x01x\x00\x01y")}, false, "the TLS hello hides a name"},
		{"a second name", []string{withExtension(good, 0, "\x00\x0f\x00\x00\x0cevil.example")}, false, "no TLS hello"},
		{"not TLS", []string{"GET / HTTP/1.1\r\nHost: evil.example\r\n\r\n"}, false, "no TLS hello"},
		{"half a hello", []string{good[:60]}, false, "no TLS hello"},
		{"nothing", nil, false, "no TLS hello"},
		{"another name, any host", []string{hello(t, "evil.example")}, true, ""},
		{"not TLS, any host", []string{"SSH-2.0-x\r\n"}, true, ""},
	} {
		t.Run(tc.title, func(t *testing.T) {
			r := start(t, &Proxy{Hosts: []string{name}, AnyPublic: tc.web}, echo)
			status, body, conn, br := r.ask("CONNECT "+name+":443", "")
			if status != 200 {
				t.Fatalf("answer %d %q", status, body)
			}
			for _, p := range tc.parts {
				fmt.Fprint(conn, p)
				time.Sleep(20 * time.Millisecond) // a packet of its own
			}
			conn.(*net.TCPConn).CloseWrite()
			got, _ := io.ReadAll(br)
			ls := r.lines()
			if len(ls) != 1 {
				t.Fatalf("journal %+v", ls)
			}
			l, sent := ls[0], strings.Join(tc.parts, "")
			if tc.why == "" && (string(got) != sent || l.Verdict != "allow" || l.Up != int64(len(sent))) {
				t.Errorf("%d of %d bytes came back, journal %+v", len(got), len(sent), l)
			}
			if tc.why != "" && (len(got) != 0 || l.Verdict != "refuse" || l.Why != tc.why || l.Up+l.Down != 0) {
				t.Errorf("%d bytes came back, journal %+v; want refuse, %q", len(got), l, tc.why)
			}
		})
	}
}

// A client that opens a tunnel and says nothing holds nothing up.
func TestStopDuringTheHello(t *testing.T) {
	r := start(t, &Proxy{Hosts: []string{"api.example.com"}}, echo)
	if status, body, _, _ := r.ask("CONNECT api.example.com:443", ""); status != 200 {
		t.Fatalf("answer %d %q", status, body)
	}
	began := time.Now()
	if ls := r.lines(); len(ls) != 1 || ls[0].Verdict != "refuse" || time.Since(began) > 5*time.Second {
		t.Fatalf("after %s: %+v", time.Since(began), ls)
	}
}

func TestRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, line string
		web        bool
		status     int
		body       string
		verdict    string // "" = no journal line: not a CONNECT
		looked     bool   // the name went to the resolver
	}{
		{"plain GET", "GET http://api.example.com/", false, 405, "egress: only CONNECT", "", false},
		{"POST", "POST http://api.example.com/", true, 405, "egress: only CONNECT", "", false},
		{"another port", "CONNECT api.example.com:22", false, 403, "egress: only port 443", "refuse", false},
		{"another port, any host", "CONNECT open.example.org:80", true, 403, "egress: only port 443", "refuse", false},
		{"unlisted host", "CONNECT open.example.org:443", false, 403, "egress: open.example.org is not on the list", "refuse", false},
		{"a listed name inside another", "CONNECT api.example.com.evil.example:443", false, 403, "egress: api.example.com.evil.example is not on the list", "refuse", false},
		{"an address, listed role", "CONNECT 93.184.215.14:443", false, 403, "egress: 93.184.215.14 is not on the list", "refuse", false},
		{"not a host name", "CONNECT a_b!c:443", true, 400, "egress: want CONNECT host:443", "refuse", false},
		{"loopback address", "CONNECT 127.0.0.1:443", true, 403, "egress: 127.0.0.1 resolves to 127.0.0.1, which is not a public address", "refuse", false},
		{"loopback v6", "CONNECT [::1]:443", true, 403, "egress: ::1 resolves to ::1, which is not a public address", "refuse", false},
		{"private", "CONNECT lan.example:443", true, 403, "egress: lan.example resolves to 192.168.1.10, which is not a public address", "refuse", true},
		{"metadata", "CONNECT meta.example:443", true, 403, "egress: meta.example resolves to 169.254.169.254, which is not a public address", "refuse", true},
		{"a public and a loopback address", "CONNECT rebind.example:443", true, 403, "egress: rebind.example resolves to 127.0.0.1, which is not a public address", "refuse", true},
		{"no address", "CONNECT nowhere.example:443", true, 502, "egress: nowhere.example does not resolve", "error", true},
		{"unreachable", "CONNECT dead.example:443", true, 502, "egress: dead.example could not be reached", "error", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := start(t, &Proxy{Hosts: []string{"api.example.com"}, AnyPublic: tc.web}, upper)
			status, body, _, _ := r.ask(tc.line, "")
			if status != tc.status || body != tc.body {
				t.Errorf("answer %d %q, want %d %q", status, body, tc.status, tc.body)
			}
			ls := r.lines()
			switch {
			case tc.verdict == "" && len(ls) != 0:
				t.Errorf("journal %+v, want none", ls)
			case tc.verdict != "" && (len(ls) != 1 || ls[0].Verdict != tc.verdict || "egress: "+ls[0].Why != tc.body || ls[0].Up+ls[0].Down != 0):
				t.Errorf("journal %+v, want one %s line saying %q", ls, tc.verdict, tc.body)
			}
			if (len(r.resolved) > 0) != tc.looked {
				t.Errorf("resolved %v", r.resolved)
			}
			if tc.verdict != "error" && len(r.dialed) > 0 {
				t.Errorf("dialed %v", r.dialed)
			}
		})
	}
}

// A listed name is checked like any other: its DNS is not ours.
func TestListedHostAtAPrivateAddress(t *testing.T) {
	r := start(t, &Proxy{Hosts: []string{"lan.example"}}, upper)
	status, body, _, _ := r.ask("CONNECT lan.example:443", "")
	if status != 403 || !strings.Contains(body, "192.168.1.10, which is not a public address") {
		t.Fatalf("answer %d %q", status, body)
	}
}

func TestAnyPublicHostAndTheNextAddress(t *testing.T) {
	r := start(t, &Proxy{AnyPublic: true}, upper)
	if status, body, _, _ := r.ask("CONNECT two.example:443", ""); status != 200 {
		t.Fatalf("answer %d %q", status, body)
	}
	r.lines()
	if want := []string{"93.184.215.99:443", "93.184.215.14:443"}; !slices.Equal(r.dialed, want) {
		t.Fatalf("dialed %v, want %v", r.dialed, want)
	}
}

func TestStopClosesTunnelsAndWritesTheirLine(t *testing.T) {
	r := start(t, &Proxy{AnyPublic: true}, func(c net.Conn) { io.Copy(io.Discard, c) })
	_, _, conn, br := r.ask("CONNECT open.example.org:443", "")
	if conn == nil {
		t.Fatal("no tunnel")
	}
	ls := r.lines()
	if len(ls) != 1 || ls[0].Verdict != "allow" {
		t.Fatalf("journal %+v", ls)
	}
	if _, err := br.ReadByte(); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("the tunnel is still open: %v", err)
	}
}

type fullDisk struct{}

func (fullDisk) Write([]byte) (int, error) { return 0, errors.New("no space left") }

// What cannot be journaled does not go out.
func TestABrokenJournalClosesTheProxy(t *testing.T) {
	r := start(t, &Proxy{Hosts: []string{"api.example.com"}, Journal: fullDisk{}}, upper)
	r.ask("CONNECT open.example.org:443", "")
	// The line is written after the answer.
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		status, body, _, _ := r.ask("CONNECT api.example.com:443", "")
		if status == 503 && body == "egress: the journal cannot be written" {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("answer %d %q", status, body)
		}
	}
}

func TestPublic(t *testing.T) {
	for _, a := range []string{"93.184.215.14", "1.1.1.1", "172.15.0.1", "172.32.0.1", "100.63.255.255", "100.128.0.1", "2606:4700::6810:1722", "::ffff:1.1.1.1"} {
		if !Public(netip.MustParseAddr(a)) {
			t.Errorf("%s: refused, want public", a)
		}
	}
	for _, a := range []string{
		"127.0.0.1", "127.8.8.8", "::1", "0.0.0.0", "0.1.2.3", "::",
		"10.0.0.1", "172.16.0.1", "172.31.255.255", "192.168.0.1", "fd00::1", "fd00:ec2::254",
		"169.254.169.254", "169.254.1.1", "fe80::1", "fe80::1%en0", "100.100.100.200", "100.64.0.1",
		"192.0.0.192", "192.0.2.1", "198.18.0.1", "198.51.100.1", "203.0.113.1", "224.0.0.251", "239.1.1.1", "ff02::1", "255.255.255.255", "240.0.0.1",
		"::ffff:127.0.0.1", "::ffff:10.0.0.1", "::ffff:169.254.169.254", "::127.0.0.1", "::ffff:0:127.0.0.1",
		"64:ff9b::7f00:1", "64:ff9b:1::1", "2002:7f00:1::1", "2001::1", "2001:db8::1", "fec0::1", "100::1", "2606:4700::1%en0",
	} {
		if Public(netip.MustParseAddr(a)) {
			t.Errorf("%s: public, want refused", a)
		}
	}
}
