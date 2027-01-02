package cost

import (
	"math"
	"os"
	"path/filepath"
	"testing"
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-12 }

// TestResolvePrice_ClaudeFiveFive pins the 5.5 generation to Anthropic's list
// rates. Sonnet 5.5 cache reads are 0.05x input ($0.10/MTok), like Opus 5.5 —
// not Sonnet 5's standard 0.1x.
func TestResolvePrice_ClaudeFiveFive(t *testing.T) {
	tbl := mustTable(t)
	cases := []struct {
		model                              string
		in, out, write5m, write1h, cacheRd float64
	}{
		{"claude-sonnet-5-5", 2e-6, 10e-6, 2.5e-6, 4e-6, 0.1e-6},
		{"claude-haiku-5-5", 0.1e-6, 0.5e-6, 0.125e-6, 0.2e-6, 0.01e-6},
		{"claude-opus-5-5", 4e-6, 20e-6, 5e-6, 8e-6, 0.2e-6},
		{"claude-fable-5-1", 10e-6, 50e-6, 12.5e-6, 20e-6, 0.25e-6},
	}
	for _, tc := range cases {
		key, mp, ok := tbl.resolve(tc.model)
		if !ok || key != tc.model {
			t.Errorf("%s: resolved to %q ok=%v, want its own row", tc.model, key, ok)
			continue
		}
		if !near(mp.Input, tc.in) || !near(mp.Output, tc.out) || !near(mp.CacheCreation, tc.write5m) ||
			!near(mp.CacheCreation1h, tc.write1h) || !near(mp.CacheRead, tc.cacheRd) {
			t.Errorf("%s: rates %+v", tc.model, mp)
		}
	}
}

// TestResolvePrice_December2026Models pins the models added on 2026-12-21.
// Without their own rows, claude-opus-5-6 and claude-sonnet-5-6 trim to
// claude-opus-5 and claude-sonnet-5 and read high, and the rest go unpriced.
func TestResolvePrice_December2026Models(t *testing.T) {
	tbl := mustTable(t)
	for _, tc := range []struct {
		model            string
		in, out, cacheRd float64
	}{
		{"claude-opus-5-6", 4e-6, 20e-6, 0.2e-6},
		{"claude-sonnet-5-6", 2e-6, 10e-6, 0.1e-6},
		{"gemini-helium", 1.5e-6, 7.5e-6, 0.075e-6},
		{"muse-ember-1.1", 0.07e-6, 0.35e-6, 0.002e-6},
		{"amazon-ergo", 1.1e-6, 3.3e-6, 0.033e-6},
	} {
		key, mp, ok := tbl.resolve(tc.model)
		if !ok || key != tc.model || !near(mp.Input, tc.in) || !near(mp.Output, tc.out) || !near(mp.CacheRead, tc.cacheRd) {
			t.Errorf("%s: resolved to %q ok=%v, rates %+v", tc.model, key, ok, mp)
		}
	}
	if mp, ok := tbl.ResolvePriceForSpeed("claude-opus-5-6", SpeedFast); !ok || !near(mp.Input, 8e-6) || !near(mp.Output, 40e-6) {
		t.Errorf("claude-opus-5-6 fast mode: ok=%v rates %+v", ok, mp)
	}
}

// TestResolvePrice_January2027Rates pins the 2027-01-01 card: Google's
// introductory Gemini 3.6/3.7/3.8 Flash price ended, and Cursor's Grok 5 Beta
// got rows. An effort suffix must stay on the same row, so a 576k request is
// never priced at the cheaper standard rate.
func TestResolvePrice_January2027Rates(t *testing.T) {
	tbl := mustTable(t)
	for _, tc := range []struct {
		model, key       string
		in, out, cacheRd float64
	}{
		{"gemini-3.6-flash", "gemini-3.6-flash", 1.5e-6, 7.5e-6, 0.15e-6},
		{"gemini-3.7-flash", "gemini-3.7-flash", 1.5e-6, 7.5e-6, 0.15e-6},
		{"gemini-3.8-flash", "gemini-3.8-flash", 1.5e-6, 7.5e-6, 0.15e-6},
		{"grok-5-beta", "grok-5-beta", 1e-6, 3e-6, 0.1e-6},
		{"grok-5-beta-high", "grok-5-beta", 1e-6, 3e-6, 0.1e-6},
		{"grok-5-beta-576k", "grok-5-beta-576k", 2e-6, 6e-6, 0.2e-6},
		{"grok-5-beta-576k-high", "grok-5-beta-576k", 2e-6, 6e-6, 0.2e-6},
	} {
		key, mp, ok := tbl.resolve(tc.model)
		if !ok || key != tc.key || !near(mp.Input, tc.in) || !near(mp.Output, tc.out) || !near(mp.CacheRead, tc.cacheRd) {
			t.Errorf("%s: resolved to %q ok=%v, rates %+v", tc.model, key, ok, mp)
		}
	}
}

