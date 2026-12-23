package cmd

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/promptconduit/cli/internal/client"
	"github.com/promptconduit/cli/internal/git"
	skillspkg "github.com/promptconduit/cli/internal/skills"
)

// Team skill bundles: one bundle per repo, built by the platform from every
// teammate's approved skills for that repo. Installing one writes the capped
// index (.claude/skills/INDEX.md) and one .claude/skills/<name>/SKILL.md per
// skill into the repo checkout. Each file is recorded in the manifest under
// the team entry ID, so a later pull can remove team skills that left the
// bundle without touching anything the user wrote or edited.

// teamBundleRow is one file's outcome. Reason explains a skip or removal.
type teamBundleRow struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	Reason string `json:"reason,omitempty"`
	Error  string `json:"error,omitempty"`
}

type teamBundleResult struct {
	Org       teamOrgInfo
	Repo      string
	Root      string
	Installed []teamBundleRow
	Skipped   []teamBundleRow
	Removed   []teamBundleRow
	Failed    []teamBundleRow
}

func (r *teamBundleResult) json() map[string]interface{} {
	rows := func(in []teamBundleRow) []teamBundleRow {
		if in == nil {
			return []teamBundleRow{}
		}
		return in
	}
	return map[string]interface{}{
		"organization": r.Org.jsonRef(),
		"repo":         r.Repo,
		"root":         r.Root,
		"installed":    rows(r.Installed),
		"skipped":      rows(r.Skipped),
		"removed":      rows(r.Removed),
		"failed":       rows(r.Failed),
		// Same count fields as the personal skills_install reply.
		"installed_count": len(r.Installed),
		"skipped_count":   len(r.Skipped),
		"removed_count":   len(r.Removed),
		"failed_count":    len(r.Failed),
	}
}

// teamEntryID marks manifest entries written from a team bundle.
func teamEntryID(orgID, repo string) string { return "team:" + orgID + ":" + repo }

// teamIndexEntryName is the manifest name for a repo's index. It can't
// collide with a skill: skill names never contain ':'.
func teamIndexEntryName(repo string) string { return "team-index:" + repo }

// installTeamBundle pulls org's bundle for repo and writes it into the git
// checkout that contains opts.cwd. repo "" means the checkout's own repo;
// an explicit repo must match it, so one repo's skills never land in another.
// The caller saves the manifest.
func installTeamBundle(c *client.Client, manifest *skillspkg.Manifest, org teamOrgInfo, repo string, opts installOptions) (*teamBundleResult, error) {
	if opts.scope == string(skillspkg.ScopeGlobal) {
		return nil, errors.New("team skills belong to one repo: they install into that repo's checkout, not globally")
	}
	cwd := opts.cwd
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	root := skillspkg.DetectGitRoot(cwd)
	if root == "" {
		return nil, fmt.Errorf("%s is not inside a git repo: run this from a checkout of the repo whose team skills you want", cwd)
	}
	here := git.GetRepoName(root)
	switch {
	case repo == "":
		repo = here
	case here != "" && path.Base(repo) != here:
		return nil, fmt.Errorf("--repo %s doesn't match this checkout (%s): run it from a checkout of %s", repo, here, repo)
	}
	if repo == "" {
		return nil, errors.New("couldn't detect this checkout's repo; pass --repo")
	}

	md, errResp := c.GetTeamSkillsBundle(org.ID, repo)
	if errResp != nil {
		return nil, teamAPIError(fmt.Sprintf("fetch %s's skills for %s", org.Name, repo), errResp)
	}
	files, err := skillspkg.ParseBundle(md)
	if err != nil {
		return nil, fmt.Errorf("read team skill bundle: %w", err)
	}

	res := &teamBundleResult{Org: org, Repo: repo, Root: root}
	id := teamEntryID(org.ID, repo)
	inBundle := map[string]bool{}
	for _, f := range files {
		name := f.Name
		if name == "" {
			name = teamIndexEntryName(repo)
		}
		inBundle[name] = true
		target := filepath.Join(root, filepath.FromSlash(f.Path))
		row := teamBundleRow{Name: name, Path: target}
		err := writeBundleFile(manifest, id, name, target, f.Content, opts)
		if f.Name != "" && (err == nil || errors.Is(err, errAlreadyCurrent)) {
			opts.say(ensurePiLink(manifest, id, name, target))
		}
		switch {
		case err == nil:
			res.Installed = append(res.Installed, row)
		case errors.Is(err, errAlreadyCurrent):
			row.Reason = "already up to date"
			res.Skipped = append(res.Skipped, row)
		case errors.Is(err, errAbortLocalChanges):
			row.Reason = "edited locally; use --force to overwrite"
			res.Skipped = append(res.Skipped, row)
		default:
			row.Error = err.Error()
			res.Failed = append(res.Failed, row)
		}
	}

	// Team skills that left the bundle (retired, or rejected by their
	// author) would otherwise keep loading from their folders. Remove the
	// ones we wrote and nobody has edited since.
	var stale []string
	for _, e := range manifest.Skills {
		if e.ID == id && !inBundle[e.Name] && hasFileUnder(e, root) {
			stale = append(stale, e.Name)
		}
	}
	for _, name := range stale {
		row, err := removeTeamSkill(manifest, id, name, root)
		switch {
		case err == nil:
			row.Reason = "no longer in the team bundle"
			res.Removed = append(res.Removed, row)
		case errors.Is(err, errAbortLocalChanges):
			row.Reason = "no longer in the team bundle, but edited locally: left in place"
			res.Skipped = append(res.Skipped, row)
		default:
			row.Error = err.Error()
			res.Failed = append(res.Failed, row)
		}
	}
	return res, nil
}

