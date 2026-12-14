package memory

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// NoInjectFile turns off session-start injection when it exists in Dir.
const NoInjectFile = ".no-inject"

// Defaults for the block a SessionStart hook adds to an agent's context.
const (
	DefaultInjectLimit = 12
	DefaultInjectChars = 6000
	// InjectEntryChars caps one entry's text in the block (the full entry is
	// one memory_search or `memory show <id>` away).
	InjectEntryChars = 400
)

// InjectEnabled reports whether session-start injection is on (the default).
func (s *Store) InjectEnabled() bool {
	_, err := os.Stat(filepath.Join(s.Dir, NoInjectFile))
	return errors.Is(err, os.ErrNotExist)
}

// SetInjectEnabled turns session-start injection on or off.
func (s *Store) SetInjectEnabled(on bool) error {
	p := filepath.Join(s.Dir, NoInjectFile)
	if on {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(p, []byte("session-start memory injection is off; delete this file or run: promptconduit memory inject on\n"), 0o600)
}

// kindRank orders kinds for the session-start block: decisions bind the
// agent's behaviour most, then lessons, then plain facts.
func kindRank(k string) int {
	switch k {
	case KindDecision:
		return 0
	case KindLesson:
		return 1
	}
	return 2
}

// Top returns the live entries for a session in one of scopes: the project's
// own entries first, then portfolio-wide ones; inside each group decisions,
// lessons, facts; newest first inside a kind. Scopes are matched
// case-insensitively; an empty list means portfolio only.
func (s *Store) Top(scopes []string, limit int) ([]Entry, error) {
	return s.TopRelevant(scopes, "", limit)
}

// TopRelevant is Top ranked also by relevance to the project: inside each
// group, entries that share words with about (keyword ranking, BM25) come
// before those that don't, then by kind, relevance and date. It never loads
// an embedding model, so the SessionStart hook stays as fast as before.
// An empty about is Top.
func (s *Store) TopRelevant(scopes []string, about string, limit int) ([]Entry, error) {
	live, err := s.List(Filter{})
	if err != nil {
		return nil, err
	}
	want := map[string]bool{}
	for _, sc := range scopes {
		if sc = strings.ToLower(strings.TrimSpace(sc)); sc != "" && sc != ScopePortfolio {
			want[sc] = true
		}
	}
	var out []Entry
	for _, e := range live {
		if want[e.Scope] || e.Scope == ScopePortfolio {
			out = append(out, e)
		}
	}
	score := map[string]float64{}
	if q := tokenize(about); len(q) > 0 {
		for _, h := range bm25(q, out) {
			score[h.ID] = h.Score
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		pi, pj := out[i].Scope == ScopePortfolio, out[j].Scope == ScopePortfolio
		if pi != pj {
			return !pi
		}
		si, sj := score[out[i].ID], score[out[j].ID]
		if (si > 0) != (sj > 0) {
			return si > 0
		}
		if ri, rj := kindRank(out[i].Kind), kindRank(out[j].Kind); ri != rj {
			return ri < rj
		}
		if si != sj {
			return si > sj
		}
		if out[i].Date != out[j].Date {
			return out[i].Date > out[j].Date
		}
		return out[i].ID > out[j].ID
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// ContextBlock renders entries as the Markdown an agent gets at session
// start, stopping before maxChars (0 = no cap). It returns "" for no entries
// and how many entries it included.
func ContextBlock(entries []Entry, maxChars int) (string, int) {
	if len(entries) == 0 {
		return "", 0
	}
	var b strings.Builder
	b.WriteString("## Memory (PromptConduit)\n\n")
	b.WriteString("Decisions, facts and lessons saved in earlier sessions for this project and portfolio-wide, most binding first. ")
	if hasTeam(entries) {
		b.WriteString("Entries marked team were approved for your whole team. ")
	}
	b.WriteString("Follow them unless the user says otherwise. Search for more with the memory_search tool; ")
	b.WriteString("save new ones with memory_write (pass supersedes when one replaces an entry below).\n\n")
	n := 0
	for _, e := range entries {
		body := strings.Join(strings.Fields(e.Body), " ")
		if r := []rune(body); len(r) > InjectEntryChars {
			body = strings.TrimSpace(string(r[:InjectEntryChars-1])) + "…"
		}
		kind := e.Kind
		if e.IsTeam() {
			kind = "team " + kind
		}
		line := fmt.Sprintf("- [%s, %s, %s] %s (id %s)\n", kind, e.Scope, e.Date, body, e.ID)
		if maxChars > 0 && b.Len()+len(line) > maxChars {
			break
		}
		b.WriteString(line)
		n++
	}
	if n == 0 {
		return "", 0
	}
	if n < len(entries) {
		fmt.Fprintf(&b, "\n(%d more not shown: use memory_search.)\n", len(entries)-n)
	}
	return b.String(), n
}

func hasTeam(es []Entry) bool {
	for _, e := range es {
		if e.IsTeam() {
			return true
		}
	}
	return false
}
