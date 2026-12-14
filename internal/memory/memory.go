// Package memory is a local, file-based store of short facts an agent should
// remember across sessions: decisions, facts and lessons.
//
// Each entry is one Markdown file in Dir (default ~/.promptconduit/memory),
// named <id>.md, with a small frontmatter block and a one-paragraph body.
// Nothing here touches the network. The shape is chosen so entries can be
// synced later without a migration: ids are ULIDs (sortable, unique without
// coordination), every change bumps updated_at, and a delete leaves a
// tombstone (deleted: true) instead of removing the file.
package memory

import (
	"bufio"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Kinds an entry can have.
const (
	KindDecision = "decision"
	KindFact     = "fact"
	KindLesson   = "lesson"
)

// ScopePortfolio is the scope for entries that apply everywhere.
const ScopePortfolio = "portfolio"

// DenyFile is the name of the deny-list file inside the store directory.
const DenyFile = ".deny"

// MaxBodyLen caps an entry's body: entries are meant to be one short paragraph.
const MaxBodyLen = 2000

// Entry is one remembered item.
type Entry struct {
	ID         string   `json:"id"`
	Scope      string   `json:"scope"`
	Kind       string   `json:"kind"`
	Date       string   `json:"date"`       // YYYY-MM-DD the fact was decided or learned
	UpdatedAt  string   `json:"updated_at"` // RFC 3339, bumped on every change
	Source     string   `json:"source,omitempty"`
	Supersedes []string `json:"supersedes,omitempty"`
	Private    bool     `json:"private"`
	Deleted    bool     `json:"deleted,omitempty"` // tombstone
	Team       string   `json:"team,omitempty"`    // the team's id for an approved team entry; "" = personal
	Body       string   `json:"body"`

	// Set on read: the id of the live entry that replaces this one.
	SupersededBy string `json:"superseded_by,omitempty"`
}

// Store is a directory of entries.
type Store struct {
	Dir string
	Now func() time.Time

	// Embedder, when set, makes Search hybrid (keyword plus semantic) and
	// lets Write cache the new entry's vector. Nil means keyword only.
	Embedder Embedder
}

// New returns a store rooted at dir.
func New(dir string) *Store { return &Store{Dir: dir, Now: time.Now} }

var scopeRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._/-]{0,99}$`)
var idRe = regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{26}$`)

// ValidKind reports whether k is a known kind.
func ValidKind(k string) bool {
	return k == KindDecision || k == KindFact || k == KindLesson
}

// ErrDenied is returned when an entry matches the deny list.
var ErrDenied = errors.New("refused: the entry matches a pattern in the memory deny list")

// ErrTeamEntry is returned when a local change is asked of a team entry: the
// team's copy in the API is the source of truth, so it changes there.
var ErrTeamEntry = errors.New("that is a team entry: delete or replace it through the team (promptconduit memory delete <id> or supersede <id> while signed in)")

// ErrNotFound is returned when no entry has the given id.
var ErrNotFound = errors.New("no memory entry with that id")

