package cmd

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	intsync "github.com/promptconduit/cli/internal/sync"
)

// fakeTranscripts serves conversations from real files (so mtimes work)
// without reading ~/.claude.
type fakeTranscripts struct {
	convs map[string]*intsync.ParsedConversation
	paths []string
}

func (f *fakeTranscripts) GetToolName() string                   { return "claude-code" }
func (f *fakeTranscripts) GetTranscriptPaths() ([]string, error) { return f.paths, nil }
func (f *fakeTranscripts) ParseFile(p string) (*intsync.ParsedConversation, error) {
	return f.convs[p], nil
}

func setupPropose(t *testing.T, reply string) (prompts *[]string) {
	t.Helper()
	home := memHome(t)
	dir := filepath.Join(home, "transcripts")
	_ = os.MkdirAll(filepath.Join(dir, "subagents"), 0o700)
	ft := &fakeTranscripts{convs: map[string]*intsync.ParsedConversation{}}
	end := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	add := func(name, id, repo string, msgs ...intsync.ParsedMessage) {
		p := filepath.Join(dir, name)
		_ = os.WriteFile(p, []byte("{}"), 0o600)
		ft.paths = append(ft.paths, p)
		ft.convs[p] = &intsync.ParsedConversation{SessionID: id, Tool: "claude-code", RepoName: repo, EndedAt: end, SourceFileHash: "h-" + id, Messages: msgs}
	}
	user := func(c string) intsync.ParsedMessage { return intsync.ParsedMessage{Type: "user", Content: c} }
	add("a.jsonl", "sess-a", "acme-api",
		user("<system-reminder>ignore me</system-reminder>"),
		user("From now on merge your own PRs once CI is green."),
		intsync.ParsedMessage{Type: "user", ToolUseID: "t1", Content: "tool output"},
		intsync.ParsedMessage{Type: "assistant", Content: "Understood, I will merge once green."})
	add("b.jsonl", "sess-b", "other-repo", user("Use pnpm here."))
	add("subagents/c.jsonl", "sess-c", "acme-api", user("subagent work"))
	old := filepath.Join(dir, "old.jsonl")
	_ = os.WriteFile(old, []byte("{}"), 0o600)
	_ = os.Chtimes(old, time.Now().AddDate(0, 0, -60), time.Now().AddDate(0, 0, -60))
	ft.paths = append(ft.paths, old)
	ft.convs[old] = &intsync.ParsedConversation{SessionID: "sess-old", RepoName: "acme-api", Messages: []intsync.ParsedMessage{user("ancient")}}

	var seen []string
	origP, origAI, origProv := memoryTranscriptParser, memoryProposeAI, memoryProposeProvider
	memoryTranscriptParser = func() (intsync.Parser, error) { return ft, nil }
	memoryProposeProvider = func() (string, error) { return "claude-cli", nil }
	memoryProposeAI = func(_, system, prompt string) (string, error) {
		seen = append(seen, prompt)
		return reply, nil
	}
	t.Cleanup(func() { memoryTranscriptParser, memoryProposeAI, memoryProposeProvider = origP, origAI, origProv })
	return &seen
}

const proposeReply = "```json\n" + `{"memories":[
 {"session":1,"kind":"decision","scope":"project","text":"Merge your own PRs once CI is green (owner, this week).","why":"user said so","confidence":0.9},
 {"session":1,"kind":"fact","scope":"portfolio","text":"Ship mail to 12 Example Oak Ct.","confidence":0.5},
 {"session":9,"kind":"fact","text":"unknown session"}
]}` + "\n```"

