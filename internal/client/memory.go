package client

import (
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
