// Package skills manages locally installed PromptConduit skills.
//
// The manifest at ~/.config/promptconduit/skills-installed.json is the
// source of truth for what we wrote to disk: who put the file there
// (PromptConduit vs the user), when, and whether it's been hand-edited
// since (sha256 comparison against the recorded value).
//
// Uninstall refuses to delete files whose on-disk sha doesn't match the
// manifest entry, unless --force is passed.
package skills

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// ManifestVersion is the current on-disk schema version. Bump only on
// backwards-incompatible changes; the array shape is already flexible enough
// to absorb Phase 2 multi-file bundles without a version bump.
const ManifestVersion = 1

// ManifestFileName is the basename of the manifest file inside ConfigDir.
const ManifestFileName = "skills-installed.json"

// Scope identifies where a skill lives on disk. Stored verbatim so future
// formats can extend without ambiguity.
type Scope string

const (
	ScopeGlobal  Scope = "global"
	ScopeProject Scope = "project"
)

// File describes a single file installed as part of a skill.
type File struct {
	// Path is the absolute path to the installed file.
	Path string `json:"path"`
	// SHA256 is the hex-encoded sha256 of the file contents at install time.
	// Empty for a link.
	SHA256 string `json:"sha256"`
	// LinkTo is set when Path is a symlink to an installed skill's folder:
	// the link's text, as written.
	LinkTo string `json:"link_to,omitempty"`
}

// Entry is one installed skill in the manifest.
type Entry struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	Scope          Scope     `json:"scope"`
	InstalledAt    time.Time `json:"installed_at"`
	PlatformSHA256 string    `json:"platform_sha256"`
	Files          []File    `json:"files"`
}

// Manifest is the on-disk record of all PromptConduit-installed skills.
type Manifest struct {
	Version int     `json:"version"`
	Skills  []Entry `json:"skills"`
}

// Path returns the manifest file path inside the given config dir.
func Path(configDir string) string {
	return filepath.Join(configDir, ManifestFileName)
}

// Load reads the manifest from configDir. Returns an empty manifest if the
// file does not exist. A corrupted file returns an error — callers should
// surface that rather than silently dropping recorded skills.
func Load(configDir string) (*Manifest, error) {
	path := Path(configDir)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &Manifest{Version: ManifestVersion}, nil
		}
		return nil, fmt.Errorf("read manifest %s: %w", path, err)
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parse manifest %s: %w", path, err)
	}
	if m.Version == 0 {
		m.Version = ManifestVersion
	}
	return &m, nil
}

// Save writes the manifest atomically. The temp file is created in the same
// directory so os.Rename is a same-filesystem atomic swap.
func Save(configDir string, m *Manifest) error {
	if m == nil {
		return errors.New("nil manifest")
	}
	if m.Version == 0 {
		m.Version = ManifestVersion
	}

	if err := os.MkdirAll(configDir, 0o755); err != nil {
		return fmt.Errorf("ensure config dir: %w", err)
	}

	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal manifest: %w", err)
	}

	tmp, err := os.CreateTemp(configDir, ".skills-installed-*.json.tmp")
	if err != nil {
		return fmt.Errorf("create temp manifest: %w", err)
	}
	tmpName := tmp.Name()
	// Best-effort cleanup if anything below fails before Rename succeeds.
	defer func() { _ = os.Remove(tmpName) }()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp manifest: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp manifest: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp manifest: %w", err)
	}

	if err := os.Rename(tmpName, Path(configDir)); err != nil {
		return fmt.Errorf("rename manifest into place: %w", err)
	}
	return nil
}

// Find returns a pointer to the entry with the given name, or nil if not
// tracked. Callers must not mutate the returned pointer's Files slice
// without calling Add to persist; Find is intended for read-only inspection.
func (m *Manifest) Find(name string) *Entry {
	for i := range m.Skills {
		if m.Skills[i].Name == name {
			return &m.Skills[i]
		}
	}
	return nil
}

// Entries returns a copy of the entries match accepts (all when nil), so the
// manifest can be changed while looping over them.
func (m *Manifest) Entries(match func(Entry) bool) []Entry {
	var out []Entry
	for _, e := range m.Skills {
		if match == nil || match(e) {
			e.Files = append([]File(nil), e.Files...)
			out = append(out, e)
		}
	}
	return out
}

// Owner returns the id of the entry that wrote the file at path and the
// sha256 it recorded, or "" for both if no entry did.
func (m *Manifest) Owner(path string) (id, sha string) {
	for _, e := range m.Skills {
		for _, f := range e.Files {
			if f.Path == path {
				return e.ID, f.SHA256
			}
		}
	}
	return "", ""
}

// RecordedSHA returns the sha256 the manifest recorded for the file at
// path, from any entry, or "" if no entry wrote that file.
func (m *Manifest) RecordedSHA(path string) string {
	_, sha := m.Owner(path)
	return sha
}

// Add records an installed skill, keyed by ID and Name. Files the entry
// already had elsewhere (another checkout, a link) stay tracked while they
// exist, so uninstalling finds every copy. A file belongs to one entry: the
// last to write it.
func (m *Manifest) Add(entry Entry) {
	written := map[string]bool{}
	for _, f := range entry.Files {
		written[f.Path] = true
	}
	var kept []Entry
	replaced := false
	for _, e := range m.Skills {
		var files []File
		for _, f := range e.Files {
			if !written[f.Path] {
				files = append(files, f)
			}
		}
		if e.ID == entry.ID && e.Name == entry.Name {
			for _, f := range files {
				if _, err := os.Lstat(f.Path); err == nil {
					entry.Files = append(entry.Files, f)
				}
			}
			replaced = true
			kept = append(kept, entry)
			continue
		}
		if len(files) == 0 && len(e.Files) > 0 {
			continue
		}
		e.Files = files
		kept = append(kept, e)
	}
	if !replaced {
		kept = append(kept, entry)
	}
	m.Skills = kept
}

// AddFile records one more file for an existing entry, taking it over from
// any other entry.
func (m *Manifest) AddFile(id, name string, file File) {
	for _, e := range m.Entries(func(e Entry) bool { return e.ID == id && e.Name == name }) {
		e.Files = append([]File{file}, e.Files...)
		for i := 1; i < len(e.Files); i++ {
			if e.Files[i].Path == file.Path {
				e.Files = append(e.Files[:i], e.Files[i+1:]...)
				break
			}
		}
		m.Add(e)
	}
}

// SetFiles replaces an entry's files; with none left the entry is dropped.
func (m *Manifest) SetFiles(id, name string, files []File) {
	for i := range m.Skills {
		if m.Skills[i].ID != id || m.Skills[i].Name != name {
			continue
		}
		if len(files) == 0 {
			m.Skills = append(m.Skills[:i], m.Skills[i+1:]...)
		} else {
			m.Skills[i].Files = files
		}
		return
	}
}

// HashContent returns the hex sha256 of data. Used at install time to
// record what we wrote, and at uninstall time to detect hand edits.
func HashContent(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// HashFile returns the hex sha256 of the file at path.
func HashFile(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return HashContent(data), nil
}
