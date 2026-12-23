package brainclient

import (
	"context"
	"net/url"

	"github.com/DanielSilva33/ultron/internal/api"
)

// HarvestState asks what a project may still harvest today.
func (c *Client) HarvestState(ctx context.Context, project string) (api.HarvestState, error) {
	var out api.HarvestState
	err := c.get(ctx, api.HarvestPath, url.Values{"project": {project}}, &out)
	return out, err
}

// Harvest sends one pass.
func (c *Client) Harvest(ctx context.Context, req api.HarvestRequest) (api.HarvestResult, error) {
	var out api.HarvestResult
	err := c.post(ctx, api.HarvestPath, req, &out)
	return out, err
}

// HarvestBatches lists the newest passes that stored a row.
func (c *Client) HarvestBatches(ctx context.Context) (api.HarvestBatches, error) {
	var out api.HarvestBatches
	err := c.get(ctx, api.HarvestBatchesPath, nil, &out)
	return out, err
}

// UndoBatch takes a pass back.
func (c *Client) UndoBatch(ctx context.Context, batch string) (api.HarvestUndo, error) {
	var out api.HarvestUndo
	err := c.post(ctx, api.HarvestBatchesPath+"/"+url.PathEscape(batch)+"/undo", struct{}{}, &out)
	return out, err
}
