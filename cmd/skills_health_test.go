package cmd

import (
	"strings"
	"testing"
)

func outdatedSkill() map[string]interface{} {
	return map[string]interface{}{
		"id": "11111111-1111-1111-1111-111111111111", "name": "ship-it", "is_approved": true,
		"health": map[string]interface{}{
			"status":     "outdated",
			"checked_at": "2026-11-29T14:00:00Z",
			"reasons": []interface{}{
				map[string]interface{}{"flag": "unused", "detail": "Not used in the 30 days since approval."},
				map[string]interface{}{"flag": "command_gone", "detail": "make ship failed in 3 sessions.", "error": "No rule to make target"},
				map[string]interface{}{"flag": "failing"}, // no detail: dropped
			},
		},
	}
}

func TestPrintSkillHealthOutdated(t *testing.T) {
	var printed bool
	out := captureEvidenceStdout(t, func() { printed = printSkillHealth(outdatedSkill(), "  ") })
	if !printed {
		t.Fatal("expected a health note")
	}
	for _, want := range []string{
		"May be outdated: update or retire? (checked 2026-11-29)",
		"• Not used in the 30 days since approval.",
		"• make ship failed in 3 sessions.",
		"error: No rule to make target",
		"promptconduit skills retire ship-it",
		"promptconduit skills keep ship-it",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Count(out, "•") != 2 {
		t.Errorf("reason without detail printed:\n%s", out)
	}
}

func TestPrintSkillHealthQuietWhenOK(t *testing.T) {
	cases := []map[string]interface{}{
		{"name": "a"},
		{"name": "b", "health": nil},
		{"name": "c", "health": map[string]interface{}{"status": "ok", "reasons": []interface{}{}}},
		{"name": "d", "health": map[string]interface{}{"status": "outdated", "reasons": []interface{}{}}},
	}
	for _, s := range cases {
		if out := captureEvidenceStdout(t, func() { printSkillHealth(s, "") }); out != "" {
			t.Errorf("%v printed %q", s["name"], out)
		}
	}
}

func TestFilterOutdated(t *testing.T) {
	data := map[string]interface{}{"skills": []interface{}{
		outdatedSkill(),
		map[string]interface{}{"name": "fine", "health": map[string]interface{}{"status": "ok"}},
		map[string]interface{}{"name": "unchecked"},
	}, "total": float64(3)}
	filterOutdated(data)
	list := data["skills"].([]interface{})
	if len(list) != 1 || list[0].(map[string]interface{})["name"] != "ship-it" || data["total"] != float64(1) {
		t.Errorf("filterOutdated = %v", data)
	}
}

func TestSkillSummaryKeepsHealth(t *testing.T) {
	m := skillSummary(outdatedSkill())
	if _, ok := m["health"]; !ok {
		t.Error("health dropped from skill summary")
	}
}

func TestSkillsListShowsHealth(t *testing.T) {
	data := map[string]interface{}{"skills": []interface{}{outdatedSkill()}, "total": float64(1)}
	out := captureEvidenceStdout(t, func() { _ = outputSkillsList(data) })
	for _, want := range []string{"May be outdated: update or retire?", "1 may be outdated"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}
