package research

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge/egress"
)

const (
	linkWait      = 20 * time.Second // one link, its redirects and its body
	stepWait      = 5 * time.Second  // a lookup, a connection to one address, a handshake
	pageMost      = 4 << 20          // bytes read, after decompression
	headerMost    = 64 << 10
	redirectsMost = 5
	workers       = 4
)

// What CheckedBy says.
const (
	ByPage   = "page"
	ByOEmbed = "youtube-oembed"
)

// Checked is a link code opened. The fields beside Link are what it saw; the
// rest is still the session's word, but for the URL of a YouTube link, which
// is rewritten to its canonical form.
type Checked struct {
	Link
	CheckedBy     string `json:"checked_by"`
	Status        int    `json:"status"`
	FinalURL      string `json:"final_url"`
	PageTitle     string `json:"page_title"`
	TitleCheck    string `json:"title_check"`
	AuthorChecked bool   `json:"author_checked"` // code saw an author
	PageAuthor    string `json:"page_author,omitempty"`
	AuthorDiffers bool   `json:"author_differs,omitempty"` // from the claimed one
	// MinutesChecked: code saw how long the video or the whole playlist is.
	// The claim is Link.Minutes, and the two are never merged.
	MinutesChecked bool      `json:"minutes_checked"`
	PageMinutes    int       `json:"page_minutes,omitempty"`
	PageVideos     int       `json:"page_videos,omitempty"` // in the playlist
	CheckedAt      time.Time `json:"checked_at"`
}

// Dropped is a link that could not be opened, and why.
type Dropped struct {
	URL       string    `json:"url"`
	Status    int       `json:"status,omitempty"` // of the last answer
	FinalURL  string    `json:"final_url,omitempty"`
	Why       string    `json:"why"`
	CheckedAt time.Time `json:"checked_at"`
	// Unreached: the network failed, or the site did. It says nothing about
	// the link while this machine has no network.
	Unreached bool `json:"-"`
}

// Checker opens links. The zero value uses the system's resolver, dialer and
// certificates.
type Checker struct {
	resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	dial    func(ctx context.Context, network, addr string) (net.Conn, error)
	roots   *x509.CertPool
	wait    time.Duration
	step    time.Duration // of a dial, stepWait when zero
}

// refusal is a reason of ours, fit for the writer's file. An error of the
// network never goes there: a server may choose its text.
type refusal string

func (r refusal) Error() string { return string(r) }

// Check opens every link, in the order given. It fails only when ctx ends:
// a check cut short says nothing about a link.
func (c *Checker) Check(ctx context.Context, links []Link) (kept []Checked, dropped []Dropped, err error) {
	// net/http dials without the request's deadline, so each step has its own.
	t := &http.Transport{
		DialContext:            c.dialPublic,
		TLSHandshakeTimeout:    c.stepWait(),
		TLSClientConfig:        &tls.Config{RootCAs: c.roots},
		ForceAttemptHTTP2:      true,
		DisableKeepAlives:      true, // each hop is resolved and checked anew
		MaxResponseHeaderBytes: headerMost,
	}
	defer t.CloseIdleConnections() // a handshake that ended after its link
	client := &http.Client{Transport: t, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) > redirectsMost {
			return refusal(fmt.Sprintf("over %d redirects", redirectsMost))
		}
		if _, why := address(r.URL.String()); why != "" {
			return refusal("redirected: " + why)
		}
		r.Header.Del("Referer") // net/http adds the url it came from
		return nil
	}}
	type result struct {
		Checked
		each map[string]int // seconds of a playlist's videos
		err  error
	}
	results := make([]result, len(links))
	slots := make(chan struct{}, workers)
	var wg sync.WaitGroup
	for i, l := range links {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			r := &results[i]
			r.Link, r.CheckedAt = l, time.Now().UTC().Truncate(time.Second)
			r.each, r.err = c.visit(ctx, client, &r.Checked)
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	for _, r := range results {
		if r.err != nil {
			dropped = append(dropped, Dropped{URL: r.URL, Status: r.Status, FinalURL: r.FinalURL, Why: reason(r.err), CheckedAt: r.CheckedAt, Unreached: unreached(r.err)})
			continue
		}
		for _, list := range results {
			r.fromPlaylist(list.each)
		}
		kept = append(kept, r.Checked)
	}
	return kept, dropped, nil
}

