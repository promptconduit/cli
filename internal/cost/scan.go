package cost

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

// ScannedRequest is one priced request read from a Claude Code transcript.
type ScannedRequest struct {
	SessionID string
	Time      time.Time
	Model     string
	Priced    bool
	// PricedAs is the model whose rates were borrowed; empty for exact rates.
	PricedAs string
	Cwd      string
	Tokens   Tokens
	USD      float64
	// Cost splits USD by kind of token.
	Cost Cost

	// Subagent is true for a request made by a subagent, and Agent is its type.
	Subagent bool
	Agent    string
	// Skill and Effort are empty in transcripts that don't record them.
	Skill  string
	Effort string
	// First marks the request that opened a main-thread transcript.
	First bool
	// Prompt is the ID of the ScannedPrompt that set this request off, or empty.
	Prompt string
	// Rebuild is set when the request paid again for context that the request
	// before it had already put in the prompt cache.
	Rebuild *Rebuild

	key      string
	promptID string // a subagent's own prompt id, resolved to Prompt after the scan
}

// Context is every input-side token the request carried.
func (r ScannedRequest) Context() int64 {
	return r.Tokens.Input + r.Tokens.CacheRead + r.Tokens.CacheWrite
}

// Causes of a Rebuild.
const (
	RebuildIdle    = "idle"         // the cache expired while the session waited
	RebuildModel   = "model_switch" // the cache belongs to one model
	RebuildChanged = "changed"      // something early in the context changed
)

// Rebuild is context sent at full price although it was cached a moment ago.
type Rebuild struct {
	Cause  string
	Tokens int64
	// USD is what the rebuild added: the price paid for Tokens less the price
	// of reading them from the cache.
	USD float64
	// Gap is the time since the request before, and TTL how long the cache
	// that request used lasts.
	Gap, TTL time.Duration
}

// rebuildMinTokens keeps the small cache misses of normal work out.
const rebuildMinTokens = 20_000

// ScannedPrompt is one prompt a person (or a script) sent to a main thread.
type ScannedPrompt struct {
	ID        string
	SessionID string
	Time      time.Time
	Cwd       string
	// Text is the raw start of the prompt, up to scannedPromptMax bytes. It is
	// not redacted.
	Text string
}

const scannedPromptMax = 8 << 10

// Scan is what ScanTranscripts read.
type Scan struct {
	Requests []ScannedRequest
	// Prompts holds every prompt of the transcripts read, including those sent
	// before the window.
	Prompts map[string]ScannedPrompt
	// Files is the number of transcripts read, and Unreadable how many of them
	// couldn't be read to the end.
	Files, Unreadable int
}

var (
	assistantMarker  = []byte(`"assistant"`)
	usageMarker      = []byte(`"usage"`)
	userMarker       = []byte(`"type":"user"`)
	toolResultMarker = []byte(`"tool_result"`)
	compactMarker    = []byte(`"compact_boundary"`)
	notifyMarker     = []byte(`<task-notification`)
	toolIDMarker     = []byte(`"id":"toolu_`)
	agentIDMarker    = []byte(`"agentId":"`)
)

// ScanTranscripts prices every Claude Code request stamped at or after from,
// across all project folders, subagent transcripts included. Each request
// counts once, even when a resumed or forked session repeats its lines in a
// second file. It only reads: nothing is written or sent.
func ScanTranscripts(table *PriceTable, from time.Time) (Scan, error) {
	dirs, err := ResolveDirs("", true)
	if err != nil {
		return Scan{}, err
	}
	var paths []string
	for _, dir := range dirs {
		// Every .jsonl below the project folder: sessions, and the subagent
		// transcripts next to them.
		_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, walkErr error) error {
			if walkErr != nil || d.IsDir() || filepath.Ext(path) != ".jsonl" {
				return nil
			}
			// A file last written before the window has no request in it.
			if info, err := d.Info(); err == nil && info.ModTime().Before(from) {
				return nil
			}
			paths = append(paths, path)
			return nil
		})
	}
	sort.Strings(paths)

	perFile := make([]fileScan, len(paths))
	jobs := make(chan int)
	var wg sync.WaitGroup
	for n := min(runtime.NumCPU(), 8); n > 0; n-- {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				perFile[i] = scanTranscript(paths[i], table, from)
			}
		}()
	}
	for i := range paths {
		jobs <- i
	}
	close(jobs)
	wg.Wait()

	// Fold in path order, so which copy of a repeated request wins is stable.
	out := Scan{Prompts: map[string]ScannedPrompt{}, Files: len(paths)}
	seen := map[string]bool{}
	alias := map[string]string{} // any prompt id -> the prompt a person sent
	bySession := map[string][]ScannedPrompt{}
	for _, f := range perFile {
		if f.err != nil {
			out.Unreadable++
		}
		for id, prompt := range f.alias {
			if _, ok := alias[id]; !ok {
				alias[id] = prompt
			}
		}
		for _, p := range f.prompts {
			if _, ok := out.Prompts[p.ID]; !ok {
				out.Prompts[p.ID] = p
				bySession[p.SessionID] = append(bySession[p.SessionID], p)
			}
		}
		for _, r := range f.reqs {
			if r.key != "" {
				if seen[r.key] {
					continue
				}
				seen[r.key] = true
			}
			out.Requests = append(out.Requests, r)
		}
	}
	for _, ps := range bySession {
		sort.SliceStable(ps, func(i, j int) bool { return ps[i].Time.Before(ps[j].Time) })
	}
	for i := range out.Requests {
		r := &out.Requests[i]
		if r.Prompt != "" {
			continue
		}
		if r.Prompt = alias[r.promptID]; r.Prompt == "" {
			// No id to follow: the session's latest prompt at the time.
			ps := bySession[r.SessionID]
			if n := sort.Search(len(ps), func(j int) bool { return ps[j].Time.After(r.Time) }); n > 0 {
				r.Prompt = ps[n-1].ID
			}
		}
	}
	return out, nil
}

