package cmd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// skillsTestCmd is a bare command carrying the flags the skills handlers read.
func skillsTestCmd(t *testing.T, format string) (*cobra.Command, *strings.Builder) {
	t.Helper()
	cmd := &cobra.Command{Use: "x"}
	cmd.Flags().String("format", format, "")
	cmd.Flags().StringVar(&skillsRepo, "repo", "", "")
	var errOut strings.Builder
	cmd.SetErr(&errOut)
	return cmd, &errOut
}

func chdir(t *testing.T, dir string) {
	t.Helper()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })
}

// setupMixedRepoSkills serves approved skills of acme/api, of another repo and
// global ones, and returns a checkout of acme/api and the test's home.
func setupMixedRepoSkills(t *testing.T) (repo, home string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	srv := newTestServer(t, []stubSkill{
		{ID: "1", Name: "mine", RepoName: "acme/API"},
		{ID: "2", Name: "mine-short", RepoName: "api"},
		{ID: "3", Name: "other", RepoName: "acme/web"},
		{ID: "4", Name: "everywhere"},
	}, "body", nil)
	_, home = setupSkillsEnv(t, srv.URL)
	repo = filepath.Join(t.TempDir(), "checkout")
	for _, args := range [][]string{
		{"init", "-q", repo},
		{"-C", repo, "remote", "add", "origin", "https://github.com/acme/api.git"},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return repo, home
}

// Inside a repo, only that repo's project skills go into its .claude/commands.
func TestSkillsSyncSkipsOtherReposSkills(t *testing.T) {
	repo, home := setupMixedRepoSkills(t)
	chdir(t, repo)

	cmd, _ := skillsTestCmd(t, "text")
	var err error
	out := captureEvidenceStdout(t, func() { err = runSkillsSync(cmd, nil) })
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]bool{
		filepath.Join(repo, ".claude/commands/mine.md"):       true,
		filepath.Join(repo, ".claude/commands/mine-short.md"): true,
		filepath.Join(repo, ".claude/commands/other.md"):      false,
		filepath.Join(home, ".claude/commands/other.md"):      false,
		filepath.Join(home, ".claude/commands/everywhere.md"): true,
	} {
		if _, err := os.Stat(path); (err == nil) != want {
			t.Errorf("%s: exists = %v, want %v", path, err == nil, want)
		}
	}
	if !strings.Contains(out, "[SKIP] /other") || !strings.Contains(out, "3 synced, 1 skipped, 0 failed") {
		t.Errorf("output doesn't report the skipped skill:\n%s", out)
	}
}

