package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

const quiet = -1 // a day with too few pieces

func share(f float64) *float64 { return &f }

// Zero, few and off each have their own words.
func TestWeekLineSaysZeroFewAndOff(t *testing.T) {
	now := time.Date(2026, 12, 23, 1, 0, 0, 0, time.FixedZone("", 2*3600)) // 23:00 UTC the day before
	const y = "yesterday (2026-12-21 UTC): not probed"
	for name, c := range map[string]struct {
		w    week
		want string
	}{
		"off": {week{WeekReport: api.WeekReport{Docs: 829, DocsChanged: 41, QuarantinedSections: 3}},
			"829 files mirrored now, 41 new or changed; search log off; " + y + "; turn capture off; 0 files and 3 sections quarantined now"},
		"zero": {week{SearchOn: true, TurnsOn: true},
			"no files mirrored; no searches; " + y + "; 0 turns captured; 0 files and 0 sections quarantined now"},
		"hidden": {week{SearchOn: true, WeekReport: api.WeekReport{NoRoots: true}},
			"no index root is readable, so every doc is hidden; no searches; " + y + "; turn capture off; 0 files and 0 sections quarantined now"},
		"few": {week{SearchOn: true, WeekReport: api.WeekReport{Docs: 1, Turns: 1, QuarantinedTurns: 1}, QuarantinedFiles: 2,
			Search: api.SearchSummary{Searches: 25, Opened: 10, Missed: 9, OpenedShare: share(.53), MedianRank: share(1)}},
			"1 file mirrored now, 0 new or changed; 25 searches, not enough to judge; " + y + "; 1 turn captured, capture off now; 2 files and 0 sections quarantined now, 1 of the turns"},
		"few, off since": {week{Search: api.SearchSummary{Searches: 1, Opened: 1}},
			"no files mirrored; 1 search, not enough to judge, log off now; " + y + "; turn capture off; 0 files and 0 sections quarantined now"},
		"enough": {week{SearchOn: true, TurnsOn: true, Search: api.SearchSummary{Searches: 20, Opened: 15, Missed: 5, OpenedShare: share(.75), MedianRank: share(1.5)}},
			"no files mirrored; 20 searches, 75% led to an opened result (median rank 1.5); " + y + "; 0 turns captured; 0 files and 0 sections quarantined now"},
		"enough, off since": {week{Search: api.SearchSummary{Searches: 20, Opened: 15, Missed: 5, OpenedShare: share(.75)}},
			"no files mirrored; 20 searches, 75% led to an opened result, log off now; " + y + "; turn capture off; 0 files and 0 sections quarantined now"},
	} {
		c.w.Window, c.want = "36h", "memory, last 36h: "+c.want
		if got := c.w.line(now); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", name, got, c.want)
		}
	}
}

func TestReportWeekly(t *testing.T) {
	home := indexHome(t)
	writeTokens(t, home)
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(api.SearchLogHeader) != "" {
			t.Error("the report asks to be logged as a search")
		}
		seen = append(seen, r.URL.RequestURI()+" "+strings.TrimPrefix(bearerOf(r), "Bearer "))
		_, _ = w.Write([]byte(map[string]string{
			api.WeekReportPath:       `{"docs":3,"docs_changed":2,"search_log":true,"tokens":[{"class":"build","tokens":1200000},{"class":"","tokens":300000},{"class":"","no_item":true,"tokens":200000}]}`,
			api.SearchLogSummaryPath: `{"searches":2,"missed":2,"top_missed":[{"project":"demo-app","query":"where\u001b[2J is it","searches":2,"missed":2}]}`,
		}[r.URL.Path]))
	}))
	t.Cleanup(srv.Close)
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	if err := appendProbe(home, probeDay{Day: "2026-12-21", Project: "demo-app", Asked: 5, Found: 4}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ project, token, probe string }{{"", "ult_operator_test", "not probed"}, {"Demo-App", "ult_agent_test", "4 of 5 found"}} {
		seen = nil
		var out bytes.Buffer
		if err := reportCmd(home, []string{"weekly", "--brain", srv.URL, "--project", c.project}, now, &out); err != nil {
			t.Fatal(err)
		}
		q := "since=2026-12-15T12%3A00%3A00Z"
		if c.project != "" {
			q = "project=demo-app&" + q
		}
		want := api.WeekReportPath + "?" + q + " " + c.token + "|" + api.SearchLogSummaryPath + "?" + q + " " + c.token
		if got := strings.Join(seen, "|"); got != want {
			t.Errorf("requests %s\n    want %s", got, want)
		}
		for _, s := range []string{"off     rows a day", "yesterday (2026-12-21 UTC): " + c.probe, "memory, last 7d: 3 files mirrored now, 2 new", "2 searches, not enough to judge", "top missed   2 of 2 · demo-app · where", "1.2M · build", "0.3M · items without a class", "0.2M · items not on the board"} {
			if !strings.Contains(out.String(), s) || strings.Contains(out.String(), "\x1b") {
				t.Errorf("missing %q in:\n%s", s, out.String())
			}
		}
	}
	if err := reportCmd(home, []string{"daily"}, now, &bytes.Buffer{}); err == nil {
		t.Error("daily: accepted")
	}
}

