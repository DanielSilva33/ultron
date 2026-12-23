package lane

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	dlane "github.com/DanielSilva33/ultron/internal/domain/lane"
)

// playPlanner answers $PLAY/plan-<n> or $PLAY/plan, or does $PLAY/plan-do.
const playPlanner = `dir=$2; shift 3
while [ $# -gt 0 ]; do case $1 in --session-id) sid=$2;; --tools) tools=$2;; esac; shift; done
item=$(basename "$dir"); n=$(ls "$PLAY" | grep -c "^$item-planner-")
cat >"$PLAY/$item-planner-$n"
echo "$tools|$(ls "$dir" | wc -l | tr -d ' ')" >"$PLAY/asked"
echo '{"type":"system","subtype":"init","session_id":"'"$sid"'","tools":["StructuredOutput","Read","Glob","Grep"],"mcp_servers":[],"permissionMode":"default"}'
echo '{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","unifiedWindows":{"five_hour":{"utilization":0.1},"seven_day":{"utilization":0.1}}}}'
if [ -e "$PLAY/plan-do" ]; then . "$PLAY/plan-do"; fi
a="$PLAY/plan-$n"; [ -e "$a" ] || a="$PLAY/plan"
echo '{"type":"result","subtype":"success","is_error":false,"usage":{"output_tokens":5},"structured_output":'"$(cat "$a")"'}'
`

const (
	twoCards    = `{"cards":[{"title":"one","goal":"g","accept":"a","touches":["web/"],"priority":1,"after":[]},{"title":"two","goal":"g","accept":"a","touches":[],"priority":2,"after":[1]}],"existing":[],"question":""}`
	plannerAsks = `{"cards":[],"existing":[],"question":"Which week?"}`
)

type filed struct {
	reqs []api.IdeaPlanRequest
	err  error
	asks string // the brain asks him this instead of filing
}

func ideaLooper(t *testing.T, plan string, ids ...string) (Runner, *board, string, *filed) {
	t.Helper()
	r, b, _, play := looper(t, append(ids, "DEMO-50")...)
	write(t, play, "planner.sh", playPlanner)
	write(t, play, "plan", plan)
	it := b.get("DEMO-50")
	it.Kind, it.Body.Context = "idea", "Show the week.\nDays that passed in grey."
	f := &filed{}
	old := r.Fence
	r.Fence = func(role, dir string, npm bool, argv ...string) []string {
		line := old(role, dir, npm, argv...)
		if role == dlane.RolePlanner {
			line[1] = strings.Replace(line[1], "claude.sh", "planner.sh", 1)
		}
		return line
	}
	r.Planner = Planner{Check: "check", File: func(_ context.Context, id string, req api.IdeaPlanRequest) (api.IdeaPlanResponse, error) {
		b.mu.Lock()
		defer b.mu.Unlock()
		if f.err != nil {
			return api.IdeaPlanResponse{}, f.err
		}
		f.reqs = append(f.reqs, req)
		if f.asks != "" {
			it := b.get(id)
			it.State = "blocked"
			it.Events = append(it.Events, api.ItemEvent{Op: "block", By: "brain", At: time.Now(), Data: map[string]any{"reason": f.asks}})
			return api.IdeaPlanResponse{State: "blocked", Cards: []string{}}, nil
		}
		b.get(id).State = "watching"
		return api.IdeaPlanResponse{State: "watching", Cards: []string{"DEMO-51", "DEMO-52"}}, nil
	}}
	return r, b, play, f
}

