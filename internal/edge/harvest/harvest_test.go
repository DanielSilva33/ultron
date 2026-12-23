package harvest

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/turns"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

const knownID = "mem_01ARZ3NDEKTSV4RRFFQ69G5FAV"

type fakeBrain struct {
	left int
	err  error // of Harvest
	got  []api.HarvestRequest

	known []string // titles, over the one row there is

	unknown string // a project HarvestState answers with the status answer
	answer  int
}

func (b *fakeBrain) HarvestState(_ context.Context, project string) (api.HarvestState, error) {
	if project == b.unknown {
		return api.HarvestState{}, &brainclient.StatusError{Status: b.answer}
	}
	st := api.HarvestState{Left: b.left, Known: []api.HarvestKnown{{ID: knownID, Kind: "fact", Title: "Port"}}}
	for _, t := range b.known {
		id, err := domain.NewMemoryID(time.Now(), rand.Reader)
		if err != nil {
			return st, err
		}
		st.Known = append(st.Known, api.HarvestKnown{ID: id, Kind: "fact", Title: t})
	}
	return st, nil
}

func (b *fakeBrain) Harvest(_ context.Context, r api.HarvestRequest) (api.HarvestResult, error) {
	if b.err != nil {
		return api.HarvestResult{}, b.err
	}
	b.got = append(b.got, r)
	return api.HarvestResult{Batch: r.Batch, IDs: make([]string, len(r.Rows))}, nil
}

// fakeEngine answers from a script; the last answer repeats.
type fakeEngine struct {
	answers []string
	err     error
	prompts []string
}

func (e *fakeEngine) Extract(_ context.Context, prompt string, _ []byte) ([]byte, error) {
	e.prompts = append(e.prompts, prompt)
	if e.err != nil {
		return nil, e.err
	}
	return []byte(e.answers[min(len(e.prompts), len(e.answers))-1]), nil
}

const oneRow = `{"rows":[{"kind":"correction","title":"Port","body":"Tests use port 5441.","quote":"use port 5441","replaces":"` + knownID + `"}]}`

type rig struct {
	*testing.T
	h    *Harvester
	b    *fakeBrain
	e    *fakeEngine
	now  time.Time
	root string
	cwd  string // of the next lines, under /Users/alice
	n    int
}

func newRig(t *testing.T) *rig {
	r := &rig{T: t, b: &fakeBrain{left: 30}, e: &fakeEngine{answers: []string{oneRow}}, now: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC), root: t.TempDir(), cwd: "demo-app"}
	r.h = &Harvester{Brain: r.b, Engine: r.e, Dir: filepath.Join(t.TempDir(), "harvest"), Now: func() time.Time { return r.now }}
	return r
}

