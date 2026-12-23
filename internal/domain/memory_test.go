package domain

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"
)

func validMemory() Memory {
	at := time.Date(2026, 12, 1, 10, 0, 0, 123456789, time.FixedZone("x", -3*3600))
	return Memory{ID: "mem_01JFA0000000000000000000AA", Kind: KindLesson, Scope: "project:demo-app", Title: "Use the worktree",
		Body: "Run the gate from the item worktree.", Lang: "en", Origin: "operator", Tier: TierRecord, Status: MemoryActive,
		AuthorPrincipal: "class:operator", RecordedAt: at, ValidFrom: at, Tags: []string{"b", "a", "b"},
		SourceRef: "internal/x.go@0123abc:L10-L12"}
}

func TestMemoryCanonicalEncoding(t *testing.T) {
	m := validMemory()
	a := m.JSON()
	m.Tags = []string{"a", "b"}
	m.RecordedAt, m.ValidFrom = m.RecordedAt.UTC().Truncate(time.Microsecond), m.ValidFrom.UTC()
	m.Paths, m.Links = []string{}, []MemoryLink{}
	if b := m.JSON(); !bytes.Equal(a, b) {
		t.Fatalf("same memory, two encodings:\n%s\n%s", a, b)
	}
	if !strings.Contains(string(a), `"recorded_at":"2026-12-01T13:00:00.123456Z"`) || strings.Contains(string(a), "paths") {
		t.Fatalf("encoding: %s", a)
	}
	h := MemoryRowHash([]Memory{m, {ID: "mem_01JFA0000000000000000000AB"}})
	if h2 := MemoryRowHash([]Memory{{ID: "mem_01JFA0000000000000000000AB"}, m}); h != h2 {
		t.Fatal("row hash depends on order")
	}
	m.Evidence = "x"
	if MemoryRowHash([]Memory{m}) == MemoryRowHash([]Memory{validMemory()}) {
		t.Fatal("row hash ignores a field")
	}
}

func TestMemoryValidate(t *testing.T) {
	if err := validMemory().Validate(); err != nil {
		t.Fatalf("anchor: %v", err)
	}
	to := validMemory().ValidFrom.Add(-time.Second)
	later := validMemory().ValidFrom.Add(time.Second)
	for name, edit := range map[string]func(m *Memory){
		"id":                 func(m *Memory) { m.ID = "mem_01jfa0000000000000000000aa" },
		"kind":               func(m *Memory) { m.Kind = "handoff" },
		"scope":              func(m *Memory) { m.Scope = "project:../x" },
		"lang":               func(m *Memory) { m.Lang = "english" },
		"origin":             func(m *Memory) { m.Origin = "hook" },
		"tier":               func(m *Memory) { m.Tier = "agent_reviewed" },
		"status":             func(m *Memory) { m.Status = "deleted" },
		"author":             func(m *Memory) { m.AuthorPrincipal = "alice" },
		"empty title":        func(m *Memory) { m.Title = " " },
		"long title":         func(m *Memory) { m.Title = strings.Repeat("é", 121) },
		"title control":      func(m *Memory) { m.Title = "a\x1b[31m" },
		"empty body":         func(m *Memory) { m.Body = "\n" },
		"lesson body cap":    func(m *Memory) { m.Body = strings.Repeat("é", 601) },
		"body control":       func(m *Memory) { m.Body = "a\x00b" },
		"body not utf8":      func(m *Memory) { m.Body = "a\xffb" },
		"run id":             func(m *Memory) { m.SourceRunID = "run 1" },
		"ref is a hook name": func(m *Memory) { m.SourceRef = "PostToolUse" },
		"ref without a sha":  func(m *Memory) { m.SourceRef = "internal/x.go:L1" },
		"anchor half":        func(m *Memory) { m.AnchorPath = "a.md" },
		"valid_to before":    func(m *Memory) { m.Status, m.ValidTo = MemoryRetired, &to },
		"active with to":     func(m *Memory) { m.ValidTo = &later },
		"retired without to": func(m *Memory) { m.Status = MemoryRetired },
		"superseded_by self": func(m *Memory) { m.Status, m.ValidTo, m.SupersededBy = MemorySuperseded, &later, m.ID },
		"superseded_by live": func(m *Memory) { m.SupersededBy = "mem_01JFA0000000000000000000AB" },
		"tag":                func(m *Memory) { m.Tags = []string{"Has Space"} },
		"too many tags":      func(m *Memory) { m.Tags = strings.Split(strings.Repeat("a,", 17), ",") },
		"link kind":          func(m *Memory) { m.Links = []MemoryLink{{"blocks", "mem_01JFA0000000000000000000AB"}} },
		"link to self":       func(m *Memory) { m.Links = []MemoryLink{{LinkSupersedes, m.ID}} },
	} {
		m := validMemory()
		edit(&m)
		if err := m.Validate(); !errors.Is(err, ErrInvalidMemory) {
			t.Errorf("%s: accepted (%v)", name, err)
		}
	}
	m := validMemory()
	m.Kind, m.Body = KindProcedure, strings.Repeat("é", 2000)
	if err := m.Validate(); err != nil {
		t.Errorf("a 2000-character procedure: %v", err)
	}
}

