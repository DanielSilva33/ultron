package httpapi

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/ident"
	itemsvc "github.com/DanielSilva33/ultron/internal/service/item"
)

// ItemService is the board: item rows moved by verbs. Every write takes the
// principal of the caller's token class.
type ItemService interface {
	Create(ctx context.Context, by domain.Principal, channel string, op domain.ItemOp, id string, d domain.ItemData) (domain.Item, bool, error)
	Apply(ctx context.Context, by domain.Principal, channel, id string, op domain.ItemOp, d domain.ItemData) (domain.Item, error)
	Board(ctx context.Context, f domain.ItemFilter) (domain.ItemPage, error)
	View(ctx context.Context, id string) (domain.ItemView, error)
	Events(ctx context.Context, id string) ([]domain.ItemEvent, error)
	Check(ctx context.Context) (domain.ItemCheck, error)
	Answer(ctx context.Context, id string, question int64, text string) (domain.Item, error)
	Next(ctx context.Context, it domain.Item) (domain.ItemNext, error)
	Told(ctx context.Context, project string, after int64) ([]domain.ItemTold, int64, error)
	Here(who, project string)
}

// ItemNotifier tells the open pages that an item moved.
type ItemNotifier interface {
	ItemChanged(id, project string)
}

// The channel journaled for every move that came through a route.
const itemChannel = "api"

const itemListLimit = 500

