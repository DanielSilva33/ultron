// Package config resolves Ultron's paths and the brain's settings. Secrets
// live in files under Home() with 0600 permissions; nothing reads a .env.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// maxSearchLogDays keeps a query from being stored for good by a typo.
const maxSearchLogDays = 730

const DefaultListen = "127.0.0.1:7730"

// Home is ULTRON_HOME, else ~/.config/ultron. It fails closed: with no HOME
// there is no private place for tokens or the spool.
func Home() (string, error) {
	if h := os.Getenv("ULTRON_HOME"); h != "" {
		if !filepath.IsAbs(h) {
			return "", fmt.Errorf("ULTRON_HOME %q is not absolute", h)
		}
		return filepath.Clean(h), nil
	}
	d, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(d) {
		return "", fmt.Errorf("HOME %q is not absolute", d)
	}
	return filepath.Join(d, ".config", "ultron"), nil
}

func TokenPath(home string, c domain.Class) string {
	return filepath.Join(home, "tokens", string(c))
}
func TokenHashesPath(home string) string { return filepath.Join(home, "token-hashes.json") }
func PGPasswordPath(home string) string  { return filepath.Join(home, "pg_password") }

// AppPasswordPath and ROPasswordPath hold the ultron_app and ultron_ro role
// passwords; `ultron migrate` sets them on the server.
func AppPasswordPath(home string) string { return filepath.Join(home, "pg_app_password") }
func ROPasswordPath(home string) string  { return filepath.Join(home, "pg_ro_password") }
func SpoolDir(home string) string        { return filepath.Join(home, "spool") }

// HookLostPath is there once the hook could not write an event; its mtime is
// the first time.
func HookLostPath(home string) string { return filepath.Join(home, "hook-lost") }

// SpoolRefusedPath names the day files that wait because the brain refused a
// batch of them; the agent writes it.
func SpoolRefusedPath(home string) string {
	return filepath.Join(home, "state", "spool-refused.json")
}

// MemoryDir holds the memory journal (journal/) and export (export/). It is
// ULTRON_MEMORY_DIR, else <home>/memory; the brain and doctor resolve it alike.
func MemoryDir(getenv func(string) string, home string) string {
	return or(getenv("ULTRON_MEMORY_DIR"), filepath.Join(home, "memory"))
}

// WriteSecret writes data with mode 0600 (dir 0700) via a rename, so a reader
// never sees a partial file. The temp file is created exclusively (O_EXCL,
// random name), so a planted symlink is never followed.
func WriteSecret(path string, data []byte) (err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(f.Name())
		}
	}()
	if err = f.Chmod(0o600); err == nil {
		_, err = f.Write(data)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// ReadSecret reads a 0600 regular file owned by this user (see readSecret).
func ReadSecret(path string) (string, error) {
	b, err := readSecret(path)
	return strings.TrimSpace(string(b)), err
}

// ReadTokenHashes reads {"edge": "<sha256 hex>", ...} with the checks of
// ReadSecret: the file decides which bearer tokens the brain accepts.
func ReadTokenHashes(path string) (map[domain.Class]string, error) {
	b, err := readSecret(path)
	if err != nil {
		return nil, err
	}
	var m map[domain.Class]string
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return m, nil
}

func WriteTokenHashes(path string, m map[domain.Class]string) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return WriteSecret(path, append(b, '\n'))
}

// Exists reports whether path exists.
func Exists(path string) bool {
	_, err := os.Stat(path)
	return !errors.Is(err, fs.ErrNotExist)
}

// Brain is the configuration of `ultron serve`.
type Brain struct {
	Listen               string
	DatabaseURL          string
	DatabasePasswordFile string
	TokenHashesFile      string
	AppPasswordFile      string
	ROPasswordFile       string
	UIDir                string
	ConfigFile           string // providers and routing; absent means none
	IndexFile            string // the allowlist's roots, written by `ultron index`; absent means no roots
	MemoryDir            string // journal/ and export/ of the memory store
	AllowedHosts         []string
	AllowedOrigins       []string
	LogLevel             slog.Level
	ReapAfter            time.Duration // a running run quiet this long is killed
	ReapOpenToolAfter    time.Duration // an open tool call shields a quiet run this long
	ItemLease            time.Duration // a claim with no sign of life ends after this; 0 never
	ItemHold7d           float64       // weekly use from which an ended claim costs no attempt; 0 never
	CtxNoticeTokens      int64         // a main-session call above this raises a notice; 0 is off
	SearchLogDays        int           // how long a search is logged; 0 logs none
	TurnRetention        time.Duration // session turns older than this are deleted; 0 keeps them
	Harvest              bool          // take memories read out of typed words
	EmbedURL             string        // the embedder's /v1/embeddings; "" is no vector leg
	EmbedModel           string        // the model id the embedder must answer with
	EmbedNet             string        // the embed network's CIDR: a service-name URL may resolve only into it
}

