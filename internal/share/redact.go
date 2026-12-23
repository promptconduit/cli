package share

import (
	"math"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/promptconduit/cli/internal/eventlog"
)

// Redaction for a share is stricter than the event log's: the reader is a
// stranger, not the author, so personal paths and email addresses go too, and
// a false positive costs less than a leak.

// Kinds of redaction, as counted in Doc.Redactions.
const (
	kindPrivateKey = "private_key"
	kindToken      = "token"
	kindURLLogin   = "url_credentials"
	kindSecret     = "secret_value"
	kindPossible   = "possible_secret"
	kindEmail      = "email"
	kindCustom     = "your_words"
)

func mask(kind string) string { return "[redacted:" + kind + "]" }

var (
	// A key cut off before its END line is masked to the end of the text.
	rePEM = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----|\z)`)

	// Values whose prefix says what they are.
	reTokens = regexp.MustCompile(`\b(?:` + strings.Join([]string{
		`sk-[A-Za-z0-9_-]{16,}`,                                      // OpenAI, Anthropic
		`(?:sk|rk|pk)_(?:live|test)_[A-Za-z0-9]{10,}`,                // Stripe
		`sk_[0-9a-fA-F]{32,}`,                                        // PromptConduit
		`pc[ks]?_[A-Za-z0-9]{16,}`,                                   //
		`whsec_[A-Za-z0-9+/=]{16,}`,                                  // webhook secrets
		`(?:AKIA|ASIA)[0-9A-Z]{16}`,                                  // AWS key ids
		`gh[opsur]_[A-Za-z0-9]{20,}`,                                 // GitHub
		`github_pat_[A-Za-z0-9_]{20,}`,                               //
		`glpat-[A-Za-z0-9_-]{16,}`,                                   // GitLab
		`xox[abeprs]-[A-Za-z0-9-]{10,}`,                              // Slack
		`xapp-[A-Za-z0-9-]{10,}`,                                     //
		`AIza[A-Za-z0-9_-]{30,}`,                                     // Google
		`ya29\.[A-Za-z0-9_-]{20,}`,                                   //
		`npm_[A-Za-z0-9]{30,}`,                                       // npm
		`pypi-[A-Za-z0-9_-]{30,}`,                                    // PyPI
		`hf_[A-Za-z0-9]{30,}`,                                        // Hugging Face
		`SG\.[A-Za-z0-9_-]{16,}\.[A-Za-z0-9_-]{16,}`,                 // SendGrid
		`dop_v1_[a-f0-9]{32,}`,                                       // DigitalOcean
		`eyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]*`, // JWT
	}, "|") + `)`)
	reSlackHook = regexp.MustCompile(`https://hooks\.slack\.com/(?:services|workflows)/[A-Za-z0-9/_-]+`)
	reAuth      = regexp.MustCompile(`(?i)\b((?:bearer|basic)\s+)([A-Za-z0-9._~+/=-]{12,})`)
	reURLLogin  = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://[^\s/:@"'<>]*:)([^\s/@"'<>]+)(@)`)

	// NAME=value where NAME sounds secret. The value decides (looksLiteral).
	reAssign = regexp.MustCompile(`(?i)([A-Za-z0-9_.-]*(?:secret|token|passw(?:or)?d|passphrase|api[_-]?key|private[_-]?key|access[_-]?key|auth[_-]?key|encryption[_-]?key|credential)[A-Za-z0-9_-]*\\?["']?\s*(?:=>|:=|[=:])\s*)(\\?["'` + "`" + `]?)([^\s"'` + "`" + `,;)}\]\\]+)`)

	// Command-line password flags: --password hunter2, --token=abc.
	reFlag = regexp.MustCompile(`(?i)(--(?:password|passwd|token|secret|api-key|access-key|auth-token)[= ])([^\s"'` + "`" + `-][^\s"'` + "`" + `]*)`)

	reLong  = regexp.MustCompile(`[A-Za-z0-9_\-+/]{32,}={0,2}`)
	reEmail = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}\b`)
	// "/home/" inside a longer path is a folder of a project, not an account.
	reHome = regexp.MustCompile(`((?:^|[^A-Za-z0-9_.)\]-])/home|/Users)/[^/\s"'` + "`" + `:;,)<>\\]+|[A-Za-z]:\\{1,2}Users\\{1,2}[^\\\s"'` + "`" + `:;,)<>]+`)
	// The owner column of "ls -l" is an account name.
	reLsOwner = regexp.MustCompile(`(?m)^([ \t]*[-dl][rwxsStT-]{9}[@+.]?\s+\d+\s+)[^\s/]+(\s+\S+\s+\d)`)
	reSlug    = regexp.MustCompile(`-(?:Users|home)-[A-Za-z0-9]+-`)
)

// Redactor masks secrets and personal details, and counts what it masked.
type Redactor struct {
	root   []string // spellings of the project directory, longest first
	home   []string
	words  []*regexp.Regexp
	counts map[string]int
}

// NewRedactor returns a redactor for a project. words are the author's own
// additions (a client name, a codename), matched in any case.
func NewRedactor(home string, roots, words []string) *Redactor {
	r := &Redactor{counts: map[string]int{}}
	for _, p := range roots {
		if p = strings.TrimRight(p, `/\`); len(p) > 1 {
			r.root = append(r.root, p)
		}
	}
	sort.Slice(r.root, func(i, j int) bool { return len(r.root[i]) > len(r.root[j]) })
	if home = strings.TrimRight(home, `/\`); len(home) > 1 {
		r.home = append(r.home, home)
	}
	for _, w := range words {
		if w = strings.TrimSpace(w); w != "" {
			r.words = append(r.words, regexp.MustCompile(`(?i)`+regexp.QuoteMeta(w)))
		}
	}
	return r
}

// Counts returns what was masked so far, largest first.
func (r *Redactor) Counts() []Redaction {
	out := make([]Redaction, 0, len(r.counts))
	for k, n := range r.counts {
		out = append(out, Redaction{Kind: k, Count: n})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Kind < out[j].Kind
	})
	return out
}

// String redacts one text.
func (r *Redactor) String(s string) string {
	if s == "" {
		return s
	}
	for _, w := range r.words {
		s = r.replace(w, s, kindCustom, nil)
	}
	s = r.replace(rePEM, s, kindPrivateKey, nil)
	s = r.replace(reTokens, s, kindToken, nil)
	s = r.replace(reSlackHook, s, kindToken, nil)
	s = r.groups(reURLLogin, s, kindURLLogin, func(g []string) (string, string, string, bool) {
		return g[1], g[2], g[3], !isPlaceholder(g[2])
	})
	s = r.groups(reAuth, s, kindToken, func(g []string) (string, string, string, bool) {
		return g[1], g[2], "", hasDigit(g[2]) && !isPlaceholder(g[2])
	})
	s = r.groups(reAssign, s, kindSecret, func(g []string) (string, string, string, bool) {
		return g[1] + g[2], g[3], "", looksLiteral(g[1], g[2] != "", g[3])
	})
	s = r.groups(reFlag, s, kindSecret, func(g []string) (string, string, string, bool) {
		return g[1], g[2], "", !isPlaceholder(g[2])
	})
	s = r.replace(reLong, s, kindPossible, looksRandom)
	s = r.replace(reEmail, s, kindEmail, isPersonalEmail)
	s = r.paths(s)
	// Backstop: whatever the event log would mask is masked here as well.
	return string(eventlog.RedactBody([]byte(s)))
}

func (r *Redactor) replace(re *regexp.Regexp, s, kind string, ok func(string) bool) string {
	return re.ReplaceAllStringFunc(s, func(m string) string {
		if ok != nil && !ok(m) {
			return m
		}
		r.counts[kind]++
		return mask(kind)
	})
}

// groups masks the middle of a match and keeps what surrounds it.
func (r *Redactor) groups(re *regexp.Regexp, s, kind string, split func(g []string) (before, value, after string, ok bool)) string {
	return re.ReplaceAllStringFunc(s, func(m string) string {
		before, value, after, ok := split(re.FindStringSubmatch(m))
		if !ok || strings.HasPrefix(value, "[redacted") {
			return m
		}
		r.counts[kind]++
		return before + mask(kind) + after
	})
}

// paths makes project paths relative and removes the account name from the
// rest. It isn't counted: nothing a reader needs is missing.
func (r *Redactor) paths(s string) string {
	for _, p := range r.root {
		s = replacePath(s, p, ".")
	}
	for _, p := range r.home {
		s = replacePath(s, p, "~")
	}
	s = reHome.ReplaceAllStringFunc(s, func(m string) string {
		if i := strings.Index(m, "/home/"); i > 0 {
			return m[:i] + "~"
		}
		return "~"
	})
	s = reLsOwner.ReplaceAllString(s, "${1}user${2}")
	return reSlug.ReplaceAllString(s, "-~-")
}

// replacePath replaces p where it ends at a path boundary, so /x/app doesn't
// rewrite /x/app-two.
func replacePath(s, p, with string) string {
	var b strings.Builder
	for {
		i := strings.Index(s, p)
		if i < 0 {
			b.WriteString(s)
			return b.String()
		}
		end := i + len(p)
		b.WriteString(s[:i])
		if end < len(s) && (isWordByte(s[end]) || s[end] == '-') {
			b.WriteString(p)
		} else {
			b.WriteString(with)
		}
		s = s[end:]
	}
}

func isWordByte(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// Apply redacts every string in the document. It walks the value rather than
// naming fields, so a field added later can't be forgotten.
func (r *Redactor) Apply(d *Doc) {
	r.walk(reflect.ValueOf(d).Elem())
	d.Redactions = r.Counts()
}

func (r *Redactor) walk(v reflect.Value) {
	switch v.Kind() {
	case reflect.String:
		if v.CanSet() {
			v.SetString(r.String(v.String()))
		}
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			r.walk(v.Field(i))
		}
	case reflect.Slice:
		for i := 0; i < v.Len(); i++ {
			r.walk(v.Index(i))
		}
	}
}

// looksLiteral decides whether the value assigned to a secret-sounding name is
// the secret itself, rather than code that fetches it (process.env.TOKEN) or a
// type (token: string).
func looksLiteral(name string, quoted bool, v string) bool {
	if isPlaceholder(v) || len(v) < 4 {
		return false
	}
	// FOO_TOKEN=value, as in a shell or a .env file: always a value.
	bare := strings.TrimRight(name, " \t")
	if strings.HasSuffix(bare, "=") && bare == name && strings.ToUpper(bare) == bare {
		return true
	}
	if quoted {
		return len(v) >= 6
	}
	if strings.ContainsAny(v, "(.<[") {
		return false
	}
	return len(v) >= 8 && hasDigit(v)
}

func isPlaceholder(v string) bool {
	l := strings.ToLower(strings.Trim(v, `"'`))
	if l == "" || strings.HasPrefix(l, "[redacted") || strings.HasPrefix(l, "***") {
		return true
	}
	for _, p := range []string{"$", "<", "{", "%", "process.env", "import.meta", "os.environ", "os.getenv", "env.", "c.env", "your", "xxx", "...", "changeme", "example", "placeholder"} {
		if strings.HasPrefix(l, p) {
			return true
		}
	}
	switch l {
	case "string", "number", "boolean", "null", "undefined", "none", "true", "false", "required", "optional":
		return true
	}
	return false
}

