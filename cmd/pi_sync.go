package cmd

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"github.com/promptconduit/cli/internal/client"
	"github.com/promptconduit/cli/internal/cost"
	"github.com/promptconduit/cli/internal/enrich"
	"github.com/promptconduit/cli/internal/envelope"
	"github.com/promptconduit/cli/internal/logger"
	"github.com/promptconduit/cli/internal/sync"
)

// Uploading Pi sessions. Pi has no hooks, so the events other tools send as
// they happen are built here from Pi's session file: one per prompt and one
// per request with usage. The extension runs `sync pi --file <session> --auto`
// when Pi goes idle, and `promptconduit sync pi` covers the history, with the
// same code. An event's id is derived from the session entry, so sending it
// again, or from a fork that copied the entry, adds nothing.
//
// None of it goes to the local event log: local reports read Pi's files.

// piBranchFresh is how long after a request the folder's current branch, PR
// and commit are taken to be the ones it was made on.
const piBranchFresh = time.Hour

// piAutoSync prepares an automatic sync of one Pi session: at most one per
// session per minute, always covering the last change. ok is false when there
// is nothing to do, in local-only mode and signed out included.
func piAutoSync(cfg *client.Config, path string, now time.Time) (delay time.Duration, ok bool) {
	id := sync.PiSessionID(path)
	if !cfg.ShouldSend() || id == "" {
		return 0, false
	}
	seconds, spawn, _ := sync.PlanAutoSync(client.ConfigDir(), id, now)
	return time.Duration(seconds) * time.Second, spawn
}

// syncPiSession uploads one parsed Pi session: its events, then, when someone
// typed in it, its transcript through upload. A clone nobody typed into has
// usage at most.
func syncPiSession(api *client.Client, conv *sync.ParsedConversation, upload func() (*client.TranscriptSyncResponse, error)) (*client.TranscriptSyncResponse, error) {
	table, err := cost.LoadPriceTable()
	if err != nil {
		return nil, fmt.Errorf("load pricing table: %w", err)
	}
	events, prompts, err := piEvents(conv, table, time.Now())
	if err != nil {
		return nil, err
	}
	rejected, err := api.SendEvents(context.Background(), events)
	if err != nil {
		return nil, fmt.Errorf("sending usage: %w", err)
	}
	if rejected > 0 {
		logger.Error("Pi session %s: the server refused %d of %d events", conv.SessionID, rejected, len(events))
	}
	if prompts == 0 {
		return &client.TranscriptSyncResponse{Status: "usage only"}, nil
	}
	return upload()
}

// piEvents builds the events for the entries that belong to conv.
func piEvents(conv *sync.ParsedConversation, table *cost.PriceTable, now time.Time) (events []*envelope.RawEventEnvelope, prompts int, err error) {
	session, ok := cost.ReadPiSession(conv.SourceFilePath, table)
	if !ok {
		return nil, 0, fmt.Errorf("%s is not a Pi session", conv.SourceFilePath)
	}
	vcs := piVCS(conv, now)
	add := func(hook, key, at string, raw map[string]interface{}, enrichments map[string]interface{}) error {
		raw["hook_event_name"], raw["session_id"], raw["cwd"] = hook, conv.SessionID, conv.WorkingDirectory
		rawJSON, err := json.Marshal(raw)
		if err != nil {
			return err
		}
		if v := vcs(at); v != nil {
			enrichments["vcs"] = v
		}
		slugs := map[string]json.RawMessage{}
		for slug, payload := range enrichments {
			if slugs[slug], err = json.Marshal(payload); err != nil {
				return err
			}
		}
		env := envelope.New(Version, cost.ToolPi, hook, conv.SessionID, "", rawJSON, slugs)
		env.EventID, env.CapturedAt = piEventID(hook, key), at
		events = append(events, env)
		return nil
	}

	own := map[string]bool{}
	for _, m := range conv.Messages {
		if m.UUID == "" {
			continue // the header
		}
		key := cost.PiRequestID(m.UUID, m.Timestamp)
		own[key] = true
		if m.Role == "user" && m.Content != "" {
			prompts++
			if err := add("UserPromptSubmit", key, m.Timestamp, map[string]interface{}{"prompt": m.Content}, map[string]interface{}{}); err != nil {
				return nil, 0, err
			}
		}
	}
	for _, r := range session.Requests {
		if !own[r.ID] || (r.Tokens == (cost.Tokens{}) && r.Cost.Total == 0) {
			continue
		}
		slug := enrich.CostEnrichment{
			Requests: []enrich.CostRequest{{
				RequestID: r.ID, Model: r.Model, ModelPriced: r.ModelPriced, Source: "exact",
				Timestamp: r.Timestamp, Tokens: r.Tokens, USD: r.Cost,
			}},
			Totals: enrich.CostTotals{USD: r.Cost.Total, Currency: cost.Currency, Tokens: r.Tokens},
		}
		if err := add("Stop", r.ID, r.Timestamp, map[string]interface{}{"model": r.Model}, map[string]interface{}{"cost": slug}); err != nil {
			return nil, 0, err
		}
	}
	return events, prompts, nil
}

// piEventID names the event for a session entry. It leaves the session out: a
// fork that ends up sending a copied entry must not count it again.
func piEventID(hook, key string) string {
	sum := sha256.Sum256([]byte(hook + "|" + key))
	return "pi_" + hex.EncodeToString(sum[:16])
}

// piVCS returns the repo of the session's folder for an event at a time. The
// folder may have changed branch since, so an older event names only the repo.
func piVCS(conv *sync.ParsedConversation, now time.Time) func(at string) *enrich.VCSEnrichment {
	full := enrich.VCS(conv.WorkingDirectory)
	if full == nil {
		return func(string) *enrich.VCSEnrichment { return nil }
	}
	repo := &enrich.VCSEnrichment{
		Type: full.Type, Repo: full.Repo, RepoURL: full.RepoURL, DefaultBranch: full.DefaultBranch,
		RemoteURL: full.RemoteURL, RepoPath: full.RepoPath, WorkingDirectory: full.WorkingDirectory, Worktree: full.Worktree,
	}
	return func(at string) *enrich.VCSEnrichment {
		if t, err := time.Parse(time.RFC3339Nano, at); err == nil && now.Sub(t) < piBranchFresh {
			return full
		}
		return repo
	}
}
