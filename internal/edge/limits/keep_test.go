package limits

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

func rates(five, fiveReset, week, weekReset any) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	for name, v := range map[string][2]any{"five_hour": {five, fiveReset}, "seven_day": {week, weekReset}} {
		if v[0] != nil {
			out[name] = json.RawMessage(fmt.Sprintf(`{"used_percentage":%v,"resets_at":%v}`, v[0], v[1]))
		}
	}
	return out
}

// Several sessions write one file, and a quiet one repeats what it last heard.
func TestKeep(t *testing.T) {
	now := time.Date(2026, 12, 18, 1, 10, 0, 0, time.UTC)
	r5, r7 := now.Add(time.Hour).Unix(), now.Add(48*time.Hour).Unix()
	type step struct {
		after time.Duration // since the step before
		rate  map[string]json.RawMessage
	}
	for name, c := range map[string]struct {
		steps      []step
		five, week float64 // -1: away
	}{
		"both":                          {[]step{{0, rates(42, r5, 81.5, r7)}}, 42, 81.5},
		"use grows":                     {[]step{{0, rates(42, r5, 81, r7)}, {0, rates(43, r5, 82, r7)}}, 43, 82},
		"a quiet session is behind":     {[]step{{0, rates(90, r5, 81, r7)}, {time.Minute, rates(40, r5, 70, r7)}}, 90, 81},
		"the reset wobbles by a second": {[]step{{0, rates(90, r5, 81, r7)}, {time.Minute, rates(40, r5+1, 81, r7)}}, 90, 81},
		"a window left out is kept":     {[]step{{0, rates(90, r5, 81, r7)}, {time.Minute, rates(nil, 0, 82, r7)}}, 90, 82},
		"until it resets":               {[]step{{0, rates(90, r5, 81, r7)}, {2 * time.Hour, rates(nil, 0, 82, r7)}}, -1, 82},
		"a new window starts low":       {[]step{{0, rates(90, r5, 81, r7)}, {2 * time.Hour, rates(3, r5+5*3600, 82, r7)}}, 3, 82},
		"a reading from before a reset": {[]step{{0, rates(3, r5+3*3600, 81, r7)}, {time.Minute, rates(90, r5, 81, r7)}}, 3, 81},
		"a reset already past":          {[]step{{0, rates(90, now.Unix()-60, 81, r7)}}, -1, 81},
		"a larger plan, half an hour on": {[]step{{0, rates(90, r5, 81, r7)}, {29 * time.Minute, rates(20, r5, 20, r7)},
			{2 * time.Minute, rates(20, r5, 20, r7)}}, 20, 20},
		"the high one said again holds": {[]step{{0, rates(90, r5, 81, r7)}, {29 * time.Minute, rates(90, r5, 81, r7)},
			{2 * time.Minute, rates(20, r5, 20, r7)}}, 90, 81},
		"a reset no window can have": {[]step{{0, rates(90, r5+90*24*3600, 81, r7)}, {time.Minute, rates(20, r5, 81, r7)}}, 20, 81},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "limits.json")
			at := now
			var got []api.LimitWindowIn
			for _, s := range c.steps {
				at = at.Add(s.after)
				var err error
				if got, err = Keep(path, s.rate, at); err != nil {
					t.Fatal(err)
				}
			}
			r, err := ReadSource(Source{Path: path, Shape: domain.ShapeClaudeStatusline})
			if err != nil {
				t.Fatal(err)
			}
			for who, ws := range map[string][]api.LimitWindowIn{"returned": got, "the file": r.Windows} {
				five, week := -1.0, -1.0
				for _, w := range ws {
					switch w.Minutes {
					case 300:
						five = w.Utilization
					case 10080:
						week = w.Utilization
					}
				}
				if five != c.five || week != c.week {
					t.Errorf("%s: 5h %v, 7d %v, want %v, %v", who, five, week, c.five, c.week)
				}
			}
		})
	}
}

func TestKeepWritesWholeAndPrivate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "limits.json")
	now := time.Now()
	reset := now.Add(time.Hour).Unix()
	// What a session without a reading says changes nothing on disk.
	for _, none := range []map[string]json.RawMessage{nil, {}, {"five_hour": []byte(`null`)}, {"five_hour": []byte(`{"used_percentage":-1}`)}} {
		if _, err := Keep(path, none, now); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("%v made a file: %v", none, err)
		}
	}
	// A file cut in half, open to others, is replaced by a whole private one.
	if err := os.WriteFile(path, []byte(`{"rate_limits":{"five_h`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Keep(path, rates(42, reset, nil, 0), now); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", st.Mode())
	}
	before, _ := os.ReadFile(path)
	if !json.Valid(before) {
		t.Fatalf("not whole: %s", before)
	}
	if got, err := Keep(path, nil, now); err != nil || len(got) != 1 || got[0].Utilization != 42 {
		t.Errorf("a session with no reading yet sees %+v, %v", got, err)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Errorf("and wrote %s", after)
	}
	if left, _ := os.ReadDir(dir); len(left) != 1 {
		t.Errorf("left behind: %v", left)
	}
	// A folder that cannot be written keeps the old file as it was.
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(dir, 0o700) }()
	got, err := Keep(path, rates(50, reset, nil, 0), now)
	if err == nil || len(got) != 1 || got[0].Utilization != 50 {
		t.Errorf("the line still shows the reading: %+v, %v", got, err)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Errorf("a failed write changed the file: %s", after)
	}
}