// visit opens one link and reads its length, both in the time of one link.
func (c *Checker) visit(ctx context.Context, client *http.Client, l *Checked) (each map[string]int, err error) {
	wait := c.wait
	if wait == 0 {
		wait = linkWait
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	if err := c.open(ctx, client, l); err != nil {
		return nil, err
	}
	return lengths(ctx, client, l), nil
}

func (c *Checker) open(ctx context.Context, client *http.Client, l *Checked) error {
	u, why := address(l.URL)
	if why != "" {
		return refusal(why)
	}
	if canonical, ok := youtube(u); ok {
		l.URL = canonical
		return oembed(ctx, client, l)
	}
	resp, err := get(ctx, client, u.String(), "text/html,application/xhtml+xml", l)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	l.FinalURL = resp.Request.URL.String()
	if resp.StatusCode != http.StatusOK {
		return refusal(fmt.Sprintf("not opened: the site answered %d", resp.StatusCode))
	}
	if why := elsewhere(u, resp.Request.URL); why != "" {
		return refusal(why)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, pageMost))
	if err != nil {
		return err
	}
	kind := resp.Header.Get("Content-Type")
	if kind == "" {
		kind = http.DetectContentType(body)
	}
	media, params, _ := mime.ParseMediaType(kind)
	if media != "text/html" && media != "application/xhtml+xml" {
		return refusal("not a web page, so it has no title to check: link the page that presents it")
	}
	if l.PageTitle = pageTitle(body, params["charset"]); l.PageTitle == "" {
		return refusal("the page has no title")
	}
	if errorTitleRE().MatchString(l.PageTitle) {
		return refusal("the page's title says it is not there or not open to us")
	}
	host := resp.Request.URL.Hostname()
	if (l.Kind == kindVideo || videoHost(host)) && len(unnamed(words(l.PageTitle), siteWords(host))) == 0 {
		return refusal("a video page with no title of its own: the video is gone or private")
	}
	l.CheckedBy, l.TitleCheck = ByPage, titleCheck(l.Title, l.PageTitle, host)
	return nil
}

// get asks for one address and notes the status of the last answer in l.
func get(ctx context.Context, client *http.Client, addr, accept string, l *Checked) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, addr, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; link-checker/1.0)")
	req.Header.Set("Accept", accept)
	req.Header.Set("Accept-Language", l.Language+", en;q=0.5")
	resp, err := client.Do(req)
	if resp != nil {
		l.Status = resp.StatusCode // set beside an error too, on a refused redirect
	}
	return resp, err
}

