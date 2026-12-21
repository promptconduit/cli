package cmd

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/promptconduit/cli/internal/cost"
)

func TestCostHistoryReportsBorrowedRates(t *testing.T) {
	log := `{"tool":"claude-code","captured_at":"2026-12-21T10:00:00Z","enrichments":{"cost":{"requests":[` +
		`{"request_id":"a","model":"claude-opus-5-99","model_priced":true,"priced_as":"claude-opus-5","tokens":{"input":10},"usd":{"total":1}},` +
		`{"request_id":"b","model":"claude-opus-5-6","model_priced":true,"tokens":{"input":10},"usd":{"total":1}}]}}}` + "\n" +
		`{"tool":"claude-code","captured_at":"2026-12-21T10:01:00Z","enrichments":{"subagent":{"agent_id":"x","phase":"stop","requests":3,"model":"claude-sonnet-5-99","tokens":{"input":10},"usd":{"total":1},"model_priced":true,"fallback_requests":3,"fallback_model":"claude-sonnet-5-99","priced_as":"claude-sonnet-5"}}}` + "\n"
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	days, err := aggregateCostHistory(strings.NewReader(log), now, 1, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	n, models := mergeFallbacks(days)
	if n != 4 {
		t.Errorf("fallback requests = %d, want 4", n)
	}
	want := "claude-opus-5-99 at claude-opus-5 rates, claude-sonnet-5-99 at claude-sonnet-5 rates"
	if got := formatFallbacks(models); got != want {
		t.Errorf("fallbacks = %q, want %q", got, want)
	}
}

func TestSessionCostReportsBorrowedRates(t *testing.T) {
	s := cost.SessionSummary{ByModel: []cost.ModelTotal{
		{Model: "claude-opus-5-99", ModelPriced: true, PricedAs: "claude-opus-5"},
		{Model: "claude-opus-5-6", ModelPriced: true},
	}}
	var buf bytes.Buffer
	renderSessionHuman(&buf, s)
	if !strings.Contains(buf.String(), "Guessed price: claude-opus-5-99 at claude-opus-5 rates.") {
		t.Errorf("missing guessed-price note:\n%s", buf.String())
	}
	out := withUnpriced(map[string]interface{}{}, s)
	if fb, _ := out["fallback_models"].(map[string]string); len(fb) != 1 || out["fallback_note"] == nil {
		t.Errorf("MCP result = %v, want one fallback model and a note", out)
	}
}

// Haiku 5.5 rejects temperature, and its thinking counts toward max_tokens.
func TestAnthropicBodyFitsHaiku55(t *testing.T) {
	body := anthropicBody("sys", "hi")
	if body["model"] != "claude-haiku-5-5" {
		t.Errorf("model = %v", body["model"])
	}
	if _, ok := body["temperature"]; ok {
		t.Error("temperature must not be sent")
	}
}
