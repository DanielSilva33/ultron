package searchleg

import "testing"

func TestGridDropClassAxis(t *testing.T) {
	g, err := ParseGrid([]byte(`{"drop_class":["none","memory"]}`))
	if err != nil {
		t.Fatal(err)
	}
	cfgs, err := g.Configs()
	if err != nil || len(cfgs) != 4 || cfgs[3].Name != "drop=memory" || cfgs[3].Tune.DropClass != "memory" || cfgs[2].Tune.DropClass != "" {
		t.Errorf("drop_class: %+v %v", cfgs, err)
	}
	// The levers that did not pass are gone: a grid that names one is refused.
	for _, bad := range []string{`{"drop_class":["Mem ory"]}`, `{"cover_hit":[0.5]}`, `{"memory_first":[1.2]}`} {
		if g, err := ParseGrid([]byte(bad)); err == nil {
			if _, err = g.Configs(); err == nil {
				t.Errorf("%s: accepted", bad)
			}
		}
	}
}
