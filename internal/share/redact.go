package share

import (
	"math"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/promptconduit/cli/internal/eventlog"
	"github.com/promptconduit/cli/internal/sessions"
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

// secretName matches a name that sounds like it holds a secret.
const secretName = `[A-Za-z0-9_.-]*(?:secret|token|passw(?:or)?d|passcode|passphrase|(?:api|private|access|auth|encryption|master|signing|account|service|license|deploy|secret)[ _-]?key|credential)[A-Za-z0-9_-]*|(?:[A-Za-z0-9.-]*[_.-])?\b(?:pass|pwd)|[A-Za-z0-9.-]*[_.-](?:pass|pwd)|(?-i:[A-Za-z0-9_]*[a-z0-9](?:Pass|Pwd))`

var (
	// A key cut off before its END line is masked to the end of the text.
	rePEM = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----|\z)`)

	// Values whose prefix says what they are.
	reTokens = regexp.MustCompile(eventlog.TokenStart + `(` + strings.Join([]string{
		`sk-[A-Za-z0-9_-]{16,}`,                       // OpenAI, Anthropic
		`(?:sk|rk|pk)_(?:live|test)_[A-Za-z0-9]{10,}`, // Stripe
		`sk_[0-9a-fA-F]{32,}`,                         // PromptConduit
		`pc[ks]?_[A-Za-z0-9]{16,}`,                    //
		`whsec_[A-Za-z0-9+/=]{16,}`,                   // webhook secrets
		`(?:AKIA|ASIA)[0-9A-Z]{16}`,                   // AWS key ids
		eventlog.GitHubToken,                          //
		`glpat-[A-Za-z0-9_-]{16,}`,                    // GitLab
		`xox[abeprs]-[A-Za-z0-9-]{10,}`,               // Slack
		`xapp-[A-Za-z0-9-]{10,}`,                      //
		`AIza[A-Za-z0-9_-]{30,}`,                      // Google
		`ya29\.[A-Za-z0-9_-]{20,}`,                    //
		`npm_[A-Za-z0-9]{30,}`,                        // npm
		`pypi-[A-Za-z0-9_-]{30,}`,                     // PyPI
		`hf_[A-Za-z0-9]{30,}`,                         // Hugging Face
		`SG\.[A-Za-z0-9_-]{16,}\.[A-Za-z0-9_-]{16,}`,  // SendGrid
		`dop_v1_[a-f0-9]{32,}`,                        // DigitalOcean
		`sbp_[a-f0-9]{30,}`,                           // Supabase
		`npg_[A-Za-z0-9]{8,}`,                         // Neon
		`GOCSPX-[A-Za-z0-9_-]{20,}`,                   // Google OAuth
		`(?:gsk|r8|glsa|ntn|figd|shpat|shpss|sntrys|dckr_pat|lin_api|vercel)_[A-Za-z0-9_-]{16,}`,
		`(?:xai|nvapi|tvly|pplx)-[A-Za-z0-9_-]{16,}`,                 //
		`re_[A-Za-z0-9]{8,}_[A-Za-z0-9]{10,}`,                        // Resend
		`dp\.(?:pt|st|ct|sa)\.[A-Za-z0-9]{20,}`,                      // Doppler
		`AGE-SECRET-KEY-[A-Z0-9]{20,}`,                               //
		`[0-9]{8,10}:[A-Za-z0-9_-]{35}`,                              // Telegram bots
		`eyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]*`, // JWT
	}, "|") + `)`)
	reHook = regexp.MustCompile(`https://(?:hooks\.slack\.com/(?:services|workflows)|discord(?:app)?\.com/api/webhooks)/[A-Za-z0-9/_-]+`)
	reAuth = regexp.MustCompile(`(?i)\b((?:bearer|basic)\s+)([A-Za-z0-9._~+/=-]{12,})`)
	// The whole Authorization header, whatever its scheme, and whole cookies.
	reAuthHeader = regexp.MustCompile(`(?i)(\bauthorization\\?["']?\s*[:=]\s*\\?["'` + "`" + `]?(?:[A-Za-z]+\s+)?)([^\s"'` + "`" + `,;\\]{8,})`)
	reCookie     = regexp.MustCompile(`(?i)(\b(?:set-)?cookie\\?["']?\s*:\s*\\?["'` + "`" + `]?)([^\s"'` + "`" + `=]+=[^\r\n"'` + "`" + `\\]{6,})`)

	// A password may contain "@", so the last one before the host counts.
	reURLLogin = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://[^\s/:@"'<>` + "`" + `]*:)([^\s/"'<>` + "`" + `]+)(@)`)
	// Database URLs in the wild carry unescaped slashes in the password.
	reDBLogin  = regexp.MustCompile(`(?i)(\b(?:postgres(?:ql)?|mysql|mariadb|mongodb(?:\+srv)?|rediss?|amqps?|mssql|sqlserver|clickhouse)(?:\+[a-z0-9]+)?://[^\s/:@"'<>` + "`" + `]*:)([^\s"'<>` + "`" + `]+)(@)`)
	reURLToken = regexp.MustCompile(`(https?://)([A-Za-z0-9_-]{16,})(@)`)

	// NAME followed by = or :, where NAME sounds secret, with whatever quotes,
	// brackets or bold marks sit between. readValue reads what follows.
	// In all of these, group 1 is the name, group 2 what comes before the value.
	reAssign = regexp.MustCompile(`(?i)(` + secretName + `)(\\*["'` + "`" + `]?\]?\*{0,2}[ \t]*(?:=>|:=|\|\||\?\?|={1,3}|!==?|:[ \t]*[|>][-+]?[ \t]*\n|:)\*{0,2}[ \t]*)`)
	// name: DB_PASSWORD, value: x, as in Kubernetes and ECS.
	rePair = regexp.MustCompile(`(?i)\bname\\*["']?\s*[:=]\s*\\*["']?(` + secretName + `)(\\*["']?(?:[\s,]|\\n)*\\*["']?value\\*["']?\s*[:=]\s*)`)
	// variable "db_password" { default = "x" }
	reDefault = regexp.MustCompile(`(?i)\bvariable\s+"(` + secretName + `)"(\s*\{[^{}]*?\bdefault\s*=\s*)`)
	reDocker  = regexp.MustCompile(`(?mi)^\s*(?:ENV|ARG)\s+(` + secretName + `)([ \t]+)`)
	reSQL     = regexp.MustCompile(`(?i)\b(password|identified(?:\s+with\s+\S+)?\s+by)(\s+)`)
	reProse   = regexp.MustCompile(`(?i)\b(password|passwd|passcode|passphrase|secret|token|(?:api|access)[ _-]?key)(\s+(?:is|was|to)\s+(?:now\s+)?)`)
	reStrong  = regexp.MustCompile(`(?i)secret|passw(?:or)?d|passcode|passphrase|pass$|pwd$|identified`)
	// Names about a secret rather than of one: TOKEN_EXPIRY, passwordField.
	reAbout = regexp.MustCompile(`[_.-](?i:ttl|expiry|expir(?:es|ation)(?:_?(?:at|in))?|length|limit|count|max|min|size|type|name|field|label|header|prefix|url|uri|endpoint|policy|hint|placeholder|error|input|schema)$|[a-z](?:T(?:tl|TL)|Expir(?:y|es|ation)(?:At|In)?|Length|Limit|Count|Max|Min|Size|Type|Name|Field|Label|Header|Prefix|Url|URL|Uri|URI|Endpoint|Policy|Hint|Placeholder|Error|Input|Schema)$|(?i:tokeni[sz][a-z]*)$`)
	// Any other NAME_KEY or nameKey: only a value shaped like a key counts.
	reKeyish = regexp.MustCompile(`(?i)(\b[A-Za-z0-9_-]*key\\*["']?[ \t]*(?:=>|:=|[=:])[ \t]*\\*["'` + "`" + `]?)([A-Za-z0-9+/_-]{20,}={0,2})`)

	// Command-line secrets: --password "a b", --token=abc, curl -u ada:pw,
	// mysql -ppw, docker login -p pw, echo pw | gh secret set NAME.
	reFlag     = regexp.MustCompile(`(?i)(--[a-z-]*(?:password|passwd|passphrase|token|secret|api-key|access-key|cookie|pass))([= ][ ]*)`)
	rePassFlag = regexp.MustCompile(`(\b(?:mysql|mysqldump|mysqladmin|mariadb)\b[^\n|;&]*?\s-p|\bsshpass\s+-p\s*|\bredis-cli\b[^\n|;&]*?\s-a\s+|\blogin\b[^\n|;&]*?\s-p[ =]*|\bgh\s+secret\s+set\b[^\n|;&]*?\s(?:-b|--body)[ =]+)()`)
	reUserFlag = regexp.MustCompile(`(\b(?:curl|wget|xh|httpie)\b(?:[^\n|;]|\\\n)*?\s(?:-[A-Za-z]*u|--user|--proxy-user)[= ]?\s*\\*["']?[^\s:"'` + "`" + `/\\]+:)([^\s"'` + "`" + `\\]+)`)
	rePiped    = regexp.MustCompile(`(\b(?:echo|printf)\s+(?:-n\s+)?["']?)([^\s"'|]{3,})(["']?\s*\|[^\n]*(?:\bsecrets?\b|password-stdin))`)

	reLong  = regexp.MustCompile(`[A-Za-z0-9_\-+/]{32,}={0,2}`)
	reEmail = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}\b`)
	// "/home/" inside a longer path is a folder of a project, not an account.
	reHome = regexp.MustCompile(`((?:^|[^A-Za-z0-9_.)\]-])(?:/home/[^/\s"'` + "`" + `:;,)<>\\]+/|/Users/[^/\s"'` + "`" + `:;,)<>\\]+))|[A-Za-z]:\\{1,2}Users\\{1,2}[^\\\s"'` + "`" + `:;,)<>]+`)
	// The owner column of "ls -l" is an account name.
	reLsOwner = regexp.MustCompile(`(?m)^([ \t]*[-dl][rwxsStT-]{9}[@+.]?\s+\d+\s+)[^\s/]+(\s+\S+\s+\d)`)
	reSlug    = regexp.MustCompile(`-(?:Users|home)-[A-Za-z0-9]+-`)
	reMarker  = regexp.MustCompile(`\[redacted:[a-z_]+\]`)
)

// Redactor masks secrets and personal details, and counts what it masked.
type Redactor struct {
	account *regexp.Regexp
	root    []string // spellings of the project directory, longest first
	home    []string
	words   []*regexp.Regexp
	counts  map[string]int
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
		// The owner column of ps and lsof.
		r.account = regexp.MustCompile(`(?m)^([ \t]*(?:\S+[ \t]+\d+[ \t]+)?)` + regexp.QuoteMeta(filepath.Base(home)) + `([ \t]{2,}\S|[ \t]+\d)`)
	}
	for _, w := range words {
		if w = strings.TrimSpace(w); w != "" {
			// A marker matches first, so a word can't damage one.
			r.words = append(r.words, regexp.MustCompile(reMarker.String()+`|(?i:`+regexp.QuoteMeta(w)+`)`))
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
	s = r.replace(rePEM, s, kindPrivateKey, nil)
	s = r.groups(reTokens, s, kindToken, func(g []string) (string, string, string, bool) {
		return g[1], g[2], "", true
	})
	s = r.replace(reHook, s, kindToken, nil)
	login := func(g []string) (string, string, string, bool) {
		return g[1], g[2], g[3], !isPlaceholder(g[2]) && !strings.Contains(g[1], "[redacted")
	}
	s = r.groups(reURLLogin, s, kindURLLogin, login)
	s = r.groups(reDBLogin, s, kindURLLogin, func(g []string) (string, string, string, bool) {
		return g[1], g[2], g[3], !isPlaceholder(g[2]) && !strings.Contains(g[2], "[redacted")
	})
	s = r.groups(reURLToken, s, kindURLLogin, login)
	s = r.groups(reAuth, s, kindToken, func(g []string) (string, string, string, bool) {
		return g[1], g[2], "", hasDigit(g[2]) && !isPlaceholder(g[2])
	})
	s = r.groups(reAuthHeader, s, kindToken, func(g []string) (string, string, string, bool) {
		return g[1], g[2], "", !isPlaceholder(g[2]) && !isReference(g[2])
	})
	s = r.groups(reCookie, s, kindToken, func(g []string) (string, string, string, bool) {
		return g[1], g[2], "", !strings.Contains(g[2], "${") && !strings.Contains(g[2], "[redacted")
	})
	s = r.values(rePair, s, asConfig)
	s = r.values(reDefault, s, asConfig)
	s = r.values(reDocker, s, asEnv)
	s = r.values(reAssign, s, asConfig)
	s = r.values(reSQL, s, asQuoted)
	s = r.values(reProse, s, asProse)
	s = r.values(reFlag, s, asFlag)
	s = r.values(rePassFlag, s, asFlag)
	arg := func(g []string) (string, string, string, bool) {
		return g[1], g[2], strings.Join(g[3:], ""), !isPlaceholder(g[2])
	}
	s = r.groups(reUserFlag, s, kindSecret, arg)
	s = r.groups(rePiped, s, kindSecret, arg)
	// Before the guesses below, or a long home path could pass for a key.
	s = r.paths(s)
	s = r.groups(reKeyish, s, kindPossible, func(g []string) (string, string, string, bool) {
		return g[1], g[2], "", hasDigit(g[2]) && !isPath(g[2])
	})
	s = r.replace(reLong, s, kindPossible, looksRandom)
	s = r.replace(reEmail, s, kindEmail, isPersonalEmail)
	// The author's words go last: masking part of a key or a path first would
	// keep the rules above from recognizing the rest.
	for _, w := range r.words {
		s = w.ReplaceAllStringFunc(s, func(m string) string {
			if strings.HasPrefix(m, "[redacted:") {
				return m
			}
			r.counts[kindCustom]++
			return mask(kindCustom)
		})
	}
	// Backstop: whatever the event log would mask is masked here as well.
	return string(eventlog.RedactBody([]byte(s)))
}

// How to read the value after a secret-sounding name.
type context int

const (
	asConfig context = iota // name: value or name = value, in config or code
	asEnv                   // NAME=value as in a shell or a .env file
	asFlag                  // a command-line argument
	asQuoted                // only a quoted value counts
	asProse                 // "the password is hunter2"
)

// values masks what follows each match of re: a secret-sounding name and its
// separator. A pattern can't do this well, because where the value ends
// depends on how it is quoted.
func (r *Redactor) values(re *regexp.Regexp, s string, in context) string {
	var b strings.Builder
	for {
		m := re.FindStringSubmatchIndex(s)
		if m == nil {
			b.WriteString(s)
			return b.String()
		}
		as, name, sep, rest := in, s[m[2]:m[3]], s[m[4]:m[5]], s[m[1]:]
		if as == asConfig && sep == "=" && strings.ToUpper(name) == name {
			as = asEnv
		}
		open, v := readValue(rest, as)
		typeDecl := strings.HasSuffix(strings.TrimRight(s[:m[2]], " "), "type")
		b.WriteString(s[:m[1]])
		b.WriteString(rest[:open])
		if v != "" && !typeDecl && isSecretValue(name, sep, open > 0, v, rest[open+len(v):], as) {
			r.counts[kindSecret]++
			b.WriteString(mask(kindSecret))
		} else {
			b.WriteString(v)
		}
		s = rest[open+len(v):]
	}
}

var reQuote = regexp.MustCompile("^\\\\*[\"'`]")

