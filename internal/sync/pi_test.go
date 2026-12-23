package sync

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// recordedPi copies recorded Pi sessions (internal/cost/testdata/pi) into a
// session folder, each written later than the one before.
func recordedPi(t *testing.T, names ...string) string {
	t.Helper()
	dir := t.TempDir()
	for i, n := range names {
		data, err := os.ReadFile(filepath.Join("..", "cost", "testdata", "pi", n+".jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, n+".jsonl")
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(time.Duration(i-10) * time.Minute)
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func piPrompts(t *testing.T, dir string) map[string][]string {
	t.Helper()
	p := NewPiParser([]string{dir})
	paths, err := p.GetTranscriptPaths()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for _, path := range paths {
		conv, err := p.ParseFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if conv.Tool != "pi" || conv.RepoName != "demo" || conv.SourceFileHash == "" {
			t.Errorf("conversation = %s %s %q", conv.Tool, conv.RepoName, conv.SourceFileHash)
		}
		var prompts []string
		for _, m := range conv.Messages {
			if m.Type == "user" {
				prompts = append(prompts, m.Content)
			}
		}
		out[filepath.Base(path)] = prompts
	}
	return out
}

// A forked or cloned session adds only what was typed into it.
func TestPiForksDontRepeatHistory(t *testing.T) {
	alone := piPrompts(t, recordedPi(t, "original"))
	if len(alone["original.jsonl"]) < 5 {
		t.Fatalf("original prompts = %q", alone)
	}
	got := piPrompts(t, recordedPi(t, "original", "fork", "clone"))
	want := map[string][]string{
		"original.jsonl": alone["original.jsonl"],
		"fork.jsonl":     {"only in the fork"},
		"clone.jsonl":    {"only in the clone"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("prompts = %q\nwant %q", got, want)
	}
	// With the original deleted, a copy carries the history.
	if got := piPrompts(t, recordedPi(t, "clone")); len(got["clone.jsonl"]) < 2 {
		t.Errorf("clone alone = %q", got)
	}
}

func TestPiCloneRetryAndSkillPrompts(t *testing.T) {
	dir := t.TempDir()
	write := func(name, id, at string, lines ...string) {
		body := fmt.Sprintf(`{"type":"session","version":3,"id":%q,"timestamp":%q,"cwd":"/work/demo"}`+"\n", id, at)
		for _, l := range lines {
			body += l + "\n"
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	user := func(id, parent, text string) string {
		return fmt.Sprintf(`{"type":"message","id":%q,"parentId":%q,"timestamp":"2026-12-23T00:00:0%s.000Z","message":{"role":"user","content":%q}}`, id, parent, id, text)
	}
	write("a.jsonl", "a", "2026-12-23T00:00:00.000Z", user("1", "0", "deploy it"), "{half a li",
		`{"type":"message","id":"5","parentId":"1","timestamp":"2026-12-23T00:00:05.000Z","message":{"role":"assistant","content":[{"type":"text","text":"ok"},{"type":"toolCall","id":"t","name":"bash","arguments":{}}]}}`,
		`{"type":"message","id":"6","parentId":"5","timestamp":"2026-12-23T00:00:06.000Z","message":{"role":"toolResult","toolCallId":"t","content":[{"type":"text","text":"done"}],"isError":true}}`,
		`{"type":"compaction","id":"7","parentId":"6","timestamp":"2026-12-23T00:00:07.000Z","summary":"deploy it"}`,
		user("2", "7", "<skill name=\"ship\" location=\"/x/SKILL.md\">\nlong text\n</skill>\n\nnow"))
	// Untouched clone; and a fork that resends the same prompt at the same point.
	write("b.jsonl", "b", "2026-12-23T00:01:00.000Z", user("1", "0", "deploy it"))
	write("c.jsonl", "c", "2026-12-23T00:02:00.000Z", user("3", "0", "deploy it"))

	got := piPrompts(t, dir)
	want := map[string][]string{"a.jsonl": {"deploy it", "/skill:ship now"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("prompts = %q, want %q", got, want)
	}

	conv, err := NewPiParser(nil).ParseFile(filepath.Join(dir, "a.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if conv.Summary != "" || len(conv.Messages) != 5 || conv.Messages[2].ToolName != "bash" || *conv.Messages[3].ToolResultSuccess {
		t.Errorf("messages = %+v", conv.Messages)
	}
}
