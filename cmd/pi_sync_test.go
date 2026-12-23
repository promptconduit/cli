package cmd

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/promptconduit/cli/internal/client"
	"github.com/promptconduit/cli/internal/cost"
)

// piCloud is a stand-in for the service: like it, an event id counts once.
type piCloud struct {
	*httptest.Server
	requests    int // of any kind
	uploads     int // events and transcripts
	fail        bool
	events      map[string]map[string]interface{}
	transcripts map[string][]string // session id -> raw lines
}

func newPiCloud(t *testing.T) *piCloud {
	t.Helper()
	c := &piCloud{events: map[string]map[string]interface{}{}, transcripts: map[string][]string{}}
	c.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.requests++
		body, _ := io.ReadAll(r.Body)
		if !strings.HasPrefix(r.URL.Path, "/v1/events/") && !strings.HasPrefix(r.URL.Path, "/v1/transcripts/") {
			w.WriteHeader(http.StatusNotFound) // e.g. the memory sync that follows every sync
			return
		}
		c.uploads++
		if c.fail {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		switch r.URL.Path {
		case "/v1/events/raw/batch":
			var in struct {
				Events []map[string]interface{} `json:"events"`
			}
			_ = json.Unmarshal(body, &in)
			for _, e := range in.Events {
				if id := e["event_id"].(string); c.events[id] == nil {
					c.events[id] = e
				}
			}
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, `{"rejected":[]}`)
		case "/v1/transcripts/sync/raw":
			var in struct {
				SessionID   string `json:"session_id"`
				Tool        string `json:"tool"`
				RawMessages []struct {
					RawJSON string `json:"raw_json"`
				} `json:"raw_messages"`
			}
			_ = json.Unmarshal(body, &in)
			if in.Tool != "pi" {
				t.Errorf("transcript tool = %q", in.Tool)
			}
			var lines []string
			for _, m := range in.RawMessages {
				lines = append(lines, m.RawJSON)
			}
			c.transcripts[in.SessionID] = lines
			_, _ = io.WriteString(w, `{"status":"created","conversation_id":"c1","message_count":1}`)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	}))
	t.Cleanup(c.Close)
	return c
}

func (c *piCloud) usage(t *testing.T) (total cost.Tokens, usd float64, prompts int) {
	t.Helper()
	for _, e := range c.events {
		if e["tool"] != "pi" {
			t.Errorf("event tool = %v", e["tool"])
		}
		if e["hook_event"] == "UserPromptSubmit" {
			prompts++
			continue
		}
		data, _ := json.Marshal(e["enrichments"].(map[string]interface{})["cost"].(map[string]interface{})["totals"])
		var totals struct {
			USD    float64     `json:"usd"`
			Tokens cost.Tokens `json:"tokens"`
		}
		_ = json.Unmarshal(data, &totals)
		usd += totals.USD
		total.Input += totals.Tokens.Input
		total.Output += totals.Tokens.Output
		total.CacheRead += totals.Tokens.CacheRead
		total.CacheWrite += totals.Tokens.CacheWrite
	}
	return total, usd, prompts
}

// piCloudEnv is a signed-in home with Pi set up and the named fixtures saved.
func piCloudEnv(t *testing.T, sessions ...string) (home string, cloud *piCloud) {
	t.Helper()
	home, cloud = isolatedHome(t), newPiCloud(t)
	t.Setenv(client.EnvLocalOnly, "")
	t.Setenv("PROMPTCONDUIT_API_KEY", "sk_test")
	t.Setenv("PROMPTCONDUIT_API_URL", cloud.URL)
	if _, _, err := writePiExtension(home, "/x/promptconduit"); err != nil {
		t.Fatal(err)
	}
	for _, s := range sessions {
		savePiSession(t, home, s)
	}
	t.Cleanup(func() { syncForce, syncFile, syncAuto = false, "", false })
	return home, cloud
}

func savePiSession(t *testing.T, home, name string) string {
	t.Helper()
	path := filepath.Join(home, ".pi", "agent", "sessions", "--work-demo--", name+".jsonl")
	writeTestFile(t, path, readTestFile(t, filepath.Join("..", "internal", "cost", "testdata", "pi", name+".jsonl")))
	return path
}

func syncPi(t *testing.T) {
	t.Helper()
	syncCmd.SetContext(context.Background())
	if err := runSync(syncCmd, []string{"pi"}); err != nil {
		t.Fatal(err)
	}
}

// localPi is what the local reports count.
func localPi(t *testing.T) (total cost.Tokens, usd float64) {
	t.Helper()
	dirs, table, ok, err := piSource()
	if err != nil || !ok {
		t.Fatal("no Pi source", err)
	}
	for _, s := range cost.DedupePiSessions(cost.ReadPiSessions(dirs, time.Time{}, table)) {
		for _, r := range s.Requests {
			total.Input += r.Tokens.Input
			total.Output += r.Tokens.Output
			total.CacheRead += r.Tokens.CacheRead
			total.CacheWrite += r.Tokens.CacheWrite
			usd += r.Cost.Total
		}
	}
	return total, usd
}

