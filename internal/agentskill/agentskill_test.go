package agentskill

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestContentHasFrontMatterAndMemoryGuidance(t *testing.T) {
	s := string(Content)
	if !strings.HasPrefix(s, "---\nname: "+Name+"\n") {
		t.Fatalf("SKILL.md must start with front matter naming %q", Name)
	}
	for _, want := range []string{"description:", "memory_search", "memory_write", "session_cost"} {
		if !strings.Contains(s, want) {
			t.Errorf("SKILL.md lacks %q", want)
		}
	}
}

func TestInstallWritesSameSourceForEachTool(t *testing.T) {
	home := t.TempDir()
	for _, tool := range Tools() {
		path, changed, err := Install(home, tool)
		if err != nil || !changed {
			t.Fatalf("%s: changed=%v err=%v", tool, changed, err)
		}
		data, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(data, Content) {
			t.Fatalf("%s: file differs from the embedded source", tool)
		}
		if _, changed, _ := Install(home, tool); changed {
			t.Fatalf("%s: second install should be a no-op", tool)
		}
	}
	if got, want := Path(home, "cursor"), filepath.Join(home, ".cursor", "skills", "promptconduit", "SKILL.md"); got != want {
		t.Fatalf("cursor path %s, want %s", got, want)
	}
	if got, want := Path(home, "claude-code"), filepath.Join(home, ".claude", "skills", "promptconduit", "SKILL.md"); got != want {
		t.Fatalf("claude-code path %s, want %s", got, want)
	}
}

func TestInstallRefreshesStaleFile(t *testing.T) {
	home := t.TempDir()
	p := Path(home, "cursor")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, changed, err := Install(home, "cursor"); err != nil || !changed {
		t.Fatalf("stale file should be rewritten: changed=%v err=%v", changed, err)
	}
	if !UpToDate(home, "cursor") {
		t.Fatal("not up to date after install")
	}
}

func TestRemoveAndUnknownTool(t *testing.T) {
	home := t.TempDir()
	if p, changed, err := Install(home, "codex"); p != "" || changed || err != nil {
		t.Fatalf("codex reads no skills: %q %v %v", p, changed, err)
	}
	if _, _, err := Install(home, "cursor"); err != nil {
		t.Fatal(err)
	}
	if removed, err := Remove(home, "cursor"); !removed || err != nil {
		t.Fatalf("remove: %v %v", removed, err)
	}
	if _, err := os.Stat(filepath.Dir(Path(home, "cursor"))); !os.IsNotExist(err) {
		t.Fatal("empty skill folder should be removed")
	}
	if removed, _ := Remove(home, "cursor"); removed {
		t.Fatal("second remove should report nothing removed")
	}
}
