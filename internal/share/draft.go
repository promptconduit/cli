package share

import (
	"bytes"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/promptconduit/cli/internal/eventlog"
)

// viewerHTML is the page a reader sees. The same file is served for published
// links, so the preview is the published page and not an approximation of it.
//
//go:embed viewer.html
var viewerHTML string

const (
	dataSlot  = "__SHARE_DATA__"
	titleSlot = "__SHARE_TITLE__"
)

// Render returns the document as one self-contained HTML page. It loads
// nothing from the network.
func Render(d *Doc) ([]byte, error) {
	// json.Marshal escapes <, > and &, so no text in the document can close
	// the script element that carries it.
	data, err := json.Marshal(d)
	if err != nil {
		return nil, err
	}
	title := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;").Replace(d.Title)
	// Split first, so a title that spells a slot can't be taken for one.
	head, rest, ok1 := strings.Cut(viewerHTML, titleSlot)
	body, tail, ok2 := strings.Cut(rest, dataSlot)
	if !ok1 || !ok2 {
		return nil, errors.New("the page template is damaged")
	}
	return []byte(head + title + body + string(data) + tail), nil
}

// Draft is a built document waiting for its author's approval.
type Draft struct {
	ID       string
	JSONPath string
	HTMLPath string
	Size     int
}

const draftMaxAge = 7 * 24 * time.Hour

func draftDir() string { return filepath.Join(eventlog.Dir(), "shares") }

var reDraftID = regexp.MustCompile(`^[0-9a-f]{12}$`)

// SaveDraft writes the document and its preview page, readable only by the
// current user, and clears out drafts older than a week.
func SaveDraft(d *Doc) (*Draft, error) {
	data, err := json.Marshal(d)
	if err != nil {
		return nil, err
	}
	if len(data) > MaxDocBytes {
		return nil, fmt.Errorf("this is %.1f MB and a link holds up to %d MB. Share fewer sessions with --session or --since%s",
			float64(len(data))/(1<<20), MaxDocBytes>>20, map[bool]string{true: ", or drop --outputs"}[d.Outputs])
	}
	page, err := Render(d)
	if err != nil {
		return nil, err
	}
	dir := draftDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	pruneDrafts(dir, time.Now().Add(-draftMaxAge))
	raw := make([]byte, 6)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	id := hex.EncodeToString(raw)
	dr := &Draft{ID: id, JSONPath: filepath.Join(dir, id+".json"), HTMLPath: filepath.Join(dir, id+".html"), Size: len(data)}
	if err := os.WriteFile(dr.JSONPath, data, 0o600); err != nil {
		return nil, err
	}
	if err := os.WriteFile(dr.HTMLPath, page, 0o600); err != nil {
		return nil, err
	}
	return dr, nil
}

// LoadDraft returns a saved draft exactly as it was previewed.
func LoadDraft(id string) (json.RawMessage, *Doc, error) {
	if !reDraftID.MatchString(id) {
		return nil, nil, fmt.Errorf("%q is not a draft id", id)
	}
	data, err := os.ReadFile(filepath.Join(draftDir(), id+".json"))
	if os.IsNotExist(err) {
		return nil, nil, fmt.Errorf("draft %s is gone (drafts are kept for a week). Build it again with: promptconduit share --preview", id)
	}
	if err != nil {
		return nil, nil, err
	}
	var d Doc
	if err := json.Unmarshal(bytes.TrimSpace(data), &d); err != nil {
		return nil, nil, fmt.Errorf("read draft %s: %w", id, err)
	}
	return data, &d, nil
}

func pruneDrafts(dir string, before time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		id := strings.TrimSuffix(strings.TrimSuffix(e.Name(), ".json"), ".html")
		if !reDraftID.MatchString(id) {
			continue
		}
		if info, err := e.Info(); err == nil && info.ModTime().Before(before) {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}