// fileScan is one transcript's share of a Scan.
type fileScan struct {
	reqs    []ScannedRequest
	prompts []ScannedPrompt
	alias   map[string]string
	err     error
}

// scanTranscript returns one file's requests, the first line of each request
// id winning, as in the Watcher. On a read error it returns what it had.
func scanTranscript(path string, table *PriceTable, from time.Time) fileScan {
	out := fileScan{alias: map[string]string{}}
	f, err := os.Open(path)
	if err != nil {
		out.err = err
		return out
	}
	defer func() { _ = f.Close() }()

	// A subagent's transcript is its own thread, in a folder beside its session.
	subagentFile := strings.Contains(filepath.ToSlash(path), "/subagents/")
	fallback := sessionIDFromPath(path)
	if subagentFile {
		fallback = sessionOfSubagent(path)
	}
	agentType := ""

	var (
		last, prompt, promptID string
		prev                   *ScannedRequest
		compacted              bool
		ttl                    = 5 * time.Minute
		// launched maps a tool call or background agent to the prompt that
		// started it: its result can arrive many prompts later.
		launched = map[string]string{}
	)
	launch := func(id string) {
		if _, ok := launched[id]; !ok && id != "" && prompt != "" {
			launched[id] = prompt
		}
	}
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 100*1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		// Tool results make up most of a transcript; skip them unparsed.
		if !bytes.Contains(line, assistantMarker) || !bytes.Contains(line, usageMarker) {
			switch {
			case bytes.Contains(line, compactMarker):
				compacted = true
			case bytes.Contains(line, toolResultMarker):
				launch(quotedAfter(line, agentIDMarker, 0))
			case bytes.Contains(line, userMarker):
				if bytes.Contains(line, notifyMarker) {
					// Work a finished task sets off belongs to the task's prompt.
					for _, tag := range []string{"<tool-use-id>", "<task-id>"} {
						if from, ok := launched[tagged(line, tag)]; ok {
							prompt = from
							break
						}
					}
				}
				p, id, ok := parsePromptLine(line, fallback)
				if id != "" {
					promptID = id
				}
				if ok && !subagentFile {
					prompt = p.ID
					out.prompts = append(out.prompts, p)
				}
				if id != "" && prompt != "" {
					out.alias[id] = prompt
				}
			}
			continue
		}
		for at := line; ; {
			i := bytes.Index(at, toolIDMarker)
			if i < 0 {
				break
			}
			launch(quotedAfter(at, toolIDMarker, len("toolu_")))
			at = at[i+len(toolIDMarker):]
		}
		ev, key, ok := ParseTranscriptLine(line, table, fallback)
		if !ok || (key != "" && key == last) {
			continue
		}
		last = key
		t, err := time.Parse(time.RFC3339Nano, ev.Timestamp)
		if err != nil {
			continue
		}
		r := ScannedRequest{
			SessionID: ev.SessionID, Time: t, Model: ev.Model, Priced: ev.ModelPriced,
			PricedAs: ev.PricedAs, Cwd: ev.cwd, Tokens: ev.Tokens, USD: ev.Cost.Total, Cost: ev.Cost,
			Subagent: subagentFile || ev.sidechain, Agent: ev.agent, Skill: ev.skill, Effort: ev.effort,
			Prompt: prompt, key: key, promptID: promptID,
		}
		if r.Subagent && r.Agent == "" {
			if agentType == "" {
				agentType = subagentType(path)
			}
			r.Agent = agentType
		}
		// Older versions write subagent turns into the session's own file; they
		// don't share the main thread's cache.
		if subagentFile || !ev.sidechain {
			r.First = prev == nil && !subagentFile
			if prev != nil && !compacted {
				r.Rebuild = rebuildOf(prev, &r, ttl, table)
			}
			switch {
			case r.Tokens.CacheWrite1h > 0:
				ttl = time.Hour
			case r.Tokens.CacheWrite > 0:
				ttl = 5 * time.Minute
			}
			compacted = false
			p := r
			prev = &p
		}
		if !t.Before(from) {
			out.reqs = append(out.reqs, r)
		}
	}
	out.err = scanner.Err()
	return out
}

