package client

import (
	"encoding/json"
	"net/url"
)

// Share endpoints: published links to a record of coding sessions
// (`promptconduit share`).

// CreateShare publishes a document built by internal/share and returns its
// link. expiresDays 0 means the link doesn't expire.
func (c *Client) CreateShare(document json.RawMessage, expiresDays int) *APIResponse {
	return c.jsonRequest("POST", "/v1/shares", map[string]interface{}{"document": document, "expires_days": expiresDays})
}

// ListShares returns the caller's live links.
func (c *Client) ListShares() *APIResponse { return c.Get("/v1/shares", nil) }

// RevokeShare takes a link down and deletes what it showed.
func (c *Client) RevokeShare(id string) *APIResponse {
	return c.deleteRequest("/v1/shares/" + url.PathEscape(id))
}
