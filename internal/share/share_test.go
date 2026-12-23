package share

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/promptconduit/cli/internal/eventlog"
)

// Fake credentials are joined at run time so secret scanners skip this file.
func fake(parts ...string) string { return strings.Join(parts, "") }

func TestRedact(t *testing.T) {
	home := filepath.FromSlash("/Users/ada")
	root := "/Users/ada/code/chat"
	random := fake("qT7xLm2Vb9", "KpR4sWz8Yc", "H3nJ6dFgA1eUw5")
	cases := []struct{ name, in, want string }{
		{"anthropic key", "use " + fake("sk-", "ant-api03-abcdefghijklmnop"), "use [redacted:token]"},
		{"github token", fake("ghp", "_abcdefghijklmnopqrstuvwxyz0123456789"), "[redacted:token]"},
		{"aws key id", fake("AKIA", "IOSFODNN7ABCDEFG"), "[redacted:token]"},
		{"stripe", fake("sk_", "live_abcdefghij0123"), "[redacted:token]"},
		{"env line", "DB_PASSWORD=hunter2", "DB_PASSWORD=[redacted:secret_value]"},
		{"quoted value", `apiKey: "abc123def"`, `apiKey: "[redacted:secret_value]"`},
		{"json in json", `{\"api_key\": \"abc123def\"}`, `{\"api_key\": \"[redacted:secret_value]\"}`},
		{"flag", "mysql --password hunter2 -u root", "mysql --password [redacted:secret_value] -u root"},
		{"bearer", "Authorization: Bearer abc123def456ghi", "Authorization: Bearer [redacted:token]"},
		{"url login", "postgres://app:s3cr3t@db.internal/x", "postgres://app:[redacted:url_credentials]@db.internal/x"},
		{"random run", "key " + random, "key [redacted:possible_secret]"},
		{"cut off private key", "-----BEGIN RSA PRIVATE KEY-----\nMIIE", "[redacted:private_key]"},
		{"email", "mail ada@lovelace.dev", "mail [redacted:email]"},
		{"custom word", "for ACME corp", "for [redacted:your_words] corp"},
		{"project path", "/Users/ada/code/chat/src/a.ts", "./src/a.ts"},
		{"sibling path", "/Users/ada/code/chat-two/a.ts", "~/code/chat-two/a.ts"},
		{"home path", "/Users/ada/.zshrc", "~/.zshrc"},
		{"someone else's home", "/home/grace/x", "~/x"},
		{"windows home", `C:\Users\Grace\x`, `~\x`},
		{"encoded path", "projects/-Users-ada-code-chat/x", "projects/-~-code-chat/x"},

		{"ls owner", "-rw-r--r--@ 1 adalove  staff  14708 Dec  2 a.ts", "-rw-r--r--@ 1 user  staff  14708 Dec  2 a.ts"},

		{"env lookup stays", "const token = process.env.API_TOKEN", "const token = process.env.API_TOKEN"},
		{"type stays", "password: string;", "password: string;"},
		{"function call stays", "token = getToken(user)", "token = getToken(user)"},
		{"prose stays", "the token expired, so the secret was rotated", "the token expired, so the secret was rotated"},
		{"count stays", "max_tokens: 4096", "max_tokens: 4096"},
		{"git hash stays", "9b1c2d3e4f5a6b7c8d9e0f1a2b3c4d5e6f7a8b9c", "9b1c2d3e4f5a6b7c8d9e0f1a2b3c4d5e6f7a8b9c"},
		{"uuid stays", "3f2504e0-4f89-41d3-9a0c-0305e82c3301", "3f2504e0-4f89-41d3-9a0c-0305e82c3301"},
		{"git remote stays", "git@github.com:ada/chat.git", "git@github.com:ada/chat.git"},
		{"home folder stays", "src/app/home/page.tsx", "src/app/home/page.tsx"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := NewRedactor(home, []string{root}, []string{"acme"})
			if got := r.String(c.in); got != c.want {
				t.Errorf("\n got %q\nwant %q", got, c.want)
			}
			if again := r.String(c.want); again != c.want {
				t.Errorf("not stable when run twice: %q", again)
			}
		})
	}
}

func TestSensitivePaths(t *testing.T) {
	for p, want := range map[string]bool{
		".env": true, "/x/.env.local": true, "prod.env": true, "id_ed25519": true, "a/server.pem": true,
		".dev.vars": true, "credentials.json": true, "x.tfvars": true, "service-account.json": true,
		".env.example": false, "env.ts": false, "keyboard.ts": false, "secrets.go": false, "monkey": false,
	} {
		if got := isSensitivePath(p); got != want {
			t.Errorf("isSensitivePath(%q) = %v", p, got)
		}
	}
	for cmd, want := range map[string]bool{
		"cat .env": true, "cp .env.example .env": true, "source ./config/prod.env && run": true,
		"cat ~/.ssh/id_rsa": true, "npm test": false, "cat .env.example": false, "echo credentials": false,
	} {
		if got := touchesSensitivePath(cmd); got != want {
			t.Errorf("touchesSensitivePath(%q) = %v", cmd, got)
		}
	}
}

