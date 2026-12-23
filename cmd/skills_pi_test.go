package cmd

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/promptconduit/cli/internal/client"
	"github.com/promptconduit/cli/internal/git"
	skillspkg "github.com/promptconduit/cli/internal/skills"
)

const testSkillBody = "---\nname: ship\ndescription: Ship it.\n---\n\nShip.\n"

// piSkillsEnv is a signed-in home with Pi set up and one approved skill.
func piSkillsEnv(t *testing.T) (home, file, link string) {
	t.Helper()
	deleted := map[string]bool{}
	srv := newTestServer(t, []stubSkill{{ID: "id-1", Name: "ship"}}, testSkillBody, &deleted)
	_, home = setupSkillsEnv(t, srv.URL)
	t.Setenv("PI_CODING_AGENT_DIR", "")
	if _, _, err := writePiExtension(home, "/bin/promptconduit"); err != nil {
		t.Fatal(err)
	}
	return home, filepath.Join(home, ".claude", "skills", "ship", "SKILL.md"), filepath.Join(home, ".agents", "skills", "ship")
}

func mustInstallShip(t *testing.T) {
	t.Helper()
	if err := runSkillsInstall(skillsInstallCmd, []string{"ship"}); err != nil {
		t.Fatal(err)
	}
}

func assertGone(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Errorf("%s is still there (%v)", p, err)
		}
	}
}

func assertManifestEmpty(t *testing.T) {
	t.Helper()
	m, err := skillspkg.Load(client.ConfigDir())
	if err != nil || len(m.Skills) != 0 {
		t.Errorf("manifest = %+v, %v", m, err)
	}
}

func TestSkillLinkedForPi(t *testing.T) {
	_, file, link := piSkillsEnv(t)
	mustInstallShip(t)
	mustInstallShip(t) // already current: still one link, still tracked
	if got := readTestFile(t, filepath.Join(link, "SKILL.md")); got != testSkillBody {
		t.Fatalf("through the link: %q", got)
	}
	if to, _ := os.Readlink(link); filepath.IsAbs(to) {
		t.Errorf("link is absolute: %s", to)
	}
	m, _ := skillspkg.Load(client.ConfigDir())
	if len(m.Skills) != 1 || len(m.Skills[0].Files) != 2 {
		t.Fatalf("manifest = %+v", m.Skills)
	}
	if err := runSkillsUninstall(skillsUninstallCmd, []string{"ship"}); err != nil {
		t.Fatal(err)
	}
	assertGone(t, link, file, filepath.Dir(file))
	assertManifestEmpty(t)
}

func TestSkillNotLinkedWithoutPi(t *testing.T) {
	home, _, _ := piSkillsEnv(t)
	if err := os.Remove(piExtensionPath(home)); err != nil {
		t.Fatal(err)
	}
	mustInstallShip(t)
	assertGone(t, filepath.Join(home, ".agents"))
}

// Retiring or deleting removes every copy; an edited one stays, still linked.
func TestRetireAndDeleteRemoveCopies(t *testing.T) {
	args := json.RawMessage(`{"skill":"ship","confirm":true}`)
	actions := map[string]func() error{
		"retire": func() error { return runSkillHealthAction("ship", true) },
		"delete": func() error { skillsDeleteYes = true; return runSkillsDelete(skillsDeleteCmd, []string{"ship"}) },
		"skills_retire": func() error {
			_, err := toolSkillsRetire(context.Background(), json.RawMessage(`{"skill":"ship"}`))
			return err
		},
		"skills_delete": func() error {
			_, err := toolSkillsDelete(context.Background(), args)
			return err
		},
	}
	for name, act := range actions {
		for _, edited := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				_, file, link := piSkillsEnv(t)
				mustInstallShip(t)
				if edited {
					writeTestFile(t, file, "mine\n")
				}
				if err := act(); err != nil {
					t.Fatal(err)
				}
				if !edited {
					assertGone(t, link, file)
					assertManifestEmpty(t)
					return
				}
				if got := readTestFile(t, filepath.Join(link, "SKILL.md")); got != "mine\n" {
					t.Errorf("edited skill = %q", got)
				}
			})
		}
	}
}

