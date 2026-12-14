package cmd

import (
	"context"
	"encoding/json"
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
				"Keyword ranking (BM25), best match first; entries replaced by a newer one are hidden unless include_superseded is true. " +
				"Searches the local store; when nothing matches locally and the user turned on memory sync, it falls back to semantic search over the cloud copy (results then carry origin \"cloud\").",
			InputSchema: objectSchema(schemaProps{
				"query":              strProp("Keywords to look for. Empty lists the newest entries."),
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
	}
}

func toolMemorySearch(_ context.Context, raw json.RawMessage) (interface{}, error) {
	var a struct {
		Query             string `json:"query"`
		Scope             string `json:"scope"`
		Kind              string `json:"kind"`
		IncludeSuperseded bool   `json:"include_superseded"`
		Limit             int    `json:"limit"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	if a.Limit == 0 {
		a.Limit = 10
	}
	hits, err := memoryStore().Search(a.Query, memory.Filter{Scope: a.Scope, Kind: a.Kind, All: a.IncludeSuperseded, Limit: a.Limit})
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
	return map[string]interface{}{"query": a.Query, "results": nonNilHits(hits)}, nil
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
	return memoryStore().Write(memory.Entry{
		Body: a.Text, Kind: a.Kind, Scope: a.Scope, Source: a.Source, Date: a.Date,
		Supersedes: a.Supersedes, Private: a.Private,
	})
}
