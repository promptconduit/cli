package share

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// source is one transcript file that belongs to the project.
type source struct {
	tool string // claude-code or cursor
	path string
}

func (s source) id() string { return strings.TrimSuffix(filepath.Base(s.path), ".jsonl") }

// findTranscripts lists the Claude Code and Cursor transcripts recorded in
// one of roots (spellings of the same project directory) or below it.
func findTranscripts(home string, roots []string) []source {
	var out []source
	seen := map[string]bool{}
	add := func(tool, path string) {
		if !seen[path] {
			seen[path] = true
			out = append(out, source{tool, path})
		}
	}

	claude := filepath.Join(home, ".claude", "projects")
	for _, dir := range subdirs(claude) {
		name := filepath.Base(dir)
		for _, root := range roots {
			enc := encodePath(root)
			if name != enc && !strings.HasPrefix(name, enc+"-") {
				continue
			}
			files, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
			for _, f := range files {
				// The folder name is ambiguous (/x/app-two also starts with
				// /x/app-), so the directory recorded inside decides.
				if cwd := firstCwd(f); cwd != "" && under(root, cwd) {
					add("claude-code", f)
				}
			}
		}
	}

	// Cursor transcripts record no directory. The folder name must match
	// exactly, and because ~/my-app and ~/my/app share one, cursorBelongs then
	// looks for proof inside.
	cursor := filepath.Join(home, ".cursor", "projects")
	for _, dir := range subdirs(cursor) {
		for _, root := range roots {
			if filepath.Base(dir) != strings.Trim(encodePath(root), "-") {
				continue
			}
			for _, pattern := range []string{"*.jsonl", filepath.Join("*", "*.jsonl")} {
				files, _ := filepath.Glob(filepath.Join(dir, "agent-transcripts", pattern))
				for _, f := range files {
					if cursorBelongs(f, root, roots) {
						add("cursor", f)
					}
				}
			}
		}
	}
	return out
}

var reAbsPath = regexp.MustCompile(`(?:/|[A-Za-z]:\\{1,2})[^\s"'` + "`" + `<>|*?:]+`)

