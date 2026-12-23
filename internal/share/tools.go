package share

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
)

// toolStep turns a tool call into a step a reader can follow, using one shape
// for the same action in Claude Code and Cursor.
func toolStep(name string, input json.RawMessage, cwd string) Step {
	st := Step{Type: StepTool, Name: name}
	var in map[string]interface{}
	_ = json.Unmarshal(input, &in)
	str := func(keys ...string) string {
		for _, k := range keys {
			if s, ok := in[k].(string); ok && s != "" {
				return s
			}
		}
		return ""
	}
	touches := func(p string) {
		if p != "" && !filepath.IsAbs(p) && cwd != "" {
			p = filepath.Join(cwd, p)
		}
		st.path = p
		st.sensitive = isSensitivePath(p)
	}
	file := func() {
		st.Label = str("file_path", "path", "notebook_path")
		touches(st.Label)
	}

	switch name {
	case "Bash", "Shell", "PowerShell":
		st.Kind = "shell"
		st.Body = str("command")
		st.Label = str("description")
		if st.Label == "" {
			st.Label = firstLine(st.Body)
		}
		st.sensitive = touchesSensitivePath(st.Body)
	case "Edit", "StrReplace", "MultiEdit", "NotebookEdit":
		st.Kind = "edit"
		file()
		if list, ok := in["edits"].([]interface{}); ok {
			for _, e := range list {
				if m, ok := e.(map[string]interface{}); ok {
					o, _ := m["old_string"].(string)
					n, _ := m["new_string"].(string)
					st.Diffs = append(st.Diffs, Diff{Old: o, New: n})
				}
			}
		} else {
			st.Diffs = []Diff{{Old: str("old_string"), New: str("new_string", "new_source")}}
		}
	case "Write":
		st.Kind = "write"
		file()
		st.Diffs = []Diff{{New: str("content", "contents")}}
	case "Delete":
		st.Kind = "edit"
		file()
	case "Read", "ReadFile":
		st.Kind = "read"
		file()
	case "Grep", "Glob", "LS", "SemanticSearch", "ToolSearch":
		st.Kind = "search"
		st.Label = str("pattern", "glob_pattern", "query")
		if p := str("path", "target_directory"); p != "" {
			st.Label = strings.TrimSpace(st.Label + " in " + p)
			touches(p)
		}
		// A search can name the file in its filter instead.
		st.sensitive = st.sensitive || isSensitivePath(str("glob", "pattern", "glob_pattern"))
	case "WebFetch", "WebSearch":
		st.Kind = "web"
		st.Label = str("url", "query")
		st.Body = str("prompt")
	case "Task", "Agent":
		st.Kind = "agent"
		st.Label = str("description")
		st.Body = str("prompt")
	case "ApplyPatch":
		st.Kind = "edit"
		// The whole input is the patch, as one string.
		if json.Unmarshal(input, &st.Body) != nil {
			st.Body = str("patch", "input")
		}
		if m := rePatchFile.FindStringSubmatch(st.Body); m != nil {
			st.Label = m[1]
			touches(m[1])
		}
		for _, m := range rePatchFile.FindAllStringSubmatch(st.Body, -1) {
			st.sensitive = st.sensitive || isSensitivePath(m[1])
		}
	default:
		st.Kind = "other"
		st.Label = str("description", "title", "query", "url")
		if len(in) > 0 {
			var b bytes.Buffer
			if json.Indent(&b, input, "", "  ") == nil {
				st.Body = b.String()
			}
		}
	}
	return st
}

var rePatchFile = regexp.MustCompile(`(?m)^\*\*\* (?:Add|Update|Delete) File: (.+?)\s*$`)

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[:i]) + " …"
	}
	return s
}
