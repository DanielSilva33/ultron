// Package embedder calls the local embedding server (ADR-0004): an
// OpenAI-compatible /v1/embeddings that only this machine can reach.
package embedder

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// ErrNotInternal: chunk text goes only to a loopback address or to a bare
// service name, which resolves only on a compose network.
var ErrNotInternal = errors.New("embedder: the URL must be http on a loopback address or a bare service name, without credentials")

// ErrResponse: the server answered, but not as the configured model.
var ErrResponse = errors.New("embedder: unexpected response")

// CheckURL refuses any endpoint a packet could leave the machine for.
func CheckURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Hostname() == "" {
		return ErrNotInternal
	}
	h := u.Hostname()
	if ip := net.ParseIP(h); ip != nil {
		if ip.IsLoopback() {
			return nil
		}
		return ErrNotInternal
	}
	if h == "localhost" || !strings.ContainsAny(h, ".:") {
		return nil
	}
	return ErrNotInternal
}

// ErrNoNet: a service-name URL needs the embed network's subnet, the only
// place its name may resolve to.
var ErrNoNet = errors.New("embedder: a service-name URL needs the embed network subnet (ULTRON_EMBED_NET), a private prefix")

// ErrRefused: the server refused this input (an HTTP error status that
// clipping did not cure); another input may still pass.
var ErrRefused = domain.ErrEmbedRefused

// Client embeds texts as one model of one dimension, and refuses every
// response that says otherwise. It never follows a redirect, never uses a
// proxy, and connects only to loopback or the embed network.
type Client struct {
	url   string
	model string
	dim   int
	// Batch is the most texts per request.
	Batch int
	http  *http.Client
	net   netip.Prefix
	// lookup resolves a host; tests stand in a resolver.
	lookup func(ctx context.Context, host string) ([]netip.Addr, error)
}

// New is NewOnNet without a subnet: loopback URLs only.
func New(raw, model string, dim int, timeout time.Duration) (*Client, error) {
	return NewOnNet(raw, model, dim, timeout, "")
}

// NewOnNet checks the URL before any text can be sent. subnet is the embed
// network (a private CIDR); a service-name URL refuses to start without it.
// timeout bounds one request.
func NewOnNet(raw, model string, dim int, timeout time.Duration, subnet string) (*Client, error) {
	if err := CheckURL(raw); err != nil {
		return nil, err
	}
	if model == "" || dim < 1 {
		return nil, errors.New("embedder: a model id and a dimension are required")
	}
	var pfx netip.Prefix
	if subnet != "" {
		p, err := netip.ParsePrefix(subnet)
		if err != nil || !privateNet(p.Masked()) {
			return nil, ErrNoNet
		}
		pfx = p.Masked()
	}
	if u, _ := url.Parse(raw); !loopbackHost(u.Hostname()) && !pfx.IsValid() {
		return nil, ErrNoNet
	}
	return newClient(raw, model, dim, timeout, pfx, nil), nil
}

func newClient(raw, model string, dim int, timeout time.Duration, pfx netip.Prefix,
	lookup func(context.Context, string) ([]netip.Addr, error)) *Client {
	if lookup == nil {
		lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	c := &Client{url: raw, model: model, dim: dim, Batch: 16, net: pfx, lookup: lookup}
	c.http = &http.Client{
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		// Proxy nil: HTTP(S)_PROXY in the environment must not see chunk text.
		Transport: &http.Transport{Proxy: nil, DialContext: c.dial, MaxIdleConnsPerHost: 4, IdleConnTimeout: time.Minute},
	}
	return c
}

func loopbackHost(h string) bool {
	if ip := net.ParseIP(h); ip != nil {
		return ip.IsLoopback()
	}
	return h == "localhost"
}

func privateNet(p netip.Prefix) bool {
	if !p.IsValid() || !p.Addr().IsPrivate() {
		return false
	}
	last := p.Addr().As16()
	bits := p.Bits()
	if p.Addr().Is4() {
		bits += 96
	}
	for i := bits; i < 128; i++ {
		last[i/8] |= 1 << (7 - i%8)
	}
	l := netip.AddrFrom16(last)
	if p.Addr().Is4() {
		l = l.Unmap()
	}
	return l.IsPrivate()
}

func (c *Client) allowed(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsLoopback() || c.net.IsValid() && c.net.Contains(a)
}

// dial resolves the host itself and connects only to an allowed address:
// a name that resolves upstream (Docker DNS forwards a miss) is refused
// before a packet leaves. The dialer's Control checks again, at connect.
func (c *Client) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := c.lookup(ctx, host)
	if err != nil {
		return nil, err
	}
	d := net.Dialer{Control: func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil || !c.allowed(ap.Addr()) {
			return fmt.Errorf("%w: %s resolves outside loopback and the embed network", ErrNotInternal, host)
		}
		return nil
	}}
	err = fmt.Errorf("%w: %s resolves to no address", ErrNotInternal, host)
	for _, ip := range ips {
		if !c.allowed(ip) {
			err = fmt.Errorf("%w: %s resolves outside loopback and the embed network", ErrNotInternal, host)
			continue
		}
		conn, derr := d.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
		if derr == nil {
			return conn, nil
		}
		err = derr
	}
	return nil, err
}

