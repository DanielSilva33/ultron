package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// TestDoctorSeesHalfAHarvest: the Mac's switch on and the brain's off stores
// nothing, and nothing else says so.
func TestDoctorSeesHalfAHarvest(t *testing.T) {
	const on = `{"enabled":true,"engine":"claude","model":"haiku","calls_per_day":10,"tools":["/opt/claude"]}`
	for _, c := range []struct {
		name, block, code string
		status            int
		red               bool
		want              string
	}{
		{"both on", on, "invalid", http.StatusUnprocessableEntity, false, "ok    harvest"},
		{"the brain's is off", on, "harvest_off", http.StatusServiceUnavailable, true, "RED   harvest"},
		{"its journal is away", on, "unavailable", http.StatusServiceUnavailable, false, "warn  harvest"},
		{"the Mac's is off", strings.Replace(on, "true", "false", 1), "harvest_off", http.StatusServiceUnavailable, false, ""},
		{"no block", "", "harvest_off", http.StatusServiceUnavailable, false, ""},
	} {
		m := newMac(t)
		m.harvest = "off"
		u, err := config.LoadUser(m.home)
		if err != nil {
			t.Fatal(err)
		}
		if c.block != "" {
			u.Harvest = []byte(c.block)
		}
		if err := config.SaveUser(m.home, u); err != nil {
			t.Fatal(err)
		}
		next := m.brain.Config.Handler
		m.brain.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.Contains(r.URL.Path, "harvest") {
				next.ServeHTTP(w, r)
				return
			}
			w.WriteHeader(c.status)
			_, _ = w.Write([]byte(`{"error":{"code":"` + c.code + `","message":"no"}}`))
		})
		out, err := m.doctor(t)
		if (err != nil) != c.red || c.want != "" && !strings.Contains(out, c.want) || c.want == "" && strings.Contains(out, "harvest") {
			t.Errorf("%s: %v, want %q\n%s", c.name, err, c.want, out)
		}
		if c.red && (!strings.Contains(out, `"harvest": "on"`) || !strings.Contains(out, "brain up")) {
			t.Errorf("%s: it does not say how to mend it:\n%s", c.name, out)
		}
		if !c.red {
			continue
		}
		other := httptest.NewServer(m.brain.Config.Handler)
		defer other.Close()
		t.Setenv("ULTRON_BRAIN_URL", other.URL)
		if out, err := m.doctor(t); err == nil || !strings.Contains(out, "do this on the brain's machine") || strings.Contains(out, "brain block of "+m.home) {
			t.Errorf("%s, on another machine: %v\n%s", c.name, err, out)
		}
	}
}