// readValue returns the length of the opening quote and the value after it.
func readValue(s string, as context) (open int, v string) {
	if q := reQuote.FindString(s); q != "" {
		// Inside JSON a quote carries backslashes; the closing one has as many.
		mark, depth, body := q[len(q)-1], len(q)-1, s[len(q):]
		for i := 0; i < len(body); i++ {
			if body[i] == '\n' && mark != '`' {
				return len(q), body[:i]
			}
			n := 0
			for i+n < len(body) && body[i+n] == '\\' {
				n++
			}
			if i+n < len(body) && body[i+n] == mark && n <= depth {
				return len(q), body[:i]
			}
			i += n // whatever a backslash escapes is part of the value
		}
		return len(q), body // cut off: all of it
	}
	stop := " \t\r\n\"'`"
	if as != asEnv && as != asFlag {
		stop += ",;)}]&"
	}
	end := len(s)
	for i := 0; i < len(s); i++ {
		if strings.IndexByte(stop, s[i]) >= 0 || strings.HasPrefix(s[i:], "&&") ||
			s[i] == '\\' && i+1 < len(s) && strings.IndexByte(`nrt"\`, s[i+1]) >= 0 {
			end = i
			break
		}
	}
	// Google shows app passwords as four groups of four letters.
	if g := reAppPassword.FindString(s); len(g) > end {
		end = len(g)
	}
	return 0, s[:end]
}

var reAppPassword = regexp.MustCompile(`^[a-z]{4} [a-z]{4} [a-z]{4} [a-z]{4}\b`)

// isSecretValue decides whether the value given to a secret-sounding name is
// the secret itself, rather than code that fetches it (process.env.TOKEN), a
// type (token: string) or prose.
func isSecretValue(name, sep string, quoted bool, v, after string, as context) bool {
	if isPlaceholder(v) || len(v) < 3 {
		return false
	}
	strong := reStrong.MatchString(name)
	number := strings.Trim(v, "0123456789._") == ""
	if as == asFlag {
		return !strings.HasPrefix(v, "-")
	}
	lname := strings.ToLower(name)
	if reAbout.MatchString(name) || strings.HasSuffix(lname, "tokens") && number {
		return false
	}
	if strings.HasSuffix(lname, "pwd") && strings.ContainsAny(v[:1], "/~.") {
		return false // PWD, the current directory
	}
	switch as {
	case asEnv:
		return !strings.HasPrefix(v, "$(") && !strings.HasPrefix(v, "${") && !strings.HasSuffix(v, "."+name) && !reCall.MatchString(v)
	case asQuoted:
		return quoted
	case asProse:
		return quoted || hasDigit(v) && !strings.ContainsAny(v, "(/") && (strong && len(v) >= 6 || !number && len(v) >= 8)
	}
	if quoted {
		return len(v) >= 4 && !strings.HasPrefix(v, "${") && !strings.HasPrefix(v, "/") && (!strings.Contains(v, " ") || !reMessage.MatchString(v))
	}
	sep = strings.TrimSpace(sep)
	if strings.HasSuffix(sep, "||") || strings.HasSuffix(sep, "??") || strings.HasSuffix(sep, "==") || strings.HasSuffix(sep, "!=") {
		return false // code; only a literal would be a secret
	}
	if strings.ContainsAny(v, "(<[{") || isReference(v) {
		return false
	}
	if hasDigit(v) {
		return len(v) >= 8 || strong && len(v) >= 5 && !number
	}
	// Letters only: a value in a config file ends its line, one in a connection
	// or query string ends at its separator, one in a header at the quote. In
	// code it is followed by punctuation, and in prose by another word.
	next := strings.TrimLeft(after, " \t")
	ends := next == "" || strings.ContainsAny(next[:1], "\r\n#") || strings.HasPrefix(next, `\n`)
	if sep == "=" && after != "" && (after[0] == ';' || after[0] == '&') {
		ends = true
	}
	if strings.Contains(name, "-") && len(v) >= 8 && reQuote.MatchString(after) {
		return true
	}
	return strong && len(v) >= 6 && ends
}

var (
	reCall = regexp.MustCompile(`^[A-Za-z_][\w.]*\([^()]*\)[;,]?$`)
	// Validation messages and labels: "Password must be 8 characters".
	reMessage  = regexp.MustCompile(`(?i)\b(?:must|your|enter|required|invalid|incorrect|please|should|cannot|the|is|for|with|and)\b`)
	reVariable = regexp.MustCompile(`^(?:\$(?:[0-9@*]|[A-Za-z_][A-Za-z0-9_]*)|\$?\{+[^{}]*\}+|\$\([^)]*\)?|%[A-Za-z_]+%?|<[^<>]*>?)$`)
	reLookup   = regexp.MustCompile(`^(?:process\.env|import\.meta|os\.environ|os\.getenv|os\.Getenv|Deno\.env|c\.env|env)\b[.\[(]`)
	reMember   = regexp.MustCompile(`^[A-Za-z_$][A-Za-z_$]*(?:(?:\?\.|\.|->|::)[A-Za-z_$][A-Za-z_$]*)+[!?]?$`)
	reNamed    = regexp.MustCompile(`(?i)^[a-z_$]*(?:secret|token|passw|key|credential|hash|auth)[a-z_$]*$`)
	reFiller   = regexp.MustCompile(`^(?:(?:sk-|sk_)?your[-_ a-z]*(?:key|token|secret|password|here|value|id)?[-_ a-z]*|x{3,}|\*{3,}.*|\.{3}|…|change[-_ ]?(?:me|this)|example(?:[-_ ][a-z-_ ]+)?|placeholder|redacted)$`)
)

// isReference reports a value that names where a secret is kept.
func isReference(v string) bool {
	return strings.Contains(v, "(") || reVariable.MatchString(v) || reLookup.MatchString(v) || reMember.MatchString(v) || reNamed.MatchString(v)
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
		if i := strings.Index(m, "/home/"); i >= 0 {
			return m[:i] + "~/" // more follows: "/home/about" is a web page
		}
		if i := strings.Index(m, "/Users/"); i >= 0 {
			return m[:i] + "~"
		}
		return "~"
	})
	s = reLsOwner.ReplaceAllString(s, "${1}user${2}")
	if r.account != nil {
		s = r.account.ReplaceAllString(s, "${1}user${2}")
	}
	for _, p := range r.home {
		s = strings.ReplaceAll(s, sessions.EncodeProjectPath(p)+"-", "-~-")
	}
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
			// Fields that only ever hold our own words, such as a step's kind.
			if v.Type().Field(i).Tag.Get("share") == "fixed" {
				continue
			}
			r.walk(v.Field(i))
		}
	case reflect.Slice:
		for i := 0; i < v.Len(); i++ {
			r.walk(v.Index(i))
		}
	}
}

// isPlaceholder reports a value that stands in for a secret. It looks at the
// whole value: a real password may well start with "$" or "example".
func isPlaceholder(v string) bool {
	v = strings.Trim(v, `"'`)
	l := strings.ToLower(v)
	if l == "" || strings.HasPrefix(l, "[redacted") || reVariable.MatchString(v) || reLookup.MatchString(v) || reFiller.MatchString(l) {
		return true
	}
	switch l {
	case "string", "number", "boolean", "null", "nil", "undefined", "none", "true", "false", "required", "optional", "unknown", "secret", "password", "token":
		return true
	}
	return false
}

func hasDigit(s string) bool { return strings.ContainsAny(s, "0123456789") }

// looksRandom reports whether a long run reads like a generated key: mixed
// case, several digits and high entropy. Hashes in hex, UUIDs, paths and long
// identifiers fail one of those.
func looksRandom(s string) bool {
	if isPath(s) {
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

// Words joined by punctuation, each in one case, a case per hump, or digits.
var rePathPart = regexp.MustCompile(`^(?:[a-z0-9_.+-]*|[A-Z0-9_.+-]*|[-_.+]*(?:(?:[a-z0-9]+|[A-Z0-9]+|[A-Za-z]?[a-z]+(?:[A-Z][a-z]+)*[0-9]{0,3})(?:[-_.+]+|$))+)$`)

// isPath reports whether a run with slashes is made mostly of name-like parts.
// Base64 has slashes too, but its parts are noise.
func isPath(s string) bool {
	parts := strings.Split(s, "/")
	if len(parts) < 2 {
		return false
	}
	named, total := 0, 0
	for _, p := range parts {
		total += len(p)
		if rePathPart.MatchString(p) {
			named += len(p)
		}
	}
	return named*2 > total
}

// logo@2x.png is a file.
var reFileName = regexp.MustCompile(`(?i)\.(?:png|jpe?g|gif|svg|webp|avif|ico|css|scss|js|mjs|ts|tsx|json|map)$`)

func isPersonalEmail(s string) bool {
	l := strings.ToLower(s)
	user, host, _ := strings.Cut(l, "@")
	if user == "git" || strings.Contains(user, "noreply") || reFileName.MatchString(s) {
		return false
	}
	return !strings.HasPrefix(host, "example.") && !strings.HasSuffix(host, ".example") && !strings.HasSuffix(host, ".test")
}

var (
	sensitiveNames = regexp.MustCompile(`(?i)^(?:\.env(?:rc|[-.].+)?|.+\.env|\.dev\.vars(?:\..+)?|\.netrc|\.npmrc|\.pypirc|\.pgpass|\.my\.cnf|\.git-credentials|\.htpasswd|id_(?:rsa|dsa|ecdsa|ed25519)|.+\.(?:pem|key|p12|p8|pfx|jks|keystore|tfvars|tfstate|kdbx)|kubeconfig|auth\.json|(?:credentials|secrets?|service[-_]?account.*)(?:\.(?:json|ya?ml|toml|ini|txt))?)$`)
	sensitiveDirs  = regexp.MustCompile(`(?i)(?:^|/)(?:\.ssh|\.aws|\.gnupg|\.kube|\.docker|\.azure|gcloud)/[^/]`)
	templateNames  = regexp.MustCompile(`(?i)\.(?:example|sample|template|dist|pub)$`)
)

// isSensitivePath reports whether a file usually holds credentials, so its
// content is left out whole instead of trusting the patterns above.
func isSensitivePath(p string) bool {
	p = filepath.ToSlash(p)
	base := path.Base(p)
	if p == "" || templateNames.MatchString(base) {
		return false
	}
	return sensitiveNames.MatchString(base) || sensitiveDirs.MatchString(p)
}

// A glob that takes in dotfiles, such as .e* or .env?.
var reDotGlob = regexp.MustCompile(`^\.(?:e(?:n(?:v.*)?)?)?[*?\[]`)

var (
	reGrepLine    = regexp.MustCompile(`^([^\s:]+?)(?::|-\d+-)`)
	reGrepWindows = regexp.MustCompile(`^([A-Za-z]:[^\s:]+):`)
)

// dropSensitiveLines removes what a search printed from credential files.
func dropSensitiveLines(out string) (string, bool) {
	lines, dropped := strings.Split(out, "\n"), false
	kept := lines[:0]
	for _, l := range lines {
		m := reGrepWindows.FindStringSubmatch(l)
		if m == nil {
			m = reGrepLine.FindStringSubmatch(l)
		}
		if m != nil && isSensitivePath(m[1]) {
			dropped = true
			continue
		}
		kept = append(kept, l)
	}
	return strings.Join(kept, "\n"), dropped
}

var reShellWord = regexp.MustCompile("[^\\s\"'`|&;<>()=]+")

// rePrintsSecrets matches commands whose output is a secret with no name next
// to it, or the whole environment.
var rePrintsSecrets = regexp.MustCompile(`(?m)(?:^|[;&|(]\s*)(?:(?:env|printenv|export -p|set)\s*(?:$|[|;&>)])|printenv\s|gh auth token|security find-(?:generic|internet)-password|op (?:read|item get)|vault (?:kv get|read)|pass show|aws (?:configure get|secretsmanager get-secret-value|ssm get-parameter)|gcloud (?:auth print-|secrets versions access)|kubectl (?:get|describe) secrets?|heroku config|doppler secrets|openssl (?:rand|genrsa|genpkey))`)

// touchesSensitivePath looks for such a file among the words of a command.
func touchesSensitivePath(cmd string) bool {
	if rePrintsSecrets.MatchString(cmd) {
		return true
	}
	for _, w := range reShellWord.FindAllString(cmd, -1) {
		if (strings.ContainsAny(w, "./") || strings.HasPrefix(w, "id_")) && isSensitivePath(w) || reDotGlob.MatchString(path.Base(w)) {
			return true
		}
	}
	return false
}