func itemRoutes(v1 *http.ServeMux, svc ItemService, notify ItemNotifier, lease time.Duration) {
	changed := func(it domain.ItemView) {
		if notify != nil {
			notify.ItemChanged(it.ID, it.Project)
		}
	}
	list := func(states bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			allowed := []string{"project", "limit"}
			if states {
				allowed = append(allowed, "state")
			}
			q, ok := query(w, r, allowed...)
			if !ok {
				return
			}
			f := domain.ItemFilter{Project: q["project"], State: domain.ItemState(q["state"]), Limit: atoi(q["limit"])}
			if f.Project == "all" {
				f.Project = ""
			}
			if f.Project != "" && !domain.IsItemProject(f.Project) {
				writeError(w, r, http.StatusBadRequest, "invalid_query", "project is not a slug")
				return
			}
			if f.Limit > itemListLimit {
				writeError(w, r, http.StatusBadRequest, "invalid_query", "limit is over the maximum")
				return
			}
			if states && r.Header.Get(ClientHeader) == api.ClientLane && classOf(r.Context()) == domain.ClassAgent {
				svc.Here(domain.NextLane, f.Project)
			}
			page, err := svc.Board(r.Context(), f)
			if err != nil {
				itemError(w, r, err)
				return
			}
			out := make([]api.Item, len(page.Items))
			for i, v := range page.Items {
				out[i] = itemOf(v, lease)
			}
			var cut []string
			if page.More {
				cut = append(cut, api.TruncatedLimit)
			}
			if page.MoreDone {
				cut = append(cut, api.TruncatedDone)
			}
			if len(cut) > 0 { // the body is a bare array
				w.Header().Set(api.TruncatedHeader, strings.Join(cut, ","))
			}
			Add(r.Context(), "items", len(out))
			writeJSON(w, http.StatusOK, out)
		}
	}
	v1.Handle("GET "+api.BoardPath, require(domain.CapRead, list(false)))
	v1.Handle("GET "+api.ItemsPath, require(domain.CapRead, list(true)))
	// A check holds the whole journal in memory: one at a time.
	var checking atomic.Bool
	v1.Handle("GET "+api.ItemsVerifyPath, require(domain.CapRead, func(w http.ResponseWriter, r *http.Request) {
		if _, ok := query(w, r); !ok {
			return
		}
		if !checking.CompareAndSwap(false, true) {
			itemError(w, r, fmt.Errorf("%w: another check of the journal is running", domain.ErrItemBusy))
			return
		}
		defer checking.Store(false)
		c, err := svc.Check(r.Context())
		v := api.ItemVerify{State: "ok", Items: c.Items, Events: c.Events, Drifted: len(c.Drifted), StoppedAt: c.StoppedAt,
			IDs: c.Drifted[:min(len(c.Drifted), api.ItemVerifyIDs)]}
		switch {
		case errors.Is(err, itemsvc.ErrDrift):
			v.State = "drift"
		case err != nil:
			itemError(w, r, err)
			return
		}
		Add(r.Context(), "item_verify", v.State)
		writeJSON(w, http.StatusOK, v)
	}))
	detail := func(w http.ResponseWriter, r *http.Request, id string) (v domain.ItemView, ok bool) {
		// The journal first: a change between the two reads may show in the text
		// and not in the journal, never the other way round.
		evs, err := svc.Events(r.Context(), id)
		if err != nil {
			itemError(w, r, err)
			return v, false
		}
		if v, err = svc.View(r.Context(), id); err != nil {
			itemError(w, r, err)
			return v, false
		}
		next, err := svc.Next(r.Context(), v.Item)
		if err != nil {
			itemError(w, r, err)
			return v, false
		}
		d := api.ItemDetail{Item: itemOf(v, lease), Next: api.ItemNext{Who: next.Who, Text: next.Text}, Events: make([]api.ItemEvent, len(evs))}
		for i, e := range evs {
			d.Events[i] = api.ItemEvent{Seq: e.Seq, Op: string(e.Op), By: string(e.By), Channel: e.Channel, At: e.At, Data: e.Data}
		}
		if l := v.Live; l != nil {
			d.Live = &api.ItemLive{SHA: l.SHA, Result: l.Result, At: l.At.UTC()}
		}
		writeJSON(w, http.StatusOK, d)
		return v, true
	}
	v1.Handle("GET "+api.ItemsPath+"/{id}", require(domain.CapRead, func(w http.ResponseWriter, r *http.Request) {
		if _, ok := query(w, r); !ok {
			return
		}
		id, err := itemID(r)
		if err != nil {
			itemError(w, r, err)
			return
		}
		detail(w, r, id)
	}))
	v1.Handle("POST "+api.ItemsPath+"/{id}/answer", require(domain.CapAnswer, func(w http.ResponseWriter, r *http.Request) {
		if _, ok := query(w, r); !ok {
			return
		}
		id, err := itemID(r)
		if err != nil {
			itemError(w, r, err)
			return
		}
		var req api.AnswerRequest
		if err := decodeBody(r, &req); err != nil {
			itemError(w, r, err)
			return
		}
		if _, err := svc.Answer(r.Context(), id, req.Question, req.Answer); err != nil {
			itemError(w, r, err)
			return
		}
		Add(r.Context(), "item_id", id)
		if v, ok := detail(w, r, id); ok {
			changed(v)
		}
	}))
	v1.Handle("GET "+api.AnswersPath, require(domain.CapRead, func(w http.ResponseWriter, r *http.Request) {
		q, ok := query(w, r, "project", "after")
		if !ok {
			return
		}
		after, err := strconv.ParseInt(cmp.Or(q["after"], "0"), 10, 64)
		if err != nil || after < 0 || !domain.IsItemProject(q["project"]) {
			writeError(w, r, http.StatusBadRequest, "invalid_query", "want project, a slug, and after, a journal line")
			return
		}
		if r.Header.Get(ClientHeader) == api.ClientWait && classOf(r.Context()) == domain.ClassAgent {
			svc.Here(domain.NextSession, q["project"])
		}
		told, head, err := svc.Told(r.Context(), q["project"], after)
		if err != nil {
			itemError(w, r, err)
			return
		}
		out := api.Answers{Head: head, Answers: make([]api.Answer, len(told))}
		for i, t := range told {
			out.Answers[i] = api.Answer{Seq: t.Seq, ID: t.ItemID, Kind: t.Kind, Text: t.Text, At: t.At.UTC(), Taken: t.Taken}
		}
		writeJSON(w, http.StatusOK, out)
	}))

	// write: who acts is the class of the token and nothing else. The body
	// has no such field (an unknown one is refused) and no query is read.
	write := func(pattern string, do func(r *http.Request, by domain.Principal, req api.ItemRequest) (domain.Item, int, error)) {
		v1.Handle(pattern, require(domain.CapPropose, func(w http.ResponseWriter, r *http.Request) {
			if _, ok := query(w, r); !ok {
				return
			}
			by, ok := domain.PrincipalOf(classOf(r.Context()))
			if !ok {
				writeError(w, r, http.StatusForbidden, "forbidden", "this token class moves no item")
				return
			}
			var req api.ItemRequest
			if err := decodeBody(r, &req); err != nil {
				itemError(w, r, err)
				return
			}
			it, status, err := do(r, by, req)
			if err != nil {
				itemError(w, r, err)
				return
			}
			Add(r.Context(), "item_id", it.ID)
			Add(r.Context(), "item_state", string(it.State))
			v, err := svc.View(r.Context(), it.ID)
			if err != nil {
				itemError(w, r, err)
				return
			}
			writeJSON(w, status, itemOf(v, lease))
			changed(v)
		}))
	}
	write("POST "+api.ItemsPath, func(r *http.Request, by domain.Principal, req api.ItemRequest) (domain.Item, int, error) {
		op := domain.ItemOp(req.Op)
		if req.Op == "" {
			op = domain.OpPropose
		}
		if slices.Contains(domain.ItemOps, op) { // the caller's text is not logged
			Add(r.Context(), "item_op", string(op))
		}
		d := domain.ItemData{Run: req.Run, ItemFields: itemFields(req), Project: req.Project, Kind: req.Kind, Parent: req.Parent, DedupKey: req.DedupKey}
		if d.Kind == "" {
			d.Kind = domain.ItemTask
		}
		it, created, err := svc.Create(r.Context(), by, itemChannel, op, req.ID, d)
		if created {
			return it, http.StatusCreated, err
		}
		return it, http.StatusOK, err
	})
	write("POST "+api.ItemsPath+"/{id}/{verb}", func(r *http.Request, by domain.Principal, req api.ItemRequest) (domain.Item, int, error) {
		verb := r.PathValue("verb")
		id, err := itemID(r)
		if err != nil {
			return domain.Item{}, 0, err
		}
		var d domain.ItemData
		switch {
		case !slices.Contains(domain.ItemOps, domain.ItemOp(verb)):
			return domain.Item{}, 0, errNoVerb
		case !slices.Contains(api.ItemVerbs, verb):
			return domain.Item{}, 0, errBrainVerb
		}
		Add(r.Context(), "item_op", verb)
		switch domain.ItemOp(verb) {
		case domain.OpClaim:
			d.ClaimGen, d.Holder = req.ClaimGen, req.Holder
		case domain.OpBlock:
			d.BlockKind, d.Reason, d.ClaimGen = req.BlockKind, req.Reason, req.ClaimGen
		case domain.OpUnblock:
			d.Answer = req.Answer
		case domain.OpDrop:
			d.Reason = req.Reason
		case domain.OpSet:
			d.ItemFields = itemFields(req)
		case domain.OpGrant:
			d.LaneUntil = req.LaneUntil
		}
		it, err := svc.Apply(r.Context(), by, itemChannel, id, domain.ItemOp(verb), d)
		return it, http.StatusOK, err
	})
}