// cursorBelongs reports whether a transcript in the Cursor folder named after
// root was recorded in root, and not in another directory whose name encodes
// the same way. Paths in the transcript decide; without any, the transcript
// counts only when no such directory exists.
func cursorBelongs(file, root string, roots []string) bool {
	enc := encodePath(root)
	ours, theirs := false, false
	_ = eachLine(file, func(line []byte) error {
		for _, p := range reAbsPath.FindAllString(string(line), -1) {
			p = strings.ReplaceAll(p, `\\`, `\`)
			if underAny(roots, p) {
				ours = true
				return errStop
			}
			if e := encodePath(p); e == enc || strings.HasPrefix(e, enc+"-") {
				theirs = true
			}
		}
		return nil
	})
	return ours || !theirs && !hasTwin(root)
}

// hasTwin reports whether another existing directory encodes to the same
// folder name as root.
func hasTwin(root string) bool {
	vol := filepath.VolumeName(root) + string(filepath.Separator)
	want := encodePath(strings.TrimPrefix(root, vol))
	var walk func(dir, rest string) bool
	walk = func(dir, rest string) bool {
		for _, sub := range subdirs(dir) {
			e := encodePath(filepath.Base(sub))
			if e == rest && sub != root {
				return true
			}
			if strings.HasPrefix(rest, e+"-") && walk(sub, rest[len(e)+1:]) {
				return true
			}
		}
		return false
	}
	return walk(vol, want)
}

func subdirs(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out
}

// encodePath mirrors how both tools name a project folder: every character
// that isn't a letter or digit becomes a dash.
func encodePath(p string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '-'
	}, p)
}

func under(base, p string) bool {
	rel, err := filepath.Rel(base, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// errStop ends eachLine early without an error.
var errStop = errors.New("stop")

// eachLine calls fn with every line of a file, however long.
func eachLine(path string, fn func(line []byte) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	r := bufio.NewReaderSize(f, 256*1024)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			if ferr := fn(line); ferr != nil {
				if errors.Is(ferr, errStop) {
					return nil
				}
				return ferr
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func firstCwd(path string) string {
	var cwd string
	_ = eachLine(path, func(line []byte) error {
		var rec struct {
			Cwd string `json:"cwd"`
		}
		if json.Unmarshal(line, &rec) == nil && rec.Cwd != "" {
			cwd = rec.Cwd
			return errStop
		}
		return nil
	})
	return cwd
}

// block is one content block of a message, in either tool's transcript.
type block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

// blocks decodes message content, which is a string or a list of blocks.
func blocks(raw json.RawMessage) []block {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return []block{{Type: "text", Text: s}}
	}
	var bs []block
	_ = json.Unmarshal(raw, &bs)
	return bs
}

func blockText(raw json.RawMessage) string {
	var parts []string
	for _, b := range blocks(raw) {
		if b.Type == "text" && b.Text != "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// reader assembles turns from transcript lines.
type reader struct {
	ses   Session
	cwd   string
	calls map[string][2]int // tool call id -> turn, step
	seen  map[string]bool   // line ids already read, across files
}

func (r *reader) prompt(at, text string, images int) {
	r.ses.Turns = append(r.ses.Turns, Turn{At: at, Prompt: text, Images: images, cwd: r.cwd})
}

// turn returns the current turn. A transcript can open with the assistant (a
// forked session): that work goes under a turn with no prompt.
func (r *reader) turn() *Turn {
	if len(r.ses.Turns) == 0 {
		r.ses.Turns = append(r.ses.Turns, Turn{})
	}
	return &r.ses.Turns[len(r.ses.Turns)-1]
}

func (r *reader) step(s Step) {
	t := r.turn()
	t.Steps = append(t.Steps, s)
}

func (r *reader) tool(b block) {
	r.step(toolStep(b.Name, b.Input, r.cwd))
	if b.ID != "" {
		r.calls[b.ID] = [2]int{len(r.ses.Turns) - 1, len(r.turn().Steps) - 1}
	}
}

func (r *reader) result(b block) {
	at, ok := r.calls[b.ToolUseID]
	if !ok {
		return
	}
	st := &r.ses.Turns[at[0]].Steps[at[1]]
	st.rawOutput = blockText(b.Content)
	st.Error = b.IsError
}

func (r *reader) time(at string) {
	if at == "" {
		return
	}
	if r.ses.StartedAt == "" || at < r.ses.StartedAt {
		r.ses.StartedAt = at
	}
	if at > r.ses.EndedAt {
		r.ses.EndedAt = at
	}
}

func (r *reader) model(m string) {
	if m == "" || strings.HasPrefix(m, "<") {
		return
	}
	for _, have := range r.ses.Models {
		if have == m {
			return
		}
	}
	r.ses.Models = append(r.ses.Models, m)
}

// read parses one transcript. seen carries line ids across files, because a
// forked session starts with a copy of the one it came from.
func read(src source, seen map[string]bool) (Session, error) {
	r := &reader{
		ses:   Session{Tool: src.tool, id: src.id()},
		calls: map[string][2]int{},
		seen:  seen,
	}
	line := r.claudeLine
	if src.tool == "cursor" {
		line = r.cursorLine
	}
	err := eachLine(src.path, func(b []byte) error { line(b); return nil })
	return r.ses, err
}

type claudeRecord struct {
	Type        string `json:"type"`
	UUID        string `json:"uuid"`
	Timestamp   string `json:"timestamp"`
	Cwd         string `json:"cwd"`
	IsMeta      bool   `json:"isMeta"`
	IsSidechain bool   `json:"isSidechain"`
	IsSummary   bool   `json:"isCompactSummary"`
	IsHiddenUI  bool   `json:"isVisibleInTranscriptOnly"`
	SourceTool  string `json:"sourceToolUseID"`
	Origin      *struct {
		Kind string `json:"kind"`
	} `json:"origin"`
	Message struct {
		Model   string          `json:"model"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	Attachment struct {
		Type        string          `json:"type"`
		CommandMode string          `json:"commandMode"`
		Prompt      json.RawMessage `json:"prompt"`
		IsMeta      bool            `json:"isMeta"`
		Origin      *struct {
			Kind string `json:"kind"`
		} `json:"origin"`
	} `json:"attachment"`
}

func (r *reader) claudeLine(line []byte) {
	var rec claudeRecord
	if json.Unmarshal(line, &rec) != nil || rec.IsSidechain {
		return
	}
	switch rec.Type {
	case "user", "assistant", "attachment":
	default:
		return
	}
	if rec.UUID != "" {
		if r.seen[rec.UUID] {
			return
		}
		r.seen[rec.UUID] = true
	}
	if rec.Cwd != "" && rec.Cwd != r.cwd {
		r.cwd = rec.Cwd
		r.ses.cwds = append(r.ses.cwds, rec.Cwd)
	}

	switch rec.Type {
	case "attachment":
		// A prompt typed while the assistant was still working.
		a := rec.Attachment
		if a.Type != "queued_command" || a.CommandMode != "prompt" || a.IsMeta || (a.Origin != nil && a.Origin.Kind != "human") {
			return
		}
		if text := cleanPrompt(blockText(a.Prompt)); text != "" {
			r.time(rec.Timestamp)
			r.prompt(rec.Timestamp, text, 0)
		}
	case "assistant":
		r.time(rec.Timestamp)
		r.model(rec.Message.Model)
		for _, b := range blocks(rec.Message.Content) {
			switch b.Type {
			case "text":
				if t := strings.TrimSpace(b.Text); t != "" {
					r.step(Step{Type: StepText, Text: t})
				}
			case "tool_use":
				r.tool(b)
			}
		}
	case "user":
		var texts []string
		images := 0
		for _, b := range blocks(rec.Message.Content) {
			switch b.Type {
			case "tool_result":
				r.result(b)
			case "image":
				images++
			case "text":
				texts = append(texts, b.Text)
			}
		}
		injected := rec.IsMeta || rec.IsSummary || rec.IsHiddenUI || rec.SourceTool != "" || (rec.Origin != nil && rec.Origin.Kind != "human")
		if injected || (len(texts) == 0 && images == 0) {
			return
		}
		text := strings.TrimSpace(strings.Join(texts, "\n"))
		if strings.HasPrefix(text, "[Request interrupted by user") {
			r.step(Step{Type: StepNote, Text: "Interrupted by the author"})
			return
		}
		if text = cleanPrompt(text); text != "" || images > 0 {
			r.time(rec.Timestamp)
			r.prompt(rec.Timestamp, text, images)
		}
	}
}

var (
	reInjected = regexp.MustCompile(`(?s)<(system-reminder|local-command-caveat|local-command-stdout|local-command-stderr|bash-stdout|bash-stderr|task-notification|ide_opened_file|ide_selection)>.*?</(?:system-reminder|local-command-caveat|local-command-stdout|local-command-stderr|bash-stdout|bash-stderr|task-notification|ide_opened_file|ide_selection)>`)
	reCommand  = regexp.MustCompile(`(?s)<command-name>\s*(.*?)\s*</command-name>`)
	reArgs     = regexp.MustCompile(`(?s)<command-args>\s*(.*?)\s*</command-args>`)
	reBashIn   = regexp.MustCompile(`(?s)<bash-input>\s*(.*?)\s*</bash-input>`)
	reQuery    = regexp.MustCompile(`(?s)<user_query>\s*(.*?)\s*</user_query>`)
	reStamp    = regexp.MustCompile(`<timestamp>([^<]+)</timestamp>`)
)

// cleanPrompt returns what the author typed, without what the tool wrapped
// around it. A slash command reads as it was typed.
func cleanPrompt(s string) string {
	s = reInjected.ReplaceAllString(s, "")
	if m := reCommand.FindStringSubmatch(s); m != nil {
		cmd := m[1]
		if a := reArgs.FindStringSubmatch(s); a != nil && a[1] != "" {
			cmd += " " + a[1]
		}
		return strings.TrimSpace(cmd)
	}
	if m := reBashIn.FindStringSubmatch(s); m != nil {
		return "! " + m[1]
	}
	return strings.TrimSpace(s)
}

type cursorRecord struct {
	Role    string `json:"role"`
	Message struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

func (r *reader) cursorLine(line []byte) {
	var rec cursorRecord
	if json.Unmarshal(line, &rec) != nil {
		return
	}
	bs := blocks(rec.Message.Content)
	switch rec.Role {
	case "user":
		var texts []string
		images := 0
		for _, b := range bs {
			switch b.Type {
			case "text":
				texts = append(texts, b.Text)
			case "image":
				images++
			}
		}
		text := strings.Join(texts, "\n")
		at := ""
		if m := reStamp.FindStringSubmatch(text); m != nil {
			at = cursorTime(m[1])
		}
		if m := reQuery.FindStringSubmatch(text); m != nil {
			text = m[1]
		} else {
			text = reStamp.ReplaceAllString(text, "")
		}
		if text = cleanPrompt(text); text != "" || images > 0 {
			r.time(at)
			r.prompt(at, text, images)
		}
	case "assistant":
		for _, b := range bs {
			switch b.Type {
			case "text":
				// Cursor writes this where it left out the model's reasoning.
				if t := strings.TrimSpace(strings.ReplaceAll(b.Text, "[REDACTED]", "")); t != "" {
					r.step(Step{Type: StepText, Text: t})
				}
			case "tool_use":
				r.tool(b)
			}
		}
	}
}

var reZone = regexp.MustCompile(`^(.*?)\s*\(UTC([+-]\d{1,2})(?::(\d{2}))?\)$`)

// cursorTime reads "Tuesday, Jul 21, 2026, 1:22 AM (UTC-4)" as RFC 3339 in
// UTC, or returns "" when it can't.
func cursorTime(s string) string {
	s = strings.TrimSpace(s)
	loc := time.UTC
	if m := reZone.FindStringSubmatch(s); m != nil {
		h, _ := strconv.Atoi(m[2])
		min, _ := strconv.Atoi(m[3])
		if strings.HasPrefix(m[2], "-") {
			min = -min
		}
		loc = time.FixedZone("", h*3600+min*60)
		s = m[1]
	} else {
		s = strings.TrimSpace(strings.TrimSuffix(s, "(UTC)"))
	}
	t, err := time.ParseInLocation("Monday, Jan 2, 2006, 3:04 PM", s, loc)
	if err != nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}