// project is a fake home directory holding one project's transcripts.
type project struct {
	t         *testing.T
	home, dir string
}

func newProject(t *testing.T) *project {
	home := t.TempDir()
	if real, err := filepath.EvalSymlinks(home); err == nil {
		home = real
	}
	dir := filepath.Join(home, "code", "chat")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return &project{t, home, dir}
}

func (p *project) write(path string, lines ...string) {
	p.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		p.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		p.t.Fatal(err)
	}
}

func (p *project) claude(cwd, id string, lines ...string) {
	p.write(filepath.Join(p.home, ".claude", "projects", encodePath(cwd), id+".jsonl"), lines...)
}

func (p *project) build(o Options) *Doc {
	p.t.Helper()
	d, err := p.tryBuild(o)
	if err != nil {
		p.t.Fatal(err)
	}
	return d
}

func (p *project) tryBuild(o Options) (*Doc, error) {
	o.Home, o.Now = p.home, time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	if o.Dir == "" {
		o.Dir = p.dir
	}
	return Build(o)
}

func js(v interface{}) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

type m = map[string]interface{}

func line(kind, uuid, cwd, at string, content interface{}, extra m) string {
	rec := m{"type": kind, "uuid": uuid, "cwd": cwd, "timestamp": at, "message": m{"model": "claude-opus-5-6", "content": content}}
	for k, v := range extra {
		rec[k] = v
	}
	return js(rec)
}

func call(id, name string, input m) []m {
	return []m{{"type": "tool_use", "id": id, "name": name, "input": input}}
}

func result(id, out string) []m {
	return []m{{"type": "tool_result", "tool_use_id": id, "content": out}}
}

func text(s string) []m { return []m{{"type": "text", "text": s}} }

func prompts(d *Doc) string {
	var out []string
	for _, s := range d.Sessions {
		for _, t := range s.Turns {
			if t.Prompt != "" {
				out = append(out, t.Prompt)
			}
		}
	}
	return strings.Join(out, "|")
}

func TestBuildClaude(t *testing.T) {
	p := newProject(t)
	at := func(s string) string { return "2026-12-20T10:" + s + ":00Z" }
	p.claude(p.dir, "aaaa", js(m{"type": "mode"}),
		line("user", "1", p.dir, at("00"), "Build a chat app", nil),
		line("assistant", "2", p.dir, at("01"), text("On it."), nil),
		line("assistant", "3", p.dir, at("02"), call("c1", "Bash", m{"command": "npm test", "description": "Run tests"}), nil),
		line("user", "4", p.dir, at("03"), result("c1", "ok 12"), nil),
		line("assistant", "5", p.dir, at("04"), call("c2", "Read", m{"file_path": p.dir + "/.env"}), nil),
		line("user", "6", p.dir, at("05"), result("c2", "PLAIN=visible"), nil),
		line("assistant", "7", p.dir, at("06"), call("c3", "Write", m{"file_path": p.home + "/other/notes.md", "content": "unrelated work"}), nil),
		line("assistant", "8", p.dir, at("07"), call("c4", "Edit", m{"file_path": p.dir + "/a.ts", "old_string": "a", "new_string": "b"}), nil),
		line("user", "9", p.dir, at("08"), "skill text", m{"isMeta": true}),
		line("user", "10", p.dir, at("09"), "a background task ended", m{"origin": m{"kind": "task-notification"}}),
		line("user", "11", p.dir, at("10"), "subagent prompt", m{"isSidechain": true}),
		line("user", "12", p.dir, at("11"), "<command-name>/review</command-name><command-args>now</command-args>", nil),
		js(m{"type": "attachment", "uuid": "13", "cwd": p.dir, "timestamp": at("12"), "attachment": m{"type": "queued_command", "commandMode": "prompt", "prompt": "also add tests"}}),
		line("user", "14", p.dir, at("13"), text("[Request interrupted by user]"), nil),
	)

	d := p.build(Options{RepoURL: "git@github.com:ada/chat.git"})
	if got := prompts(d); got != "Build a chat app|/review now|also add tests" {
		t.Errorf("prompts: %s", got)
	}
	if d.Title != "chat" || d.RepoURL != "https://github.com/ada/chat" {
		t.Errorf("title %q, repo %q", d.Title, d.RepoURL)
	}
	raw := js(d)
	for _, leak := range []string{p.home, "ok 12", "PLAIN", "unrelated work", "subagent", "skill text", "background task", "aaaa"} {
		if strings.Contains(raw, leak) {
			t.Errorf("%q must not be in the document", leak)
		}
	}
	if s := d.Stats(); s.Prompts != 3 || s.ToolCalls != 4 || s.FilesChanged != 2 || s.Withheld != 2 {
		t.Errorf("stats: %+v", s)
	}

	withOut := js(p.build(Options{Outputs: true}))
	if !strings.Contains(withOut, "ok 12") || strings.Contains(withOut, "PLAIN") {
		t.Error("--outputs must add output, except for credential files")
	}
}

