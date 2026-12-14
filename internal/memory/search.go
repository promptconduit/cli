package memory

import (
	"math"
	"sort"
	"strings"
	"unicode"
)

// BM25 parameters (the usual defaults).
const (
	bm25K1 = 1.2
	bm25B  = 0.75
)

var stopwords = map[string]bool{
	"a": true, "an": true, "and": true, "are": true, "as": true, "at": true, "be": true, "by": true,
	"do": true, "for": true, "from": true, "how": true, "in": true, "is": true, "it": true, "of": true,
	"on": true, "or": true, "should": true, "that": true, "the": true, "this": true, "to": true,
	"we": true, "what": true, "when": true, "which": true, "with": true,
}

// tokenize lowercases text and splits it into letter/digit words, dropping
// stopwords. A trailing "s" is trimmed from longer words so plurals match.
func tokenize(text string) []string {
	words := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	out := words[:0]
	for _, w := range words {
		if stopwords[w] {
			continue
		}
		if len(w) > 3 && strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss") {
			w = w[:len(w)-1]
		}
		out = append(out, w)
	}
	return out
}

func docText(e Entry) string {
	return e.Body + " " + e.Scope + " " + e.Kind + " " + e.Source
}

// bm25 scores docs against the query terms and returns those with a
// positive score, best first (newer first on ties).
func bm25(query []string, docs []Entry) []Hit {
	if len(docs) == 0 {
		return nil
	}
	tfs := make([]map[string]int, len(docs))
	lens := make([]int, len(docs))
	df := map[string]int{}
	total := 0
	for i, d := range docs {
		toks := tokenize(docText(d))
		tf := map[string]int{}
		for _, t := range toks {
			tf[t]++
		}
		for t := range tf {
			df[t]++
		}
		tfs[i], lens[i] = tf, len(toks)
		total += len(toks)
	}
	avg := float64(total) / float64(len(docs))
	if avg == 0 {
		avg = 1
	}
	n := float64(len(docs))
	uniq := map[string]bool{}
	var hits []Hit
	for i, d := range docs {
		score := 0.0
		for k := range uniq {
			delete(uniq, k)
		}
		for _, q := range query {
			if uniq[q] {
				continue
			}
			uniq[q] = true
			f := float64(tfs[i][q])
			if f == 0 {
				continue
			}
			idf := math.Log(1 + (n-float64(df[q])+0.5)/(float64(df[q])+0.5))
			score += idf * f * (bm25K1 + 1) / (f + bm25K1*(1-bm25B+bm25B*float64(lens[i])/avg))
		}
		if score > 0 {
			hits = append(hits, Hit{Entry: d, Score: math.Round(score*1000) / 1000})
		}
	}
	sort.SliceStable(hits, func(a, b int) bool {
		if hits[a].Score != hits[b].Score {
			return hits[a].Score > hits[b].Score
		}
		return hits[a].ID > hits[b].ID
	})
	return hits
}
