package cost

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/promptconduit/cli/internal/sessions"
)

// Cursor turns out to be an EXACT source, not an estimated one: its `stop` and
// `afterAgentResponse` hooks carry `input_tokens`, `output_tokens`,
// `cache_read_tokens`, `cache_write_tokens`, and `model` directly (verified
// 2026-06-13 via the M0 probe). So there's no tokenizer or usage-API
// reconciliation — Cursor cost is computed the same exact way as Claude Code,
// just sourced from a hook payload instead of a transcript line, with one
// normalization: Cursor's `input_tokens` is TOTAL prompt tokens (it includes
// cache reads and writes), while this package's Usage/Tokens use the Anthropic
// convention where input is the uncached remainder. ParseCursorHookPayload
// subtracts the cache tokens (see issue #168).
//
// Cache pricing: Cursor publishes cache-read rates for Composer and Grok;
// cache-write tokens are priced at $0 until Cursor publishes write rates.
//
// Both `stop` and `afterAgentResponse` fire per generation with the SAME
// generation_id and identical final tokens, so dedup by generation_id collapses
// them to one billable unit regardless of which hook(s) are installed.

const cursorFeedSubdir = "cursor"

// cursorHookPayload is the subset of a Cursor agent-hook payload the cost
// feature reads. Token counts live at the top level.
type cursorHookPayload struct {
	HookEventName    string   `json:"hook_event_name"`
	Model            string   `json:"model"`
	ConversationID   string   `json:"conversation_id"`
	GenerationID     string   `json:"generation_id"`
	SessionID        string   `json:"session_id"`
	InputTokens      int64    `json:"input_tokens"`
	OutputTokens     int64    `json:"output_tokens"`
	CacheReadTokens  int64    `json:"cache_read_tokens"`
	CacheWriteTokens int64    `json:"cache_write_tokens"`
	WorkspaceRoots   []string `json:"workspace_roots"`
}

// ParseCursorHookPayload turns a Cursor hook payload into a priced CostEvent.
// It accepts the token-bearing events (`stop`, `afterAgentResponse`); other
// events and zero-token payloads return ok=false. The returned cwd is the
// workspace root (used to route the event to the right per-workspace feed
// file); the CostEvent itself stores only the basename. Timestamp is left empty
// for the caller to stamp.
func ParseCursorHookPayload(raw []byte, table *PriceTable) (ev CostEvent, cwd string, ok bool) {
	var p cursorHookPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return CostEvent{}, "", false
	}
	switch p.HookEventName {
	case "stop", "afterAgentResponse":
		// token-bearing events
	default:
		return CostEvent{}, "", false
	}
	if p.InputTokens == 0 && p.OutputTokens == 0 && p.CacheReadTokens == 0 && p.CacheWriteTokens == 0 {
		return CostEvent{}, "", false
	}

	dedupKey := p.GenerationID
	if dedupKey == "" {
		dedupKey = p.ConversationID
	}
	// Grouping keys the extension needs (see CostEvent): conversation_id is the
	// per-tab key, session_id the per-session key. Cursor sends both. Prefer the
	// genuine session_id; fall back to conversation_id so the watcher always has
	// a stable, non-empty session to group by even on payloads that omit
	// session_id.
	sessionID := p.SessionID
	if sessionID == "" {
		sessionID = p.ConversationID
	}
	if len(p.WorkspaceRoots) > 0 {
		cwd = p.WorkspaceRoots[0]
	}

	// Cursor's input_tokens INCLUDES cache reads and writes (it is total
	// prompt tokens), unlike the Anthropic usage block this package models, where
	// input is the uncached remainder. Normalize here, the one parse point for
	// both the cost feed and the cost enrichment, or cached tokens get priced
	// twice: once at the full input rate and again at the cache rate.
	// Observed on every cache-bearing Cursor payload (input >= read + write)
	// across composer, Grok, and Claude models; on payloads with cache writes the
	// remainder after subtracting both is tens of tokens, so writes are included
	// too. See issue #168.
	//
	// A payload with input < read + write can't be in the inclusive shape (an
	// older Cursor build, or separate fields), so its input is taken as already
	// uncached rather than clamped to zero.
	uncachedInput := p.InputTokens
	if cached := p.CacheReadTokens + p.CacheWriteTokens; cached > 0 && p.InputTokens >= cached {
		uncachedInput = p.InputTokens - cached
	}

	usage := Usage{
		InputTokens:          uncachedInput,
		OutputTokens:         p.OutputTokens,
		CacheReadInputTokens: p.CacheReadTokens,
		CacheCreationInput:   p.CacheWriteTokens, // Cursor reports no TTL split -> 5m rate
	}
	mp, priced := table.ResolvePrice(p.Model)
	c, cacheWriteTokens := CostForUsage(usage, mp)

	// Tool-call summary (schema v2): left empty for Cursor. The cost event is
	// derived solely from the `stop` / `afterAgentResponse` payload, which
	// carries token counts but no tool names. Cursor's per-tool hooks
	// (`preToolUse`, `afterFileEdit`, `beforeShellExecution`, …) fire in
	// separate processes earlier in the turn, and Cursor does not guarantee a
	// stable `generation_id` on them to join back to this final event. Rather
	// than emit a wrong or partial count, we leave Tools zero-valued
	// (Total: 0, ByName omitted) — correctness over completeness (see issue #70).
	tokens := Tokens{
		Input:      uncachedInput,
		Output:     p.OutputTokens,
		CacheRead:  p.CacheReadTokens,
		CacheWrite: cacheWriteTokens,
	}

	// Signals (schema v2) are derived from the token counts + costs this payload
	// already carries, so Cursor gets them even though its tool summary is empty:
	// CacheHitRate, cost shares, input share, and tier are all computable from
	// the exact usage block. ToolCalls is 0 here (Tools is empty for Cursor —
	// see the note above).
	ev = CostEvent{
		V:              SchemaVersion,
		Kind:           "cost_event",
		Tool:           ToolCursor,
		SessionID:      sessionID,
		ConversationID: p.ConversationID,
		RequestID:      dedupKey,
		Model:          p.Model,
		ModelPriced:    priced,
		PricedAs:       table.FallbackKey(p.Model),
		Source:         SourceExact,
		Tokens:         tokens,
		Cost:           c,
		CwdBase:        filepath.Base(cwd),
		Signals:        computeSignals(tokens, c, p.Model, priced, 0),
	}
	return ev, cwd, true
}

