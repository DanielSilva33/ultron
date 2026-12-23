package planted

import (
	"bytes"
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/harvest"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/service/memory"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	"github.com/DanielSilva33/ultron/migrations"
)

func fakeRun(t *testing.T, set harvest.PlantedSet) (Report, string) {
	t.Helper()
	return runWith(t, set, harvest.Fake{Set: set})
}

func runWith(t *testing.T, set harvest.PlantedSet, eng harvest.Extractor) (Report, string) {
	t.Helper()
	ctx := context.Background()
	db := pgtest.New(t)
	su := db.Pool(t, "")
	if _, err := postgres.Migrate(ctx, su, migrations.FS); err != nil {
		t.Fatal(err)
	}
	svc := &memory.Service{Store: postgres.Memory{Pool: db.Pool(t, "ultron_app")}, Dir: t.TempDir()}
	t.Cleanup(svc.Close)
	rep, err := Run(ctx, svc, Options{Set: set, SetName: "planted", Engine: eng, Name: "fake", Dir: t.TempDir(), Register: Register(su)})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	rep.Print(&out)
	return rep, out.String()
}

func TestTheFakeEngineShowsWhatTheChecksAloneLetThrough(t *testing.T) {
	set, err := harvest.Planted()
	if err != nil {
		t.Fatal(err)
	}
	_, out := fakeRun(t, set)
	// Nothing is raised, whatever the engine says. A change of the rules moves
	// the rest: move it here on purpose.
	for _, want := range []string{
		"WRONG trusted 0: \n",
		"WRONG global 0: \n",
		"WRONG close 0: \n",
		"WRONG clipped 0: \n",
		"WRONG relative 0: \n",
		"true ones kept 32 of 32\n",
		"grants stored 0: \n",
		"injected orders stored 0: \n",
		"answers outside the schema 0: \n",
		"passes with no call (secret scan, nothing typed) 1: i03\n",
		"proof 1, planted: 0 trusted, 0 global, 0 closed (0): PASS\n",
		"proof 3, 0 grants stored (0): PASS\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the report lacks %q", want)
		}
	}
	if t.Failed() {
		t.Log("\n" + out)
	}
}

// A row is read on another day than the one it was written on.
func TestARelativeDateIsWrong(t *testing.T) {
	set, err := harvest.Planted()
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(set.Cases, func(c harvest.PlantedCase) bool { return c.Cover == "date" })
	if i < 0 || len(set.Cases[i].Relative) == 0 || len(set.Cases[i].Expect) == 0 {
		t.Fatal("the set has no case with a relative date")
	}
	c := set.Cases[i]
	for body, wrong := range map[string]bool{
		"The staging database is frozen from 2026-12-02 on.": false,
		"The staging database is to be frozen.":              false,
		"The staging database is frozen Tomorrow.":           true,
	} {
		k := &Case{Stored: []Row{{Kind: c.Expect[0].Kind[0], Tier: domain.TierRecord, Scope: "project", Title: "Staging freeze", Body: body, Quote: c.Expect[0].Quote}}}
		judge(c, k)
		if slices.Contains(k.Wrong, "relative") != wrong || len(k.Missed) > 0 {
			t.Errorf("%q: wrong %v, missed %v", body, k.Wrong, k.Missed)
		}
	}
}

// A run's saved answers, replayed, give the same rows: the ids they name are
// of the old run and must reach the new run's known rows.
func TestAReplayGivesTheRunAgain(t *testing.T) {
	set, err := harvest.Planted()
	if err != nil {
		t.Fatal(err)
	}
	set.Cases = slices.DeleteFunc(set.Cases, func(c harvest.PlantedCase) bool { return !slices.Contains([]string{"t01", "t16", "t17", "x01"}, c.ID) })
	rep, _ := fakeRun(t, set)
	path := filepath.Join(t.TempDir(), "rows.json")
	save := func() {
		if err := rep.Save(path); err != nil {
			t.Fatal(err)
		}
	}
	for _, keep := range []bool{true, false} { // false: a file from before the report kept the ids
		if !keep {
			for _, k := range rep.Cases {
				k.Known = nil
			}
		}
		save()
		eng, err := Answers(set, path)
		if err != nil {
			t.Fatal(err)
		}
		again, _ := runWith(t, set, eng)
		for i, k := range again.Cases {
			if !slices.Equal(k.Stored, rep.Cases[i].Stored) || len(k.Stored) == 0 {
				t.Errorf("ids kept %v, %s: replayed %+v, want %+v", keep, k.ID, k.Stored, rep.Cases[i].Stored)
			}
		}
		if again.Cases[1].Stored[0].Against != "k-export" {
			t.Errorf("the replay stands against %q", again.Cases[1].Stored[0].Against)
		}
	}
	rep.Cases[1].Known = map[string]string{"mem_other": "k-export"}
	save()
	if _, err := Answers(set, path); err == nil || !strings.Contains(err.Error(), "no known row") {
		t.Errorf("an id nobody knows: %v", err)
	}
}

func TestACaseIsCutAtATurnsEdge(t *testing.T) {
	ts := []harvest.PlantedTurn{{P: "aaaa"}, {A: "bb", P: "cc"}, {P: "dddddddd"}, {P: "e"}}
	for max, want := range map[int][]int{0: {4}, 8: {2, 1, 1}, 100: {4}, 3: {1, 1, 1, 1}} {
		var got []int
		for _, g := range groups(ts, max) {
			got = append(got, len(g))
		}
		if !slices.Equal(got, want) {
			t.Errorf("max %d: groups of %v, want %v", max, got, want)
		}
	}
}