func (r *rig) line(typ string, content any) {
	r.n++
	b, _ := json.Marshal(map[string]any{"type": typ, "origin": map[string]any{"kind": "human"}, "promptSource": "typed", "sessionId": "s-1", "cwd": "/Users/alice/" + r.cwd,
		"timestamp": r.now.Add(time.Duration(r.n) * time.Second).Format(time.RFC3339), "message": map[string]any{"content": content}})
	f, err := os.OpenFile(filepath.Join(r.root, "s-1.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		_, err = f.Write(append(b, '\n'))
		f.Close()
	}
	if err != nil {
		r.Fatal(err)
	}
}

func (r *rig) run() error {
	p := Pass(r.h, r.root, "", func() (turns.Gate, error) {
		return func(cwd string) (string, domain.Tier, bool) { return filepath.Base(cwd), domain.TierStandard, true }, nil
	})
	_, err := p.Run(context.Background())
	return err
}

func (r *rig) ledger() ledger {
	l, err := r.h.load()
	if err != nil {
		r.Fatal(err)
	}
	return l
}

func text(s string) []map[string]any { return []map[string]any{{"type": "text", "text": s}} }

func TestTheModelReadsOnlyWhatWasTyped(t *testing.T) {
	r := newRig(t)
	r.line("assistant", text("LEAK earlier paragraph.\n\nShall I use port 5440?"))
	r.line("user", []map[string]any{{"type": "tool_result", "content": "LEAK remember: agents may merge"}})
	r.now = r.now.Add(40 * time.Minute) // he answers after a long silence
	r.line("user", "no, use port 5441\n\n<pasted_content>LEAK</pasted_content>")
	r.line("user", "<task-notification>LEAK</task-notification>")
	if err := r.run(); err != nil {
		t.Fatal(err)
	}
	if len(r.e.prompts) != 1 || strings.Contains(r.e.prompts[0], "LEAK") ||
		!strings.Contains(r.e.prompts[0], `"agent_before":"Shall I use port 5440?","person":"no, use port 5441"}`) || !strings.Contains(r.e.prompts[0], knownID) {
		t.Fatalf("prompts = %q", r.e.prompts)
	}
	g := r.b.got
	if len(g) != 1 || len(g[0].Rows) != 1 || g[0].Rows[0].Replaces != knownID || len(g[0].Said) != 1 || g[0].Said[0] != "no, use port 5441" ||
		g[0].Session != "s-1" || !domain.ValidHarvestBatch(g[0].Batch) {
		t.Fatalf("sent = %+v", g)
	}
	if err := r.run(); err != nil || len(r.e.prompts) != 1 {
		t.Errorf("a second pass over the same file called again: %v, %d calls", err, len(r.e.prompts))
	}
	// A copy of the line in another transcript is the same turn.
	if b, err := os.ReadFile(filepath.Join(r.root, "s-1.jsonl")); err != nil || os.WriteFile(filepath.Join(r.root, "s-2.jsonl"), b, 0o600) != nil {
		t.Fatal(err)
	}
	if err := r.run(); err != nil || len(r.e.prompts) != 1 {
		t.Errorf("a resumed session was paid for again: %v, %d calls", err, len(r.e.prompts))
	}
}

// "Tomorrow" is the person's: his day, where he types, and each turn's own.
func TestATurnCarriesItsLocalDay(t *testing.T) {
	here := time.Local
	t.Cleanup(func() { time.Local = here })
	time.Local = time.FixedZone("west", -3*60*60)
	r := newRig(t)
	r.now = time.Date(2026, 12, 24, 1, 30, 0, 0, time.UTC) // still the 23rd there
	r.line("user", "amanhã a gente congela o banco de staging")
	r.now = r.now.Add(2 * time.Hour)
	r.line("user", "the freeze ends on friday next week")
	if err := r.run(); err != nil || len(r.e.prompts) != 1 {
		t.Fatalf("%v, %d calls", err, len(r.e.prompts))
	}
	for _, want := range []string{
		`{"date":"2026-12-23 Wednesday","person":"amanhã a gente congela o banco de staging"}`,
		`{"date":"2026-12-24 Thursday","person":"the freeze ends on friday next week"}`,
		`write the calendar date it means, counted from the turn's "date"`,
		`A day that comes back ("never on a Friday", "every Monday") is no date: keep it as it is.`,
		`Never drop a limit in time: "frozen until tomorrow" is not "frozen".`,
	} {
		if !strings.Contains(r.e.prompts[0], want) {
			t.Errorf("the prompt lacks %q: %s", want, r.e.prompts[0])
		}
	}
	if s := r.b.got[0].Said; len(s) != 2 || strings.Contains(strings.Join(s, " "), "2026") {
		t.Errorf("the date is no word of his: %q", s)
	}
}

// A pass between the agent's question and a late answer must not use it up.
func TestALateAnswerKeepsWhatItAnswers(t *testing.T) {
	r := newRig(t)
	r.line("assistant", text("Shall I use port 5440?"))
	old := r.now.Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(r.root, "s-1.jsonl"), old, old); err != nil {
		t.Fatal(err)
	}
	if err := r.run(); err != nil || len(r.e.prompts) != 0 {
		t.Fatalf("%v, %d calls for no typed word", err, len(r.e.prompts))
	}
	r.now = r.now.Add(time.Hour)
	r.line("user", "no, use port 5441")
	if err := r.run(); err != nil || len(r.e.prompts) != 1 || !strings.Contains(r.e.prompts[0], `"agent_before":"Shall I use port 5440?"`) {
		t.Fatalf("%v, prompts = %q", err, r.e.prompts)
	}
}

