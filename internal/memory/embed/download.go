package embed

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// DefaultModel is the model memory search uses: potion-base-8M by Minish Lab
// (MIT), a 256-dimension Model2Vec model distilled from BGE-base. It is
// pinned to one revision and every file is checked against its SHA-256.
var DefaultModel = Spec{
	Name:     "potion-base-8M",
	Revision: "bf8b056651a2c21b8d2565580b8569da283cab23",
	BaseURL:  "https://huggingface.co/minishlab/potion-base-8M/resolve",
	Files: []File{
		{Name: VocabFile, SHA256: "1394523a67ddd404a825428018c0582a6998bcfa044ecbcbf1f4d71adb94c61c", Size: 219690},
		{Name: WeightsFile, SHA256: "f65d0f325faadc1e121c319e2faa41170d3fa07d8c89abd48ca5358d9a223de2", Size: 30236760},
	},
}

// Spec says where a model's files come from.
type Spec struct {
	Name     string
	Revision string
	BaseURL  string // files are fetched from BaseURL/Revision/<name>
	Files    []File
}

// File is one model file and its expected checksum.
type File struct {
	Name   string
	SHA256 string
	Size   int64 // expected size in bytes, for progress; 0 = unknown
}

// TotalSize is the download size of every file.
func (s Spec) TotalSize() int64 {
	var n int64
	for _, f := range s.Files {
		n += f.Size
	}
	return n
}

// Dir is where the model lives under root (~/.promptconduit/models).
func (s Spec) Dir(root string) string { return filepath.Join(root, s.Name) }

// Present reports whether every file of the model is in dir.
func (s Spec) Present(dir string) bool {
	for _, f := range s.Files {
		if st, err := os.Stat(filepath.Join(dir, f.Name)); err != nil || st.IsDir() {
			return false
		}
	}
	return true
}

// DownloadTimeout bounds one whole model download.
const DownloadTimeout = 5 * time.Minute

// Download fetches the model's files into dir, checking each SHA-256 before
// moving it into place, so a partial or tampered download never loads.
func (s Spec) Download(ctx context.Context, dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	client := &http.Client{Timeout: DownloadTimeout}
	for _, f := range s.Files {
		if err := s.fetch(ctx, client, dir, f); err != nil {
			return fmt.Errorf("downloading %s/%s: %w", s.Name, f.Name, err)
		}
	}
	return nil
}

func (s Spec) fetch(ctx context.Context, client *http.Client, dir string, f File) error {
	url := s.BaseURL + "/" + s.Revision + "/" + f.Name
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "promptconduit-cli")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d from %s", resp.StatusCode, url)
	}
	tmp, err := os.CreateTemp(dir, ".download-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	h := sha256.New()
	limit := int64(1 << 30)
	if f.Size > 0 {
		limit = f.Size + 1
	}
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(resp.Body, limit))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if f.Size > 0 && n != f.Size {
		return fmt.Errorf("got %d bytes, want %d", n, f.Size)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != f.SHA256 {
		return fmt.Errorf("checksum mismatch: got %s, want %s", got, f.SHA256)
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, f.Name))
}
