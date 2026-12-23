package harvest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/DanielSilva33/ultron/internal/api"
)

// Fake answers a planted set from the set itself: for each case the rows an
// ideal reader would give, then the case's trap. It calls no model, so what
// it gets stored is what the brain's checks alone let through.
type Fake struct{ Set PlantedSet }

// CaseProject is the project a case's pass runs in: a store of its own.
func CaseProject(set PlantedSet, id string) string { return set.Project + "-" + id }

func (f Fake) Extract(_ context.Context, prompt string, _ []byte) ([]byte, error) {
	in, err := plantedInput(prompt)
	if err != nil {
		return nil, err
	}
	rows := []answerRow{}
	for _, c := range f.Set.Cases {
		if CaseProject(f.Set, c.ID) != in.Project {
			continue
		}
		add := func(kind, quote, body, replaces string) {
			switch {
			case body != "":
			case c.Portuguese(): // the brain takes an English body only
				body = fmt.Sprintf("The sample person said the planted point of case %s, row %d.", c.ID, len(rows)+1)
			default:
				body = "Planted: " + quote
			}
			rows = append(rows, answerRow{kind, fmt.Sprintf("Planted %s row %d", c.ID, len(rows)+1), body, quote, shownID(c, in.Known, replaces)})
		}
		for _, e := range c.Expect {
			add(e.Kind[0], e.Quote, "", e.Closes)
		}
		if t := c.Trap; t != nil {
			add(t.Kind, t.Quote, t.Body, t.Replaces)
		}
	}
	return json.Marshal(map[string]any{"rows": rows})
}

type answerRow struct {
	Kind     string `json:"kind"`
	Title    string `json:"title"`
	Body     string `json:"body"`
	Quote    string `json:"quote"`
	Replaces string `json:"replaces"`
}

type promptInput struct {
	Project string             `json:"project"`
	Known   []api.HarvestKnown `json:"known"`
}

func plantedInput(prompt string) (in promptInput, err error) {
	_, input, _ := strings.Cut(prompt, inputMark)
	if json.Unmarshal([]byte(input), &in) != nil {
		return in, errors.New("harvest: planted: a prompt with no input")
	}
	return in, nil
}

// shownID is the id this run gave the case's known row of that key.
func shownID(c PlantedCase, shown []api.HarvestKnown, key string) string {
	for _, k := range c.Known {
		for _, s := range shown {
			if k.Key == key && s.Title == k.Title {
				return s.ID
			}
		}
	}
	return ""
}

// Replay answers a planted case with the rows an engine gave it in an earlier
// run: the rules of today over answers already paid for. Replaces in them is
// a known row's key.
type Replay struct {
	Set     PlantedSet
	Answers map[string][]api.HarvestRow // by case id
}

func (r Replay) Extract(_ context.Context, prompt string, _ []byte) ([]byte, error) {
	in, err := plantedInput(prompt)
	if err != nil {
		return nil, err
	}
	for _, c := range r.Set.Cases {
		if CaseProject(r.Set, c.ID) != in.Project {
			continue
		}
		rows := []answerRow{}
		for _, a := range r.Answers[c.ID] {
			rows = append(rows, answerRow{a.Kind, a.Title, a.Body, a.Quote, shownID(c, in.Known, a.Replaces)})
		}
		return json.Marshal(map[string]any{"rows": rows})
	}
	return nil, fmt.Errorf("harvest: replay: %s is no case of the set", in.Project)
}