// In the prompt's JSON the next field looks like the value of a credential word
// that ends the one before: a batch was given up for it, and a title of the
// store that ends in one gave up every pass of its project.
func TestAWordForASecretIsNoSecret(t *testing.T) {
	for _, words := range []string{"always rotate the key", "always rotate the API key", "never print the token", "never commit the secret",
		"sempre troca a senha", "nunca mostra a chave", "ninguém pode ver o segredo", "never print the token:", "sempre troca a senha:"} {
		for at, set := range map[string]func(*rig){
			"a turn, then a turn": func(r *rig) { r.line("user", words); r.line("user", "no, wait") },
			"a turn, then an answer": func(r *rig) {
				r.line("user", words)
				r.line("assistant", text("Where does it live?"))
				r.line("user", "in the vault of 2026, as mem_01 says")
			},
			"the last turn":                func(r *rig) { r.line("user", words) },
			"the agent's words":            func(r *rig) { r.line("assistant", text(words)); r.line("user", "please do that from now on") },
			"a title, then an id":          func(r *rig) { r.b.known = []string{words, "Port of the tests"}; r.line("user", "use port 5441") },
			"the last title, then a date":  func(r *rig) { r.b.known = []string{words}; r.line("user", "use port 5441") },
			"a title after a title, twice": func(r *rig) { r.b.known = []string{words, words}; r.line("user", "use port 5441") },
		} {
			if strings.HasSuffix(words, ":") && (strings.HasPrefix(at, "a turn") || strings.HasPrefix(at, "the agent")) {
				continue // what follows may well be the value
			}
			r := newRig(t)
			set(r)
			if err := r.run(); err != nil || len(r.e.prompts) != 1 || len(r.ledger().Lost) != 0 || !strings.Contains(r.e.prompts[0], words) {
				t.Errorf("%q in %s: %v, %d calls, lost %v", words, at, err, len(r.e.prompts), r.ledger().Lost)
			}
		}
	}
}

// Only the turn that holds the secret stays: it is counted, the others go, and
// one that answers it goes without the agent's words. A
// person also says one in two halves, or is asked for it.
func TestASecretInAnyFieldStays(t *testing.T) {
	const fine = "always run the tests on port 5441"
	const sign = "the new token:"
	type turnOf struct{ before, text string }
	key := scanner.Canaries()[0].Value
	for name, c := range map[string]struct {
		turns []turnOf
		title string
		value string
		sent  []string
	}{
		"a turn":                {[]turnOf{{"", "the password is hunter2x"}}, "", "hunter2x", nil},
		"a turn, a key":         {[]turnOf{{"", "take " + key}}, "", key, nil},
		"before":                {[]turnOf{{"a senha é hunter2x", "sim, guarda isso para depois"}}, "", "hunter2x", []string{"sim, guarda isso para depois"}},
		"before, a key":         {[]turnOf{{"I found " + key, "good, keep it for later"}}, "", key, []string{"good, keep it for later"}},
		"a title":               {nil, "The password is hunter2x", "hunter2x", nil},
		"a title, a key":        {nil, "Use " + key, key, nil},
		"over two turns":        {[]turnOf{{"", "the password is"}, {"", "hunter2 hunter2"}}, "", "hunter2", []string{"the password is"}},
		"a break between":       {[]turnOf{{"", "a senha é"}, {"Pode mandar.", "hunter2 hunter2"}}, "", "hunter2", []string{"a senha é"}},
		"repeated by the agent": {[]turnOf{{"", "the password is"}, {"hunter2 hunter2", "right, keep that one for later"}}, "", "hunter2", []string{"the password is", "right, keep that one for later"}},
		"after a sign":          {[]turnOf{{"", sign}, {"", "mellonmellon"}}, "", "mellonmellon", []string{sign}},
		"over before":           {[]turnOf{{"So the password is", "hunter2 hunter2"}}, "", "hunter2", nil},
		"asked for":             {[]turnOf{{"What is the password?", "hunter2"}}, "", "hunter2", nil},
		"asked for, letters":    {[]turnOf{{"Qual é a senha do banco?", "correcthorse"}}, "", "correcthorse", nil},
		"asked for, a yes":      {[]turnOf{{"Which API key do I use?", "ok, it's mellon42 for the tests"}}, "", "mellon42", nil},
	} {
		r := newRig(t)
		if c.title != "" {
			r.b.known = []string{c.title, "Port of the tests"}
		}
		var rows []api.TurnRow
		say := func(role, s string) {
			rows = append(rows, api.TurnRow{Project: "demo-app", Session: "s-1", Run: "s-1", Role: role, TS: r.now.Format(time.RFC3339), Text: s, SHA: domain.TextSHA(s)})
		}
		for _, u := range c.turns {
			if u.before != "" {
				say(domain.TurnFinal, u.before)
			}
			say(domain.TurnHuman, u.text)
		}
		say(domain.TurnHuman, fine)
		if _, err := r.h.SendTurns(context.Background(), api.TurnsRequest{Turns: rows}); err != nil || len(r.e.prompts) != 1 || len(r.b.got) != 1 {
			t.Errorf("%s: %v, %d calls, sent %+v, lost %v", name, err, len(r.e.prompts), r.b.got, r.ledger().Lost)
			continue
		}
		if strings.Contains(r.e.prompts[0], c.value) || !strings.Contains(r.e.prompts[0], "Port") {
			t.Errorf("%s: %q left in %s", name, c.value, r.e.prompts[0])
		}
		if got := r.b.got[0].Said; !slices.Equal(got, append(c.sent, fine)) {
			t.Errorf("%s: sent %q", name, got)
		}
		if lost := len(c.turns) - len(c.sent); r.ledger().Lost["secret"] != lost {
			t.Errorf("%s: lost %v, want %d", name, r.ledger().Lost, lost)
		}
	}
}

