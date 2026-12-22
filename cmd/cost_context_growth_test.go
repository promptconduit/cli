package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/promptconduit/cli/internal/cost"
)

// growthLines returns n transcript requests with the given input-side tokens
// each, split across fresh input, cache read and cache write.
func growthLines(prefix string, start, n int, tokens int64, sidechain bool) string {
	var b strings.Builder
	base := time.Date(2026, 10, 8, 10, 0, 0, 0, time.UTC)
	for i := start; i < start+n; i++ {
		fmt.Fprintf(&b, `{"type":"assistant","requestId":"%s%d","sessionId":"growth","isSidechain":%t,"timestamp":"%s","message":{"model":"claude-sonnet-5-5","usage":{"input_tokens":%d,"cache_read_input_tokens":%d,"cache_creation_input_tokens":%d,"output_tokens":100}}}`+"\n",
			prefix, i, sidechain, base.Add(time.Duration(i)*time.Minute).Format(time.RFC3339), tokens/10, tokens*8/10, tokens/10)
	}
	return b.String()
}

// runGrowthSession writes the session under a temp HOME and returns the human
// output and the raw context_growth JSON.
func runGrowthSession(t *testing.T, main, subagent string) (string, json.RawMessage) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir := filepath.Join(home, ".claude", "projects", "p")
	files := map[string]string{filepath.Join(dir, "growth.jsonl"): main}
	if subagent != "" {
		files[filepath.Join(dir, "growth", "subagents", "agent-1.jsonl")] = subagent
	}
	for path, body := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	oldSession, oldJSON := costSession, costJSON
	t.Cleanup(func() {
		costSession, costJSON = oldSession, oldJSON
		costSessionCmd.SetOut(nil)
	})
	costSession = "growth"
	run := func(asJSON bool) []byte {
		costJSON = asJSON
		var buf bytes.Buffer
		costSessionCmd.SetOut(&buf)
		if err := runCostSession(costSessionCmd, nil); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}

	human := string(run(false))
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(run(true), &fields); err != nil {
		t.Fatal(err)
	}
	raw, ok := fields["context_growth"]
	if !ok {
		t.Fatal("context_growth missing from --json")
	}
	return human, raw
}

func parseGrowth(t *testing.T, raw json.RawMessage) *cost.ContextGrowth {
	t.Helper()
	var g *cost.ContextGrowth
	if err := json.Unmarshal(raw, &g); err != nil || g == nil {
		t.Fatalf("context_growth = %s (%v), want an object", raw, err)
	}
	return g
}

func TestCostSessionContextGrowthWarns(t *testing.T) {
	human, raw := runGrowthSession(t,
		growthLines("a", 0, 20, 10_000, false)+growthLines("a", 20, 20, 40_000, false), "")
	g := parseGrowth(t, raw)
	if !approx(g.Ratio, 4) || !g.Warning || g.Requests != 40 ||
		!approx(g.FirstMedianInputTokens, 10_000) || !approx(g.LatestMedianInputTokens, 40_000) {
		t.Fatalf("context_growth = %+v", g)
	}
	if g.FirstMedianUSD == nil || g.LatestMedianUSD == nil || *g.LatestMedianUSD <= *g.FirstMedianUSD {
		t.Fatalf("usd medians = %v, %v", g.FirstMedianUSD, g.LatestMedianUSD)
	}
	for _, want := range []string{"Context growth:", "10000 → 40000", "4.0x", "$", "fresh session"} {
		if !strings.Contains(human, want) {
			t.Errorf("output lacks %q:\n%s", want, human)
		}
	}
}

func TestCostSessionContextGrowthFlat(t *testing.T) {
	human, raw := runGrowthSession(t, growthLines("a", 0, 40, 10_000, false), "")
	if g := parseGrowth(t, raw); !approx(g.Ratio, 1) || g.Warning {
		t.Fatalf("context_growth = %+v", g)
	}
	if strings.Contains(human, "Context growth") {
		t.Errorf("flat session warned:\n%s", human)
	}
}

func TestCostSessionContextGrowthTooFewRequests(t *testing.T) {
	// 29 main-thread requests; subagent requests do not make up the number.
	human, raw := runGrowthSession(t,
		growthLines("a", 0, 19, 10_000, false)+growthLines("a", 19, 10, 40_000, false),
		growthLines("s", 29, 20, 40_000, true))
	if string(raw) != "null" {
		t.Fatalf("context_growth = %s, want null", raw)
	}
	if strings.Contains(human, "Context growth") {
		t.Errorf("short session warned:\n%s", human)
	}
}

func TestCostSessionContextGrowthIgnoresSubagents(t *testing.T) {
	// Huge subagent requests both in the subagent transcript and inline in the
	// main one (flagged isSidechain), at both ends of the session.
	main := growthLines("a", 0, 40, 10_000, false) + growthLines("i", 40, 10, 900_000, true)
	sub := growthLines("s", 50, 10, 900_000, false)
	human, raw := runGrowthSession(t, main, sub)
	if g := parseGrowth(t, raw); !approx(g.Ratio, 1) || g.Requests != 40 || g.Warning {
		t.Fatalf("context_growth = %+v", g)
	}
	if strings.Contains(human, "Context growth") {
		t.Errorf("subagents triggered the warning:\n%s", human)
	}
}
