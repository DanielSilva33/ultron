package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/edge/meterfit/meterfix"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// The doctor check reads the steps over the read route with the agent
// token, exits 0 on a fit and fails on a refusal, after printing why.
func TestMeterFitCheck(t *testing.T) {
	home := t.TempDir()
	if err := config.WriteSecret(agentTokenFile(home), []byte("ult_agent_test\n")); err != nil {
		t.Fatal(err)
	}
	windows := 30
	var auth []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != api.MeterStepsPath {
			http.NotFound(w, r)
			return
		}
		auth = append(auth, bearerOf(r))
		steps, _ := meterfix.Synth{Seed: 3, Windows: windows, K: 2, Read: 0.05, Out: 5, Gaps: true, PromoFrom: -1}.Steps()
		_ = json.NewEncoder(w).Encode(steps)
	}))
	defer srv.Close()
	var out bytes.Buffer
	if err := meterFitCheck(context.Background(), home, srv.URL, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if s := out.String(); !strings.Contains(s, "windows: 30 seen, 30 in the fit") || !strings.Contains(s, "verdict: cache read weight is below 0.25x input") {
		t.Errorf("fit output:\n%s", s)
	}
	if len(auth) != 1 || auth[0] != "Bearer ult_agent_test" {
		t.Errorf("auth %q", auth)
	}
	first := out.String()
	out.Reset()
	if err := meterFitCheck(context.Background(), home, srv.URL, &out); err != nil || out.String() != first {
		t.Errorf("second run differs: %v\n%s", err, out.String())
	}
	windows = 12
	out.Reset()
	err := meterFitCheck(context.Background(), home, srv.URL, &out)
	if err == nil || !strings.Contains(err.Error(), "meter fit refused") {
		t.Fatalf("12 windows: %v", err)
	}
	if s := out.String(); !strings.Contains(s, "refused: 12 usable windows, the fit needs 20") || strings.Contains(s, "verdict") {
		t.Errorf("refusal output:\n%s", s)
	}
}
