package eventlog

import (
	"bytes"
	"regexp"
)

// RedactionMask replaces any matched secret-looking substring.
const RedactionMask = "***REDACTED***"

// We write the FULL envelope payload to events.ndjson (full fidelity), so the
// only safety pass is a conservative scrub of substrings that look like
// credentials. The envelope body itself never carries the PromptConduit API
// key — that travels in the Authorization header, which is not part of what we
// log here. These patterns mainly guard against a secret a user pasted into a
// prompt (which lands inside native_payload).
//
// Patterns are intentionally narrow to avoid corrupting legitimate payload
// content. Each rule's replacement keeps any captured context groups and masks
// only the secret value, never surrounding JSON.
//
// Performance: this runs inline in the hook over payloads that can be several
// MB, and a regex pass costs far more than a literal search. Each rule
// therefore carries a cheap prefilter, mayMatch, that is a NECESSARY condition
// for the regex to match (it looks for the literal every match must contain).
// A rule whose prefilter fails can't change the payload and is skipped, so the
// output is byte-identical to running every regex unconditionally.
type redactRule struct {
	re       *regexp.Regexp
	replace  []byte
	mayMatch func(b []byte) bool
}

// GitHubToken matches every GitHub token format, without a leading boundary.
// Package share uses it too. In order: installation tokens in either format
// (the newer ghs_<app id>_<JWT> has underscores, dots and dashes), the other
// ghX_ tokens (refresh tokens included), and fine-grained personal tokens.
const GitHubToken = `ghs_[A-Za-z0-9._-]{36,}|gh[oprsu]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}`

// TokenStart is where a token may begin. A token that starts a line in JSON
// follows an escape like \n or \u0007, and one in coloured terminal output
// follows a code like ESC[32m; both end in a character that hides the word
// boundary. ESC may be the raw byte or spelled \u001b, \x1b, \033 or \e. It is
// a capture group: replacements must keep ${1}. Package share uses it too.
// canStartToken is the same rule by hand; change them together.
const TokenStart = `(\b|\\[bfnrt]|\\u[0-9a-fA-F]{4}|(?:\x1b|\\u001[bB]|\\x1[bB]|\\033|\\e)\[[0-9;:?]*[A-Za-z])`

var redactRules = []redactRule{
	// Bearer <token> in any embedded auth string — keep the "Bearer " prefix.
	{
		regexp.MustCompile(`(?i)(bearer\s+)[A-Za-z0-9._\-]{12,}`), []byte(`${1}` + RedactionMask),
		func(b []byte) bool { return containsFoldASCII(b, []byte("bearer")) },
	},
	// sk- provider keys and sk_ PromptConduit keys, in one rule so the hot
	// path scans for "sk" once:
	//   - OpenAI (sk-..., sk-proj-...), Anthropic (sk-ant-api03-...) and
	//     similar. Long keys may carry - and _ in the body; short legacy ones
	//     are 16+ alphanumerics.
	//   - PromptConduit API keys: sk_ followed by hex (64 chars today).
	{
		regexp.MustCompile(TokenStart + `sk(?:-(?:[A-Za-z0-9_-]{20,}|[A-Za-z0-9]{16,}\b)|_[0-9a-fA-F]{32,})`), []byte(`${1}` + RedactionMask),
		skKeyMayMatch,
	},
	// Older PromptConduit-style keys: pc_..., pck_..., pcs_...
	{
		regexp.MustCompile(TokenStart + `pc[ks]?_[A-Za-z0-9]{16,}\b`), []byte(`${1}` + RedactionMask),
		tokenPrefix("pc_", "pck_", "pcs_"),
	},
	// AWS access key IDs.
	{
		regexp.MustCompile(TokenStart + `AKIA[0-9A-Z]{16}\b`), []byte(`${1}` + RedactionMask),
		tokenPrefix("AKIA"),
	},
	// GitHub tokens.
	{
		regexp.MustCompile(TokenStart + `(?:` + GitHubToken + `)`), []byte(`${1}` + RedactionMask),
		tokenPrefix("gho_", "ghp_", "ghr_", "ghs_", "ghu_", "github_pat_"),
	},
	// Generic "<secret-ish key>": "<value>" JSON pairs (api_key, token,
	// password, secret, access_token, ...). Keep the key, mask the value. An
	// escaped quote is part of the value, not its end.
	{
		regexp.MustCompile(`(?i)("(?:[a-z_]*(?:api[_-]?key|secret|token|password)[a-z_]*)"\s*:\s*")(?:[^"\\]|\\(?s:.))+(")`), []byte(`${1}` + RedactionMask + `${2}`),
		secretPairMayMatch,
	},
}

