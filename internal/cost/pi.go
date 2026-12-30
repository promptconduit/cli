package cost

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Pi (https://github.com/earendil-works/pi) writes each session to a JSONL
// tree of entries. Pi has no hook that reports usage to us, so its cost is
// read straight from those files whenever a report runs, and when a signed-in
// user's sessions are synced; nothing is copied into the event log.

// ToolPi is Pi's capture-tool name.
const ToolPi = "pi"

// PiUnattributedModel labels usage Pi records without naming a model:
// compactions, branch summaries, and tools that call a model themselves.
const PiUnattributedModel = "pi-tools-and-summaries"

// PiRequest is one usage-bearing entry of a Pi session, priced.
type PiRequest struct {
	// ID is stable across copies: /fork and /clone copy entries into the new
	// file with their id and timestamp unchanged.
	ID          string `json:"request_id"`
	Timestamp   string `json:"ts"`
	Model       string `json:"model"`
	ModelPriced bool   `json:"model_priced"`
	Tokens      Tokens `json:"tokens"`
	Cost        Cost   `json:"usd"`

	toolNames []string
}

// PiSession is one Pi session file. Requests covers the whole file, abandoned
// branches included, exactly like Pi's own /session totals.
type PiSession struct {
	ID        string
	Cwd       string
	StartedAt string
	Requests  []PiRequest
}

type piUsage struct {
	Input        int64 `json:"input"`
	Output       int64 `json:"output"` // includes reasoning
	CacheRead    int64 `json:"cacheRead"`
	CacheWrite   int64 `json:"cacheWrite"`   // includes cacheWrite1h
	CacheWrite1h int64 `json:"cacheWrite1h"` // subset of cacheWrite
	Cost         struct {
		Input             float64 `json:"input"`
		Output            float64 `json:"output"`
		CacheRead         float64 `json:"cacheRead"`
		CacheWrite        float64 `json:"cacheWrite"`
		Total             float64 `json:"total"`
		TotalFromProvider bool    `json:"totalFromProvider"`
	} `json:"cost"`
}

type piEntry struct {
	Type      string   `json:"type"`
	ID        string   `json:"id"`
	Timestamp string   `json:"timestamp"`
	Cwd       string   `json:"cwd"`   // session header
	Model     string   `json:"model"` // usage entries
	Usage     *piUsage `json:"usage"` // usage, compaction, branch_summary
	Message   *struct {
		Role          string          `json:"role"`
		Model         string          `json:"model"`
		ResponseModel string          `json:"responseModel"`
		StopReason    string          `json:"stopReason"`
		Usage         *piUsage        `json:"usage"`
		Content       json.RawMessage `json:"content"`
	} `json:"message"`
}

// PiAgentDir is Pi's user-level folder: PI_CODING_AGENT_DIR, else ~/.pi/agent.
func PiAgentDir(home string) string {
	if d := os.Getenv("PI_CODING_AGENT_DIR"); d != "" {
		return expandTilde(d, home)
	}
	return filepath.Join(home, ".pi", "agent")
}

// PiSessionDirs lists every folder Pi may have saved sessions in: the default
// one plus PI_CODING_AGENT_SESSION_DIR and the sessionDir setting (user-level,
// and the project's own .pi/settings.json for cwd). All are read, because
// sessions stay where they were when the setting changes. A folder given only
// with `pi --session-dir` is recorded nowhere and can't be found.
func PiSessionDirs(home, cwd string) []string {
	agentDir := PiAgentDir(home)
	candidates := []string{filepath.Join(agentDir, "sessions"), os.Getenv("PI_CODING_AGENT_SESSION_DIR")}
	for _, f := range []string{filepath.Join(agentDir, "settings.json"), filepath.Join(cwd, ".pi", "settings.json")} {
		var s struct {
			SessionDir string `json:"sessionDir"`
		}
		if data, err := os.ReadFile(f); err == nil && json.Unmarshal(data, &s) == nil {
			candidates = append(candidates, s.SessionDir)
		}
	}
	var out []string
	seen := map[string]bool{}
	for _, d := range candidates {
		if d == "" {
			continue
		}
		d = expandTilde(d, home)
		if !filepath.IsAbs(d) {
			d = filepath.Join(cwd, d)
		}
		real, err := filepath.EvalSymlinks(d)
		if err != nil || seen[real] {
			continue
		}
		seen[real] = true
		out = append(out, real)
	}
	return out
}

func expandTilde(p, home string) string {
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		return filepath.Join(home, p[2:])
	}
	return p
}

