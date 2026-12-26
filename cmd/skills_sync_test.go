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

// Inside a repo, only that repo's project skills go into its .claude/commands.
func TestSkillsSyncSkipsOtherReposSkills(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	srv := newTestServer(t, []stubSkill{
		{ID: "1", Name: "mine", RepoName: "acme/API"},
		{ID: "2", Name: "mine-short", RepoName: "api"},
		{ID: "3", Name: "other", RepoName: "acme/web"},
		{ID: "4", Name: "everywhere"},
	}, "body", nil)
	_, home := setupSkillsEnv(t, srv.URL)
	repo := filepath.Join(t.TempDir(), "checkout")
	for _, args := range [][]string{
		{"init", "-q", repo},
		{"-C", repo, "remote", "add", "origin", "https://github.com/acme/api.git"},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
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
