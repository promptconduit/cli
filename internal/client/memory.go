package client

import (
	"net/url"
	"strconv"
)

// Memory endpoints: the cloud copy of the local memory store, used by
// `promptconduit memory sync` (off by default) and the MCP memory_search
// cloud fallback.

// PushMemory upserts entries ({"entries": [...]}); the reply has one result per entry.
func (c *Client) PushMemory(entries interface{}) *APIResponse {
	return c.jsonRequest("POST", "/v1/memory", map[string]interface{}{"entries": entries})
}

// PullMemory returns the entries changed after cursor since.
func (c *Client) PullMemory(since int64) *APIResponse {
	return c.Get("/v1/memory", map[string]string{"since": strconv.FormatInt(since, 10)})
}

// SearchMemory runs the cloud's semantic + keyword search.
func (c *Client) SearchMemory(q, scope, kind string, limit int) *APIResponse {
	p := map[string]string{"q": q}
	if scope != "" {
		p["scope"] = scope
	}
	if kind != "" {
		p["kind"] = kind
	}
	if limit > 0 {
		p["limit"] = strconv.Itoa(limit)
	}
	return c.Get("/v1/memory/search", p)
}

// Team memory: the same /v1/organizations/:orgId/memory routes the web
// dashboard's team page uses.

// PullTeamMemory returns a team's approved entries and tombstones changed after cursor since.
func (c *Client) PullTeamMemory(orgID string, since int64) *APIResponse {
	return c.Get(orgPath(orgID, "/memory/sync"), map[string]string{"since": strconv.FormatInt(since, 10)})
}

// ListTeamMemory lists a team's entries by status (pending, approved, rejected or all).
func (c *Client) ListTeamMemory(orgID, status string) *APIResponse {
	return c.Get(orgPath(orgID, "/memory"), map[string]string{"status": status})
}

// ProposeTeamMemory proposes an entry to a team (body fields as the API takes them).
func (c *Client) ProposeTeamMemory(orgID string, body map[string]interface{}) *APIResponse {
	return c.jsonRequest("POST", orgPath(orgID, "/memory"), body)
}

// ApproveTeamMemory approves a pending team proposal, with optional edits.
func (c *Client) ApproveTeamMemory(orgID, id string, edits map[string]interface{}) *APIResponse {
	return c.jsonRequest("POST", orgPath(orgID, "/memory/"+url.PathEscape(id)+"/approve"), edits)
}

// RejectTeamMemory rejects a pending team proposal with an optional note.
func (c *Client) RejectTeamMemory(orgID, id, note string) *APIResponse {
	return c.jsonRequest("POST", orgPath(orgID, "/memory/"+url.PathEscape(id)+"/reject"), map[string]string{"note": note})
}

// DeleteTeamMemory deletes a team entry (owners and admins) or withdraws your own pending proposal.
func (c *Client) DeleteTeamMemory(orgID, id string) *APIResponse {
	return c.deleteRequest(orgPath(orgID, "/memory/"+url.PathEscape(id)))
}
