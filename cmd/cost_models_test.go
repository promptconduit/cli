package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
)

func modelsLine(id, ts, tool, model string, in, out int64, usd float64) string {
	return fmt.Sprintf(`{"tool":%q,"captured_at":%q,"enrichments":{"cost":{"requests":[{"request_id":%q,"ts":%q,"model":%q,"model_priced":true,"usd":{"total":%v},"tokens":{"input":%d,"output":%d,"cache_read":0,"cache_write":0}}]}}}`+"\n",
		tool, ts, id, ts, model, usd, in, out)
}

func modelsFixture(t *testing.T) (string, time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	var b strings.Builder
	// Prior window (7 days before 2026-12-15): only sonnet.
	b.WriteString(modelsLine("p1", "2026-12-10T10:00:00Z", "claude-code", "sonnet", 10, 10, 0.1))
	// Today: 18 sonnet (top), 1 opus (5.0% of 20 is exactly the threshold), 1 haiku (new + 5%).
	for i := 0; i < 18; i++ {
		b.WriteString(modelsLine(fmt.Sprintf("s%d", i), "2026-12-20T10:00:00Z", "claude-code", "sonnet", 100, 50, 0.01))
	}
	b.WriteString(modelsLine("o1", "2026-12-20T11:00:00Z", "claude-code", "opus", 100, 50, 0.5))
	b.WriteString(modelsLine("h1", "2026-12-20T12:00:00Z", "cursor", "haiku", 100, 50, 0.001))
	// Duplicate request id and malformed line are ignored.
	b.WriteString(modelsLine("h1", "2026-12-20T12:00:00Z", "cursor", "haiku", 100, 50, 0.001))
	b.WriteString("not json \"cost\":\n")
	return b.String(), now
}

func TestComputeModelMixSharesAndFlags(t *testing.T) {
	data, now := modelsFixture(t)
	rows, err := computeModelMix(strings.NewReader(data), now, 7, time.UTC, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("want 3 rows, got %d: %+v", len(rows), rows)
	}
	sum := 0.0
	by := map[string]costModelRow{}
	for _, r := range rows {
		sum += r.RequestShare
		by[r.Model] = r
	}
	if math.Abs(sum-1) > 0.001 {
		t.Errorf("shares sum to %v, want ~1", sum)
	}
	if s := by["sonnet"]; s.Requests != 18 || s.Tokens != 18*150 || s.Surprise || s.NewModel {
		t.Errorf("sonnet row wrong: %+v", s)
	}
	if o := by["opus"]; !o.Surprise || !o.NewModel || o.USD != 0.5 {
		t.Errorf("opus row wrong: %+v", o)
	}
	if h := by["haiku"]; !h.NewModel || !h.Surprise || h.Requests != 1 {
		t.Errorf("haiku row wrong (dup must count once): %+v", h)
	}
}

func TestComputeModelMixToolFilterAndNoPrior(t *testing.T) {
	data, now := modelsFixture(t)
	rows, _ := computeModelMix(strings.NewReader(data), now, 7, time.UTC, "cursor")
	if len(rows) != 1 || rows[0].Model != "haiku" || rows[0].RequestShare != 1 || rows[0].Surprise {
		t.Fatalf("tool filter wrong: %+v", rows)
	}
	// With no prior-window data nothing is new.
	only := modelsLine("a", "2026-12-20T10:00:00Z", "claude-code", "sonnet", 1, 1, 0.1)
	rows, _ = computeModelMix(strings.NewReader(only), now, 7, time.UTC, "")
	if len(rows) != 1 || rows[0].NewModel {
		t.Fatalf("first run must not flag new: %+v", rows)
	}
}

func TestComputeModelMixBelowThresholdNotSurprise(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	var b strings.Builder
	for i := 0; i < 30; i++ {
		b.WriteString(modelsLine(fmt.Sprintf("s%d", i), "2026-12-20T10:00:00Z", "claude-code", "sonnet", 1, 1, 0.01))
	}
	b.WriteString(modelsLine("o", "2026-12-20T10:00:00Z", "claude-code", "opus", 1, 1, 0.01))
	rows, _ := computeModelMix(strings.NewReader(b.String()), now, 7, time.UTC, "")
	for _, r := range rows {
		if r.Surprise {
			t.Errorf("3%% model flagged: %+v", r)
		}
	}
}

func TestComputeModelMixInvalidDays(t *testing.T) {
	if _, err := computeModelMix(strings.NewReader(""), time.Now(), 0, time.UTC, ""); err == nil {
		t.Fatal("want error for days=0")
	}
}

func TestRenderModelsHumanAndEmpty(t *testing.T) {
	var buf bytes.Buffer
	renderModelsHuman(&buf, []costModelRow{}, 7)
	if !strings.Contains(buf.String(), "No priced AI requests in the last 7 day(s)") {
		t.Errorf("empty message missing: %q", buf.String())
	}
	buf.Reset()
	renderModelsHuman(&buf, []costModelRow{{Day: "2026-12-20", Model: "opus", Requests: 1, RequestShare: 0.1, NewModel: true, Surprise: true}}, 7)
	if !strings.Contains(buf.String(), "NEW  SURPRISE") {
		t.Errorf("marks missing: %q", buf.String())
	}
	data, _ := json.Marshal([]costModelRow{{Day: "d"}})
	if !strings.Contains(string(data), `"new_model":false`) || !strings.Contains(string(data), `"request_share"`) {
		t.Errorf("json fields missing: %s", data)
	}
}
