package brainclient

import (
	"context"
	"net/url"
	"strconv"

	"github.com/DanielSilva33/ultron/internal/api"
)

// ItemsQuery is one /v1/items or /v1/board page; zero fields are left to
// the brain (every project, every state but dropped).
type ItemsQuery struct {
	Project, State string
	Limit          int
}

func (q ItemsQuery) values() url.Values {
	v := url.Values{}
	if q.Project != "" {
		v.Set("project", q.Project)
	}
	if q.State != "" {
		v.Set("state", q.State)
	}
	if q.Limit > 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	return v
}

// Items lists work items in queue order; done ones come last, newest
// first. cut names what the brain left out (api.TruncatedHeader).
func (c *Client) Items(ctx context.Context, q ItemsQuery) (its []api.Item, cut string, err error) {
	h, err := c.getHeader(ctx, api.ItemsPath, q.values(), &its)
	return its, h.Get(api.TruncatedHeader), err
}

// Board is the page the board shows; it takes no state.
func (c *Client) Board(ctx context.Context, q ItemsQuery) (its []api.Item, cut string, err error) {
	h, err := c.getHeader(ctx, api.BoardPath, q.values(), &its)
	return its, h.Get(api.TruncatedHeader), err
}

// Item reads one item with its journal. The caller checks id: it is a
// path segment.
func (c *Client) Item(ctx context.Context, id string) (api.ItemDetail, error) {
	var out api.ItemDetail
	return out, c.get(ctx, api.ItemsPath+"/"+id, nil, &out)
}

// ItemVerify holds the item rows against a fold of the journal.
func (c *Client) ItemVerify(ctx context.Context) (api.ItemVerify, error) {
	var out api.ItemVerify
	return out, c.get(ctx, api.ItemsVerifyPath, nil, &out)
}

// CreateItem adds or proposes an item (req.Op).
func (c *Client) CreateItem(ctx context.Context, req api.ItemRequest) (api.Item, error) {
	var out api.Item
	return out, c.post(ctx, api.ItemsPath, req, &out)
}

// MoveItem runs one of api.ItemVerbs on an item.
func (c *Client) MoveItem(ctx context.Context, id, verb string, req api.ItemRequest) (api.Item, error) {
	var out api.Item
	return out, c.post(ctx, api.ItemsPath+"/"+id+"/"+verb, req, &out)
}

// GateStatus reads what a gate run of id at sha needs (gate capability).
func (c *Client) GateStatus(ctx context.Context, id, sha string) (api.GateStatus, error) {
	var out api.GateStatus
	return out, c.get(ctx, api.ItemsPath+"/"+id+"/gate", url.Values{"sha": {sha}}, &out)
}

// Gate posts one run of an item's check.
func (c *Client) Gate(ctx context.Context, id string, req api.GateRequest) (api.GateResponse, error) {
	var out api.GateResponse
	return out, c.post(ctx, api.ItemsPath+"/"+id+"/gate", req, &out)
}

// MainGateStatus reads what a gate run of project's main at sha needs.
func (c *Client) MainGateStatus(ctx context.Context, project, sha string) (api.MainGateStatus, error) {
	var out api.MainGateStatus
	return out, c.get(ctx, api.MainGatePath, url.Values{"project": {project}, "sha": {sha}}, &out)
}

// MainGate posts one run of a check on a project's main branch.
func (c *Client) MainGate(ctx context.Context, req api.MainGateRequest) (api.MainGateResponse, error) {
	var out api.MainGateResponse
	return out, c.post(ctx, api.MainGatePath, req, &out)
}

// GateHead reads an item's newest gated head and its verdict.
func (c *Client) GateHead(ctx context.Context, id string) (api.GateHead, error) {
	var out api.GateHead
	return out, c.get(ctx, api.ItemsPath+"/"+id+"/verdict", nil, &out)
}

// Verdict posts a review verdict on an item's gated head.
func (c *Client) Verdict(ctx context.Context, id string, req api.VerdictRequest) (api.MoveResponse, error) {
	var out api.MoveResponse
	return out, c.post(ctx, api.ItemsPath+"/"+id+"/verdict", req, &out)
}

// PlanIdea files the cards of an idea (gate capability).
func (c *Client) PlanIdea(ctx context.Context, id string, req api.IdeaPlanRequest) (api.IdeaPlanResponse, error) {
	var out api.IdeaPlanResponse
	return out, c.post(ctx, api.IdeasPath+"/"+id+"/cards", req, &out)
}

// Landing claims the landing of sha, right before main moves to it.
func (c *Client) Landing(ctx context.Context, id, sha string) (api.ClaimResponse, error) {
	var out api.ClaimResponse
	return out, c.post(ctx, api.ItemsPath+"/"+id+"/landing", api.ClaimRequest{HeadSHA: sha}, &out)
}

// Landed posts the proof that main holds an item's approved head.
func (c *Client) Landed(ctx context.Context, id string, req api.LandedRequest) (api.MoveResponse, error) {
	var out api.MoveResponse
	return out, c.post(ctx, api.ItemsPath+"/"+id+"/landed", req, &out)
}

// ItemLive posts the verdict on the site of a send that carried id (gate
// capability). A brain from before the route answers 403.
func (c *Client) ItemLive(ctx context.Context, id string, req api.LiveRequest) (api.LiveResponse, error) {
	var out api.LiveResponse
	return out, c.post(ctx, api.ItemsPath+"/"+id+"/live", req, &out)
}

// Signal reports one observation of a signal.
func (c *Client) Signal(ctx context.Context, req api.SignalRequest) (api.SignalResponse, error) {
	var out api.SignalResponse
	return out, c.post(ctx, api.SignalsPath, req, &out)
}
