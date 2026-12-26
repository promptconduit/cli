package eventlog

import (
	"bytes"
	"math/rand"
	"os"
	"strings"
	"testing"
)

// redactReference is the pre-prefilter implementation: every regex over the
// whole payload, unconditionally. RedactBody must match it byte for byte.
func redactReference(b []byte) []byte {
	out := b
	for _, rule := range redactRules {
		out = rule.re.ReplaceAll(out, rule.replace)
	}
	return out
}

var redactCases = []struct {
	name string
	in   string
}{
	// Positive: each rule fires.
	{"bearer", `{"h":"Authorization: Bearer abcdefghijklmnop123"}`},
	{"bearer mixed case + tabs", "{\"h\":\"bEaReR\t\tabcdefghijklmnop.-_x\"}"},
	{"openai key", `{"k":"sk-abcdefghijklmnopqrstuvwx"}`},
	{"openai short legacy key", `{"k":"sk-abcdefghijklmnop"}`},
	{"openai project key", `{"k":"sk-proj-Ab3dEf_hIjKlMnOp-QrStUvWx"}`},
	{"anthropic key", `export ANTHROPIC_API_KEY=sk-ant-api03-AbCdEf012345_ghijKLMNop-qrstuv`},
	{"promptconduit key", `config set --api-key=sk_0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef`},
	{"promptconduit key upper hex", `{"k":"sk_0123456789ABCDEF0123456789ABCDEF"}`},
	{"pc key", `{"k":"pc_abcdefghijklmnopqrst"}`},
	{"pck key", `{"k":"pck_abcdefghijklmnopqrst"}`},
	{"pcs key", `{"k":"pcs_abcdefghijklmnopqrst"}`},
	{"aws", `{"k":"AKIAABCDEFGHIJKLMNOP"}`},
	{"github", `{"k":"ghp_abcdefghijklmnopqrstuvwxyz"} ghs_abcdefghijklmnopqrstuv gho_abcdefghijklmnopqrstuvwx ghu_abcdefghijklmnopqrstuvw`},
	{"github refresh", `{"k":"ghr_abcdefghijklmnopqrstuvwxyz"}`},
	{"github fine-grained", `{"k":"github_pat_11ABCDEFG0abcdefghijkl_mnopqrstuvwxyz0123456789"}`},
	{"github at line start", `{"k":"token:\nghp_abcdefghijklmnopqrstuvwxyz"}`},
	{"generic api_key", `{"api_key":"hunter2"}`},
	{"generic api-key spaced", "{\"X_API-KEY\" \t:\n \"hunter2\"}"},
	{"generic token suffix", `{"access_token":"abc","refresh_token" : "def"}`},
	{"generic password upper", `{"DB_PASSWORD":"p@ss"}`},
	{"generic secret mid", `{"client_secret_value":"s3cr3t"}`},
	{"generic value with escaped quote", `{"password":"hunter\"2-tail","n":1}`},
	{"generic value ending in a backslash", `{"password":"hunter2\\","n":1}`},
	{"all at once", `{"api_key":"a","t":"Bearer abcdefghijklmnop","o":"sk-abcdefghijklmnopqrstu","p":"pc_abcdefghijklmnopqr","a":"AKIAABCDEFGHIJKLMNOP","g":"ghp_abcdefghijklmnopqrstuv"}`},
	// Unicode case-fold traps: Go's (?i) folds U+212A KELVIN SIGN onto k and
	// U+017F LONG S onto s, so these DO match the case-insensitive rules.
	{"kelvin in key", "{\"api_\u212aey\":\"hunter2\"}"},
	{"long s in secret", "{\"\u017fecret\":\"hunter2\"}"},
	{"long s in password", "{\"pa\u017f\u017fword\":\"hunter2\"}"},
	// Negative / near misses: must be left exactly as is.
	{"plain", `{"tool_name":"Read","tool_input":{"file_path":"/x"}}`},
	{"token counts are numbers", `{"usage":{"input_tokens":123,"output_tokens":4,"cache_read_input_tokens":0}}`},
	{"escaped pair inside a string", `{"content":"{\"api_key\": \"hunter2\"}"}`},
	{"empty value", `{"api_key":""}`},
	{"short bearer", `{"h":"Bearer short"}`},
	{"sk too short", `{"k":"sk-abc"}`},
	{"sk inside word", `{"k":"task-abcdefghijklmnopqrstu"}`},
	{"sk- hyphenated but short", `{"k":"sk-ant-api03-short"}`},
	{"sk_ too short", `{"k":"sk_0123456789abcdef"}`},
	// Split so secret scanners don't read the literal as a real key.
	{"sk_ not hex", `{"k":"sk_` + `live_abcdefghijklmnopqrstuvwxyz0123456789"}`},
	{"sk_ inside word", `{"k":"disk_0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`},
	{"sk- inside word", `{"k":"risk-assessment-for-the-new-release-plan"}`},
	{"pc inside word", `{"k":"npc_abcdefghijklmnopqrst"}`},
	{"akia lowercase", `{"k":"akiaABCDEFGHIJKLMNOP"}`},
	{"gh wrong letter", `{"k":"ghx_abcdefghijklmnopqrstuvwxyz"}`},
	{"gh inside word", `{"k":"highs_abcdefghijklmnopqrstuvwxyz0123456789abcdef"}`},
	{"gh too short", `{"k":"ghr_abc github_pat_abc ghs_123_eyJ.a-b"}`},
	{"commit sha", `{"k":"a2579fa0c1d2e3f4a5b6c7d8e9f0a1b2c3d4e5f6\na2579fa0c1d2e3f4a5b6c7d8e9f0a1b2c3d4e5f6"}`},
	{"uuid", `{"k":"b663b131-dc55-4257-8036-67e5364f93d9"}`},
	{"file paths", `{"k":"/src/github_path_helpers/internal/eventlog/redact_test.go C:\\\\src\\\\ghost_writer_configuration_loader.go"}`},
	{"words at line start", `{"k":"a\ntask-abcdefghijklmnopqrstu\trisk-assessment-for-the-new-release-plan\rdisk_0123456789abcdef0123456789abcdef"}`},
	{"commit sha and uuid at line start", `{"k":"a\na2579fa0c1d2e3f4a5b6c7d8e9f0a1b2c3d4e5f6\tb663b131-dc55-4257-8036-67e5364f93d9\r\n"}`},
	{"words after a colour code", `{"k":"\u001b[32mtask-abcdefghijklmnopqrstu\u001b[0m \u001b[1;31mrisk-assessment-for-the-new-release-plan\u001b[K \u001b[32mdisk_0123456789abcdef0123456789abcdef"}`},
	{"commit sha, uuid and path after a colour code", `{"k":"\u001b[33ma2579fa0c1d2e3f4a5b6c7d8e9f0a1b2c3d4e5f6\u001b[m \u001b[33mb663b131-dc55-4257-8036-67e5364f93d9 \u001b[35m/src/github_path_helpers/redact_test.go\u001b[m"}`},
	{"brackets without a colour code", `{"k":"[ask-the-owner-before-the-release] [msk-cluster-configuration-name] [32msk-cluster-configuration-name"}`},
	{"windows paths", `{"k":"C:\\\\task-runner-configuration-files\\\\risk-assessment-for-the-new-release"}`},
	{"key not a pair", `{"keyboard":1,"monkey":[1],"token":null,"secret":true}`},
	{"needle at very end", `"tok`},
	{"empty", ``},
}

