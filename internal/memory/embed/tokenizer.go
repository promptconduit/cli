package embed

import (
	"strings"
	"unicode"
)

// maxWordChars matches the WordPiece max_input_chars_per_word of BERT
// tokenizers: longer words become the unknown token.
const maxWordChars = 100

// tokenizer is an uncased BERT WordPiece tokenizer (the BertNormalizer with
// lowercase and accent stripping, the BertPreTokenizer, then greedy
// longest-match WordPiece with a "##" continuation prefix). It returns vocab
// ids and drops unknown words, like model2vec does.
type tokenizer struct {
	vocab map[string]int
}

func (t *tokenizer) ids(text string) []int {
	var out []int
	for _, w := range preTokenize(normalize(text)) {
		out = append(out, t.wordPiece(w)...)
	}
	return out
}

// wordPiece splits one pre-token into vocab ids; nil when it can't.
func (t *tokenizer) wordPiece(w string) []int {
	r := []rune(w)
	if len(r) > maxWordChars {
		return nil
	}
	var out []int
	for start := 0; start < len(r); {
		end := len(r)
		id := -1
		for end > start {
			piece := string(r[start:end])
			if start > 0 {
				piece = "##" + piece
			}
			if v, ok := t.vocab[piece]; ok {
				id = v
				break
			}
			end--
		}
		if id < 0 {
			return nil // the whole word is unknown
		}
		out = append(out, id)
		start = end
	}
	return out
}

// normalize does what the BertNormalizer does for an uncased model: drop
// control characters, turn whitespace into spaces, put spaces around CJK
// ideographs, lowercase, and strip accents.
func normalize(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	for _, r := range text {
		switch {
		case r == 0 || r == 0xfffd || isControl(r):
			continue
		case isWhitespace(r):
			b.WriteRune(' ')
		case isCJK(r):
			b.WriteRune(' ')
			b.WriteRune(r)
			b.WriteRune(' ')
		default:
			r = unicode.ToLower(r)
			if base, ok := stripAccent(r); ok {
				if base != 0 {
					b.WriteRune(base)
				}
				continue
			}
			b.WriteRune(r)
		}
	}
	return b.String()
}

// preTokenize splits on whitespace and makes every punctuation character its
// own token (the BertPreTokenizer).
func preTokenize(text string) []string {
	var out []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	for _, r := range text {
		switch {
		case r == ' ':
			flush()
		case isPunct(r):
			flush()
			out = append(out, string(r))
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	return out
}

func isWhitespace(r rune) bool {
	if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
		return true
	}
	return unicode.Is(unicode.Zs, r)
}

func isControl(r rune) bool {
	if r == '\t' || r == '\n' || r == '\r' {
		return false
	}
	return unicode.In(r, unicode.Cc, unicode.Cf, unicode.Co, unicode.Cs)
}

func isPunct(r rune) bool {
	if (r >= 33 && r <= 47) || (r >= 58 && r <= 64) || (r >= 91 && r <= 96) || (r >= 123 && r <= 126) {
		return true
	}
	return unicode.IsPunct(r)
}

func isCJK(r rune) bool {
	return (r >= 0x4E00 && r <= 0x9FFF) || (r >= 0x3400 && r <= 0x4DBF) ||
		(r >= 0x20000 && r <= 0x2A6DF) || (r >= 0x2A700 && r <= 0x2B73F) ||
		(r >= 0x2B740 && r <= 0x2B81F) || (r >= 0x2B820 && r <= 0x2CEAF) ||
		(r >= 0xF900 && r <= 0xFAFF) || (r >= 0x2F800 && r <= 0x2FA1F)
}

// stripAccent maps a lowercase accented Latin letter to its base letter, and
// drops a lone combining mark (base 0). Without a Unicode normalization
// library this covers Latin-1 and Latin Extended-A, which is what memory text
// has in practice; other letters pass through unchanged.
func stripAccent(r rune) (rune, bool) {
	if r >= 0x0300 && r <= 0x036F { // combining diacritical marks
		return 0, true
	}
	if b, ok := accentBase[r]; ok {
		return b, true
	}
	return r, false
}

var accentBase = func() map[rune]rune {
	groups := map[rune]string{
		'a': "àáâãäåāăą",
		'c': "çćĉċč",
		'd': "ď",
		'e': "èéêëēĕėęě",
		'g': "ĝğġģ",
		'h': "ĥ",
		'i': "ìíîïĩīĭįı",
		'j': "ĵ",
		'k': "ķ",
		'l': "ĺļľ",
		'n': "ñńņňŉ",
		'o': "òóôõöōŏő",
		'r': "ŕŗř",
		's': "śŝşš",
		't': "ţťŧ",
		'u': "ùúûüũūŭůűų",
		'w': "ŵ",
		'y': "ýÿŷ",
		'z': "źżž",
	}
	m := map[rune]rune{}
	for base, accented := range groups {
		for _, r := range accented {
			m[r] = base
		}
	}
	return m
}()
