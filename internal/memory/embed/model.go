// Package embed turns short texts into vectors with a small static embedding
// model (Model2Vec format: a WordPiece vocabulary plus one vector per token,
// mean-pooled and L2-normalized). It is pure Go, so the CLI binary stays
// CGO-free and small: the model is a separate download (see Download), not
// embedded, and reading it touches only the rows a text needs.
package embed

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// File names inside a model directory.
const (
	VocabFile   = "vocab.txt"
	WeightsFile = "model.safetensors"
)

// ErrNoModel is returned by Load when the model directory has no model.
var ErrNoModel = errors.New("the embedding model is not downloaded")

// Model is an open static embedding model. It is safe for concurrent use.
type Model struct {
	name string
	Dim  int

	tok    tokenizer
	f      *os.File
	offset int64 // where the embedding matrix starts in the file
	rows   int

	mu    sync.Mutex
	cache map[int][]float32
}

// Load opens the model in dir. It reads the vocabulary and the safetensors
// header; token vectors are read from disk on demand.
func Load(dir string) (*Model, error) {
	vocab, err := readVocab(filepath.Join(dir, VocabFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNoModel
	}
	if err != nil {
		return nil, err
	}
	f, err := os.Open(filepath.Join(dir, WeightsFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNoModel
	}
	if err != nil {
		return nil, err
	}
	m := &Model{name: filepath.Base(dir), tok: tokenizer{vocab: vocab}, f: f, cache: map[int][]float32{}}
	if err := m.readHeader(); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("embedding model %s: %w", dir, err)
	}
	if m.rows < len(vocab) {
		_ = f.Close()
		return nil, fmt.Errorf("embedding model %s: %d vectors for %d tokens", dir, m.rows, len(vocab))
	}
	return m, nil
}

// Close releases the model file.
func (m *Model) Close() error { return m.f.Close() }

func readVocab(path string) (map[string]int, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	vocab := map[string]int{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1024), 1<<20)
	for i := 0; sc.Scan(); i++ {
		tok := strings.TrimRight(sc.Text(), "\r")
		if _, dup := vocab[tok]; !dup {
			vocab[tok] = i
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(vocab) == 0 {
		return nil, errors.New("empty vocabulary")
	}
	return vocab, nil
}

// readHeader parses the safetensors header: an 8-byte little-endian length,
// then JSON naming one F32 tensor of shape [rows, dim].
func (m *Model) readHeader() error {
	var n [8]byte
	if _, err := m.f.ReadAt(n[:], 0); err != nil {
		return err
	}
	size := binary.LittleEndian.Uint64(n[:])
	if size == 0 || size > 1<<20 {
		return fmt.Errorf("bad safetensors header length %d", size)
	}
	hb := make([]byte, size)
	if _, err := m.f.ReadAt(hb, 8); err != nil {
		return err
	}
	var head map[string]json.RawMessage
	if err := json.Unmarshal(hb, &head); err != nil {
		return fmt.Errorf("bad safetensors header: %w", err)
	}
	var t struct {
		Dtype   string  `json:"dtype"`
		Shape   []int   `json:"shape"`
		Offsets []int64 `json:"data_offsets"`
	}
	raw, ok := head["embeddings"]
	if !ok {
		return errors.New(`no "embeddings" tensor`)
	}
	if err := json.Unmarshal(raw, &t); err != nil {
		return err
	}
	if t.Dtype != "F32" || len(t.Shape) != 2 || len(t.Offsets) != 2 || t.Shape[0] <= 0 || t.Shape[1] <= 0 {
		return fmt.Errorf("unsupported tensor %s %v", t.Dtype, t.Shape)
	}
	if t.Offsets[1]-t.Offsets[0] != int64(t.Shape[0])*int64(t.Shape[1])*4 {
		return errors.New("tensor size does not match its shape")
	}
	st, err := m.f.Stat()
	if err != nil {
		return err
	}
	m.offset = 8 + int64(size) + t.Offsets[0]
	if st.Size() < m.offset+int64(t.Shape[0])*int64(t.Shape[1])*4 {
		return errors.New("the weights file is truncated")
	}
	m.rows, m.Dim = t.Shape[0], t.Shape[1]
	return nil
}

func (m *Model) row(id int) ([]float32, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if v, ok := m.cache[id]; ok {
		return v, nil
	}
	buf := make([]byte, m.Dim*4)
	if _, err := m.f.ReadAt(buf, m.offset+int64(id)*int64(m.Dim)*4); err != nil {
		return nil, err
	}
	v := make([]float32, m.Dim)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(buf[i*4:]))
	}
	m.cache[id] = v
	return v, nil
}

// Embed returns the unit-length vector for text, or nil when no token of the
// text is in the vocabulary.
func (m *Model) Embed(text string) ([]float32, error) {
	ids := m.tok.ids(text)
	if len(ids) == 0 {
		return nil, nil
	}
	sum := make([]float64, m.Dim)
	for _, id := range ids {
		if id < 0 || id >= m.rows {
			continue
		}
		v, err := m.row(id)
		if err != nil {
			return nil, err
		}
		for i, x := range v {
			sum[i] += float64(x)
		}
	}
	var norm float64
	for i := range sum {
		sum[i] /= float64(len(ids))
		norm += sum[i] * sum[i]
	}
	if norm == 0 {
		return nil, nil
	}
	norm = math.Sqrt(norm)
	out := make([]float32, m.Dim)
	for i := range sum {
		out[i] = float32(sum[i] / norm)
	}
	return out, nil
}

// Cosine is the cosine similarity of two unit vectors (their dot product);
// 0 when either is missing or their lengths differ.
func Cosine(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var s float64
	for i := range a {
		s += float64(a[i]) * float64(b[i])
	}
	return s
}

// Name is the model's name (its directory name), which keys cached vectors.
func (m *Model) Name() string { return m.name }

// WriteModel saves a model in the format Load reads: vocab.txt (one token per
// line, the line number is its id) and model.safetensors holding vecs as an
// F32 "embeddings" tensor. It is how tests build small models.
func WriteModel(dir string, vocab []string, vecs [][]float32) error {
	if len(vocab) == 0 || len(vecs) != len(vocab) {
		return errors.New("need one vector per token")
	}
	dim := len(vecs[0])
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, VocabFile), []byte(strings.Join(vocab, "\n")+"\n"), 0o600); err != nil {
		return err
	}
	size := int64(len(vecs)) * int64(dim) * 4
	head, err := json.Marshal(map[string]interface{}{
		"embeddings": map[string]interface{}{"dtype": "F32", "shape": []int{len(vecs), dim}, "data_offsets": []int64{0, size}},
	})
	if err != nil {
		return err
	}
	buf := make([]byte, 8, 8+len(head)+int(size))
	binary.LittleEndian.PutUint64(buf, uint64(len(head)))
	buf = append(buf, head...)
	for _, v := range vecs {
		if len(v) != dim {
			return errors.New("vectors differ in length")
		}
		for _, x := range v {
			buf = binary.LittleEndian.AppendUint32(buf, math.Float32bits(x))
		}
	}
	return os.WriteFile(filepath.Join(dir, WeightsFile), buf, 0o600)
}
