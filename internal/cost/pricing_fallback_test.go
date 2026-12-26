package cost

import "testing"

// TestFallbackKey: a model that only prices because its version was trimmed off
// must say so; exact ids, aliases and plain variants must not.
func TestFallbackKey(t *testing.T) {
	tbl := mustTable(t)
	for model, want := range map[string]string{
		"claude-opus-5-99":         "claude-opus-5",
		"claude-sonnet-5-99-fast":  "claude-sonnet-5",
		"claude-sonnet-5-fast":     "claude-sonnet-5", // fast modes bill at a premium
		"claude-opus-5-6":          "",
		"claude-opus-5.6":          "",
		"claude-opus-5-6-20261221": "",
		"claude-sonnet-5-thinking": "",
		"claude-opus-5-6-xhigh":    "",
		"grok-4.6":                 "",
		"grok-4.6-high":            "",
		"grok-4.6-high-fast":       "",
		"some-other-llm-9":         "", // unpriced, not borrowed
		"":                         "",
	} {
		if got := tbl.FallbackKey(model); got != want {
			t.Errorf("FallbackKey(%q) = %q, want %q", model, got, want)
		}
	}
}

// TestSessionLine_Opus56 prices a claude-opus-5-6 transcript line at the Opus
// 5.6 card ($4 in, $20 out, $0.20 cache read, $8 1h cache write per MTok).
func TestSessionLine_Opus56(t *testing.T) {
	tbl := mustTable(t)
	parse := func(model string) CostEvent {
		t.Helper()
		ev, _, ok := parseClaudeCodeLine([]byte(`{"type":"assistant","requestId":"r","sessionId":"s","message":{"model":"`+model+`","usage":{"input_tokens":1000000,"output_tokens":1000000,"cache_read_input_tokens":1000000,"cache_creation_input_tokens":1000000,"cache_creation":{"ephemeral_1h_input_tokens":1000000}}}}`), tbl, "s")
		if !ok {
			t.Fatalf("%s: line not parsed", model)
		}
		return ev
	}
	ev := parse("claude-opus-5-6")
	if !ev.ModelPriced || ev.PricedAs != "" || !near(ev.Cost.Total, 32.20) {
		t.Errorf("opus 5.6: priced=%v priced_as=%q total=%v, want 32.20", ev.ModelPriced, ev.PricedAs, ev.Cost.Total)
	}
	if ev := parse("claude-opus-5-99"); !ev.ModelPriced || ev.PricedAs != "claude-opus-5" {
		t.Errorf("unknown opus: priced=%v priced_as=%q, want claude-opus-5", ev.ModelPriced, ev.PricedAs)
	}
}

func TestResolvePrice_DatedFirstClaude4(t *testing.T) {
	tbl := mustTable(t)
	for model, row := range map[string]string{
		"claude-sonnet-4-20250514": "claude-sonnet-4-0",
		"claude-opus-4-20250514":   "claude-opus-4-0",
	} {
		key, got, ok := tbl.resolve(model)
		if !ok || key != row || got.Input != tbl.models[row].Input {
			t.Errorf("%s = %q %+v %v, want the %s row", model, key, got, ok, row)
		}
		if fb := tbl.FallbackKey(model); fb != "" {
			t.Errorf("%s reported as priced like %s", model, fb)
		}
	}
}
