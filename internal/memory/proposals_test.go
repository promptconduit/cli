package memory

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProposeApproveWritesEntryWithSource(t *testing.T) {
	s := testStore(t)
	added, skipped, err := s.Propose([]Candidate{{
		Scope: "acme-api", Kind: "decision", Body: "Merge your own PRs once CI is green.",
		Source: "transcript:claude-code/sess-1", SessionID: "sess-1", Confidence: 0.9,
	}})
	if err != nil || len(skipped) != 0 || len(added) != 1 {
		t.Fatalf("added=%v skipped=%v err=%v", added, skipped, err)
	}
	if es, _ := s.List(Filter{}); len(es) != 0 {
		t.Fatalf("a proposal must not join the store before approval, got %d entries", len(es))
	}
	e, p, err := s.ApproveProposal(strings.ToLower(added[0].ID), ApproveOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if e.Source != "transcript:claude-code/sess-1" || e.Scope != "acme-api" || e.Kind != "decision" {
		t.Fatalf("entry = %+v", e)
	}
	if p.Status != ProposalApproved || p.EntryID != e.ID {
		t.Fatalf("proposal = %+v", p)
	}
	if _, _, err := s.ApproveProposal(p.ID, ApproveOptions{}); err == nil {
		t.Fatal("approving twice should fail")
	}
	c, _ := s.CountProposals()
	if c.Approved != 1 || c.Pending != 0 {
		t.Fatalf("counts = %+v", c)
	}
}

func TestRejectedIsNotProposedAgain(t *testing.T) {
	s := testStore(t)
	added, _, _ := s.Propose([]Candidate{{Body: "Deploys run from CI only."}})
	if _, err := s.RejectProposal(added[0].ID); err != nil {
		t.Fatal(err)
	}
	// Same meaning, different case and punctuation.
	again, skipped, err := s.Propose([]Candidate{{Body: "deploys run from ci only"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(again) != 0 || len(skipped) != 1 || !strings.HasPrefix(skipped[0].Reason, "rejected before") {
		t.Fatalf("again=%v skipped=%v", again, skipped)
	}
	// Rejecting twice is a no-op, approving a rejected one fails.
	if _, err := s.RejectProposal(added[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ApproveProposal(added[0].ID, ApproveOptions{}); err == nil {
		t.Fatal("approving a rejected proposal should fail")
	}
}

func TestPendingDuplicateIsSkipped(t *testing.T) {
	s := testStore(t)
	added, skipped, _ := s.Propose([]Candidate{{Body: "Use pnpm, not npm."}, {Body: "use pnpm not npm"}})
	if len(added) != 1 || len(skipped) != 1 {
		t.Fatalf("added=%v skipped=%v", added, skipped)
	}
}

func TestDuplicateOfEntryIsFlaggedAsSupersede(t *testing.T) {
	s := testStore(t)
	old := mustWrite(t, s, Entry{Kind: "decision", Body: "Merge your own PRs once CI is green on the main branch."})
	exact, skipped, _ := s.Propose([]Candidate{{Body: "merge your own PRs once CI is green on the main branch"}})
	if len(exact) != 0 || len(skipped) != 1 || !strings.Contains(skipped[0].Reason, old.ID) {
		t.Fatalf("an exact restatement should be skipped: added=%v skipped=%v", exact, skipped)
	}
	added, _, _ := s.Propose([]Candidate{{Kind: "decision", Body: "Merge your own PRs once CI is green on main, but wait for a second reviewer."}})
	if len(added) != 1 || len(added[0].PossibleSupersedes) != 1 || added[0].PossibleSupersedes[0] != old.ID {
		t.Fatalf("expected a possible supersede of %s, got %+v", old.ID, added)
	}
	e, _, err := s.ApproveProposal(added[0].ID, ApproveOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(e.Supersedes) != 1 || e.Supersedes[0] != old.ID {
		t.Fatalf("approval should supersede %s, got %v", old.ID, e.Supersedes)
	}
	if got, _ := s.Get(old.ID); got.SupersededBy != e.ID {
		t.Fatalf("old entry superseded_by = %q", got.SupersededBy)
	}
}

func TestApproveAsNewKeepsOldEntry(t *testing.T) {
	s := testStore(t)
	old := mustWrite(t, s, Entry{Body: "Run the release from a tag on main after CI is green."})
	added, _, _ := s.Propose([]Candidate{{Body: "Run the release from a tag on main after CI and docs checks are green.", Supersedes: []string{old.ID, "01ZZZZZZZZZZZZZZZZZZZZZZZZ"}}})
	if len(added) != 1 || len(added[0].PossibleSupersedes) != 1 {
		t.Fatalf("unknown ids must be dropped: %+v", added)
	}
	e, _, err := s.ApproveProposal(added[0].ID, ApproveOptions{AsNew: true, Body: "Release from a tag on main once CI and docs checks pass.", Private: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(e.Supersedes) != 0 || !e.Private || !strings.HasPrefix(e.Body, "Release from a tag") {
		t.Fatalf("entry = %+v", e)
	}
}

func TestProposeAppliesGuards(t *testing.T) {
	s := testStore(t)
	if err := os.WriteFile(filepath.Join(s.Dir, DenyFile), []byte("# secrets\nproject-x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	added, skipped, err := s.Propose([]Candidate{
		{Body: "Project-X launches in March."},
		{Body: "Ship invoices to 12 Example Oak Ct from now on."},
		{Body: "x", Kind: "rumor"},
		{Body: "   "},
		{Body: strings.Repeat("a ", MaxBodyLen)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(added) != 0 || len(skipped) != 5 {
		t.Fatalf("added=%v skipped=%v", added, skipped)
	}
	want := []string{"deny list", "looks like a street address", `bad kind "rumor"`, "empty text", "text too long"}
	for i, w := range want {
		if skipped[i].Reason != w {
			t.Errorf("skip %d reason = %q, want %q", i, skipped[i].Reason, w)
		}
	}
	// An approval edit can't sneak an address in either.
	ok, _, _ := s.Propose([]Candidate{{Body: "Invoices go out on the first of the month."}})
	if _, _, err := s.ApproveProposal(ok[0].ID, ApproveOptions{Body: "Invoices go to 12 Example Oak Ct."}); err == nil {
		t.Fatal("expected the address guard on approval")
	}
}

func TestAnalyzedAndNotFound(t *testing.T) {
	s := testStore(t)
	if err := s.MarkAnalyzed([]string{"h1", ""}); err != nil {
		t.Fatal(err)
	}
	a, err := s.Analyzed()
	if err != nil || !a["h1"] || len(a) != 1 {
		t.Fatalf("analyzed=%v err=%v", a, err)
	}
	if _, err := s.RejectProposal("nope"); !errors.Is(err, ErrProposalNotFound) {
		t.Fatalf("err = %v", err)
	}
	// The queue file must not show up as an entry.
	if es, _ := s.All(); len(es) != 0 {
		t.Fatalf("entries = %v", es)
	}
}