func checkPiCloud(t *testing.T, cloud *piCloud, when string) {
	t.Helper()
	want, wantUSD := localPi(t)
	got, usd, _ := cloud.usage(t)
	if want == (cost.Tokens{}) || got != want || usd-wantUSD > 1e-9 || wantUSD-usd > 1e-9 {
		t.Errorf("%s: cloud %+v $%f, local %+v $%f", when, got, usd, want, wantUSD)
	}
}

func TestPiSyncCountsOnce(t *testing.T) {
	home, cloud := piCloudEnv(t, "original")
	syncPi(t)
	checkPiCloud(t, cloud, "first sync")

	before := cloud.uploads
	syncPi(t)
	if cloud.uploads != before {
		t.Errorf("an unchanged session was sent again (%d requests)", cloud.uploads-before)
	}
	syncForce = true
	syncPi(t)
	checkPiCloud(t, cloud, "forced second sync")

	savePiSession(t, home, "fork")
	savePiSession(t, home, "clone")
	syncPi(t)
	checkPiCloud(t, cloud, "with a fork and a clone")
	sent := len(cloud.events)

	// The extension sends the same sessions one by one.
	for _, name := range []string{"clone", "fork", "original"} {
		syncFile = filepath.Join(home, ".pi", "agent", "sessions", "--work-demo--", name+".jsonl")
		if err := runSync(syncCmd, []string{"pi"}); err != nil {
			t.Fatal(err)
		}
	}
	if len(cloud.events) != sent {
		t.Errorf("live sync added %d events to the manual ones", len(cloud.events)-sent)
	}
	checkPiCloud(t, cloud, "live after manual")
}

// Without its original a fork owns the copied entries; the original turning
// up later must not count them twice.
func TestPiSyncForkBeforeOriginal(t *testing.T) {
	home, cloud := piCloudEnv(t, "fork")
	syncPi(t)
	checkPiCloud(t, cloud, "fork alone")
	savePiSession(t, home, "original")
	syncPi(t)
	checkPiCloud(t, cloud, "then the original")
}

func TestPiSyncTranscripts(t *testing.T) {
	home, cloud := piCloudEnv(t, "original", "fork")
	image := strings.Repeat("iVBORw0KGgoAAAANSUhEUgAA", 60)
	writeTestFile(t, filepath.Join(home, ".pi", "agent", "sessions", "--work-demo--", "img.jsonl"),
		`{"type":"session","version":3,"id":"img","timestamp":"2026-12-24T00:00:00.000Z","cwd":"/work/demo"}
{"type":"custom_message","id":"m0","timestamp":"2026-12-24T00:00:01.000Z","customType":"promptconduit-memory","content":"SECRET MEMORY"}
{"type":"message","id":"m1","timestamp":"2026-12-24T00:00:02.000Z","message":{"role":"system","content":"SYSTEM PROMPT"}}
{"type":"message","id":"m2","timestamp":"2026-12-24T00:00:03.000Z","message":{"role":"user","content":[{"type":"text","text":"look"},{"type":"image","data":"`+image+`"}]}}
{"type":"mess`)
	syncPi(t)
	if len(cloud.transcripts) < 2 {
		t.Fatalf("transcripts: %d", len(cloud.transcripts))
	}
	owner := map[string]string{}
	for id, lines := range cloud.transcripts {
		if !strings.Contains(lines[0], `"type":"session"`) {
			t.Errorf("%s doesn't start with its header", id)
		}
		for _, l := range lines[1:] {
			if other := owner[l]; other != "" {
				t.Errorf("an entry is in both %s and %s", other, id)
			}
			owner[l] = id
		}
	}
	got := strings.Join(cloud.transcripts["img"], "\n")
	if !strings.Contains(got, "look") || len(cloud.transcripts["img"]) != 2 {
		t.Errorf("img transcript: %s", got)
	}
	for _, private := range []string{"SECRET MEMORY", "SYSTEM PROMPT", image} {
		if strings.Contains(got, private) {
			t.Errorf("uploaded %.20s…", private)
		}
	}
}

func TestPiSyncFailureIsSentAgain(t *testing.T) {
	_, cloud := piCloudEnv(t, "original")
	cloud.fail = true
	syncPi(t)
	if len(cloud.events)+len(cloud.transcripts) != 0 {
		t.Fatal("something was stored")
	}
	cloud.fail = false
	syncPi(t)
	checkPiCloud(t, cloud, "after the outage")
	if len(cloud.transcripts) != 1 {
		t.Errorf("transcripts: %d", len(cloud.transcripts))
	}
}