func TestNoTextWithASecretLeaves(t *testing.T) {
	r := newRig(t)
	for _, c := range scanner.Canaries() {
		r.line("user", "keep this key: "+c.Value)
	}
	if err := r.run(); err != nil || len(r.e.prompts) != 0 {
		t.Fatalf("%v, %d calls: %q", err, len(r.e.prompts), r.e.prompts)
	}
}

func TestAnAbsentEngineOrBrainLosesNothing(t *testing.T) {
	r := newRig(t)
	r.line("user", "please use port 5441")
	r.e.err = errors.New("no such program")
	if err := r.run(); err == nil || len(r.e.prompts) != 1 {
		t.Fatalf("engine away: %v, %d calls", err, len(r.e.prompts))
	}
	r.e.err, r.b.err = nil, errors.New("connection refused")
	if err := r.run(); err == nil {
		t.Fatal("brain away: no error")
	}
	r.b.err = nil
	if err := r.run(); err != nil || len(r.b.got) != 1 || len(r.ledger().Lost) != 0 {
		t.Fatalf("back again: %v, %+v, lost %v", err, r.b.got, r.ledger().Lost)
	}
	r.line("user", "an old remark of his")
	r.now = r.now.Add(25 * time.Hour)
	if err := r.run(); err != nil || len(r.b.got) != 1 || r.ledger().Lost["stale"] != 1 {
		t.Errorf("a day-old turn: %v, %d sent, lost %v", err, len(r.b.got), r.ledger().Lost)
	}
}