// writeBundleFile writes one bundle file and records it under the team
// entry. A file on disk that neither matches the bundle nor what the
// manifest last recorded for that path was edited (or hand-made): it is kept
// unless forced or the caller confirms.
func writeBundleFile(manifest *skillspkg.Manifest, id, name, target, content string, opts installOptions) error {
	sha := skillspkg.HashContent([]byte(content))
	record := func() {
		manifest.Add(skillspkg.Entry{
			ID:             id,
			Name:           name,
			Scope:          skillspkg.ScopeProject,
			InstalledAt:    time.Now().UTC(),
			PlatformSHA256: sha,
			Files:          []skillspkg.File{{Path: target, SHA256: sha}},
		})
	}
	if fileExists(target) {
		diskSHA, _ := skillspkg.HashFile(target)
		if diskSHA == sha {
			record()
			return errAlreadyCurrent
		}
		if !opts.force && diskSHA != "" && diskSHA != manifest.RecordedSHA(target) {
			if opts.askOverwrite == nil || !opts.askOverwrite(name) {
				return errAbortLocalChanges
			}
		}
	}
	if err := writeAtomic(target, []byte(content)); err != nil {
		return fmt.Errorf("write %s: %w", target, err)
	}
	record()
	if opts.out != nil {
		_, _ = fmt.Fprintf(opts.out, "  [OK]   %s → %s\n", name, target)
	}
	return nil
}

func hasFileUnder(e skillspkg.Entry, root string) bool {
	for _, f := range e.Files {
		if strings.HasPrefix(f.Path, root+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// removeTeamSkill deletes a team skill's files in this checkout, unless its
// SKILL.md was edited since it was written.
func removeTeamSkill(manifest *skillspkg.Manifest, id, name, root string) (teamBundleRow, error) {
	row := teamBundleRow{Name: name}
	for _, e := range manifest.Entries(func(e skillspkg.Entry) bool { return e.ID == id && e.Name == name }) {
		removed, kept, err := removeSkillFiles(manifest, e, root, false)
		if paths := append(kept, removed...); len(paths) > 0 {
			row.Path = paths[0]
		}
		if err != nil {
			return row, err
		}
		if len(kept) > 0 {
			return row, errAbortLocalChanges
		}
	}
	return row, nil
}

// runTeamSkillsPull is `skills install --org` and `skills sync --org`.
func runTeamSkillsPull(orgFlag, repo string, opts installOptions, asJSON bool) error {
	c, err := newTeamClient()
	if err != nil {
		return err
	}
	org, err := resolveTeamOrgFor(c, orgFlag)
	if err != nil {
		return err
	}
	manifest, err := skillspkg.Load(client.ConfigDir())
	if err != nil {
		return fmt.Errorf("load manifest: %w", err)
	}
	if asJSON {
		opts.out = nil
		opts.askOverwrite = nil
	}
	res, err := installTeamBundle(c, manifest, org, repo, opts)
	if err != nil {
		return err
	}
	if err := skillspkg.Save(client.ConfigDir(), manifest); err != nil {
		return fmt.Errorf("save manifest: %w", err)
	}

	if asJSON {
		if err := outputJSON(res.json()); err != nil {
			return err
		}
	} else {
		for _, r := range res.Skipped {
			fmt.Printf("  [SKIP] %s — %s\n", r.Name, r.Reason)
		}
		for _, r := range res.Removed {
			fmt.Printf("  [DEL]  %s — %s\n", r.Name, r.Reason)
		}
		for _, r := range res.Failed {
			fmt.Printf("  [FAIL] %s: %s\n", r.Name, r.Error)
		}
		fmt.Printf("\n%s skills for %s: %d installed, %d skipped, %d removed, %d failed\n",
			org.Name, res.Repo, len(res.Installed), len(res.Skipped), len(res.Removed), len(res.Failed))
		if len(res.Installed) > 0 || len(res.Removed) > 0 {
			fmt.Printf("Index: %s. Restart Claude Code (or wait for live reload) to pick them up.\n",
				filepath.Join(res.Root, filepath.FromSlash(skillspkg.IndexPath)))
		}
	}
	if len(res.Failed) > 0 {
		return fmt.Errorf("%d team skill file(s) failed", len(res.Failed))
	}
	return nil
}

// absCwd is cwd made absolute, defaulting to the process's directory.
func absCwd(cwd string) string {
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	if abs, err := filepath.Abs(cwd); err == nil {
		return abs
	}
	return cwd
}

// toolTeamSkillsInstall is skills_install with org: it never prompts, so a
// locally edited file is reported as skipped unless force is set.
func toolTeamSkillsInstall(org, repo string, opts installOptions) (interface{}, error) {
	return teamCall(org, func(c *client.Client, o teamOrgInfo) (interface{}, error) {
		manifest, err := skillspkg.Load(client.ConfigDir())
		if err != nil {
			return nil, fmt.Errorf("load manifest: %w", err)
		}
		res, err := installTeamBundle(c, manifest, o, repo, opts)
		if err != nil {
			return nil, err
		}
		if err := skillspkg.Save(client.ConfigDir(), manifest); err != nil {
			return nil, fmt.Errorf("save manifest: %w", err)
		}
		out := res.json()
		if len(res.Installed) > 0 || len(res.Removed) > 0 {
			out["next"] = "Tell the user to restart Claude Code (or wait for live reload) so the team skills load."
		}
		return out, nil
	})
}