// TestCostForUsage_HaikuLongContext checks Haiku 5.5's two rate cards: a
// prompt (input + cache read + cache write) of 100K tokens or fewer uses the
// standard card; above that the whole request bills at the 5x card.
func TestCostForUsage_HaikuLongContext(t *testing.T) {
	tbl := mustTable(t)
	mp, ok := tbl.ResolvePrice("claude-haiku-5-5")
	if !ok {
		t.Fatal("claude-haiku-5-5 must resolve")
	}

	// Exactly at the threshold: standard card.
	at := Usage{InputTokens: 10_000, CacheReadInputTokens: 80_000, CacheCreationInput: 10_000, OutputTokens: 1_000}
	c, _ := CostForUsage(at, mp)
	want := 10_000*0.1e-6 + 80_000*0.01e-6 + 10_000*0.125e-6 + 1_000*0.5e-6
	if !near(c.Total, want) {
		t.Errorf("at threshold: total %.10f, want %.10f", c.Total, want)
	}

	// One token over, with the 5m/1h split: long-context card for every part.
	over := Usage{InputTokens: 10_001, CacheReadInputTokens: 80_000, OutputTokens: 1_000,
		CacheCreationInput: 10_000, Ephemeral5mTokens: 4_000, Ephemeral1hTokens: 6_000}
	c, _ = CostForUsage(over, mp)
	want = 10_001*0.5e-6 + 80_000*0.05e-6 + 4_000*0.625e-6 + 6_000*1e-6 + 1_000*2.5e-6
	if !near(c.Total, want) {
		t.Errorf("over threshold: total %.10f, want %.10f", c.Total, want)
	}

	// Models without a long-context card are unaffected by prompt size.
	opus, _ := tbl.ResolvePrice("claude-opus-5-5")
	big := Usage{InputTokens: 900_000}
	if c, _ := CostForUsage(big, opus); !near(c.Total, 900_000*4e-6) {
		t.Errorf("opus 5.5 at 900K input: %.6f", c.Total)
	}
}

// TestResolvePriceForSpeed covers Anthropic fast mode: a usage.speed of "fast"
// prices from the model's @fast row, a model without one stays at its
// standard rate, and plain ResolvePrice (and Cursor's "-fast" display ids,
// which prefix-trim) never reach an @fast row.
func TestResolvePriceForSpeed(t *testing.T) {
	tbl := mustTable(t)
	cases := []struct {
		model, speed string
		wantIn       float64
	}{
		{"claude-opus-5-5", "fast", 8e-6},
		{"claude-opus-5-5", "standard", 4e-6},
		{"claude-opus-5-5", "", 4e-6},
		{"claude-opus-5", "fast", 10e-6},
		{"claude-opus-4-8", "fast", 10e-6},
		{"claude-opus-4-8-20260101", "fast", 10e-6}, // dated id trims, then fast row
		{"claude-sonnet-5-5", "fast", 2e-6},         // no fast row: standard rate
	}
	for _, tc := range cases {
		mp, ok := tbl.ResolvePriceForSpeed(tc.model, tc.speed)
		if !ok || !near(mp.Input, tc.wantIn) {
			t.Errorf("ResolvePriceForSpeed(%q, %q) input = %v ok=%v, want %v", tc.model, tc.speed, mp.Input, ok, tc.wantIn)
		}
	}
	if _, ok := tbl.models["claude-opus-5-5"+fastSuffix]; !ok {
		t.Error("claude-opus-5-5@fast row missing")
	}
	if _, ok := tbl.ResolvePriceForSpeed("not-a-model", "fast"); ok {
		t.Error("an unknown model must stay unpriced in fast mode")
	}
}

