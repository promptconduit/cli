package cmd

import (
	"bytes"
	"strings"
	"testing"

	"github.com/promptconduit/cli/internal/cost"
)

const unpricedOnlySpend = `{
	"period": "30d", "totals": {"usd": 0}, "byModel": [],
	"unpriced": {"requests": 1224, "models": [
		{"model": "auto-smart", "requests": 1220}, {"model": "new-model-x", "requests": 4}]}
}`

func TestSpendNamesUnpricedModels(t *testing.T) {
	want := []string{"1,224 requests (auto-smart x1220, new-model-x x4)", "lower bound", "Cursor Router"}
	var team, mine bytes.Buffer
	if err := writeTeamSpend(&team, testOrgs[0], decode(t, unpricedOnlySpend), "", 10); err != nil {
		t.Fatal(err)
	}
	if err := writeMySpend(&mine, decode(t, unpricedOnlySpend)); err != nil {
		t.Fatal(err)
	}
	for name, out := range map[string]string{"team": team.String(), "mine": mine.String()} {
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Errorf("%s: missing %q in:\n%s", name, w, out)
			}
		}
	}
	if strings.Contains(mine.String(), "No synced spend") {
		t.Errorf("unpriced usage reported as no usage:\n%s", mine.String())
	}
}

func TestSpendWithoutUnpricedStaysQuiet(t *testing.T) {
	for _, body := range []string{`{"totals": {"usd": 1}}`, `{"totals": {"usd": 1}, "unpriced": {"requests": 0, "models": []}}`} {
		var buf bytes.Buffer
		_ = writeTeamSpend(&buf, testOrgs[0], decode(t, body), "", 10)
		if strings.Contains(buf.String(), "Unpriced") {
			t.Errorf("unexpected unpriced line:\n%s", buf.String())
		}
	}
}

func TestSessionCostExplainsRouter(t *testing.T) {
	s := cost.SessionSummary{Tool: "cursor"}
	s.ByModel = append(s.ByModel, cost.ModelTotal{Model: cost.CursorRouterModel})
	var buf bytes.Buffer
	renderSessionHuman(&buf, s)
	if !strings.Contains(buf.String(), "Cursor Router") {
		t.Errorf("no router note in:\n%s", buf.String())
	}
	out := withUnpriced(map[string]interface{}{}, s)
	if note, _ := out["unpriced_note"].(string); !strings.Contains(note, "Cursor Router") {
		t.Errorf("unpriced_note = %q", note)
	}
}