func TestHideKeepsNumbersAndLeavesAGap(t *testing.T) {
	p := newProject(t)
	p.claude(p.dir, "a",
		line("user", "1", p.dir, "2026-12-20T10:00:00Z", "one", nil),
		line("user", "2", p.dir, "2026-12-20T10:01:00Z", "embarrassing", nil),
		line("assistant", "3", p.dir, "2026-12-20T10:02:00Z", text("about the embarrassing thing"), nil),
		line("user", "4", p.dir, "2026-12-20T10:03:00Z", "three", nil))
	d := p.build(Options{Hide: []int{2}})
	if strings.Contains(js(d), "embarrassing") {
		t.Error("hidden prompt or its reply is in the document")
	}
	turns := d.Sessions[0].Turns
	if !turns[1].Hidden || turns[1].N != 2 || turns[2].N != 3 {
		t.Errorf("turns: %+v", turns)
	}
	if _, err := p.tryBuild(Options{Hide: []int{9}}); err == nil {
		t.Error("hiding a prompt that isn't there must fail, not pass quietly")
	}
}

func TestOnlyThisProject(t *testing.T) {
	p := newProject(t)
	sub := filepath.Join(p.dir, "web")
	p.claude(p.dir, "a", line("user", "1", p.dir, "2026-12-20T10:00:00Z", "mine", nil))
	p.claude(sub, "b", line("user", "2", sub, "2026-12-20T11:00:00Z", "mine below", nil))
	p.claude(p.dir+"-two", "c", line("user", "3", p.dir+"-two", "2026-12-20T12:00:00Z", "a neighbour", nil))
	p.claude(p.home, "d", line("user", "4", p.home, "2026-12-20T12:00:00Z", "the parent", nil))
	if got := prompts(p.build(Options{})); got != "mine|mine below" {
		t.Errorf("prompts: %s", got)
	}
	if _, err := p.tryBuild(Options{Dir: filepath.Join(p.home, "empty")}); !errors.Is(err, ErrNoSessions) {
		t.Errorf("err = %v", err)
	}
	if got := prompts(p.build(Options{Sessions: []string{"b"}})); got != "mine below" {
		t.Errorf("--session: %s", got)
	}
	if got := prompts(p.build(Options{Since: time.Date(2026, 12, 20, 10, 30, 0, 0, time.UTC)})); got != "mine below" {
		t.Errorf("--since: %s", got)
	}
}

func TestForkIsNotCountedTwice(t *testing.T) {
	p := newProject(t)
	first := line("user", "1", p.dir, "2026-12-20T10:00:00Z", "start", nil)
	p.claude(p.dir, "z", first, line("user", "2", p.dir, "2026-12-20T10:01:00Z", "path A", nil))
	p.claude(p.dir, "a", first, line("user", "3", p.dir, "2026-12-20T10:05:00Z", "path B", nil))
	if got := prompts(p.build(Options{})); got != "start|path A|path B" {
		t.Errorf("prompts: %s", got)
	}
}

func TestBuildCursor(t *testing.T) {
	p := newProject(t)
	dir := filepath.Join(p.home, ".cursor", "projects", strings.Trim(encodePath(p.dir), "-"), "agent-transcripts")
	p.write(filepath.Join(dir, "x", "x.jsonl"),
		js(m{"role": "user", "message": m{"content": text("<timestamp>Tuesday, Jul 21, 2026, 1:22 AM (UTC-4)</timestamp>\n<user_query>\nAdd login\n</user_query>")}}),
		js(m{"role": "assistant", "message": m{"content": append(text("Adding it.\n\n[REDACTED]"), call("", "StrReplace", m{"path": p.dir + "/a.ts", "old_string": "x", "new_string": "y"})...)}}))
	d := p.build(Options{})
	ses := d.Sessions[0]
	if ses.Tool != "cursor" || ses.StartedAt != "2026-07-21T05:22:00Z" || prompts(d) != "Add login" {
		t.Errorf("session: %+v", ses)
	}
	steps := ses.Turns[0].Steps
	if len(steps) != 2 || steps[0].Text != "Adding it." || steps[1].Kind != "edit" || steps[1].Label != "./a.ts" {
		t.Errorf("steps: %+v", steps)
	}
}

