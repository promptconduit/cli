package memory

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	s := New(t.TempDir())
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	n := 0
	s.Now = func() time.Time { n++; return base.Add(time.Duration(n) * time.Second) }
	return s
}

func mustWrite(t *testing.T, s *Store, e Entry) Entry {
	t.Helper()
	got, err := s.Write(e)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestNewIDIsSortableULID(t *testing.T) {
	a := NewID(time.UnixMilli(1000))
	b := NewID(time.UnixMilli(2000))
	if !idRe.MatchString(a) || !idRe.MatchString(b) {
		t.Fatalf("bad ids %s %s", a, b)
	}
	if a >= b {
		t.Errorf("ids not time-ordered: %s >= %s", a, b)
	}
	if NewID(time.UnixMilli(0))[:10] != "0000000000" {
		t.Errorf("zero time prefix = %s", NewID(time.UnixMilli(0))[:10])
	}
}

func TestWriteRoundTrip(t *testing.T) {
	s := testStore(t)
	e := mustWrite(t, s, Entry{Scope: "Acme-API", Kind: "decision", Source: "https://example.com/1",
		Body: "Deploys go out right after merge.\nQuotes \"and\" colons: fine.", Private: true})
	if e.Scope != "acme-api" || e.Date != "2026-12-01" || e.UpdatedAt == "" {
		t.Errorf("defaults: %+v", e)
	}
	got, err := s.Get(strings.ToLower(e.ID))
	if err != nil {
		t.Fatal(err)
	}
	if got.Body != e.Body || got.Source != e.Source || !got.Private || got.Kind != "decision" || got.Scope != "acme-api" {
		t.Errorf("round trip: %+v", got)
	}
	raw, _ := os.ReadFile(filepath.Join(s.Dir, e.ID+".md"))
	if !strings.HasPrefix(string(raw), "---\nid: "+e.ID+"\n") {
		t.Errorf("file:\n%s", raw)
	}
}

func TestWriteValidates(t *testing.T) {
	s := testStore(t)
	for _, e := range []Entry{
		{Body: ""},
		{Body: "x", Kind: "rumor"},
		{Body: "x", Scope: "Bad Scope!"},
		{Body: "x", Date: "12/01/2026"},
		{Body: strings.Repeat("x", MaxBodyLen+1)},
		{Body: "x", Supersedes: []string{"01ARZ3NDEKTSV4RRFFQ69G5FAV"}},
	} {
		if _, err := s.Write(e); err == nil {
			t.Errorf("accepted %+v", e)
		}
	}
	e := mustWrite(t, s, Entry{Body: "defaults"})
	if e.Scope != ScopePortfolio || e.Kind != KindFact {
		t.Errorf("defaults: %+v", e)
	}
}

func TestDenyList(t *testing.T) {
	s := testStore(t)
	_ = os.MkdirAll(s.Dir, 0o700)
	_ = os.WriteFile(filepath.Join(s.Dir, DenyFile), []byte("# private\n123 Example Street\nre:\\bsk_live_\\w+\n"), 0o600)
	if _, err := s.Write(Entry{Body: "Ship to 123 example street please"}); !errors.Is(err, ErrDenied) {
		t.Errorf("substring: %v", err)
	}
	if _, err := s.Write(Entry{Body: "key is sk_live_abc123"}); !errors.Is(err, ErrDenied) {
		t.Errorf("regex: %v", err)
	}
	if _, err := s.Write(Entry{Body: "fine", Source: "see 123 Example Street"}); !errors.Is(err, ErrDenied) {
		t.Errorf("source: %v", err)
	}
	mustWrite(t, s, Entry{Body: "Use the business address only."})
}

func TestSearchRanksAndHidesSuperseded(t *testing.T) {
	s := testStore(t)
	old := mustWrite(t, s, Entry{Kind: "decision", Body: "Deploys need owner approval before merge."})
	mustWrite(t, s, Entry{Body: "The dev server runs on port 4005."})
	mustWrite(t, s, Entry{Scope: "other", Body: "Terraform state lives in R2."})
	cur := mustWrite(t, s, Entry{Kind: "decision", Body: "Agents merge and deploy routine changes without asking.", Supersedes: []string{old.ID}})

	hits, err := s.Search("deploy approval", Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].ID != cur.ID {
		t.Fatalf("default search: %+v", hits)
	}
	hits, _ = s.Search("deploy approval", Filter{All: true})
	if len(hits) != 2 || hits[0].ID != old.ID || hits[0].SupersededBy != cur.ID {
		t.Fatalf("--all search: %+v", hits)
	}
	if hits, _ := s.Search("terraform", Filter{Scope: "acme"}); len(hits) != 0 {
		t.Errorf("scope filter leaked: %+v", hits)
	}
	if hits, _ := s.Search("port", Filter{Scope: "acme"}); len(hits) != 1 {
		t.Errorf("portfolio entries should match any scope: %+v", hits)
	}
	if hits, _ := s.Search("nothing matches this", Filter{}); len(hits) != 0 {
		t.Errorf("no-match: %+v", hits)
	}
	if hits, _ := s.Search("", Filter{Limit: 2}); len(hits) != 2 || hits[0].ID != cur.ID {
		t.Errorf("empty query lists newest first: %+v", hits)
	}
}

func TestDeleteLeavesTombstone(t *testing.T) {
	s := testStore(t)
	e := mustWrite(t, s, Entry{Body: "temporary fact"})
	d, err := s.Delete(e.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !d.Deleted || d.Body != "" || d.UpdatedAt <= e.UpdatedAt {
		t.Errorf("tombstone: %+v (was %s)", d, e.UpdatedAt)
	}
	if l, _ := s.List(Filter{All: true}); len(l) != 0 {
		t.Errorf("tombstone listed: %+v", l)
	}
	if g, err := s.Get(e.ID); err != nil || !g.Deleted {
		t.Errorf("get tombstone: %+v %v", g, err)
	}
}

func TestParseToleratesHandEdits(t *testing.T) {
	e, err := parse("---\nid: 01arz3ndektsv4rrffq69g5fav\nscope: acme\nkind: lesson\ndate: 2026-11-01\nsupersedes: [01ARZ3NDEKTSV4RRFFQ69G5FAW, '01ARZ3NDEKTSV4RRFFQ69G5FAX']\nsource: 'it''s here'\n---\n\nBody text.\n")
	if err != nil {
		t.Fatal(err)
	}
	if e.ID != "01ARZ3NDEKTSV4RRFFQ69G5FAV" || e.Scope != "acme" || len(e.Supersedes) != 2 || e.Source != "it's here" || e.Body != "Body text." {
		t.Errorf("%+v", e)
	}
}
