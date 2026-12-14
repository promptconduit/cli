package cmd

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/promptconduit/cli/internal/memory/embed"
)

// serveTinyModel serves a 3-token model where "deploy" and "ship" mean the
// same thing, and points the CLI at it for the test.
func serveTinyModel(t *testing.T) {
	t.Helper()
	src := t.TempDir()
	vocab := []string{"[UNK]", "deploy", "ship", "port"}
	vecs := [][]float32{{0, 0, 1}, {1, 0, 0}, {1, 0, 0}, {0, 1, 0}}
	if err := embed.WriteModel(src, vocab, vecs); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.StripPrefix("/r1/", http.FileServer(http.Dir(src))))
	t.Cleanup(srv.Close)
	spec := embed.Spec{Name: "tiny", Revision: "r1", BaseURL: srv.URL}
	for _, name := range []string{embed.VocabFile, embed.WeightsFile} {
		b, _ := os.ReadFile(filepath.Join(src, name))
		sum := sha256.Sum256(b)
		spec.Files = append(spec.Files, embed.File{Name: name, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(b))})
	}
	old := embedModelSpec
	embedModelSpec = spec
	t.Cleanup(func() { embedModelSpec = old })
}

func searchRanking(t *testing.T, out string) (string, []string) {
	t.Helper()
	var v struct {
		Ranking string `json:"ranking"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatalf("%q: %v", out, err)
	}
	return v.Ranking, resultIDs(t, out, "results")
}

func TestMemorySearchHybridAfterPull(t *testing.T) {
	home := memHome(t)
	ship := writeMem(t, "Ship routine changes right after merge.")
	writeMem(t, "The dev server runs on port 4005.")

	// Offline (TestMain's unreachable model URL): keyword ranking, no error.
	out, err := memCLI(t, "memory", "search", "--json", "deploy")
	if err != nil {
		t.Fatal(err)
	}
	if r, got := searchRanking(t, out); r != "keyword" || len(got) != 0 {
		t.Fatalf("offline search: %s %v", r, got)
	}

	serveTinyModel(t)
	out, err = memCLI(t, "memory", "embeddings", "pull", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"model_downloaded": true`) {
		t.Fatalf("pull: %s", out)
	}
	if _, err := os.Stat(filepath.Join(home, ".promptconduit", "models", "tiny", embed.WeightsFile)); err != nil {
		t.Fatal(err)
	}

	out, _ = memCLI(t, "memory", "search", "--json", "deploy")
	if r, got := searchRanking(t, out); r != "hybrid" || len(got) != 1 || got[0] != ship["id"] {
		t.Fatalf("hybrid search should find the paraphrase: %s", out)
	}
	mcp := toolText(callTool(t, "memory_search", `{"query":"deploy"}`))
	if r, got := searchRanking(t, mcp); r != "hybrid" || len(got) != 1 {
		t.Errorf("MCP hybrid: %s", mcp)
	}
	out, _ = memCLI(t, "memory", "search", "--json", "--keyword", "deploy")
	if r, got := searchRanking(t, out); r != "keyword" || len(got) != 0 {
		t.Errorf("--keyword: %s", out)
	}
	mcp = toolText(callTool(t, "memory_search", `{"query":"deploy","keyword":true}`))
	if r, _ := searchRanking(t, mcp); r != "keyword" {
		t.Errorf("MCP keyword: %s", mcp)
	}

	// Off: keyword only even with the model on disk.
	if _, err := memCLI(t, "memory", "embeddings", "off"); err != nil {
		t.Fatal(err)
	}
	out, _ = memCLI(t, "memory", "search", "--json", "deploy")
	if r, _ := searchRanking(t, out); r != "keyword" {
		t.Errorf("embeddings off: %s", out)
	}
	out, _ = memCLI(t, "memory", "embeddings", "status", "--json")
	if !strings.Contains(out, `"embeddings_enabled": false`) {
		t.Errorf("status: %s", out)
	}
}
