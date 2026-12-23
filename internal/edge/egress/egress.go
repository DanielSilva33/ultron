// Package egress is the only way out of the fence: an HTTP proxy that takes
// CONNECT to port 443 of the hosts a role may reach, checks that the TLS
// inside asks for the same name, and takes nothing else. It
// lives in the process that starts the fenced one, so an orphan has no way
// out.
package egress

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	headerWait  = 10 * time.Second
	resolveWait = 10 * time.Second
	dialWait    = 10 * time.Second // per address
	idleWait    = 10 * time.Minute // a tunnel with no byte either way
)

// Proxy serves one start. Set the fields before Serve.
type Proxy struct {
	Hosts []string // lowercase names
	// AnyPublic lets any other name through too, while it is on the internet.
	// The name inside TLS is then not checked: no list is there to hold.
	AnyPublic bool
	// Site makes it a relay of one site in place of a proxy: see relay.
	Site    *Site
	Journal io.Writer
	Run     string // the start, named in every line of a journal starts share
	// Resolve and Dial are the resolver and the dialer; nil is the system's.
	Resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	Dial    func(ctx context.Context, network, addr string) (net.Conn, error)

	mu     sync.Mutex
	broken atomic.Bool // a line did not reach the journal
	pool   sync.Once
	site   http.RoundTripper

	// Of a relay: see Cut and Answered.
	cut, answered atomic.Bool
	asked         atomic.Int64
	waiting       atomic.Int64 // requests the site has not answered whole
	blocked       atomic.Int64 // Line.Until in unix seconds, 0 for no block
}

// Line is the journal's line of one CONNECT, written when it ends.
type Line struct {
	TS      time.Time `json:"ts"` // the start
	Run     string    `json:"run,omitempty"`
	Host    string    `json:"host"`
	Port    string    `json:"port,omitempty"`
	Verdict string    `json:"verdict"` // allow, refuse, or error: allowed, and not reached
	Why     string    `json:"why,omitempty"`
	Addr    string    `json:"addr,omitempty"` // the address dialed
	Up      int64     `json:"up"`             // bytes from the fence
	Down    int64     `json:"down"`
	MS      int64     `json:"ms"`
	Status  int       `json:"status,omitempty"` // a relay's: what the site answered
	Path    int       `json:"path,omitempty"`   // a relay's: bytes of the path and query, which may carry something out

	Until time.Time `json:"until,omitzero"` // a relay's: the host blocked it, and is asked nothing before
}

// Serve answers on l until ctx ends. It closes the open tunnels and returns
// once each has its journal line.
func (p *Proxy) Serve(ctx context.Context, l net.Listener) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var open sync.WaitGroup
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p.mu.Lock()
			if ctx.Err() != nil {
				p.mu.Unlock()
				return
			}
			open.Add(1)
			p.mu.Unlock()
			defer open.Done()
			p.serve(ctx, w, r)
		}),
		ReadHeaderTimeout: headerWait,
		IdleTimeout:       headerWait,
		MaxHeaderBytes:    16 << 10,
		ErrorLog:          log.New(io.Discard, "", 0), // it would print what a client sent
	}
	stop := context.AfterFunc(ctx, func() { srv.Close() })
	defer stop()
	err := srv.Serve(l)
	cancel()
	p.mu.Lock() // no request joins open after this
	p.mu.Unlock()
	open.Wait()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

var hostRE = regexp.MustCompile(`^[a-z0-9._:-]{1,253}$`)

func (p *Proxy) serve(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	if p.Site != nil {
		p.relay(ctx, w, r)
		return
	}
	if r.Method != http.MethodConnect {
		http.Error(w, "egress: only CONNECT", http.StatusMethodNotAllowed)
		return
	}
	if p.broken.Load() {
		http.Error(w, "egress: the journal cannot be written", http.StatusServiceUnavailable)
		return
	}
	ln := Line{TS: time.Now().UTC(), Run: p.Run, Verdict: "refuse"}
	defer func() {
		ln.MS = time.Since(ln.TS).Milliseconds()
		p.journal(ln)
	}()
	refuse := func(status int, why string) {
		ln.Why = why
		http.Error(w, "egress: "+why, status)
	}

	host, port, err := net.SplitHostPort(r.Host)
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if err != nil || !hostRE.MatchString(host) {
		refuse(http.StatusBadRequest, "want CONNECT host:443")
		return
	}
	ln.Host = host
	if port != "443" {
		refuse(http.StatusForbidden, "only port 443")
		return
	}
	ln.Port = port
	if !p.AnyPublic && !slices.Contains(p.Hosts, host) {
		refuse(http.StatusForbidden, host+" is not on the list")
		return
	}
	addrs, err := p.lookup(ctx, host)
	if err != nil {
		ln.Verdict = "error"
		refuse(http.StatusBadGateway, host+" does not resolve")
		return
	}
	// One bad address refuses the name: a mixed answer is a rebinding try.
	for _, a := range addrs {
		if !Public(a) {
			refuse(http.StatusForbidden, fmt.Sprintf("%s resolves to %s, which is not a public address", host, a))
			return
		}
	}
	up, addr, err := p.dial(ctx, addrs)
	if err != nil {
		ln.Verdict = "error"
		refuse(http.StatusBadGateway, host+" could not be reached")
		return
	}
	defer up.Close()
	ln.Addr = addr.String()
	conn, buf, err := http.NewResponseController(w).Hijack()
	if err != nil {
		ln.Verdict, ln.Why = "error", "no tunnel on this connection"
		return
	}
	defer conn.Close()
	if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		ln.Verdict, ln.Why = "error", "the client left"
		return
	}
	// What the client sent behind its CONNECT is already in the buffer.
	early, _ := buf.Reader.Peek(buf.Reader.Buffered())
	if !p.AnyPublic {
		if early, ln.Why = checkHello(ctx, conn, early, host); ln.Why != "" {
			return // nothing went up
		}
	}
	ln.Verdict = "allow"
	ln.Up, ln.Down = tunnel(ctx, conn, up, early)
}