var (
	errNoVerb    = errors.New("no such verb")
	errBrainVerb = errors.New("this move is made by code inside the brain: no token asks for it")
)

// itemID is the path's id; one no item can have is not found.
func itemID(r *http.Request) (string, error) {
	id := r.PathValue("id")
	if !ident.IsItemID(id) {
		return "", fmt.Errorf("%w: not an item id (PREFIX-n)", domain.ErrItemNotFound)
	}
	return id, nil
}

func itemFields(req api.ItemRequest) domain.ItemFields {
	f := domain.ItemFields{Title: req.Title, Goal: req.Goal, Context: req.Context, Accept: req.Accept, OutOfScope: req.OutOfScope,
		Priority: req.Priority, Order: req.Order, Deps: req.Deps, Touches: req.Touches, SpecRef: req.SpecRef,
		Class: req.Class, Checks: req.Checks, MaxAttempts: req.MaxAttempts, BudgetTokens: req.BudgetTokens}
	if s := req.Source; s != nil {
		f.Source = &domain.ItemSource{Kind: s.Kind, ExternalID: s.ExternalID, URL: s.URL}
	}
	return f
}

func itemOf(v domain.ItemView, lease time.Duration) api.Item {
	opt := func(s string) *string {
		if s == "" {
			return nil
		}
		return &s
	}
	list := func(s []string) []string {
		if s == nil {
			return []string{}
		}
		return s
	}
	utc := func(t *time.Time) *time.Time {
		if t == nil {
			return nil
		}
		u := t.UTC()
		return &u
	}
	out := api.Item{
		ID: v.ID, Title: v.Title, ProjectSlug: v.Project, Column: opt(v.State.Column()),
		Agent: opt(v.Agent), Tokens: v.Tokens, RunID: opt(v.RunID),
		Kind: v.Kind, Parent: opt(v.Parent), State: string(v.State), Priority: v.Priority, Order: v.Order,
		Deps: list(v.Deps), WaitingOn: list(v.WaitingOn), DroppedDeps: list(v.DroppedDeps), Touches: list(v.Touches),
		Body:        api.ItemBody{Goal: v.Goal, Context: v.Context, Accept: v.Accept, OutOfScope: v.OutOfScope},
		BodyOmitted: v.BodyOmitted, OriginTrust: v.OriginTrust, Class: opt(v.Class), Checks: list(v.Checks), SpecRef: opt(v.SpecRef),
		Questions: []api.ItemQuestion{}, Branch: opt(v.Branch), Base: opt(v.Base), Worktree: opt(v.Worktree), PRURL: opt(v.PRURL),
		LandedSHA: opt(v.LandedSHA), LandedAt: utc(v.LandedAt), MaxAttempts: v.MaxAttempts, Attempts: v.Attempts, BudgetTokens: v.BudgetTokens,
		RunAfter: utc(v.RunAfter), LaneUntil: utc(v.LaneUntil), LaneBy: opt(v.LaneBy), ClaimGen: v.ClaimGen, CreatedAt: v.CreatedAt.UTC(), UpdatedAt: v.UpdatedAt.UTC(),
	}
	if v.State == domain.ItemRunning && lease > 0 {
		until := v.UpdatedAt.Add(lease)
		out.LeaseUntil = utc(&until)
	}
	if s := v.Source; s != nil {
		out.Source = &api.ItemSource{Kind: s.Kind, ExternalID: s.ExternalID, URL: s.URL}
	}
	if v.State == domain.ItemBlocked {
		out.Block = &api.ItemBlock{Kind: v.BlockKind, Reason: v.BlockReason, Count: v.BlockCount}
	}
	for _, q := range v.Questions {
		out.Questions = append(out.Questions, api.ItemQuestion{Seq: q.Seq, Text: q.Text, At: q.At.UTC()})
	}
	if v.Kind == domain.ItemEpic || v.Kind == domain.ItemIdea {
		out.Progress = &api.ItemProgress{Done: v.Done, Total: v.Total}
	}
	return out
}

