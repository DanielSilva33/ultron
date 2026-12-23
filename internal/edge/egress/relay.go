package egress

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Site is one public site, reached as the proxy reaches a host: a name that
// leads to one private address is refused, and the address that was checked
// is the one dialed.
type Site struct {
	Host string
	// Resolve and Dial are as Proxy's. Roots nil is the system's.
	Resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	Dial    func(ctx context.Context, network, addr string) (net.Conn, error)
	Roots   *x509.CertPool
}

// ErrPrivate is a name that leads off the internet.
var ErrPrivate = errors.New("it resolves to an address that is not public")

const answerWait = 30 * time.Second

// RelayMost is how many requests one start may send to the site. A light walk
// asks under 60; 866 in 47 seconds made a host block this Mac.
const RelayMost = 300

// Transport sends to the site and nowhere else, over TLS it verifies. It adds
// no header and unpacks nothing.
func (s Site) Transport() *http.Transport {
	reach := &Proxy{Resolve: s.Resolve, Dial: s.Dial}
	return &http.Transport{
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			if addr != net.JoinHostPort(s.Host, "443") {
				return nil, errors.New("not the site's address")
			}
			addrs, err := reach.lookup(ctx, s.Host)
			if err != nil {
				return nil, err
			}
			for _, a := range addrs {
				if !Public(a) {
					return nil, ErrPrivate
				}
			}
			c, _, err := reach.dial(ctx, addrs)
			return c, err
		},
		TLSClientConfig:        &tls.Config{ServerName: s.Host, RootCAs: s.Roots},
		TLSHandshakeTimeout:    dialWait,
		ResponseHeaderTimeout:  answerWait,
		IdleConnTimeout:        headerWait,
		MaxResponseHeaderBytes: 64 << 10,
		DisableCompression:     true,
		ForceAttemptHTTP2:      true,
	}
}

// BadCertificate says whether err is the site's TLS and not the network.
func BadCertificate(err error) bool {
	return errors.As(err, new(*tls.CertificateVerificationError))
}

// Cut says whether a request got no whole answer of the site, or still waits
// for one: what a check says of the site then may be this Mac's fault, for a
// network that is gone, a hijacked name or a clock that is wrong look like a
// bad site from here.
func (p *Proxy) Cut() bool { return p.cut.Load() || p.broken.Load() || p.waiting.Load() > 0 }

// Answered says whether the site gave one whole answer.
func (p *Proxy) Answered() bool { return p.answered.Load() }

// Blocked says whether the host answered in the site's place: see Blocked the
// function. Nothing is sent after that.
func (p *Proxy) Blocked() bool { return p.blocked.Load() != 0 }

// Flooded says whether a client asked for more than RelayMost.
func (p *Proxy) Flooded() bool { return p.asked.Load() > RelayMost }

// Settle waits up to most for the requests of a client that has gone, so that
// an answer that is just through is not taken for one still waited for.
func (p *Proxy) Settle(most time.Duration) {
	for end := time.Now().Add(most); p.waiting.Load() > 0 && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
}

// ofOneHop are the headers that are about a connection, not the message.
var ofOneHop = []string{"Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Proxy-Connection", "Te", "Trailer", "Transfer-Encoding", "Upgrade"}

func passHeaders(to, from http.Header) {
	for k, v := range from {
		to[k] = v
	}
	for _, l := range from["Connection"] {
		for name := range strings.SplitSeq(l, ",") {
			to.Del(strings.TrimSpace(name))
		}
	}
	for _, k := range ofOneHop {
		to.Del(k)
	}
}

