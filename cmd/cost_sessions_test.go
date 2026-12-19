package cmd

import (
	"strings"
	"testing"
	"time"
)

func sessLine(tool, sid, repo, branch, capturedAt string, reqs ...string) string {
	return `{"schema":2,"tool":"` + tool + `","session_id":"` + sid + `","captured_at":"` + capturedAt +
		`","enrichments":{"vcs":{"repo":"` + repo + `","branch":"` + branch + `"},"cost":{"requests":[` + strings.Join(reqs, ",") + `]}}}`
}

func sessionsFixture() string {
	return strings.Join([]string{
		sessLine("claude-code", "aaaaaaaa-1", "o/r", "main", "2026-10-08T10:00:00Z",
			costReq("a1", "2026-10-08T10:00:00Z", true, 1.00, 100, 10, 0)),
		sessLine("claude-code", "bbbbbbbb-2", "o/r", "feat/x", "2026-10-07T10:00:00Z",
			costReq("b1", "2026-10-07T10:00:00Z", true, 5.00, 200, 20, 0),
			costReq("b2", "2026-10-07T10:01:00Z", false, 0, 50, 5, 0)),
		sessLine("cursor", "cccccccc-3", "o/c", "main", "2026-10-08T09:00:00Z",
			costReq("c1", "2026-10-08T09:00:00Z", true, 3.00, 10, 1, 0)),
		// Unpriced-only session with more tokens than any: still last.
		sessLine("claude-code", "dddddddd-4", "o/r", "main", "2026-10-08T08:00:00Z",
			costReq("d1", "2026-10-08T08:00:00Z", false, 0, 9000, 900, 0)),
		// Duplicate request and an out-of-window session are ignored.
		sessLine("claude-code", "aaaaaaaa-1", "o/r", "main", "2026-10-08T11:00:00Z",
			costReq("a1", "2026-10-08T10:00:00Z", true, 1.00, 100, 10, 0)),
		sessLine("claude-code", "eeeeeeee-5", "o/r", "main", "2026-09-01T08:00:00Z",
			costReq("e1", "2026-09-01T08:00:00Z", true, 99, 1, 1, 0)),
		`not json`,
	}, "\n")
}

func TestAggregateCostSessionsOrdering(t *testing.T) {
	now := time.Date(2026, 10, 8, 15, 0, 0, 0, time.UTC)
	got, err := aggregateCostSessions(strings.NewReader(sessionsFixture()), now, 7, time.UTC, "")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, s := range got {
		ids = append(ids, s.SessionID)
	}
	want := "bbbbbbbb-2,cccccccc-3,aaaaaaaa-1,dddddddd-4"
	if strings.Join(ids, ",") != want {
		t.Fatalf("order = %v, want %s", ids, want)
	}
	b := got[0]
	if !approx(b.USD, 5.00) || !b.Unpriced || b.Tokens != 275 || b.Repo != "o/r" || b.Branch != "feat/x" || b.Date != "2026-10-07" || b.Tool != "claude-code" {
		t.Errorf("session b: %+v", b)
	}
	if a := got[2]; !approx(a.USD, 1.00) || a.Unpriced || a.Tokens != 110 {
		t.Errorf("session a (duplicate must count once): %+v", a)
	}
	if d := got[3]; !d.Unpriced || d.USD != 0 {
		t.Errorf("unpriced-only session: %+v", d)
	}
}

func TestAggregateCostSessionsToolFilter(t *testing.T) {
	now := time.Date(2026, 10, 8, 15, 0, 0, 0, time.UTC)
	got, err := aggregateCostSessions(strings.NewReader(sessionsFixture()), now, 7, time.UTC, "cursor")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].SessionID != "cccccccc-3" || got[0].Tool != "cursor" {
		t.Fatalf("cursor filter: %+v", got)
	}
	got, _ = aggregateCostSessions(strings.NewReader(sessionsFixture()), now, 7, time.UTC, "claude-code")
	for _, s := range got {
		if s.Tool != "claude-code" {
			t.Errorf("leaked tool %q", s.Tool)
		}
	}
	if len(got) != 3 {
		t.Errorf("claude-code sessions = %d, want 3", len(got))
	}
}