func TestMemoryIDAndContentHash(t *testing.T) {
	at := time.UnixMilli(1_800_000_000_000)
	a, err := NewMemoryID(at, bytes.NewReader(bytes.Repeat([]byte{0xff}, 10)))
	b, _ := NewMemoryID(at.Add(time.Millisecond), bytes.NewReader(make([]byte, 10)))
	if err != nil || !ValidMemoryID(a) || !ValidMemoryID(b) || a >= b {
		t.Fatalf("ids must be valid and sort by time: %s %s %v", a, b, err)
	}
	if a != "mem_01MCC5RM00ZZZZZZZZZZZZZZZZ" {
		t.Fatalf("ULID encoding changed: %s", a)
	}
	if _, err := NewMemoryID(at, bytes.NewReader(nil)); err == nil {
		t.Fatal("no entropy, no id")
	}
	if !bytes.Equal(MemoryContentHash("Run  the\n gate "), MemoryContentHash("run the gate")) ||
		bytes.Equal(MemoryContentHash("run the gate"), MemoryContentHash("run the gates")) {
		t.Fatal("content hash normalisation")
	}
}

func TestMemoryFirstDivergenceNamesTheRowAndField(t *testing.T) {
	a, b, c := validMemory(), validMemory(), validMemory()
	b.ID, c.ID = "mem_01JFA0000000000000000000BB", "mem_01JFA0000000000000000000CC"
	raised, pinned := b, c
	raised.Tier, raised.Pinned = "operator", true
	pinned.Pinned = true
	for _, tc := range []struct {
		name       string
		have, want []Memory
		out        string
	}{
		{"same rows", []Memory{a, b, c}, []Memory{a, b, c}, ""},
		{"both empty", nil, nil, ""},
		{"first changed field, by name", []Memory{a, raised, pinned}, []Memory{a, b, c}, b.ID + ": pinned"},
		{"a field only one side has", []Memory{a, b, pinned}, []Memory{a, b, c}, c.ID + ": pinned"},
		{"a row the journal lacks", []Memory{a, b, c}, []Memory{a, c}, b.ID + ": in the database, not in the journal"},
		{"a row the database lacks", []Memory{a}, []Memory{a, b}, b.ID + ": in the journal, not in the database"},
		{"an extra last row", []Memory{a, b}, []Memory{a}, b.ID + ": in the database, not in the journal"},
	} {
		if got := MemoryFirstDivergence(tc.have, tc.want); got != tc.out {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.out)
		}
	}
	if got := MemoryFirstDivergence([]Memory{raised}, []Memory{b}); strings.Contains(got, "operator") {
		t.Errorf("the report carries a value: %q", got)
	}
}

// A claim keeps the head of a session's id: its writer is told by either.
func TestAWriterIsKnownByTheHeadOfItsSession(t *testing.T) {
	const id = "5f0c2a1e-7b4d-4c3a-9e21-8d6f4b2c1a90"
	for _, c := range []struct {
		by, holder string
		want       bool
	}{
		{id, id[:8], true}, {id[:8], id, true}, {" " + strings.ToUpper(id) + " ", id[:8], true}, {"5f0c2a1f", id, false}, {"", "", false}, {id, "", false},
	} {
		if got := SameReviewer(c.by, c.holder); got != c.want {
			t.Errorf("SameReviewer(%q, %q) = %v", c.by, c.holder, got)
		}
	}
}

func TestRunNameShortensAUUIDOnly(t *testing.T) {
	const id = "5f0c2a1e-7b4d-4c3a-9e21-8d6f4b2c1a90"
	for in, want := range map[string]string{
		id:                                     "5f0c2a1e",
		strings.ToUpper(id):                    "5F0C2A1E",
		"":                                     "",
		"run-1":                                "run-1",
		"a1b2c3d4e5f60718293":                  "a1b2c3d4e5f60718293",
		"gate-7b4d-4c3a-9e21-8d6f4b2c1a90abcd": "gate-7b4d-4c3a-9e21-8d6f4b2c1a90abcd", // as long, no UUID
		"run:" + id:                            "run:" + id,
		id + "0":                               id + "0",
	} {
		if got := RunName(in); got != want {
			t.Errorf("RunName(%q) = %q, want %q", in, got, want)
		}
	}
}