// quotedAfter returns the JSON string that follows marker, which may already
// hold its first `keep` characters. It is for plain ids: no escapes.
func quotedAfter(line, marker []byte, keep int) string {
	i := bytes.Index(line, marker)
	if i < 0 {
		return ""
	}
	rest := line[i+len(marker)-keep:]
	j := bytes.IndexByte(rest, '"')
	if j < 0 {
		return ""
	}
	return string(rest[:j])
}

// tagged returns the text between tag and the next "<".
func tagged(line []byte, tag string) string {
	_, rest, ok := bytes.Cut(line, []byte(tag))
	if !ok {
		return ""
	}
	id, _, _ := bytes.Cut(rest, []byte("<"))
	return string(id)
}

// rebuildOf compares a request with the one before it in the same thread. What
// the earlier one carried should now come from the cache; the part that didn't
// was paid for again.
func rebuildOf(prev, r *ScannedRequest, ttl time.Duration, table *PriceTable) *Rebuild {
	missing := min(prev.Context(), r.Context()) - r.Tokens.CacheRead
	sent := r.Tokens.Input + r.Tokens.CacheWrite
	if missing < rebuildMinTokens || sent == 0 {
		return nil
	}
	b := &Rebuild{Cause: RebuildChanged, Tokens: missing, Gap: r.Time.Sub(prev.Time), TTL: ttl}
	switch {
	case prev.Model != r.Model:
		b.Cause = RebuildModel
	case b.Gap > ttl:
		b.Cause = RebuildIdle
	}
	paid := (r.Cost.Input + r.Cost.CacheWrite) / float64(sent)
	read := 0.0
	if r.Tokens.CacheRead > 0 {
		read = r.Cost.CacheRead / float64(r.Tokens.CacheRead)
	} else if mp, ok := table.ResolvePrice(r.Model); ok {
		read = mp.CacheRead
	}
	b.USD = max(0, paid-read) * float64(missing)
	return b
}

// parsePromptLine reads a user line that holds no tool result. id is the
// line's prompt id, which the work it sets off carries too. ok is false when
// nobody typed the line: a background task reporting back, a compaction
// summary, context added by the tool.
func parsePromptLine(line []byte, sessionFallback string) (p ScannedPrompt, id string, ok bool) {
	var l struct {
		Type        string      `json:"type"`
		UUID        string      `json:"uuid"`
		PromptID    looseString `json:"promptId"`
		SessionID   string      `json:"sessionId"`
		Timestamp   string      `json:"timestamp"`
		Cwd         string      `json:"cwd"`
		IsMeta      bool        `json:"isMeta"`
		IsSummary   bool        `json:"isCompactSummary"`
		IsSidechain bool        `json:"isSidechain"`
		Origin      struct {
			Kind string `json:"kind"`
		} `json:"origin"`
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	// A type mismatch in one field still leaves the others decoded.
	_ = json.Unmarshal(line, &l)
	id = string(l.PromptID)
	if l.Type != "user" || l.IsMeta || l.IsSummary || l.IsSidechain || (l.Origin.Kind != "" && l.Origin.Kind != "human") {
		return p, id, false
	}
	text := ""
	if json.Unmarshal(l.Message.Content, &text) != nil {
		var blocks []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		_ = json.Unmarshal(l.Message.Content, &blocks)
		for _, b := range blocks {
			if b.Type == "text" && text == "" {
				text = b.Text
			}
		}
		if text == "" && len(blocks) > 0 {
			text = "(image)"
		}
	}
	trimmed := strings.TrimSpace(text)
	for _, prefix := range []string{"<task-notification", "<scheduled-wakeup", "<background-task", "<local-command-", "<bash-stdout", "[Request interrupted"} {
		if strings.HasPrefix(trimmed, prefix) {
			return p, id, false
		}
	}
	if trimmed == "" {
		return p, id, false
	}
	t, err := time.Parse(time.RFC3339Nano, l.Timestamp)
	if err != nil {
		return p, id, false
	}
	p = ScannedPrompt{ID: id, SessionID: l.SessionID, Time: t, Cwd: l.Cwd, Text: trimmed}
	if p.ID == "" {
		p.ID = l.UUID
	}
	if p.SessionID == "" {
		p.SessionID = sessionFallback
	}
	if len(p.Text) > scannedPromptMax {
		p.Text = strings.ToValidUTF8(p.Text[:scannedPromptMax], "")
	}
	return p, id, p.ID != ""
}

// sessionOfSubagent names the session a subagent transcript belongs to:
// <project>/<session>/subagents/[...]/agent-<id>.jsonl.
func sessionOfSubagent(path string) string {
	dir, _, _ := strings.Cut(filepath.ToSlash(path), "/subagents/")
	return dir[strings.LastIndexByte(dir, '/')+1:]
}

// subagentType reads a subagent's type from the file Claude Code writes next
// to its transcript, for versions that don't record it on each request.
func subagentType(path string) string {
	var meta struct {
		AgentType string `json:"agentType"`
	}
	if data, err := os.ReadFile(strings.TrimSuffix(path, ".jsonl") + ".meta.json"); err == nil {
		_ = json.Unmarshal(data, &meta)
	}
	if meta.AgentType == "" {
		return "subagent"
	}
	return meta.AgentType
}
