package brainclient

import (
	"errors"
	"net"
	"net/url"
)

// ErrCleartextURL: the bearer would cross a network unencrypted.
var ErrCleartextURL = errors.New("brain URL: want https, or http to 127.0.0.1, ::1 or localhost")

// CheckURL refuses a base URL that would send the token in clear text off
// this host.
func CheckURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ErrCleartextURL
	}
	h := u.Hostname()
	ip := net.ParseIP(h)
	switch {
	case u.Scheme == "https":
		return nil
	case u.Scheme == "http" && (h == "localhost" || ip != nil && ip.IsLoopback()):
		return nil
	}
	return ErrCleartextURL
}

// Loopback reports a URL CheckURL accepts whose host is this machine. It
// is the rule for a caller nobody prompted (a hook): its token must not
// leave the host because an environment variable said so.
func Loopback(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || CheckURL(raw) != nil {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return u.Hostname() == "localhost" || ip != nil && ip.IsLoopback()
}
