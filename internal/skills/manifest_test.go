package skills

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestSave_IsAtomic_NoTempLeftover(t *testing.T) {
	dir := t.TempDir()
	m := &Manifest{Skills: []Entry{{Name: "x"}}}
	if err := Save(dir, m); err != nil {
		t.Fatalf("Save: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, e := range entries {
		if e.Name() != ManifestFileName {
			t.Errorf("leftover file in config dir: %s", e.Name())
		}
	}
}

func TestSetFiles_DropsEmptyEntry(t *testing.T) {
	m := &Manifest{Skills: []Entry{{ID: "1", Name: "a"}, {ID: "2", Name: "a"}, {ID: "3", Name: "c"}}}
	m.SetFiles("2", "a", nil)
	m.SetFiles("3", "c", []File{{Path: "/x"}})
	m.SetFiles("missing", "a", nil)
	if len(m.Skills) != 2 || m.Skills[0].ID != "1" || len(m.Find("c").Files) != 1 {
		t.Errorf("after SetFiles: %+v", m.Skills)
	}
}

func TestAdd_TracksEveryCopy(t *testing.T) {
	dir := t.TempDir()
	one, two := filepath.Join(dir, "one"), filepath.Join(dir, "two")
	for _, p := range []string{one, two} {
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	m := &Manifest{}
	m.Add(Entry{ID: "a", Name: "x", Files: []File{{Path: one, SHA256: "1"}, {Path: filepath.Join(dir, "gone")}}})
	m.Add(Entry{ID: "a", Name: "x", Files: []File{{Path: two, SHA256: "2"}}})
	if len(m.Skills) != 1 || len(m.Skills[0].Files) != 2 || m.RecordedSHA(one) != "1" {
		t.Fatalf("a second checkout lost the first: %+v", m.Skills)
	}
	// Another skill of the same name takes over one path; the other stays.
	m.Add(Entry{ID: "b", Name: "x", Files: []File{{Path: one, SHA256: "3"}}})
	if owner, sha := m.Owner(one); owner != "b" || sha != "3" {
		t.Errorf("Owner(one) = %s %s", owner, sha)
	}
	if owner, _ := m.Owner(two); owner != "a" {
		t.Errorf("Owner(two) = %s", owner)
	}
}

func TestLoad_CorruptFile_Errors(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(Path(dir), []byte("not json"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if _, err := Load(dir); err == nil {
		t.Error("Load on corrupt file: want error, got nil")
	}
}

func TestLoad_VersionZero_DefaultsToCurrent(t *testing.T) {
	dir := t.TempDir()
	raw, _ := json.Marshal(map[string]any{"skills": []any{}})
	if err := os.WriteFile(Path(dir), raw, 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	m, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if m.Version != ManifestVersion {
		t.Errorf("Version = %d, want %d", m.Version, ManifestVersion)
	}
}

func TestHashContent_Stable(t *testing.T) {
	want := "c3ab8ff13720e8ad9047dd39466b3c8974e592c2fa383d4a3960714caef0c4f2"
	if got := HashContent([]byte("foobar")); got != want {
		t.Errorf("HashContent(foobar) = %q, want %q", got, want)
	}
}
