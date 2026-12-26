package cmd

import (
	"encoding/json"
	"strings"
	"testing"
)

// A skill whose own content holds a code block survives, with or without a
// fence around the whole reply.
func TestParseLocalSkillResponseKeepsCodeBlocksInSkills(t *testing.T) {
	content := "Run the checks:\n```bash\nmake test\n```\nThen report."
	body, err := json.MarshalIndent(map[string]interface{}{"skills": []map[string]string{{
		"name": "check", "displayName": "Check", "description": "d", "commandContent": content,
	}}}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	reply := string(body)
	for name, text := range map[string]string{
		"bare":             reply,
		"fenced":           "```json\n" + reply + "\n```",
		"fenced in prose":  "Found {one} skill:\n\n```json\n" + reply + "\n```\nDone.",
		"fenced, one line": "```json " + strings.ReplaceAll(reply, "\n", "") + "```",
	} {
		got, err := parseLocalSkillResponse(text)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if len(got) != 1 || got[0].CommandContent != content {
			t.Errorf("%s: got %+v", name, got)
		}
	}
}
