package cmd

import (
	"context"
	"encoding/json"
	"io"
	"strings"

	"github.com/promptconduit/cli/internal/mcp"
	"github.com/promptconduit/cli/internal/memory"
)

// memoryMCPTools expose the local memory store. They call the same store
// functions as `promptconduit memory search` / `write`, so the agent and the
// terminal get the same results.
func memoryMCPTools() []*mcp.Tool {
	return []*mcp.Tool{
		{
			Name:  "memory_search",
			Title: "Search memory",
			Description: "Search the local memory of decisions, facts and lessons before asking the user something they may already have decided. " +
				"Hybrid ranking, best match first: keywords (BM25) merged with meaning from a local embedding model, so a question finds entries that word it differently; " +
				"ranking in the result says \"hybrid\" or \"keyword\" (keyword until the model has downloaded in the background, or when the user turned embeddings off). " +
				"Entries replaced by a newer one are hidden unless include_superseded is true. " +
				"Searches the local store; when nothing matches locally and the user turned on memory sync, it falls back to semantic search over the cloud copy (results then carry origin \"cloud\").",
			InputSchema: objectSchema(schemaProps{
				"query":              strProp("What to look for: keywords or a question. Empty lists the newest entries."),
				"keyword":            boolProp("Rank by keywords only (BM25), without the embedding model (default false)."),
				"scope":              strProp("A project name: returns that project's entries plus portfolio-wide ones. Omit for every scope."),
				"kind":               strProp("Only this kind.", memory.KindDecision, memory.KindFact, memory.KindLesson),
				"include_superseded": boolProp("Also return entries that a newer entry replaced (default false)."),
				"limit":              intProp("Max results (default 10).", 1, 100),
			}),
			Annotations: readOnly("Search memory"),
			Handler:     toolMemorySearch,
		},
		{
			Name:  "memory_write",
			Title: "Remember something",
			Description: "Save one decision, fact or lesson (one short paragraph) to the local memory so later sessions can find it with memory_search. " +
				"When it replaces an older entry, pass that entry's id in supersedes so the old one stops showing up. " +
				"Entries matching the user's deny list are refused. Written locally; it reaches the cloud copy only if the user turned on memory sync, and private entries never do.",
			InputSchema: objectSchema(schemaProps{
				"text":       strProp("The entry: one short, self-contained paragraph."),
				"kind":       strProp("What it is (default fact).", memory.KindDecision, memory.KindFact, memory.KindLesson),
				"scope":      strProp(`"portfolio" (default) for things that apply everywhere, or a project name.`),
				"source":     strProp("Where it came from: a URL or an id."),
				"date":       strProp("When it was decided or learned, YYYY-MM-DD (default today)."),
				"supersedes": map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}, "description": "Ids of entries this one replaces."},
				"private":    boolProp("Mark the entry private (default false)."),
			}, "text"),
			Annotations: &mcp.Annotations{Title: "Remember something"},
			Handler:     toolMemoryWrite,
		},
		{
			Name:  "memory_proposals",
			Title: "List memory proposals",
			Description: "List memory entries drafted from past sessions (by `promptconduit memory propose`) that wait for the user's approval. " +
				"Nothing in this list is remembered yet. possible_supersedes names live entries a proposal seems to restate; approving it replaces them. " +
				"Show the pending ones to the user and approve or reject only what they choose.",
			InputSchema: objectSchema(schemaProps{
				"status": strProp("Which proposals (default pending).", memory.ProposalPending, memory.ProposalApproved, memory.ProposalRejected, "all"),
			}),
			Annotations: readOnly("List memory proposals"),
			Handler:     toolMemoryProposals,
		},
		{
			Name:  "memory_approve",
			Title: "Approve a memory proposal",
			Description: "Save a pending memory proposal as an entry, with the session it came from as its source. Only after the user agreed. " +
				"A proposal with possible_supersedes replaces those entries unless as_new is true. text, scope and kind change it as it is saved. " +
				"Deny-list and street-address guards apply.",
			InputSchema: objectSchema(schemaProps{
				"id":      strProp("The proposal id from memory_proposals."),
				"text":    strProp("Save this text instead of the drafted text."),
				"scope":   strProp("Save with this scope instead."),
				"kind":    strProp("Save as this kind instead.", memory.KindDecision, memory.KindFact, memory.KindLesson),
				"as_new":  boolProp("Add a separate entry instead of superseding the entries it restates (default false)."),
				"private": boolProp("Mark the entry private (default false)."),
			}, "id"),
			Annotations: &mcp.Annotations{Title: "Approve a memory proposal", DestructiveHint: false, IdempotentHint: false},
			Handler:     toolMemoryApprove,
		},
		{
			Name:        "memory_reject",
			Title:       "Reject a memory proposal",
			Description: "Drop a pending memory proposal the user does not want. The same idea is not proposed again. Rejecting an already rejected proposal is a no-op.",
			InputSchema: objectSchema(schemaProps{"id": strProp("The proposal id from memory_proposals.")}, "id"),
			Annotations: &mcp.Annotations{Title: "Reject a memory proposal", DestructiveHint: false, IdempotentHint: true},
			Handler:     toolMemoryReject,
		},
	}
}

