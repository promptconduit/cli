package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/promptconduit/cli/internal/client"
	"github.com/promptconduit/cli/internal/mcp"
	"github.com/promptconduit/cli/internal/memory"
)

// teamMemoryMCPTools expose the team's shared memory: the same API calls as
// `promptconduit memory write|promote|proposals|approve|reject|delete --team`.
// Approved entries reach memory_search after the next memory sync.
func teamMemoryMCPTools() []*mcp.Tool {
	idProp := strProp("The team memory id (from team_memory_proposals).")
	return []*mcp.Tool{
		{
			Name:  "team_memory_propose",
			Title: "Propose team memory",
			Description: "Propose a decision, fact or lesson for the user's whole team, or promote one of their own memory entries (pass entry_id). " +
				"Owners and admins approve it; then every member's agents get it. Only when the user asked to share it with the team. " +
				"Private entries and street addresses are refused. approve: true adds it at once, for owners and admins only, and only when the user said so.",
			InputSchema: objectSchema(schemaProps{
				"org":        orgProp,
				"text":       strProp("The entry: one short, self-contained paragraph. Omit when promoting entry_id."),
				"entry_id":   strProp("Promote this personal memory entry instead of writing new text."),
				"kind":       strProp("What it is (default fact).", memory.KindDecision, memory.KindFact, memory.KindLesson),
				"scope":      strProp(`"portfolio" (default) or a project name.`),
				"source":     strProp("Where it came from: a URL or an id."),
				"supersedes": map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}, "description": "Ids of approved team entries this one replaces."},
				"approve":    boolProp("Approve at once (owners and admins; default false)."),
			}),
			Annotations: &mcp.Annotations{Title: "Propose team memory", OpenWorldHint: true},
			Handler:     toolTeamMemoryPropose,
		},
		{
			Name:  "team_memory_proposals",
			Title: "List team memory",
			Description: "List the team's shared memory by status: pending proposals (default), approved, rejected or all. " +
				"Members see approved entries and their own proposals; owners and admins see every proposal (can_review says which). " +
				"Show pending ones to an owner or admin and approve or reject only what they choose.",
			InputSchema: objectSchema(schemaProps{
				"org":    orgProp,
				"status": strProp("Which entries (default pending).", "pending", "approved", "rejected", "all"),
			}),
			Annotations: &mcp.Annotations{Title: "List team memory", ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: true},
			Handler:     toolTeamMemoryProposals,
		},
		{
			Name:  "team_memory_approve",
			Title: "Approve team memory",
			Description: "Approve a pending team memory proposal (owners and admins), so every member's agents get it; an entry it supersedes stops showing for everyone. " +
				"Only after the user agreed. text, scope and kind edit it as it is approved.",
			InputSchema: objectSchema(schemaProps{
				"org":   orgProp,
				"id":    idProp,
				"text":  strProp("Approve with this text instead."),
				"scope": strProp("Approve with this scope instead."),
				"kind":  strProp("Approve as this kind instead.", memory.KindDecision, memory.KindFact, memory.KindLesson),
			}, "id"),
			Annotations: &mcp.Annotations{Title: "Approve team memory", DestructiveHint: true, IdempotentHint: false, OpenWorldHint: true},
			Handler:     toolTeamMemoryApprove,
		},
		{
			Name:        "team_memory_reject",
			Title:       "Reject team memory",
			Description: "Reject a pending team memory proposal (owners and admins), with an optional note the proposer sees. Only after the user agreed.",
			InputSchema: objectSchema(schemaProps{
				"org":  orgProp,
				"id":   idProp,
				"note": strProp("Why, for the proposer."),
			}, "id"),
			Annotations: &mcp.Annotations{Title: "Reject team memory", DestructiveHint: true, IdempotentHint: true, OpenWorldHint: true},
			Handler:     toolTeamMemoryReject,
		},
		{
			Name:  "team_memory_delete",
			Title: "Delete team memory",
			Description: "Delete a team memory entry for everyone (owners and admins), or withdraw the user's own pending proposal. " +
				"Prefer team_memory_propose with supersedes when a decision changed. Only after the user agreed.",
			InputSchema: objectSchema(schemaProps{"org": orgProp, "id": idProp}, "id"),
			Annotations: &mcp.Annotations{Title: "Delete team memory", DestructiveHint: true, IdempotentHint: true, OpenWorldHint: true},
			Handler:     toolTeamMemoryDelete,
		},
	}
}

