package searchleg

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"math"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/embedder"
	"github.com/DanielSilva33/ultron/internal/service/embed"
)

const (
	EnvURL   = "ULTRON_EMBED_URL"   // the full endpoint, http://127.0.0.1:PORT/v1/embeddings
	EnvModel = "ULTRON_EMBED_MODEL" // the id the server answers as (its --alias)
)

// FakeModel is the space of Fake; no real model can answer as it.
const FakeModel = "fake-hash-v1"

var ErrNotLoopback = errors.New("search leg: " + EnvURL + " must be http on 127.0.0.1, ::1 or localhost; chunk text never leaves this machine")

var modelRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

// CheckLoopback is stricter than the brain's rule: an eval runs on the
// host, where a bare service name could resolve anywhere.
func CheckLoopback(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.User != nil {
		return ErrNotLoopback
	}
	h := u.Hostname()
	if ip := net.ParseIP(h); h == "localhost" || ip != nil && ip.IsLoopback() {
		return nil
	}
	return ErrNotLoopback
}

// Remote is the brain's embedder client on a loopback endpoint, behind the
// disk cache of cacheDir.
func Remote(rawURL, model, cacheDir string) (*Embedder, *Cache, error) {
	if rawURL == "" || model == "" {
		return nil, nil, ErrNoEmbedder
	}
	if err := CheckLoopback(rawURL); err != nil {
		return nil, nil, err
	}
	if !modelRe.MatchString(model) || model == FakeModel {
		return nil, nil, fmt.Errorf("search leg: %s=%q is not a model id", EnvModel, model)
	}
	c, err := embedder.New(rawURL, model, domain.EmbedDim, 5*time.Minute)
	if err != nil {
		return nil, nil, err
	}
	cache, err := OpenCache(cacheDir, model, c)
	if err != nil {
		return nil, nil, err
	}
	return &Embedder{Model: model, E: cache}, cache, nil
}

// Fake embeds a text as a bag of hashed words: texts that share words are
// near, deterministically. It exercises the vector path; it measures no model.
type Fake struct{}

func (Fake) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		v := make([]float32, domain.EmbedDim)
		words := strings.FieldsFunc(strings.ToLower(t), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
		for _, w := range words {
			h := fnv.New32a()
			h.Write([]byte(w))
			s := h.Sum32()
			if s&1 == 0 {
				v[(s>>1)%domain.EmbedDim]++
			} else {
				v[(s>>1)%domain.EmbedDim]--
			}
		}
		var n float64
		for _, x := range v {
			n += float64(x) * float64(x)
		}
		if n == 0 {
			v[0], n = 1, 1
		}
		for j := range v {
			v[j] = float32(float64(v[j]) / math.Sqrt(n))
		}
		out[i] = v
	}
	return out, nil
}

// Cache holds one model's vectors on disk, keyed by the sha256 of the exact
// text embedded: a header variant is other texts, a changed chunk a new
// key, and nothing is embedded twice across the configs of a grid or
// across runs.
type Cache struct {
	inner embed.Embedder
	path  string
	model string
	mu    sync.Mutex
	m     map[string]string // text sha -> base64 little-endian float32
	// Hits and Misses count texts since OpenCache.
	Hits, Misses int
	dirty        bool
	saved        time.Time
}

type cacheFile struct {
	Model   string            `json:"model"`
	Vectors map[string]string `json:"vectors"`
}

// saveEvery bounds what a killed run loses of a long embedding pass.
const saveEvery = 30 * time.Second

// OpenCache reads dir/<model>.json, or starts empty.
func OpenCache(dir, model string, inner embed.Embedder) (*Cache, error) {
	c := &Cache{inner: inner, path: filepath.Join(dir, model+".json"), model: model, m: map[string]string{}, saved: time.Now()}
	b, err := os.ReadFile(c.path)
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	var f cacheFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("search leg: cache %s: %w", c.path, err)
	}
	if f.Model != model {
		return nil, fmt.Errorf("search leg: cache %s is for model %q", c.path, f.Model)
	}
	if f.Vectors != nil {
		c.m = f.Vectors
	}
	return c, nil
}

func textKey(text string) string {
	s := sha256.Sum256([]byte(text))
	return hex.EncodeToString(s[:])
}

// Embed answers from the file and sends only the misses on.
func (c *Cache) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([][]float32, len(texts))
	var miss []int
	var send []string
	for i, t := range texts {
		if s, ok := c.m[textKey(t)]; ok {
			if v, err := decode(s); err == nil && len(v) == domain.EmbedDim {
				out[i] = v
				c.Hits++
				continue
			}
		}
		miss = append(miss, i)
		send = append(send, t)
	}
	if len(miss) == 0 {
		return out, nil
	}
	vs, err := c.inner.Embed(ctx, send)
	if err != nil {
		return nil, err
	}
	if len(vs) != len(send) {
		return nil, fmt.Errorf("search leg: %d vectors for %d texts", len(vs), len(send))
	}
	c.Misses += len(miss)
	for j, i := range miss {
		out[i] = vs[j]
		c.m[textKey(texts[i])] = encode(vs[j])
	}
	c.dirty = true
	if time.Since(c.saved) >= saveEvery {
		return out, c.save()
	}
	return out, nil
}

// Save writes the file owner-only, atomically.
func (c *Cache) Save() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.save()
}

func (c *Cache) save() error {
	if !c.dirty {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(c.path), 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(cacheFile{Model: c.model, Vectors: c.m})
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(c.path), ".embed-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), c.path); err != nil {
		return err
	}
	c.dirty, c.saved = false, time.Now()
	return nil
}

func encode(v []float32) string {
	b := make([]byte, 4*len(v))
	for i, x := range v {
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(x))
	}
	return base64.StdEncoding.EncodeToString(b)
}

func decode(s string) ([]float32, error) {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(b) == 0 || len(b)%4 != 0 {
		return nil, errors.New("bad vector")
	}
	v := make([]float32, len(b)/4)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
	}
	return v, nil
}