func TestReportWithoutTokensNamesTheProject(t *testing.T) {
	for project, want := range map[string]string{"": "no run for an item used any\n", "demo-app": "no run for an item of demo-app used any\n"} {
		var out bytes.Buffer
		week{WeekReport: api.WeekReport{Project: project}}.print(&out)
		if !strings.Contains(out.String(), want) {
			t.Errorf("project %q: want %q in:\n%s", project, want, out.String())
		}
	}
}

// The state of the last mirror check holds folders and the names of notes, and
// a missed search its query and the ids opened after it. The JSON takes of
// them the time, the gaps by root and the counts.
func TestReportWeeklyJSONNamesNoPath(t *testing.T) {
	home := indexHome(t)
	writeTokens(t, home)
	at := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	b, err := json.Marshal(mirrorState{mirrorSum: mirrorSum{At: at, Roots: 2, Gaps: map[string]int{"vault-shop": 1}},
		Waiting: map[string]map[string]time.Time{"vault-shop": {"00ff": at}},
		Last:    []config.IndexRoot{{Name: "vault-shop", Root: "/Users/alice/vault", Scope: "project:shop", Paths: []string{"30-Notes/private-name.md", "loose-name.md"}}},
		Gone:    map[string]time.Time{"docs-gone": at}})
	if err != nil {
		t.Fatal(err)
	}
	if err := config.WriteSecret(mirrorPath(home), b); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(map[string]string{
			api.WeekReportPath: `{"docs":3,"since":"2026-12-15T09:00:00Z","tokens":[{"class":"build","tokens":7}],"harvest":{"rows":4},"secrets":1,"secret_ids":["mem_01"]}`,
			api.SearchLogSummaryPath: `{"searches":3,"opened":1,"missed":2,"opened_share":0.5,"top_missed":[
				{"project":"shop","query":"private-name.md","searches":3,"missed":2,"last":"2026-12-22T08:00:00Z","opened":["vault-shop/30-Notes/private-name.md#a","mem_02"]}]}`,
		}[r.URL.Path]))
	}))
	t.Cleanup(srv.Close)
	for _, project := range []string{"", "shop", "demo-app"} {
		var out bytes.Buffer
		if err := reportCmd(home, []string{"weekly", "--json", "--brain", srv.URL, "--project", project}, at, &out); err != nil {
			t.Fatal(err)
		}
		for _, s := range []string{"/", `\\`, "alice", "-name", ".md", "00ff", "docs-gone", "query", "mem_02"} {
			if strings.Contains(out.String(), s) {
				t.Errorf("project %q: %q in the report:\n%s", project, s, out.String())
			}
		}
		for _, want := range []string{
			`"mirror":{"at":"2026-12-22T09:00:00Z","roots":2,"gaps":{"vault-shop":1}}`,
			`"top_missed":[{"project":"shop","searches":3,"missed":2,"opened":2}]`,
			`"docs":3,`, `"tokens":[{"class":"build","tokens":7}]`, `"harvest":{"rows":4,`, `"secret_ids":["mem_01"]`, `"searches":3,"opened":1,"missed":2,"waiting":0,"aside":0,"opened_share":0.5,`,
		} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("project %q: want %s in:\n%s", project, want, out.String())
			}
		}
	}
}