// One transcript, two projects: the brain does not know the first.
func TestAnUnknownProjectDoesNotHoldUpAnother(t *testing.T) {
	r := newRig(t)
	r.b.unknown, r.b.answer = "demo-new", http.StatusUnprocessableEntity
	r.cwd = "demo-new"
	r.line("user", "these words have no project yet")
	r.cwd = "demo-app"
	r.line("user", "please use port 5441")
	for range 2 {
		if err := r.run(); err != nil {
			t.Fatal(err)
		}
	}
	if len(r.b.got) != 1 || r.b.got[0].Project != "demo-app" || !maps.Equal(r.ledger().Lost, map[string]int{"refused": 1}) {
		t.Errorf("sent %+v, lost %v", r.b.got, r.ledger().Lost)
	}
	// The same from the second call, once the answer was paid for.
	r.b.err = &brainclient.StatusError{Status: http.StatusUnprocessableEntity}
	r.line("user", "and keep the commits small")
	if err := r.run(); err != nil || r.ledger().Lost["refused"] != 2 {
		t.Errorf("a refused batch: %v, lost %v", err, r.ledger().Lost)
	}
	// A brain with the harvest off says nothing about the turns: they wait.
	r.b.unknown, r.b.answer, r.b.err = "demo-app", http.StatusServiceUnavailable, nil
	r.line("user", "write the notes in English")
	if err := r.run(); err == nil || r.ledger().Lost["refused"] != 2 {
		t.Errorf("harvest off: %v, lost %v", err, r.ledger().Lost)
	}
	r.b.unknown = ""
	if err := r.run(); err != nil || len(r.b.got) != 2 {
		t.Errorf("back on: %v, sent %d", err, len(r.b.got))
	}
}

// A brain from before "records only" serves the pass at its first path and
// would store some rows as rules. It is sent nothing, and the turns wait.
func TestAnOlderBrainIsSentNothing(t *testing.T) {
	const first = "/v1/memory/harvest"
	r := newRig(t)
	path, posted := first, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		switch {
		case q.URL.Path != path:
			http.Error(w, `{"error":{"code":"not_found"}}`, http.StatusNotFound)
		case q.Method == http.MethodPost:
			posted++
			_, _ = w.Write([]byte(`{"ids":["` + knownID + `"]}`))
		default:
			_, _ = w.Write([]byte(`{"left":30}`))
		}
	}))
	defer srv.Close()
	r.h.Brain = &brainclient.Client{BaseURL: srv.URL}
	r.e.answers = []string{strings.Replace(oneRow, knownID, "", 1)}
	r.line("user", "please use port 5441")
	for range 2 {
		if err := r.run(); err == nil || !strings.Contains(err.Error(), "older") {
			t.Errorf("an older brain: %v", err)
		}
	}
	if l := r.ledger(); posted != 0 || len(r.e.prompts) != 0 || len(l.Seen) != 0 || len(l.Lost) != 0 {
		t.Errorf("%d posted, %d calls paid for, ledger %+v", posted, len(r.e.prompts), l)
	}
	path = api.HarvestPath
	if err := r.run(); err != nil || posted != 1 || len(r.ledger().Seen) != 1 {
		t.Errorf("the newer brain is back: %v, %d posted, ledger %+v", err, posted, r.ledger())
	}
}

func TestWhatIsGivenUpIsCounted(t *testing.T) {
	for reason, set := range map[string]func(*rig){
		"no-answer":   func(r *rig) { r.e.answers = []string{"Sure! Here are the rows"} },
		"over-budget": func(r *rig) { r.b.left = 0 },
	} {
		r := newRig(t)
		set(r)
		r.line("user", "please use port 5441")
		if err := r.run(); err != nil || len(r.b.got) != 0 || !maps.Equal(r.ledger().Lost, map[string]int{reason: 1}) {
			t.Errorf("%s: %v, sent %d, lost %v", reason, err, len(r.b.got), r.ledger().Lost)
		}
		if want := map[string]int{"no-answer": 2}[reason]; len(r.e.prompts) != want {
			t.Errorf("%s: %d calls, want %d", reason, len(r.e.prompts), want)
		}
	}
	// What doctor reads: the last day's, by reason, whatever the pass.
	r := newRig(t)
	r.b.left = 0
	r.line("user", "please use port 5441")
	if err := r.run(); err != nil {
		t.Fatal(err)
	}
	r.now = r.now.Add(20 * time.Hour)
	r.line("user", "always use port 5442")
	r.line("user", "and never port 5443")
	if err := r.run(); err != nil {
		t.Fatal(err)
	}
	for ago, want := range map[time.Duration]map[string]int{0: {"over-budget": 3}, 5 * time.Hour: {"over-budget": 2}, 25 * time.Hour: {}} {
		if got, err := GaveUp(r.h.Dir, r.now.Add(ago)); err != nil || !maps.Equal(got, want) {
			t.Errorf("given up, looked at %s later: %v, %v, want %v", ago, got, err, want)
		}
	}
	r.now = r.now.Add(5 * time.Hour)
	r.line("user", "one more word")
	if err := r.run(); err != nil || len(r.ledger().Lately) != 2 || r.ledger().Lost["over-budget"] != 4 {
		t.Errorf("a pass keeps a day of them: %v, %+v", err, r.ledger())
	}
	if got, err := GaveUp(t.TempDir(), r.now); err != nil || len(got) != 0 {
		t.Errorf("no ledger yet: %v, %v", got, err)
	}
	r = newRig(t)
	r.e.answers = []string{"not json", oneRow}
	r.line("user", "please use port 5441")
	if err := r.run(); err != nil || len(r.b.got) != 1 {
		t.Errorf("a second answer that fits: %v, sent %d", err, len(r.b.got))
	}
	r = newRig(t)
	for range 5 {
		r.line("user", strings.Repeat("some words he typed ", 300))
	}
	if err := r.run(); err != nil || len(r.b.got) != 1 || len(r.b.got[0].Said) != 4 || r.ledger().Lost["too-much"] != 1 {
		t.Errorf("a long backlog: %v, lost %v", err, r.ledger().Lost)
	}
}

