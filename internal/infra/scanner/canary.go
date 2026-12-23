package scanner

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"strings"
)

// Canary is a planted fake secret. Needle is the part that must never reach
// storage; Rule names the check that has to catch Value on its own.
type Canary struct {
	Name, Rule, Value, Needle string
}

const (
	upperDigits = "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	base62      = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	base64url   = base62 + "-_"
	hexDigits   = "0123456789abcdef"
	digits      = "0123456789"
)

// Canaries returns the 12 planted secrets of `ultron doctor --canary`. The
// bodies are derived from a fixed label, so no real key exists anywhere and
// the source holds no complete key shape for a scanner to trip on.
func Canaries() []Canary {
	jwtHead := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	jwtBody := base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"ultron-canary","fake":true}`))
	pemBody := fake("pem", base62+"+/", 64)
	pgPass := fake("postgres", base62, 20)
	u := fake("uuid", hexDigits, 32)
	cs := []Canary{
		{Name: "aws", Rule: "aws", Value: "AKIA" + fake("aws", upperDigits, 16)},
		{Name: "github", Rule: "github", Value: "ghp_" + fake("github", base62, 36)},
		{Name: "anthropic", Rule: "anthropic", Value: "sk-ant-api03-" + fake("anthropic", base64url, 93) + "AA"},
		{Name: "openai", Rule: "openai", Value: "sk-proj-" + fake("openai", base64url, 48)},
		{Name: "stripe", Rule: "stripe", Value: "sk_live_" + fake("stripe", base62, 24)},
		{Name: "slack", Rule: "slack", Value: "xoxb-" + fake("slack1", digits, 12) + "-" + fake("slack2", digits, 13) + "-" + fake("slack3", base62, 24)},
		{Name: "jwt", Rule: "jwt", Value: jwtHead + "." + jwtBody + "." + fake("jwt", base64url, 43)},
		{Name: "pem", Rule: "pem", Value: "-----BEGIN RSA PRIVATE KEY----- " + pemBody + " -----END RSA PRIVATE KEY-----", Needle: pemBody},
		{Name: "postgres-url", Rule: "url-password", Value: "postgres://ultron:" + pgPass + "@db.canary.invalid:5432/ultron", Needle: pgPass},
		{Name: "generic", Rule: "entropy", Value: fake("generic", base62, 32)},
		{Name: "uuid", Rule: "uuid", Value: u[:8] + "-" + u[8:12] + "-4" + u[13:16] + "-a" + u[17:20] + "-" + u[20:]},
		{Name: "hex", Rule: "hex", Value: fake("hex", hexDigits, 64)},
	}
	for i := range cs {
		if cs[i].Needle == "" {
			cs[i].Needle = cs[i].Value
		}
	}
	return cs
}

// fake draws n characters of alphabet from SHA-256 in counter mode.
func fake(label, alphabet string, n int) string {
	var b strings.Builder
	for ctr := uint32(0); b.Len() < n; ctr++ {
		var c [4]byte
		binary.BigEndian.PutUint32(c[:], ctr)
		sum := sha256.Sum256(append([]byte("ultron-canary/"+label+"/"), c[:]...))
		for _, x := range sum {
			if b.Len() == n {
				break
			}
			b.WriteByte(alphabet[int(x)%len(alphabet)])
		}
	}
	return b.String()
}