// errorTitleRE finds the error page, the login wall and the robot check that
// come with a 200. A login phrase counts at the start, or as a whole part.
var errorTitleRE = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?i)not found|n[ãa]o encontrad|p[áa]gina no encontrada|^\W*(404|403|410)\b|\berror (4|5)\d\d\b|` +
		`no longer available|access denied|acesso negado|^just a moment|^attention required|are you (a robot|human)|` +
		`^before you continue|pardon our interruption|^robot check|^u[mn] momento\W*$|^(sign|log) ?in\b|^(entrar|fazer login|iniciar sess[ãa]o)\s*([|»·•:–—-]|$)|` +
		`([|»·•:]|\s[-–—])\s*(log ?in|sign ?in|entrar|fazer login|iniciar sess[ãa]o)\s*($|[|»·•]|[-–—]\s)`)
})

var (
	// homeRE is the path of a front page, in any language of the site.
	homeRE = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^/?(([a-z]{2}([-_][A-Za-z]{2})?|home|index\.(html?|php))/?)?$`)
	})
	// loginRE is the path of a login.
	loginRE = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?i)/(log[-_]?in|sign[-_]?in|service_?login|authwall|entrar)(/|\.[a-z]+$|$)`)
	})
)

// elsewhere says why the page a redirect ended on is not the one asked for,
// "" when it may be. Another host's front page may be what a short link or a
// moved site leads to, so there the title decides.
func elsewhere(asked, final *url.URL) string {
	login := func(u *url.URL) bool {
		h := strings.ToLower(u.Hostname())
		return strings.HasPrefix(h, "login.") || strings.HasPrefix(h, "signin.") || loginRE().MatchString(u.Path)
	}
	switch {
	case login(final) && !login(asked):
		return "not opened: the link leads to a login"
	case site(final) == site(asked) && homeRE().MatchString(final.Path) && !homeRE().MatchString(asked.Path):
		return "not opened: the link leads to the site's front page, so the page may be gone or closed"
	}
	return ""
}

// site is the host of u, one for a site's two usual names.
func site(u *url.URL) string {
	return strings.TrimPrefix(strings.TrimSuffix(strings.ToLower(u.Hostname()), "."), "www.")
}

// Address is the one to publish: the url asked for, or the last one when a
// redirect left its site. A short link leads where its owner says, today.
func (c Checked) Address() string {
	asked, err := url.Parse(c.URL)
	final, ferr := url.Parse(c.FinalURL)
	if err != nil || ferr != nil || c.FinalURL == "" || site(asked) == site(final) {
		return c.URL
	}
	return c.FinalURL
}

func videoHost(h string) bool {
	h = "." + strings.ToLower(h)
	return strings.HasSuffix(h, ".youtube.com") || strings.HasSuffix(h, ".youtu.be") || strings.HasSuffix(h, ".vimeo.com")
}

// dialPublic resolves, refuses the name when one of its addresses is not on
// the internet, and dials one it checked: a second lookup could answer
// something else. The transport calls it for each redirect too.
func (c *Checker) dialPublic(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	addrs, err := c.lookup(ctx, host)
	if err != nil {
		return nil, err
	}
	for _, a := range addrs {
		if !egress.Public(a) {
			return nil, refusal("the host leads to what is not a public address")
		}
	}
	dial := c.dial
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	for _, a := range addrs {
		dctx, cancel := context.WithTimeout(ctx, c.stepWait())
		var conn net.Conn
		conn, err = dial(dctx, network, net.JoinHostPort(a.String(), port))
		cancel()
		if err == nil {
			return conn, nil
		}
	}
	return nil, err
}

func (c *Checker) lookup(ctx context.Context, host string) ([]netip.Addr, error) {
	if a, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{a}, nil
	}
	resolve := c.resolve
	if resolve == nil {
		resolve = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, c.stepWait())
	defer cancel()
	addrs, err := resolve(ctx, host)
	if err == nil && len(addrs) == 0 {
		err = refusal("the host does not resolve")
	}
	return addrs, err
}

func (c *Checker) stepWait() time.Duration {
	if c.step == 0 {
		return stepWait
	}
	return c.step
}

// unreached says whether err may be this machine's network, not the link.
func unreached(err error) bool {
	ours, cert := refusal(""), (*tls.CertificateVerificationError)(nil)
	return !errors.As(err, &ours) && !errors.As(err, &cert)
}

// reason is err in our own words.
func reason(err error) string {
	var (
		ours refusal
		dns  *net.DNSError
		cert *tls.CertificateVerificationError
		uerr *url.Error
	)
	switch {
	case errors.As(err, &ours):
		return ours.Error()
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &uerr) && uerr.Timeout():
		return "too slow: the page did not end in time"
	case errors.As(err, &dns):
		return "the host does not resolve"
	case errors.As(err, &cert):
		return "the site's certificate is not valid"
	}
	return "the site could not be reached, or broke off"
}