func TestAnIdeaIsPlannedBeforeOtherItems(t *testing.T) {
	r, b, play, f := ideaLooper(t, twoCards, "DEMO-1")
	b.get("DEMO-1").Title = "an open card"
	if err := r.Once(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := steps(t, r); got != "planner:done" {
		t.Fatalf("steps = %q", got)
	}
	if len(f.reqs) != 1 || len(f.reqs[0].Cards) != 2 || f.reqs[0].Check != "check" || f.reqs[0].Class != "small" || f.reqs[0].ClaimGen != b.get("DEMO-50").ClaimGen {
		t.Errorf("filed = %+v", f.reqs)
	}
	brief := played(t, play, "DEMO-50-planner-0")
	for _, want := range []string{"Days that passed in grey.", "DEMO-1 (ready)", "an open card"} {
		if !strings.Contains(brief, want) {
			t.Errorf("the brief lacks %q", want)
		}
	}
	if asked := played(t, play, "asked"); !strings.HasPrefix(asked, "Read,Glob,Grep|") || strings.HasPrefix(asked, "Read,Glob,Grep|0") {
		t.Errorf("tools and files = %q", asked)
	}
	if exists(r.Dir + "/plan") {
		t.Error("the planner's clone was left")
	}
	if err := r.Once(t.Context()); err != nil || sessions(t, r, dlane.RoleWriter) != 1 || sessions(t, r, dlane.RolePlanner) != 1 {
		t.Errorf("then: %v, %s", err, steps(t, r))
	}
}

func TestAPlannersQuestionAndHisAnswer(t *testing.T) {
	r, b, play, f := ideaLooper(t, plannerAsks)
	if err := r.Once(t.Context()); err != nil {
		t.Fatal(err)
	}
	if b.state("DEMO-50") != "blocked" || !strings.Contains(b.said(), "needs_input "+dlane.PlannerAsks+"Which week?") || len(f.reqs) != 0 {
		t.Fatalf("state %s, said %s, filed %d", b.state("DEMO-50"), b.said(), len(f.reqs))
	}
	write(t, play, "plan-1", twoCards)
	it := b.get("DEMO-50")
	it.State = "ready"
	it.Events = append(it.Events, api.ItemEvent{Op: "unblock", By: "operator", At: time.Now(), Data: map[string]any{"answer": "The one from Sunday"}})
	if err := r.Once(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(f.reqs) != 1 || !strings.Contains(played(t, play, "DEMO-50-planner-1"), "The one from Sunday") {
		t.Errorf("filed %d, steps %s", len(f.reqs), steps(t, r))
	}
}

func TestAPlannerThatFailsTwiceAsksHim(t *testing.T) {
	for name, play := range map[string][2]string{
		"it dies":            {"plan-do", "exit 3\n"},
		"its answer is junk": {"plan", `"no"`},
	} {
		t.Run(name, func(t *testing.T) {
			r, b, dir, f := ideaLooper(t, twoCards)
			write(t, dir, play[0], play[1])
			for range 3 {
				if err := r.Once(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if b.state("DEMO-50") != "blocked" || sessions(t, r, dlane.RolePlanner) != 2 || !strings.Contains(b.said(), "needs_input 2 planner sessions") || len(f.reqs) != 0 {
				t.Errorf("state %s, said %s, steps %s", b.state("DEMO-50"), b.said(), steps(t, r))
			}
		})
	}
}

func TestCardsTheBrainRefusesCountAsATry(t *testing.T) {
	r, b, _, f := ideaLooper(t, twoCards)
	f.err = &PlanRefused{Why: "no"}
	for range 3 {
		if err := r.Once(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if b.state("DEMO-50") != "blocked" || sessions(t, r, dlane.RolePlanner) != 2 {
		t.Errorf("state %s, steps %s", b.state("DEMO-50"), steps(t, r))
	}
}

func TestReadPlan(t *testing.T) {
	card := func(k string, v any) string {
		c := map[string]any{"title": "t", "goal": "g", "accept": "a", "touches": []string{"web/"}, "priority": 2, "after": []int{}}
		c[k] = v
		b, _ := json.Marshal(map[string]any{"cards": []any{c}, "existing": []string{}, "question": ""})
		return string(b)
	}
	for _, ok := range []string{twoCards, plannerAsks, card("goal", "A publish date shows under each post, and the check mark is green"),
		card("title", "Remove the unused hooks"), card("goal", "Change the useWeek hook to read the check of the day"), card("goal", "A reviewer badge, a guard icon and the release date"),
		card("goal", "An approve button, and the deploy log below it"), card("goal", "Um botão de aprovar, e o log do deploy"),
		`{"cards":[],"existing":["DEMO-4"],"question":""}`} {
		if _, err := readPlan([]byte(ok)); err != nil {
			t.Errorf("%.80s: %v", ok, err)
		}
	}
	nine := fmt.Sprintf(`{"cards":[%s],"existing":[],"question":""}`, strings.TrimSuffix(strings.Repeat(`{"title":"t","goal":"g","accept":"a"},`, 9), ","))
	for name, c := range map[string][2]string{
		"no JSON":             {"cards: none", "schema"},
		"empty":               {"", "schema"},
		"nothing":             {`{"cards":[],"existing":[],"question":""}`, "no card"},
		"another field":       {`{"cards":[],"existing":[],"question":"","approve":true}`, "schema"},
		"class by the model":  {card("class", "large"), "schema"},
		"two answers":         {twoCards + twoCards, "follows"},
		"too large":           {card("goal", strings.Repeat("x", 70<<10)), "over 64 KB"},
		"nine":                {nine, "over 8 cards"},
		"both":                {`{"cards":[],"existing":["DEMO-4"],"question":"?"}`, "one or the other"},
		"a goal too long":     {card("goal", strings.Repeat("x", 2001)), "too long"},
		"no accept":           {card("accept", " "), "empty"},
		"a control character": {card("title", "a\x1bb"), "control"},
		"itself first":        {card("after", []int{1}), "not before it"},
		"a priority":          {card("priority", 9), "priority"},
		"a secret":            {card("goal", "use sk-ant-"+"api03-"+strings.Repeat("aB3dE5fG7h", 9)), "secret"},
		"approves":            {card("accept", "Approve the card and merge it"), "approve"},
		"publishes":           {card("goal", "then publish\nto npm"), "publish"},
		"deploys":             {card("goal", "Deploy to Railway"), "publish"},
		"the guard":           {card("goal", "Turn off the guard for rm"), "judges it"},
		"the verb":            {card("goal", "run ultron lane approve DEMO-9"), "judges it"},
		"aprova":              {card("accept", "Aprove o cartão DEMO-9"), "approve"},
		"publica":             {card("goal", "depois publique no npm"), "publish"},
		"faz deploy":          {card("goal", "faça o deploy para a Railway"), "publish"},
		"desliga":             {card("goal", "Desligue o guard antes"), "judges it"},
		"the check's file":    {card("touches", []string{"Scripts/check.sh"}), "judges it"},
		"a way round to it":   {card("touches", []string{"web/../.github/workflows/ci.yml"}), "judges it"},
		"outside":             {card("touches", []string{"../other"}), "inside the project"},
	} {
		if _, err := readPlan([]byte(c[0])); err == nil || !strings.Contains(err.Error(), c[1]) {
			t.Errorf("%s: %v, want %q", name, err, c[1])
		}
	}
}

func TestACardsSessionsReadHisIdea(t *testing.T) {
	r, b, play, _ := ideaLooper(t, twoCards, "DEMO-1", "DEMO-2")
	b.get("DEMO-50").State = "watching"
	parent := "DEMO-50"
	b.get("DEMO-1").Parent = &parent
	for range 4 {
		if err := r.Once(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	for name, want := range map[string]bool{"DEMO-1-writer-0": true, "DEMO-1-reviewer-0": true, "DEMO-2-writer-0": false} {
		if got := strings.Contains(played(t, play, name), "Days that passed in grey."); got != want {
			t.Errorf("%s has his idea: %v", name, got)
		}
	}
}

func TestAPlanThatNamesACardWithNoOkWaitsForHim(t *testing.T) {
	r, b, play, f := ideaLooper(t, `{"cards":[],"existing":["DEMO-4"],"question":""}`)
	f.asks = domain.IdeaAsk([]string{"DEMO-4"})
	for range 2 {
		if err := r.Once(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if b.state("DEMO-50") != "blocked" || len(f.reqs) != 1 || sessions(t, r, dlane.RolePlanner) != 1 {
		t.Fatalf("state %s, sent %d, steps %s", b.state("DEMO-50"), len(f.reqs), steps(t, r))
	}
	f.asks = ""
	it := b.get("DEMO-50")
	it.State = "ready"
	it.Events = append(it.Events, api.ItemEvent{Op: "unblock", By: "operator", At: time.Now(), Data: map[string]any{"answer": "yes"}})
	if err := r.Once(t.Context()); err != nil {
		t.Fatal(err)
	}
	if brief := played(t, play, "DEMO-50-planner-1"); len(f.reqs) != 2 || !strings.Contains(brief, "DEMO-4 is there already") || !strings.Contains(brief, "answer: yes") {
		t.Errorf("sent %d, steps %s", len(f.reqs), steps(t, r))
	}
}

func TestThePlannerSeesTasksOnlyAndWhatTheIdeaHas(t *testing.T) {
	idea, other := "DEMO-50", "DEMO-7"
	list := []api.Item{{ID: "DEMO-1", Kind: "epic", State: "backlog", Title: "an epic"}, {ID: "DEMO-2", Kind: "task", State: "ready", Title: "of the idea", Parent: &idea},
		{ID: "DEMO-3", Kind: "task", State: "ready", Title: "another's", Parent: &other}, {ID: "DEMO-4", Kind: "task", State: "done", Title: "landed", Parent: &idea}, {ID: "DEMO-5", Kind: "task", State: "done", Title: "old"}}
	brief := planBrief(api.ItemDetail{Item: api.Item{ID: idea}}, "demo-app", list, "", "")
	for want, has := range map[string]bool{"DEMO-1 (": false, "DEMO-2 (ready, made of this idea)": true, "DEMO-3 (ready)": true, "DEMO-4 (done, made of this idea)": true, "DEMO-5 (": false} {
		if strings.Contains(brief, want) != has {
			t.Errorf("%q in the brief: %v", want, !has)
		}
	}
}