func hasDigit(s string) bool { return strings.ContainsAny(s, "0123456789") }

// looksRandom reports whether a long run reads like a generated key: mixed
// case, several digits and high entropy. Hashes in hex, UUIDs, paths and long
// identifiers fail one of those.
func looksRandom(s string) bool {
	if strings.Count(s, "/") > 2 {
		return false
	}
	var up, low, dig int
	freq := map[rune]int{}
	for _, c := range s {
		freq[c]++
		switch {
		case unicode.IsUpper(c):
			up++
		case unicode.IsLower(c):
			low++
		case unicode.IsDigit(c):
			dig++
		}
	}
	if up < 3 || low < 3 || dig < 3 {
		return false
	}
	h := 0.0
	n := float64(len(s))
	for _, c := range freq {
		p := float64(c) / n
		h -= p * math.Log2(p)
	}
	return h > 4.1
}

func isPersonalEmail(s string) bool {
	l := strings.ToLower(s)
	user, host, _ := strings.Cut(l, "@")
	if user == "git" || strings.Contains(user, "noreply") {
		return false
	}
	return !strings.HasPrefix(host, "example.") && !strings.HasSuffix(host, ".example") && !strings.HasSuffix(host, ".test")
}

var sensitiveNames = regexp.MustCompile(`(?i)^(?:\.env(?:\..+)?|.+\.env|\.dev\.vars(?:\..+)?|\.netrc|\.npmrc|\.pypirc|\.pgpass|\.git-credentials|\.htpasswd|id_(?:rsa|dsa|ecdsa|ed25519)|.+\.(?:pem|key|p12|pfx|jks|keystore|tfvars|tfstate|kdbx)|(?:credentials|secrets?|service[-_]?account.*)(?:\.(?:json|ya?ml|toml|ini|txt))?)$`)
var templateNames = regexp.MustCompile(`(?i)\.(?:example|sample|template|dist)$`)

// isSensitivePath reports whether a file usually holds credentials, so its
// content is left out whole instead of trusting the patterns above.
func isSensitivePath(p string) bool {
	base := filepath.Base(filepath.ToSlash(p))
	return base != "" && sensitiveNames.MatchString(base) && !templateNames.MatchString(base)
}

var reShellWord = regexp.MustCompile("[^\\s\"'`|&;<>()=]+")

// touchesSensitivePath looks for such a file among the words of a command.
func touchesSensitivePath(cmd string) bool {
	for _, w := range reShellWord.FindAllString(cmd, -1) {
		if (strings.ContainsAny(w, "./") || strings.HasPrefix(w, "id_")) && isSensitivePath(w) {
			return true
		}
	}
	return false
}