// Write validates e, fills its id, dates and defaults, and saves it.
// Ids listed in e.Supersedes must exist.
func (s *Store) Write(e Entry) (Entry, error) {
	e.Body = strings.TrimSpace(e.Body)
	e.Scope = strings.ToLower(strings.TrimSpace(e.Scope))
	e.Kind = strings.ToLower(strings.TrimSpace(e.Kind))
	e.Source = strings.TrimSpace(e.Source)
	if e.Scope == "" {
		e.Scope = ScopePortfolio
	}
	if e.Kind == "" {
		e.Kind = KindFact
	}
	if e.Body == "" {
		return Entry{}, errors.New("the entry text is empty")
	}
	if len(e.Body) > MaxBodyLen {
		return Entry{}, fmt.Errorf("the entry text is %d characters; keep it to one short paragraph (max %d)", len(e.Body), MaxBodyLen)
	}
	if !scopeRe.MatchString(e.Scope) {
		return Entry{}, fmt.Errorf("scope %q must be %q or a project name (lowercase letters, digits, . _ / -)", e.Scope, ScopePortfolio)
	}
	if !ValidKind(e.Kind) {
		return Entry{}, fmt.Errorf("kind must be decision, fact or lesson, got %q", e.Kind)
	}
	now := s.now()
	if e.Date == "" {
		e.Date = now.Format("2006-01-02")
	} else if _, err := time.Parse("2006-01-02", e.Date); err != nil {
		return Entry{}, fmt.Errorf("date must be YYYY-MM-DD, got %q", e.Date)
	}
	if err := s.checkDeny(e.Body + "\n" + e.Source); err != nil {
		return Entry{}, err
	}
	seen := map[string]bool{}
	var sup []string
	for _, id := range e.Supersedes {
		id = strings.ToUpper(strings.TrimSpace(id))
		if id == "" || seen[id] {
			continue
		}
		if _, err := s.Get(id); err != nil {
			return Entry{}, fmt.Errorf("supersedes %s: %w", id, err)
		}
		seen[id] = true
		sup = append(sup, id)
	}
	e.Supersedes = sup
	e.ID = NewID(now)
	e.UpdatedAt = now.UTC().Format(time.RFC3339)
	e.Deleted = false
	e.Team = ""
	e.SupersededBy = ""
	if err := s.save(e); err != nil {
		return Entry{}, err
	}
	s.cacheVector(e)
	return e, nil
}

// Delete turns an entry into a tombstone: its text is cleared and it no
// longer shows up anywhere, but its id stays so a sync can propagate it.
func (s *Store) Delete(id string) (Entry, error) {
	e, err := s.Get(id)
	if err != nil {
		return Entry{}, err
	}
	if e.IsTeam() {
		return Entry{}, ErrTeamEntry
	}
	e.Deleted = true
	e.Body = ""
	e.Source = ""
	e.UpdatedAt = s.now().UTC().Format(time.RFC3339)
	e.SupersededBy = ""
	return e, s.save(e)
}