// PiSessionFiles finds *.jsonl directly in each dir (custom session folders)
// and one level down (the default per-project folders), skipping files not
// written since `since` (zero means all).
func PiSessionFiles(dirs []string, since time.Time) []string {
	var out []string
	seen := map[string]bool{}
	add := func(dir string, e os.DirEntry) {
		if e.IsDir() || filepath.Ext(e.Name()) != ".jsonl" {
			return
		}
		p := filepath.Join(dir, e.Name())
		if info, err := e.Info(); err != nil || info.ModTime().Before(since) || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	for _, dir := range dirs {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if !e.IsDir() {
				add(dir, e)
				continue
			}
			sub := filepath.Join(dir, e.Name())
			files, _ := os.ReadDir(sub)
			for _, f := range files {
				add(sub, f)
			}
		}
	}
	return out
}

// ReadPiSessions parses and prices every Pi session in dirs written since
// `since`, oldest first. Files that aren't Pi sessions or can't be read are
// skipped, like malformed lines (Pi may be writing one right now).
func ReadPiSessions(dirs []string, since time.Time, table *PriceTable) []PiSession {
	var out []PiSession
	for _, path := range PiSessionFiles(dirs, since) {
		if s, ok := ReadPiSession(path, table); ok {
			out = append(out, s)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].StartedAt != out[j].StartedAt {
			return out[i].StartedAt < out[j].StartedAt
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// NewestPiSession returns the last-written session that match accepts and that
// has usage. It reads newest files first, so it is quick on a long history.
func NewestPiSession(dirs []string, table *PriceTable, match func(PiSession) bool) (PiSession, bool) {
	files := PiSessionFiles(dirs, time.Time{})
	written := map[string]time.Time{}
	for _, p := range files {
		if info, err := os.Stat(p); err == nil {
			written[p] = info.ModTime()
		}
	}
	sort.SliceStable(files, func(i, j int) bool { return written[files[i]].After(written[files[j]]) })
	for _, p := range files {
		if s, ok := ReadPiSession(p, table); ok && len(s.Requests) > 0 && match(s) {
			return s, true
		}
	}
	return PiSession{}, false
}

// FindPiSession returns the session with exactly this id (Pi names files
// <time>_<id>.jsonl).
func FindPiSession(dirs []string, id string, table *PriceTable) (PiSession, bool) {
	for _, p := range PiSessionFiles(dirs, time.Time{}) {
		if !strings.HasSuffix(p, "_"+id+".jsonl") {
			continue
		}
		if s, ok := ReadPiSession(p, table); ok && s.ID == id {
			return s, true
		}
	}
	return PiSession{}, false
}

// Within keeps only the requests in [from, to]; a zero bound is open.
func (s PiSession) Within(from, to time.Time) PiSession {
	var kept []PiRequest
	for _, r := range s.Requests {
		t, err := time.Parse(time.RFC3339Nano, r.Timestamp)
		if err == nil && (from.IsZero() || !t.Before(from)) && (to.IsZero() || !t.After(to)) {
			kept = append(kept, r)
		}
	}
	s.Requests = kept
	return s
}

// DedupePiSessions keeps each request only in the oldest session holding it,
// so a forked or cloned session counts just its new usage. sessions must be
// oldest first (as ReadPiSessions returns them). If the original was deleted,
// the copy keeps the usage.
func DedupePiSessions(sessions []PiSession) []PiSession {
	seen := map[string]bool{}
	out := make([]PiSession, 0, len(sessions))
	for _, s := range sessions {
		var kept []PiRequest
		for _, r := range s.Requests {
			if !seen[r.ID] {
				seen[r.ID] = true
				kept = append(kept, r)
			}
		}
		s.Requests = kept
		out = append(out, s)
	}
	return out
}

var piUsageKey = []byte(`"usage"`)

// ReadPiSession parses and prices one session file; ok is false when it isn't
// a Pi session or can't be read.
func ReadPiSession(path string, table *PriceTable) (s PiSession, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return s, false
	}
	defer func() { _ = f.Close() }()
	r := bufio.NewReaderSize(f, 256<<10)
	first := true
	for {
		line, err := r.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 && (first || bytes.Contains(line, piUsageKey)) {
			var e piEntry
			perr := json.Unmarshal(line, &e)
			if first {
				if perr != nil || e.Type != "session" || e.ID == "" {
					return s, false
				}
				s.ID, s.Cwd, s.StartedAt = e.ID, e.Cwd, e.Timestamp
				first = false
			} else if perr == nil {
				if req, ok := e.request(s.ID, table); ok {
					s.Requests = append(s.Requests, req)
				}
			}
		}
		if err != nil {
			return s, !first && errors.Is(err, io.EOF)
		}
	}
}

// PiRequestID identifies an entry's usage across copies of the entry.
func PiRequestID(entryID, timestamp string) string { return "pi:" + entryID + ":" + timestamp }

// request turns an entry into a priced request; ok is false when the entry
// carries no usage. The entries counted match Pi's getSessionStats.
func (e piEntry) request(sessionID string, table *PriceTable) (PiRequest, bool) {
	u, model := e.Usage, ""
	switch e.Type {
	case "usage":
		model = e.Model
	case "compaction", "branch_summary":
	case "message":
		if e.Message == nil {
			return PiRequest{}, false
		}
		u = e.Message.Usage
		switch e.Message.Role {
		case "assistant":
			// A router (e.g. "auto") answers with the model it picked.
			if model = e.Message.ResponseModel; model == "" {
				model = e.Message.Model
			}
			if u != nil && u.tokens() == 0 && e.Message.StopReason == "error" {
				return PiRequest{}, false // the call failed: nothing was used
			}
		case "toolResult":
		default:
			return PiRequest{}, false
		}
	default:
		return PiRequest{}, false
	}
	if u == nil {
		return PiRequest{}, false
	}

	id := e.ID
	if id == "" {
		id = sessionID // version 1 files have no entry ids
	}
	req := PiRequest{
		ID:        PiRequestID(id, e.Timestamp),
		Timestamp: e.Timestamp,
		Model:     model,
		Tokens:    Tokens{Input: u.Input, Output: u.Output, CacheRead: u.CacheRead, CacheWrite: u.CacheWrite},
	}
	if u.CacheWrite1h > 0 && u.CacheWrite1h <= u.CacheWrite {
		req.Tokens.CacheWrite1h = u.CacheWrite1h
		req.Tokens.CacheWrite5m = u.CacheWrite - u.CacheWrite1h
	}
	req.Cost, req.ModelPriced = priceForPi(u, req.Tokens, model, table)
	if model == "" {
		req.Model = PiUnattributedModel
	}
	if e.Type == "message" && e.Message.Role == "assistant" {
		var blocks []struct {
			Type string `json:"type"`
			Name string `json:"name"`
		}
		_ = json.Unmarshal(e.Message.Content, &blocks)
		for _, b := range blocks {
			if b.Type == "toolCall" && b.Name != "" {
				req.toolNames = append(req.toolNames, b.Name)
			}
		}
	}
	return req, true
}

func (u *piUsage) tokens() int64 { return u.Input + u.Output + u.CacheRead + u.CacheWrite }

// priceForPi prices one Pi usage block. In order:
//  1. the provider's own figure, when Pi recorded one;
//  2. our rate table, when it has this exact model, so the same model costs
//     the same in every tool's report;
//  3. the cost Pi recorded (its catalog or the user's models.json).
//
// Otherwise it is unpriced. Unlike hook-captured tools, a model never borrows
// a relative's rates here: Pi runs local and custom models whose names only
// look like a hosted one.
func priceForPi(u *piUsage, t Tokens, model string, table *PriceTable) (Cost, bool) {
	recorded := Cost{
		Input: u.Cost.Input, Output: u.Cost.Output, CacheRead: u.Cost.CacheRead,
		CacheWrite: u.Cost.CacheWrite, Total: u.Cost.Total, Currency: Currency,
	}
	if u.Cost.TotalFromProvider {
		return recorded, true
	}
	if mp, ok := table.ResolvePrice(model); ok && table.FallbackKey(model) == "" {
		c, _ := CostForUsage(Usage{
			InputTokens: t.Input, OutputTokens: t.Output, CacheReadInputTokens: t.CacheRead,
			CacheCreationInput: t.CacheWrite, Ephemeral5mTokens: t.CacheWrite5m, Ephemeral1hTokens: t.CacheWrite1h,
		}, mp)
		return c, true
	}
	if recorded.Total > 0 {
		return recorded, true
	}
	return Cost{Currency: Currency}, false
}

// UpdatedAt is the time of the session's last usage ("" when it has none).
func (s PiSession) UpdatedAt() string {
	last := ""
	for _, r := range s.Requests {
		if r.Timestamp > last { // Pi writes one fixed-width UTC format
			last = r.Timestamp
		}
	}
	return last
}

// Summary totals the whole session, like Pi's own /session.
func (s PiSession) Summary() SessionSummary {
	out := SessionSummary{
		V: SchemaVersion, Kind: "session_summary", SessionID: s.ID, Tool: ToolPi, Source: SourceExact,
		StartedAt: s.StartedAt, UpdatedAt: s.UpdatedAt(),
		Totals: SessionTotal{Currency: Currency}, ByModel: []ModelTotal{},
	}
	byModel := map[string]*ModelTotal{}
	var tokens Tokens
	var usd Cost
	var toolNames []string
	var main []mainRequest
	for _, r := range s.Requests {
		if r.Tokens.Input+r.Tokens.Output+r.Tokens.CacheRead+r.Tokens.CacheWrite == 0 {
			out.MissingUsageRequests++
			continue
		}
		out.Requests++
		main = append(main, mainRequest{ts: r.Timestamp, model: r.Model})
		toolNames = append(toolNames, r.toolNames...)
		tokens.Input += r.Tokens.Input
		tokens.Output += r.Tokens.Output
		tokens.CacheRead += r.Tokens.CacheRead
		tokens.CacheWrite += r.Tokens.CacheWrite
		usd.Input += r.Cost.Input
		usd.Output += r.Cost.Output
		usd.CacheRead += r.Cost.CacheRead
		usd.CacheWrite += r.Cost.CacheWrite
		usd.Total += r.Cost.Total
		m := byModel[r.Model]
		if m == nil {
			m = &ModelTotal{Model: r.Model, ModelPriced: true}
			byModel[r.Model] = m
		}
		m.ModelPriced = m.ModelPriced && r.ModelPriced
		m.Tokens.Input += r.Tokens.Input
		m.Tokens.Output += r.Tokens.Output
		m.Tokens.CacheRead += r.Tokens.CacheRead
		m.Tokens.CacheWrite += r.Tokens.CacheWrite
		m.CostTotal += r.Cost.Total
		w5, w1 := r.Tokens.CacheWriteSplit()
		m.CacheWrite5mTokens += w5
		m.CacheWrite1hTokens += w1
	}
	for _, m := range byModel {
		out.ByModel = append(out.ByModel, *m)
	}
	sort.Slice(out.ByModel, func(i, j int) bool {
		if out.ByModel[i].CostTotal != out.ByModel[j].CostTotal {
			return out.ByModel[i].CostTotal > out.ByModel[j].CostTotal
		}
		return out.ByModel[i].Model < out.ByModel[j].Model
	})
	out.Totals = SessionTotal{
		Input: tokens.Input, Output: tokens.Output, CacheRead: tokens.CacheRead,
		CacheWrite: tokens.CacheWrite, CostTotal: usd.Total, Currency: Currency,
	}
	out.Tools = summarizeToolNames(toolNames)
	out.ModelChanges, out.SubagentModels = modelChanges(main), []SubagentModel{}
	if len(out.ByModel) > 0 {
		top := out.ByModel[0]
		out.Signals = computeSignals(tokens, usd, top.Model, top.ModelPriced, out.Tools.Total)
	}
	return out
}