func TestRedactBodyMatchesReference(t *testing.T) {
	for _, tc := range redactCases {
		t.Run(tc.name, func(t *testing.T) {
			in := []byte(tc.in)
			got := RedactBody(in)
			want := redactReference([]byte(tc.in))
			if !bytes.Equal(got, want) {
				t.Fatalf("RedactBody differs from reference\n in:   %q\n got:  %q\n want: %q", tc.in, got, want)
			}
			if string(in) != tc.in {
				t.Fatalf("input was mutated")
			}
		})
	}
}

func TestRedactBodyPositiveCasesActuallyRedact(t *testing.T) {
	positives := 0
	for positives < len(redactCases) && redactCases[positives].name != "plain" {
		positives++
	}
	for _, tc := range redactCases[:positives] {
		if got := RedactBody([]byte(tc.in)); !bytes.Contains(got, []byte(RedactionMask)) {
			t.Errorf("%s: expected a redaction, got %q", tc.name, got)
		}
	}
}

// A quote inside the value is part of the value: it goes in full and what is
// left is still JSON.
func TestRedactBodyMasksValuesWithEscapes(t *testing.T) {
	for _, value := range []string{`hunter\"2-tail`, `hunter2\\`, `\"hunter2\"`, `a\\\"b`, `line\nhunter2`} {
		in := `{"password":"` + value + `","n":1}`
		want := `{"password":"` + RedactionMask + `","n":1}`
		if got := string(RedactBody([]byte(in))); got != want {
			t.Errorf("in   %s\ngot  %s\nwant %s", in, got, want)
		}
	}
}

