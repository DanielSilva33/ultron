package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
)

// Each answer is kept as counts, with no id and no title, also when the
// check fails; an answer about no day is not kept.
func TestDoctorProbe(t *testing.T) {
	home := t.TempDir()
	writeTokens(t, home)
	brainBlock(t, home, `{"vector_search": true}`)
	piece := func(rank string) string { return `{"id":"notes/a.md#x","title":"Private words","rank":` + rank + `}` }
	pieces := func(ranks ...string) string {
		for i, r := range ranks {
			ranks[i] = piece(r)
		}
		return "[" + strings.Join(ranks, ",") + "]"
	}
	for _, c := range []struct{ body, want, fail, kept string }{
		{`{"day":"2026-12-21","found":5,"pieces":` + pieces("1", "1", "2", "1", "5") + `}`, "probe 2026-12-21 UTC: 5 of 5 found\n  #1        notes/a.md#x", "", `"asked":5,"found":5}`},
		{`{"day":"2026-12-21","found":5,"degraded":"no-vector","pieces":` + pieces("1", "1", "2", "1", "5") + `}`, "5 of 5 found, degraded (no-vector)", "", `"asked":5,"found":5,"degraded":"no-vector"}`},
		{`{"day":"2026-12-21","found":3,"pieces":` + pieces("1", "1", "2", "0", "0") + `}`, "3 of 5 found", "", `"asked":5,"found":3}`},
		{`{"day":"2026-12-21","found":2,"pieces":` + pieces("1", "1", "0", "0", "0") + `}`, "not found notes/a.md#x", "found 2 of 5", `"asked":5,"found":2}`},
		{`{"day":"2026-12-21","found":0,"pieces":` + pieces("0") + `}`, "too few pieces to judge", "", `"asked":1,"found":0}`},
		{`{"day":"2026-12-21","pieces":[]}`, "nothing was indexed that day", "", `"asked":0,"found":0}`},
		{`{"day":"2026-12-21","pieces":[],"no_roots":true}`, "", "every doc is hidden", ""},
	} {
		_ = os.Remove(probesPath(home))
		var uri string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			uri = r.URL.RequestURI()
			_, _ = w.Write([]byte(c.body))
		}))
		var out bytes.Buffer
		err := probeCheck(context.Background(), &brainclient.Client{BaseURL: srv.URL}, home, "demo-app", time.Date(2026, 12, 22, 0, 30, 0, 0, time.UTC), &out)
		srv.Close()
		if (err != nil) != (c.fail != "") || err != nil && !strings.Contains(err.Error(), c.fail) {
			t.Errorf("%s: error %v, want %q", c.body, err, c.fail)
		}
		if !strings.Contains(out.String(), c.want) || strings.Contains(out.String(), "Private") || uri != "/v1/report/probe?day=2026-12-21&project=demo-app" {
			t.Errorf("%s printed\n%s\nwant %q", uri, out.String(), c.want)
		}
		want := ""
		if c.kept != "" {
			want = `{"day":"2026-12-21","project":"demo-app",` + c.kept + "\n"
		}
		if b, _ := os.ReadFile(probesPath(home)); string(b) != want {
			t.Errorf("kept %s\nwant %s", b, want)
		}
	}
}

// The history is one project's, the last answer of each of seven days,
// newest first; a cut line is skipped and takes no other with it.
func TestProbeHistory(t *testing.T) {
	home := t.TempDir()
	now := time.Date(2026, 12, 22, 0, 30, 0, 0, time.UTC)
	if ds, err := readProbes(home, "", now); err != nil || ds != nil {
		t.Errorf("no file: %v, %v", ds, err)
	}
	for _, d := range []probeDay{
		{Day: "2026-12-14", Asked: 5, Found: 1},
		{Day: "2026-12-15", Asked: 5, Found: 2},
		{Day: "2026-12-21", Asked: 5, Found: 0},
		{Day: "2026-12-20", Asked: 5, Found: 4},
		{Day: "2026-12-20", Project: "demo-app", Asked: 5, Found: 5},
		{Day: "2026-12-21", Asked: 5, Found: 3, Degraded: "no-vector"},
		{Day: "2026-12-22", Asked: 5, Found: 5},
	} {
		if err := appendProbe(home, d); err != nil {
			t.Fatal(err)
		}
	}
	f, err := os.OpenFile(probesPath(home), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"day":"2026-12-1`); err != nil {
		t.Fatal(err)
	}
	f.Close()
	for _, d := range []probeDay{{Day: "2026-12-18", Asked: 5, Found: 4}, {Day: "2026-12-17", Asked: 5, Found: 5}} {
		if err := appendProbe(home, d); err != nil {
			t.Fatal(err)
		}
	}
	want := []probeDay{{Day: "2026-12-21", Asked: 5, Found: 3, Degraded: "no-vector"}, {Day: "2026-12-20", Asked: 5, Found: 4},
		{Day: "2026-12-18", Asked: 5, Found: 4}, {Day: "2026-12-17", Asked: 5, Found: 5}, {Day: "2026-12-15", Asked: 5, Found: 2}}
	if ds, err := readProbes(home, "", now); err != nil || !reflect.DeepEqual(ds, want) {
		t.Errorf("history %+v, %v\nwant %+v", ds, err, want)
	}
	if b, err := os.ReadFile(probesPath(home)); err != nil || strings.Contains(string(b), "\n\n") {
		t.Errorf("an empty line in %q, %v", b, err)
	}
}
