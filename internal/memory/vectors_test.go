package memory

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// conceptEmbedder maps words to concept axes so tests can say which texts
// mean the same thing without a real model.
type conceptEmbedder struct {
	calls int
	fail  bool
}

var concepts = map[string]int{
	"merge": 0, "merges": 0, "pr": 0, "prs": 0, "pull": 0, "request": 0, "requests": 0, "review": 0,
	"deploy": 1, "ship": 1, "production": 1, "release": 1,
	"port": 2, "server": 2,
	"logo": 3, "brand": 3, "mark": 3,
}

func (c *conceptEmbedder) Name() string { return "concepts" }

func (c *conceptEmbedder) Embed(text string) ([]float32, error) {
	c.calls++
	if c.fail {
		return nil, errors.New("model broke")
	}
	v := make([]float32, 4)
	hit := false
	for _, w := range strings.Fields(strings.ToLower(text)) {
		w = strings.Trim(w, ".,?!;:")
		if i, ok := concepts[w]; ok {
			v[i]++
			hit = true
		}
	}
	if !hit {
		return nil, nil
	}
	var n float64
	for _, x := range v {
		n += float64(x * x)
	}
	for i := range v {
		v[i] = float32(float64(v[i]) / math.Sqrt(n))
	}
	return v, nil
}

func TestHybridFindsParaphrase(t *testing.T) {
	s := testStore(t)
	emb := &conceptEmbedder{}
	s.Embedder = emb
	merge, _ := s.Write(Entry{Body: "Merge your own PRs once CI is green.", Kind: KindDecision})
	ship, _ := s.Write(Entry{Body: "Ship right after the merge, then check the live site."})
	_, _ = s.Write(Entry{Body: "The dev server runs on port 4005."})

	// No shared words with any entry: keyword ranking finds nothing.
	if hits, ranking, _ := s.SearchRanked("who reviews pull requests", Filter{Keyword: true}); len(hits) != 0 || ranking != RankingKeyword {
		t.Fatalf("keyword: %d hits, ranking %s", len(hits), ranking)
	}
	hits, ranking, err := s.SearchRanked("who reviews pull requests", Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if ranking != RankingHybrid || len(hits) == 0 || hits[0].ID != merge.ID {
		t.Fatalf("hybrid: ranking %s hits %+v", ranking, hits)
	}
	if hits[0].Similarity <= 0 || hits[0].Keyword != 0 {
		t.Errorf("a semantic-only hit carries its similarity and no keyword score: %+v", hits[0])
	}

	// An entry found by both rankings outranks one found by only one.
	hits, _, _ = s.SearchRanked("deploy merge", Filter{})
	if len(hits) < 2 || hits[0].ID != ship.ID {
		t.Fatalf("fused order: %+v", hits)
	}
	if hits[0].Keyword == 0 || hits[0].Similarity == 0 {
		t.Errorf("a hit from both lists carries both scores: %+v", hits[0])
	}

	// Limit applies after fusion.
	if hits, _, _ := s.SearchRanked("deploy merge", Filter{Limit: 1}); len(hits) != 1 {
		t.Errorf("limit: %d hits", len(hits))
	}
}

func TestVectorCacheReusesAndRefreshes(t *testing.T) {
	s := testStore(t)
	emb := &conceptEmbedder{}
	s.Embedder = emb
	a, _ := s.Write(Entry{Body: "Merge your own PRs."})
	_, _ = s.Write(Entry{Body: "Deploy after merge."})
	if emb.calls != 2 {
		t.Fatalf("write should embed each entry once, got %d calls", emb.calls)
	}
	if _, err := os.Stat(filepath.Join(s.Dir, VectorsFile)); err != nil {
		t.Fatal(err)
	}
	emb.calls = 0
	_, _, _ = s.SearchRanked("pull request", Filter{})
	if emb.calls != 1 {
		t.Errorf("search should embed only the query when the cache is fresh, got %d calls", emb.calls)
	}

	// A changed entry (new updated_at) is embedded again; a new model starts over.
	if _, err := s.Delete(a.ID); err != nil {
		t.Fatal(err)
	}
	_, _ = s.Write(Entry{Body: "Merge with a review."})
	vc := s.loadVectors("concepts")
	if len(vc.Entries) != 3 {
		t.Errorf("cache entries: %d", len(vc.Entries))
	}
	if other := s.loadVectors("another-model"); len(other.Entries) != 0 {
		t.Error("vectors from another model must not be reused")
	}
}

func TestHybridFallsBackToKeyword(t *testing.T) {
	s := testStore(t)
	_, _ = s.Write(Entry{Body: "Merge your own PRs."})
	s.Embedder = &conceptEmbedder{fail: true}
	hits, ranking, err := s.SearchRanked("merge", Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if ranking != RankingKeyword || len(hits) != 1 || hits[0].Score <= 0 {
		t.Errorf("a broken model should fall back to keyword ranking: %s %+v", ranking, hits)
	}
}

func TestEmbeddingsSwitch(t *testing.T) {
	s := testStore(t)
	if !s.EmbeddingsEnabled() {
		t.Fatal("on by default")
	}
	if err := s.SetEmbeddingsEnabled(false); err != nil {
		t.Fatal(err)
	}
	if s.EmbeddingsEnabled() {
		t.Fatal("still on")
	}
	if err := s.SetEmbeddingsEnabled(true); err != nil || !s.EmbeddingsEnabled() {
		t.Fatalf("back on: %v", err)
	}
}

func TestTopRelevantRanksByProject(t *testing.T) {
	s := testStore(t)
	billing, _ := s.Write(Entry{Body: "Stripe webhooks must verify the signing secret.", Kind: KindFact})
	generic, _ := s.Write(Entry{Body: "Always write full URLs in summaries.", Kind: KindDecision})
	own, _ := s.Write(Entry{Body: "Run migrations after a backup.", Scope: "acme-billing", Kind: KindFact})

	plain, _ := s.TopRelevant([]string{"acme-billing"}, "", 0)
	if plain[0].ID != own.ID || plain[1].ID != generic.ID {
		t.Fatalf("Top order changed: %v", ids(plain))
	}
	got, _ := s.TopRelevant([]string{"acme-billing"}, "acme-billing: payments with Stripe webhooks", 0)
	if got[0].ID != own.ID || got[1].ID != billing.ID || got[2].ID != generic.ID {
		t.Errorf("relevant portfolio entries should come first: %v", ids(got))
	}
	top1, _ := s.TopRelevant([]string{"other"}, "stripe", 1)
	if len(top1) != 1 || top1[0].ID != billing.ID {
		t.Errorf("the limit should keep the relevant entry: %v", ids(top1))
	}
}

func ids(es []Entry) []string {
	out := make([]string, len(es))
	for i, e := range es {
		out[i] = e.ID
	}
	return out
}
