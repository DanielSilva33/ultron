package brainclient

import (
	"context"

	"github.com/DanielSilva33/ultron/internal/api"
)

// Remember stores a memory; Token must be the operator's.
func (c *Client) Remember(ctx context.Context, req api.MemoryRequest) (api.MemoryResult, error) {
	var out api.MemoryResult
	return out, c.post(ctx, api.MemoryPath, req, &out)
}

// Supersede replaces memory id with a new one.
func (c *Client) Supersede(ctx context.Context, id string, req api.MemoryRequest) (api.MemoryResult, error) {
	var out api.MemoryResult
	return out, c.post(ctx, api.MemoryPath+"/"+id+"/supersede", req, &out)
}

// MemoryAction runs forget, purge or an inbox verb (accept, reject, merge)
// on id, or replay, export or import on the store (path is then one of the
// api.Memory*Path constants).
func (c *Client) MemoryAction(ctx context.Context, path string, a api.MemoryAction) (api.MemoryResult, error) {
	var out api.MemoryResult
	return out, c.post(ctx, path, a, &out)
}

// Inbox lists the proposals and the unattested promotions; Token must be
// the operator's.
func (c *Client) Inbox(ctx context.Context) (api.Inbox, error) {
	var out api.Inbox
	return out, c.get(ctx, api.MemoryInboxPath, nil, &out)
}

// MemoryStatus needs only the read capability.
func (c *Client) MemoryStatus(ctx context.Context) (api.MemoryStatus, error) {
	var out api.MemoryStatus
	return out, c.get(ctx, api.MemoryStatusPath, nil, &out)
}

// MemoryVerify needs only the read capability.
func (c *Client) MemoryVerify(ctx context.Context) (api.MemoryVerify, error) {
	var out api.MemoryVerify
	return out, c.get(ctx, api.MemoryVerifyPath, nil, &out)
}

// Propose stores a proposal; the agent token is enough. A refusal is a
// *StatusError whose Code is a domain.Reason* code.
func (c *Client) Propose(ctx context.Context, req api.ProposeRequest) (api.ProposeResult, error) {
	var out api.ProposeResult
	return out, c.post(ctx, api.MemoryProposePath, req, &out)
}

// Flag files a review item on memory id.
func (c *Client) Flag(ctx context.Context, id string, req api.FlagRequest) (api.ProposeResult, error) {
	var out api.ProposeResult
	return out, c.post(ctx, api.MemoryPath+"/"+id+"/flag", req, &out)
}
