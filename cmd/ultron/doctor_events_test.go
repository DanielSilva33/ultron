package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/infra/config"
)

func TestDoctorNamesARefusedDay(t *testing.T) {
	m := newMac(t)
	note := config.SpoolRefusedPath(m.home)
	putFile(t, note, `{}`, 0o600)
	if out, err := m.doctor(t); err != nil || strings.Contains(out, "  events  ") {
		t.Fatalf("anchor: %v\n%s", err, out)
	}
	putFile(t, note, `{"2026-12-21.jsonl":{"status":400,"code":"invalid_batch","since":"2026-12-22T10:00:00Z"}}`, 0o600)
	out, err := m.doctor(t)
	if err != nil { // the rest works: no red
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "warn  events    the brain refuses a batch of 2026-12-21.jsonl since 2026-12-22 ") || !strings.Contains(out, "(400 invalid_batch)") {
		t.Errorf("got\n%s", out)
	}
	putFile(t, note, `{"2026-`, 0o600)
	if out, _ := m.doctor(t); !strings.Contains(out, "warn  events    which day files the brain refuses is not known") {
		t.Errorf("a note that cannot be read is silent:\n%s", out)
	}
}

func TestDoctorNamesALostEvent(t *testing.T) {
	m := newMac(t)
	mark := config.HookLostPath(m.home)
	putFile(t, mark, "", 0o600)
	since := time.Date(2026, 12, 20, 8, 0, 0, 0, time.Local)
	if err := os.Chtimes(mark, since, since); err != nil {
		t.Fatal(err)
	}
	out, err := m.doctor(t)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "warn  events    the hook could not write an event since 2026-12-20 08:00") || !strings.Contains(out, "rm '"+mark+"'") {
		t.Errorf("got\n%s", out)
	}
	if !slices.Contains(homeParts, filepath.Base(mark)) {
		t.Error("an uninstall that takes the data leaves the mark")
	}
}
