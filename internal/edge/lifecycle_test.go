package edge

import (
	"bytes"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/domain"
)

func runLifecycle(t *testing.T, o Options, payload []byte) *Lifecycle {
	t.Helper()
	wrote, lc, err := Run(bytes.NewReader(payload), o)
	if err != nil || !wrote {
		t.Fatalf("anchor: the hook did not record the event: %v %v\n%s", wrote, err, payload)
	}
	return lc
}

// Run names a lifecycle event only for a main session inside a project
// folder. Every fixture is tried, so a new event type is silent by default.
func TestLifecycleOnlyForAMainSession(t *testing.T) {
	want := map[string]Lifecycle{
		"SessionStart.json":         {Event: "SessionStart", Source: "startup", Mode: "auto"},
		"SessionEnd.json":           {Event: "SessionEnd", Mode: "auto"},
		"PreCompact.json":           {Event: "PreCompact", Mode: "auto"},
		"SessionStart.startup.json": {Event: "SessionStart", Source: "startup"},
		"SessionStart.resume.json":  {Event: "SessionStart", Source: "resume"},
		"SessionStart.compact.json": {Event: "SessionStart", Source: "compact"},
		"SessionEnd.other.json":     {Event: "SessionEnd"},
		"SessionEnd.sigterm.json":   {Event: "SessionEnd"},
		"PreCompact.json real":      {Event: "PreCompact"},
		"PostCompact.json":          {Event: "PostCompact", Summary: "<text>"},
	}
	seen := 0
	check := func(names []string, payloads [][]byte, root, suffix string) {
		o := opts(t, root)
		for i, name := range names {
			key := name[strings.LastIndexByte(name, '/')+1:]
			if _, ok := want[key+suffix]; ok {
				key += suffix
			}
			lc := runLifecycle(t, o, payloads[i])
			w, ok := want[key]
			if !ok {
				if lc != nil {
					t.Errorf("%s: lifecycle %+v, want none", name, *lc)
				}
				continue
			}
			seen++
			if lc == nil {
				t.Errorf("%s: no lifecycle", name)
				continue
			}
			if lc.Session == "" || lc.Project.Dir == "" || lc.Project.Slug == domain.OtherProject {
				t.Errorf("%s: no session or project: %+v", name, *lc)
			}
			got := *lc
			got.Session, got.Project = "", Project{}
			if got != w {
				t.Errorf("%s: %+v, want %+v", name, got, w)
			}
		}
	}
	names, payloads := Fixtures()
	check(names, payloads, FixtureRoot, "")
	names, payloads = RealFixtures()
	check(names, payloads, RealRoot, " real")
	if seen != len(want) {
		t.Errorf("%d lifecycle fixtures seen, want %d", seen, len(want))
	}
}

func TestLifecycleNegatives(t *testing.T) {
	const base = `{"session_id":"0b7c2a1e-5d3f-4c1a-9e8b-2f6a7d1c3e90","cwd":"/Users/dev/www/demo-app","hook_event_name":"SessionStart","source":"clear"`
	o := opts(t, FixtureRoot)
	if lc := runLifecycle(t, o, []byte(base+`}`)); lc == nil || lc.Source != "clear" || lc.Project.Slug != FixtureProject || lc.Project.Rel != "" {
		t.Fatalf("anchor: %+v", lc)
	}
	for name, payload := range map[string]string{
		"a subagent":                    base + `,"agent_id":"a1b2c3"}`,
		"an agent id ident() rejects":   base + `,"agent_id":"not an id!"}`,
		"a non-string agent id":         base + `,"agent_id":7}`,
		"a session started as an agent": base + `,"agent_type":"reviewer"}`,
		"a session id ident() rejects":  strings.Replace(base, "0b7c2a1e-5d3f-4c1a-9e8b-2f6a7d1c3e90", "not an id!", 1) + `}`,
		"no session id":                 strings.Replace(base, `"session_id":"0b7c2a1e-5d3f-4c1a-9e8b-2f6a7d1c3e90",`, "", 1) + `}`,
		"a cwd outside every root":      strings.Replace(base, "/Users/dev/www/demo-app", "/Users/dev/elsewhere", 1) + `}`,
		"the root itself":               strings.Replace(base, "/Users/dev/www/demo-app", "/Users/dev/www", 1) + `}`,
		"another event":                 strings.Replace(base, "SessionStart", "UserPromptSubmit", 1) + `}`,
		"a subagent start":              strings.Replace(base, "SessionStart", "SubagentStart", 1) + `}`,
	} {
		if lc := runLifecycle(t, o, []byte(payload)); lc != nil {
			t.Errorf("%s: lifecycle %+v", name, *lc)
		}
	}
	for name, payload := range map[string]string{"a null agent id": base + `,"agent_id":null}`, "an empty agent id": base + `,"agent_id":""}`} {
		if lc := runLifecycle(t, o, []byte(payload)); lc == nil {
			t.Errorf("%s: no lifecycle", name)
		}
	}
	// Off is off: no event, no lifecycle.
	off := o
	off.Off = true
	if wrote, lc, err := Run(strings.NewReader(base+`}`), off); wrote || lc != nil || err != nil {
		t.Errorf("ULTRON_OFF: %v %+v %v", wrote, lc, err)
	}
	off = o
	off.Policy.Tiers = map[string]domain.Tier{FixtureProject: domain.TierOff}
	if wrote, lc, err := Run(strings.NewReader(base+`}`), off); wrote || lc != nil || err != nil {
		t.Errorf("tier off: %v %+v %v", wrote, lc, err)
	}
}