func TestMemoryProposeApproveReject(t *testing.T) {
	prompts := setupPropose(t, proposeReply)
	out, err := memCLI(t, "memory", "propose", "--repo", "acme-api", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var res proposeResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if res.Sessions != 1 || len(res.Proposed) != 1 || len(res.Skipped) != 1 || res.Skipped[0].Reason != "looks like a street address" {
		t.Fatalf("result = %s", out)
	}
	p := res.Proposed[0]
	if p.Scope != "acme-api" || p.Kind != "decision" || p.Source != "transcript:claude-code/sess-a" {
		t.Fatalf("proposal = %+v", p)
	}
	prompt := (*prompts)[0]
	if !strings.Contains(prompt, "merge your own PRs") || strings.Contains(prompt, "ignore me") || strings.Contains(prompt, "tool output") ||
		strings.Contains(prompt, "subagent work") || strings.Contains(prompt, "ancient") || strings.Contains(prompt, "pnpm") {
		t.Errorf("prompt picked the wrong text:\n%s", prompt)
	}

	// Not in memory until approved.
	if out, _ := memCLI(t, "memory", "list", "--json"); !strings.Contains(out, `"entries": []`) {
		t.Fatalf("proposal leaked into memory: %s", out)
	}
	// Second run: the session was already read.
	if out, _ := memCLI(t, "memory", "propose", "--repo", "acme-api"); !strings.Contains(out, "No new Claude Code sessions") {
		t.Errorf("second run: %s", out)
	}
	// --force reads it again, but the pending proposal isn't duplicated.
	out, _ = memCLI(t, "memory", "propose", "--repo", "acme-api", "--force", "--json")
	if !strings.Contains(out, "already proposed") {
		t.Errorf("forced run: %s", out)
	}

	// The CLI and MCP see the same queue.
	if r := toolText(callTool(t, "memory_proposals", `{}`)); !strings.Contains(r, p.ID) {
		t.Errorf("memory_proposals: %s", r)
	}
	if out, _ := memCLI(t, "memory", "proposals"); !strings.Contains(out, p.ID) || !strings.Contains(out, "memory approve") {
		t.Errorf("proposals table: %s", out)
	}

	r := callTool(t, "memory_approve", `{"id":"`+p.ID+`"}`)
	if r["isError"] == true {
		t.Fatalf("memory_approve: %s", toolText(r))
	}
	out, _ = memCLI(t, "memory", "list", "--json")
	if !strings.Contains(out, "transcript:claude-code/sess-a") {
		t.Errorf("approved entry missing: %s", out)
	}
	if _, err := memCLI(t, "memory", "approve", p.ID); err == nil {
		t.Error("approving twice should fail")
	}

	out, _ = memCLI(t, "memory", "proposals", "--status", "all", "--json")
	if !strings.Contains(out, `"approved": 1`) || !strings.Contains(out, `"pending": 0`) {
		t.Errorf("counts after approval: %s", out)
	}
}

// Sessions that didn't fit in the prompt stay unread for the next run.
func TestMemoryProposeLeavesWhatDidNotFit(t *testing.T) {
	prompts := setupPropose(t, `{"memories":[]}`)
	p, _ := memoryTranscriptParser()
	ft := p.(*fakeTranscripts)
	const n = proposeDefaultSessions
	for i := 0; i < n; i++ {
		path := filepath.Join(t.TempDir(), "big.jsonl")
		if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		conv := &intsync.ParsedConversation{
			SessionID: fmt.Sprintf("big-%d", i), RepoName: "big", SourceFileHash: fmt.Sprintf("h-big-%d", i),
			EndedAt: time.Now().UTC().Format(time.RFC3339),
		}
		for k := 0; k < proposeMaxPrompts; k++ {
			conv.Messages = append(conv.Messages, intsync.ParsedMessage{
				Type: "user", Content: fmt.Sprintf("marker-%d. ", i) + strings.Repeat("words ", proposePromptChars),
			})
		}
		ft.paths, ft.convs[path] = append(ft.paths, path), conv
	}

	out, err := memCLI(t, "memory", "propose", "--repo", "big")
	if err != nil || !strings.Contains(out, "more didn't fit") {
		t.Fatalf("first run: %q %v", out, err)
	}
	if out, err = memCLI(t, "memory", "propose", "--repo", "big"); err != nil {
		t.Fatalf("second run: %q %v", out, err)
	}
	all := strings.Join(*prompts, "\n")
	for i := 0; i < n; i++ {
		if !strings.Contains(all, fmt.Sprintf("marker-%d.", i)) {
			t.Errorf("session %d was marked read without being sent", i)
		}
	}
}

func TestMemoryRejectIsRemembered(t *testing.T) {
	setupPropose(t, `{"memories":[{"session":1,"kind":"lesson","scope":"project","text":"Run the linter before pushing."}]}`)
	out, err := memCLI(t, "memory", "propose", "--repo", "acme-api", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var res proposeResult
	_ = json.Unmarshal([]byte(out), &res)
	if len(res.Proposed) != 1 {
		t.Fatalf("%s", out)
	}
	if out, err := memCLI(t, "memory", "reject", res.Proposed[0].ID); err != nil || !strings.Contains(out, "Rejected") {
		t.Fatalf("reject: %q %v", out, err)
	}
	out, _ = memCLI(t, "memory", "propose", "--repo", "acme-api", "--force", "--json")
	if !strings.Contains(out, "rejected before") {
		t.Errorf("rejected idea came back: %s", out)
	}
	if r := callTool(t, "memory_reject", `{"id":"`+res.Proposed[0].ID+`"}`); r["isError"] == true {
		t.Errorf("rejecting again should be a no-op: %s", toolText(r))
	}
	out, _ = memCLI(t, "memory", "proposals", "--status", "all", "--json")
	if !strings.Contains(out, `"rejected": 1`) {
		t.Errorf("counts: %s", out)
	}
}

func TestMemoryProposeDryRunQueuesNothing(t *testing.T) {
	setupPropose(t, `{"memories":[{"session":1,"kind":"fact","scope":"portfolio","text":"Prod runs on Workers."}]}`)
	out, err := memCLI(t, "memory", "propose", "--repo", "", "--dry-run")
	if err != nil || !strings.Contains(out, "Prod runs on Workers") || !strings.Contains(out, "nothing queued") {
		t.Fatalf("%q %v", out, err)
	}
	if out, _ := memCLI(t, "memory", "proposals", "--json"); !strings.Contains(out, `"proposals": []`) {
		t.Errorf("dry run queued: %s", out)
	}
	// Dry run doesn't mark sessions read.
	if out, _ := memCLI(t, "memory", "propose", "--repo", "", "--dry-run"); !strings.Contains(out, "Prod runs on Workers") {
		t.Errorf("second dry run: %s", out)
	}
}

func TestParseSince(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	if got, _ := parseSince("14d", now); !got.Equal(now.AddDate(0, 0, -14)) {
		t.Errorf("14d = %v", got)
	}
	if got, _ := parseSince("36h", now); !got.Equal(now.Add(-36 * time.Hour)) {
		t.Errorf("36h = %v", got)
	}
	if _, err := parseSince("2026-12-01", now); err != nil {
		t.Error(err)
	}
	if _, err := parseSince("soon", now); err == nil {
		t.Error("expected an error")
	}
}