// Get reads one entry by id (case-insensitive). Tombstones are returned too.
func (s *Store) Get(id string) (Entry, error) {
	id = strings.ToUpper(strings.TrimSpace(id))
	if !idRe.MatchString(id) {
		return Entry{}, fmt.Errorf("%w: %q", ErrNotFound, id)
	}
	e, err := readFile(filepath.Join(s.Dir, id+".md"))
	if errors.Is(err, os.ErrNotExist) {
		return Entry{}, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	if err != nil {
		return Entry{}, err
	}
	all, err := s.All()
	if err == nil {
		e.SupersededBy = supersededBy(all)[e.ID]
	}
	return e, nil
}

// All reads every entry, tombstones included, oldest first. Files that don't
// parse are skipped so one bad hand edit can't hide the rest.
func (s *Store) All() ([]Entry, error) {
	names, err := filepath.Glob(filepath.Join(s.Dir, "*.md"))
	if err != nil {
		return nil, err
	}
	var out []Entry
	for _, n := range names {
		e, err := readFile(n)
		if err != nil {
			continue
		}
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	by := supersededBy(out)
	for i := range out {
		out[i].SupersededBy = by[out[i].ID]
	}
	return out, nil
}

// supersededBy maps each replaced id to the newest live entry replacing it.
func supersededBy(all []Entry) map[string]string {
	m := map[string]string{}
	for _, e := range all {
		if e.Deleted {
			continue
		}
		for _, old := range e.Supersedes {
			if cur, ok := m[old]; !ok || e.ID > cur {
				m[old] = e.ID
			}
		}
	}
	return m
}

// Filter selects entries for List and Search.
type Filter struct {
	Scope string // "" = every scope; otherwise this scope plus portfolio
	Kind  string // "" = every kind
	All   bool   // include superseded entries
	Limit int    // 0 = no limit

	Keyword bool // Search: keyword ranking (BM25) only, even with an Embedder
}

func (f Filter) match(e Entry) bool {
	if e.Deleted {
		return false
	}
	if !f.All && e.SupersededBy != "" {
		return false
	}
	if f.Kind != "" && e.Kind != strings.ToLower(f.Kind) {
		return false
	}
	if f.Scope != "" {
		sc := strings.ToLower(f.Scope)
		if e.Scope != sc && e.Scope != ScopePortfolio {
			return false
		}
	}
	return true
}

// List returns the matching entries, newest first.
func (s *Store) List(f Filter) ([]Entry, error) {
	all, err := s.All()
	if err != nil {
		return nil, err
	}
	var out []Entry
	for i := len(all) - 1; i >= 0; i-- {
		if f.match(all[i]) {
			out = append(out, all[i])
		}
	}
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out, nil
}

// Hit is a search result. Score is the BM25 score in keyword ranking and
// the fused rank score in hybrid ranking; Keyword and Similarity show what
// each half contributed (hybrid only).
type Hit struct {
	Entry
	Score      float64 `json:"score"`
	Keyword    float64 `json:"keyword_score,omitempty"`
	Similarity float64 `json:"similarity,omitempty"`
}

// Search ranks the matching entries against query and returns the matches,
// best first. An empty query lists. See SearchRanked.
func (s *Store) Search(query string, f Filter) ([]Hit, error) {
	hits, _, err := s.SearchRanked(query, f)
	return hits, err
}

// SearchRanked is Search that also says how it ranked: RankingHybrid when
// the store has an Embedder and f.Keyword is false (BM25 and cosine
// similarity, merged by reciprocal rank fusion), else RankingKeyword (BM25:
// entries sharing at least one term). If embedding fails, it falls back to
// keyword ranking rather than failing the search.
func (s *Store) SearchRanked(query string, f Filter) ([]Hit, string, error) {
	q := tokenize(query)
	if len(q) == 0 && strings.TrimSpace(query) == "" {
		es, err := s.List(f)
		hits := make([]Hit, len(es))
		for i, e := range es {
			hits[i] = Hit{Entry: e}
		}
		return hits, RankingKeyword, err
	}
	limit := f.Limit
	f.Limit = 0
	docs, err := s.List(f)
	if err != nil {
		return nil, "", err
	}
	hits := bm25(q, docs)
	ranking := RankingKeyword
	if s.Embedder != nil && !f.Keyword && len(docs) > 0 {
		if fused, ok := s.hybrid(query, hits, docs); ok {
			hits, ranking = fused, RankingHybrid
		}
	}
	if limit > 0 && len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, ranking, nil
}

// hybrid fuses the keyword hits with a semantic ranking of docs. ok is false
// when the query or the entries can't be embedded.
func (s *Store) hybrid(query string, keyword []Hit, docs []Entry) ([]Hit, bool) {
	qv, err := s.Embedder.Embed(query)
	if err != nil {
		return nil, false
	}
	if qv == nil { // no known token: nothing semantic to add
		return fuse(keyword, nil), true
	}
	vecs, err := s.vectorsFor(docs)
	if err != nil {
		return nil, false
	}
	return fuse(keyword, semantic(qv, docs, vecs)), true
}

// ---- deny list ----

// checkDeny refuses text that matches the deny list. Each non-empty line of
// Dir/.deny that doesn't start with # is a case-insensitive substring, or a
// regular expression when it starts with "re:".
func (s *Store) checkDeny(text string) error {
	f, err := os.Open(filepath.Join(s.Dir, DenyFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading the memory deny list: %w", err)
	}
	defer func() { _ = f.Close() }()
	lower := strings.ToLower(text)
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "re:") {
			re, err := regexp.Compile("(?i)" + strings.TrimSpace(line[3:]))
			if err != nil {
				return fmt.Errorf("memory deny list: bad pattern %q: %w", line, err)
			}
			if re.MatchString(text) {
				return ErrDenied
			}
			continue
		}
		if strings.Contains(lower, strings.ToLower(line)) {
			return ErrDenied
		}
	}
	return sc.Err()
}

// ---- files ----

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Store) save(e Entry) error {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(s.Dir, e.ID+".md")
	tmp, err := os.CreateTemp(s.Dir, ".tmp-*")
	if err != nil {
		return err
	}
	if _, err := tmp.WriteString(format(e)); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func jsonStr(v interface{}) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// format writes the frontmatter as YAML whose values are JSON literals
// (valid YAML), so any text round-trips without a YAML library.
func format(e Entry) string {
	var b strings.Builder
	b.WriteString("---\n")
	fmt.Fprintf(&b, "id: %s\n", e.ID)
	fmt.Fprintf(&b, "scope: %s\n", jsonStr(e.Scope))
	fmt.Fprintf(&b, "kind: %s\n", e.Kind)
	fmt.Fprintf(&b, "date: %s\n", jsonStr(e.Date))
	fmt.Fprintf(&b, "updated_at: %s\n", jsonStr(e.UpdatedAt))
	fmt.Fprintf(&b, "source: %s\n", jsonStr(e.Source))
	sup := e.Supersedes
	if sup == nil {
		sup = []string{}
	}
	fmt.Fprintf(&b, "supersedes: %s\n", jsonStr(sup))
	fmt.Fprintf(&b, "private: %t\n", e.Private)
	if e.Team != "" {
		fmt.Fprintf(&b, "team: %s\n", jsonStr(e.Team))
	}
	if e.Deleted {
		b.WriteString("deleted: true\n")
	}
	b.WriteString("---\n")
	if e.Body != "" {
		b.WriteString(e.Body)
		b.WriteString("\n")
	}
	return b.String()
}

func readFile(path string) (Entry, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Entry{}, err
	}
	return parse(string(data))
}

