package config

import (
	"strings"
	"testing"
)

const (
	liveAt    = `"url": "https://demo-app.example.com/", "commit": {"path": "/version.json", "field": "commit"}`
	liveSmoke = `"smoke": ["node", "scripts/smoke.mjs"]`
)

// liveOf loads a project with this live block: the file itself always loads,
// so a stop and a halt have their root whatever the block is.
func liveOf(t *testing.T, publish, block string) (*LaneLive, error) {
	t.Helper()
	l, err := decodeLane([]byte(`{"root": "/lane", "projects": {"demo-app": {"repo": "/code/demo-app"` + publish + block + `}}}`))
	if err != nil || !l.Has("demo-app") || l.Root != "/lane" {
		t.Fatalf("lane.json with %s: %v", block, err)
	}
	l.home = companyHome(t, aCompany)
	return l.Live("demo-app")
}

func TestLaneLive(t *testing.T) {
	const publish = `, "publish": "https://github.com/alice/demo-app"`
	for _, none := range []string{"", `, "live": null`} {
		if v, err := liveOf(t, publish, none); v != nil || err != nil {
			t.Errorf("with no block (%s): %+v, %v", none, v, err)
		}
	}
	v, err := liveOf(t, publish, `, "live": {`+liveAt+`, `+liveSmoke+`}`)
	if err != nil {
		t.Fatal(err)
	}
	if v.Host() != "demo-app.example.com" || v.Commit.Path != "/version.json" || v.ArriveMinutes != 15 || len(v.Smoke) != 2 {
		t.Errorf("%+v", v)
	}
	v, err = liveOf(t, publish, `, "live": {`+liveAt+`, "arrive_minutes": 30, "requests": [{"path": "/healthz", "status": 200, "fields": {"a.b": "ok", "n": 2, "up": true}}, {"method": "HEAD", "path": "/", "status": 308}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if v.ArriveMinutes != 30 || len(v.Requests) != 2 || v.Requests[0].Method != "GET" || v.Requests[0].Fields["n"] != 2.0 {
		t.Errorf("%+v", v)
	}

	url := func(u string) string { return strings.Replace(liveAt, "https://demo-app.example.com/", u, 1) }
	req := func(r string) string { return liveAt + `, "requests": [` + r + `]` }
	for block, want := range map[string]string{
		`"planted"`: "want an object",
		`{` + url("https://alice:planted@demo-app.example.com/") + `, ` + liveSmoke + `}`:                   "url: ",
		`{` + url("https://demo-app.example.com/?t=planted") + `, ` + liveSmoke + `}`:                       "url: ",
		`{` + url("https://demo-app.example.com/#planted") + `, ` + liveSmoke + `}`:                         "url: ",
		`{` + url("https://demo-app.example.com:444/") + `, ` + liveSmoke + `}`:                             "url: ",
		`{` + url("http://demo-app.example.com/") + `, ` + liveSmoke + `}`:                                  "url: ",
		`{` + url("https://127.0.0.1/") + `, ` + liveSmoke + `}`:                                            "url: ",
		`{` + url("https://localhost/") + `, ` + liveSmoke + `}`:                                            "url: ",
		`{` + url("https://demo-app.example.com") + `, ` + liveSmoke + `}`:                                  "url: ",
		`{` + strings.Replace(liveAt, "/version.json", "//other.example.com/v", 1) + `, ` + liveSmoke + `}`: "commit.path: ",
		`{` + strings.Replace(liveAt, "/version.json", "/v?t=planted", 1) + `, ` + liveSmoke + `}`:          "commit.path: ",
		`{` + strings.Replace(liveAt, `"field": "commit"`, `"field": ""`, 1) + `, ` + liveSmoke + `}`:       "commit.field: ",
		`{` + liveAt + `}`:                                                                            "exactly one of",
		`{` + liveAt + `, "smoke": []}`:                                                               "exactly one of",
		`{` + liveAt + `, "smoke": ["-e"]}`:                                                           "smoke: word 1",
		`{` + liveAt + `, "smoke": ["node", "a\nb"]}`:                                                 "smoke: word 2",
		`{` + liveAt + `, ` + liveSmoke + `, "arrive_minutes": 61}`:                                   "arrive_minutes",
		`{` + liveAt + `, ` + liveSmoke + `, "headers": {"authorization": "planted"}}`:                `unknown field "headers"`,
		`{` + liveAt + `, ` + liveSmoke + `, "requests": [{"path": "/", "status": 200}]}`:             "exactly one of",
		`{` + req(`{"method": "POST", "path": "/", "status": 200}`) + `}`:                             "only GET and HEAD",
		`{` + req(`{"path": "/?t=planted", "status": 200}`) + `}`:                                     "requests[0].path",
		`{` + req(`{"path": "/"}`) + `}`:                                                              "requests[0].status",
		`{` + req(`{"path": "/", "status": 200, "body": "planted"}`) + `}`:                            `unknown field "body"`,
		`{` + req(`{"method": "HEAD", "path": "/", "status": 200, "fields": {"a": 1}}`) + `}`:         "a HEAD has no body",
		`{` + req(`{"path": "/", "status": 200, "fields": {"a": ["planted"]}}`) + `}`:                 "fields.a: want a string",
		`{` + req(strings.TrimSuffix(strings.Repeat(`{"path": "/", "status": 200},`, 21), ",")) + `}`: "at most 20",
	} {
		if v, err := liveOf(t, publish, `, "live": `+block); v != nil || err == nil || !strings.Contains(err.Error(), "projects.demo-app.live: ") || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "planted") {
			t.Errorf("%s: %v, want %q", block, err, want)
		}
	}
	if _, err := liveOf(t, "", `, "live": {`+liveAt+`, `+liveSmoke+`}`); err == nil || !strings.Contains(err.Error(), "without a publish address") {
		t.Errorf("live with no publish: %v", err)
	}
	if _, err := liveOf(t, `, "publish": "https://github.com/alice/other"`, `, "live": {`+liveAt+`, `+liveSmoke+`}`); err == nil || !strings.Contains(err.Error(), ".publish: ") {
		t.Errorf("live with a bad publish: %v", err)
	}
}
