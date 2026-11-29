package cmd

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/promptconduit/cli/internal/client"
	skillspkg "github.com/promptconduit/cli/internal/skills"
)

func bundleSection(path, body string) string {
	return "\n<!-- === START " + path + " === -->\n" + body + "\n<!-- === END " + path + " === -->\n"
}

// teamBundle renders a bundle the way the platform does: header, index, then
// one SKILL.md per skill.
func teamBundle(skills map[string]string, order ...string) string {
	var idx strings.Builder
	idx.WriteString("# Skills index\n\n")
	for _, n := range order {
		idx.WriteString("- [" + n + "](" + n + "/SKILL.md): " + n + "\n")
	}
	md := "# PromptConduit Skill Bundle\n\nGenerated 2026-11-29\n" + bundleSection(".claude/skills/INDEX.md", idx.String())
	for _, n := range order {
		md += bundleSection(".claude/skills/"+n+"/SKILL.md", skills[n])
	}
	return md
}

// fakeTeamSkillsAPI serves the org list and a team bundle that tests can
// swap between calls. An empty bundle answers like the platform does when
// the repo has no approved team skills.
func fakeTeamSkillsAPI(t *testing.T, bundle *string, gotRepo *string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/organizations":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"organizations":[{"id":"o1","name":"Acme Eng","slug":"acme","role":"member","plan":"team"}]}`)
		case "/v1/organizations/o1/skills/export":
			*gotRepo = r.URL.Query().Get("repo")
			if *bundle == "" {
				w.Header().Set("Content-Type", "application/problem+json")
				w.WriteHeader(400)
				_, _ = io.WriteString(w, `{"title":"Validation Error","detail":"No approved skills for api on this team yet."}`)
				return
			}
			w.Header().Set("Content-Type", "text/markdown")
			_, _ = io.WriteString(w, *bundle)
		default:
			w.WriteHeader(404)
			_, _ = io.WriteString(w, `{"detail":"not found"}`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// fakeCheckout makes <tmp>/api look like a git checkout of repo "api".
func fakeCheckout(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "api")
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestTeamSkillsInstall(t *testing.T) {
	isolatedHome(t)
	var bundle, gotRepo string
	srv := fakeTeamSkillsAPI(t, &bundle, &gotRepo)
	t.Setenv("PROMPTCONDUIT_API_URL", srv.URL)
	t.Setenv("PROMPTCONDUIT_API_KEY", "k")
	root := fakeCheckout(t)
	sub := filepath.Join(root, "src")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	c := client.NewClient(client.LoadConfig(), Version)
	org := teamOrgInfo{ID: "o1", Name: "Acme Eng", Slug: "acme"}
	pull := func(repo string, force bool) (*teamBundleResult, *skillspkg.Manifest, error) {
		t.Helper()
		m, err := skillspkg.Load(client.ConfigDir())
		if err != nil {
			t.Fatal(err)
		}
		res, err := installTeamBundle(c, m, org, repo, installOptions{cwd: sub, force: force})
		if err == nil {
			if err := skillspkg.Save(client.ConfigDir(), m); err != nil {
				t.Fatal(err)
			}
		}
		return res, m, err
	}
	read := func(rel string) string {
		b, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			return "<missing>"
		}
		return string(b)
	}

	bundles := map[string]string{"run-tests": "# Run tests\n\nuse pnpm\n", "deploy": "# Deploy\n\nwrangler\n", "deploy-2": "# Deploy\n\nterraform\n"}
	bundle = teamBundle(bundles, "run-tests", "deploy", "deploy-2")

	// First pull, from a subdirectory: everything lands at the repo root, and
	// the repo is detected from the checkout.
	res, m, err := pull("", false)
	if err != nil {
		t.Fatal(err)
	}
	if gotRepo != "api" || res.Repo != "api" || len(res.Installed) != 4 || len(res.Failed) != 0 {
		t.Fatalf("first pull: repo=%q %+v", gotRepo, res)
	}
	if !strings.Contains(read(".claude/skills/INDEX.md"), "[deploy-2](deploy-2/SKILL.md)") {
		t.Errorf("index = %q", read(".claude/skills/INDEX.md"))
	}
	if read(".claude/skills/deploy-2/SKILL.md") != bundles["deploy-2"] {
		t.Errorf("deploy-2 = %q", read(".claude/skills/deploy-2/SKILL.md"))
	}
	if e := m.Find("deploy"); e == nil || e.ID != "team:o1:api" || e.Scope != skillspkg.ScopeProject {
		t.Errorf("manifest entry = %+v", e)
	}

	// Pulling again changes nothing.
	res, _, _ = pull("api", false)
	if len(res.Installed) != 0 || len(res.Skipped) != 4 {
		t.Errorf("second pull: %+v", res)
	}

	// A local edit is kept; the rest of the bundle still updates.
	if err := os.WriteFile(filepath.Join(root, ".claude/skills/run-tests/SKILL.md"), []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bundles["run-tests"] = "# Run tests\n\nuse pnpm test\n"
	bundles["deploy"] = "# Deploy\n\nwrangler deploy\n"
	bundle = teamBundle(bundles, "run-tests", "deploy", "deploy-2")
	res, _, _ = pull("", false)
	if read(".claude/skills/run-tests/SKILL.md") != "mine\n" || read(".claude/skills/deploy/SKILL.md") != bundles["deploy"] {
		t.Errorf("after edit: run-tests=%q deploy=%q (%+v)", read(".claude/skills/run-tests/SKILL.md"), read(".claude/skills/deploy/SKILL.md"), res)
	}
	// run-tests (edited) plus the unchanged index and deploy-2.
	editedSkipped := false
	for _, s := range res.Skipped {
		editedSkipped = editedSkipped || (s.Name == "run-tests" && strings.Contains(s.Reason, "edited locally"))
	}
	if len(res.Skipped) != 3 || !editedSkipped {
		t.Errorf("skipped = %+v", res.Skipped)
	}
	// force overwrites it.
	if _, _, err := pull("", true); err != nil || read(".claude/skills/run-tests/SKILL.md") != bundles["run-tests"] {
		t.Errorf("force: err=%v run-tests=%q", err, read(".claude/skills/run-tests/SKILL.md"))
	}

	// A skill that left the bundle is removed, folder and all, unless edited.
	if err := os.WriteFile(filepath.Join(root, ".claude/skills/deploy-2/SKILL.md"), []byte("my notes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	delete(bundles, "deploy")
	delete(bundles, "deploy-2")
	bundle = teamBundle(bundles, "run-tests")
	res, m, _ = pull("", false)
	if len(res.Removed) != 1 || res.Removed[0].Name != "deploy" {
		t.Errorf("removed = %+v", res.Removed)
	}
	if _, err := os.Stat(filepath.Join(root, ".claude/skills/deploy")); !os.IsNotExist(err) {
		t.Errorf("deploy folder still there: %v", err)
	}
	if m.Find("deploy") != nil {
		t.Error("deploy still in manifest")
	}
	if read(".claude/skills/deploy-2/SKILL.md") != "my notes\n" || m.Find("deploy-2") == nil {
		t.Error("edited stale skill was removed")
	}

	// A skill the user wrote by hand (not in the manifest) is never touched,
	// even with the same name as nothing in the bundle.
	hand := filepath.Join(root, ".claude/skills/mine/SKILL.md")
	_ = os.MkdirAll(filepath.Dir(hand), 0o755)
	_ = os.WriteFile(hand, []byte("hand\n"), 0o644)
	if _, _, err := pull("", false); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(hand); string(b) != "hand\n" {
		t.Error("hand-written skill touched")
	}
}

func TestTeamSkillsInstallErrors(t *testing.T) {
	isolatedHome(t)
	var bundle, gotRepo string
	srv := fakeTeamSkillsAPI(t, &bundle, &gotRepo)
	t.Setenv("PROMPTCONDUIT_API_URL", srv.URL)
	t.Setenv("PROMPTCONDUIT_API_KEY", "k")
	root := fakeCheckout(t)
	c := client.NewClient(client.LoadConfig(), Version)
	org := teamOrgInfo{ID: "o1", Name: "Acme Eng", Slug: "acme"}
	m := &skillspkg.Manifest{}

	try := func(repo string, opts installOptions) error {
		_, err := installTeamBundle(c, m, org, repo, opts)
		return err
	}
	if err := try("web", installOptions{cwd: root}); err == nil || !strings.Contains(err.Error(), "doesn't match this checkout") {
		t.Errorf("repo mismatch: %v", err)
	}
	if err := try("", installOptions{cwd: root, scope: "global"}); err == nil {
		t.Error("global scope accepted")
	}
	if err := try("", installOptions{cwd: t.TempDir()}); err == nil || !strings.Contains(err.Error(), "not inside a git repo") {
		t.Errorf("outside a repo: %v", err)
	}
	// The platform's problem detail is what the user sees.
	if err := try("", installOptions{cwd: root}); err == nil || !strings.Contains(err.Error(), "No approved skills for api on this team yet.") {
		t.Errorf("no skills: %v", err)
	}
	// owner/name matches a checkout named name.
	bundle = teamBundle(map[string]string{"a": "a\n"}, "a")
	if err := try("acme/api", installOptions{cwd: root}); err != nil || gotRepo != "acme/api" {
		t.Errorf("owner/name: err=%v repo=%q", err, gotRepo)
	}
}

func TestMCPTeamSkillsInstall(t *testing.T) {
	isolatedHome(t)
	var gotRepo string
	bundle := teamBundle(map[string]string{"run-tests": "# Run tests\n"}, "run-tests")
	srv := fakeTeamSkillsAPI(t, &bundle, &gotRepo)
	t.Setenv("PROMPTCONDUIT_API_URL", srv.URL)
	t.Setenv("PROMPTCONDUIT_API_KEY", "k")
	root := fakeCheckout(t)

	r := callTool(t, "skills_install", `{"org":"acme","cwd":"`+root+`"}`)
	sc, _ := r["structuredContent"].(map[string]interface{})
	if r["isError"] == true || sc["installed_count"] != float64(2) || sc["repo"] != "api" {
		t.Fatalf("skills_install org = %v", r)
	}
	if org := sc["organization"].(map[string]interface{}); org["slug"] != "acme" {
		t.Errorf("organization = %v", org)
	}
	if _, err := os.Stat(filepath.Join(root, ".claude/skills/run-tests/SKILL.md")); err != nil {
		t.Error(err)
	}
	if r := callTool(t, "skills_install", `{"org":"acme","all":true,"cwd":"`+root+`"}`); r["isError"] != true {
		t.Errorf("org with all accepted: %v", r)
	}
	if r := callTool(t, "skills_install", `{"repo":"api","skill":"x"}`); r["isError"] != true {
		t.Errorf("repo without org accepted: %v", r)
	}
}
