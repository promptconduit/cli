package memory

import (
	"strings"
	"testing"
)

func TestTopOrdersProjectThenKindThenNewest(t *testing.T) {
	s := New(t.TempDir())
	w := func(scope, kind, date, body string) Entry {
		t.Helper()
		e, err := s.Write(Entry{Scope: scope, Kind: kind, Date: date, Body: body})
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	w(ScopePortfolio, KindDecision, "2026-12-01", "portfolio decision")
	w("other", KindDecision, "2026-12-10", "other project")
	w("api", KindFact, "2026-12-09", "api fact")
	old := w("api", KindDecision, "2026-11-01", "api old decision")
	w("api", KindLesson, "2026-12-02", "api lesson")
	w("api", KindDecision, "2026-12-05", "api new decision")
	if _, err := s.Write(Entry{Scope: "api", Kind: KindDecision, Date: "2026-12-06", Body: "replaces old", Supersedes: []string{old.ID}}); err != nil {
		t.Fatal(err)
	}

	got, err := s.TopRelevant([]string{"acme/api", "API"}, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	var bodies []string
	for _, e := range got {
		bodies = append(bodies, e.Body)
	}
	want := []string{"replaces old", "api new decision", "api lesson", "api fact", "portfolio decision"}
	if strings.Join(bodies, "|") != strings.Join(want, "|") {
		t.Fatalf("Top order:\n got %q\nwant %q", bodies, want)
	}

	got, _ = s.TopRelevant(nil, "", 0)
	if len(got) != 1 || got[0].Body != "portfolio decision" {
		t.Fatalf("no scopes should give portfolio only, got %+v", got)
	}
	got, _ = s.TopRelevant([]string{"api"}, "", 2)
	if len(got) != 2 {
		t.Fatalf("limit 2, got %d", len(got))
	}
}

func TestContextBlockCapsSize(t *testing.T) {
	if b, n := ContextBlock(nil, 100); b != "" || n != 0 {
		t.Fatalf("empty input should give empty block, got %q %d", b, n)
	}
	es := []Entry{
		{ID: "A", Kind: KindDecision, Scope: "api", Date: "2026-12-01", Body: "first\n  entry"},
		{ID: "B", Kind: KindFact, Scope: "api", Date: "2026-12-01", Body: strings.Repeat("x", 500)},
	}
	b, n := ContextBlock(es, 0)
	if n != 2 || !strings.Contains(b, "- [decision, api, 2026-12-01] first entry (id A)") {
		t.Fatalf("uncapped block wrong (n=%d):\n%s", n, b)
	}
	if !strings.Contains(b, strings.Repeat("x", InjectEntryChars-1)+"…") || strings.Contains(b, strings.Repeat("x", InjectEntryChars)) {
		t.Fatalf("long entry should be cut to %d chars:\n%s", InjectEntryChars, b)
	}
	b, n = ContextBlock(es, 500)
	if n != 1 || !strings.Contains(b, "1 more not shown") || len(b) > 600 {
		t.Fatalf("capped block wrong (n=%d, len=%d):\n%s", n, len(b), b)
	}
}

func TestInjectToggle(t *testing.T) {
	s := New(t.TempDir())
	if !s.InjectEnabled() {
		t.Fatal("injection should be on by default")
	}
	if err := s.SetInjectEnabled(false); err != nil {
		t.Fatal(err)
	}
	if s.InjectEnabled() {
		t.Fatal("injection should be off")
	}
	if err := s.SetInjectEnabled(true); err != nil {
		t.Fatal(err)
	}
	if !s.InjectEnabled() {
		t.Fatal("injection should be back on")
	}
}
