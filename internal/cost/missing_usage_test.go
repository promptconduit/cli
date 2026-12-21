package cost

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWatcherCountsMissingUsage(t *testing.T) {
	table, err := LoadPriceTable()
	if err != nil {
		t.Fatal(err)
	}
	const session = "mu-session"
	base := time.Date(2026, 11, 26, 15, 0, 0, 0, time.UTC)
	line := func(rid string, i int, usage string) string {
		return fmt.Sprintf(`{"type":"assistant","requestId":%q,"sessionId":%q,"timestamp":%q,"message":{"model":"claude-opus-4-8","content":[{"type":"text","text":"x"}]%s}}`+"\n",
			rid, session, base.Add(time.Duration(i)*time.Minute).Format(time.RFC3339Nano), usage)
	}
	good := `,"usage":{"input_tokens":10,"output_tokens":100,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}`
	zero := `,"usage":{"input_tokens":0,"output_tokens":0,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}`
	summarize := func(body string) SessionSummary {
		p := filepath.Join(t.TempDir(), session+".jsonl")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		w := NewWatcher(table, nil, io.Discard, false)
		w.SeedSession(p)
		s, _ := w.SummaryFor(session)
		return s
	}
	var a strings.Builder
	a.WriteString(line("r1", 0, good))
	b := a.String() + line("r2", 1, zero) + line("r3", 2, zero)
	base1, with := summarize(a.String()), summarize(b)
	if with.MissingUsageRequests != 2 || with.Requests != 1 {
		t.Fatalf("missing=%d requests=%d, want 2 / 1", with.MissingUsageRequests, with.Requests)
	}
	if with.Totals != base1.Totals {
		t.Fatalf("totals changed: %+v vs %+v", with.Totals, base1.Totals)
	}
}
