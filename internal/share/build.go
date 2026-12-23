package share

import (
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// Size limits, in bytes. Cutting happens after redaction: half a key no longer
// looks like a key.
const (
	maxPrompt = 64 * 1024
	maxText   = 32 * 1024
	maxBody   = 8 * 1024
	maxOutput = 4 * 1024
	maxLabel  = 300

	// MaxDocBytes is the largest document the service accepts.
	MaxDocBytes = 5 * 1024 * 1024
)

// ErrNoSessions means the project has no transcripts to share.
var ErrNoSessions = errors.New("no Claude Code or Cursor sessions found for this directory")

// Options says what to share.
type Options struct {
	Home      string
	Dir       string // the project directory
	Title     string
	Author    string
	RepoURL   string
	Note      string
	Generator string
	Since     time.Time
	Sessions  []string // session ids or prefixes; empty means all
	Hide      []int    // prompt numbers to leave out
	Words     []string // extra words to mask
	Outputs   bool
	Now       time.Time
}

// Build reads the project's transcripts and returns the document to share.
func Build(o Options) (*Doc, error) {
	roots := []string{filepath.Clean(o.Dir)}
	if real, err := filepath.EvalSymlinks(o.Dir); err == nil && real != roots[0] {
		roots = append(roots, real)
	}
	sources := findTranscripts(o.Home, roots)
	if len(sources) == 0 {
		return nil, ErrNoSessions
	}

	picked, err := pick(readAll(sources), o.Sessions, o.Since)
	if err != nil {
		return nil, err
	}

	d := &Doc{
		Schema:    Schema,
		Title:     o.Title,
		Author:    o.Author,
		RepoURL:   cleanRepoURL(o.RepoURL),
		Note:      o.Note,
		CreatedAt: o.Now.UTC().Format(time.RFC3339),
		Generator: o.Generator,
		Outputs:   o.Outputs,
		Sessions:  picked,
	}
	if d.Title == "" {
		d.Title = filepath.Base(roots[0])
	}
	number(d)
	if err := hide(d, o.Hide); err != nil {
		return nil, err
	}
	withhold(d, roots, o.Outputs)
	NewRedactor(o.Home, roots, o.Words).Apply(d)
	trim(d)
	return d, nil
}

// readAll reads every transcript, oldest first, so that when a fork repeats
// lines the original keeps them.
func readAll(sources []source) []Session {
	type probe struct {
		src        source
		start, end string
	}
	var order []probe
	for _, src := range sources {
		if s, err := read(src, map[string]bool{}); err == nil {
			order = append(order, probe{src, s.StartedAt, s.EndedAt})
		}
	}
	sort.SliceStable(order, func(i, j int) bool {
		if order[i].start != order[j].start {
			return order[i].start < order[j].start
		}
		return order[i].end < order[j].end
	})
	seen := map[string]bool{}
	var out []Session
	for _, p := range order {
		if s, err := read(p.src, seen); err == nil && hasPrompt(s) {
			out = append(out, s)
		}
	}
	// A fork that lost its copied opening now starts later.
	sort.SliceStable(out, func(i, j int) bool { return out[i].StartedAt < out[j].StartedAt })
	return out
}

func hasPrompt(s Session) bool {
	for _, t := range s.Turns {
		if t.Prompt != "" || t.Images > 0 {
			return true
		}
	}
	return false
}

func pick(all []Session, ids []string, since time.Time) ([]Session, error) {
	used := map[string]bool{}
	var out []Session
	for _, s := range all {
		if !since.IsZero() && s.EndedAt != "" {
			if end, err := time.Parse(time.RFC3339, s.EndedAt); err == nil && end.Before(since) {
				continue
			}
		}
		if len(ids) > 0 {
			match := false
			for _, id := range ids {
				if id != "" && strings.HasPrefix(s.id, id) {
					used[id], match = true, true
				}
			}
			if !match {
				continue
			}
		}
		out = append(out, s)
	}
	for _, id := range ids {
		if !used[id] {
			return nil, fmt.Errorf("no session %q in this project", id)
		}
	}
	if len(out) == 0 {
		return nil, ErrNoSessions
	}
	return out, nil
}

func number(d *Doc) {
	n := 0
	for i := range d.Sessions {
		for j := range d.Sessions[i].Turns {
			t := &d.Sessions[i].Turns[j]
			if t.Prompt != "" || t.Images > 0 {
				n++
				t.N = n
			}
		}
	}
}

func hide(d *Doc, nums []int) error {
	want := map[int]bool{}
	for _, n := range nums {
		want[n] = true
	}
	for i := range d.Sessions {
		for j := range d.Sessions[i].Turns {
			t := &d.Sessions[i].Turns[j]
			if t.N > 0 && want[t.N] {
				delete(want, t.N)
				*t = Turn{N: t.N, Hidden: true}
			}
		}
	}
	for _, n := range nums {
		if want[n] {
			return fmt.Errorf("there is no prompt %d to hide", n)
		}
	}
	return nil
}

// withhold drops content that no pattern should be trusted with: files that
// usually hold credentials, and output from outside the project.
func withhold(d *Doc, roots []string, outputs bool) {
	eachStep(d, func(st *Step) {
		if st.Type != StepTool {
			return
		}
		// A successful edit only prints that it worked; the diff says more.
		if outputs && (st.Error || st.Kind != "edit" && st.Kind != "write") {
			st.Output = st.rawOutput
		}
		if st.sensitive {
			st.Withheld = "sensitive_file"
			st.Output = ""
			st.Diffs = nil
			// A heredoc can carry the whole file; the first line says enough.
			if strings.Contains(strings.TrimSpace(st.Body), "\n") {
				st.Body = firstLine(st.Body)
			}
			return
		}
		if st.path != "" && filepath.IsAbs(st.path) && !underAny(roots, st.path) {
			switch {
			case st.Kind == "edit" || st.Kind == "write":
				st.Withheld = "outside_project"
				st.Output = ""
				st.Diffs = nil
				st.Body = ""
			case st.Output != "":
				st.Withheld = "outside_project"
				st.Output = ""
			}
		}
	})
}

func underAny(roots []string, p string) bool {
	for _, r := range roots {
		if under(r, p) {
			return true
		}
	}
	return false
}

func trim(d *Doc) {
	d.Title = cutLine(d.Title, 120)
	d.Author = cutLine(d.Author, 80)
	d.Note = cut(strings.TrimSpace(d.Note), 1000)
	for i := range d.Sessions {
		for j := range d.Sessions[i].Turns {
			t := &d.Sessions[i].Turns[j]
			t.Prompt = cut(t.Prompt, maxPrompt)
		}
	}
	eachStep(d, func(st *Step) {
		st.Text = cut(st.Text, maxText)
		st.Label = cutLine(st.Label, maxLabel)
		st.Body = cut(st.Body, maxBody)
		st.Output = cut(st.Output, maxOutput)
		for k := range st.Diffs {
			st.Diffs[k].Old = cut(st.Diffs[k].Old, maxBody)
			st.Diffs[k].New = cut(st.Diffs[k].New, maxBody)
		}
	})
}

func eachStep(d *Doc, fn func(*Step)) {
	for i := range d.Sessions {
		for j := range d.Sessions[i].Turns {
			t := &d.Sessions[i].Turns[j]
			for k := range t.Steps {
				fn(&t.Steps[k])
			}
		}
	}
}

// cutLine flattens s to one line of at most max characters.
func cutLine(s string, max int) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > max {
		return string(r[:max-1]) + "…"
	}
	return string(r)
}

// cut shortens s to about max bytes on a character boundary and says how much
// is missing.
func cut(s string, max int) string {
	if len(s) <= max {
		return s
	}
	end := max
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return fmt.Sprintf("%s\n… %d more characters", s[:end], utf8.RuneCountInString(s[end:]))
}

// cleanRepoURL turns a git remote into a web link, without any login in it.
// Anything that isn't a plain https host is dropped.
func cleanRepoURL(s string) string {
	s = strings.TrimSuffix(strings.TrimSpace(s), ".git")
	if rest, ok := strings.CutPrefix(s, "git@"); ok {
		s = "https://" + strings.Replace(rest, ":", "/", 1)
	} else if rest, ok := strings.CutPrefix(s, "ssh://git@"); ok {
		s = "https://" + rest
	}
	rest, ok := strings.CutPrefix(s, "https://")
	if !ok {
		return ""
	}
	host, path, _ := strings.Cut(rest, "/")
	if i := strings.LastIndexByte(host, '@'); i >= 0 {
		host = host[i+1:]
	}
	if host == "" || path == "" || strings.ContainsAny(host+path, " \t\n\"'<>?#") {
		return ""
	}
	return "https://" + host + "/" + path
}
