package cmd

import (
	"bytes"
	"strings"
	"testing"

	"github.com/promptconduit/cli/internal/cost"
)

func TestRenderSessionHumanCacheWriteSplit(t *testing.T) {
	s := cost.SessionSummary{Tool: "claude-code", Source: "exact", ByModel: []cost.ModelTotal{
		{Model: "m1", ModelPriced: true, Tokens: cost.Tokens{CacheWrite: 1000}, CacheWrite5mTokens: 300, CacheWrite1hTokens: 700},
		{Model: "m2", ModelPriced: true, Tokens: cost.Tokens{CacheWrite: 50}, CacheWrite5mTokens: 50},
	}}
	var buf bytes.Buffer
	renderSessionHuman(&buf, s)
	out := buf.String()
	if !strings.Contains(out, "5m 300 · 1h 700") {
		t.Fatalf("missing split line:\n%s", out)
	}
	if strings.Count(out, "cache-write split") != 1 {
		t.Fatalf("split should show only for the model with 1h writes:\n%s", out)
	}
}
