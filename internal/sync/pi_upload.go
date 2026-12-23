package sync

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/promptconduit/cli/internal/cost"
	"github.com/promptconduit/cli/internal/eventlog"
)

// PiUploadParser reads Pi's session files for upload: each message is one raw
// entry line. `/fork` and `/clone` copy earlier entries, so an entry belongs
// only to the oldest session holding it, as in the local cost reports, and
// nothing is uploaded twice.
type PiUploadParser struct {
	dirs  []string
	owner map[string]string // entry key -> path of the oldest session holding it
}

// NewPiUploadParser creates a parser over Pi's session folders.
func NewPiUploadParser(dirs []string) *PiUploadParser { return &PiUploadParser{dirs: dirs} }

func (p *PiUploadParser) GetToolName() string { return cost.ToolPi }

// GetTranscriptPaths returns the sessions with entries of their own, newest
// first.
func (p *PiUploadParser) GetTranscriptPaths() ([]string, error) {
	files := p.scan("")
	own := map[string]bool{}
	for _, path := range p.owner {
		own[path] = true
	}
	written := map[string]time.Time{}
	paths := []string{}
	for _, path := range files {
		if info, err := os.Stat(path); err == nil && own[path] {
			written[path] = info.ModTime()
			paths = append(paths, path)
		}
	}
	sort.SliceStable(paths, func(i, j int) bool { return written[paths[i]].After(written[paths[j]]) })
	return paths, nil
}

// scan finds each entry's owner, over every session in the folders plus extra
// (which may be in a folder only `pi --session-dir` names). It returns the
// session files, oldest session first.
func (p *PiUploadParser) scan(extra string) []string {
	dirs := p.dirs
	if extra != "" {
		dirs = append(append([]string{}, dirs...), filepath.Dir(extra))
	}
	type file struct {
		path   string
		header piSessionEntry
	}
	var files []file
	seen := map[string]bool{}
	for _, path := range cost.PiSessionFiles(dirs, time.Time{}) {
		// The same folder can be reached through a symlink.
		real := realPath(path)
		if h, ok := readPiHeader(path); ok && !seen[real] {
			seen[real] = true
			files = append(files, file{path, h})
		}
	}
	sort.SliceStable(files, func(i, j int) bool {
		a, b := files[i].header, files[j].header
		if a.Timestamp != b.Timestamp {
			return a.Timestamp < b.Timestamp
		}
		return a.ID < b.ID
	})
	p.owner = map[string]string{}
	paths := make([]string, 0, len(files))
	for _, f := range files {
		paths = append(paths, f.path)
		data, err := os.ReadFile(f.path)
		if err != nil {
			continue
		}
		eachPiEntry(data, func(_ int, _ []byte, e piSessionEntry) {
			if _, taken := p.owner[e.key()]; !taken {
				p.owner[e.key()] = f.path
			}
		})
	}
	return paths
}

// ParseFile returns the session's header and its own entries, one message per
// line. SequenceNumber is the line's place in the file, so it stays the same
// as the session grows.
func (p *PiUploadParser) ParseFile(path string) (*ParsedConversation, error) {
	header, ok := readPiHeader(path)
	if !ok {
		return nil, fmt.Errorf("%s is not a Pi session", path)
	}
	// Only a fork or clone (it names its parent) can hold copied entries, so
	// any other session needs no look at the rest.
	if p.owner == nil && header.ParentSession != "" {
		p.scan(path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	conv := &ParsedConversation{
		SessionID: header.ID, Tool: cost.ToolPi, StartedAt: header.Timestamp, EndedAt: header.Timestamp,
		WorkingDirectory: header.Cwd, SourceFilePath: path, SourceFileHash: hex.EncodeToString(sum[:]),
	}
	real := realPath(path)
	eachPiEntry(data, func(n int, line []byte, e piSessionEntry) {
		if owner, known := p.owner[e.key()]; known && owner != path && realPath(owner) != real {
			return
		}
		m := ParsedMessage{UUID: e.ID, ParentUUID: e.ParentID, Type: e.Type, Timestamp: e.Timestamp, SequenceNumber: n, RawJSON: string(eventlog.OmitImages(line))}
		if e.Message != nil {
			m.Role = e.Message.Role
			if m.Role == "user" {
				m.Content = piSkillCommand(extractTextContent(e.Message.Content))
			}
		}
		conv.EndedAt = e.Timestamp
		conv.Messages = append(conv.Messages, m)
	})
	if len(conv.Messages) > 0 { // the header carries the folder
		line, _, _ := bytes.Cut(data, []byte("\n"))
		head := ParsedMessage{Type: "session", Timestamp: header.Timestamp, RawJSON: string(bytes.TrimSpace(line))}
		conv.Messages = append([]ParsedMessage{head}, conv.Messages...)
	}
	return conv, nil
}

// eachPiEntry calls fn for every entry worth uploading, with its line number.
// Left out: settings changes, the system prompt, and what extensions store or
// inject. So are entries without an id (version 1 files): Pi gives them one
// when it next opens the session, and sent before that they would count twice.
func eachPiEntry(data []byte, fn func(n int, line []byte, e piSessionEntry)) {
	for n := 0; len(data) > 0; n++ {
		var line []byte
		line, data, _ = bytes.Cut(data, []byte("\n"))
		line = bytes.TrimSpace(line)
		var e piSessionEntry
		if len(line) == 0 || json.Unmarshal(line, &e) != nil || e.ID == "" {
			continue // Pi may be writing the last line right now
		}
		switch e.Type {
		case "session_info", "usage", "compaction", "branch_summary":
			fn(n, line, e)
		case "message":
			if e.Message != nil && (e.Message.Role == "user" || e.Message.Role == "assistant" || e.Message.Role == "toolResult") {
				fn(n, line, e)
			}
		}
	}
}

// key identifies an entry across copies. Ids are short, so the timestamp is
// part of it; /fork and /clone keep both.
func (e piSessionEntry) key() string { return e.ID + "@" + e.Timestamp }

func realPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

// PiSessionID is the id in a Pi session file's header, "" for any other file.
func PiSessionID(path string) string {
	h, _ := readPiHeader(path)
	if h.Type != "session" {
		return ""
	}
	return h.ID
}

var _ Parser = (*PiUploadParser)(nil)
