package cost

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func scanLine(req, session, ts, model, cwd string, in int) string {
	return fmt.Sprintf(`{"type":"assistant","requestId":%q,"sessionId":%q,"timestamp":%q,"cwd":%q,"message":{"model":%q,"usage":{"input_tokens":%d,"output_tokens":10}}}`+"\n",
		req, session, ts, cwd, model, in)
}

func TestScanTranscripts(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	write := func(rel, body string) string {
		p := filepath.Join(home, ".claude", "projects", rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	const model = "claude-sonnet-4-5"
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	first := scanLine("r1", "s1", "2026-12-02T10:00:00Z", model, "/w/a", 100)
	write("-w-a/s1.jsonl", `{"type":"user","message":{"content":"the \"usage\" of \"assistant\""}}`+"\n"+
		first+first+ // one line per content block, same request
		"not json \"assistant\" \"usage\"\n"+
		scanLine("old", "s1", "2026-11-30T10:00:00Z", model, "/w/a", 100))
	write("-w-a/s1/subagents/agent-x.jsonl", scanLine("r2", "s1", "2026-12-02T10:01:00Z", model, "/w/a", 200))
	write("-w-b/s2.jsonl", first+scanLine("r3", "s2", "2026-12-03T10:00:00Z", "mystery", "/w/b", 300)) // forked: repeats r1
	stale := write("-w-c/s3.jsonl", scanLine("r4", "s3", "2026-12-03T10:00:00Z", model, "/w/c", 1))
	before := from.Add(-time.Hour)
	if err := os.Chtimes(stale, before, before); err != nil {
		t.Fatal(err)
	}

	table, err := LoadBundledPriceTable()
	if err != nil {
		t.Fatal(err)
	}
	scan, err := ScanTranscripts(table, from)
	if err != nil || scan.Files != 3 || scan.Unreadable != 0 {
		t.Fatalf("files = %d, unreadable = %d, err = %v", scan.Files, scan.Unreadable, err)
	}
	reqs := scan.Requests
	if len(reqs) != 3 {
		t.Fatalf("got %d requests, want r1, r2, r3 once each: %+v", len(reqs), reqs)
	}
	got := map[string]ScannedRequest{}
	for _, r := range reqs {
		got[r.key] = r
	}
	if r := got["r1"]; r.Cwd != "/w/a" || !r.Priced || r.USD <= 0 {
		t.Errorf("r1 = %+v", r)
	}
	if r := got["r2"]; r.Tokens.Input != 200 {
		t.Errorf("subagent request = %+v", r)
	}
	if r := got["r3"]; r.Priced || r.USD != 0 {
		t.Errorf("unknown model must stay unpriced: %+v", r)
	}
}

func TestScanTranscriptsNoClaude(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	scan, err := ScanTranscripts(&PriceTable{}, time.Time{})
	if err != nil || len(scan.Requests) != 0 || scan.Files != 0 {
		t.Fatalf("got %+v, %v", scan, err)
	}
}

// cached is a request line with cache traffic. write goes to the 1h cache.
func cached(req, ts, model string, read, write int, extra string) string {
	return fmt.Sprintf(`{"type":"assistant","requestId":%q,"sessionId":"s1","timestamp":%q,"cwd":"/w/a"%s,"message":{"model":%q,"content":[{"type":"tool_use","id":"toolu_%s","name":"Agent"}],"usage":{"input_tokens":5,"output_tokens":10,"cache_read_input_tokens":%d,"cache_creation_input_tokens":%d,"cache_creation":{"ephemeral_1h_input_tokens":%d,"ephemeral_5m_input_tokens":0}}}}`+"\n",
		req, ts, extra, model, req, read, write, write)
}

func promptLine(id, ts, origin, text string) string {
	return fmt.Sprintf(`{"type":"user","uuid":"u-%s","promptId":%q,"sessionId":"s1","timestamp":%q,"cwd":"/w/a","origin":{"kind":%q},"message":{"content":%q}}`+"\n", id, id, ts, origin, text)
}

func scanSession(t *testing.T, files map[string]string) (Scan, map[string]ScannedRequest) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for rel, body := range files {
		p := filepath.Join(home, ".claude", "projects", "-w-a", rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	table, err := LoadBundledPriceTable()
	if err != nil {
		t.Fatal(err)
	}
	scan, err := ScanTranscripts(table, time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	byKey := map[string]ScannedRequest{}
	for _, r := range scan.Requests {
		byKey[r.key] = r
	}
	return scan, byKey
}

func TestScanRebuilds(t *testing.T) {
	const opus, sonnet = "claude-opus-4-5", "claude-sonnet-4-5"
	_, got := scanSession(t, map[string]string{"s1.jsonl": "" +
		cached("before", "2026-12-01T23:50:00Z", opus, 0, 100_000, "") + // outside the window, still the one before
		cached("warm", "2026-12-02T00:10:00Z", opus, 100_000, 2_000, "") +
		cached("idle", "2026-12-02T02:00:00Z", opus, 0, 103_000, "") +
		cached("partly", "2026-12-02T02:01:00Z", opus, 60_000, 45_000, "") +
		cached("switch", "2026-12-02T02:02:00Z", sonnet, 0, 106_000, "") +
		`{"type":"system","subtype":"compact_boundary"}` + "\n" +
		cached("compacted", "2026-12-02T02:03:00Z", sonnet, 0, 30_000, "") +
		cached("small", "2026-12-02T09:00:00Z", sonnet, 20_000, 10_000, "")})
	for key, want := range map[string]string{
		"warm": "", "idle": RebuildIdle, "partly": RebuildChanged, "switch": RebuildModel, "compacted": "", "small": "",
	} {
		b := got[key].Rebuild
		if (b == nil) != (want == "") || (b != nil && b.Cause != want) {
			t.Errorf("%s: rebuild = %+v, want %q", key, b, want)
		}
	}
	b := got["idle"].Rebuild
	// 1h writes cost 2x fresh input and reads 0.1x; the rebuild added the rest.
	if b == nil || b.Tokens != 102_005 || b.TTL != time.Hour {
		t.Fatalf("idle = %+v", b)
	}
	if paid := got["idle"].USD; b.USD <= paid*.8 || b.USD >= paid {
		t.Errorf("idle rebuild added $%f of a $%f request", b.USD, paid)
	}
	if got["warm"].First || len(got) != 6 {
		t.Errorf("the session started before the window: %+v", got)
	}
}

func TestScanPrompts(t *testing.T) {
	const m = "claude-opus-4-5"
	scan, got := scanSession(t, map[string]string{
		"s1.jsonl": promptLine("p1", "2026-12-02T10:00:00Z", "human", "Run the audit") +
			cached("a", "2026-12-02T10:00:10Z", m, 0, 50_000, `,"effort":"high","attributionSkill":"review"`) +
			promptLine("p2", "2026-12-02T10:05:00Z", "human", "Something else") +
			cached("b", "2026-12-02T10:05:10Z", m, 50_000, 100, `,"effort":{"level":"new shape"}`) +
			promptLine("n1", "2026-12-02T10:06:00Z", "task-notification", "<task-notification>\n<task-id>x</task-id>\n<tool-use-id>toolu_a</tool-use-id>") +
			cached("c", "2026-12-02T10:06:10Z", m, 50_100, 100, ""),
		"s1/subagents/agent-x.jsonl":     promptLine("p1", "2026-12-02T10:00:20Z", "", "Look at everything") + cached("sub", "2026-12-02T10:07:00Z", m, 0, 30_000, ""),
		"s1/subagents/agent-x.meta.json": `{"agentType":"Explore"}`,
		"s1/subagents/agent-y.jsonl":     promptLine("n1", "2026-12-02T10:06:20Z", "", "Follow up") + cached("sub2", "2026-12-02T10:08:00Z", m, 0, 30_000, `,"attributionAgent":"Plan"`),
		"s1/subagents/w/agent-old.jsonl": cached("sub3", "2026-12-02T10:05:30Z", m, 0, 30_000, ""),
	})
	if len(scan.Prompts) != 2 || scan.Prompts["p1"].Text != "Run the audit" {
		t.Errorf("only what a person typed is a prompt: %+v", scan.Prompts)
	}
	for key, want := range map[string]string{
		"a": "p1", "b": "p2",
		"c":   "p1", // the task p1 launched reported back while p2 was the latest
		"sub": "p1", "sub2": "p1", "sub3": "p2",
	} {
		if got[key].Prompt != want {
			t.Errorf("%s belongs to %q, want %q", key, got[key].Prompt, want)
		}
	}
	if a := got["a"]; a.Effort != "high" || a.Skill != "review" || !a.First || a.Subagent {
		t.Errorf("a = %+v", a)
	}
	if b := got["b"]; b.Effort != "" || b.USD <= 0 {
		t.Errorf("a field of another type must not cost us the request: %+v", b)
	}
	for key, want := range map[string]string{"sub": "Explore", "sub2": "Plan", "sub3": "subagent"} {
		if r := got[key]; !r.Subagent || r.Agent != want || r.First || r.SessionID != "s1" {
			t.Errorf("%s = %+v, want agent %q", key, r, want)
		}
	}
}
