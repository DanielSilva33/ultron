package edge

import (
	"bytes"
	"os"
	"testing"

	"github.com/DanielSilva33/ultron/internal/infra/scanner"
	"github.com/DanielSilva33/ultron/internal/repository/spool"
)

// Every canary goes through every free-text carrier; none may reach the
// spool, and each carrier's control value must, or the check is vacuous.
func TestHookCanariesNeverReachSpool(t *testing.T) {
	for _, c := range Carriers() {
		t.Run(c.Name, func(t *testing.T) {
			o := opts(t)
			if got := hookOne(t, o, c.Payload(CanaryControl))[c.Field]; got != CanaryControl {
				t.Fatalf("control: %s = %v, want %q", c.Field, got, CanaryControl)
			}
			for _, k := range scanner.Canaries() {
				got := hookOne(t, o, c.Payload(k.Value))[c.Field]
				if s, _ := got.(string); Leaked([]byte(s), k.Needle) {
					t.Errorf("%s: %s = %q", k.Name, c.Field, s)
				}
			}
			raw, err := os.ReadFile(spool.Path(o.SpoolDir, fixedNow))
			if err != nil {
				t.Fatal(err)
			}
			for _, k := range scanner.Canaries() {
				if Leaked(raw, k.Needle) {
					t.Errorf("%s leaked through %s", k.Name, c.Name)
				}
			}
			if !Leaked(raw, CanaryControl) || !bytes.Contains(raw, []byte(scanner.Quarantined)) && c.Field != "cmd_head" {
				t.Errorf("anchors missing:\n%.3000s", raw)
			}
		})
	}
}
