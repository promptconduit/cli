package memory

import (
	"encoding/json"
	"flag"
	"os"
	"testing"
	"time"

	"github.com/promptconduit/cli/internal/memory/embed"
)

// evalModel points the eval at a downloaded embedding model, e.g.
//
//	go test ./internal/memory -run TestSearchEval -v -args -embed-model ~/.promptconduit/models/potion-base-8M
//
// Without it the eval measures keyword ranking only.
var evalModel = flag.String("embed-model", "", "embedding model dir for TestSearchEval")

type evalSet struct {
	Entries []struct {
		Key, Scope, Kind, Body string
	} `json:"entries"`
	Queries []struct {
		Q    string `json:"q"`
		Want string `json:"want"`
	} `json:"queries"`
}

func loadEval(t *testing.T, s *Store) (evalSet, map[string]string) {
	t.Helper()
	data, err := os.ReadFile("testdata/eval.json")
	if err != nil {
		t.Fatal(err)
	}
	var set evalSet
	if err := json.Unmarshal(data, &set); err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{} // entry id -> key
	for _, e := range set.Entries {
		w, err := s.Write(Entry{Body: e.Body, Scope: e.Scope, Kind: e.Kind})
		if err != nil {
			t.Fatal(err)
		}
		ids[w.ID] = e.Key
	}
	return set, ids
}

// recallAt returns how many queries find their entry in the top k, and the
// mean reciprocal rank.
func recallAt(t *testing.T, s *Store, set evalSet, ids map[string]string, k int, keyword bool) (int, float64) {
	t.Helper()
	found, mrr := 0, 0.0
	for _, q := range set.Queries {
		hits, _, err := s.SearchRanked(q.Q, Filter{Limit: k, Keyword: keyword})
		if err != nil {
			t.Fatal(err)
		}
		rank := 0
		for i, h := range hits {
			if ids[h.ID] == q.Want {
				rank = i + 1
				break
			}
		}
		if rank > 0 {
			found++
			mrr += 1 / float64(rank)
		} else if testing.Verbose() {
			t.Logf("miss (keyword=%v): %q wants %s", keyword, q.Q, q.Want)
		}
	}
	return found, mrr / float64(len(set.Queries))
}

func TestSearchEval(t *testing.T) {
	s := New(t.TempDir())
	tick := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { tick = tick.Add(time.Second); return tick }
	if *evalModel != "" {
		m, err := embed.Load(*evalModel)
		if err != nil {
			t.Fatalf("loading %s: %v", *evalModel, err)
		}
		defer func() { _ = m.Close() }()
		s.Embedder = m
	}
	set, ids := loadEval(t, s)
	if len(set.Queries) < 30 {
		t.Fatalf("the eval needs about 30 queries, has %d", len(set.Queries))
	}
	kw, kwMRR := recallAt(t, s, set, ids, 5, true)
	t.Logf("keyword (BM25): recall@5 %d/%d = %.1f%%, MRR %.3f", kw, len(set.Queries), 100*float64(kw)/float64(len(set.Queries)), kwMRR)
	if s.Embedder == nil {
		return
	}
	hy, hyMRR := recallAt(t, s, set, ids, 5, false)
	t.Logf("hybrid (BM25 + %s, RRF): recall@5 %d/%d = %.1f%%, MRR %.3f", s.Embedder.Name(), hy, len(set.Queries), 100*float64(hy)/float64(len(set.Queries)), hyMRR)
	if hy <= kw {
		t.Errorf("hybrid recall@5 %d is not above keyword %d", hy, kw)
	}
}
