package brainclient

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"github.com/DanielSilva33/ultron/internal/api"
)

// OwnerCode makes the code that opens one browser (operator token).
func (c *Client) OwnerCode(ctx context.Context) (out api.OwnerCode, err error) {
	return out, c.send(ctx, http.MethodPost, api.OwnerCodesPath, struct{}{}, &out)
}

// OwnerClose ends every browser of the owner's (operator token).
func (c *Client) OwnerClose(ctx context.Context) (out api.OwnerClosed, err error) {
	return out, c.send(ctx, http.MethodDelete, api.OwnerSessionsPath, struct{}{}, &out)
}

// Answers lists what the owner told project's board after a journal line.
func (c *Client) Answers(ctx context.Context, project string, after int64) (out api.Answers, err error) {
	return out, c.get(ctx, api.AnswersPath, url.Values{"project": {project}, "after": {strconv.FormatInt(after, 10)}}, &out)
}