func TestRedactBodyNegativeCasesUnchanged(t *testing.T) {
	seen := false
	for _, tc := range redactCases {
		seen = seen || tc.name == "plain"
		if !seen {
			continue
		}
		if got := RedactBody([]byte(tc.in)); string(got) != tc.in {
			t.Errorf("%s: expected no change, got %q", tc.name, got)
		}
	}
}

// Every GitHub token format goes in full, wherever it sits in the JSON.
func TestCaptureMasksGitHubTokens(t *testing.T) {
	withTempDir(t)
	part := strings.Repeat("a1B2", 9)
	for name, token := range map[string]string{
		"classic":              "ghp_" + part,
		"oauth":                "gho_" + part,
		"user":                 "ghu_" + part,
		"refresh":              "ghr_" + part + part,
		"fine-grained":         "github_pat_" + part[:22] + "_" + part + part[:23],
		"installation":         "ghs_" + part,
		"installation (newer)": "ghs_123456_eyJ" + part + ".eyJ" + part + "-_" + part + "." + part + "_-" + part,
	} {
		t.Run(name, func(t *testing.T) {
			for in, want := range map[string]string{
				`{"p":"` + token + `"}`:                      `{"p":"***REDACTED***"}`,
				`{"p":"out:\n` + token + `\nend"}`:           `{"p":"out:\n***REDACTED***\nend"}`,
				`{"p":"GH=` + token + ` ` + token + ` go"}`:  `{"p":"GH=***REDACTED*** ***REDACTED*** go"}`,
				`{"p":"https://x:` + token + `@github.com"}`: `{"p":"https://x:***REDACTED***@github.com"}`,
			} {
				if got := string(RedactBody([]byte(in))); got != want {
					t.Errorf("got  %s\nwant %s", got, want)
				}
				RecordCapture([]byte(in))
			}
			log, err := os.ReadFile(EventsJSONLPath())
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(log, []byte(part)) {
				t.Errorf("events.jsonl holds part of a token:\n%s", log)
			}
		})
	}
}

// Colour codes and other escapes a key may follow, as they appear in the log.
var terminalCodes = []string{`\u001b[32m`, `\u001B[1;38;5;208m`, `\u001b[0m\u001b[01;31m\u001b[K`, `\u001b[m`, `\\x1b[32m`, `\\033[0;32m`, `\\e[32m`, "\x1b[32m", `\u0007`, `\u003e`}

// A key is masked, and the text around it kept, wherever it sits in a line.
func TestCaptureMasksKeysAtLineStart(t *testing.T) {
	withTempDir(t)
	part := strings.Repeat("a1B2", 9)
	for name, key := range map[string]string{
		"sk-":     "sk-" + part,
		"sk-ant-": "sk-ant-api03-" + part + "_-" + part,
		"sk-proj": "sk-proj-" + part,
		"sk_":     "sk_" + part + part[:28],
		"pc_":     "pc_" + part,
		"pck_":    "pck_" + part,
		"pcs_":    "pcs_" + part,
		"AKIA":    "AKIA" + strings.Repeat("Z9Y8", 4),
		"ghp_":    "ghp_" + part,
		"pat":     "github_pat_" + part,
	} {
		t.Run(name, func(t *testing.T) {
			seps := []string{`\n`, `\t`, `\r`, `\r\n`, `\b`, `\f`, `\\n`, ` `, `=`}
			for _, sep := range append(seps, terminalCodes...) {
				in := `{"p":"out:` + sep + key + sep + key + sep + `end"}`
				want := `{"p":"out:` + sep + RedactionMask + sep + RedactionMask + sep + `end"}`
				if got := string(RedactBody([]byte(in))); got != want {
					t.Errorf("after %s\ngot  %s\nwant %s", sep, got, want)
				}
				RecordCapture([]byte(in))
			}
			log, err := os.ReadFile(EventsJSONLPath())
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(log, []byte(key)) {
				t.Errorf("events.jsonl holds a key:\n%s", log)
			}
		})
	}
}

func TestRedactBodyReturnsFreshSlice(t *testing.T) {
	in := []byte(`{"plain":"nothing secret here"}`)
	out := RedactBody(in)
	out[0] = 'X'
	if in[0] != '{' {
		t.Fatal("result must not alias the input")
	}
}