// RedactBody returns a copy of b with well-known secret patterns masked. The
// input is left unmodified. Nothing else is changed or truncated; image data is
// left out separately (OmitImages).
func RedactBody(b []byte) []byte {
	out := b
	copied := false
	for _, rule := range redactRules {
		if !rule.mayMatch(out) {
			continue
		}
		out = rule.re.ReplaceAll(out, rule.replace)
		copied = true
	}
	if !copied {
		// ReplaceAll always returns a fresh slice; keep that contract so a
		// caller can never alias (and mutate) the input through the result.
		out = append([]byte(nil), b...)
	}
	return out
}

// tokenPrefix returns a prefilter that is true when b contains any literal at
// a place where TokenStart matches.
func tokenPrefix(lits ...string) func([]byte) bool {
	bs := make([][]byte, len(lits))
	for i, l := range lits {
		bs[i] = []byte(l)
	}
	return func(b []byte) bool {
		for _, l := range bs {
			for from := 0; ; {
				i := bytes.Index(b[from:], l)
				if i < 0 {
					break
				}
				if canStartToken(b, from+i) {
					return true
				}
				from += i + 1
			}
		}
		return false
	}
}

// skKeyMayMatch is true when b contains "sk-" or "sk_" at a place where
// TokenStart matches (one pass over b). Words like task- don't count.
func skKeyMayMatch(b []byte) bool {
	for from := 0; ; {
		i := bytes.Index(b[from:], []byte("sk"))
		if i < 0 {
			return false
		}
		at := from + i
		if at+2 >= len(b) {
			return false
		}
		if c := b[at+2]; (c == '-' || c == '_') && canStartToken(b, at) {
			return true
		}
		from = at + 1
	}
}

// canStartToken reports whether TokenStart matches right before b[i], where
// b[i] is a word character.
func canStartToken(b []byte, i int) bool {
	if i == 0 {
		return true
	}
	c := b[i-1]
	if !isASCIILetter(c) && (c < '0' || c > '9') && c != '_' {
		return true
	}
	if i > 1 && b[i-2] == '\\' && bytes.IndexByte([]byte("bfnrt"), c) >= 0 {
		return true
	}
	return endsWithUnicodeEscape(b[:i]) || endsWithTerminalCode(b[:i])
}

// endsWithUnicodeEscape reports whether b ends with \uXXXX.
func endsWithUnicodeEscape(b []byte) bool {
	n := len(b) - 6
	if n < 0 || b[n] != '\\' || b[n+1] != 'u' {
		return false
	}
	for _, c := range b[n+2:] {
		if (c < '0' || c > '9') && (c|0x20 < 'a' || c|0x20 > 'f') {
			return false
		}
	}
	return true
}

// escSpellings are the ways TokenStart lets ESC be written.
var escSpellings = [][]byte{
	{0x1b}, []byte(`\u001b`), []byte(`\u001B`), []byte(`\x1b`), []byte(`\x1B`), []byte(`\033`), []byte(`\e`),
}

// endsWithTerminalCode reports whether b ends with ESC [ parameters letter.
func endsWithTerminalCode(b []byte) bool {
	n := len(b) - 1
	if n < 0 || !isASCIILetter(b[n]) {
		return false
	}
	for n--; n >= 0 && (b[n] >= '0' && b[n] <= '9' || b[n] == ';' || b[n] == ':' || b[n] == '?'); n-- {
	}
	if n < 0 || b[n] != '[' {
		return false
	}
	for _, esc := range escSpellings {
		if bytes.HasSuffix(b[:n], esc) {
			return true
		}
	}
	return false
}

