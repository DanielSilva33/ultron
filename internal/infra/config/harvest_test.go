package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestHarvestBlockIsHeldToItsShape(t *testing.T) {
	const on = `"enabled": true, "engine": "claude", "model": "haiku", "calls_per_day": 40, "tools": ["/opt/tools"]`
	for _, c := range []struct{ block, want string }{
		{``, ""},
		{`{"enabled": false}`, ""},
		{`{` + on + `}`, ""},
		{`{` + strings.Replace(on, "true", "false", 1) + `}`, ""},
		{`{"enabled": true}`, "engine"},
		{`{` + strings.Replace(on, `"claude"`, `"gpt"`, 1) + `}`, "engine"},
		{`{` + strings.Replace(on, `"haiku"`, `""`, 1) + `}`, "model"},
		{`{` + strings.Replace(on, `"haiku"`, `"--resume"`, 1) + `}`, "model"},
		{`{` + strings.Replace(on, `40`, `0`, 1) + `}`, "calls_per_day"},
		{`{` + strings.Replace(on, `40`, `201`, 1) + `}`, "calls_per_day"},
		{`{` + strings.Replace(on, `["/opt/tools"]`, `[]`, 1) + `}`, "tools"},
		{`{` + strings.Replace(on, `/opt/tools`, `opt/../tools`, 1) + `}`, "tools"},
		{`{"enabled": false, "engine": "gpt"}`, "engine"}, // a mistake shows before the day it is switched on
		{`{"enabled": false, "tolls": []}`, "tolls"},
	} {
		h, err := User{Harvest: json.RawMessage(c.block)}.HarvestConfig()
		if (err != nil) != (c.want != "") || err != nil && (!strings.Contains(err.Error(), c.want) || h.Enabled) {
			t.Errorf("%s: %+v, %v, want an error about %q", c.block, h, err, c.want)
		}
	}
}
