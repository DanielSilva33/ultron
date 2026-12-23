package brainclient

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCheckURL(t *testing.T) {
	for raw, ok := range map[string]bool{
		"http://127.0.0.1:7730":     true,
		"http://[::1]:7730":         true,
		"http://localhost:7730":     true,
		"https://brain.example.com": true,
		"http://10.0.0.5:7730":      false,
		"http://brain.example.com":  false,
		"http://127.0.0.1.nip.io":   false,
		"http://localhost.example":  false,
		"ftp://127.0.0.1":           false,
		"127.0.0.1:7730":            false,
		"http://":                   false,
		"https://":                  false,
	} {
		if err := CheckURL(raw); (err == nil) != ok {
			t.Errorf("%s: %v", raw, err)
		}
	}
}

// hosts sends every address to its own handler and counts what got there.
type hosts map[string]http.HandlerFunc

func (h hosts) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	h[r.URL.Scheme+"://"+r.URL.Host](w, r)
	return w.Result(), nil
}

// Both kinds of request hold the rule, and hold it again on a redirect.
func TestNoRequestCarriesTheTokenInClearText(t *testing.T) {
	const off = "http://192.0.2.7"
	for _, base := range []string{off, "https://brain.example.com", "http://127.0.0.1:7730", "https://moved.example.com"} {
		for verb, ask := range map[string]func(*Client) error{
			"get":  func(c *Client) error { _, err := c.MemoryStatus(context.Background()); return err },
			"post": func(c *Client) error { return c.post(context.Background(), "/x", struct{}{}, &struct{}{}) },
		} {
			asked, leaked := 0, 0
			ok := func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer t" {
					t.Errorf("%s %s: no token", verb, base)
				}
				asked++
				_, _ = w.Write([]byte("{}"))
			}
			net := hosts{off: func(w http.ResponseWriter, _ *http.Request) { leaked++; _, _ = w.Write([]byte("{}")) },
				"https://brain.example.com": ok, "http://127.0.0.1:7730": ok,
				"https://moved.example.com": func(w http.ResponseWriter, r *http.Request) {
					http.Redirect(w, r, off+r.URL.Path, http.StatusTemporaryRedirect)
				}}
			hc := &http.Client{Transport: net}
			err := ask(&Client{BaseURL: base, Token: "t", HTTP: hc})
			if refused := base == off || base == "https://moved.example.com"; refused != errors.Is(err, ErrCleartextURL) || leaked != 0 || refused == (asked == 1) {
				t.Errorf("%s %s: %v, asked %d, leaked %d", verb, base, err, asked, leaked)
			}
			if hc.CheckRedirect != nil {
				t.Error("the caller's client was changed")
			}
		}
	}
}
