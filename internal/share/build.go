package share

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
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
	// Numbered, when set, gets a stable key for every prompt, in the order
	// they are numbered, and may refuse the numbers in Hide.
	Numbered func(keys []string, hide []int) error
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

	if len(o.Sessions) == 0 {
		if err := oneProject(roots, picked); err != nil {
			return nil, err
		}
	}

	d := &Doc{
		folders:   startFolders(roots, picked),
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
	keys := number(d)
	if o.Numbered != nil {
		if err := o.Numbered(keys, o.Hide); err != nil {
			return nil, err
		}
	}
	if err := hide(d, o.Hide); err != nil {
		return nil, err
	}
	hideOutside(d, roots)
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

// number numbers the prompts and returns a key for each that stays the same
// when other prompts come or go.
func number(d *Doc) []string {
	var keys []string
	n := 0
	for i := range d.Sessions {
		for j := range d.Sessions[i].Turns {
			t := &d.Sessions[i].Turns[j]
			if t.Prompt != "" || t.Images > 0 {
				n++
				t.N = n
				sum := sha256.Sum256([]byte(d.Sessions[i].id + "\x00" + t.At + "\x00" + t.Prompt))
				keys = append(keys, hex.EncodeToString(sum[:8]))
			}
		}
	}
	return keys
}

// hideOutside hides prompts typed after the session moved to a directory
// outside the project, with everything done in answer to them.
func hideOutside(d *Doc, roots []string) {
	for i := range d.Sessions {
		for j := range d.Sessions[i].Turns {
			t := &d.Sessions[i].Turns[j]
			if t.cwd != "" && !underAny(roots, t.cwd) {
				*t = Turn{N: t.N, Hidden: true, outside: true}
			}
		}
	}
}

// oneProject refuses a folder that only holds projects: sharing ~/code would
// publish the sessions of all of them.
func oneProject(roots []string, sessions []Session) error {
	if repoOf(roots[0], "") != "" {
		return nil
	}
	repos := map[string]bool{}
	for _, s := range sessions {
		for _, cwd := range s.cwds {
			if underAny(roots, cwd) {
				if r := repoOf(cwd, roots[0]); r != "" {
					repos[r] = true
				}
			}
		}
	}
	if len(repos) < 2 {
		return nil
	}
	names := make([]string, 0, len(repos))
	for r := range repos {
		names = append(names, filepath.Base(r))
	}
	sort.Strings(names)
	return fmt.Errorf("%s holds %d projects with sessions (%s). Run this in one of them, or pick sessions with --session", filepath.Base(roots[0]), len(names), strings.Join(names, ", "))
}

// startFolders names the parts of the project that sessions started in, when
// there are several, so that the author notices work that doesn't belong.
func startFolders(roots []string, sessions []Session) []string {
	set := map[string]bool{}
	for _, s := range sessions {
		if len(s.cwds) == 0 {
			continue
		}
		best := "" // the longest: worktrees can sit inside the project
		for _, r := range roots {
			if underAny([]string{r}, s.cwds[0]) && len(r) > len(best) {
				best = r
			}
		}
		if rel, err := filepath.Rel(best, s.cwds[0]); best != "" && err == nil {
			set[strings.Split(filepath.ToSlash(rel), "/")[0]] = true
		}
	}
	if len(set) < 2 {
		return nil
	}
	out := make([]string, 0, len(set))
	for f := range set {
		out = append(out, f)
	}
	sort.Strings(out)
	return out
}

// repoOf returns the repository dir is in, looking no higher than top.
func repoOf(dir, top string) string {
	for {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		up := filepath.Dir(dir)
		if up == dir || dir == top {
			return ""
		}
		dir = up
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
			if st.Kind == "other" {
				st.Body = "" // the input may hold the file
			}
			// A heredoc can carry the whole file; the first line says enough.
			if strings.Contains(strings.TrimSpace(st.Body), "\n") {
				st.Body = firstLine(st.Body)
			}
			return
		}
		if out, dropped := dropSensitiveLines(st.Output); dropped {
			st.Withheld = "sensitive_file"
			st.Output = out
		}
		if st.Kind == "shell" && runsOutside(st, roots) {
			// A heredoc may write a file there; its first line says which.
			long := strings.Contains(strings.TrimSpace(st.Body), "\n")
			if long || st.Output != "" {
				st.Withheld = "outside_project"
			}
			if long {
				st.Body = firstLine(st.Body)
			}
			st.Output = ""
		}
		p := st.path
		if p != "" && p[0] != '~' && !filepath.IsAbs(p) && st.cwd != "" {
			p = filepath.Join(st.cwd, p)
		}
		if p != "" && (filepath.IsAbs(p) || p[0] == '~') && !underAny(roots, p) {
			switch {
			case st.Kind == "edit" || st.Kind == "write" || st.Kind == "other":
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

var (
	// A path at the start of a word: absolute, or under the home directory.
	reOutsideWord = regexp.MustCompile(`(?:^|[\s"'=(])((?:~|\$HOME|\$\{HOME\})?/[^\s"'` + "`" + `;|&()<>]*)`)
	reSystemPath  = regexp.MustCompile(`^/(?:$|(?:usr|bin|sbin|dev|tmp|private/tmp|opt|proc|System|Library|Applications)(?:/|$))`)
)

// runsOutside reports whether a command worked outside the project, so what
// it printed may belong to other work.
func runsOutside(st *Step, roots []string) bool {
	if st.cwd != "" && !underAny(roots, st.cwd) {
		return true
	}
	for _, m := range reOutsideWord.FindAllStringSubmatch(st.Body, -1) {
		if !reSystemPath.MatchString(m[1]) && !underAny(roots, m[1]) {
			return true
		}
	}
	// "../other" from the project's own directory.
	for _, w := range reShellWord.FindAllString(st.Body, -1) {
		if strings.HasPrefix(w, "..") && st.cwd != "" && !underAny(roots, filepath.Join(st.cwd, w)) {
			return true
		}
	}
	return false
}

// diffContext is how many unchanged lines the page shows around a change.
const diffContext = 3

// shrink drops the unchanged lines a reader wouldn't see, so that nothing is
// in the document that isn't on the page.
func (d *Diff) shrink() {
	if d.Old == "" || d.New == "" {
		return
	}
	a, b := strings.Split(d.Old, "\n"), strings.Split(d.New, "\n")
	s := 0
	for s < len(a) && s < len(b) && a[s] == b[s] {
		s++
	}
	e := 0
	for e < len(a)-s && e < len(b)-s && a[len(a)-1-e] == b[len(b)-1-e] {
		e++
	}
	from, rest := max(0, s-diffContext), max(0, e-diffContext)
	d.Old = strings.Join(a[from:len(a)-rest], "\n")
	d.New = strings.Join(b[from:len(b)-rest], "\n")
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
			st.Diffs[k].shrink()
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
