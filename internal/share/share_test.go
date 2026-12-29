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
	"github.com/promptconduit/cli/internal/sessions"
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
		{"github refresh token", fake("ghr", "_abcdefghijklmnopqrstuvwxyz0123456789"), "[redacted:token]"},
		{"github fine-grained token", fake("github", "_pat_11ABCDEFG0abcdefghijkl_mnopqrstuvwxyz0123456789"), "[redacted:token]"},
		{"github installation token", fake("ghs", "_123456_eyJabcdefghijkl.eyJabcdefghijkl.abcd-efgh_ijkl"), "[redacted:token]"},
		{"aws key id", fake("AKIA", "IOSFODNN7ABCDEFG"), "[redacted:token]"},
		{"coloured token", "\x1b[1;32m" + fake("glpat", "-abcdefghij0123456789") + "\x1b[0m", "\x1b[1;32m[redacted:token]\x1b[0m"},
		{"coloured token in json", `\u001b[32m` + fake("AKIA", "IOSFODNN7ABCDEFG") + `\u001b[0m\n` + fake("ghp", "_abcdefghijklmnopqrstuvwxyz0123456789"), `\u001b[32m[redacted:token]\u001b[0m\n[redacted:token]`},
		{"coloured word stays", "\x1b[32mtask-abcdefghijklmnopqrstu\x1b[0m", "\x1b[32mtask-abcdefghijklmnopqrstu\x1b[0m"},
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

		{"env pass", "DB_PASS=hunter2secret", "DB_PASS=[redacted:secret_value]"},
		{"env pwd", "MYSQL_PWD=hunter2secret", "MYSQL_PWD=[redacted:secret_value]"},
		{"env quoted pass", `SMTP_PASS="p w"`, `SMTP_PASS="[redacted:secret_value]"`},
		{"master key", "RAILS_MASTER_KEY=0123456789abcdef0123456789abcdef", "RAILS_MASTER_KEY=[redacted:secret_value]"},
		{"signing key", "WEBHOOK_SIGNING_KEY=abc", "WEBHOOK_SIGNING_KEY=[redacted:secret_value]"},
		{"azure", "AccountName=x;AccountKey=ab12cd34ef56/gh78==;EndpointSuffix=y", "AccountName=x;AccountKey=[redacted:secret_value];EndpointSuffix=y"},
		{"quoted with spaces", `GMAIL_APP_PASSWORD="abcd efgh ijkl mnop"`, `GMAIL_APP_PASSWORD="[redacted:secret_value]"`},
		{"unquoted app password", "GMAIL_APP_PASSWORD=abcd efgh ijkl mnop", "GMAIL_APP_PASSWORD=[redacted:secret_value]"},
		{"env with punctuation", "DB_PASSWORD=abcd,efgh;ijkl", "DB_PASSWORD=[redacted:secret_value]"},
		{"env then command", "API_TOKEN=abc123 npm start", "API_TOKEN=[redacted:secret_value] npm start"},
		{"yaml word", "password: correcthorse", "password: [redacted:secret_value]"},
		{"yaml short", "password: hunter2", "password: [redacted:secret_value]"},
		{"yaml dotted", "password: Sup.er1secret", "password: [redacted:secret_value]"},
		{"camel case", `dbPass: "horse"`, `dbPass: "[redacted:secret_value]"`},
		{"looks like a variable", "DB_PASSWORD=$ecret123!", "DB_PASSWORD=[redacted:secret_value]"},
		{"starts like an example", "DB_PASSWORD=Example2024!", "DB_PASSWORD=[redacted:secret_value]"},
		{"starts like your", "API_KEY=yourstruly99", "API_KEY=[redacted:secret_value]"},
		{"escaped newline", `{"content":"A=1\nDB_PASSWORD=correcthorse\nB=2"}`, `{"content":"A=1\nDB_PASSWORD=[redacted:secret_value]\nB=2"}`},
		{"escaped quote in value", `password = "ab\"cd efg"`, `password = "[redacted:secret_value]"`},
		{"slash in db url", "postgres://app:pa/ss9word@db.host/x", "postgres://app:[redacted:url_credentials]@db.host/x"},
		{"at sign in url", "https://app:p@ss@host.test/x", "https://app:[redacted:url_credentials]@host.test/x"},
		{"token as url user", "https://" + fake("a1b2c3d4", "e5f6a7b8c9d0") + "@github.com/x", "https://[redacted:url_credentials]@github.com/x"},
		{"curl user", "curl -u admin:S3cretPass99 https://x.test", "curl -u admin:[redacted:secret_value] https://x.test"},
		{"mysql -p", "mysql -u root -pS3cretPass99 db", "mysql -u root -p[redacted:secret_value] db"},
		{"quoted flag", `x --password "S3cret pass" y`, `x --password "[redacted:secret_value]" y`},
		{"token scheme", "Authorization: Token 0123456789abcdef", "Authorization: Token [redacted:token]"},
		{"cookie", "Cookie: session=abcdef; theme=dark", "Cookie: [redacted:token]"},
		{"supabase", fake("sbp", "_0123456789abcdef0123456789abcdef01234567"), "[redacted:token]"},
		{"neon", fake("npg", "_aB3dE5fG7hJ9"), "[redacted:token]"},
		{"google oauth", fake("GOCSPX", "-aB3dE5fG7hJ9kL1mN3pQ5rS7"), "[redacted:token]"},
		{"random with slashes", fake("wJa7rX/tnFEM9/K7MDENG/bPxRf1/", "CYzQp4kLw8Tv"), "[redacted:possible_secret]"},
		{"any key name", `cacheKey: "a1b2c3d4e5f6a7b8c9d0e1"`, `cacheKey: "[redacted:possible_secret]"`},
		{"ps owner", "ada      812  0.0 node", "user      812  0.0 node"},
		{"lsof owner", "node  812 ada   21u IPv4", "node  812 user   21u IPv4"},
		{"encoded folder stays", "/tmp/claude-501/-~-Documents-GitHub-ada-chat-com/0a1b2c3d-1111-4222-8333-444455556666/tasks/b9tncc12", "/tmp/claude-501/-~-Documents-GitHub-ada-chat-com/0a1b2c3d-1111-4222-8333-444455556666/tasks/b9tncc12"},
		{"k8s", "- name: DB_PASSWORD\n  value: Hunter22pass", "- name: DB_PASSWORD\n  value: [redacted:secret_value]"},
		{"ecs", "{\"name\":\"DB_PASSWORD\",\"value\":\"Hunter22pass\"}", "{\"name\":\"DB_PASSWORD\",\"value\":\"[redacted:secret_value]\"}"},
		{"terraform default", "variable \"db_password\" {\n  default = \"Hunter22pass\"\n}", "variable \"db_password\" {\n  default = \"[redacted:secret_value]\"\n}"},
		{"index", "os.environ[\"API_KEY\"]=\"abc123def\"", "os.environ[\"API_KEY\"]=\"[redacted:secret_value]\""},
		{"header index", "headers[\"X-Api-Key\"] = \"abc123def\"", "headers[\"X-Api-Key\"] = \"[redacted:secret_value]\""},
		{"fallback", "process.env.JWT_SECRET || \"hardcoded-secret-9\"", "process.env.JWT_SECRET || \"[redacted:secret_value]\""},
		{"sql", "CREATE USER a WITH PASSWORD 'hunter2pass'", "CREATE USER a WITH PASSWORD '[redacted:secret_value]'"},
		{"spaced name", "API key: abc123def456", "API key: [redacted:secret_value]"},
		{"bold name", "**Password:** hunter2pass", "**Password:** [redacted:secret_value]"},
		{"prose value", "my password is hunter2pass", "my password is [redacted:secret_value]"},
		{"docker login", "docker login -u ada -p hunter2pass", "docker login -u ada -p [redacted:secret_value]"},
		{"gh secret", "gh secret set DB_PASSWORD --body hunter2pass", "gh secret set DB_PASSWORD --body [redacted:secret_value]"},
		{"curl -su", "curl -su ada:hunter2pass https://x.test", "curl -su ada:[redacted:secret_value] https://x.test"},
		{"piped secret", "echo hunter2pass | wrangler secret put X", "echo [redacted:secret_value] | wrangler secret put X"},
		{"Dockerfile", "ENV JWT_SECRET supersecretvalue99", "ENV JWT_SECRET [redacted:secret_value]"},
		{"env bracket", "DB_PASSWORD=x9(Kp2vQ!m", "DB_PASSWORD=[redacted:secret_value]"},
		{"env secret word", "JWT_SECRET=supersecret", "JWT_SECRET=[redacted:secret_value]"},
		{"env dotted words", "DB_PASSWORD=monkey.banana", "DB_PASSWORD=[redacted:secret_value]"},
		{"connection string", "Password=horsebattery;Database=y", "Password=[redacted:secret_value];Database=y"},
		{"query string", "?user=a&password=horsebattery&x=y", "?user=a&password=[redacted:secret_value]&x=y"},
		{"header flag", "-H 'x-api-key: abcdefghij'", "-H 'x-api-key: [redacted:secret_value]'"},
		{"deep escapes", "{\\\\\"password\\\\\":\\\\\"hunter2pass\\\\\"}", "{\\\\\"password\\\\\":\\\\\"[redacted:secret_value]\\\\\"}"},
		{"yaml block", "password: |\n  hunter2pass", "password: |\n  [redacted:secret_value]"},
		{"stays: href=\"/home/about\"", "href=\"/home/about\"", "href=\"/home/about\""},
		{"stays: src/Users/list.tsx", "src/Users/list.tsx", "src/Users/list.tsx"},
		{"stays: logo@2x.png", "logo@2x.png", "logo@2x.png"},
		{"stays: input_tokens: 12345678", "input_tokens: 12345678", "input_tokens: 12345678"},
		{"stays: TOKEN_EXPIRY=3600", "TOKEN_EXPIRY=3600", "TOKEN_EXPIRY=3600"},
		{"stays: tokenizer: \"cl100k_base\"", "tokenizer: \"cl100k_base\"", "tokenizer: \"cl100k_base\""},
		{"stays: type Token = 'access'", "type Token = 'access'", "type Token = 'access'"},
		{"stays: password: \"Password must be 8 characters\"", "password: \"Password must be 8 characters\"", "password: \"Password must be 8 characters\""},
		{"stays: docker run -u node:node app", "docker run -u node:node app", "docker run -u node:node app"},
		{"stays: sort -u a:b", "sort -u a:b", "sort -u a:b"},
		{"stays: API_KEY = os.environ[\"API_KEY\"]", "API_KEY = os.environ[\"API_KEY\"]", "API_KEY = os.environ[\"API_KEY\"]"},
		{"stays: API_KEY=settings.API_KEY", "API_KEY=settings.API_KEY", "API_KEY=settings.API_KEY"},
		{"stays: TOKEN=$(gcloud auth print-access-token)", "TOKEN=$(gcloud auth print-access-token)", "TOKEN=$(gcloud auth print-access-token)"},
		{"stays: TOKEN=$1", "TOKEN=$1", "TOKEN=$1"},
		{"stays: if (password === confirmation) {", "if (password === confirmation) {", "if (password === confirmation) {"},
		{"stays: const token = params.token || null", "const token = params.token || null", "const token = params.token || null"},
		{"stays: The password is 12 characters", "The password is 12 characters", "The password is 12 characters"},
		{"stays: passwordField: \"main-form\"", "passwordField: \"main-form\"", "passwordField: \"main-form\""},
		{"docker ids stay", "docker run -u 1000:1000 app", "docker run -u 1000:1000 app"},
		{"pwd stays", "PWD=/srv/app", "PWD=/srv/app"},
		{"variable stays", "DB_PASSWORD=$DB_PASSWORD npm test", "DB_PASSWORD=$DB_PASSWORD npm test"},
		{"template stays", "Authorization: `Bearer ${token}`", "Authorization: `Bearer ${token}`"},
		{"member stays", "password: req.body.password,", "password: req.body.password,"},
		{"code variable stays", "{ password: value, token: next }", "{ password: value, token: next }"},
		{"renamed variable stays", "const password = newPassword", "const password = newPassword"},
		{"prose with colon stays", "Password: choose something long", "Password: choose something long"},
		{"tests passed stays", "passed: 12, bypass: true", "passed: 12, bypass: true"},
		{"filler stays", "API_KEY=your-key-here", "API_KEY=your-key-here"},
		{"long path stays", "app/marketing/src/components/DocsShell/Page123/index", "app/marketing/src/components/DocsShell/Page123/index"},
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

