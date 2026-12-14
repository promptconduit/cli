package cmd

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/promptconduit/cli/internal/eventlog"
	"github.com/promptconduit/cli/internal/memory"
	"github.com/promptconduit/cli/internal/memory/embed"
	"github.com/spf13/cobra"
)

// embedModelSpec is the model semantic memory search uses (a var so tests
// can point it at a local server).
var embedModelSpec = embed.DefaultModel

// embedModelDir is where the model is cached: ~/.promptconduit/models/<name>.
func embedModelDir() string {
	return embedModelSpec.Dir(filepath.Join(eventlog.Dir(), "models"))
}

// loadEmbedder opens the cached model, or returns nil when semantic search
// is off or the model isn't downloaded or doesn't load.
func loadEmbedder(st *memory.Store) *embed.Model {
	if !st.EmbeddingsEnabled() || !embedModelSpec.Present(embedModelDir()) {
		return nil
	}
	m, err := embed.Load(embedModelDir())
	if err != nil {
		return nil
	}
	return m
}

// downloadEmbedModel fetches the model into its cache dir.
func downloadEmbedModel(ctx context.Context) error {
	return embedModelSpec.Download(ctx, embedModelDir())
}

// searchStore returns the memory store with the embedding model attached
// when it can be (hybrid search), and a close func. With fetch, a missing
// model is downloaded first (the CLI's lazy first use); a failed download
// falls back to keyword search with a note on w.
func searchStore(ctx context.Context, fetch bool, w io.Writer) (*memory.Store, func()) {
	st := memoryStore()
	if fetch && st.EmbeddingsEnabled() && !embedModelSpec.Present(embedModelDir()) {
		_, _ = fmt.Fprintf(w, "Downloading the memory search model %s (%.0f MB, once; 'promptconduit memory embeddings off' skips it)...\n",
			embedModelSpec.Name, float64(embedModelSpec.TotalSize())/1e6)
		if err := downloadEmbedModel(ctx); err != nil {
			_, _ = fmt.Fprintf(w, "Could not download it (%v); searching by keywords only.\n", err)
		}
	}
	m := loadEmbedder(st)
	if m == nil {
		return st, func() {}
	}
	st.Embedder = m
	return st, func() { _ = m.Close() }
}

// writeStore is the store for writes: it attaches the model when it is
// already downloaded, so the new entry's vector is cached; it never
// downloads.
func writeStore() (*memory.Store, func()) {
	return searchStore(context.Background(), false, io.Discard)
}

// mcpModelFetch downloads the model once in the background of a running MCP
// server, so a later memory_search there is hybrid without the agent waiting
// on a 30 MB download now.
var mcpModelFetch sync.Once

func startBackgroundModelFetch() {
	st := memoryStore()
	if !st.EmbeddingsEnabled() || embedModelSpec.Present(embedModelDir()) {
		return
	}
	mcpModelFetch.Do(func() {
		go func() { _ = downloadEmbedModel(context.Background()) }()
	})
}

// repoAbout is the text the SessionStart block is ranked against: the
// project's scope names plus the start of its README, which says what the
// project is about. root is the repo's top folder. It reads at most a few
// KB and runs no git command, so the hook stays fast.
func repoAbout(root string, scopes []string) string {
	parts := append([]string{}, scopes...)
	for _, name := range []string{"README.md", "README", "readme.md", "README.markdown"} {
		f, err := os.Open(filepath.Join(root, name))
		if err != nil {
			continue
		}
		b := make([]byte, 2048)
		n, _ := io.ReadFull(f, b)
		_ = f.Close()
		parts = append(parts, string(b[:n]))
		break
	}
	return strings.Join(parts, " ")
}

var memEmbedFlags struct{ json bool }

var memoryEmbeddingsCmd = &cobra.Command{
	Use:   "embeddings [on|off|status|pull]",
	Short: "Semantic memory search: turn it on or off, or download its model now",
	Long: `Memory search ranks entries two ways and merges them: by keywords (BM25)
and by meaning, with a small local embedding model (potion-base-8M, about
30 MB, MIT licensed). The model is downloaded once, on the first
'memory search', into ~/.promptconduit/models/, and checked against a pinned
SHA-256. After that, search works fully offline. Nothing about your entries
is sent anywhere: only the model file is downloaded.

  on      use semantic search (the default)
  off     keyword search only; the model is never downloaded
  status  show whether it is on and whether the model is downloaded
  pull    download the model now

Without the model (offline, or off), search falls back to keyword ranking.
'memory search --keyword' forces keyword ranking for one search.`,
	Example: `  promptconduit memory embeddings pull
  promptconduit memory embeddings status --json
  promptconduit memory embeddings off`,
	Args:         cobra.MaximumNArgs(1),
	ValidArgs:    []string{"on", "off", "status", "pull"},
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		st := memoryStore()
		action := "status"
		if len(args) == 1 {
			action = args[0]
		}
		switch action {
		case "on", "off":
			if err := st.SetEmbeddingsEnabled(action == "on"); err != nil {
				return err
			}
		case "pull":
			if !embedModelSpec.Present(embedModelDir()) {
				if !memEmbedFlags.json {
					cmd.Printf("Downloading %s (%.0f MB)...\n", embedModelSpec.Name, float64(embedModelSpec.TotalSize())/1e6)
				}
				if err := downloadEmbedModel(cmd.Context()); err != nil {
					return err
				}
			}
			m, err := embed.Load(embedModelDir())
			if err != nil {
				return fmt.Errorf("the model downloaded but does not load: %w", err)
			}
			_ = m.Close()
		case "status":
		default:
			return fmt.Errorf("unknown action %q: use on, off, status or pull", action)
		}
		on := st.EmbeddingsEnabled()
		present := embedModelSpec.Present(embedModelDir())
		if memEmbedFlags.json {
			return printMemoryJSON(cmd.OutOrStdout(), map[string]interface{}{
				"embeddings_enabled": on, "model": embedModelSpec.Name,
				"model_downloaded": present, "model_dir": embedModelDir(),
			})
		}
		switch {
		case !on:
			cmd.Println("Semantic memory search is off: search ranks by keywords only. Turn it on with: promptconduit memory embeddings on")
		case present:
			cmd.Printf("Semantic memory search is on: search merges keyword and meaning rankings (model %s in %s).\n", embedModelSpec.Name, embedModelDir())
		default:
			cmd.Printf("Semantic memory search is on; the model %s downloads on the next 'memory search' (or now: promptconduit memory embeddings pull).\n", embedModelSpec.Name)
		}
		return nil
	},
}

func init() {
	memoryEmbeddingsCmd.Flags().BoolVar(&memEmbedFlags.json, "json", false, "Output JSON")
	memoryCmd.AddCommand(memoryEmbeddingsCmd)
}