// itemError maps a service error. A rule's message names verbs, states and
// field names; a secret hit names the field, never its content.
func itemError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, errBadBody):
		writeError(w, r, http.StatusBadRequest, "invalid_json", err.Error())
	case errors.Is(err, errNoVerb):
		writeError(w, r, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, errBrainVerb), errors.Is(err, domain.ErrItemForbidden):
		writeError(w, r, http.StatusForbidden, "forbidden", err.Error())
	case errors.Is(err, itemsvc.ErrSecret):
		writeError(w, r, http.StatusUnprocessableEntity, "secret_detected", err.Error())
	case errors.Is(err, domain.ErrItemInvalid):
		writeError(w, r, http.StatusUnprocessableEntity, "invalid_item", err.Error())
	case errors.Is(err, domain.ErrItemNotFound):
		writeError(w, r, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, domain.ErrItemBusy):
		w.Header().Set("Retry-After", "1")
		writeError(w, r, http.StatusServiceUnavailable, "busy", err.Error())
	case errors.Is(err, domain.ErrItemQuota):
		writeError(w, r, http.StatusTooManyRequests, domain.ReasonRateLimited, err.Error())
	case errors.Is(err, domain.ErrItemStale):
		writeError(w, r, http.StatusConflict, "stale_question", err.Error())
	case errors.Is(err, domain.ErrItemEnded):
		writeError(w, r, http.StatusConflict, "approval_ended", err.Error())
	case errors.Is(err, domain.ErrItemConflict):
		writeError(w, r, http.StatusConflict, "conflict", err.Error())
	default:
		Add(r.Context(), "item_error", err.Error())
		writeError(w, r, http.StatusInternalServerError, "internal", "item operation failed")
	}
}