// extECH is the TLS extension that carries a second hello, encrypted.
const extECH = 0xfe0d

// checkHello reads the client's TLS hello, early first, and says why it must
// not go to host: one address serves many names, so the CONNECT alone does
// not say which one is asked. It returns every byte it read.
func checkHello(ctx context.Context, conn net.Conn, early []byte, host string) (read []byte, why string) {
	ctx, cancel := context.WithTimeout(ctx, headerWait)
	defer cancel()
	var got bytes.Buffer
	c := helloConn{Conn: conn, r: io.TeeReader(io.MultiReader(bytes.NewReader(early), conn), &got)}
	var hello *tls.ClientHelloInfo
	// The server side of crypto/tls puts the records together and parses; it
	// is stopped at the hello, and none of its answers is written.
	_ = tls.Server(c, &tls.Config{GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
		hello = h
		return nil, errors.New("read")
	}}).HandshakeContext(ctx)
	switch {
	case hello == nil:
		return nil, "no TLS hello"
	case slices.Contains(hello.Extensions, extECH):
		return nil, "the TLS hello hides a name"
	case hello.ServerName == "":
		return nil, "the TLS hello names no host"
	case strings.ToLower(hello.ServerName) != host:
		if name := strings.ToLower(hello.ServerName); hostRE.MatchString(name) {
			return nil, "the TLS hello asks for " + name
		}
		return nil, "the TLS hello asks for another name"
	}
	return got.Bytes(), ""
}

// helloConn reads from r and writes nothing.
type helloConn struct {
	net.Conn
	r io.Reader
}

func (c helloConn) Read(b []byte) (int, error)  { return c.r.Read(b) }
func (c helloConn) Write(b []byte) (int, error) { return len(b), nil }

func (p *Proxy) journal(ln Line) {
	b, err := json.Marshal(ln)
	if err == nil {
		p.mu.Lock()
		_, err = p.Journal.Write(append(b, '\n'))
		p.mu.Unlock()
	}
	if err != nil {
		p.broken.Store(true)
	}
}

func (p *Proxy) lookup(ctx context.Context, host string) ([]netip.Addr, error) {
	if a, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{a}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, resolveWait)
	defer cancel()
	resolve := p.Resolve
	if resolve == nil {
		resolve = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	addrs, err := resolve(ctx, host)
	if err == nil && len(addrs) == 0 {
		err = errors.New("no address")
	}
	return addrs, err
}

// dial connects to one of the addresses that were checked, never to the
// name: a second lookup could answer something else.
func (p *Proxy) dial(ctx context.Context, addrs []netip.Addr) (c net.Conn, addr netip.Addr, err error) {
	dial := p.Dial
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	for _, addr = range addrs {
		dctx, cancel := context.WithTimeout(ctx, dialWait)
		c, err = dial(dctx, "tcp", netip.AddrPortFrom(addr, 443).String())
		cancel()
		if err == nil {
			return c, addr, nil
		}
	}
	return nil, addr, err
}

// tunnel copies both ways until both sides are done, one fails, or ctx ends.
func tunnel(ctx context.Context, in, out net.Conn, early []byte) (up, down int64) {
	closeBoth := func() { in.Close(); out.Close() }
	stop := context.AfterFunc(ctx, closeBoth)
	defer stop()
	idle := time.AfterFunc(idleWait, closeBoth)
	defer idle.Stop()
	pipe := func(dst, src net.Conn, n *int64, early []byte) {
		w := writerFunc(func(b []byte) (int, error) {
			idle.Reset(idleWait)
			k, err := dst.Write(b)
			*n += int64(k)
			return k, err
		})
		_, err := w.Write(early)
		if err == nil {
			_, err = io.Copy(w, src)
		}
		half, ok := dst.(interface{ CloseWrite() error })
		if err != nil || !ok || half.CloseWrite() != nil {
			closeBoth()
		}
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); pipe(in, out, &down, nil) }()
	pipe(out, in, &up, early)
	wg.Wait()
	return up, down
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(b []byte) (int, error) { return f(b) }

// special are the ranges netip has no predicate for that lead to this
// machine, its network, or an IPv4 address in disguise.
var special = func() (out []netip.Prefix) {
	for _, s := range []string{
		"0.0.0.0/8",       // this network
		"100.64.0.0/10",   // carrier NAT, and Tailscale; a cloud's metadata too
		"192.0.0.0/24",    // protocol assignments
		"192.0.2.0/24",    // documentation
		"198.18.0.0/15",   // benchmarks
		"198.51.100.0/24", // documentation
		"203.0.113.0/24",  // documentation
		"240.0.0.0/4",     // reserved, broadcast
		"::/96",           // IPv4-compatible
		"64:ff9b::/96",    // NAT64
		"64:ff9b:1::/48",  // NAT64, local
		"100::/64",        // discard
		"2001::/23",       // Teredo and other assignments
		"2001:db8::/32",   // documentation
		"2002::/16",       // 6to4
		"fec0::/10",       // site-local
		"::ffff:0:0:0/96", // IPv4-translated
	} {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()

// Public reports whether a is an address of the internet: not this machine,
// not its network, not a cloud's metadata service.
func Public(a netip.Addr) bool {
	if a.Zone() != "" {
		return false
	}
	a = a.Unmap()
	return a.IsGlobalUnicast() && !a.IsPrivate() &&
		!slices.ContainsFunc(special, func(p netip.Prefix) bool { return p.Contains(a) })
}
