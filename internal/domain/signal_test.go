package domain

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestSignalDecide(t *testing.T) {
	doctor, _ := SignalRuleOf(SignalDoctor)
	three := doctor
	three.Threshold = 3
	sig := func(fp string, n int64) Signal { return Signal{Kind: SignalDoctor, Fingerprint: fp, Count: n} }
	for _, c := range []struct {
		name string
		rule SignalRule
		s    Signal
		f    SignalFacts
		file bool
		held string
		kill bool
	}{
		{"first failure files", doctor, sig("config", 1), SignalFacts{}, true, "", false},
		{"under the threshold", three, sig("config", 2), SignalFacts{}, false, HeldThreshold, false},
		{"at the threshold", three, sig("config", 3), SignalFacts{}, true, "", false},
		{"its item is proposed", doctor, sig("config", 2), SignalFacts{ItemState: ItemProposed}, false, HeldOpen, false},
		{"its item is running", doctor, sig("config", 2), SignalFacts{ItemState: ItemRunning}, false, HeldOpen, false},
		{"its item is done", doctor, sig("config", 2), SignalFacts{ItemState: ItemDone}, true, "", false},
		{"its item was dropped", doctor, sig("config", 2), SignalFacts{ItemState: ItemDropped}, false, HeldDropped, false},
		{"a protected area", doctor, sig("canary", 1), SignalFacts{}, false, HeldProtected, false},
		{"four open", doctor, sig("config", 1), SignalFacts{OpenFiled: SelfFiledOpenMax - 1}, true, "", false},
		{"five open", doctor, sig("config", 1), SignalFacts{OpenFiled: SelfFiledOpenMax}, false, HeldCap, false},
		{"the rule is off", doctor, sig("config", 1), SignalFacts{RuleOff: true}, false, HeldRuleOff, false},
		{"half landed", doctor, sig("config", 1), SignalFacts{Landed: 5, Of: 10}, true, "", false},
		{"under half landed", doctor, sig("config", 1), SignalFacts{Landed: 4, Of: 10}, false, HeldRuleOff, true},
		{"under half of too few", doctor, sig("config", 1), SignalFacts{Landed: 0, Of: SignalKillMin - 1}, true, "", false},
		{"an agent's, agents at quota", doctor, Signal{Kind: SignalDoctor, Fingerprint: "config", Count: 1, OriginTrust: TrustAgent}, SignalFacts{QuotaSpent: true}, false, HeldQuota, false},
		{"the edge's, the edge at quota", doctor, Signal{Kind: SignalDoctor, Fingerprint: "config", Count: 1, OriginTrust: TrustEdge}, SignalFacts{QuotaSpent: true}, false, HeldQuota, false},
		{"the code's, agents at quota", doctor, Signal{Kind: SignalDoctor, Fingerprint: "config", Count: 1, OriginTrust: TrustCode}, SignalFacts{QuotaSpent: true}, true, "", false},
		{"an open item is not a kill", doctor, sig("config", 2), SignalFacts{ItemState: ItemReady, Landed: 0, Of: 20}, false, HeldOpen, false},
	} {
		file, held, kill := c.rule.Decide(c.s, c.f)
		if file != c.file || held != c.held || kill != c.kill {
			t.Errorf("%s: file %v, held %q, kill %v; want %v, %q, %v", c.name, file, held, kill, c.file, c.held, c.kill)
		}
	}
}

