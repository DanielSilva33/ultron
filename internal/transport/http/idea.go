package httpapi

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	itemsvc "github.com/DanielSilva33/ultron/internal/service/item"
)

// IdeaService is service/item.Service, the part of it that ideas use.
type IdeaService interface {
	Suggest(ctx context.Context, channel, project, text string) (domain.Item, error)
	PlanIdea(ctx context.Context, id string, p itemsvc.Plan) (domain.Item, []domain.Item, error)
	View(ctx context.Context, id string) (domain.ItemView, error)
}

// The channel of what the operator sends from the page.
const webChannel = "web"

func ideaRoutes(v1 *http.ServeMux, svc IdeaService, notify ItemNotifier, lease time.Duration) {
	changed := func(id, project string) {
		if notify != nil {
			notify.ItemChanged(id, project)
		}
	}
	v1.Handle("POST "+api.IdeasPath, require(domain.CapSuggest, func(w http.ResponseWriter, r *http.Request) {
		if _, ok := query(w, r); !ok {
			return
		}
		var req api.IdeaRequest
		if err := decodeBody(r, &req); err != nil {
			itemError(w, r, err)
			return
		}
		it, err := svc.Suggest(r.Context(), webChannel, req.Project, req.Text)
		if err != nil {
			itemError(w, r, err)
			return
		}
		Add(r.Context(), "item_id", it.ID)
		v, err := svc.View(r.Context(), it.ID)
		if err != nil {
			itemError(w, r, err)
			return
		}
		writeJSON(w, http.StatusCreated, itemOf(v, lease))
		changed(v.ID, v.Project)
	}))
	// The lane's, after its planner: the brain files the cards and copies the ok.
	v1.Handle("POST "+api.IdeasPath+"/{id}/cards", require(domain.CapGate, func(w http.ResponseWriter, r *http.Request) {
		if _, ok := query(w, r); !ok {
			return
		}
		id, err := itemID(r)
		if err != nil {
			itemError(w, r, err)
			return
		}
		var req api.IdeaPlanRequest
		if err := decodeBody(r, &req); err != nil {
			itemError(w, r, err)
			return
		}
		p := itemsvc.Plan{ClaimGen: req.ClaimGen, Class: req.Class, Check: req.Check, Existing: req.Existing}
		for _, c := range req.Cards {
			p.Cards = append(p.Cards, itemsvc.Card{Title: strings.TrimSpace(c.Title), Goal: c.Goal, Accept: c.Accept, Touches: c.Touches, Priority: c.Priority, After: c.After})
		}
		it, cards, err := svc.PlanIdea(r.Context(), id, p)
		if err != nil {
			itemError(w, r, err)
			return
		}
		Add(r.Context(), "item_id", id)
		Add(r.Context(), "idea_cards", len(cards))
		res := api.IdeaPlanResponse{State: string(it.State), Cards: []string{}}
		for _, c := range cards {
			res.Cards = append(res.Cards, c.ID)
		}
		writeJSON(w, http.StatusCreated, res)
		changed(it.ID, it.Project)
		for _, c := range cards {
			changed(c.ID, c.Project)
		}
	}))
}
