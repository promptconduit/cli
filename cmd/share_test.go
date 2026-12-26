package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/promptconduit/cli/internal/share"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/promptconduit/cli/internal/eventlog"
)

const testShareID = "aB3dE5fG7hJ9kL1mN3pQ5r"

// shareFixture gives the test its own home with one recorded prompt, and a
// stub service that remembers what it was sent.
func shareFixture(t *testing.T, key string) (dir string, sent *[]string) {
	t.Helper()
	sent = &[]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		*sent = append(*sent, r.Method+" "+r.URL.Path+" "+string(b))
		switch r.Method {
		case "POST":
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":"`+testShareID+`","url":"https://x.test/s/`+testShareID+`","expires_at":"2027-03-23T00:00:00Z"}`)
		case "GET":
			_, _ = io.WriteString(w, `{"shares":[{"id":"`+testShareID+`","title":"app","prompt_count":1,"url":"https://x.test/s/`+testShareID+`","created_at":"2026-12-23T00:00:00Z","expires_at":null}]}`)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(srv.Close)
	isolateConfig(t, srv.URL)
	t.Setenv("PROMPTCONDUIT_API_KEY", key)

	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	eventlog.SetDirForTest(filepath.Join(home, ".promptconduit"))
	t.Cleanup(func() { eventlog.SetDirForTest("") })
	opened := openSharePreview
	openSharePreview = func(string) error { return nil }
	t.Cleanup(func() { openSharePreview = opened })
	dir = filepath.Join(home, "app")
	enc := regexp.MustCompile(`[^A-Za-z0-9]`).ReplaceAllString(dir, "-")
	tr := filepath.Join(home, ".claude", "projects", enc)
	for _, d := range []string{dir, tr} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	rec, _ := json.Marshal(map[string]interface{}{"type": "user", "uuid": "1", "cwd": dir, "timestamp": "2026-12-20T10:00:00Z",
		"message": map[string]interface{}{"content": "build it"}})
	if err := os.WriteFile(filepath.Join(tr, "s1.jsonl"), append(rec, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, sent
}

func TestSharePreviewThenPublishSendsTheDraft(t *testing.T) {
	dir, sent := shareFixture(t, "sk_test")
	res := callTool(t, "share_preview", fmt.Sprintf(`{"dir":%q,"title":"My app"}`, dir))
	var p struct {
		DraftID     string `json:"draft_id"`
		PreviewPath string `json:"preview_path"`
	}
	if err := json.Unmarshal([]byte(toolText(res)), &p); err != nil || p.DraftID == "" {
		t.Fatalf("preview: %v %v", err, res)
	}
	if len(*sent) != 0 {
		t.Fatalf("preview must not talk to the service: %v", *sent)
	}
	draft, err := os.ReadFile(strings.TrimSuffix(p.PreviewPath, ".html") + ".json")
	if err != nil {
		t.Fatal(err)
	}

	if out := toolText(callTool(t, "share_publish", `{"draft_id":"`+p.DraftID+`"}`)); !strings.Contains(out, "/s/"+testShareID) {
		t.Errorf("no link: %s", out)
	}
	if len(*sent) != 1 || !strings.HasPrefix((*sent)[0], "POST /v1/shares ") {
		t.Fatalf("sent: %v", *sent)
	}
	var body struct {
		Document    json.RawMessage `json:"document"`
		ExpiresDays int             `json:"expires_days"`
	}
	if err := json.Unmarshal([]byte(strings.SplitN((*sent)[0], " ", 3)[2]), &body); err != nil {
		t.Fatal(err)
	}
	if string(body.Document) != string(draft) || body.ExpiresDays != 90 {
		t.Errorf("published something other than the draft (days %d)", body.ExpiresDays)
	}
}

func TestShareNeverPublishesWithoutAYes(t *testing.T) {
	dir, sent := shareFixture(t, "sk_test")
	var out bytes.Buffer
	shareCmd.SetOut(&out)
	shareCmd.SetErr(&out)
	t.Cleanup(func() { shareIn = shareInput{}; shareCmd.SetOut(nil); shareCmd.SetErr(nil) })
	shareIn = shareInput{Dir: dir}
	orig := stdinIsTerminal
	stdinIsTerminal = func() bool { return false }
	t.Cleanup(func() { stdinIsTerminal = orig })

	err := runShare(shareCmd, nil)
	if err == nil || !strings.Contains(err.Error(), "share publish") {
		t.Errorf("err = %v", err)
	}
	if len(*sent) != 0 {
		t.Errorf("sent: %v", *sent)
	}
	if !strings.Contains(out.String(), "1 prompt in 1 session") {
		t.Errorf("summary: %s", out.String())
	}
}

func TestSharePublishNeedsAnAccountButFilesDoNot(t *testing.T) {
	dir, sent := shareFixture(t, "")
	doc, err := buildShare(shareInput{Dir: dir}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"p.md", "p.html", "p.json"} {
		path := filepath.Join(dir, name)
		if err := writeShareFile(path, doc); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(path); !strings.Contains(string(b), "build it") {
			t.Errorf("%s has no prompt", name)
		}
	}
	if err := writeShareFile(filepath.Join(dir, "p.pdf"), doc); err == nil {
		t.Error("an unknown file type must be refused")
	}
	res := callTool(t, "share_preview", fmt.Sprintf(`{"dir":%q}`, dir))
	var p struct {
		DraftID string `json:"draft_id"`
	}
	_ = json.Unmarshal([]byte(toolText(res)), &p)
	if _, err := publishDraft(p.DraftID, "90d"); err == nil || !strings.Contains(err.Error(), "promptconduit login") {
		t.Errorf("err = %v", err)
	}
	if len(*sent) != 0 {
		t.Errorf("sent: %v", *sent)
	}
}

func TestShareRevokeTakesALinkOrAnID(t *testing.T) {
	_, sent := shareFixture(t, "sk_test")
	for _, in := range []string{testShareID, "https://x.test/s/" + testShareID, "https://x.test/s/" + testShareID + "/#p3"} {
		if id, err := revokeShare(in); err != nil || id != testShareID {
			t.Errorf("revokeShare(%q) = %q, %v", in, id, err)
		}
	}
	for _, bad := range []string{"", "../keys", "https://x.test/"} {
		if _, err := revokeShare(bad); err == nil {
			t.Errorf("revokeShare(%q) must fail", bad)
		}
	}
	if len(*sent) != 3 || !strings.HasPrefix((*sent)[0], "DELETE /v1/shares/"+testShareID) {
		t.Errorf("sent: %v", *sent)
	}
}

func TestShareRefusesTheHomeDirectory(t *testing.T) {
	dir, _ := shareFixture(t, "")
	home := filepath.Dir(dir)
	for _, d := range []string{home, filepath.Dir(home), "/"} {
		if _, err := buildShare(shareInput{Dir: d}, time.Now()); err == nil || !strings.Contains(err.Error(), "every project") {
			t.Errorf("%s: err = %v; sharing it would share every project", d, err)
		}
	}
}

func TestShareExpiryAndSince(t *testing.T) {
	for in, want := range map[string]int{"90d": 90, "1d": 1, "never": 0} {
		if got, err := parseExpiry(in); err != nil || got != want {
			t.Errorf("parseExpiry(%q) = %d, %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "0d", "-1d", "366d", "90", "1w"} {
		if _, err := parseExpiry(bad); err == nil {
			t.Errorf("parseExpiry(%q) must fail", bad)
		}
	}
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	if got, err := parseShareSince("7d", now); err != nil || !got.Equal(now.AddDate(0, 0, -7)) {
		t.Errorf("7d: %v %v", got, err)
	}
	if _, err := parseShareSince("yesterday", now); err == nil {
		t.Error("must fail")
	}
}

func TestShareOutKeepsFilesItDidNotMake(t *testing.T) {
	doc := &share.Doc{Title: "x", Generator: "promptconduit 1.0.0"}
	for name, body := range map[string]string{
		"NOTES.md":     "my notes",
		"README.md":    "Install promptconduit. Recorded with [PromptConduit](https://promptconduit.dev).\n",
		"index.html":   "<!DOCTYPE html>\n<html><body>promptconduit</body></html>",
		"package.json": `{"dependencies":{"promptconduit":"1.0.0"}}`,
	} {
		f := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(f, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := writeShareFile(f, doc); err == nil {
			t.Errorf("%s: overwrote a file it didn't make", name)
		}
	}
	for _, name := range []string{"PROMPTS.md", "PROMPTS.html", "PROMPTS.json"} {
		f := filepath.Join(t.TempDir(), name)
		for i := 0; i < 2; i++ {
			if err := writeShareFile(f, doc); err != nil {
				t.Fatalf("%s, run %d: %v", name, i, err)
			}
		}
	}
}