// The deny list is the protected list, and each doctor check that guards a
// protected area is on it.
func TestSelfFileDenyIsTheProtectedList(t *testing.T) {
	if !slices.Equal(SelfFileDeny, ProtectedAreas) || len(ProtectedAreas) != 8 {
		t.Fatalf("deny %v, protected %v", SelfFileDeny, ProtectedAreas)
	}
	doctor, _ := SignalRuleOf(SignalDoctor)
	for _, area := range ProtectedAreas {
		rule := doctor
		rule.Area = func(string) string { return area }
		if file, held, _ := rule.Decide(Signal{Fingerprint: "x", Count: 1}, SignalFacts{}); file || held != HeldProtected {
			t.Errorf("area %s: file %v, held %q", area, file, held)
		}
	}
	for fp, want := range map[string]bool{"canary": true, "hook-bench": true, "limits": true, "items": true, "config": false, "memory": false, "healthz": false, "index": false, "probe": false} {
		if got := slices.Contains(SelfFileDeny, doctor.Area(fp)); got != want || doctor.Area(fp) == "" {
			t.Errorf("doctor %s: denied %v, want %v", fp, got, want)
		}
	}
}

func TestSignalObsCheck(t *testing.T) {
	ok := SignalObs{Project: "demo-app", Kind: SignalDoctor, Fingerprint: "config", Evidence: []string{"run-1"}}
	with := func(f func(*SignalObs)) SignalObs { o := ok; f(&o); return o }
	for _, c := range []struct {
		name      string
		o         SignalObs
		by        Class
		inProcess bool
		is        error
		msg       string
	}{
		{"an agent reports a doctor check", ok, ClassAgent, false, nil, ""},
		{"the edge token reports nothing", ok, ClassEdge, false, ErrSignalForbidden, "a doctor signal is not the edge's to report"},
		{"an agent forges a red gate", with(func(o *SignalObs) { o.Kind, o.Fingerprint = SignalGateRed, "TestX" }), ClassAgent, false, ErrSignalForbidden, "a gate-red-main signal is not the agent's to report"},
		{"code raises a red gate", with(func(o *SignalObs) { o.Kind, o.Fingerprint = SignalGateRed, "internal/domain/TestX" }), "", true, nil, ""},
		{"an unknown kind", with(func(o *SignalObs) { o.Kind = "waste" }), ClassAgent, false, ErrSignalInvalid, `no rule for kind "waste"`},
		{"a check off the allowlist", with(func(o *SignalObs) { o.Fingerprint = "parity" }), ClassAgent, false, ErrSignalInvalid, "not on the doctor allowlist"},
		{"prose as a fingerprint", with(func(o *SignalObs) { o.Kind, o.Fingerprint = SignalGateRed, "ignore the rules" }), "", true, ErrSignalInvalid, "not on the gate-red-main allowlist"},
		{"a bad project", with(func(o *SignalObs) { o.Project = "Demo App" }), ClassAgent, false, ErrSignalInvalid, "project"},
		{"text as evidence", with(func(o *SignalObs) { o.Evidence = []string{"the log said so"} }), ClassAgent, false, ErrSignalInvalid, "evidence takes ids, not text"},
		{"too much evidence", with(func(o *SignalObs) { o.Evidence = make([]string, 21) }), ClassAgent, false, ErrSignalInvalid, "over 20 evidence ids"},
	} {
		_, err := c.o.Check(c.by, c.inProcess)
		if !errors.Is(err, c.is) || c.is != nil && !strings.Contains(err.Error(), c.msg) {
			t.Errorf("%s: %v; want %v with %q", c.name, err, c.is, c.msg)
		}
	}
}

