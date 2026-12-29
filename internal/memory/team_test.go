package memory

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeTeam struct {
	pages map[string][]Entry // team -> entries in seq order (index+1 = seq)
}

func (f *fakeTeam) PullTeam(team string, since int64) (PullPage, error) {
	all := f.pages[team]
	var out []Entry
	for i := int(since); i < len(all); i++ {
		out = append(out, all[i])
	}
	return PullPage{Entries: out, Cursor: int64(len(all)), More: false}, nil
}

const teamA = "org-a"

func teamEntry(id, body string, sup ...string) Entry {
	return Entry{ID: id, Scope: ScopePortfolio, Kind: KindDecision, Date: "2026-12-14", UpdatedAt: "2026-12-14T12:00:00Z", Supersedes: sup, Body: body}
}

func TestSyncTeamPullsSupersedeAndTombstones(t *testing.T) {
	s := testStore(t)
	old := teamEntry("01JTEAM0000000000000000001", "Deploy on Fridays.")
	nu := teamEntry("01JTEAM0000000000000000002", "Never deploy on Fridays.", old.ID)
	f := &fakeTeam{pages: map[string][]Entry{teamA: {old, nu}}}

	rep, err := s.SyncTeam(f, "api", teamA)
	if err != nil || rep.Pulled != 2 || rep.Cursor != 2 {
		t.Fatalf("first pull = %+v, %v", rep, err)
	}
	live, _ := s.List(Filter{})
	if len(live) != 1 || live[0].ID != nu.ID || live[0].Team != teamA {
		t.Fatalf("live after supersede = %+v", live)
	}
	// The team id survives the file round trip.
	raw, _ := os.ReadFile(filepath.Join(s.Dir, nu.ID+".md"))
	if !strings.Contains(string(raw), `team: "org-a"`) {
		t.Fatalf("file = %s", raw)
	}
	// A second pull starts from the cursor; a tombstone propagates.
	tomb := nu
	tomb.Deleted, tomb.Body = true, ""
	f.pages[teamA] = append(f.pages[teamA], tomb)
	rep, err = s.SyncTeam(f, "api", teamA)
	if err != nil || rep.Pulled != 1 {
		t.Fatalf("second pull = %+v, %v", rep, err)
	}
	if e, _ := s.Get(nu.ID); !e.Deleted {
		t.Fatalf("tombstone not applied: %+v", e)
	}
	// Local edits to a team entry are refused.
	if _, err := s.Delete(old.ID); !errors.Is(err, ErrTeamEntry) {
		t.Fatalf("delete team entry locally: %v", err)
	}
}

func TestSyncTeamNeverOverwritesPersonalAndHonoursDeny(t *testing.T) {
	s := testStore(t)
	mine := mustWrite(t, s, Entry{Body: "my own"})
	if err := os.WriteFile(filepath.Join(s.Dir, DenyFile), []byte("acme-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &fakeTeam{pages: map[string][]Entry{teamA: {
		teamEntry(mine.ID, "a team entry that collides"),
		teamEntry("01JTEAM0000000000000000003", "mentions acme-secret"),
	}}}
	rep, err := s.SyncTeam(f, "api", teamA)
	if err != nil || rep.Pulled != 0 || len(rep.Refused) != 2 {
		t.Fatalf("pull = %+v, %v", rep, err)
	}
	if e, _ := s.Get(mine.ID); e.IsTeam() || e.Body != "my own" {
		t.Fatalf("personal entry overwritten: %+v", e)
	}
}

func TestDropTeamsExceptTombstonesLeftTeams(t *testing.T) {
	s := testStore(t)
	f := &fakeTeam{pages: map[string][]Entry{
		teamA:   {teamEntry("01JTEAM0000000000000000004", "team a")},
		"org-b": {teamEntry("01JTEAM0000000000000000005", "team b")},
	}}
	for _, team := range []string{teamA, "org-b"} {
		if _, err := s.SyncTeam(f, "api", team); err != nil {
			t.Fatal(err)
		}
	}
	n, err := s.DropTeamsExcept("api", []string{teamA})
	if err != nil || n != 1 {
		t.Fatalf("drop = %d, %v", n, err)
	}
	live, _ := s.List(Filter{})
	if len(live) != 1 || live[0].Team != teamA {
		t.Fatalf("live = %+v", live)
	}
	st, err := s.LoadSyncState()
	if err != nil {
		t.Fatal(err)
	}
	kept := st.Teams[teamKey("api", teamA)]
	if st.Teams[teamKey("api", "org-b")] != nil || kept == nil || kept.Cursor != 1 {
		t.Fatal("cursor of the team left should be forgotten, the other kept")
	}
}

func TestPersonalSyncSkipsTeamEntries(t *testing.T) {
	s := testStore(t)
	if _, err := s.SyncTeam(&fakeTeam{pages: map[string][]Entry{teamA: {teamEntry("01JTEAM0000000000000000006", "team")}}}, "api", teamA); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, s, Entry{Body: "mine"})
	c := newFakeCloud()
	rep, err := s.Sync(c, "api")
	if err != nil || rep.Pushed != 1 || len(rep.Refused) != 0 {
		t.Fatalf("sync = %+v, %v", rep, err)
	}
	if _, ok := c.rows["01JTEAM0000000000000000006"]; ok {
		t.Fatal("team entry pushed to personal memory")
	}
}

func TestContextBlockMarksTeam(t *testing.T) {
	e := teamEntry("01JTEAM0000000000000000007", "Merge once CI is green.")
	e.Team = teamA
	block, n := ContextBlock([]Entry{e}, 0)
	if n != 1 || !strings.Contains(block, "[team decision, portfolio") || !strings.Contains(block, "approved for your whole team") {
		t.Fatalf("block = %q", block)
	}
}