func TestPiSendsNothingWhenOff(t *testing.T) {
	for name, env := range map[string][2]string{
		"local-only": {client.EnvLocalOnly, "1"},
		"signed out": {"PROMPTCONDUIT_API_KEY", ""},
	} {
		t.Run(name, func(t *testing.T) {
			_, cloud := piCloudEnv(t)
			path := savePiSession(t, os.Getenv("HOME"), "original")
			t.Setenv(env[0], env[1])

			if err := runSync(syncCmd, []string{"pi"}); err == nil {
				t.Error("manual sync didn't refuse")
			}
			syncFile, syncAuto = path, true
			if err := runSync(syncCmd, []string{"pi"}); err != nil {
				t.Errorf("the extension's sync must stay quiet: %v", err)
			}
			if _, err := client.NewClient(client.LoadConfig(), "test").SendEvents(context.Background(), nil); err == nil {
				t.Error("SendEvents doesn't check")
			}
			if cloud.requests != 0 {
				t.Errorf("%d requests were made", cloud.requests)
			}
		})
	}
}

func TestPiAutoSyncDebounce(t *testing.T) {
	_, _ = piCloudEnv(t)
	path := savePiSession(t, os.Getenv("HOME"), "original")
	cfg, now := client.LoadConfig(), time.Now()
	if d, ok := piAutoSync(cfg, path, now); !ok || d > 2*time.Second {
		t.Errorf("first: %v %v", d, ok)
	}
	if d, ok := piAutoSync(cfg, path, now.Add(10*time.Second)); !ok || d < 30*time.Second {
		t.Errorf("second should wait for the minute: %v %v", d, ok)
	}
	if _, ok := piAutoSync(cfg, path, now.Add(20*time.Second)); ok {
		t.Error("third is covered by the second")
	}
	if _, ok := piAutoSync(cfg, filepath.Join(t.TempDir(), "gone.jsonl"), now); ok {
		t.Error("a missing file was accepted")
	}
}

func TestPiEventsBranchOnlyWhenFresh(t *testing.T) {
	home, _ := piCloudEnv(t)
	repo := filepath.Join(home, "demo")
	runGit(t, home, "init", "-q", "-b", "feat/x", repo)
	runGit(t, repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "x")
	now := time.Now().UTC()
	at := func(d time.Duration) string { return now.Add(d).Format("2006-01-02T15:04:05.000Z") }
	path := filepath.Join(home, ".pi", "agent", "sessions", "--demo--", "s.jsonl")
	writeTestFile(t, path, `{"type":"session","version":3,"id":"s","timestamp":"`+at(-48*time.Hour)+`","cwd":"`+repo+`"}
{"type":"message","id":"old","timestamp":"`+at(-48*time.Hour)+`","message":{"role":"user","content":"old"}}
{"type":"message","id":"new","timestamp":"`+at(-time.Minute)+`","message":{"role":"user","content":"new"}}
`)
	parser, err := getParser("pi")
	if err != nil {
		t.Fatal(err)
	}
	conv, err := parser.ParseFile(path)
	if err != nil {
		t.Fatal(err)
	}
	table, _ := cost.LoadPriceTable()
	events, prompts, err := piEvents(conv, table, now)
	if err != nil || prompts != 2 || len(events) != 2 {
		t.Fatalf("%d events, %d prompts, %v", len(events), prompts, err)
	}
	for i, branch := range []string{"", "feat/x"} {
		var vcs struct{ Repo, Branch string }
		_ = json.Unmarshal(events[i].Enrichments["vcs"], &vcs)
		if vcs.Repo != "demo" || vcs.Branch != branch {
			t.Errorf("event %d: %+v, want branch %q", i, vcs, branch)
		}
	}
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// Keys pasted into a prompt or printed by a tool are masked in everything sent.
func TestPiSyncMasksSecrets(t *testing.T) {
	_, cloud := piCloudEnv(t)
	secret := "ghp_" + strings.Repeat("a1B2", 9)
	path := savePiSession(t, os.Getenv("HOME"), "original")
	data := readTestFile(t, path)
	var prompts []string
	for _, line := range strings.Split(strings.TrimSpace(data), "\n") {
		if strings.Contains(line, `"role":"user"`) {
			line = strings.Replace(line, `"text":"`, `"text":"`+secret+` `, 1)
			prompts = append(prompts, line)
		}
	}
	if len(prompts) == 0 || !strings.Contains(prompts[0], secret) {
		t.Fatalf("no prompt carries the key: %v", prompts)
	}
	first := strings.SplitN(data, "\n", 2)[0]
	writeTestFile(t, path, first+"\n"+strings.Join(prompts, "\n")+"\n")
	syncPi(t)
	sent, _ := json.Marshal([]interface{}{cloud.events, cloud.transcripts})
	if len(cloud.events) == 0 || len(cloud.transcripts) == 0 {
		t.Fatal("nothing was sent")
	}
	if strings.Contains(string(sent), secret) || !strings.Contains(string(sent), "REDACTED") {
		t.Errorf("the key was sent as typed: %s", sent)
	}
}
