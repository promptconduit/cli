package cost

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/promptconduit/cli/internal/sessions"
)

// claudeProjectsDir is where Claude Code stores per-project transcript folders.
func claudeProjectsDir(homeDir string) string {
	return filepath.Join(homeDir, ".claude", "projects")
}

// ResolveDirs returns the transcript directories to watch. When all is true it
// returns every Claude Code project folder; otherwise just the folder for cwd.
func ResolveDirs(cwd string, all bool) ([]string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	root := claudeProjectsDir(home)
	if all {
		entries, err := os.ReadDir(root)
		if err != nil {
			if os.IsNotExist(err) {
				return nil, nil
			}
			return nil, err
		}
		var dirs []string
		for _, e := range entries {
			if e.IsDir() {
				dirs = append(dirs, filepath.Join(root, e.Name()))
			}
		}
		return dirs, nil
	}
	return []string{projectDirForCwd(home, cwd)}, nil
}

// FindTranscript returns the Claude Code transcript for sessionID, looking in
// every project folder (a session's folder is named after its cwd, which the
// caller may not know). ok is false when no folder holds <sessionID>.jsonl.
func FindTranscript(sessionID string) (string, bool, error) {
	if sessionID == "" || strings.ContainsAny(sessionID, `/\`) || strings.Contains(sessionID, "..") {
		return "", false, nil
	}
	dirs, err := ResolveDirs("", true)
	if err != nil {
		return "", false, err
	}
	for _, dir := range dirs {
		p := filepath.Join(dir, sessionID+".jsonl")
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p, true, nil
		}
	}
	return "", false, nil
}

// projectDirForCwd resolves the transcript directory for a workspace. It tries
// the deterministic encoding first; if that folder doesn't exist (an edge case
// in Claude Code's encoding), it falls back to scanning every project folder
// and matching the cwd recorded inside a transcript.
func projectDirForCwd(homeDir, cwd string) string {
	root := claudeProjectsDir(homeDir)
	encoded := filepath.Join(root, sessions.EncodeProjectPath(cwd))
	if fi, err := os.Stat(encoded); err == nil && fi.IsDir() {
		return encoded
	}
	if match := scanForCwd(root, cwd); match != "" {
		return match
	}
	return encoded // best-effort: return the computed path even if absent yet
}

// scanForCwd walks project folders and returns the one whose newest transcript
// records the given cwd. Bounded I/O — reads only the first line of the newest
// transcript per folder.
func scanForCwd(root, cwd string) string {
	entries, err := os.ReadDir(root)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(root, e.Name())
		files := sessions.ListRecentTranscripts(dir, time.Time{})
		if len(files) == 0 {
			continue
		}
		if firstLineCwd(files[0]) == cwd {
			return dir
		}
	}
	return ""
}

// firstLineCwd reads the cwd field from the first JSON line of a transcript.
func firstLineCwd(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	buf := make([]byte, 8192)
	n, _ := f.Read(buf)
	line := buf[:n]
	if idx := bytes.IndexByte(line, '\n'); idx >= 0 {
		line = line[:idx]
	}
	var probe struct {
		Cwd string `json:"cwd"`
	}
	_ = json.Unmarshal(line, &probe)
	return probe.Cwd
}

// ccLine is the subset of a Claude Code transcript line the cost watcher reads.
type ccLine struct {
	Type      string `json:"type"`
	RequestID string `json:"requestId"`
	UUID      string `json:"uuid"`
	SessionID string `json:"sessionId"`
	Timestamp string `json:"timestamp"`
	Cwd       string `json:"cwd"`
	// IsSidechain is true on subagent turns.
	IsSidechain bool `json:"isSidechain"`
	// What the request ran under, in versions that record it.
	Effort looseString `json:"effort"`
	Skill  looseString `json:"attributionSkill"`
	Agent  looseString `json:"attributionAgent"`

	Message struct {
		Model string `json:"model"`
		// Content holds the assistant turn's blocks. We read only the `type`
		// and (for tool_use) the `name` of each — never the `input`, which
		// carries file paths / commands / prompt text. See ccContentBlock.
		Content []ccContentBlock `json:"content"`
		Usage   struct {
			InputTokens              int64 `json:"input_tokens"`
			OutputTokens             int64 `json:"output_tokens"`
			CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
			CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
			// Speed is "standard" or "fast" (Anthropic fast mode, billed at a
			// premium).
			Speed         string `json:"speed"`
			CacheCreation struct {
				Ephemeral1h int64 `json:"ephemeral_1h_input_tokens"`
				Ephemeral5m int64 `json:"ephemeral_5m_input_tokens"`
			} `json:"cache_creation"`
		} `json:"usage"`
	} `json:"message"`
}

// looseString reads a JSON string and leaves any other type empty, so a field
// that changes shape in a later Claude Code version can't cost us the request.
type looseString string

func (s *looseString) UnmarshalJSON(b []byte) error {
	var v string
	if json.Unmarshal(b, &v) == nil {
		*s = looseString(v)
	}
	return nil
}

// ccContentBlock is the privacy-narrowed view of one assistant content block.
// It deliberately omits `input` (and `text`/`thinking`) so a tool call's
// arguments can never leak into a cost event — only the tool's Name is read,
// and only for tool_use blocks.
type ccContentBlock struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	Name string `json:"name"`
}

// parseUsagelessLine reports an assistant transcript line that carries no token
// usage: its session, request key (requestId, falling back to uuid) and
// timestamp. Lines with usage, other line types and keyless lines are not ok.
func parseUsagelessLine(line []byte, sessionFallback string) (sessionID, key, ts string, ok bool) {
	var l ccLine
	if err := json.Unmarshal(line, &l); err != nil || l.Type != "assistant" {
		return "", "", "", false
	}
	u := l.Message.Usage
	if u.InputTokens != 0 || u.OutputTokens != 0 || u.CacheReadInputTokens != 0 || u.CacheCreationInputTokens != 0 {
		return "", "", "", false
	}
	key = l.RequestID
	if key == "" {
		key = l.UUID
	}
	sessionID = l.SessionID
	if sessionID == "" {
		sessionID = sessionFallback
	}
	if key == "" || sessionID == "" {
		return "", "", "", false
	}
	return sessionID, key, l.Timestamp, true
}

// ParseTranscriptLine turns one transcript line into a priced CostEvent. The
// returned dedupKey (requestId, falling back to uuid) lets the caller skip
// re-reads. ok is false for non-assistant lines, lines without usage, or
// zero-token lines (which carry no cost).
func ParseTranscriptLine(line []byte, table *PriceTable, sessionFallback string) (ev CostEvent, dedupKey string, ok bool) {
	var l ccLine
	if err := json.Unmarshal(line, &l); err != nil {
		return CostEvent{}, "", false
	}
	if l.Type != "assistant" {
		return CostEvent{}, "", false
	}
	u := l.Message.Usage
	if u.InputTokens == 0 && u.OutputTokens == 0 && u.CacheReadInputTokens == 0 && u.CacheCreationInputTokens == 0 {
		return CostEvent{}, "", false
	}

	dedupKey = l.RequestID
	if dedupKey == "" {
		dedupKey = l.UUID
	}

	usage := Usage{
		InputTokens:          u.InputTokens,
		OutputTokens:         u.OutputTokens,
		CacheReadInputTokens: u.CacheReadInputTokens,
		CacheCreationInput:   u.CacheCreationInputTokens,
		Ephemeral5mTokens:    u.CacheCreation.Ephemeral5m,
		Ephemeral1hTokens:    u.CacheCreation.Ephemeral1h,
	}

	mp, priced := table.ResolvePriceForSpeed(l.Message.Model, u.Speed)
	c, cacheWriteTokens := CostForUsage(usage, mp)

	sessionID := l.SessionID
	if sessionID == "" {
		sessionID = sessionFallback
	}

	// Collect the names of any tool_use blocks in this assistant turn. The
	// transcript is the same source the cost event already parses, so no extra
	// I/O or join is needed. Names only — inputs are never read.
	//
	// Claude Code writes one transcript line per content block, and every line
	// of a turn shares one requestId, so these are only this line's share of
	// the turn's tool calls. Each call is keyed (tool_use id, falling back to
	// line uuid + block index) so callers that dedup lines by requestId can
	// still count the later lines' calls once each via ToolCounter.
	var toolNames []string
	var calls []toolCall
	for i, b := range l.Message.Content {
		if b.Type != "tool_use" || b.Name == "" {
			continue
		}
		toolNames = append(toolNames, b.Name)
		key := b.ID
		if key == "" {
			key = dedupKey + "/" + l.UUID + "/" + strconv.Itoa(i)
		}
		calls = append(calls, toolCall{key: key, name: b.Name})
	}

	tokens := Tokens{
		Input:      u.InputTokens,
		Output:     u.OutputTokens,
		CacheRead:  u.CacheReadInputTokens,
		CacheWrite: cacheWriteTokens,
	}
	if usage.Ephemeral5mTokens > 0 || usage.Ephemeral1hTokens > 0 {
		tokens.CacheWrite5m = usage.Ephemeral5mTokens
		tokens.CacheWrite1h = usage.Ephemeral1hTokens
	}
	tools := summarizeToolNames(toolNames)

	ev = CostEvent{
		V:           SchemaVersion,
		Kind:        "cost_event",
		Tool:        ToolClaudeCode,
		SessionID:   sessionID,
		RequestID:   dedupKey,
		Timestamp:   l.Timestamp,
		Model:       l.Message.Model,
		ModelPriced: priced,
		PricedAs:    table.FallbackKey(l.Message.Model),
		Source:      SourceExact,
		Tokens:      tokens,
		Cost:        c,
		CwdBase:     filepath.Base(l.Cwd),
		cwd:         l.Cwd,
		Tools:       tools,
		Signals:     computeSignals(tokens, c, l.Message.Model, priced, tools.Total),
		toolCalls:   calls,
		sidechain:   l.IsSidechain,
		effort:      string(l.Effort),
		skill:       string(l.Skill),
		agent:       string(l.Agent),
	}
	return ev, dedupKey, true
}

// sessionIDFromPath derives the session id from a transcript filename
// (Claude Code names files <session-uuid>.jsonl).
func sessionIDFromPath(path string) string {
	return strings.TrimSuffix(filepath.Base(path), ".jsonl")
}