func TestParseClaudeCodeLine_FastMode(t *testing.T) {
	tbl := mustTable(t)
	line := []byte(`{"type":"assistant","requestId":"req_fast","sessionId":"s","message":{"model":"claude-opus-5-5","usage":{"input_tokens":1000000,"output_tokens":0,"speed":"fast"}}}`)
	ev, _, ok := ParseTranscriptLine(line, tbl, "")
	if !ok || !ev.ModelPriced {
		t.Fatalf("fast line should parse and price: ok=%v %+v", ok, ev)
	}
	if !near(ev.Cost.Total, 8) {
		t.Errorf("1M fast-mode input tokens on Opus 5.5 = $%.4f, want $8", ev.Cost.Total)
	}
}

// TestSeedNewestIncludesSubagents: `cost session` must count a session's
// subagent transcripts (<session>/subagents/agent-*.jsonl), which the main
// transcript never repeats.
func TestSeedNewestIncludesSubagents(t *testing.T) {
	tbl := mustTable(t)
	dir := t.TempDir()
	main := filepath.Join(dir, "sess-1.jsonl")
	mainLine := `{"type":"assistant","requestId":"m1","sessionId":"sess-1","timestamp":"2026-10-29T10:00:00Z","message":{"model":"claude-opus-5-5","usage":{"input_tokens":1000000,"output_tokens":0}}}` + "\n"
	if err := os.WriteFile(main, []byte(mainLine), 0o644); err != nil {
		t.Fatal(err)
	}
	subDir := filepath.Join(dir, "sess-1", "subagents")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	subLines := `{"type":"assistant","requestId":"s1","sessionId":"sess-1","isSidechain":true,"timestamp":"2026-10-29T10:00:01Z","message":{"model":"claude-haiku-5-5","usage":{"input_tokens":1000000,"output_tokens":0}}}
{"type":"assistant","requestId":"s1","sessionId":"sess-1","isSidechain":true,"timestamp":"2026-10-29T10:00:01Z","message":{"model":"claude-haiku-5-5","usage":{"input_tokens":1000000,"output_tokens":0}}}
`
	if err := os.WriteFile(filepath.Join(subDir, "agent-a.jsonl"), []byte(subLines), 0o644); err != nil {
		t.Fatal(err)
	}

	w := NewWatcher(tbl, nil, nil, false)
	w.SeedNewest([]string{dir})
	s, ok := w.LatestSummary()
	if !ok || s.SessionID != "sess-1" {
		t.Fatalf("summary ok=%v id=%q", ok, s.SessionID)
	}
	// $4 main (Opus 5.5) + $0.50 subagent (Haiku 5.5 above 100K: 5x card),
	// the duplicated subagent line counted once.
	if !near(s.Totals.CostTotal, 4.5) {
		t.Errorf("session total = $%.4f, want $4.50 with subagent spend", s.Totals.CostTotal)
	}
	if len(s.ByModel) != 2 {
		t.Errorf("by_model = %+v, want Opus 5.5 and Haiku 5.5", s.ByModel)
	}
}

// TestResolvePrice_CursorThirdParty pins the smaller variants of models in
// Cursor's picker to their own rows. Without exact keys, prefix-trim lands on
// the bigger sibling (gpt-5.4-mini -> gpt-5.4 is 3x, gemini-3.5-flash-lite ->
// gemini-3.5-flash is 5x) or on nothing at all.
func TestResolvePrice_CursorThirdParty(t *testing.T) {
	tbl := mustTable(t)
	cases := []struct {
		model            string
		in, out, cacheRd float64
	}{
		{"gpt-5.4-mini", 0.75e-6, 4.5e-6, 0.075e-6},
		{"gpt-5.4-nano", 0.2e-6, 1.25e-6, 0.02e-6},
		{"gpt-5.1-codex-mini", 0.25e-6, 2e-6, 0.025e-6},
		{"gpt-5-mini", 0.25e-6, 2e-6, 0.025e-6},
		{"gemini-3.5-flash-lite", 0.3e-6, 2.5e-6, 0.03e-6},
		{"gemini-4-argon", 4e-6, 20e-6, 0.2e-6},
		{"glm-5.3-flash", 0.15e-6, 0.5e-6, 0.029e-6},
	}
	for _, tc := range cases {
		key, mp, ok := tbl.resolve(tc.model)
		if !ok || key != tc.model {
			t.Errorf("%s: resolved to %q ok=%v, want its own row", tc.model, key, ok)
			continue
		}
		if !near(mp.Input, tc.in) || !near(mp.Output, tc.out) || !near(mp.CacheRead, tc.cacheRd) {
			t.Errorf("%s: rates %+v", tc.model, mp)
		}
	}
}
