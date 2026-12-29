package sync

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"time"

	"github.com/promptconduit/cli/internal/cost"
	"github.com/promptconduit/cli/internal/git"
)

// PiParser reads Pi's session files (https://github.com/earendil-works/pi)
// for local skill detection. `/fork` and `/clone` copy earlier entries into a
// new file, so the files are read together, oldest session first, and an
// entry belongs only to the first session holding it.
type PiParser struct {
	dirs   []string
	parsed map[string]*ParsedConversation // by path, filled by GetTranscriptPaths
}

// NewPiParser creates a parser over Pi's session folders (cost.PiSessionDirs).
func NewPiParser(dirs []string) *PiParser { return &PiParser{dirs: dirs} }

func (p *PiParser) GetToolName() string { return cost.ToolPi }

// GetTranscriptPaths returns the sessions with a prompt of their own, newest
// first. A clone nobody typed into isn't one.
func (p *PiParser) GetTranscriptPaths() ([]string, error) {
	type file struct {
		path   string
		header piSessionEntry
		mtime  time.Time
	}
	var files []file
	for _, path := range cost.PiSessionFiles(p.dirs, time.Time{}) {
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		if h, ok := readPiHeader(path); ok {
			files = append(files, file{path, h, info.ModTime()})
		}
	}
	sort.SliceStable(files, func(i, j int) bool { return files[i].header.olderThan(files[j].header) })

	p.parsed = map[string]*ParsedConversation{}
	seen := piSeen{}
	kept := files[:0]
	for _, f := range files {
		conv, err := parsePiSession(f.path, seen)
		if err != nil || !hasUserPrompt(conv) {
			continue
		}
		p.parsed[f.path] = conv
		kept = append(kept, f)
	}
	sort.SliceStable(kept, func(i, j int) bool { return kept[i].mtime.After(kept[j].mtime) })
	paths := make([]string, len(kept))
	for i, f := range kept {
		paths[i] = f.path
	}
	return paths, nil
}

// ParseFile returns the session as GetTranscriptPaths read it, without copied
// history. A path it didn't list is parsed on its own.
func (p *PiParser) ParseFile(path string) (*ParsedConversation, error) {
	if conv, ok := p.parsed[path]; ok {
		return conv, nil
	}
	return parsePiSession(path, piSeen{})
}

// piSeen holds the keys of entries and prompts already attributed.
type piSeen map[string]bool

// first reports whether key is new, and remembers it.
func (s piSeen) first(key string) bool {
	if s[key] {
		return false
	}
	s[key] = true
	return true
}

type piSessionEntry struct {
	Type      string `json:"type"`
	ID        string `json:"id"`
	ParentID  string `json:"parentId"`
	Timestamp string `json:"timestamp"`
	Cwd       string `json:"cwd"`  // session header
	Name      string `json:"name"` // session_info
	// ParentSession is set in the header of a fork or clone.
	ParentSession string `json:"parentSession"`
	Message       *struct {
		Role       string          `json:"role"`
		Content    json.RawMessage `json:"content"`
		Model      string          `json:"model"`
		ToolCallID string          `json:"toolCallId"`
		IsError    bool            `json:"isError"`
	} `json:"message"`
}

// olderThan orders session headers oldest first. The oldest session holding a
// copied entry owns it, so both Pi parsers must use this order.
func (e piSessionEntry) olderThan(o piSessionEntry) bool {
	if e.Timestamp != o.Timestamp {
		return e.Timestamp < o.Timestamp
	}
	return e.ID < o.ID
}

func readPiHeader(path string) (h piSessionEntry, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return h, false
	}
	defer func() { _ = f.Close() }()
	line, err := bufio.NewReader(f).ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return h, false
	}
	return h, json.Unmarshal(line, &h) == nil && h.Type == "session" && h.ID != ""
}

