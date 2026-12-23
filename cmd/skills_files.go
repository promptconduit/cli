package cmd

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/promptconduit/cli/internal/client"
	"github.com/promptconduit/cli/internal/cost"
	skillspkg "github.com/promptconduit/cli/internal/skills"
)

// What we put on disk for a skill, and how it is taken away again.
//
// The one real file is <root>/.claude/skills/<name>/SKILL.md. Pi doesn't read
// that folder but does read <root>/.agents/skills, so with Pi installed we
// add a symlink there. A link rather than a copy: an edit shows up in both
// tools, nothing can go stale, and Pi recognises one file reached by two
// paths, so it raises no name collision even when its settings also list the
// .claude folder.

// ensurePiLink makes a skill we installed visible to Pi and records the link.
// It returns a note for the user when Pi can't be given the skill; that never
// fails an install. Without PromptConduit in Pi it does nothing.
func ensurePiLink(manifest *skillspkg.Manifest, id, name, skillFile string) (note string) {
	home, err := os.UserHomeDir()
	if err != nil || !piActive(home) {
		return ""
	}
	link, created, err := linkSkillForPi(home, name, skillFile)
	if err != nil {
		return fmt.Sprintf("%s isn't available in Pi: %v", name, err)
	}
	// A link that was already there and isn't recorded is the user's own.
	if link != nil {
		if owner, _ := manifest.Owner(link.Path); created || owner != "" {
			manifest.AddFile(id, name, *link)
		}
	}
	return ""
}

// linkSkillForPi creates the link, or returns the one already there. The link
// is nil when Pi sees the skill without a link of its own (the user
// linked the whole folder).
func linkSkillForPi(home, name, skillFile string) (file *skillspkg.File, created bool, err error) {
	realFile, err := filepath.EvalSymlinks(skillFile)
	if err != nil {
		return nil, false, err
	}
	skillDir := filepath.Dir(skillFile)
	root := filepath.Dir(filepath.Dir(filepath.Dir(skillDir))) // <root>/.claude/skills/<name>
	base := filepath.Join(root, ".agents", "skills")
	link := filepath.Join(base, name)

	// Pi keeps the first skill of a name and warns about the rest, so a
	// different skill Pi already loads is left as the only one.
	for _, dir := range []string{
		base, filepath.Join(root, ".pi", "skills"),
		filepath.Join(home, ".agents", "skills"), filepath.Join(cost.PiAgentDir(home), "skills"),
	} {
		other := skillspkg.SkillFile(dir, name)
		real, err := filepath.EvalSymlinks(other)
		if err == nil && real != realFile {
			return nil, false, fmt.Errorf("it already loads another skill with this name (%s)", other)
		}
	}
	if info, err := os.Lstat(link); err == nil {
		if info.Mode()&os.ModeSymlink == 0 {
			if fileExists(skillspkg.SkillFile(base, name)) {
				return nil, false, nil // the same file, through a linked parent folder
			}
			return nil, false, fmt.Errorf("%s is in the way", link)
		}
		to, err := os.Readlink(link)
		if err != nil {
			return nil, false, err
		}
		if !fileExists(skillspkg.SkillFile(base, name)) {
			return nil, false, fmt.Errorf("%s is a broken link to %s", link, to)
		}
		return &skillspkg.File{Path: link, LinkTo: to}, false, nil
	}

	if err := os.MkdirAll(base, 0o755); err != nil {
		return nil, false, err
	}
	// Relative, so a project's link still works in another checkout. Resolved
	// first, because either folder may itself be a link.
	realBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		return nil, false, err
	}
	realDir := filepath.Dir(realFile)
	to, err := filepath.Rel(realBase, realDir)
	if err != nil {
		to = realDir
	}
	if err := os.Symlink(to, link); err != nil {
		return nil, false, fmt.Errorf("%w (add %s to \"skills\" in Pi's settings.json instead)", err, filepath.Dir(skillDir))
	}
	return &skillspkg.File{Path: link, LinkTo: to}, true, nil
}