// A harvest that reads, pays and keeps nothing looks like a quiet day: every
// row of every live session was once dropped, and nothing said so.
func TestDoctorSeesAHarvestThatStoresNothing(t *testing.T) {
	const on = `{"enabled":true,"engine":"claude","model":"haiku","calls_per_day":10,"tools":["/opt/claude"]}`
	for _, c := range []struct {
		name, block, day string
		want             []string // nil: no warning
		ledger           string
	}{
		{"all dropped", on, `{"passes":3,"stored":0,"dropped":{"secret":5,"no_quote":2}}`,
			[]string{"warn  harvest", "3 passes of the last day stored none of their 7 rows (dropped: no_quote 2, secret 5)", "harvest try --limit 5"}, ""},
		{"one was stored", on, `{"passes":3,"stored":1,"dropped":{"secret":5}}`, nil, ""},
		{"known already, or over the day's budget", on, `{"passes":3,"stored":0,"dropped":{"duplicate":2,"in_docs":1,"over_budget":4}}`, nil, ""},
		{"known already, and one that is not", on, `{"passes":3,"stored":0,"dropped":{"duplicate":2,"secret":1}}`,
			[]string{"stored none of their 3 rows (dropped: duplicate 2, secret 1)"}, ""},
		{"turns given up", on, `{"passes":3,"stored":1,"dropped":{}}`, []string{"warn  harvest", "7 turns of the last day were given up on this Mac (secret 5, stale 2)"},
			`{"seen":{},"lost":{"secret":905,"stale":2},"lately":[{"at":"NOW","reason":"secret","turns":4},{"at":"NOW","reason":"secret","turns":1},{"at":"NOW","reason":"stale","turns":2},{"at":"OLD","reason":"no-answer","turns":9}]}`},
		{"both", on, `{"passes":3,"stored":0,"dropped":{"secret":5}}`, []string{"stored none of their 5 rows", "1 turn of the last day was given up on this Mac (too-much 1)"},
			`{"lately":[{"at":"NOW","reason":"too-much","turns":1}]}`},
		{"an order kept back by the capture, and pastes", on, `{"passes":3,"stored":1,"dropped":{}}`, []string{"warn  harvest", "given up on this Mac (lint 1, pasted 3)"},
			`{"lately":[{"at":"NOW","reason":"pasted","turns":3},{"at":"NOW","reason":"lint","turns":1}]}`},
		{"pastes alone", on, `{"passes":3,"stored":1,"dropped":{}}`, []string{"ok    harvest   on, here and in the brain; and 3 turns of the last day were given up on this Mac (pasted 3)"},
			`{"lately":[{"at":"NOW","reason":"pasted","turns":3}]}`},
		{"given up long ago", on, `{"passes":3,"stored":1,"dropped":{}}`, nil, `{"lost":{"secret":905},"lately":[{"at":"OLD","reason":"secret","turns":905}]}`},
		{"a ledger nobody can read", on, `{"passes":3,"stored":1,"dropped":{}}`, []string{"warn  harvest", "ledger.json cannot be read"}, `{`},
		{"nothing found", on, `{"passes":3,"stored":0,"dropped":{}}`, nil, ""},
		{"an older brain", on, ``, nil, ""},
		{"off", strings.Replace(on, "true", "false", 1), `{"passes":3,"stored":0,"dropped":{"secret":5}}`, nil, `{"lately":[{"at":"NOW","reason":"secret","turns":1}]}`},
	} {
		m := newMac(t)
		m.harvest = "on"
		u, err := config.LoadUser(m.home)
		if err != nil {
			t.Fatal(err)
		}
		u.Harvest = []byte(c.block)
		u.Brain = []byte(strings.Replace(string(u.Brain), "{", `{"harvest":"on",`, 1))
		if err := config.SaveUser(m.home, u); err != nil {
			t.Fatal(err)
		}
		if c.ledger != "" {
			at := func(ago time.Duration) string { return time.Now().Add(-ago).Format(time.RFC3339) }
			l := strings.NewReplacer("NOW", at(time.Hour), "OLD", at(25*time.Hour)).Replace(c.ledger)
			if err := config.WriteSecret(filepath.Join(config.HarvestDir(m.home), "ledger.json"), []byte(l)); err != nil {
				t.Fatal(err)
			}
		}
		next := m.brain.Config.Handler
		m.brain.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case api.HarvestPath:
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"error":{"code":"invalid","message":"no"}}`))
			case api.HarvestBatchesPath:
				if tok, _ := config.ReadSecret(agentTokenFile(m.home)); r.Header.Get("Authorization") != "Bearer "+tok {
					w.WriteHeader(http.StatusForbidden) // the edge's token does not read
					return
				}
				body := `{"batches":[]}`
				if c.day != "" {
					body = `{"batches":[],"last_day":` + c.day + `}`
				}
				_, _ = w.Write([]byte(body))
			default:
				next.ServeHTTP(w, r)
			}
		})
		out, err := m.doctor(t)
		if err != nil {
			t.Errorf("%s: %v\n%s", c.name, err, out)
		}
		for _, w := range c.want {
			if !strings.Contains(out, w) {
				t.Errorf("%s: want %q\n%s", c.name, w, out)
			}
		}
		if c.want == nil && strings.Contains(out, "warn  harvest") {
			t.Errorf("%s: a warning\n%s", c.name, out)
		}
	}
}

// TestDoctorSeesAHarvestNobodyAsksFor: a brain keeps the switch it was started
// with, so a key taken out does nothing until the next `brain up`.
func TestDoctorSeesAHarvestNobodyAsksFor(t *testing.T) {
	const block = `{"enabled":true,"engine":"claude","model":"haiku","calls_per_day":10,"tools":["/opt/claude"]}`
	const stillOn, stillOff = "warn  harvest   the brain has the harvest on, and asked for is off (", "warn  harvest   the brain has the harvest off, and asked for is on ("
	for _, c := range []struct {
		name, key, env, runs string
		mac                  bool   // its own switch
		want                 string // "" for no line at all
	}{
		{"the key is out", "", "", "on", false, stillOn + "brain.harvest is not set): "},
		{"the key is out and the Mac reads", "", "", "on", true, stillOn + "brain.harvest is not set): "},
		{"the key is out, the Mac reads and the journal is away", "", "", "on", true, stillOn + "brain.harvest is not set): "},
		{"the key says off", "off", "", "on", false, stillOn + "brain.harvest): "},
		{"the variable says off", "on", "off", "on", false, stillOn + "ULTRON_HARVEST of this shell"},
		{"the key is new", "on", "", "off", false, stillOff + "brain.harvest): "},
		{"a brain from before the switch", "on", "", "", false, stillOff + "brain.harvest): "},
		{"the key asks for it", "on", "", "on", false, ""},
		{"the variable asks for it", "", "on", "on", false, "ok    harvest   the brain has it on, asked for only by ULTRON_HARVEST of this shell: brain.harvest is not set"},
		{"the variable asks for it against the key", "off", "on", "on", false, "ok    harvest   the brain has it on, asked for only by ULTRON_HARVEST of this shell: brain.harvest is off"},
		{"the variable asks for it and the Mac reads", "", "on", "on", true, "ok    harvest   on, here and in the brain, there asked for only by ULTRON_HARVEST of this shell: brain.harvest is not set"},
		{"the variable says what the key says", "on", "on", "on", false, ""},
		{"nobody asks and it is off", "", "", "off", false, ""},
		{"nobody asks and it never had one", "", "", "", false, ""},
		{"docker's answer is another", "", "", "onoff", false, `warn  harvest   whether ultron-brain has the harvest on cannot be read: docker says "onoff"`},
		{"the variable is mistyped", "", "yes", "on", false, `warn  harvest   ULTRON_HARVEST is "yes" in this shell, want on or off`},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newMac(t)
			t.Setenv("ULTRON_HARVEST", c.env)
			m.harvest = c.runs
			u, err := config.LoadUser(m.home)
			if err != nil {
				t.Fatal(err)
			}
			if c.key != "" {
				u.Brain = fmt.Appendf(nil, `{"port":%d,"vector_search":false,"harvest":%q}`, m.port, c.key)
			}
			if c.mac {
				u.Harvest = []byte(block)
			}
			if err := config.SaveUser(m.home, u); err != nil {
				t.Fatal(err)
			}
			if strings.HasSuffix(c.name, "away") {
				next := m.brain.Config.Handler
				m.brain.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if strings.Contains(r.URL.Path, "harvest") {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					next.ServeHTTP(w, r)
				})
			}
			out, err := m.doctor(t)
			if err != nil || c.want == "" && strings.Contains(out, " harvest ") || !strings.Contains(out, c.want) {
				t.Errorf("%v, want %q\n%s", err, c.want, out)
			}
			mend := "/.local/bin/ultron' brain up` mends it"
			if c.runs == "" { // its compose file has no switch to set
				mend = "/.local/bin/ultron' install --brain --from <the ultron repository> --yes` mends it"
			}
			if strings.Contains(c.want, "asked for is") != strings.Contains(out, mend) {
				t.Errorf("the command that mends it, want %q:\n%s", mend, out)
			}
			// This machine's key says nothing of a brain on another one.
			other := httptest.NewServer(m.brain.Config.Handler)
			defer other.Close()
			t.Setenv("ULTRON_BRAIN_URL", other.URL)
			if out, err := m.doctor(t); err != nil || strings.Contains(out, "asked for is") || strings.Contains(out, "of this shell") {
				t.Errorf("on another machine: %v\n%s", err, out)
			}
		})
	}
}