func toolTeamMemoryPropose(_ context.Context, raw json.RawMessage) (interface{}, error) {
	var a struct {
		Org        string   `json:"org"`
		Text       string   `json:"text"`
		EntryID    string   `json:"entry_id"`
		Kind       string   `json:"kind"`
		Scope      string   `json:"scope"`
		Source     string   `json:"source"`
		Supersedes []string `json:"supersedes"`
		Approve    bool     `json:"approve"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	e := memory.Entry{Body: a.Text, Kind: a.Kind, Scope: a.Scope, Source: a.Source, Supersedes: a.Supersedes}
	promoted := ""
	if strings.TrimSpace(a.EntryID) != "" {
		st := memoryStore()
		local, err := st.Get(a.EntryID)
		if err != nil {
			return nil, err
		}
		if err := st.PromotionRefusal(local); err != nil {
			return nil, err
		}
		e = memory.Entry{Body: local.Body, Kind: local.Kind, Scope: local.Scope, Source: local.Source, Date: local.Date}
		promoted = local.ID
	} else if strings.TrimSpace(a.Text) == "" {
		return nil, errors.New("text or entry_id is required")
	}
	if memory.LooksLikeStreetAddress(e.Body + "\n" + e.Source) {
		return nil, errors.New("refused: the text looks like it contains a street address")
	}
	c, cfg, err := memorySyncClient()
	if err != nil {
		return nil, err
	}
	o, err := resolveTeamOrgFor(c, a.Org)
	if err != nil {
		return nil, err
	}
	entry, err := proposeTeamEntry(c, o, e, promoted, a.Approve)
	if err != nil {
		return nil, err
	}
	if a.Approve {
		syncOneTeam(c, cfg, o)
	}
	return withOrg(map[string]interface{}{"entry": entry}, o), nil
}

func toolTeamMemoryProposals(_ context.Context, raw json.RawMessage) (interface{}, error) {
	var a struct {
		Org    string `json:"org"`
		Status string `json:"status"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	status := strings.ToLower(strings.TrimSpace(a.Status))
	if status == "" {
		status = "pending"
	}
	return teamCall(a.Org, func(c *client.Client, o teamOrgInfo) (interface{}, error) {
		return teamData("failed to list team memory", c.ListTeamMemory(o.ID, status), o)
	})
}

// teamMemoryChange runs one change and pulls the team so it shows up locally.
func teamMemoryChange(org, action string, call func(c *client.Client, o teamOrgInfo) *client.APIResponse) (interface{}, error) {
	c, cfg, err := memorySyncClient()
	if err != nil {
		return nil, err
	}
	o, err := resolveTeamOrgFor(c, org)
	if err != nil {
		return nil, err
	}
	out, err := teamData(action, call(c, o), o)
	if err == nil {
		syncOneTeam(c, cfg, o)
	}
	return out, err
}

func toolTeamMemoryApprove(_ context.Context, raw json.RawMessage) (interface{}, error) {
	var a struct {
		Org   string `json:"org"`
		ID    string `json:"id"`
		Text  string `json:"text"`
		Scope string `json:"scope"`
		Kind  string `json:"kind"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	edits := map[string]interface{}{}
	if a.Text != "" {
		edits["body"] = a.Text
	}
	if a.Scope != "" {
		edits["scope"] = a.Scope
	}
	if a.Kind != "" {
		edits["kind"] = a.Kind
	}
	return teamMemoryChange(a.Org, "failed to approve", func(c *client.Client, o teamOrgInfo) *client.APIResponse {
		return c.ApproveTeamMemory(o.ID, strings.ToUpper(a.ID), edits)
	})
}

func toolTeamMemoryReject(_ context.Context, raw json.RawMessage) (interface{}, error) {
	var a struct {
		Org  string `json:"org"`
		ID   string `json:"id"`
		Note string `json:"note"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	return teamCall(a.Org, func(c *client.Client, o teamOrgInfo) (interface{}, error) {
		return teamData("failed to reject", c.RejectTeamMemory(o.ID, strings.ToUpper(a.ID), a.Note), o)
	})
}

func toolTeamMemoryDelete(_ context.Context, raw json.RawMessage) (interface{}, error) {
	var a struct {
		Org string `json:"org"`
		ID  string `json:"id"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	return teamMemoryChange(a.Org, "failed to delete", func(c *client.Client, o teamOrgInfo) *client.APIResponse {
		return c.DeleteTeamMemory(o.ID, strings.ToUpper(a.ID))
	})
}