// removeSkillFiles deletes what we wrote for one manifest entry, under root
// only when it is set. A SKILL.md edited since is kept, with its link, and
// stays tracked, unless force is set. The caller saves the manifest.
func removeSkillFiles(manifest *skillspkg.Manifest, entry skillspkg.Entry, root string, force bool) (removed, kept []string, err error) {
	var left, links []skillspkg.File
	for _, f := range entry.Files {
		switch {
		case root != "" && !strings.HasPrefix(f.Path, root+string(filepath.Separator)):
			left = append(left, f)
		case f.LinkTo != "":
			links = append(links, f)
		default:
			sha, herr := skillspkg.HashFile(f.Path)
			if herr == nil && sha != f.SHA256 && !force {
				left, kept = append(left, f), append(kept, f.Path)
				continue
			}
			if rerr := os.Remove(f.Path); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
				left, err = append(left, f), errors.Join(err, rerr)
				continue
			}
			removed = append(removed, f.Path)
			_ = removeEmptyDir(filepath.Dir(f.Path))
		}
	}
	for _, f := range links {
		if fileExists(filepath.Join(f.Path, "SKILL.md")) {
			left = append(left, f) // still in use: its SKILL.md was kept
			continue
		}
		gone, rerr := removePiLink(f)
		if rerr != nil {
			left, err = append(left, f), errors.Join(err, rerr)
		} else if gone {
			removed = append(removed, f.Path)
		}
	}
	manifest.SetFiles(entry.ID, entry.Name, left)
	return removed, kept, err
}

// removePiLink deletes a link we made. Anything else now at that path is the
// user's and stays.
func removePiLink(f skillspkg.File) (bool, error) {
	if to, err := os.Readlink(f.Path); err != nil || to != f.LinkTo {
		return false, nil
	}
	if err := os.Remove(f.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	return true, nil
}

// removeInstalledSkill deletes the installed files of a skill that was just
// retired or deleted on the platform.
func removeInstalledSkill(id string) (removed, kept []string, err error) {
	manifest, err := skillspkg.Load(client.ConfigDir())
	if err != nil {
		return nil, nil, err
	}
	for _, e := range manifest.Entries(func(e skillspkg.Entry) bool { return e.ID == id }) {
		r, k, rerr := removeSkillFiles(manifest, e, "", false)
		removed, kept, err = append(removed, r...), append(kept, k...), errors.Join(err, rerr)
	}
	if len(removed) > 0 {
		err = errors.Join(err, skillspkg.Save(client.ConfigDir(), manifest))
	}
	return removed, kept, err
}

// reportRemovedSkill runs removeInstalledSkill and prints the outcome.
func reportRemovedSkill(out io.Writer, id string) {
	removed, kept, err := removeInstalledSkill(id)
	for _, p := range removed {
		_, _ = fmt.Fprintf(out, "  Removed %s\n", p)
	}
	for _, p := range kept {
		_, _ = fmt.Fprintf(out, "  Kept %s: you edited it. Remove it with 'promptconduit skills uninstall <name> --force'.\n", p)
	}
	if err != nil {
		_, _ = fmt.Fprintf(out, "  Couldn't remove every installed file: %v\n", err)
	}
}

// addRemovedSkill is reportRemovedSkill for an MCP result.
func addRemovedSkill(out map[string]interface{}, id string) {
	removed, kept, err := removeInstalledSkill(id)
	if len(removed) > 0 {
		out["removed_files"] = removed
	}
	if len(kept) > 0 {
		out["kept_files"] = kept
		out["next"] = "kept_files were edited since install, so they were left in place. Tell the user; promptconduit skills uninstall <name> --force removes them."
	}
	if err != nil {
		out["cleanup_error"] = err.Error()
	}
}

// linkInstalledSkillsForPi runs when Pi is set up, for skills installed
// before it was. It returns how many Pi can now see through a link.
func linkInstalledSkillsForPi() (linked int, notes []string, err error) {
	manifest, err := skillspkg.Load(client.ConfigDir())
	if err != nil {
		return 0, nil, err
	}
	for _, e := range manifest.Entries(nil) {
		for _, f := range e.Files {
			if f.LinkTo != "" || filepath.Base(f.Path) != "SKILL.md" || !fileExists(f.Path) {
				continue
			}
			if note := ensurePiLink(manifest, e.ID, e.Name, f.Path); note != "" {
				notes = append(notes, note)
			} else {
				linked++
			}
		}
	}
	if linked == 0 {
		return 0, notes, nil
	}
	return linked, notes, skillspkg.Save(client.ConfigDir(), manifest)
}

// unlinkSkillsFromPi removes every link we made; the skills stay.
func unlinkSkillsFromPi() error {
	manifest, err := skillspkg.Load(client.ConfigDir())
	if err != nil {
		return err
	}
	changed := false
	for _, e := range manifest.Entries(nil) {
		var left []skillspkg.File
		for _, f := range e.Files {
			if f.LinkTo != "" {
				if _, rerr := removePiLink(f); rerr == nil {
					changed = true
					continue
				} else {
					err = errors.Join(err, rerr)
				}
			}
			left = append(left, f)
		}
		manifest.SetFiles(e.ID, e.Name, left)
	}
	if !changed {
		return err
	}
	return errors.Join(err, skillspkg.Save(client.ConfigDir(), manifest))
}