// CursorFeedDir is where per-workspace Cursor cost feeds live
// (~/.config/promptconduit/cost/cursor/). The Cursor hook appends to these;
// `cost session` reads them for the current session's summary.
func CursorFeedDir() string {
	return filepath.Join(StoreDir(), cursorFeedSubdir)
}

// CursorFeedPath returns the feed file for a workspace, named by the same
// encoding Claude Code uses for project folders so `cost session --cwd` can
// find it deterministically.
func CursorFeedPath(cwd string) string {
	return filepath.Join(CursorFeedDir(), sessions.EncodeProjectPath(cwd)+".ndjson")
}

// AppendCursorEvent appends a CostEvent to the per-workspace Cursor feed. This
// is a local-only write — the cost feature never sends Cursor data anywhere.
//
// The feed stores the already-priced CostEvent (token counts + cost), never the
// hook payload's response `text`. Two consequences: (1) no prompt/response
// content is ever persisted, and (2) Cursor turns are priced at capture time —
// a later pricing-table change does not retroactively reprice old feed entries
// (unlike Claude Code, where transcripts are re-parsed and re-priced each run).
func AppendCursorEvent(ev CostEvent, cwd string) error {
	dir := CursorFeedDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(CursorFeedPath(cwd), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	_, err = f.Write(append(data, '\n'))
	return err
}

// CursorFeedPaths returns the feed files to watch: the one for cwd, or every
// feed when all is true.
func CursorFeedPaths(cwd string, all bool) []string {
	if all {
		entries, err := os.ReadDir(CursorFeedDir())
		if err != nil {
			return nil
		}
		var out []string
		for _, e := range entries {
			if !e.IsDir() && filepath.Ext(e.Name()) == ".ndjson" {
				out = append(out, filepath.Join(CursorFeedDir(), e.Name()))
			}
		}
		return out
	}
	if cwd == "" {
		return nil
	}
	return []string{CursorFeedPath(cwd)}
}