// foldTraps are the only non-ASCII runes that Go's (?i) matching folds onto
// ASCII letters: U+212A KELVIN SIGN (k/K) and U+017F LATIN SMALL LETTER LONG S
// (s/S). The ASCII-only case-insensitive prefilters below can't see them, so a
// payload containing either always runs the case-insensitive regexes.
var foldTraps = [][]byte{[]byte("K"), []byte("ſ")}

func hasFoldTrap(b []byte) bool {
	for _, t := range foldTraps {
		if bytes.Contains(b, t) {
			return true
		}
	}
	return false
}

// secretPairMayMatch is the generic rule's prefilter. Every match contains
// (case-insensitively) one of key/secret/token/password, followed by
// [a-z_]* and then `"`, optional whitespace, `:`, optional whitespace, `"`.
// So unless some occurrence of a needle is followed by exactly that shape the
// regex can't match. This skips the common `"input_tokens": 123` case.
func secretPairMayMatch(b []byte) bool {
	if hasFoldTrap(b) {
		return true
	}
	for _, needle := range secretNeedles {
		found := false
		forEachFoldASCII(b, needle, func(i int) bool {
			found = pairTailFollows(b, i+len(needle))
			return !found
		})
		if found {
			return true
		}
	}
	return false
}

// secretNeedles: one literal every alternative of the generic rule contains
// ("api[_-]?key" always contains "key").
var secretNeedles = [][]byte{[]byte("key"), []byte("secret"), []byte("token"), []byte("password")}

// pairTailFollows reports whether b[j:] starts with [A-Za-z_]* `"` \s* `:` \s* `"`
// (RE2's \s is [\t\n\f\r ]).
func pairTailFollows(b []byte, j int) bool {
	for j < len(b) && (isASCIILetter(b[j]) || b[j] == '_') {
		j++
	}
	if j >= len(b) || b[j] != '"' {
		return false
	}
	j = skipRE2Space(b, j+1)
	if j >= len(b) || b[j] != ':' {
		return false
	}
	j = skipRE2Space(b, j+1)
	return j < len(b) && b[j] == '"'
}

func skipRE2Space(b []byte, j int) int {
	for j < len(b) {
		switch b[j] {
		case '\t', '\n', '\f', '\r', ' ':
			j++
		default:
			return j
		}
	}
	return j
}

func isASCIILetter(c byte) bool { return (c|0x20) >= 'a' && (c|0x20) <= 'z' }

// containsFoldASCII reports whether b contains needle (lowercase ASCII
// letters) under ASCII case folding.
func containsFoldASCII(b, needle []byte) bool {
	found := false
	forEachFoldASCII(b, needle, func(int) bool { found = true; return false })
	return found
}

// forEachFoldASCII calls fn with the index of every ASCII-case-insensitive
// occurrence of needle (non-empty, lowercase ASCII letters) in b, in order,
// until fn returns false. It hops between candidate first bytes with
// bytes.IndexByte, caching the next position of each case so the whole walk
// stays linear (and close to memchr speed on a miss).
func forEachFoldASCII(b, needle []byte, fn func(i int) bool) {
	end := len(b) - len(needle) + 1 // candidates start before end
	if end <= 0 {
		return
	}
	lo, up := needle[0], needle[0]&^0x20
	next := func(c byte, from int) int {
		if i := bytes.IndexByte(b[from:end], c); i >= 0 {
			return from + i
		}
		return -1
	}
	nLo, nUp := next(lo, 0), next(up, 0)
	for nLo >= 0 || nUp >= 0 {
		at := nLo
		if at < 0 || (nUp >= 0 && nUp < at) {
			at = nUp
		}
		if equalFoldASCII(b[at:at+len(needle)], needle) && !fn(at) {
			return
		}
		if at+1 >= end {
			return
		}
		if nLo == at {
			nLo = next(lo, at+1)
		}
		if nUp == at {
			nUp = next(up, at+1)
		}
	}
}

func equalFoldASCII(s, lowerNeedle []byte) bool {
	for i, c := range lowerNeedle {
		if s[i]|0x20 != c {
			return false
		}
	}
	return true
}
