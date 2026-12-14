package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestWriteBillingSources(t *testing.T) {
	data := decode(t, `{
		"period": "30d",
		"enabled": true,
		"sources": [{"vendor": "anthropic", "keyHint": "Ab12", "status": "active", "lastImportAt": "2026-12-14T14:00:05Z"}],
		"billed": [{"vendor": "anthropic", "billedUsd": 110, "estimatedUsd": 100, "variancePct": 10}]
	}`)
	var buf bytes.Buffer
	if err := writeBillingSources(&buf, testOrgs[0], data); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"key …Ab12", "imported 2026-12-14 14:00 UTC", "Billed (anthropic)  $110.00 · estimated $100.00 · variance +10.0%"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("missing %q in:\n%s", want, buf.String())
		}
	}
}

func TestWriteBillingSourcesEmptyAndFailing(t *testing.T) {
	var buf bytes.Buffer
	_ = writeBillingSources(&buf, testOrgs[0], decode(t, `{"enabled": true, "sources": [], "billed": []}`))
	if !strings.Contains(buf.String(), "team billing-sources anthropic -") {
		t.Errorf("no connect hint:\n%s", buf.String())
	}
	buf.Reset()
	_ = writeBillingSources(&buf, testOrgs[0], decode(t, `{"enabled": false, "sources": []}`))
	if !strings.Contains(buf.String(), "Not available") {
		t.Errorf("disabled:\n%s", buf.String())
	}
	buf.Reset()
	_ = writeBillingSources(&buf, testOrgs[0], decode(t, `{"enabled": true, "period": "7d",
		"sources": [{"vendor": "anthropic", "keyHint": "zz99", "status": "error", "lastError": "invalid x-api-key"}],
		"billed": [{"vendor": "anthropic", "billedUsd": 0, "estimatedUsd": 0, "variancePct": null}]}`))
	for _, want := range []string{"last import failed: invalid x-api-key", "variance n/a"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("missing %q in:\n%s", want, buf.String())
		}
	}
}

func TestTeamSpendShowsBilled(t *testing.T) {
	data := decode(t, `{"period": "30d", "totals": {"usd": 100},
		"billed": [{"vendor": "anthropic", "billedUsd": 90, "estimatedUsd": 100, "variancePct": -10}]}`)
	var buf bytes.Buffer
	if err := writeTeamSpend(&buf, testOrgs[0], data, "", 5); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "variance -10.0%") {
		t.Errorf("no billed line:\n%s", buf.String())
	}
}

func TestSecretArg(t *testing.T) {
	if got, _ := secretArg(" sk-ant-admin-x ", nil, "key"); got != "sk-ant-admin-x" {
		t.Errorf("arg: %q", got)
	}
	if got, _ := secretArg("-", strings.NewReader("sk-ant-admin-y\n"), "key"); got != "sk-ant-admin-y" {
		t.Errorf("stdin: %q", got)
	}
	if _, err := secretArg("-", strings.NewReader("  "), "key"); err == nil {
		t.Error("empty stdin should fail")
	}
}

func TestDisconnectBillingSourceNeedsConfirm(t *testing.T) {
	_, err := toolTeamDisconnectBillingSource(context.Background(), json.RawMessage(`{"vendor":"anthropic"}`))
	if err == nil || !strings.Contains(err.Error(), "confirm") {
		t.Errorf("want confirm error, got %v", err)
	}
	_, err = toolTeamDisconnectBillingSource(context.Background(), json.RawMessage(`{"vendor":"cursor","confirm":true}`))
	if err == nil || !strings.Contains(err.Error(), "vendor") {
		t.Errorf("want vendor error, got %v", err)
	}
}