// TestRedactBodyRandomizedMatchesReference splices secret-ish fragments,
// case variants and fold traps into random JSON-ish noise.
func TestRedactBodyRandomizedMatchesReference(t *testing.T) {
	frags := []string{
		`"`, `:`, ` `, "\t", "\n", `_`, `-`, `\`, `{`, `}`, `,`, `0`, `9`,
		`api`, `API`, `key`, `KEY`, `Key`, `secret`, `SeCrEt`, `token`, `TOKENS`, `password`,
		`bearer `, `Bearer	`, `sk-`, `sk_`, `sk-ant-`, `sk-proj-`, `api03-`, `0123456789abcdef`, `pc_`, `pck_`, `pcs_`, `AKIA`, `ghp_`, `gho_`, `ghs_`, `ghu_`, `ghr_`, `github_pat_`, `\n`, `\t`, `\r`, `.`,
		`\u001b[32m`, `\u001b[`, `\x1B[`, `\033[`, `\e[`, "\x1b[", `1;31`, `?25`, `m`, `K`, `\u0007`, `\u00`,
		`abcdefghij`, `ABCDEFGHIJ`, `0123456789`, `KLMNOPQRST`, "\u212a", "\u017f", `é`, `"value"`,
	}
	r := rand.New(rand.NewSource(176))
	for i := 0; i < 20000; i++ {
		var b strings.Builder
		for n := r.Intn(40); n > 0; n-- {
			b.WriteString(frags[r.Intn(len(frags))])
		}
		in := b.String()
		if got, want := RedactBody([]byte(in)), redactReference([]byte(in)); !bytes.Equal(got, want) {
			t.Fatalf("mismatch on %q\n got:  %q\n want: %q", in, got, want)
		}
	}
}

func FuzzRedactBodyMatchesReference(f *testing.F) {
	for _, tc := range redactCases {
		f.Add(tc.in)
	}
	f.Fuzz(func(t *testing.T, in string) {
		if got, want := RedactBody([]byte(in)), redactReference([]byte(in)); !bytes.Equal(got, want) {
			t.Fatalf("mismatch on %q\n got:  %q\n want: %q", in, got, want)
		}
	})
}

func TestForEachFoldASCII(t *testing.T) {
	var got []int
	forEachFoldASCII([]byte("Token tOKEN xtoken tok"), []byte("token"), func(i int) bool {
		got = append(got, i)
		return true
	})
	want := []int{0, 6, 13}
	if len(got) != len(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v want %v", got, want)
		}
	}
	if containsFoldASCII([]byte("bea"), []byte("bearer")) {
		t.Fatal("needle longer than input")
	}
}

// redactBenchPayload is a ~1 MB envelope-like payload with no secrets — the
// common case on the hook hot path (a big Read/Bash tool response).
func redactBenchPayload() []byte {
	body := strings.Repeat("line of source code with some text = 42; // a comment\\n", 1<<20/56)
	return []byte(`{"schema":2,"event_id":"e","hook_event":"PostToolUse","raw_event":{"tool_name":"Read","tool_response":{"content":"` +
		body + `"},"usage":{"input_tokens":123,"output_tokens":45}}}`)
}

func BenchmarkRedactBody1MBNoSecrets(b *testing.B) {
	p := redactBenchPayload()
	b.SetBytes(int64(len(p)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = RedactBody(p)
	}
}

// Words that hold a key's prefix, plain and coloured, must not reach the regex.
func BenchmarkRedactBody1MBNearMisses(b *testing.B) {
	p := []byte(strings.Repeat(`task-abcdefghijklmnopqrstu \u001b[32mrisk-assessment-for-the-plan\u001b[0m\n`, 1<<20/72))
	b.SetBytes(int64(len(p)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = RedactBody(p)
	}
}

func BenchmarkRedactReference1MBNoSecrets(b *testing.B) {
	p := redactBenchPayload()
	b.SetBytes(int64(len(p)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = redactReference(p)
	}
}

func BenchmarkRedactBody1MBWithSecret(b *testing.B) {
	p := append(redactBenchPayload()[:0:0], redactBenchPayload()...)
	p = append(p[:len(p)-1], []byte(`,"api_key":"hunter2"}`)...)
	b.SetBytes(int64(len(p)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = RedactBody(p)
	}
}
