package cmd

import (
	"bytes"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

func near(p *float64, want float64) bool { return p != nil && math.Abs(*p-want) < 1e-6 }

func TestCostHistoryRates(t *testing.T) {
	now := time.Date(2026, 10, 8, 15, 0, 0, 0, time.UTC)
	log := strings.Join([]string{
		// Oct 8: two priced requests, 1165 tokens, $2.00; 1000 of 1110 input tokens are cache reads.
		costLine("2026-10-08T10:00:00Z",
			costReq("r1", "2026-10-08T09:59:00Z", true, 1.25, 100, 50, 1000),
			costReq("r2", "2026-10-08T10:00:00Z", true, 0.75, 10, 5, 0)),
		// Oct 7: only an unpriced model: no USD rate, but cache hit still counts.
		costLine("2026-10-07T12:00:00Z", costReq("u1", "2026-10-07T12:00:00Z", false, 0, 100, 10, 300)),
		// Oct 6: priced request with zero tokens: both rates are null.
		costLine("2026-10-06T12:00:00Z", costReq("z1", "2026-10-06T12:00:00Z", true, 0, 0, 0, 0)),
		// Oct 5: priced plus unpriced: unpriced tokens stay out of the USD rate.
		costLine("2026-10-05T12:00:00Z",
			costReq("m1", "2026-10-05T12:00:00Z", true, 1, 500000, 500000, 0),
			costReq("m2", "2026-10-05T12:01:00Z", false, 0, 9000000, 0, 0)),
	}, "\n")
	rows, err := aggregateCostHistory(strings.NewReader(log), now, 7, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]costDay{}
	for _, r := range rows {
		by[r.Day] = r
	}

	if d := by["2026-10-08"]; !near(d.UsdPerMillionTokens, 2.0/1165*1e6) || !near(d.CacheHitRate, 1000.0/1110) {
		t.Errorf("oct 8 rates = %v / %v", d.UsdPerMillionTokens, d.CacheHitRate)
	}
	if d := by["2026-10-07"]; d.UsdPerMillionTokens != nil || !near(d.CacheHitRate, 300.0/400) {
		t.Errorf("oct 7 (unpriced only) = %v / %v", d.UsdPerMillionTokens, d.CacheHitRate)
	}
	if d := by["2026-10-06"]; d.UsdPerMillionTokens != nil || d.CacheHitRate != nil {
		t.Errorf("oct 6 (zero tokens) should be nil/nil, got %v / %v", d.UsdPerMillionTokens, d.CacheHitRate)
	}
	if d := by["2026-10-05"]; !near(d.UsdPerMillionTokens, 1.0) {
		t.Errorf("oct 5 should exclude the unpriced model, got %v", d.UsdPerMillionTokens)
	}
}

func TestCostHistoryRatesJSONAndText(t *testing.T) {
	now := time.Date(2026, 10, 8, 15, 0, 0, 0, time.UTC)
	log := costLine("2026-10-06T12:00:00Z", costReq("z1", "2026-10-06T12:00:00Z", true, 0, 0, 0, 0))
	rows, err := aggregateCostHistoryBy(strings.NewReader(log), now, 7, time.UTC, dayToolBucket)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(rows)
	if !bytes.Contains(data, []byte(`"usd_per_million_tokens":null`)) || !bytes.Contains(data, []byte(`"cache_hit_rate":null`)) {
		t.Errorf("json should carry null rates: %s", data)
	}
	if fmtUSDPerMillion(nil) != "-" || fmtCacheHit(nil) != "-" {
		t.Error("nil rates should print '-'")
	}
	v := 0.9009
	if fmtCacheHit(&v) != "90.1%" {
		t.Errorf("cache hit format = %s", fmtCacheHit(&v))
	}
}