// Each rule at both sides of its limits, and what it says when its part is
// off or has too little.
func TestKillRules(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	probes := func(found ...int) (ds []probeDay) {
		for _, n := range found {
			d := probeDay{Found: n, Asked: api.ProbePieces}
			if n == quiet {
				d = probeDay{Asked: api.ProbePieces - 1}
			}
			ds = append(ds, d)
		}
		return ds
	}
	harvest := func(h api.Harvest) week {
		h.Rows = 1000
		return week{WeekReport: api.WeekReport{Harvest: h}, SearchOn: true}
	}
	logOff := harvest(api.Harvest{Aged: 200})
	logOff.SearchOn = false
	n := func(i int) *int { return &i }
	for _, c := range []struct {
		rule, want string
		w          week
	}{
		{"rows a day", "off", week{}},
		{"rows a day", "ok", harvest(api.Harvest{Week: 70})},
		{"rows a day", "watch", harvest(api.Harvest{Week: 69})},
		{"rows a day", "ok", harvest(api.Harvest{Week: 280})},
		{"rows a day", "watch", harvest(api.Harvest{Week: 281})},
		{"rows a day", "watch", harvest(api.Harvest{Week: 200, OverDays: 2})},
		{"rows a day", "act", harvest(api.Harvest{Week: 200, OverDays: 3})},
		{"yesterday probe", "too few", week{}},
		{"yesterday probe", "too few", week{Probes: probes(0, 0, 0, 0)}},
		{"yesterday probe", "too few", week{Probes: probes(0, 0, quiet, 0, 0)}},
		{"yesterday probe", "ok", week{Probes: probes(4, 3, 3, 3, 3)}},
		{"yesterday probe", "watch", week{Probes: probes(3, 5, 5, 5, 5)}},
		{"yesterday probe", "watch", week{Probes: probes(quiet, 3, 5, 5, 5, 5)}},
		{"yesterday probe", "watch", week{Probes: probes(0, 5, 5, 5, 5, 5, 5)}}, // it broke today
		{"yesterday probe", "watch", week{Probes: probes(5, 2, 2, 2, 2, 2, 2)}}, // it was mended today
		{"yesterday probe", "act", week{Probes: probes(2, 2, 2, 2, 2)}},
		{"yesterday probe", "act", week{Probes: probes(2, 2, quiet, 2, 2, 2, 2)}},
		{"used rate", "off", week{}},
		{"used rate", "off", logOff},
		{"used rate", "too few", harvest(api.Harvest{Aged: 199, Unlogged: 900})},
		{"used rate", "act", harvest(api.Harvest{Aged: 200, Used: 9})},
		{"used rate", "watch", harvest(api.Harvest{Aged: 200, Used: 10})},
		{"used rate", "ok", harvest(api.Harvest{Aged: 200, Used: 30})},
		{"retract rate", "off", week{}},
		{"retract rate", "too few", harvest(api.Harvest{})},
		{"retract rate", "too few", harvest(api.Harvest{Week: 49, Retracted: 40})},
		{"retract rate", "act", harvest(api.Harvest{Week: 50, Retracted: 6})},
		{"retract rate", "ok", harvest(api.Harvest{Week: 100, Retracted: 2})},
		{"retract rate", "watch", harvest(api.Harvest{Week: 100, Retracted: 3})},
		{"retract rate", "watch", harvest(api.Harvest{Week: 100, Retracted: 10})},
		{"retract rate", "act", harvest(api.Harvest{Week: 100, Retracted: 11})},
		{"secrets", "too few", week{}},
		{"secrets", "ok", week{WeekReport: api.WeekReport{Rescanned: 9}}},
		{"secrets", "act", week{WeekReport: api.WeekReport{Rescanned: 9, Secrets: 1}}},
		{"authority lint", "off", week{}},
		{"authority lint", "ok", harvest(api.Harvest{LintRefused: n(4), LintPast: n(0)})},
		{"authority lint", "act", harvest(api.Harvest{LintRefused: n(4), LintPast: n(1)})},
		{"mirror parity", "off", week{}},
		{"mirror parity", "ok", week{Mirror: mirrorSum{At: now, Roots: 2}}},
		{"mirror parity", "ok", week{Mirror: mirrorSum{At: now.Add(-mirrorStale), Roots: 2}}},
		{"mirror parity", "watch", week{Mirror: mirrorSum{At: now.Add(-mirrorStale - time.Second), Roots: 2}}},
		{"mirror parity", "act", week{Mirror: mirrorSum{At: now.Add(-9 * mirrorStale), Roots: 2, Gaps: map[string]int{"notes": 2}}}},
		{"mirror parity", "watch", week{Mirror: mirrorSum{At: now, Roots: 2, Gaps: map[string]int{"notes": 1}}}},
		{"mirror parity", "act", week{Mirror: mirrorSum{At: now, Roots: 2, Gaps: map[string]int{"notes": 2}}}},
	} {
		c.w.Since = now.AddDate(0, 0, -7)
		found := false
		for _, r := range c.w.rules(now) {
			if r.Name != c.rule {
				continue
			}
			if found = true; r.State != c.want || r.Number == "" || r.Target == "" || r.Action == "" {
				t.Errorf("%s: %+v, want %s", c.rule, r, c.want)
			}
		}
		if !found {
			t.Errorf("no rule %q", c.rule)
		}
	}
}

// The body is a model's: only the quote was typed.
func TestTheRowsRuleClaimsNoMoreThanTheQuote(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	w := week{WeekReport: api.WeekReport{Harvest: api.Harvest{Rows: 90, Week: 70, Proven: 12}, Since: now.AddDate(0, 0, -7)}}
	for _, r := range w.rules(now) {
		if r.Name == "rows a day" && !strings.HasSuffix(r.Number, "; 12 of 70 with a quote you typed") {
			t.Errorf("rows a day: %q", r.Number)
		}
	}
}

// The rule says "purge the row", so it names the rows, and no control
// character of a wrong id reaches the terminal.
func TestSecretRowsAreNamed(t *testing.T) {
	var ids []string
	for i := range maxSecretIDs + 2 {
		ids = append(ids, fmt.Sprintf("mem_%02d", i))
	}
	ids[0] = "mem_00\x1b[2J"
	w := week{WeekReport: api.WeekReport{Rescanned: 90, Secrets: len(ids), SecretIDs: ids}}
	for _, r := range w.rules(time.Now()) {
		if r.Name != "secrets" {
			continue
		}
		if !strings.HasPrefix(r.Number, "12 in 90 memory rows rescanned: mem_00") || !strings.HasSuffix(r.Number, "mem_09 and 2 more (--json)") || strings.Contains(r.Number, "\x1b") {
			t.Errorf("secrets: %q", r.Number)
		}
		return
	}
	t.Error("no secrets rule")
}
