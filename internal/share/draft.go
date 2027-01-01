package share

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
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

// FontFaces returns the viewer's embedded @font-face rules, so another local
// page can use the same fonts without a second copy of them in the binary.
func FontFaces() string {
	var b strings.Builder
	for _, line := range strings.Split(viewerHTML, "\n") {
		if strings.HasPrefix(line, "@font-face{") {
			b.WriteString(line + "\n")
		}
	}
	return b.String()
}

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

// CheckNumbers returns an Options.Numbered for a project. Prompt numbers shift
// when a session grows or the choice of sessions changes, so a number to hide
// is refused if it meant another prompt in the last preview of dir.
func CheckNumbers(dir string) func(keys []string, hide []int) error {
	return func(keys []string, hide []int) error {
		sum := sha256.Sum256([]byte(dir))
		file := filepath.Join(draftDir(), "numbers-"+hex.EncodeToString(sum[:8])+".json")
		var last []string
		if b, err := os.ReadFile(file); err == nil {
			_ = json.Unmarshal(b, &last)
		}
		now := map[string]int{}
		for i, k := range keys {
			now[k] = i + 1
		}
		var moved []string
		for _, n := range hide {
			if n < 1 || n > len(last) || n <= len(keys) && keys[n-1] == last[n-1] {
				continue
			}
			if to := now[last[n-1]]; to > 0 {
				moved = append(moved, fmt.Sprintf("%d is now %d", n, to))
			} else {
				moved = append(moved, fmt.Sprintf("%d is no longer included", n))
			}
		}
		if len(moved) > 0 {
			// The remembered numbers stay, so the same command fails again.
			return fmt.Errorf("prompt numbers changed since your last preview: %s. Nothing was built. Look at a new preview without --hide, then use its numbers", strings.Join(moved, ", "))
		}
		b, err := json.Marshal(keys)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(draftDir(), 0o700); err != nil {
			return err
		}
		return os.WriteFile(file, b, 0o600)
	}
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
