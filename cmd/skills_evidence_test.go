package cmd

import (
	"bytes"
	"io"
	"os"
	"strings"
	"testing"
)

func captureEvidenceStdout(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	fn()
	_ = w.Close()
	os.Stdout = old
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	return buf.String()
}

func TestPrintEvidenceFailureAndPrompt(t *testing.T) {
	item := map[string]interface{}{
		"lastVerifiedAt": "2026-11-28T12:00:00.000Z",
		"evidence": []interface{}{
			map[string]interface{}{"kind": "failure_recovery", "at": "2026-11-27T10:00:00Z", "failedCommand": "npm test", "fixCommand": "pnpm test", "error": "workspace: unsupported"},
			map[string]interface{}{"kind": "prompt", "at": "2026-11-26T10:00:00Z", "prompt": "how is CI doing?"},
		},
	}
	var printed bool
	out := captureEvidenceStdout(t, func() { printed = printEvidence(item, "  ") })
	if !printed {
		t.Fatal("expected evidence to be printed")
	}
	for _, want := range []string{"Evidence (verified 2026-11-28)", "failed: npm test (2026-11-27)", "error:  workspace: unsupported", "worked: pnpm test", `"how is CI doing?" (2026-11-26)`} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

func TestPrintEvidenceSkillShapeWithoutExcerpts(t *testing.T) {
	item := map[string]interface{}{"last_verified_at": "2026-11-28T12:00:00Z", "evidence": []interface{}{}}
	var printed bool
	out := captureEvidenceStdout(t, func() { printed = printEvidence(item, "") })
	if printed {
		t.Error("no excerpts should report false")
	}
	if !strings.Contains(out, "Evidence: none kept (verified 2026-11-28)") {
		t.Errorf("unexpected output: %q", out)
	}
	if got := captureEvidenceStdout(t, func() { printEvidence(map[string]interface{}{}, "") }); got != "" {
		t.Errorf("legacy item should print nothing, got %q", got)
	}
}

func TestSkillSummaryKeepsEvidence(t *testing.T) {
	m := skillSummary(map[string]interface{}{"id": "x", "evidence": []interface{}{"e"}, "last_verified_at": "2026-11-28"})
	if _, ok := m["evidence"]; !ok {
		t.Error("evidence dropped from skill summary")
	}
	if m["last_verified_at"] != "2026-11-28" {
		t.Error("last_verified_at dropped from skill summary")
	}
}
