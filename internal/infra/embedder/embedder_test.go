package embedder

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"
)

// named returns a client for http://embedder:<port of srv>, with names
// resolved by table (IP literals pass through).
func named(t *testing.T, srv *httptest.Server, pfx netip.Prefix, table map[string]string) *Client {
	t.Helper()
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	return newClient("http://embedder:"+port+"/v1/embeddings", "m-a", 3, 300*time.Millisecond, pfx,
		func(_ context.Context, host string) ([]netip.Addr, error) {
			if a, err := netip.ParseAddr(host); err == nil {
				return []netip.Addr{a}, nil
			}
			if ip, ok := table[host]; ok {
				return []netip.Addr{netip.MustParseAddr(ip)}, nil
			}
			return nil, errors.New("no such host")
		})
}

func okServer(t *testing.T, hits *atomic.Int32) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"model": "m-a", "data": []map[string]any{{"index": 0, "embedding": []float32{1, 0, 0}}}})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// First in the file: http.ProxyFromEnvironment reads the environment once
// per process, so a regression to it only shows if this test calls it first.
func TestEmbedNeverUsesAProxy(t *testing.T) {
	var proxied, hits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		proxied.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxy.Close()
	for _, k := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "ALL_PROXY"} {
		t.Setenv(k, proxy.URL)
	}
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	c := named(t, okServer(t, &hits), netip.Prefix{}, map[string]string{"embedder": "127.0.0.1"})
	if _, err := c.Embed(context.Background(), []string{"chunk text"}); err != nil || proxied.Load() != 0 || hits.Load() != 1 {
		t.Errorf("err %v, proxy got %d requests, embedder %d: want the embedder only", err, proxied.Load(), hits.Load())
	}
}

func TestEmbedRefusesAnAddressOutsideTheEmbedNetwork(t *testing.T) {
	var hits atomic.Int32
	srv := okServer(t, &hits)
	embedNet := netip.MustParsePrefix("10.221.0.0/28")
	// Docker DNS forwarded the miss upstream: a public address came back.
	c := named(t, srv, embedNet, map[string]string{"embedder": "203.0.113.7"})
	start := time.Now()
	if _, err := c.Embed(context.Background(), []string{"chunk text"}); !errors.Is(err, ErrNotInternal) || time.Since(start) > 200*time.Millisecond {
		t.Errorf("a public address: %v after %v, want ErrNotInternal before any connect", err, time.Since(start))
	}
	if _, err := named(t, srv, embedNet, map[string]string{"embedder": "10.221.0.99"}).Embed(context.Background(), []string{"x"}); !errors.Is(err, ErrNotInternal) {
		t.Errorf("a private address outside the embed network: %v, want ErrNotInternal", err)
	}
	if _, err := named(t, srv, embedNet, map[string]string{"embedder": "127.0.0.1"}).Embed(context.Background(), []string{"x"}); err != nil || hits.Load() != 1 {
		t.Errorf("the anchor (loopback): %v, %d hits", err, hits.Load())
	}
	c = named(t, srv, embedNet, nil)
	for a, want := range map[string]bool{"10.221.0.5": true, "10.221.0.16": false, "::ffff:10.221.0.5": true, "192.168.1.2": false, "::1": true} {
		if got := c.allowed(netip.MustParseAddr(a)); got != want {
			t.Errorf("allowed(%s) = %v, want %v", a, got, want)
		}
	}
}

func TestNewOnNetNeedsAPrivateSubnetForAServiceName(t *testing.T) {
	for _, subnet := range []string{"", "0.0.0.0/0", "8.8.8.0/24", "10.0.0.0/7", "172.16.0.0/11", "nonsense"} {
		if _, err := NewOnNet("http://embedder:8080/v1/embeddings", "m", 3, time.Second, subnet); !errors.Is(err, ErrNoNet) {
			t.Errorf("subnet %q: %v, want ErrNoNet", subnet, err)
		}
	}
	for _, subnet := range []string{"10.221.0.0/28", "172.16.0.0/12", "fd00:1::/64"} {
		if _, err := NewOnNet("http://embedder:8080/v1/embeddings", "m", 3, time.Second, subnet); err != nil {
			t.Errorf("subnet %q: %v", subnet, err)
		}
	}
	if _, err := New("http://127.0.0.1:8080/v1/embeddings", "m", 3, time.Second); err != nil {
		t.Errorf("a loopback URL needs no subnet: %v", err)
	}
}

