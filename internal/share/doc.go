// Package share turns the AI coding sessions of one project into a document
// its author can hand to someone else: the prompts, the replies and the tool
// calls, with secrets and personal paths taken out before anything leaves the
// machine.
//
// The flow is build -> preview -> publish. Build reads transcripts from disk
// and writes a draft; the draft is what the preview shows and, byte for byte,
// what publish uploads. Nothing here talks to the network.
package share

// Schema is the version of the document format. The service and the viewer
// read it, so changes are additive only.
const Schema = 1

// Doc is one shareable record of how a project was built.
type Doc struct {
	folders []string // see startFolders; not part of the page

	Schema    int    `json:"schema"`
	Title     string `json:"title"`
	Author    string `json:"author,omitempty"`
	RepoURL   string `json:"repo_url,omitempty"`
	Note      string `json:"note,omitempty"`
	CreatedAt string `json:"created_at" share:"fixed"`
	Generator string `json:"generator" share:"fixed"`
	// Outputs reports whether tool output was included. When false the viewer
	// says so, rather than leaving a reader to wonder.
	Outputs    bool        `json:"outputs"`
	Redactions []Redaction `json:"redactions"`
	Sessions   []Session   `json:"sessions"`
}

// Redaction counts how often one kind of value was masked.
type Redaction struct {
	Kind  string `json:"kind"`
	Count int    `json:"count"`
}

// Session is one conversation with an assistant.
type Session struct {
	Tool      string   `json:"tool" share:"fixed"`
	Models    []string `json:"models,omitempty"`
	StartedAt string   `json:"started_at,omitempty" share:"fixed"`
	EndedAt   string   `json:"ended_at,omitempty" share:"fixed"`
	Turns     []Turn   `json:"turns"`
	// id is the transcript's session id: used to pick sessions, never shared.
	id string
	// cwds are the directories it ran in, for telling projects apart.
	cwds []string
}

// Turn is one prompt and everything the assistant did in answer to it.
type Turn struct {
	// N numbers prompts across the whole document. It is assigned before
	// anything is hidden, so a number seen in a preview still means the same
	// prompt on the next run.
	N      int    `json:"n"`
	At     string `json:"at,omitempty"`
	Prompt string `json:"prompt"`
	Images int    `json:"images,omitempty"`
	// Hidden marks a prompt its author left out. The gap stays visible.
	Hidden bool   `json:"hidden,omitempty"`
	Steps  []Step `json:"steps,omitempty"`

	cwd     string
	outside bool // hidden because it was typed in another directory
}

// Step types.
const (
	StepText = "text"
	StepTool = "tool"
	StepNote = "note"
)

// Step is one thing the assistant did: a message or a tool call.
type Step struct {
	Type string `json:"type" share:"fixed"`
	Text string `json:"text,omitempty"`

	// Tool calls only.
	Name   string `json:"name,omitempty"`               // the tool's own name
	Kind   string `json:"kind,omitempty" share:"fixed"` // shell, edit, write, read, search, web, agent, other
	Label  string `json:"label,omitempty"`              // one line: the file, command or query
	Body   string `json:"body,omitempty"`               // the command, or the raw input of an unknown tool
	Diffs  []Diff `json:"diffs,omitempty"`
	Output string `json:"output,omitempty"`
	Error  bool   `json:"error,omitempty"`
	// Withheld says why content was left out ("sensitive_file", "outside_project").
	Withheld string `json:"withheld,omitempty" share:"fixed"`

	path      string // file the call touched, absolute when known
	cwd       string
	sensitive bool
	rawOutput string
}

// Diff is one replacement in a file. Old is empty for a newly written file.
type Diff struct {
	Old string `json:"old,omitempty"`
	New string `json:"new,omitempty"`
}

// Stats sums a document up for the terminal and for agents.
type Stats struct {
	Sessions      int `json:"sessions"`
	Prompts       int `json:"prompts"`
	HiddenPrompts int `json:"hidden_prompts"`
	// OutsidePrompts are hidden ones typed while in another directory.
	OutsidePrompts int `json:"outside_prompts"`
	// Folders the sessions started in, when there are several.
	Folders      []string `json:"folders,omitempty"`
	ToolCalls    int      `json:"tool_calls"`
	FilesChanged int      `json:"files_changed"`
	Withheld     int      `json:"withheld"`
	Redacted     int      `json:"redacted"`
	FirstAt      string   `json:"first_at,omitempty"`
	LastAt       string   `json:"last_at,omitempty"`
}

// Stats counts what a reader of the document will see.
func (d *Doc) Stats() Stats {
	s := Stats{Sessions: len(d.Sessions), Folders: d.folders}
	files := map[string]bool{}
	for _, ses := range d.Sessions {
		if ses.StartedAt != "" && (s.FirstAt == "" || ses.StartedAt < s.FirstAt) {
			s.FirstAt = ses.StartedAt
		}
		if ses.EndedAt > s.LastAt {
			s.LastAt = ses.EndedAt
		}
		for _, t := range ses.Turns {
			if t.Hidden {
				s.HiddenPrompts++
				if t.outside {
					s.OutsidePrompts++
				}
				continue
			}
			if t.N > 0 {
				s.Prompts++
			}
			for _, st := range t.Steps {
				if st.Type != StepTool {
					continue
				}
				s.ToolCalls++
				if st.Withheld != "" {
					s.Withheld++
				}
				if (st.Kind == "edit" || st.Kind == "write") && st.Label != "" {
					files[st.Label] = true
				}
			}
		}
	}
	s.FilesChanged = len(files)
	for _, r := range d.Redactions {
		s.Redacted += r.Count
	}
	return s
}