func parse(s string) (Entry, error) {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if !strings.HasPrefix(s, "---\n") {
		return Entry{}, errors.New("missing frontmatter")
	}
	rest := s[4:]
	end := strings.Index(rest, "\n---\n")
	var head, body string
	switch {
	case end >= 0:
		head, body = rest[:end], rest[end+5:]
	case strings.HasSuffix(rest, "\n---"):
		head = strings.TrimSuffix(rest, "\n---")
	default:
		return Entry{}, errors.New("unterminated frontmatter")
	}
	var e Entry
	for _, line := range strings.Split(head, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		switch k {
		case "id":
			e.ID = strings.ToUpper(unquote(v))
		case "scope":
			e.Scope = unquote(v)
		case "kind":
			e.Kind = unquote(v)
		case "date":
			e.Date = unquote(v)
		case "updated_at":
			e.UpdatedAt = unquote(v)
		case "source":
			e.Source = unquote(v)
		case "supersedes":
			e.Supersedes = parseList(v)
		case "private":
			e.Private = v == "true"
		case "deleted":
			e.Deleted = v == "true"
		case "team":
			e.Team = unquote(v)
		}
	}
	if !idRe.MatchString(e.ID) {
		return Entry{}, fmt.Errorf("bad id %q", e.ID)
	}
	e.Body = strings.TrimSpace(body)
	return e, nil
}

func unquote(v string) string {
	if strings.HasPrefix(v, `"`) {
		var s string
		if json.Unmarshal([]byte(v), &s) == nil {
			return s
		}
	}
	if len(v) >= 2 && v[0] == '\'' && v[len(v)-1] == '\'' {
		return strings.ReplaceAll(v[1:len(v)-1], "''", "'")
	}
	return v
}

func parseList(v string) []string {
	var l []string
	if json.Unmarshal([]byte(v), &l) == nil {
		for i := range l {
			l[i] = strings.ToUpper(l[i])
		}
		return l
	}
	v = strings.Trim(v, "[]")
	for _, p := range strings.Split(v, ",") {
		if p = strings.ToUpper(unquote(strings.TrimSpace(p))); p != "" {
			l = append(l, p)
		}
	}
	return l
}

// ---- ids ----

const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// NewID returns a ULID: 48-bit millisecond time + 80 random bits, in
// Crockford base32, so ids sort by creation time.
func NewID(t time.Time) string {
	var b [16]byte
	ms := uint64(t.UnixMilli())
	for i := 5; i >= 0; i-- {
		b[i] = byte(ms)
		ms >>= 8
	}
	if _, err := rand.Read(b[6:]); err != nil {
		panic(err)
	}
	// 128 bits -> 26 chars of 5 bits (top 2 bits of the first char are 0).
	out := make([]byte, 26)
	var acc uint64
	bits := 2 // pad so 130 bits divide into 26 groups
	idx := 0
	for _, by := range b {
		acc = acc<<8 | uint64(by)
		bits += 8
		for bits >= 5 {
			bits -= 5
			out[idx] = crockford[(acc>>uint(bits))&31]
			idx++
		}
	}
	return string(out)
}