// parsePiSession reads one session, skipping entries already in seen.
// Compaction and branch summaries are left out: they retell history that may
// have been copied. Malformed lines are skipped (Pi may be writing one).
func parsePiSession(path string, seen piSeen) (*ParsedConversation, error) {
	header, ok := readPiHeader(path)
	if !ok {
		return nil, fmt.Errorf("%s is not a Pi session", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	hash, err := CalculateFileHash(path)
	if err != nil {
		return nil, err
	}

	conv := &ParsedConversation{
		SessionID: header.ID, Tool: cost.ToolPi, StartedAt: header.Timestamp, EndedAt: header.Timestamp,
		WorkingDirectory: header.Cwd, SourceFilePath: path, SourceFileHash: hash,
	}
	if header.Cwd != "" {
		conv.RepoName = git.GetRepoName(header.Cwd)
	}
	r := bufio.NewReaderSize(f, 256<<10)
	for {
		line, rerr := r.ReadBytes('\n')
		var e piSessionEntry
		if len(bytes.TrimSpace(line)) > 0 && json.Unmarshal(line, &e) == nil && e.Type != "session" {
			conv.addPiEntry(e, seen)
		}
		if errors.Is(rerr, io.EOF) {
			return conv, nil
		}
		if rerr != nil {
			return nil, rerr
		}
	}
}

func (c *ParsedConversation) addPiEntry(e piSessionEntry, seen piSeen) {
	// Ids are short, so the timestamp is part of the key; copies keep both.
	// Version 1 files have no ids, and are counted whole.
	if e.ID != "" && !seen.first(e.key()) {
		return
	}
	if e.Timestamp != "" {
		c.EndedAt = e.Timestamp
	}
	if e.Type == "session_info" {
		c.Title = e.Name
		return
	}
	if e.Type != "message" || e.Message == nil {
		return
	}
	add := func(m ParsedMessage) {
		m.UUID, m.ParentUUID, m.Timestamp, m.SequenceNumber = e.ID, e.ParentID, e.Timestamp, len(c.Messages)
		m.Role = e.Message.Role
		c.Messages = append(c.Messages, m)
	}
	text := extractTextContent(e.Message.Content)
	switch e.Message.Role {
	case "user":
		text = piSkillCommand(text)
		// Sending the same prompt again from the same point (/tree or /fork,
		// then resend) is a retry, not repeated work.
		if e.ParentID != "" && !seen.first("retry:"+e.ParentID+"@"+text) {
			return
		}
		add(ParsedMessage{Type: "user", Content: text})
	case "assistant":
		if text != "" {
			add(ParsedMessage{Type: "assistant", Content: text, Model: e.Message.Model})
		}
		var blocks []struct {
			Type      string          `json:"type"`
			ID        string          `json:"id"`
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		_ = json.Unmarshal(e.Message.Content, &blocks)
		for _, b := range blocks {
			if b.Type == "toolCall" {
				add(ParsedMessage{Type: "assistant", Model: e.Message.Model, ToolName: b.Name, ToolUseID: b.ID, ToolInput: string(b.Arguments)})
			}
		}
	case "toolResult":
		success := !e.Message.IsError
		add(ParsedMessage{Type: "tool_result", ToolUseID: e.Message.ToolCallID, ToolResult: text, ToolResultSuccess: &success})
	}
}

// piSkillBlock is how Pi stores a prompt typed as `/skill:name args`: the
// whole skill, then the args.
var piSkillBlock = regexp.MustCompile(`(?s)^<skill name="([^"]+)" location="[^"]*">\n.*?\n</skill>(?:\n\n(.+))?$`)

// piSkillCommand turns an expanded skill back into what was typed, so a
// skill's own text isn't taken for something the user keeps asking.
func piSkillCommand(text string) string {
	m := piSkillBlock.FindStringSubmatch(text)
	if m == nil {
		return text
	}
	if m[2] == "" {
		return "/skill:" + m[1]
	}
	return "/skill:" + m[1] + " " + m[2]
}

func hasUserPrompt(c *ParsedConversation) bool {
	for _, m := range c.Messages {
		if m.Type == "user" && m.Content != "" {
			return true
		}
	}
	return false
}

var _ Parser = (*PiParser)(nil)
