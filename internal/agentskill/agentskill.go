// Package agentskill writes the PromptConduit agent skill (SKILL.md) into the
// user-level skills folder of each agent that reads skills, so Claude Code
// and Cursor get the same instructions from one embedded source.
package agentskill

import (
	"bytes"
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
)

// Content is the skill file every agent gets.
//
//go:embed SKILL.md
var Content []byte

// Name is the skill's folder name under each agent's skills folder.
const Name = "promptconduit"

// dirs maps an install tool name to its user-level skills folder (relative
// to the home folder).
var dirs = map[string]string{
	"claude-code": filepath.Join(".claude", "skills"),
	"cursor":      filepath.Join(".cursor", "skills"),
}

// Tools lists the install names that get the skill.
func Tools() []string { return []string{"claude-code", "cursor"} }

// Path is where the skill lives for tool, or "" if tool reads no skills.
func Path(home, tool string) string {
	d, ok := dirs[tool]
	if !ok {
		return ""
	}
	return filepath.Join(home, d, Name, "SKILL.md")
}

// UpToDate reports whether tool's skill file matches Content.
func UpToDate(home, tool string) bool {
	p := Path(home, tool)
	if p == "" {
		return false
	}
	data, err := os.ReadFile(p)
	return err == nil && bytes.Equal(data, Content)
}

// Install writes the skill for tool. changed is false when the file was
// already current, or when tool reads no skills.
func Install(home, tool string) (path string, changed bool, err error) {
	path = Path(home, tool)
	if path == "" || UpToDate(home, tool) {
		return path, false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return path, false, fmt.Errorf("create %s: %w", filepath.Dir(path), err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, Content, 0o644); err != nil {
		return path, false, err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return path, false, err
	}
	return path, true, nil
}

// Remove deletes tool's skill file and its folder when that is left empty.
func Remove(home, tool string) (removed bool, err error) {
	p := Path(home, tool)
	if p == "" {
		return false, nil
	}
	if err := os.Remove(p); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	_ = os.Remove(filepath.Dir(p)) // only succeeds when empty
	return true, nil
}