func TestWordsDoNotGetInTheWay(t *testing.T) {
	r := NewRedactor("/Users/scottsmith", nil, []string{"scott", "acme", "token"})
	for in, want := range map[string]string{
		"/Users/scottsmith/x":                         "~/x",
		"/Users/scottother/x":                         "~/x",
		"-Users-scottsmith-code":                      "-~-code",
		"key " + fake("sk-", "ant-acme-abcdefghijkl"): "key [redacted:token]",
		"Acme token":                                  "[redacted:your_words] [redacted:your_words]",
	} {
		if got := r.String(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
	d := &Doc{Sessions: []Session{{Tool: "cursor", Turns: []Turn{{N: 1, Steps: []Step{{Type: StepText, Kind: "shell"}}}}}}}
	NewRedactor("", nil, []string{"cursor", "text", "shell"}).Apply(d)
	if s := d.Sessions[0]; s.Tool != "cursor" || s.Turns[0].Steps[0].Type != StepText || s.Turns[0].Steps[0].Kind != "shell" {
		t.Errorf("a word changed the document's structure: %+v", s)
	}
}

func TestSensitivePaths(t *testing.T) {
	for p, want := range map[string]bool{
		".env": true, "/x/.env.local": true, "prod.env": true, "id_ed25519": true, "a/server.pem": true,
		".dev.vars": true, "credentials.json": true, "x.tfvars": true, "service-account.json": true,
		".envrc": true, ".env-prod": true, "/h/.kube/config": true, "auth.json": true, "/h/.aws/config": true, "/h/.ssh/work": true,
		"id_rsa.pub": false, ".env.example": false, "env.ts": false, "keyboard.ts": false, "secrets.go": false, "monkey": false,
	} {
		if got := isSensitivePath(p); got != want {
			t.Errorf("isSensitivePath(%q) = %v", p, got)
		}
	}
	for cmd, want := range map[string]bool{
		"cat .env": true, "cp .env.example .env": true, "source ./config/prod.env && run": true,
		"cat ~/.ssh/id_rsa": true, "env | sort": true, "gh auth token": true, "kubectl get secret db -o yaml": true, "NODE_ENV=x env FOO=1 npm test": false,
		"npm test": false, "cat .env.example": false, "echo credentials": false,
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
	p.write(filepath.Join(p.home, ".claude", "projects", sessions.EncodeProjectPath(cwd), id+".jsonl"), lines...)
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

func TestFolderOfProjectsIsRefused(t *testing.T) {
	p := newProject(t)
	code := filepath.Dir(p.dir)
	other := filepath.Join(code, "client")
	for i, d := range []string{p.dir, other} {
		if err := os.MkdirAll(filepath.Join(d, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		p.claude(d, string(rune('a'+i)), line("user", js(i), d, "2026-12-20T10:00:00Z", "in "+filepath.Base(d), nil))
	}
	if _, err := p.tryBuild(Options{Dir: code}); err == nil || !strings.Contains(err.Error(), "chat, client") {
		t.Errorf("err = %v", err)
	}
	if got := prompts(p.build(Options{Dir: code, Sessions: []string{"a"}})); got != "in chat" {
		t.Errorf("picked session: %s", got)
	}
}

func TestWorkInAnotherDirectoryStaysOut(t *testing.T) {
	p := newProject(t)
	at := "2026-12-20T10:00:00Z"
	sh := func(n, cmd string) []string {
		return []string{line("assistant", "c"+n, p.dir, at, call(n, "Bash", m{"command": cmd, "description": "For client Initech"}), nil),
			line("user", "r"+n, p.dir, at, result(n, "OUT"+n), nil)}
	}
	lines := []string{line("user", "1", p.dir, at, "mine", nil)}
	for i, cmd := range []string{"npm test", "cat /other/client/notes.txt", "cat ~/notes", "ls ../sibling", "ls /usr/lib", "cat " + p.dir + "/a"} {
		lines = append(lines, sh(js(i), cmd)...)
	}
	lines = append(lines, line("user", "2", "/other/client", at, "client secret plan", nil),
		line("assistant", "3", "/other/client", at, text("client reply"), nil),
		line("user", "4", p.dir, at, "back", nil))
	p.claude(p.dir, "a", lines...)
	d := p.build(Options{Outputs: true})
	raw := js(d)
	for _, leak := range []string{"client secret", "client reply", "OUT1", "OUT2", "OUT3", "Initech"} {
		if strings.Contains(raw, leak) {
			t.Errorf("%q must not be in the document", leak)
		}
	}
	for _, keep := range []string{"OUT0", "OUT4", "OUT5", "back"} {
		if !strings.Contains(raw, keep) {
			t.Errorf("%q is missing", keep)
		}
	}
	if s := d.Stats(); s.OutsidePrompts != 1 || s.HiddenPrompts != 1 {
		t.Errorf("stats: %+v", s)
	}
}

func TestUnknownToolsFollowTheFileRules(t *testing.T) {
	p := newProject(t)
	at := "2026-12-20T10:00:00Z"
	write := func(id, path, content string) string {
		return line("assistant", id, p.dir, at, call(id, "mcp__fs__write_file", m{"path": path, "content": content}), nil)
	}
	p.claude(p.dir, "a", line("user", "1", p.dir, at, "go", nil),
		write("2", p.dir+"/.env", "A=1\nPLAIN=envfile"),
		write("3", "/other/client/x", "outsidework"),
		write("4", p.dir+"/a.yml", "A=1\nDB_PASSWORD=correcthorse\nB=kept"))
	raw := js(p.build(Options{}))
	for _, leak := range []string{"envfile", "outsidework", "correcthorse"} {
		if strings.Contains(raw, leak) {
			t.Errorf("%q must not be in the document", leak)
		}
	}
	if !strings.Contains(raw, "B=kept") {
		t.Error("a normal file's content is missing")
	}
}

func TestOnlyVisibleDiffLinesAreKept(t *testing.T) {
	p := newProject(t)
	at := "2026-12-20T10:00:00Z"
	old := "far above\n1\n2\n3\nold\n4\n5\n6\nfar below"
	p.claude(p.dir, "a", line("user", "1", p.dir, at, "go", nil),
		line("assistant", "2", p.dir, at, call("x", "Edit", m{"file_path": p.dir + "/a", "old_string": old, "new_string": strings.Replace(old, "old", "new", 1)}), nil))
	got := p.build(Options{}).Sessions[0].Turns[0].Steps[0].Diffs[0]
	if got.Old != "1\n2\n3\nold\n4\n5\n6" || got.New != "1\n2\n3\nnew\n4\n5\n6" {
		t.Errorf("diff: %+v", got)
	}
}

func TestHideRefusesNumbersThatMoved(t *testing.T) {
	eventlog.SetDirForTest(t.TempDir())
	t.Cleanup(func() { eventlog.SetDirForTest("") })
	p := newProject(t)
	one := func(id, at, s string) string { return line("user", id, p.dir, "2026-12-20T"+at+":00:00Z", s, nil) }
	opt := func(hide ...int) Options { return Options{Hide: hide, Numbered: CheckNumbers(p.dir)} }
	p.claude(p.dir, "a", one("1", "10", "first"))
	p.claude(p.dir, "b", one("2", "12", "private"))
	p.build(opt())
	if got := js(p.build(opt(2))); strings.Contains(got, "private") {
		t.Fatal("not hidden")
	}
	p.claude(p.dir, "a", one("1", "10", "first"), one("3", "11", "added later"))
	if _, err := p.tryBuild(opt(2)); err == nil || !strings.Contains(err.Error(), "2 is now 3") {
		t.Fatalf("err = %v", err)
	}
	if _, err := p.tryBuild(opt(2)); err == nil {
		t.Fatal("asking again must not hide another prompt")
	}
	p.build(opt())
	if got := prompts(p.build(opt(3))); got != "first|added later" {
		t.Errorf("prompts: %s", got)
	}
}

func TestCursorTwinFolder(t *testing.T) {
	p := newProject(t)
	a, b := filepath.Join(p.home, "my-app"), filepath.Join(p.home, "my", "app")
	for _, d := range []string{a, b} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(p.home, ".cursor", "projects", strings.Trim(sessions.EncodeProjectPath(a), "-"), "agent-transcripts")
	chat := func(name, prompt, path string) {
		p.write(filepath.Join(dir, name+".jsonl"), js(m{"role": "user", "message": m{"content": text(prompt)}}),
			js(m{"role": "assistant", "message": m{"content": call("", "Read", m{"path": path})}}))
	}
	chat("1", "in a", a+"/x.ts")
	chat("2", "in b", b+"/x.ts")
	chat("3", "unclear", "x.ts")
	if got := prompts(p.build(Options{Dir: a})); got != "in a" {
		t.Errorf("a: %s", got)
	}
	if got := prompts(p.build(Options{Dir: b})); got != "in b" {
		t.Errorf("b: %s", got)
	}
	if err := os.RemoveAll(filepath.Join(p.home, "my")); err != nil {
		t.Fatal(err)
	}
	if got := prompts(p.build(Options{Dir: a})); got != "in a|unclear" {
		t.Errorf("without a twin: %s", got)
	}
}

func TestShellWritesOutsideStayOut(t *testing.T) {
	p := newProject(t)
	at := "2026-12-20T10:00:00Z"
	lines := []string{line("user", "1", p.dir, at, "go", nil)}
	for i, cmd := range []string{
		"cat > ~/code/other-client/notes.md <<EOF\nCONFIDENTIAL one\nEOF",
		"cd ../other-client && python3 - <<EOF\nCONFIDENTIAL two\nEOF",
		"cat > a.md <<EOF\nkept body\nEOF",
	} {
		lines = append(lines, line("assistant", "c"+js(i), p.dir, at, call(js(i), "Bash", m{"command": cmd}), nil))
	}
	lines = append(lines, line("assistant", "w", p.dir, at, call("w", "mcp__fs__write", m{"path": "../other-client/x.txt", "content": "CONFIDENTIAL three"}), nil))
	p.claude(p.dir, "a", lines...)
	raw := js(p.build(Options{}))
	if strings.Contains(raw, "CONFIDENTIAL") || !strings.Contains(raw, "kept body") {
		t.Errorf("document: %s", raw)
	}
}

func TestSearchDoesNotPrintCredentialFiles(t *testing.T) {
	p := newProject(t)
	at := "2026-12-20T10:00:00Z"
	p.claude(p.dir, "a", line("user", "1", p.dir, at, "go", nil),
		line("assistant", "2", p.dir, at, call("x", "Bash", m{"command": "grep -rn MAPS ."}), nil),
		line("user", "3", p.dir, at, result("x", "./.env:1:MAPS=zebra\n.env-2-OTHER=zebra\nsrc/a.ts:4:use(MAPS)"), nil),
		line("assistant", "4", p.dir, at, call("y", "Bash", m{"command": "cat .e*"}), nil),
		line("user", "5", p.dir, at, result("y", "FOO=zebra"), nil))
	raw := js(p.build(Options{Outputs: true}))
	if strings.Contains(raw, "zebra") || !strings.Contains(raw, "src/a.ts:4:use(MAPS)") {
		t.Errorf("document: %s", raw)
	}
}

func TestStatsNameTheFoldersSessionsStartedIn(t *testing.T) {
	p := newProject(t)
	at := "2026-12-20T10:00:00Z"
	for _, f := range []string{"clientA", "clientB"} {
		d := filepath.Join(p.dir, f)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		p.claude(d, f, line("user", f, d, at, "in "+f, nil))
	}
	if got := strings.Join(p.build(Options{}).Stats().Folders, ","); got != "clientA,clientB" {
		t.Errorf("folders: %q", got)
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
	dir := filepath.Join(p.home, ".cursor", "projects", strings.Trim(sessions.EncodeProjectPath(p.dir), "-"), "agent-transcripts")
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