func TestSecretAcrossTheCutIsStillMasked(t *testing.T) {
	p := newProject(t)
	key := fake("ghp", "_abcdefghijklmnopqrstuvwxyz0123456789")
	p.claude(p.dir, "a", line("user", "1", p.dir, "2026-12-20T10:00:00Z", strings.Repeat("x ", maxPrompt/2-5)+key, nil))
	if strings.Contains(js(p.build(Options{})), "abcdefghij") {
		t.Error("part of a key survived the cut")
	}
}

func TestApplyPatchOnACredentialFileIsWithheld(t *testing.T) {
	st := toolStep("ApplyPatch", json.RawMessage(js("*** Begin Patch\n*** Update File: a.ts\n+x\n*** Update File: .env\n+KEY")), "/x")
	if !st.sensitive || st.Label != "a.ts" {
		t.Errorf("step: %+v", st)
	}
	if grep := toolStep("Grep", json.RawMessage(js(m{"pattern": "KEY", "path": ".env"})), "/x"); !grep.sensitive {
		t.Error("a search inside .env must count as reading it")
	}
}

func TestCleanRepoURL(t *testing.T) {
	for in, want := range map[string]string{
		"git@github.com:ada/chat.git":                       "https://github.com/ada/chat",
		"ssh://git@github.com/ada/chat.git":                 "https://github.com/ada/chat",
		"https://ada:" + "tok@github.com/ada/chat.git":      "https://github.com/ada/chat",
		"/Users/ada/bare.git":                               "",
		"http://insecure.test/x":                            "",
		"javascript:alert(1)":                               "",
		`https://github.com/a"onclick="x`:                   "",
		"https://github.com/ada/chat?access_token=whatever": "",
	} {
		if got := cleanRepoURL(in); got != want {
			t.Errorf("cleanRepoURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRenderCannotBeBrokenOutOf(t *testing.T) {
	d := &Doc{Schema: Schema, Title: `</title><script>alert(1)</script> __SHARE_DATA__`, Sessions: []Session{{Tool: "cursor",
		Turns: []Turn{{N: 1, Prompt: "</script><script>alert(2)</script> __SHARE_TITLE__ $&"}}}}}
	page, err := Render(d)
	if err != nil {
		t.Fatal(err)
	}
	s := string(page)
	if strings.Contains(s, "alert(1)</script>") || strings.Contains(s, "alert(2)</script>") {
		t.Error("document text became markup")
	}
	if !strings.Contains(s, `<script type="application/json" id="data">{`) || strings.Count(s, "<title>") != 1 {
		t.Error("slots not filled")
	}
}

func TestDraftRoundTrip(t *testing.T) {
	eventlog.SetDirForTest(t.TempDir())
	t.Cleanup(func() { eventlog.SetDirForTest("") })
	d := &Doc{Schema: Schema, Title: "x"}
	dr, err := SaveDraft(d)
	if err != nil {
		t.Fatal(err)
	}
	onDisk, err := os.ReadFile(dr.JSONPath)
	if err != nil {
		t.Fatal(err)
	}
	raw, _, err := LoadDraft(dr.ID)
	if err != nil || string(raw) != string(onDisk) {
		t.Errorf("published bytes differ from the draft: %v", err)
	}
	for _, id := range []string{"../../etc/passwd", "", "000000000000"} {
		if _, _, err := LoadDraft(id); err == nil {
			t.Errorf("LoadDraft(%q) must fail", id)
		}
	}
	old := time.Now().Add(-8 * 24 * time.Hour)
	_ = os.Chtimes(dr.HTMLPath, old, old)
	if _, err := SaveDraft(d); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dr.HTMLPath); !os.IsNotExist(err) {
		t.Error("a draft older than a week must be cleaned up")
	}
	d.Note = strings.Repeat("x", MaxDocBytes)
	if _, err := SaveDraft(d); err == nil {
		t.Error("a document over the limit must be refused before upload")
	}
}

func TestMarkdown(t *testing.T) {
	d := &Doc{Title: "chat", Sessions: []Session{{Tool: "claude-code", StartedAt: "2026-12-20T10:00:00Z", Turns: []Turn{
		{N: 1, Prompt: "one\n\n# two", Steps: []Step{{Type: StepText, Text: "ok"}, {Type: StepTool, Name: "Bash", Kind: "shell", Label: "echo `x`", Body: "echo `x`", Output: "```\nhi"}}},
		{N: 2, Hidden: true}}}}}
	got := string(Markdown(d))
	for _, want := range []string{"### Prompt 1\n\n> one\n>\n> # two\n\nok\n\n- Bash `` echo `x` ``\n", "  ````\n  ```\n  hi\n  ````", "### Prompt 2\n\n_The author hid"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}