// relay is a plain-http door on loopback to one site: GET and HEAD, no body,
// no redirect followed, status, headers and body as they came.
func (p *Proxy) relay(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	if p.broken.Load() {
		http.Error(w, "egress: the journal cannot be written", http.StatusServiceUnavailable)
		return
	}
	ln := Line{TS: time.Now().UTC(), Run: p.Run, Host: p.Site.Host, Port: "443", Verdict: "refuse", Path: len(r.RequestURI)}
	n := p.asked.Add(1)
	defer func() {
		if ln.MS = time.Since(ln.TS).Milliseconds(); n <= RelayMost+1 { // one line for all the rest
			p.journal(ln)
		}
	}()
	refuse := func(status int, why string) {
		ln.Why = why
		http.Error(w, "egress: "+why, status)
	}
	own, _ := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	switch {
	case n > RelayMost:
		refuse(http.StatusTooManyRequests, whyFlooded)
		return
	case p.Blocked():
		w.Header().Set("Retry-After", strconv.FormatInt(max(1, p.blocked.Load()-time.Now().Unix()), 10))
		refuse(http.StatusTooManyRequests, whyBlocked)
		return
	case r.Method != http.MethodGet && r.Method != http.MethodHead:
		refuse(http.StatusMethodNotAllowed, "only GET and HEAD")
		return
	case own == nil || r.URL.Host != "" || r.Host != own.String():
		refuse(http.StatusForbidden, "this relay is asked for by its own address only")
		return
	case r.ContentLength != 0:
		refuse(http.StatusBadRequest, "no body")
		return
	}
	p.pool.Do(func() { p.site = p.Site.Transport() })

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(r.Context(), cancel)()
	req := (&http.Request{Method: r.Method, Host: p.Site.Host, Header: http.Header{},
		URL: &url.URL{Scheme: "https", Host: p.Site.Host, Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: r.URL.RawQuery}}).WithContext(ctx)
	passHeaders(req.Header, r.Header)
	if _, ok := req.Header["User-Agent"]; !ok {
		req.Header["User-Agent"] = nil // or Go names itself
	}
	p.waiting.Add(1)
	defer p.waiting.Add(-1) // once the outcome is kept
	resp, err := p.site.RoundTrip(req)
	if err != nil {
		p.cut.Store(true)
	}
	switch {
	case err == nil:
	case ctx.Err() != nil:
		ln.Verdict, ln.Why = "error", "the client left"
		return
	case errors.Is(err, ErrPrivate):
		refuse(http.StatusForbidden, p.Site.Host+" "+ErrPrivate.Error())
		return
	case BadCertificate(err):
		ln.Verdict = "error"
		refuse(http.StatusBadGateway, "its certificate is not good")
		return
	default:
		ln.Verdict = "error"
		refuse(http.StatusBadGateway, p.Site.Host+" could not be reached")
		return
	}
	defer resp.Body.Close()
	ln.Verdict, ln.Status = "allow", resp.StatusCode
	if ln.Until = Blocked(resp.StatusCode, resp.Header, time.Now()); !ln.Until.IsZero() {
		ln.Why = whyBlocked
		p.blocked.Store(ln.Until.Unix())
	}
	h := w.Header()
	passHeaders(h, resp.Header)
	for _, k := range []string{"Date", "Content-Type"} { // or the server here makes one up
		if _, ok := h[k]; !ok {
			h[k] = nil
		}
	}
	w.WriteHeader(resp.StatusCode)
	from := &readErr{r: resp.Body}
	ln.Down, err = io.Copy(w, from)
	if from.err == nil {
		if err == nil && ln.Until.IsZero() {
			p.answered.Store(true)
		}
		return
	}
	p.cut.Store(true)
	if ln.Verdict, ln.Why = "error", "the client left"; ctx.Err() == nil {
		ln.Why = "the answer was cut"
		panic(http.ErrAbortHandler) // half an answer must not end as a whole one
	}
}

// readErr keeps what ended the reads, which io.Copy mixes with the writes'.
type readErr struct {
	r   io.Reader
	err error
}

func (r *readErr) Read(b []byte) (int, error) {
	n, err := r.r.Read(b)
	if err != nil && err != io.EOF {
		r.err = err
	}
	return n, err
}