// LoadBrain reads ULTRON_* variables. The published port (ULTRON_PUBLIC_PORT,
// else the listen port) defines the Host and Origin allowlists.
func LoadBrain(getenv func(string) string) (Brain, error) {
	home, err := Home()
	if err != nil {
		return Brain{}, err
	}
	b := Brain{
		Listen:               or(getenv("ULTRON_LISTEN"), DefaultListen),
		DatabaseURL:          getenv("ULTRON_DATABASE_URL"),
		DatabasePasswordFile: or(getenv("ULTRON_DATABASE_PASSWORD_FILE"), PGPasswordPath(home)),
		TokenHashesFile:      or(getenv("ULTRON_TOKEN_HASHES_FILE"), TokenHashesPath(home)),
		AppPasswordFile:      or(getenv("ULTRON_APP_PASSWORD_FILE"), AppPasswordPath(home)),
		ROPasswordFile:       or(getenv("ULTRON_RO_PASSWORD_FILE"), ROPasswordPath(home)),
		UIDir:                getenv("ULTRON_UI_DIR"),
		ConfigFile:           RoutingFile(getenv, home),
		MemoryDir:            MemoryDir(getenv, home),
	}
	if !filepath.IsAbs(b.MemoryDir) {
		return b, fmt.Errorf("ULTRON_MEMORY_DIR %q is not absolute", b.MemoryDir)
	}
	b.IndexFile = or(getenv("ULTRON_INDEX_FILE"), IndexRootsPath(home))
	b.EmbedURL, b.EmbedModel = getenv("ULTRON_EMBED_URL"), getenv("ULTRON_EMBED_MODEL")
	if (b.EmbedURL == "") != (b.EmbedModel == "") {
		return b, errors.New("ULTRON_EMBED_URL and ULTRON_EMBED_MODEL go together")
	}
	b.EmbedNet = getenv("ULTRON_EMBED_NET")
	if b.DatabaseURL == "" {
		return b, errors.New("ULTRON_DATABASE_URL is required")
	}
	_, port, err := net.SplitHostPort(b.Listen)
	if err != nil {
		return b, fmt.Errorf("ULTRON_LISTEN: %w", err)
	}
	port = or(getenv("ULTRON_PUBLIC_PORT"), port)
	for _, h := range []string{"127.0.0.1", "localhost", "[::1]"} {
		b.AllowedHosts = append(b.AllowedHosts, h+":"+port)
	}
	for _, h := range strings.Split(getenv("ULTRON_EXTRA_HOSTS"), ",") {
		if h = strings.TrimSpace(h); h != "" {
			b.AllowedHosts = append(b.AllowedHosts, h)
		}
	}
	for _, h := range b.AllowedHosts {
		b.AllowedOrigins = append(b.AllowedOrigins, "http://"+h)
	}
	if err := b.LogLevel.UnmarshalText([]byte(or(getenv("ULTRON_LOG_LEVEL"), "info"))); err != nil {
		return b, fmt.Errorf("ULTRON_LOG_LEVEL: %w", err)
	}
	b.ReapAfter = domain.DefaultReapAfter
	if v := getenv("ULTRON_REAP_AFTER"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < time.Minute {
			return b, fmt.Errorf("ULTRON_REAP_AFTER: want a duration of at least 1m, got %q", v)
		}
		b.ReapAfter = d
	}
	b.ReapOpenToolAfter = max(domain.DefaultReapOpenToolAfter, b.ReapAfter)
	if v := getenv("ULTRON_REAP_OPEN_TOOL_AFTER"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < b.ReapAfter {
			return b, fmt.Errorf("ULTRON_REAP_OPEN_TOOL_AFTER: want a duration of at least ULTRON_REAP_AFTER (%s), got %q", b.ReapAfter, v)
		}
		b.ReapOpenToolAfter = d
	}
	b.ItemLease = domain.DefaultItemLease
	if v := getenv("ULTRON_ITEM_LEASE"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d != 0 && (d < domain.MinItemLease || d > domain.MaxItemLease) {
			return b, fmt.Errorf("ULTRON_ITEM_LEASE: want 0 (off) or a duration from 1m to 168h, got %q", v)
		}
		b.ItemLease = d
	}
	b.ItemHold7d = domain.DefaultLeaseHold7d
	if v := getenv("ULTRON_ITEM_HOLD_7D"); v != "" {
		p, err := strconv.ParseFloat(v, 64)
		if err != nil || !(p >= 0 && p <= 100) { // the negated form also refuses NaN
			return b, fmt.Errorf("ULTRON_ITEM_HOLD_7D: want a percentage from 0 (off) to 100, got %q", v)
		}
		b.ItemHold7d = p
	}
	if v := getenv("ULTRON_TURN_RETENTION_DAYS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > 3650 {
			return b, fmt.Errorf("ULTRON_TURN_RETENTION_DAYS: want 0 (keep) or a number of days up to 3650, got %q", v)
		}
		b.TurnRetention = time.Duration(n) * 24 * time.Hour
	}
	b.CtxNoticeTokens = domain.DefaultCtxNoticeTokens
	if v := getenv("ULTRON_CTX_NOTICE_TOKENS"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n != 0 && (n < 1000 || n > domain.MaxCtxNoticeTokens) {
			return b, fmt.Errorf("ULTRON_CTX_NOTICE_TOKENS: want 0 (off) or a token count from 1000 to %d, got %q", domain.MaxCtxNoticeTokens, v)
		}
		b.CtxNoticeTokens = n
	}
	b.SearchLogDays = domain.SearchLogDays
	if v := getenv("ULTRON_SEARCH_LOG_DAYS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > maxSearchLogDays {
			return b, fmt.Errorf("ULTRON_SEARCH_LOG_DAYS: want 0 (off) or a number of days up to %d, got %q", maxSearchLogDays, v)
		}
		b.SearchLogDays = n
	}
	switch v := getenv("ULTRON_HARVEST"); v {
	case "", "off":
	case "on":
		b.Harvest = true
	default:
		return b, fmt.Errorf("ULTRON_HARVEST: want on or off, got %q", v)
	}
	return b, nil
}

func or(v, def string) string {
	if v == "" {
		return def
	}
	return v
}