// TestDoctorNamesWhatEndsTheRED: each step that is left, and no other one.
func TestDoctorNamesWhatEndsTheRED(t *testing.T) {
	const up, install = "ultron' brain up", "ultron' install --brain --from <the ultron repository> --yes"
	const unset = "`unset ULTRON_HARVEST` in this shell and its profile"
	for _, c := range []struct {
		name, key, env, runs string
		put                  bool   // the key has to go in
		want                 string // what follows it
	}{
		{"the key is on", "on", "", "off", false, up},
		{"the variable says off", "on", "off", "off", false, unset + ", then " + up},
		{"the variable is mistyped", "on", "yes", "off", false, unset + ", then " + up},
		{"no key", "", "", "off", true, up},
		{"the key says off", "off", "", "off", true, up},
		{"no key, and the variable says off", "", "off", "off", true, unset + ", then " + up},
		{"no key, and the variable asks for it", "", "on", "off", true, up},
		{"no key, a brain from before the switch", "", "", "", true, install},
		{"the key is on, a brain from before the switch", "on", "", "", false, install},
		{"the variable says off, a brain from before the switch", "on", "off", "", false, unset + ", then " + install},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newMac(t)
			t.Setenv("ULTRON_HARVEST", c.env)
			m.harvest = c.runs
			u, err := config.LoadUser(m.home)
			if err != nil {
				t.Fatal(err)
			}
			if c.key != "" {
				u.Brain = fmt.Appendf(nil, `{"port":%d,"vector_search":false,"harvest":%q}`, m.port, c.key)
			}
			u.Harvest = []byte(`{"enabled":true,"engine":"claude","model":"haiku","calls_per_day":10,"tools":["/opt/claude"]}`)
			if err := config.SaveUser(m.home, u); err != nil {
				t.Fatal(err)
			}
			next := m.brain.Config.Handler
			m.brain.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.Contains(r.URL.Path, "harvest") {
					next.ServeHTTP(w, r)
					return
				}
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":{"code":"harvest_off","message":"no"}}`))
			})
			want := strings.ReplaceAll(c.want, "ultron'", "'"+m.user+"/.local/bin/ultron'")
			if c.put {
				want = "put \"harvest\": \"on\" in the brain block of " + shellWord(config.ConfigPath(m.home)) + ", then " + want
			}
			out, err := m.doctor(t)
			if err == nil || !strings.Contains(out, "RED   harvest") || !strings.Contains(out, "-> "+want+"\n") {
				t.Errorf("%v, want -> %s\n%s", err, want, out)
			}
		})
	}
}
