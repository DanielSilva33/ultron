package httpapi

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/service/stream"
)

// streamServer is a real server with short timeouts, so a stream that does
// not lift them dies within the test.
func streamServer(t *testing.T, hub *stream.Hub, o StreamOptions, timeout time.Duration) (*httptest.Server, map[domain.Class]string) {
	t.Helper()
	h, tokens := readRouter(t, &fakeReader{}, hub, o)
	srv := httptest.NewUnstartedServer(h)
	srv.Config.ReadTimeout = timeout
	srv.Config.WriteTimeout = timeout
	srv.Start()
	t.Cleanup(srv.Close)
	return srv, tokens
}

// openStream returns the stream's lines; the channel closes when it ends.
func openStream(t *testing.T, srv *httptest.Server, token string) <-chan string {
	t.Helper()
	r, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/stream", nil)
	r.Host = host
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set(ClientHeader, "test")
	r.Header.Set("Accept", "text/event-stream")
	res, err := srv.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("stream: %d %s", res.StatusCode, res.Header.Get("Content-Type"))
	}
	lines := make(chan string, 1024)
	go func() {
		defer close(lines)
		br := bufio.NewReader(res.Body)
		for {
			l, err := br.ReadString('\n')
			if err != nil {
				return
			}
			lines <- strings.TrimRight(l, "\n")
		}
	}()
	return lines
}

// alive drains lines for d and reports whether the stream stayed open.
func alive(lines <-chan string, d time.Duration) bool {
	end := time.After(d)
	for {
		select {
		case _, ok := <-lines:
			if !ok {
				return false
			}
		case <-end:
			return true
		}
	}
}

// The server's read and write timeouts are 300 ms; the stream must outlive
// them by far and still deliver.
func TestStreamOutlivesServerTimeouts(t *testing.T) {
	hub := stream.NewHub(4, 8)
	srv, tokens := streamServer(t, hub, StreamOptions{Heartbeat: 100 * time.Millisecond}, 300*time.Millisecond)
	lines := openStream(t, srv, tokens[domain.ClassAgent])
	if !alive(lines, 2*time.Second) {
		t.Fatal("stream cut before 2 s")
	}
	hub.Publish([]byte(`{"type":"run.progress"}`))
	timeout := time.After(time.Second)
	for {
		select {
		case l, ok := <-lines:
			if !ok {
				t.Fatal("stream ended")
			}
			if strings.HasPrefix(l, "data: ") {
				if l != `data: {"type":"run.progress"}` {
					t.Errorf("frame: %q", l)
				}
				return
			}
		case <-timeout:
			t.Fatal("no event within 1 s after 2 s of streaming")
		}
	}
}

// A client that goes away must free its subscriber slot, or the cap fills
// with dead connections.
func TestStreamDisconnectUnsubscribes(t *testing.T) {
	hub := stream.NewHub(4, 8)
	srv, tokens := streamServer(t, hub, StreamOptions{Heartbeat: 50 * time.Millisecond}, time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/v1/stream", nil)
	r.Host = host
	r.Header.Set("Authorization", "Bearer "+tokens[domain.ClassAgent])
	r.Header.Set(ClientHeader, "test")
	res, err := srv.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if _, err := bufio.NewReader(res.Body).ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	if hub.Len() != 1 {
		t.Fatalf("subscribers while connected: %d", hub.Len())
	}
	cancel()
	for end := time.Now().Add(2 * time.Second); hub.Len() != 0; {
		if time.Now().After(end) {
			t.Fatalf("subscriber still registered 2 s after the client left: %d", hub.Len())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestStreamAuthAndLimit(t *testing.T) {
	hub := stream.NewHub(1, 8)
	srv, tokens := streamServer(t, hub, StreamOptions{}, time.Second)
	for _, c := range []struct {
		token string
		want  int
	}{{"", 401}, {tokens[domain.ClassEdge], 403}} {
		r, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/stream", nil)
		r.Host = host
		r.Header.Set(ClientHeader, "test")
		if c.token != "" {
			r.Header.Set("Authorization", "Bearer "+c.token)
		}
		res, err := srv.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != c.want {
			t.Errorf("token %q: %d", c.token[:min(8, len(c.token))], res.StatusCode)
		}
	}
	openStream(t, srv, tokens[domain.ClassAgent])
	r, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/stream", nil)
	r.Host = host
	r.Header.Set(ClientHeader, "test")
	r.Header.Set("Authorization", "Bearer "+tokens[domain.ClassOperator])
	res, err := srv.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusServiceUnavailable || res.Header.Get("Retry-After") == "" {
		t.Errorf("over the subscriber cap: %d", res.StatusCode)
	}
}

// A client that never reads fills its socket and its hub buffer; it is
// dropped, and publishing never waits on it.
func TestStreamDropsStuckClient(t *testing.T) {
	hub := stream.NewHub(4, 8)
	srv, tokens := streamServer(t, hub, StreamOptions{WriteTimeout: 200 * time.Millisecond}, time.Second)
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetReadBuffer(4096)
	}
	fmt.Fprintf(conn, "GET /v1/stream HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\n%s: test\r\n\r\n",
		host, tokens[domain.ClassAgent], ClientHeader)
	deadline := time.Now().Add(2 * time.Second)
	for hub.Len() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if hub.Len() != 1 {
		t.Fatal("stuck client never subscribed")
	}
	payload := []byte(`{"type":"run.progress","pad":"` + strings.Repeat("x", 64<<10) + `"}`)
	var slowest time.Duration
	for range 2000 {
		start := time.Now()
		hub.Publish(payload)
		slowest = max(slowest, time.Since(start))
		if hub.Len() == 0 {
			break
		}
	}
	if hub.Len() != 0 {
		t.Fatal("stuck client still subscribed after 2000 frames of 64 KiB")
	}
	if slowest > 50*time.Millisecond {
		t.Errorf("publish blocked for %v", slowest)
	}
}
