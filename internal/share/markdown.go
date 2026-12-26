package share

import (
	"fmt"
	"strings"
)

// MarkdownFooter ends every Markdown export; `share --out` recognises its own
// files by it, so changing it makes older exports look like someone else's.
const MarkdownFooter = "\n---\nRecorded with [PromptConduit](https://promptconduit.dev). Secrets and personal details were masked before export.\n"

// Markdown returns the document as a file to commit next to the code, for a
// reader who asks for the prompt history in the repository.
func Markdown(d *Doc) []byte {
	var b strings.Builder
	p := func(format string, a ...interface{}) { _, _ = fmt.Fprintf(&b, format, a...) }
	s := d.Stats()
	p("# %s: prompt history\n\n", d.Title)
	if d.Author != "" {
		p("By %s. ", d.Author)
	}
	p("%d prompts in %d sessions, %d tool calls, %d files changed.\n", s.Prompts, s.Sessions, s.ToolCalls, s.FilesChanged)
	if d.Note != "" {
		p("\n%s\n", d.Note)
	}
	for i, ses := range d.Sessions {
		p("\n## Session %d: %s", i+1, toolName(ses.Tool))
		if len(ses.StartedAt) >= 10 {
			p(", %s", ses.StartedAt[:10])
		}
		p("\n")
		for _, t := range ses.Turns {
			switch {
			case t.Hidden:
				p("\n### Prompt %d\n\n_The author hid this prompt and the work that followed._\n", t.N)
				continue
			case t.N > 0:
				p("\n### Prompt %d\n\n", t.N)
				for _, line := range strings.Split(t.Prompt, "\n") {
					p("%s\n", strings.TrimRight("> "+line, " "))
				}
				if t.Images > 0 {
					p(">\n> _(%d image attached)_\n", t.Images)
				}
			}
			inList := false
			for _, st := range t.Steps {
				if st.Type != StepTool {
					p("\n%s\n", st.Text)
					inList = false
					continue
				}
				if !inList {
					p("\n")
					inList = true
				}
				p("- %s", st.Name)
				if st.Label != "" {
					p(" %s", codeSpan(st.Label))
				}
				if st.Kind == "shell" && st.Body != "" && firstLine(st.Body) != st.Label {
					p(": %s", codeSpan(cutLine(st.Body, maxLabel)))
				}
				if st.Error {
					p(" (failed)")
				}
				p("\n")
				if st.Output != "" {
					fence := "```"
					for strings.Contains(st.Output, fence) {
						fence += "`"
					}
					p("\n  %s\n  %s\n  %s\n\n", fence, strings.ReplaceAll(strings.TrimRight(st.Output, "\n"), "\n", "\n  "), fence)
				}
			}
		}
	}
	b.WriteString(MarkdownFooter)
	return []byte(b.String())
}

func toolName(t string) string {
	switch t {
	case "claude-code":
		return "Claude Code"
	case "cursor":
		return "Cursor"
	}
	return t
}

// codeSpan quotes s as inline code, whatever backticks it holds.
func codeSpan(s string) string {
	tick := "`"
	for strings.Contains(s, tick) {
		tick += "`"
	}
	if len(tick) > 1 {
		return tick + " " + s + " " + tick
	}
	return tick + s + tick
}
