package main

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// composeBlock returns the lines under "  name:" of a top-level section.
func composeBlock(t *testing.T, text, section, name string) string {
	t.Helper()
	var out []string
	in, at := false, false
	for _, l := range strings.Split(text, "\n") {
		switch {
		case !strings.HasPrefix(l, " ") && l != "" && !strings.HasPrefix(l, "#"):
			in, at = l == section+":", false
		case in && strings.HasPrefix(l, "  ") && !strings.HasPrefix(l, "   ") && !strings.HasPrefix(l, "  #"):
			at = strings.HasPrefix(l, "  "+name+":")
			if at {
				out = append(out, l)
			}
		case in && at:
			out = append(out, l)
		}
	}
	if len(out) == 0 {
		t.Fatalf("compose.yaml: no %s in %s", name, section)
	}
	return strings.Join(out, "\n")
}

// The lease compose sets is one the brain takes, and it outlasts a gate that
// waits for its slot and runs: such a claim has no live run.
func TestComposeItemLease(t *testing.T) {
	raw, err := os.ReadFile("../../deploy/compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^      ULTRON_ITEM_LEASE: \$\{ULTRON_ITEM_LEASE:-(\w+)\}$`).FindStringSubmatch(composeBlock(t, string(raw), "services", "brain"))
	if m == nil {
		t.Fatal("the brain service sets no ULTRON_ITEM_LEASE a shell can override")
	}
	cfg, err := config.LoadBrain(func(k string) string {
		return map[string]string{"ULTRON_DATABASE_URL": "postgres://ultron@ultron-pg/ultron", "ULTRON_ITEM_LEASE": m[1]}[k]
	})
	if want := config.DefaultGateLockWait + config.DefaultGateTimeout; err != nil || cfg.ItemLease <= want {
		t.Errorf("compose sets a lease of %s, %v; want more than %s", m[1], err, want)
	}
}

// The embedder reads chunk text: it must have no route out. Its one
// network is internal, only the brain shares it, and it publishes nothing.
func TestComposeEmbedderHasNoRouteOut(t *testing.T) {
	raw, err := os.ReadFile("../../deploy/compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	emb, brain := composeBlock(t, text, "services", "embedder"), composeBlock(t, text, "services", "brain")
	for _, banned := range []string{"ports:", "expose:", "network_mode:", "extra_hosts:", "privileged:"} {
		if strings.Contains(emb, banned) {
			t.Errorf("the embedder service has %q", banned)
		}
	}
	if !strings.Contains(emb, "\n    networks: [embed]\n") {
		t.Error("the embedder must be on the embed network only")
	}
	embNet := composeBlock(t, text, "networks", "embed")
	if !strings.Contains(embNet, "internal: true") {
		t.Error("the embed network is not internal")
	}
	subnet := regexp.MustCompile(`(?m)^        - subnet: (\S+)$`).FindStringSubmatch(embNet)
	if subnet == nil || !strings.Contains(brain, "ULTRON_EMBED_NET: "+subnet[1]+"\n") {
		t.Errorf("the embed network's pinned subnet %v is not the brain's ULTRON_EMBED_NET", subnet)
	}
	if !strings.Contains(brain, "\n    networks: [default, embed]\n") {
		t.Error("the brain must reach the embedder over the embed network")
	}
	if n := len(regexp.MustCompile(`(?m)^\s+networks:.*\bembed\b`).FindAllString(text, -1)); n != 2 {
		t.Errorf("%d services are on the embed network, want the embedder and the brain", n)
	}
	for _, want := range []string{"--no-slots", "sha256sum -c", "exit 2", "mem_limit:", "read_only: true", "cap_drop: [ALL]",
		"image: ghcr.io/ggml-org/llama.cpp@sha256:"} {
		if !strings.Contains(emb, want) {
			t.Errorf("the embedder service lacks %q", want)
		}
	}
	if m := regexp.MustCompile(`(?m)^    cpus: ([1-4])$`).FindString(emb); m == "" {
		t.Error("the embedder needs a cpu cap of at most 4")
	}
	sha := regexp.MustCompile(`EMBED_SHA256: ([0-9a-f]{64})`).FindStringSubmatch(emb)
	model := regexp.MustCompile(`EMBED_MODEL: (\S+)`).FindStringSubmatch(emb)
	if sha == nil || model == nil || !strings.HasSuffix(model[1], "-"+sha[1][:8]) {
		t.Fatalf("EMBED_MODEL %v must end with the first 8 hex of EMBED_SHA256 %v", model, sha)
	}
	if !strings.Contains(brain, "ULTRON_EMBED_MODEL: ${ULTRON_VECTOR_SEARCH:+"+model[1]+"}\n") {
		t.Errorf("the brain's ULTRON_EMBED_MODEL is not the embedder's %s", model[1])
	}
	// The eval embedder must answer as the same space: file, id, image, flags.
	script, err := os.ReadFile("../../scripts/eval-embedder.sh")
	if err != nil || !strings.Contains(string(script), "\nwant_sha="+sha[1]+"\n") {
		t.Errorf("EMBED_SHA256 is not the hash pinned in scripts/eval-embedder.sh (%v)", err)
	}
	if id := "\nmodel=" + strings.TrimSuffix(model[1], sha[1][:8]) + "${want_sha:0:8}\n"; !strings.Contains(string(script), id) {
		t.Errorf("scripts/eval-embedder.sh does not build the model id %s", model[1])
	}
	img := regexp.MustCompile(`llama\.cpp@sha256:[0-9a-f]{64}`)
	if a, b := img.FindString(emb), img.FindString(string(script)); a == "" || a != b {
		t.Errorf("embedder image %q is not the digest pinned in scripts/eval-embedder.sh %q", a, b)
	}
	if flags := "-np 4 -c 2048 -b 2048 -ub 512 --no-slots"; !strings.Contains(emb, flags) || !strings.Contains(string(script), flags) {
		t.Errorf("compose and scripts/eval-embedder.sh do not both run the server with %q", flags)
	}
}