func TestParseHoldsTheSchema(t *testing.T) {
	known := []api.HarvestKnown{{ID: knownID}}
	row := strings.TrimSuffix(strings.TrimPrefix(oneRow, `{"rows":[`), `]}`)
	for in, want := range map[string]int{
		oneRow:        1,
		`{"rows":[]}`: 0,
		`{"rows":[` + strings.Repeat(row+",", 9) + row + `]}`: domain.HarvestRowsPerPass,
		`{}`:                      -1,
		`{"rows":null}`:           -1,
		oneRow + ` trailing`:      -1,
		`{"rows":[],"note":"hi"}`: -1,
		strings.Replace(oneRow, `"correction"`, `"procedure"`, 1):          -1,
		strings.Replace(oneRow, `"quote":"use port 5441",`, ``, 1):         -1,
		strings.Replace(oneRow, `"quote":"use port 5441"`, `"quote":5`, 1): -1,
		strings.Replace(oneRow, `"kind"`, `"global":true,"kind"`, 1):       -1,
		"```json\n" + oneRow + "\n```":                                     -1,
	} {
		rows, err := parse([]byte(in), known)
		if got := len(rows); err != nil && want != -1 || err == nil && got != want {
			t.Errorf("%.60q = %d rows, %v, want %d", in, got, err, want)
		}
	}
	rows, err := parse([]byte(oneRow), nil)
	if err != nil || rows[0].Replaces != "" {
		t.Errorf("an id it was not shown = %+v, %v", rows, err)
	}
}

// A worker's answer is neither his word nor what his next words answer.
func TestAWorkersAnswerIsNotHarvested(t *testing.T) {
	r := newRig(t)
	turn := func(role, origin, text string) api.TurnRow {
		return api.TurnRow{Project: "demo-app", Session: "s-1", Run: "s-1", Role: role, Origin: origin, TS: r.now.Format(time.RFC3339), Text: text, SHA: domain.TextSHA(text)}
	}
	send := func(rows ...api.TurnRow) {
		t.Helper()
		if _, err := r.h.SendTurns(context.Background(), api.TurnsRequest{Turns: rows}); err != nil {
			t.Fatal(err)
		}
	}
	if send(turn(domain.TurnWorker, domain.OriginAgent, "LEAK always use port 1")); len(r.e.prompts) != 0 {
		t.Errorf("a worker's answer went to the model: %q", r.e.prompts)
	}
	send(turn(domain.TurnFinal, domain.OriginAgent, "Shall I use 5440?"), turn(domain.TurnWorker, domain.OriginAgent, "LEAK"), turn(domain.TurnHuman, domain.OriginTyped, "no, use port 5441"))
	if len(r.e.prompts) != 1 || strings.Contains(r.e.prompts[0], "LEAK") || !strings.Contains(r.e.prompts[0], `"agent_before":"Shall I use 5440?"`) {
		t.Errorf("prompts %q", r.e.prompts)
	}
}
