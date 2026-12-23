package cmd

import (
	"context"
	"encoding/json"
	"time"

	"github.com/promptconduit/cli/internal/mcp"
	"github.com/promptconduit/cli/internal/share"
)

// shareMCPTools let an agent prepare a share page and, once its user has read
// the preview, publish it. Preview and publish are separate tools so that
// approval has something concrete to attach to: a draft that can't change.
// Preview opens the page on the user's screen itself, so nothing is published
// that they weren't shown, and publish is marked destructive so that clients
// ask before running it.
func shareMCPTools() []*mcp.Tool {
	strList := func(desc string) map[string]interface{} {
		return map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}, "description": desc}
	}
	return []*mcp.Tool{
		{
			Name:  "share_preview",
			Title: "Preview a share page",
			Description: "Build a page showing how a project was made (its Claude Code and Cursor prompts, replies and tool calls), for example for a take-home exercise that asks for prompt history. " +
				"Runs on this machine and uploads nothing. Secrets, emails and account names are masked and tool output is left out unless outputs is true, but no filter catches everything. " +
				"The preview opens in the user's browser (preview_path). Tell them what was masked and ask them to read it; prompts are numbered there for hide. Then share_publish takes the draft_id.",
			InputSchema: objectSchema(schemaProps{
				"dir":      strProp("Absolute path of the project (default: the server's working directory's repository)."),
				"title":    strProp("Page title (default: the directory name)."),
				"name":     strProp("Author's name to show. Only if the user wants it shown."),
				"repo":     strProp(`Link to the code (default: the origin remote; "none" leaves it out).`),
				"note":     strProp("A short introduction for the reader, in the user's words."),
				"since":    strProp("Only sessions active since a date (2026-12-20) or age (48h, 7d)."),
				"sessions": strList("Only these session ids (or their first characters)."),
				"hide":     map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "integer"}, "description": "Prompt numbers to leave out. The gap stays visible to the reader."},
				"redact":   strList("Extra words or phrases to mask, such as a client's name."),
				"outputs":  boolProp("Include what tools printed, shortened (default false)."),
			}),
			Annotations: &mcp.Annotations{Title: "Preview a share page"},
			Handler: func(_ context.Context, raw json.RawMessage) (interface{}, error) {
				var in shareInput
				if err := decodeArgs(raw, &in); err != nil {
					return nil, err
				}
				doc, err := buildShare(in, time.Now())
				if err != nil {
					return nil, err
				}
				draft, err := share.SaveDraft(doc)
				if err != nil {
					return nil, err
				}
				_ = openSharePreview(draft.HTMLPath)
				return draftJSON(doc, draft), nil
			},
		},
		{
			Name:  "share_publish",
			Title: "Publish a share page",
			Description: "Upload a draft from share_preview, exactly as previewed, and return a link anyone can open. " +
				"It can't be taken back from anyone who has read it: call this only after the user has read the preview and said to publish it. Needs a signed-in account (free).",
			InputSchema: objectSchema(schemaProps{
				"draft_id": strProp("The draft_id from share_preview."),
				"expires":  strProp(`How long the link works: 1d to 365d, or "never" (default 90d).`),
			}, "draft_id"),
			Annotations: &mcp.Annotations{Title: "Publish a share page", DestructiveHint: true, OpenWorldHint: true},
			Handler: func(_ context.Context, raw json.RawMessage) (interface{}, error) {
				var a struct {
					DraftID string `json:"draft_id"`
					Expires string `json:"expires"`
				}
				if err := decodeArgs(raw, &a); err != nil {
					return nil, err
				}
				if a.Expires == "" {
					a.Expires = defaultShareExpiry
				}
				return publishDraft(a.DraftID, a.Expires)
			},
		},
		{
			Name:        "share_list",
			Title:       "List share links",
			Description: "List the user's live share links with title, prompt count, creation and expiry dates.",
			InputSchema: objectSchema(schemaProps{}),
			Annotations: readOnly("List share links"),
			Handler: func(_ context.Context, raw json.RawMessage) (interface{}, error) {
				if err := decodeArgs(raw, &struct{}{}); err != nil {
					return nil, err
				}
				return listShares()
			},
		},
		{
			Name:        "share_revoke",
			Title:       "Take down a share link",
			Description: "Take a share link down and delete what it showed. It can't be undone, and the link stops working for everyone who has it: confirm with the user first.",
			InputSchema: objectSchema(schemaProps{"id": strProp("The link or its id.")}, "id"),
			Annotations: &mcp.Annotations{Title: "Take down a share link", DestructiveHint: true, IdempotentHint: true},
			Handler: func(_ context.Context, raw json.RawMessage) (interface{}, error) {
				var a struct {
					ID string `json:"id"`
				}
				if err := decodeArgs(raw, &a); err != nil {
					return nil, err
				}
				id, err := revokeShare(a.ID)
				if err != nil {
					return nil, err
				}
				return map[string]interface{}{"id": id, "revoked": true}, nil
			},
		},
	}
}