func TestPiKeepsItsOwnSkillOfTheSameName(t *testing.T) {
	home, file, link := piSkillsEnv(t)
	own := filepath.Join(home, ".pi", "agent", "skills", "ship", "SKILL.md")
	writeTestFile(t, own, "own\n")
	mustInstallShip(t)
	assertGone(t, link)
	readTestFile(t, file)

	// The same at the link's own path: never replaced, never removed.
	if err := os.RemoveAll(filepath.Dir(own)); err != nil {
		t.Fatal(err)
	}
	theirs := filepath.Join(link, "SKILL.md")
	writeTestFile(t, theirs, "theirs\n")
	mustInstallShip(t)
	if err := runSkillsUninstall(skillsUninstallCmd, []string{"ship"}); err != nil {
		t.Fatal(err)
	}
	if readTestFile(t, theirs) != "theirs\n" {
		t.Error("replaced the user's skill")
	}
}

func TestPiSeesLinkedSkillsFolder(t *testing.T) {
	home, file, link := piSkillsEnv(t)
	for _, d := range []string{filepath.Join(home, ".claude", "skills"), filepath.Join(home, ".agents")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(home, ".claude", "skills"), filepath.Join(home, ".agents", "skills")); err != nil {
		t.Fatal(err)
	}
	mustInstallShip(t)
	if info, err := os.Lstat(link); err != nil || !info.IsDir() {
		t.Fatalf("link path = %v, %v", info, err)
	}
	if err := runSkillsUninstall(skillsUninstallCmd, []string{"ship"}); err != nil {
		t.Fatal(err)
	}
	assertGone(t, file)
}

// Pi set up after the skill, then removed: the link comes and goes, the
// skill stays.
func TestPiInstallAndUninstallMoveLinksOnly(t *testing.T) {
	home, file, link := piSkillsEnv(t)
	if err := os.Remove(piExtensionPath(home)); err != nil {
		t.Fatal(err)
	}
	mustInstallShip(t)
	if err := installPi("/bin/promptconduit"); err != nil {
		t.Fatal(err)
	}
	readTestFile(t, filepath.Join(link, "SKILL.md"))
	if err := uninstallPi(); err != nil {
		t.Fatal(err)
	}
	assertGone(t, link)
	readTestFile(t, file)

	// Our Pi package counts as Pi being set up, and keeps the links.
	writeTestFile(t, filepath.Join(home, ".pi", "agent", "settings.json"), `{"packages":["npm:pi-promptconduit"]}`)
	mustInstallShip(t)
	if err := uninstallPi(); err != nil {
		t.Fatal(err)
	}
	readTestFile(t, filepath.Join(link, "SKILL.md"))
}

func TestTeamSkillsLinkedAndCleanedForPi(t *testing.T) {
	bundle, gotRepo := "", ""
	srv := fakeTeamSkillsAPI(t, &bundle, &gotRepo)
	_, home := setupSkillsEnv(t, srv.URL)
	skillsInstallScope = ""
	if _, _, err := writePiExtension(home, "/bin/promptconduit"); err != nil {
		t.Fatal(err)
	}
	c := client.NewClient(client.LoadConfig(), Version)
	org := teamOrgInfo{ID: "o1", Name: "Acme"}
	one, two := fakeCheckout(t), fakeCheckout(t)
	pull := func(root string) *teamBundleResult {
		t.Helper()
		m, err := skillspkg.Load(client.ConfigDir())
		if err != nil {
			t.Fatal(err)
		}
		res, err := installTeamBundle(c, m, org, git.GetRepoName(root), installOptions{cwd: root})
		if err != nil {
			t.Fatal(err)
		}
		if err := skillspkg.Save(client.ConfigDir(), m); err != nil {
			t.Fatal(err)
		}
		return res
	}
	link := func(root, name string) string { return filepath.Join(root, ".agents", "skills", name) }

	bundle = teamBundle(map[string]string{"ship": "s\n", "review": "r\n"}, "ship", "review")
	pull(one)
	pull(two)
	readTestFile(t, filepath.Join(link(one, "ship"), "SKILL.md"))
	readTestFile(t, filepath.Join(link(two, "review"), "SKILL.md"))
	if entries, _ := os.ReadDir(filepath.Join(one, ".agents", "skills")); len(entries) != 2 {
		t.Errorf("only skills are linked, not the index: %v", entries)
	}

	// A skill leaves the bundle: each checkout is cleaned by its own pull.
	bundle = teamBundle(map[string]string{"ship": "s\n"}, "ship")
	if res := pull(two); len(res.Removed) != 1 {
		t.Errorf("removed = %+v", res.Removed)
	}
	assertGone(t, link(two, "review"))
	readTestFile(t, filepath.Join(link(one, "review"), "SKILL.md"))
	pull(one)
	assertGone(t, link(one, "review"), filepath.Join(one, ".claude", "skills", "review"))
}

