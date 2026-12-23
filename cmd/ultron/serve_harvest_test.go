package main

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// The brain's harvest switch, from the environment of the built binary to the
// answer on the wire: nothing set is off.
func TestServeBinaryHarvestSwitch(t *testing.T) {
	bin := buildUltron(t)
	req := api.HarvestRequest{Batch: "0123456789ab", Project: "demo-app", Session: "s-1", Said: []string{"the worker restarts at night"},
		Rows: []api.HarvestRow{{Kind: domain.KindFact, Title: "Worker", Body: "The worker restarts at night.", Quote: "the worker restarts at night"}}}
	for name, c := range map[string]struct {
		env  []string
		want int
	}{
		"unset": {nil, http.StatusServiceUnavailable},
		"on":    {[]string{"ULTRON_HARVEST=on"}, http.StatusOK},
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			addr := loopBrain(t, bin, home, c.env...)
			as := func(class domain.Class) *brainclient.Client {
				tok, err := config.ReadSecret(config.TokenPath(home, class))
				if err != nil {
					t.Fatal(err)
				}
				return &brainclient.Client{BaseURL: "http://" + addr, Token: tok}
			}
			cl := as(domain.ClassEdge)
			status := func(err error) int {
				if se, ok := errors.AsType[*brainclient.StatusError](err); ok {
					return se.Status
				}
				if err != nil {
					t.Fatal(err)
				}
				return http.StatusOK
			}
			st, err := cl.HarvestState(context.Background(), "demo-app")
			if got := status(err); got != c.want || got == http.StatusOK && st.Left != domain.HarvestPerProjectDay {
				t.Errorf("GET = %d, %+v, want %d", got, st, c.want)
			}
			// What doctor asks: the switch, with no project.
			_, err = cl.HarvestState(context.Background(), "")
			if got, want := status(err), map[int]int{http.StatusOK: http.StatusUnprocessableEntity}[c.want]; got != max(want, c.want) {
				t.Errorf("GET with no project = %d, want %d", got, max(want, c.want))
			}
			res, err := cl.Harvest(context.Background(), req)
			if got := status(err); got != c.want || got == http.StatusOK && len(res.IDs) != 1 {
				t.Errorf("POST = %d, %+v, want %d", got, res, c.want)
			}
			bs, err := as(domain.ClassAgent).HarvestBatches(context.Background())
			if want := map[int]int{http.StatusOK: 1}[c.want]; err != nil || len(bs.Batches) != want {
				t.Errorf("batches = %+v, %v, want %d", bs, err, want)
			}
		})
	}
}
