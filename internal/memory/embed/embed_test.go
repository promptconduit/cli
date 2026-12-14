package embed

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// testVocab is a slice of a BERT uncased vocabulary, enough for the
// tokenizer cases below.
var testVocab = []string{"[PAD]", "[UNK]", "merge", "your", "own", "pr", "##s", "once", "ci", "is", "green", ".", "cafe", "naive", "resume", ",", "de", "##ja", "-", "vu", "!", "日", "本", "語", "test", "_", "case"}

func vocabMap() map[string]int {
	m := map[string]int{}
	for i, t := range testVocab {
		m[t] = i
	}
	return m
}

func toks(ids []int) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = testVocab[id]
	}
	return out
}

// The expected splits match the Hugging Face tokenizer of potion-base-8M
// (checked against model2vec when this was written).
func TestTokenizer(t *testing.T) {
	tk := tokenizer{vocab: vocabMap()}
	cases := map[string][]string{
		"Merge your own PRs once CI is green.":      {"merge", "your", "own", "pr", "##s", "once", "ci", "is", "green", "."},
		"Café naïve résumé, déjà-vu! 日本語":           {"cafe", "naive", "resume", ",", "de", "##ja", "-", "vu", "!", "日", "本", "語"},
		"test_case\tMERGE\u200b":                    {"test", "_", "case", "merge"},
		"zzzunknown merge":                          {"merge"}, // unknown words drop out
		strings.Repeat("a", maxWordChars+1) + " ci": {"ci"},
	}
	for in, want := range cases {
		if got := toks(tk.ids(in)); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: got %v, want %v", in, got, want)
		}
	}
}

func writeTestModel(t *testing.T, dir string) {
	t.Helper()
	vecs := make([][]float32, len(testVocab))
	for i := range vecs {
		vecs[i] = []float32{float32(i), 1, 0}
	}
	vecs[2] = []float32{0, 0, 3} // "merge"
	if err := WriteModel(dir, testVocab, vecs); err != nil {
		t.Fatal(err)
	}
}

func TestLoadAndEmbed(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tiny")
	if _, err := Load(dir); err != ErrNoModel {
		t.Fatalf("missing model: got %v, want ErrNoModel", err)
	}
	writeTestModel(t, dir)
	m, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	if m.Dim != 3 || m.Name() != "tiny" {
		t.Fatalf("dim %d name %q", m.Dim, m.Name())
	}
	v, err := m.Embed("MERGE")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(v, []float32{0, 0, 1}) {
		t.Errorf("one token: got %v, want the unit vector of its row", v)
	}
	// mean of "ci" (8,1,0) and "green" (10,1,0) = (9,1,0), then normalized
	v, _ = m.Embed("ci green")
	n := math.Sqrt(82)
	if math.Abs(float64(v[0])-9/n) > 1e-6 || math.Abs(float64(v[1])-1/n) > 1e-6 || v[2] != 0 {
		t.Errorf("mean pooling: got %v", v)
	}
	if v, _ := m.Embed("zzz qqq"); v != nil {
		t.Errorf("no known token: got %v, want nil", v)
	}
	if c := Cosine([]float32{0, 1}, []float32{0, 1}); c != 1 {
		t.Errorf("cosine %v", c)
	}
}

func TestLoadRejectsBadWeights(t *testing.T) {
	dir := t.TempDir()
	writeTestModel(t, dir)
	p := filepath.Join(dir, WeightsFile)
	b, _ := os.ReadFile(p)
	if err := os.WriteFile(p, b[:len(b)-4], 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "truncated") {
		t.Errorf("truncated weights: got %v", err)
	}
}

func TestDownloadChecksSums(t *testing.T) {
	src := t.TempDir()
	writeTestModel(t, src)
	srv := httptest.NewServer(http.StripPrefix("/rev1/", http.FileServer(http.Dir(src))))
	defer srv.Close()
	spec := Spec{Name: "tiny", Revision: "rev1", BaseURL: srv.URL}
	for _, name := range []string{VocabFile, WeightsFile} {
		b, _ := os.ReadFile(filepath.Join(src, name))
		sum := sha256.Sum256(b)
		spec.Files = append(spec.Files, File{Name: name, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(b))})
	}
	root := t.TempDir()
	dir := spec.Dir(root)
	if spec.Present(dir) {
		t.Fatal("present before download")
	}
	if err := spec.Download(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	if !spec.Present(dir) {
		t.Fatal("not present after download")
	}
	if _, err := Load(dir); err != nil {
		t.Fatal(err)
	}

	bad := spec
	bad.Files = append([]File(nil), spec.Files...)
	bad.Files[1].SHA256 = strings.Repeat("0", 64)
	dir2 := bad.Dir(t.TempDir())
	if err := bad.Download(context.Background(), dir2); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("bad checksum: got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir2, WeightsFile)); !os.IsNotExist(err) {
		t.Error("a file that failed its checksum was kept")
	}
}
