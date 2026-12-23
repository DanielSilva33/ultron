//go:build e2esite

package main

import (
	"context"
	"crypto/x509"
	"net"
	"net/netip"
	"os"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge/lane"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// e2eSite is ADDRESS,CAFILE of the public site's stand-in on this machine. The
// end-to-end test sets it with -ldflags -X: no installed binary has this
// file, so none can be told of another site.
var e2eSite string

func init() {
	newVerifier = func(want config.LaneLive) *lane.Verifier {
		v := lane.NewVerifier(want)
		addr, ca, _ := strings.Cut(e2eSite, ",")
		b, _ := os.ReadFile(ca)
		v.Site.Roots = x509.NewCertPool()
		v.Site.Roots.AppendCertsFromPEM(b)
		v.Site.Resolve = func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		}
		v.Site.Dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		}
		v.Online = func(context.Context) bool { return true }
		sleep := v.Sleep
		v.Sleep = func(ctx context.Context, d time.Duration) { sleep(ctx, d/50) }
		return v
	}
}