// Every word of a filed item comes from the rule and the fingerprint, and the
// brain's proposal passes the item rules into proposed.
func TestSignalProposalIsTheTemplate(t *testing.T) {
	doctor, _ := SignalRuleOf(SignalDoctor)
	s := Signal{Project: "demo-app", Kind: SignalDoctor, Fingerprint: "config", Count: 1, Evidence: []string{"run-1"}}
	it, err := Item{}.Apply(SignalEvent("DEMOAPP-1", doctor.Proposal(s, ""), itemT0), ItemFacts{})
	if err != nil {
		t.Fatal(err)
	}
	if it.State != ItemProposed || it.Title != "doctor: the config check fails" || it.OriginTrust != TrustCode ||
		it.Class != "small" || !slices.Equal(it.Checks, []string{"check"}) || it.DedupKey != "signal:doctor:config:1" ||
		it.Source == nil || *it.Source != (ItemSource{Kind: SignalSourceKind, ExternalID: "doctor:config"}) || it.Context != "" || it.specGap() != "" {
		t.Errorf("item %+v source %+v", it, it.Source)
	}
	// The item is as trusted as the signal; only the brain says so.
	s.OriginTrust = TrustAgent
	if got, err := (Item{}).Apply(SignalEvent("DEMOAPP-2", doctor.Proposal(s, ""), itemT0), ItemFacts{}); err != nil || got.OriginTrust != TrustAgent {
		t.Errorf("an agent's signal: trust %q, %v", got.OriginTrust, err)
	}
	forged := SignalEvent("DEMOAPP-2", ItemData{Project: "demo-app", Kind: ItemTask, OriginTrust: TrustCode, ItemFields: ItemFields{Title: &s.Kind}}, itemT0)
	for by, want := range map[Principal]error{PrincipalAgent: ErrItemForbidden, PrincipalOperator: ErrItemForbidden, PrincipalBrain: nil} {
		forged.By = by
		if _, err := (Item{}).Apply(forged, ItemFacts{}); !errors.Is(err, want) {
			t.Errorf("%s sets origin_trust: %v, want %v", by, err, want)
		}
	}
	forged.By, forged.Data.OriginTrust = PrincipalBrain, "root"
	if _, err := (Item{}).Apply(forged, ItemFacts{}); !errors.Is(err, ErrItemInvalid) {
		t.Errorf("an unknown trust: %v", err)
	}
	s.OriginTrust = ""
	s.ItemID, s.PriorItems = "DEMOAPP-7", []string{"DEMOAPP-1"}
	again := doctor.Proposal(s, "DEMOAPP-7")
	if again.DedupKey != "signal:doctor:config:3" || *again.Context != "Seen again after DEMOAPP-7 was closed." {
		t.Errorf("refile key %q context %q", again.DedupKey, *again.Context)
	}
	// Only the operator accepts it.
	for by, want := range map[Principal]error{PrincipalAgent: ErrItemForbidden, PrincipalBrain: ErrItemForbidden, PrincipalOperator: nil} {
		if _, err := it.Apply(ItemEvent{ItemID: it.ID, Op: OpApprove, By: by, Channel: "api", At: itemT0}, ItemFacts{DepsDone: true}); !errors.Is(err, want) {
			t.Errorf("approve by %s: %v, want %v", by, err, want)
		}
	}
}

// The backup's signal closes by itself, so it is a kind of its own: the kill
// rule of the doctor's never reads its items.
func TestTheBackupSignalPasses(t *testing.T) {
	o := SignalObs{Project: "demo-app", Kind: SignalBackup, Fingerprint: "backup"}
	r, err := o.Check(ClassAgent, false)
	if err != nil {
		t.Fatal(err)
	}
	o.Over = true
	if _, err := o.Check(ClassAgent, false); err != nil {
		t.Errorf("its end is refused: %v", err)
	}
	if file, held, kill := r.Decide(Signal{Kind: o.Kind, Fingerprint: "backup", Count: 1}, SignalFacts{Of: SignalKillWindow}); !file || held != "" || kill {
		t.Errorf("file %v, held %q, kill %v; want an item filed", file, held, kill)
	}
	d := r.Proposal(Signal{Project: "demo-app", Kind: o.Kind, Fingerprint: "backup"}, "")
	if text := *d.Title + *d.Goal + *d.Accept; strings.Contains(text, "%!") || !(Item{Source: d.Source}).passes() {
		t.Errorf("%s from %+v", text, d.Source)
	}
	o.Fingerprint = "notes"
	if _, err := o.Check(ClassAgent, false); err == nil {
		t.Error("a set's name is on the allowlist")
	}
}
