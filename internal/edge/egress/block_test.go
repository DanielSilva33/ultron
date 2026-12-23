package egress

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestBlocked(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for name, c := range map[string]struct {
		status int
		header string // name: value
		want   time.Duration
	}{
		"the site's own 403":          {403, "", 0},
		"its own 503":                 {503, "", 0},
		"its own 500 with a wait":     {500, "Retry-After: 30", 0},
		"a page":                      {200, "X-Vercel-Id: gru1", 0},
		"a page that names a wait":    {200, "Retry-After: 30", 0},
		"429":                         {429, "", BlockLeast},
		"Vercel's checkpoint":         {403, "X-Vercel-Mitigated: challenge", BlockLeast},
		"its mark on another status":  {200, "X-Vercel-Mitigated: deny", BlockLeast},
		"Cloudflare's":                {403, "Cf-Mitigated: challenge", BlockLeast},
		"403 with a wait":             {403, "Retry-After: 30", BlockLeast},
		"503 with a long one":         {503, "Retry-After: 7200", 2 * time.Hour},
		"429 with a date":             {429, "Retry-After: Fri, 02 Jan 2026 04:04:05 GMT", time.Hour},
		"429 with a date that is off": {429, "Retry-After: Fri, 02 Jan 2015 04:04:05 GMT", BlockLeast},
		"429 with no sense":           {429, "Retry-After: soon", BlockLeast},
		"for ever":                    {429, "Retry-After: 2000000000", 24 * time.Hour},
	} {
		h := http.Header{}
		if k, v, ok := strings.Cut(c.header, ": "); ok {
			h.Set(k, v)
		}
		got := Blocked(c.status, h, now)
		if c.want == 0 && !got.IsZero() || c.want != 0 && !got.Equal(now.Add(c.want)) {
			t.Errorf("%s: until %v, want %v after %v", name, got, c.want, now)
		}
	}
}

// TestRelayDoesNotFeedABlock: the client sees the host's own answer once, and
// nothing goes out after it.
func TestRelayDoesNotFeedABlock(t *testing.T) {
	t.Parallel()
	var asked atomic.Int64
	at, p, lines := relayed(t, func(w http.ResponseWriter, _ *http.Request) {
		if asked.Add(1); asked.Load() == 2 {
			w.Header().Set("X-Vercel-Mitigated", "challenge")
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, "Security Checkpoint")
		}
	}, nil)
	began := time.Now()
	for i, want := range []int{200, 403, 429, 429} {
		resp, body, err := relayAsk(t, "GET", at+"/", nil)
		if err != nil || resp.StatusCode != want || (i == 1) != (body == "Security Checkpoint") || i > 1 && resp.Header.Get("Retry-After") == "" {
			t.Errorf("request %d: %v %q %v, want %d", i+1, resp, body, err, want)
		}
	}
	if asked.Load() != 2 || !p.Blocked() || p.Cut() {
		t.Errorf("the host got %d requests, blocked %v, cut %v", asked.Load(), p.Blocked(), p.Cut())
	}
	if ls := lines(); len(ls) != 4 || ls[0].Why != "" || ls[1].Status != 403 || ls[1].Until.Before(began.Add(59*time.Minute)) || ls[2].Why != whyBlocked || ls[2].Verdict != "refuse" {
		t.Errorf("%+v", ls)
	}
	at, p, _ = relayed(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTooManyRequests) }, nil)
	if _, _, err := relayAsk(t, "GET", at+"/", nil); err != nil || !p.Blocked() || p.Answered() {
		t.Errorf("only a block: %v, blocked %v, answered %v", err, p.Blocked(), p.Answered())
	}
}

func TestReadWord(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "egress.jsonl")
	if w, err := ReadWord(path, "example.com", time.Time{}); err != nil || w != (Word{}) {
		t.Errorf("no journal: %+v %v", w, err)
	}
	line := func(at, host, rest string) string {
		return fmt.Sprintf(`{"ts":"2026-01-02T%s:00Z","host":%q,"verdict":"allow"%s}`+"\n", at, host, rest)
	}
	until := `,"until":"2026-01-02T05:00:00Z"`
	flood := fmt.Sprintf(`,"why":%q`, whyFlooded)
	from, end := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC), time.Date(2026, 1, 2, 5, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		text string
		want Word
	}{
		"nothing":                {line("03:01", "example.com", ""), Word{}},
		"an older check's":       {line("02:59", "example.com", until) + line("02:59", "example.com", flood), Word{}},
		"another host's":         {line("03:01", "example.org", until), Word{}},
		"a block":                {line("03:01", "example.com", until) + line("03:02", "example.com", ""), Word{Until: end}},
		"too much":               {line("03:01", "example.com", flood), Word{Flooded: true}},
		"after a megabyte":       {strings.Repeat(line("02:00", "example.org", ""), 20_000) + line("03:01", "example.com", until), Word{Until: end}},
		"a line that is no JSON": {"{\n" + line("03:01", "example.com", until), Word{Until: end}},
	} {
		if err := os.WriteFile(path, []byte(c.text), 0o600); err != nil {
			t.Fatal(err)
		}
		if w, err := ReadWord(path, "example.com", from); err != nil || w != c.want {
			t.Errorf("%s: %+v %v, want %+v", name, w, err, c.want)
		}
	}
}