func TestLocalSkillsTrackedAndNeverOverwriteEdits(t *testing.T) {
	_, file, link := piSkillsEnv(t)
	gen := func(body string) (map[string]string, []error) {
		return writeLocalSkills([]localDetectedSkill{{Name: "ship", Description: "d", CommandContent: body}}, "", "")
	}
	for _, body := range []string{"one", "two"} { // unedited: updated in place
		if w, errs := gen(body); len(w) != 1 || len(errs) != 0 {
			t.Fatalf("%v %v", w, errs)
		}
		if !strings.Contains(readTestFile(t, filepath.Join(link, "SKILL.md")), body) {
			t.Errorf("missing %q", body)
		}
	}
	writeTestFile(t, file, "mine\n")
	if w, errs := gen("three"); len(w) != 0 || len(errs) != 1 || readTestFile(t, file) != "mine\n" {
		t.Errorf("overwrote an edit: %v %v", w, errs)
	}
	skillsUninstallForce = true
	if err := runSkillsUninstall(skillsUninstallCmd, []string{"ship"}); err != nil {
		t.Fatal(err)
	}
	assertGone(t, file, link)
}

func TestLocalSkillNameFollowsSpec(t *testing.T) {
	got, err := parseLocalSkillResponse(`{"skills":[{"name":"-CI  & Review--Loop-","displayName":"x","description":"d","commandContent":"c"},{"name":"!!","displayName":"x","description":"d","commandContent":"c"}]}`)
	if err != nil || len(got) != 1 || got[0].Name != "ci-review-loop" {
		t.Errorf("skills = %+v, %v", got, err)
	}
}

func TestPiParserNeedsPiInstalled(t *testing.T) {
	home := isolatedHome(t)
	if len(getActiveParsers("pi")) != 0 {
		t.Error("reads Pi sessions before `install pi`")
	}
	if _, _, err := writePiExtension(home, "/bin/promptconduit"); err != nil {
		t.Fatal(err)
	}
	if p := getActiveParsers("pi"); len(p) != 1 || p[0].GetToolName() != "pi" {
		t.Errorf("parsers = %v", p)
	}
}

// A link the user made is used but never removed. A skill that replaces one
// of the same name takes its link over too.
func TestPiLinkOwnership(t *testing.T) {
	_, file, link := piSkillsEnv(t)
	if _, errs := writeLocalSkills([]localDetectedSkill{{Name: "ship", Description: "d", CommandContent: "c"}}, "", ""); len(errs) != 0 {
		t.Fatal(errs)
	}
	mustInstallShip(t)
	m, _ := skillspkg.Load(client.ConfigDir())
	if len(m.Skills) != 1 || m.Skills[0].ID != "id-1" || len(m.Skills[0].Files) != 2 {
		t.Fatalf("manifest = %+v", m.Skills)
	}
	if err := unlinkSkillsFromPi(); err != nil {
		t.Fatal(err)
	}
	assertGone(t, link)
	if err := os.Symlink(filepath.Dir(file), link); err != nil {
		t.Fatal(err)
	}
	mustInstallShip(t)
	if err := unlinkSkillsFromPi(); err != nil {
		t.Fatal(err)
	}
	readTestFile(t, filepath.Join(link, "SKILL.md"))
}
