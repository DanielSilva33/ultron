package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

// doctor --canary runs the real hook binary, so it is tested as a process.
func TestDoctorCanaryBlocksAll(t *testing.T) {
	bin := buildUltron(t)
	cmd := exec.Command(bin, "doctor", "--canary")
	cmd.Env = baseEnv("HOME=" + t.TempDir())
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "canary: 12/12 blocked") {
		t.Fatalf("err=%v\n%s", err, out)
	}
}

// The canary greps only the temp spool it made: a leak planted in the
// caller's ULTRON_HOME spool is never read.
func TestDoctorCanaryReadsOnlyItsOwnSpool(t *testing.T) {
	bin := buildUltron(t)
	home := t.TempDir()
	var planted []string
	for _, k := range scanner.Canaries() {
		planted = append(planted, `{"event":"x","detail":"`+k.Needle+`"}`)
	}
	if err := os.MkdirAll(config.SpoolDir(home), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(config.SpoolDir(home), "planted.jsonl"), []byte(strings.Join(planted, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "doctor", "--canary")
	cmd.Env = baseEnv("HOME="+home, "ULTRON_HOME="+home)
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "canary: 12/12 blocked") {
		t.Fatalf("err=%v\n%s", err, out)
	}
}

// Each carrier's control must land in its own field: a carrier that stores
// nothing must fail even when another line holds the control twice.
func TestCanaryControlPerCarrier(t *testing.T) {
	carriers := edge.Carriers()
	const canaries = 2
	spool := func(drop int) []byte {
		var b []byte
		for i, c := range carriers {
			m := map[string]string{c.Field: edge.CanaryControl}
			switch i {
			case drop:
				m = map[string]string{}
			case (drop + 1) % len(carriers):
				m["other"] = edge.CanaryControl
			}
			line, _ := json.Marshal(m)
			b = append(append(b, line...), '\n')
			for range canaries {
				b = append(b, "{}\n"...)
			}
		}
		return b
	}
	if err := checkCanaryControls(spool(-1), carriers, canaries); err != nil {
		t.Fatalf("intact spool: %v", err)
	}
	for i, c := range carriers {
		if err := checkCanaryControls(spool(i), carriers, canaries); err == nil {
			t.Errorf("%s: dropped field passed", c.Name)
		}
	}
}

func TestDoctorLimits(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ULTRON_HOME", home)
	file := filepath.Join(home, "statusline.json")
	if err := os.WriteFile(file, []byte(`{"rate_limits":{"seven_day":{"used_percentage":5}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	base := `{"version":1,"roots":["/Users/alice/code"],"host":{"name":"mac-1","kind":"mac"},"default_tier":"telemetry","limits":{"sources":[%s]}}`
	good := fmt.Sprintf(`{"path":%q,"shape":"claude-statusline","meter":"anthropic-plan"},{"path":%q,"shape":"pixel","meter":"openai-plan"}`,
		file, filepath.Join(home, "absent.json"))
	for _, c := range []struct {
		name, sources string
		ok            bool
		want          []string
	}{
		{"good", good, true, []string{"anthropic-plan claude-statusline", "ok, 1 windows", "missing (warning)"}},
		{"none", ``, true, []string{"no sources"}},
		{"bad", good + `,{"path":"rel.json","shape":"pixel","meter":"anthropic-plan"},{"path":"/a","shape":"x","meter":"anthropic-plan"},{"path":"/a","shape":"pixel","meter":"none"}`,
			false, []string{"sources[2].path", "sources[3].shape", "sources[4].meter"}},
	} {
		if err := os.WriteFile(config.ConfigPath(home), []byte(fmt.Sprintf(base, c.sources)), 0o600); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		err := checkLimits(&out)
		if (err == nil) != c.ok {
			t.Errorf("%s: err %v", c.name, err)
		}
		text := out.String()
		if err != nil {
			text += err.Error()
		}
		for _, w := range c.want {
			if !strings.Contains(text, w) {
				t.Errorf("%s: output lacks %q:\n%s", c.name, w, text)
			}
		}
	}
}

func TestBenchVerdict(t *testing.T) {
	all := func(d time.Duration) []time.Duration { return slices.Repeat([]time.Duration{d}, 100) }
	ms := time.Millisecond
	for _, c := range []struct {
		name              string
		wall, gov, inproc []time.Duration
		warns             int
		fail              string
	}{
		{"calm", all(9 * ms), all(10 * ms), all(ms), 0, ""},
		{"busy machine", all(40 * ms), all(48 * ms), all(ms), 2, ""},
		{"slow hook", all(14 * ms), all(14 * ms), all(4 * ms), 0, "in-process p95 4ms > budget 3ms"},
		{"slow hook on a busy machine", all(40 * ms), all(14 * ms), all(4 * ms), 1, "in-process p95 4ms > budget 3ms"},
		{"no hook time", all(9 * ms), all(9 * ms), nil, 0, "0 of 100 runs"},
	} {
		warn, err := benchVerdict(c.wall, c.gov, c.inproc)
		if len(warn) != c.warns || (err == nil) != (c.fail == "") || err != nil && !strings.Contains(err.Error(), c.fail) {
			t.Errorf("%s: warn %q, err %v", c.name, warn, err)
		}
	}
}

// The container's health check of a brain published on another port.
func TestHealthzAsksForThePublicPort(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "127.0.0.1:7830" {
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer srv.Close()
	t.Setenv("ULTRON_LISTEN", strings.TrimPrefix(srv.URL, "http://"))
	t.Setenv("ULTRON_PUBLIC_PORT", "7830")
	if err := doctor([]string{"--healthz"}); err != nil {
		t.Error(err)
	}
	t.Setenv("ULTRON_PUBLIC_PORT", "")
	if err := doctor([]string{"--healthz"}); err == nil || !strings.Contains(err.Error(), "403") {
		t.Errorf("without the published port: %v", err)
	}
}
