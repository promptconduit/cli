package memory

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"sort"
)

// Embedder turns text into a unit-length vector. Name identifies the model,
// so cached vectors from another model are never mixed in.
type Embedder interface {
	Name() string
	Embed(text string) ([]float32, error)
}

// VectorsFile caches entry vectors in Dir, keyed by id and updated_at. It is
// derived data: deleting it only costs re-embedding on the next search. Sync
// reads only *.md files, so it never leaves the machine.
const VectorsFile = ".vectors.json"

// NoEmbeddingsFile turns semantic search off when it exists in Dir.
const NoEmbeddingsFile = ".no-embeddings"

// Hybrid ranking parameters. rrfK is the usual reciprocal rank fusion
// constant (the eval in testdata/eval.json scores the same for k from 5 to
// 60). minSimilarity keeps clearly unrelated entries out of the semantic
// list: with potion-base-8M the right entry for a paraphrased question
// usually scores 0.25-0.65 and unrelated ones below 0.2.
const (
	rrfK          = 60
	minSimilarity = 0.2
)

// Ranking modes reported by SearchRanked.
const (
	RankingHybrid  = "hybrid"
	RankingKeyword = "keyword"
)

// EmbeddingsEnabled reports whether semantic search is on (the default).
func (s *Store) EmbeddingsEnabled() bool {
	_, err := os.Stat(filepath.Join(s.Dir, NoEmbeddingsFile))
	return errors.Is(err, os.ErrNotExist)
}

// SetEmbeddingsEnabled turns semantic search on or off.
func (s *Store) SetEmbeddingsEnabled(on bool) error {
	p := filepath.Join(s.Dir, NoEmbeddingsFile)
	if on {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(p, []byte("semantic memory search is off; delete this file or run: promptconduit memory embeddings on\n"), 0o600)
}

type vectorCache struct {
	Model   string                 `json:"model"`
	Entries map[string]cachedEntry `json:"entries"`
}

type cachedEntry struct {
	UpdatedAt string `json:"updated_at"`
	Vector    string `json:"v"` // base64 of little-endian float32s
}

func (s *Store) loadVectors(model string) *vectorCache {
	vc := &vectorCache{Model: model, Entries: map[string]cachedEntry{}}
	data, err := os.ReadFile(filepath.Join(s.Dir, VectorsFile))
	if err != nil {
		return vc
	}
	var got vectorCache
	if json.Unmarshal(data, &got) != nil || got.Model != model || got.Entries == nil {
		return vc
	}
	return &got
}

func (s *Store) saveVectors(vc *vectorCache) error {
	data, err := json.Marshal(vc)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.Dir, ".tmp-vectors-*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(s.Dir, VectorsFile))
}

func encodeVector(v []float32) string {
	b := make([]byte, 4*len(v))
	for i, x := range v {
		binary.LittleEndian.PutUint32(b[i*4:], math.Float32bits(x))
	}
	return base64.StdEncoding.EncodeToString(b)
}

func decodeVector(s string) []float32 {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(b)%4 != 0 {
		return nil
	}
	v := make([]float32, len(b)/4)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:]))
	}
	return v
}

// vectorsFor returns a vector per doc (nil where the text has none),
// embedding only entries that are new or changed since the cache was
// written, and saving the cache when it changed.
func (s *Store) vectorsFor(docs []Entry) ([][]float32, error) {
	vc := s.loadVectors(s.Embedder.Name())
	out := make([][]float32, len(docs))
	dirty := false
	for i, d := range docs {
		if c, ok := vc.Entries[d.ID]; ok && c.UpdatedAt == d.UpdatedAt {
			out[i] = decodeVector(c.Vector)
			if out[i] != nil || c.Vector == "" {
				continue
			}
		}
		v, err := s.Embedder.Embed(embedText(d))
		if err != nil {
			return nil, err
		}
		out[i] = v
		vc.Entries[d.ID] = cachedEntry{UpdatedAt: d.UpdatedAt, Vector: encodeVector(v)}
		dirty = true
	}
	if dirty {
		_ = s.saveVectors(vc) // a cache: failing to save only costs time later
	}
	return out, nil
}

// embedText is what an entry's vector is computed from: the body carries the
// meaning; the scope and kind are left out so they don't pull unrelated
// entries together.
func embedText(e Entry) string { return e.Body }

// cacheVector embeds one freshly written entry so the next search finds its
// vector ready. Best-effort: search embeds anything missing anyway.
func (s *Store) cacheVector(e Entry) {
	if s.Embedder == nil || e.Deleted {
		return
	}
	_, _ = s.vectorsFor([]Entry{e})
}

// semantic ranks docs by cosine similarity to the query vector, keeping
// those at or above minSimilarity, best first.
func semantic(qv []float32, docs []Entry, vecs [][]float32) []Hit {
	var hits []Hit
	for i, d := range docs {
		sim := dot(qv, vecs[i])
		if sim >= minSimilarity {
			hits = append(hits, Hit{Entry: d, Similarity: math.Round(sim*1000) / 1000})
		}
	}
	sort.SliceStable(hits, func(a, b int) bool {
		if hits[a].Similarity != hits[b].Similarity {
			return hits[a].Similarity > hits[b].Similarity
		}
		return hits[a].ID > hits[b].ID
	})
	return hits
}

func dot(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var s float64
	for i := range a {
		s += float64(a[i]) * float64(b[i])
	}
	return s
}

// fuse merges the keyword and semantic rankings with reciprocal rank fusion:
// each list adds 1/(rrfK+rank) to an entry's score. Score becomes the fused
// score; Similarity is kept from the semantic list.
func fuse(keyword, sem []Hit) []Hit {
	type acc struct {
		hit   Hit
		score float64
	}
	by := map[string]*acc{}
	var order []string
	add := func(list []Hit, fromSem bool) {
		for rank, h := range list {
			a, ok := by[h.ID]
			if !ok {
				a = &acc{hit: h}
				a.hit.Score = 0
				by[h.ID] = a
				order = append(order, h.ID)
			}
			if fromSem {
				a.hit.Similarity = h.Similarity
			} else {
				a.hit.Keyword = h.Score
			}
			a.score += 1 / float64(rrfK+rank+1)
		}
	}
	add(keyword, false)
	add(sem, true)
	out := make([]Hit, 0, len(order))
	for _, id := range order {
		a := by[id]
		a.hit.Score = math.Round(a.score*1e5) / 1e5
		out = append(out, a.hit)
	}
	sort.SliceStable(out, func(a, b int) bool {
		if out[a].Score != out[b].Score {
			return out[a].Score > out[b].Score
		}
		if out[a].Similarity != out[b].Similarity {
			return out[a].Similarity > out[b].Similarity
		}
		return out[a].ID > out[b].ID
	})
	return out
}