func TestCheckURLTakesOnlyInternalHosts(t *testing.T) {
	for _, ok := range []string{"http://127.0.0.1:8080/v1/embeddings", "http://[::1]:8080/v1/embeddings", "http://localhost:1/x", "http://embedder:8080/v1/embeddings"} {
		if err := CheckURL(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"https://embedder:8080/x", "http://example.com/v1/embeddings", "http://10.0.0.5:8080/x", "http://192.168.1.2/x",
		"http://user:pw@embedder:8080/x", "http://embedder.internal/x", "http:///x", "ftp://localhost/x", "http://[2001:db8::1]/x", "embedder:8080"} {
		if err := CheckURL(bad); !errors.Is(err, ErrNotInternal) {
			t.Errorf("%s: %v, want ErrNotInternal", bad, err)
		}
	}
}

// server answers every input with vec, as model; too is the largest input
// (in bytes) it takes.
func server(t *testing.T, model string, vec []float32, too int, calls *[]int) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]json.RawMessage
		var in []string
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || json.Unmarshal(req["input"], &in) != nil {
			t.Errorf("request: %v", err)
		}
		if _, named := req["model"]; named {
			t.Error("the request names a model: the server would echo it back")
		}
		if calls != nil {
			*calls = append(*calls, len(in))
		}
		type item struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		}
		var data []item
		for i, s := range in {
			if too > 0 && len(s) > too {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			data = append(data, item{i, vec})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"model": model, "data": data})
	}))
	t.Cleanup(srv.Close)
	c, err := New(srv.URL+"/v1/embeddings", "m-a", 3, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestEmbedBatchesNormalizesAndClips(t *testing.T) {
	var calls []int
	c := server(t, "m-a", []float32{3, 0, 4}, 40, &calls)
	c.Batch = 2
	vs, err := c.Embed(context.Background(), []string{"a", "b", "c"})
	if err != nil || len(vs) != 3 || vs[2][0] != 0.6 || vs[2][2] != 0.8 {
		t.Fatalf("vectors %v, %v: want 3 unit vectors", vs, err)
	}
	if len(calls) != 2 || calls[0] != 2 || calls[1] != 1 {
		t.Errorf("batches %v, want [2 1]", calls)
	}
	long := "0123456789012345678901234567890123456789012345678901234567890123456789"
	if vs, err = c.Embed(context.Background(), []string{"a", long}); err != nil || len(vs) != 2 {
		t.Fatalf("an input over the server's context: %v, %v: want it clipped and embedded", vs, err)
	}
}

func TestEmbedRefusesAnotherModelOrDimension(t *testing.T) {
	ctx := context.Background()
	if _, err := server(t, "m-b", []float32{1, 0, 0}, 0, nil).Embed(ctx, []string{"a"}); !errors.Is(err, ErrResponse) {
		t.Errorf("model m-b answered for m-a: %v, want ErrResponse", err)
	}
	if _, err := server(t, "m-a", []float32{1, 0}, 0, nil).Embed(ctx, []string{"a"}); !errors.Is(err, ErrResponse) {
		t.Errorf("a 2-wide vector for dim 3: %v, want ErrResponse", err)
	}
	if _, err := server(t, "m-a", []float32{0, 0, 0}, 0, nil).Embed(ctx, []string{"a"}); !errors.Is(err, ErrResponse) {
		t.Errorf("a zero vector: %v, want ErrResponse", err)
	}
	if vs, err := server(t, "m-a", []float32{1, 0, 0}, 0, nil).Embed(ctx, []string{"a"}); err != nil || len(vs) != 1 {
		t.Errorf("the anchor (right model and dimension): %v, %v", vs, err)
	}
}

func TestEmbedNeverFollowsARedirectAndTimesOut(t *testing.T) {
	hit := false
	far := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit = true }))
	defer far.Close()
	near := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, far.URL, http.StatusTemporaryRedirect)
	}))
	defer near.Close()
	c, _ := New(near.URL, "m-a", 3, time.Second)
	if _, err := c.Embed(context.Background(), []string{"a"}); err == nil || hit {
		t.Errorf("redirect: err %v, followed %v: want an error and no second request", err, hit)
	}
	stall := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-stall }))
	defer slow.Close()
	defer close(stall)
	c, _ = New(slow.URL, "m-a", 3, 50*time.Millisecond)
	start := time.Now()
	if _, err := c.Embed(context.Background(), []string{"a"}); err == nil || time.Since(start) > 2*time.Second {
		t.Errorf("a server that never answers: err %v after %v", err, time.Since(start))
	}
}