// Embed returns one unit vector per text, in order.
func (c *Client) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, 0, len(texts))
	for i := 0; i < len(texts); i += c.Batch {
		vs, err := c.embed(ctx, texts[i:min(i+c.Batch, len(texts))])
		if err != nil {
			return nil, err
		}
		out = append(out, vs...)
	}
	return out, nil
}

// embed retries a batch the server calls too large one text at a time, and
// such a text clipped to 3/4 of its runes: llama-server refuses an input
// over its context instead of truncating, and only its tokenizer counts.
func (c *Client) embed(ctx context.Context, texts []string) ([][]float32, error) {
	vs, status, err := c.post(ctx, texts)
	if err == nil || status != http.StatusBadRequest && status != http.StatusRequestEntityTooLarge {
		return vs, err
	}
	if len(texts) > 1 {
		out := make([][]float32, 0, len(texts))
		for _, t := range texts {
			v, err := c.embed(ctx, []string{t})
			if err != nil {
				return nil, err
			}
			out = append(out, v...)
		}
		return out, nil
	}
	t := []rune(texts[0])
	for range 6 {
		t = t[:len(t)*3/4]
		if vs, _, err2 := c.post(ctx, []string{string(t)}); err2 == nil {
			return vs, nil
		}
	}
	return nil, err
}

// The request names no model: llama-server then answers with its own alias
// (it echoes a model the request names), so the response's model is the
// server's word, not ours.
type request struct {
	Input []string `json:"input"`
}

type response struct {
	Model string `json:"model"`
	Data  []struct {
		Index     int       `json:"index"`
		Embedding []float32 `json:"embedding"`
	} `json:"data"`
}

func (c *Client) post(ctx context.Context, texts []string) ([][]float32, int, error) {
	body, _ := json.Marshal(request{Input: texts})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("embedder: %w", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, resp.StatusCode, fmt.Errorf("embedder: %w", err)
	}
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusServiceUnavailable, http.StatusTooManyRequests:
		// Loading or busy: the server, not this input.
		return nil, resp.StatusCode, fmt.Errorf("embedder: HTTP %d", resp.StatusCode)
	default:
		return nil, resp.StatusCode, fmt.Errorf("%w: HTTP %d", ErrRefused, resp.StatusCode)
	}
	var r response
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, resp.StatusCode, fmt.Errorf("%w: %w", ErrResponse, err)
	}
	if r.Model != c.model {
		return nil, resp.StatusCode, fmt.Errorf("%w: model %.80q, want %q", ErrResponse, r.Model, c.model)
	}
	if len(r.Data) != len(texts) {
		return nil, resp.StatusCode, fmt.Errorf("%w: %d vectors for %d inputs", ErrResponse, len(r.Data), len(texts))
	}
	out := make([][]float32, len(texts))
	for _, d := range r.Data {
		if d.Index < 0 || d.Index >= len(out) || out[d.Index] != nil {
			return nil, resp.StatusCode, fmt.Errorf("%w: bad index", ErrResponse)
		}
		if len(d.Embedding) != c.dim {
			return nil, resp.StatusCode, fmt.Errorf("%w: a vector of %d, want %d", ErrResponse, len(d.Embedding), c.dim)
		}
		v, ok := unit(d.Embedding)
		if !ok {
			return nil, resp.StatusCode, fmt.Errorf("%w: a zero or non-finite vector", ErrResponse)
		}
		out[d.Index] = v
	}
	return out, resp.StatusCode, nil
}

func unit(v []float32) ([]float32, bool) {
	var s float64
	for _, x := range v {
		s += float64(x) * float64(x)
	}
	if s == 0 || math.IsNaN(s) || math.IsInf(s, 0) {
		return nil, false
	}
	n := float32(1 / math.Sqrt(s))
	for i := range v {
		v[i] *= n
	}
	return v, true
}
