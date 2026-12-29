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
	reqs, files, unreadable, err := ScanTranscripts(table, from)
	if err != nil || files != 3 || unreadable != 0 {
		t.Fatalf("files = %d, unreadable = %d, err = %v", files, unreadable, err)
	}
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
	reqs, files, _, err := ScanTranscripts(&PriceTable{}, time.Time{})
	if err != nil || len(reqs) != 0 || files != 0 {
		t.Fatalf("got %v, %d files, %v", reqs, files, err)
	}
}