// install --all, from the CLI and over MCP, leaves other repos' skills out of
// this repo; an explicit global scope still installs them all in the home.
func TestSkillsInstallAllSkipsOtherReposSkills(t *testing.T) {
	viaCLI := func(t *testing.T, repo, scope string) string {
		chdir(t, repo)
		skillsInstallAll, skillsInstallScope = true, scope
		var out strings.Builder
		cmd := &cobra.Command{Use: "x"}
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		if err := runSkillsInstall(cmd, nil); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	viaMCP := func(t *testing.T, repo, scope string) string {
		args, _ := json.Marshal(map[string]interface{}{"all": true, "cwd": repo, "scope": scope})
		if scope == "" {
			args, _ = json.Marshal(map[string]interface{}{"all": true, "cwd": repo})
		}
		r := callTool(t, "skills_install", string(args))
		if r["isError"] == true {
			t.Fatalf("skills_install = %v", r)
		}
		b, _ := json.Marshal(r["structuredContent"])
		return string(b)
	}
	for _, tc := range []struct {
		name, scope string
		run         func(*testing.T, string, string) string
		want        []string // relative to repo/ or home/
		report      []string
	}{
		{"cli", "", viaCLI, []string{"repo/mine", "repo/mine-short", "home/everywhere"},
			[]string{"[SKIP] other", "belongs to acme/web", "3 installed, 1 skipped, 0 failed"}},
		{"cli project", "project", viaCLI, []string{"repo/mine", "repo/mine-short", "repo/everywhere"},
			[]string{"[SKIP] other"}},
		{"cli global", "global", viaCLI, []string{"home/mine", "home/mine-short", "home/everywhere", "home/other"},
			[]string{"4 installed, 0 skipped, 0 failed"}},
		{"mcp", "", viaMCP, []string{"repo/mine", "repo/mine-short", "home/everywhere"},
			[]string{`"skipped_count":1`, "belongs to acme/web", `"installed_count":3`}},
		{"mcp global", "global", viaMCP, []string{"home/mine", "home/mine-short", "home/everywhere", "home/other"},
			[]string{`"installed_count":4`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, home := setupMixedRepoSkills(t)
			out := tc.run(t, repo, tc.scope)
			want := " " + strings.Join(tc.want, " ") + " "
			for where, dir := range map[string]string{"repo": repo, "home": home} {
				for _, name := range []string{"mine", "mine-short", "other", "everywhere"} {
					_, err := os.Stat(filepath.Join(dir, ".claude", "skills", name, "SKILL.md"))
					if exp := strings.Contains(want, " "+where+"/"+name+" "); (err == nil) != exp {
						t.Errorf("%s in %s: exists = %v, want %v", name, where, err == nil, exp)
					}
				}
			}
			for _, s := range tc.report {
				if !strings.Contains(out, s) {
					t.Errorf("output lacks %q:\n%s", s, out)
				}
			}
		})
	}
}

// A skill of another repo asked for by name is still installed.
func TestSkillsInstallByNameFromAnotherRepo(t *testing.T) {
	repo, _ := setupMixedRepoSkills(t)
	chdir(t, repo)
	skillsInstallScope = ""
	if err := runSkillsInstall(skillsInstallCmd, []string{"other"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(repo, ".claude/skills/other/SKILL.md")); err != nil {
		t.Error(err)
	}
}

// pendingSkillsServer serves two approved skills, then two pending and one
// rejected, honouring limit and approved like the API.
func pendingSkillsServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/skills" {
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true})
			return
		}
		all := []map[string]interface{}{
			{"id": "1", "name": "ok-1", "is_approved": true},
			{"id": "2", "name": "ok-2", "is_approved": true},
			{"id": "3", "name": "new-1", "is_approved": nil},
			{"id": "4", "name": "new-2", "is_approved": nil},
			{"id": "5", "name": "no-1", "is_approved": false},
		}
		out := []map[string]interface{}{}
		for _, s := range all {
			switch r.URL.Query().Get("approved") {
			case "true":
				if s["is_approved"] != true {
					continue
				}
			case "false":
				if s["is_approved"] != false {
					continue
				}
			}
			out = append(out, s)
		}
		if l := r.URL.Query().Get("limit"); len(l) == 1 && int(l[0]-'0') < len(out) {
			out = out[:l[0]-'0']
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"skills": out, "total": len(out)})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestSkillsListPending(t *testing.T) {
	setupSkillsEnv(t, pendingSkillsServer(t).URL)
	origFilter, origApproved, origLimit := skillsFilter, skillsApproved, skillsLimit
	t.Cleanup(func() { skillsFilter, skillsApproved, skillsLimit = origFilter, origApproved, origLimit })

	for _, tc := range []struct {
		filter, approved string
		limit            int
		want             string
	}{
		{"all", "pending", 50, "new-1 new-2"},
		{"all", "false", 50, "no-1"},
		{"new", "", 50, "new-1 new-2"},
		{"new", "", 1, "new-1"}, // the limit counts pending skills, not fetched ones
	} {
		skillsFilter, skillsApproved, skillsLimit = tc.filter, tc.approved, tc.limit
		cmd, _ := skillsTestCmd(t, "json")
		var err error
		out := captureEvidenceStdout(t, func() { err = runSkillsList(cmd, nil) })
		if err != nil {
			t.Fatal(err)
		}
		var data struct {
			Skills []struct{ Name string } `json:"skills"`
		}
		if err := json.Unmarshal([]byte(out), &data); err != nil {
			t.Fatalf("%+v: not JSON: %v\n%s", tc, err, out)
		}
		var names []string
		for _, s := range data.Skills {
			names = append(names, s.Name)
		}
		if got := strings.Join(names, " "); got != tc.want {
			t.Errorf("%+v: got %q, want %q", tc, got, tc.want)
		}
	}
}

// --format json prints only JSON on stdout; progress goes to stderr.
func TestSkillsJSONOutputIsOnlyJSON(t *testing.T) {
	setupSkillsEnv(t, pendingSkillsServer(t).URL)
	chdir(t, t.TempDir())
	origLocal := skillsLocal
	skillsLocal = false
	t.Cleanup(func() { skillsLocal = origLocal })

	for name, run := range map[string]func(*cobra.Command, []string) error{
		"generate": runSkillsGenerate,
		"patterns": runSkillsPatterns,
	} {
		cmd, errOut := skillsTestCmd(t, "json")
		var err error
		out := captureEvidenceStdout(t, func() { err = run(cmd, nil) })
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !json.Valid([]byte(out)) {
			t.Errorf("%s: stdout is not JSON:\n%s", name, out)
		}
		if !strings.Contains(errOut.String(), "Analyzing") {
			t.Errorf("%s: progress missing on stderr: %q", name, errOut.String())
		}
	}
}