func toolMemorySearch(_ context.Context, raw json.RawMessage) (interface{}, error) {
	var a struct {
		Query             string `json:"query"`
		Scope             string `json:"scope"`
		Kind              string `json:"kind"`
		IncludeSuperseded bool   `json:"include_superseded"`
		Limit             int    `json:"limit"`
		Keyword           bool   `json:"keyword"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	if a.Limit == 0 {
		a.Limit = 10
	}
	if !a.Keyword {
		startBackgroundModelFetch()
	}
	st, done := searchStore(context.Background(), false, io.Discard)
	defer done()
	hits, ranking, err := st.SearchRanked(a.Query, memory.Filter{Scope: a.Scope, Kind: a.Kind, All: a.IncludeSuperseded, Limit: a.Limit, Keyword: a.Keyword})
	if err != nil {
		return nil, err
	}
	if len(hits) == 0 && strings.TrimSpace(a.Query) != "" && !a.IncludeSuperseded {
		if cloud, ok := cloudMemorySearch(a.Query, a.Scope, a.Kind, a.Limit); ok && len(cloud) > 0 {
			for _, r := range cloud {
				r["origin"] = "cloud"
			}
			return map[string]interface{}{"query": a.Query, "results": cloud, "origin": "cloud"}, nil
		}
	}
	return map[string]interface{}{"query": a.Query, "ranking": ranking, "results": nonNilHits(hits)}, nil
}

func toolMemoryWrite(_ context.Context, raw json.RawMessage) (interface{}, error) {
	var a struct {
		Text       string   `json:"text"`
		Kind       string   `json:"kind"`
		Scope      string   `json:"scope"`
		Source     string   `json:"source"`
		Date       string   `json:"date"`
		Supersedes []string `json:"supersedes"`
		Private    bool     `json:"private"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	st, done := writeStore()
	defer done()
	return st.Write(memory.Entry{
		Body: a.Text, Kind: a.Kind, Scope: a.Scope, Source: a.Source, Date: a.Date,
		Supersedes: a.Supersedes, Private: a.Private,
	})
}

func toolMemoryProposals(_ context.Context, raw json.RawMessage) (interface{}, error) {
	var a struct {
		Status string `json:"status"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	status := strings.ToLower(strings.TrimSpace(a.Status))
	switch status {
	case "":
		status = memory.ProposalPending
	case "all":
		status = ""
	}
	st := memoryStore()
	ps, err := st.Proposals(status)
	if err != nil {
		return nil, err
	}
	counts, err := st.CountProposals()
	if err != nil {
		return nil, err
	}
	if ps == nil {
		ps = []memory.Proposal{}
	}
	out := map[string]interface{}{"proposals": ps, "counts": counts}
	if len(ps) == 0 && status == memory.ProposalPending {
		out["note"] = "No proposals waiting. The user can draft some from recent sessions with: promptconduit memory propose"
	}
	return out, nil
}

func toolMemoryApprove(_ context.Context, raw json.RawMessage) (interface{}, error) {
	var a struct {
		ID      string `json:"id"`
		Text    string `json:"text"`
		Scope   string `json:"scope"`
		Kind    string `json:"kind"`
		AsNew   bool   `json:"as_new"`
		Private bool   `json:"private"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	st, done := writeStore()
	defer done()
	e, p, err := st.ApproveProposal(a.ID, memory.ApproveOptions{Body: a.Text, Scope: a.Scope, Kind: a.Kind, AsNew: a.AsNew, Private: a.Private})
	if err != nil {
		return nil, err
	}
	return map[string]interface{}{"proposal": p, "entry": e}, nil
}

func toolMemoryReject(_ context.Context, raw json.RawMessage) (interface{}, error) {
	var a struct {
		ID string `json:"id"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	return memoryStore().RejectProposal(a.ID)
}
