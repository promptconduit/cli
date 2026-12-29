package cost

import (
	"bufio"
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"sync"
	"time"
)

// ScannedRequest is one priced request read from a Claude Code transcript.
type ScannedRequest struct {
	SessionID string
	Time      time.Time
	Model     string
	Priced    bool
	// PricedAs is the model whose rates were borrowed; empty for exact rates.
	PricedAs string
	Cwd      string
	Tokens   Tokens
	USD      float64

	key string
}

var (
	assistantMarker = []byte(`"assistant"`)
	usageMarker     = []byte(`"usage"`)
)

// ScanTranscripts prices every Claude Code request stamped at or after from,
// across all project folders, subagent transcripts included. Each request
// counts once, even when a resumed or forked session repeats its lines in a
// second file. It only reads: nothing is written or sent. files is the number
// of transcripts read; one that can't be read is counted in unreadable.
func ScanTranscripts(table *PriceTable, from time.Time) (reqs []ScannedRequest, files, unreadable int, err error) {
	dirs, err := ResolveDirs("", true)
	if err != nil {
		return nil, 0, 0, err
	}
	var paths []string
	for _, dir := range dirs {
		// Every .jsonl below the project folder: sessions, and the subagent
		// transcripts next to them.
		_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, walkErr error) error {
			if walkErr != nil || d.IsDir() || filepath.Ext(path) != ".jsonl" {
				return nil
			}
			// A file last written before the window has no request in it.
			if info, err := d.Info(); err == nil && info.ModTime().Before(from) {
				return nil
			}
			paths = append(paths, path)
			return nil
		})
	}
	sort.Strings(paths)

	perFile := make([][]ScannedRequest, len(paths))
	failed := make([]bool, len(paths))
	jobs := make(chan int)
	var wg sync.WaitGroup
	for n := min(runtime.NumCPU(), 8); n > 0; n-- {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				var scanErr error
				perFile[i], scanErr = scanTranscript(paths[i], table, from)
				failed[i] = scanErr != nil
			}
		}()
	}
	for i := range paths {
		jobs <- i
	}
	close(jobs)
	wg.Wait()

	// Fold in path order, so which copy of a repeated request wins is stable.
	seen := map[string]bool{}
	for i := range perFile {
		if failed[i] {
			unreadable++
		}
		for _, r := range perFile[i] {
			if r.key != "" {
				if seen[r.key] {
					continue
				}
				seen[r.key] = true
			}
			reqs = append(reqs, r)
		}
	}
	return reqs, len(paths), unreadable, nil
}

// scanTranscript returns one file's requests, the first line of each request
// id winning, as in the Watcher. On a read error it returns what it had.
func scanTranscript(path string, table *PriceTable, from time.Time) ([]ScannedRequest, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	var out []ScannedRequest
	last := ""
	fallback := sessionIDFromPath(path)
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 100*1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		// Tool results make up most of a transcript; skip them unparsed.
		if !bytes.Contains(line, assistantMarker) || !bytes.Contains(line, usageMarker) {
			continue
		}
		ev, key, ok := ParseTranscriptLine(line, table, fallback)
		if !ok || (key != "" && key == last) {
			continue
		}
		last = key
		t, err := time.Parse(time.RFC3339Nano, ev.Timestamp)
		if err != nil || t.Before(from) {
			continue
		}
		out = append(out, ScannedRequest{
			SessionID: ev.SessionID, Time: t, Model: ev.Model, Priced: ev.ModelPriced,
			PricedAs: ev.PricedAs, Cwd: ev.cwd, Tokens: ev.Tokens, USD: ev.Cost.Total, key: key,
		})
	}
	return out, scanner.Err()
}
