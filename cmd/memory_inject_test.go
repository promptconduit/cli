package cmd

import (
	"encoding/json"
	"testing"
)

func TestRemoteSlug(t *testing.T) {
	cases := map[string]string{
		"https://github.com/Acme/api.git": "Acme/api",
		"git@github.com:acme/api.git":     "acme/api",
		"ssh://git@host:22/acme/api":      "acme/api",
		"https://gitlab.com/g/sub/api":    "sub/api",
		"":                                "",
		"https://github.com":              "",
	}
	for in, want := range cases {
		if got := remoteSlug(in); got != want {
			t.Errorf("remoteSlug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestContinueResponseAddsContextOnlyWhenSet(t *testing.T) {
	b, _ := json.Marshal(continueResponse("", ""))
	if string(b) != `{"continue":true}` {
		t.Fatalf("plain reply changed: %s", b)
	}
	b, _ = json.Marshal(continueResponse("SessionStart", ""))
	if string(b) != `{"continue":true}` {
		t.Fatalf("empty context should not add hookSpecificOutput: %s", b)
	}
	b, _ = json.Marshal(continueResponse("SessionStart", "## Memory"))
	want := `{"continue":true,"hookSpecificOutput":{"additionalContext":"## Memory","hookEventName":"SessionStart"}}`
	if string(b) != want {
		t.Fatalf("got %s\nwant %s", b, want)
	}
}

func TestProjectScopesOutsideGit(t *testing.T) {
	dir := t.TempDir()
	got := projectScopes(dir)
	if len(got) != 1 {
		t.Fatalf("outside git want the folder name only, got %q", got)
	}
}
