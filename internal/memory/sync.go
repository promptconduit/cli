package memory

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"time"

	"github.com/promptconduit/cli/internal/filelock"
)

// SyncFile holds the sync switch and, per API, the pull cursor and what was
// last pushed. It lives in the store directory and never leaves the machine.
const SyncFile = ".sync.json"

// PushBatch is the most entries sent in one request.
const PushBatch = 100

// SyncState is the content of SyncFile. Sync is off until Enabled is set.
type SyncState struct {
	Enabled bool                    `json:"enabled"`
	Remotes map[string]*RemoteState `json:"remotes,omitempty"`
	// Teams holds the team-memory pull cursors, keyed "<api url>#team:<team id>".
	Teams map[string]*RemoteState `json:"teams,omitempty"`
	// TeamsLastSync is when team memory was last pulled (RFC 3339), any API.
	TeamsLastSync string `json:"teams_last_sync,omitempty"`
}

// RemoteState is the sync position against one API (keyed by its URL).
type RemoteState struct {
	Cursor   int64             `json:"cursor"`
	Pushed   map[string]string `json:"pushed,omitempty"` // id -> updated_at last sent or received
	LastSync string            `json:"last_sync,omitempty"`
}

// PushResult is the API's answer for one pushed entry.
type PushResult struct {
	ID     string `json:"id"`
	Status string `json:"status"` // stored | unchanged | refused
	Reason string `json:"reason,omitempty"`
}

// PullPage is one page of changes from the API.
type PullPage struct {
	Entries []Entry `json:"entries"`
	Cursor  int64   `json:"cursor"`
	More    bool    `json:"more"`
}

// Remote is the cloud copy. The CLI's implementation calls /v1/memory.
type Remote interface {
	Push(entries []Entry) ([]PushResult, error)
	Pull(since int64) (PullPage, error)
}

// Skipped is an entry sync left alone, and why.
type Skipped struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

// SyncReport says what one sync did.
type SyncReport struct {
	Pushed   int       `json:"pushed"`
	Pulled   int       `json:"pulled"`
	Refused  []Skipped `json:"refused"` // kept local: private-shaped, deny list, or refused by the API
	Cursor   int64     `json:"cursor"`
	SyncedAt string    `json:"synced_at"`
}

// ---- state ----

// LoadSyncState reads SyncFile; a missing file is sync off.
func (s *Store) LoadSyncState() (SyncState, error) {
	var st SyncState
	b, err := os.ReadFile(filepath.Join(s.Dir, SyncFile))
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return SyncState{}, fmt.Errorf("reading %s: %w", SyncFile, err)
	}
	return st, nil
}

// SaveSyncState writes SyncFile atomically.
func (s *Store) SaveSyncState(st SyncState) error {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.Dir, ".tmp-sync-*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(s.Dir, SyncFile))
}

// SetSyncEnabled turns sync on or off, keeping cursors.
func (s *Store) SetSyncEnabled(on bool) error {
	st, err := s.LoadSyncState()
	if err != nil {
		return err
	}
	st.Enabled = on
	return s.SaveSyncState(st)
}

// SyncEnabled reports whether sync is on. Off when anything goes wrong.
func (s *Store) SyncEnabled() bool {
	st, err := s.LoadSyncState()
	return err == nil && st.Enabled
}

// ---- guards ----

// A house number, one to three words, then a street suffix ("12 Example Oak
// Ct"). The same check the API runs; neither side knows whose address it is,
// so any street line stays on this machine.
var streetRe = regexp.MustCompile(`(?i)(?:^|[^\w])\d{1,6}\s+(?:[a-z][a-z'.-]*\s+){1,3}(?:street|st|road|rd|drive|dr|avenue|ave|lane|ln|court|ct|circle|cir|boulevard|blvd|place|pl|terrace|ter|trail|trl|parkway|pkwy|highway|hwy)\b`)

// LooksLikeStreetAddress reports whether text contains a street-address line.
func LooksLikeStreetAddress(text string) bool { return streetRe.MatchString(text) }

// uploadRefusal says why e must not leave the machine, or "" when it may.
func (s *Store) uploadRefusal(e Entry) string {
	if e.Private {
		return "private"
	}
	if e.IsTeam() {
		return "team" // the team's copy lives in the API already
	}
	if e.Deleted {
		return ""
	}
	text := e.Body + "\n" + e.Source
	if err := s.checkDeny(text); err != nil {
		return "deny list"
	}
	if LooksLikeStreetAddress(text) {
		return "looks like a street address"
	}
	return ""
}

// ---- sync ----

func newer(a, b string) bool {
	ta, ea := time.Parse(time.RFC3339Nano, a)
	tb, eb := time.Parse(time.RFC3339Nano, b)
	if ea != nil || eb != nil {
		return a > b
	}
	return ta.After(tb)
}

// Put saves an entry received from the cloud as is (no new id or time).
func (s *Store) Put(e Entry) error {
	if !idRe.MatchString(e.ID) {
		return fmt.Errorf("bad id %q", e.ID)
	}
	e.SupersededBy = ""
	return s.save(e)
}

// Sync pushes local changes, then pulls the cloud's, against the remote
// keyed key (its API URL). The newest updated_at wins on both sides.
// Private entries, deny-list matches and street addresses are never sent,
// and a pulled entry never overwrites a private local one.
func (s *Store) Sync(r Remote, key string) (SyncReport, error) {
	release, ok := filelock.Exclusive(filepath.Join(s.Dir, ".sync.lock"), 30*time.Second)
	if !ok {
		return SyncReport{}, errors.New("another memory sync is still running")
	}
	defer release()

	st, err := s.LoadSyncState()
	if err != nil {
		return SyncReport{}, err
	}
	if st.Remotes == nil {
		st.Remotes = map[string]*RemoteState{}
	}
	rs := st.Remotes[key]
	if rs == nil {
		rs = &RemoteState{}
		st.Remotes[key] = rs
	}
	if rs.Pushed == nil {
		rs.Pushed = map[string]string{}
	}
	rep := SyncReport{Refused: []Skipped{}}
	save := func() error {
		rep.Cursor = rs.Cursor
		return s.SaveSyncState(st)
	}

	// Push.
	all, err := s.All()
	if err != nil {
		return rep, err
	}
	var out []Entry
	for _, e := range all {
		if rs.Pushed[e.ID] == e.UpdatedAt {
			continue
		}
		if why := s.uploadRefusal(e); why != "" {
			if why != "private" && why != "team" {
				rep.Refused = append(rep.Refused, Skipped{ID: e.ID, Reason: why})
			}
			continue
		}
		e.SupersededBy = ""
		out = append(out, e)
	}
	for i := 0; i < len(out); i += PushBatch {
		chunk := out[i:min(i+PushBatch, len(out))]
		res, err := r.Push(chunk)
		if err != nil {
			_ = save()
			return rep, fmt.Errorf("push: %w", err)
		}
		sent := map[string]string{}
		for _, e := range chunk {
			sent[e.ID] = e.UpdatedAt
		}
		for _, p := range res {
			at, ok := sent[p.ID]
			if !ok {
				continue
			}
			// Refused ones are recorded too, so they aren't resent until they change.
			rs.Pushed[p.ID] = at
			switch p.Status {
			case "stored":
				rep.Pushed++
			case "refused":
				rep.Refused = append(rep.Refused, Skipped{ID: p.ID, Reason: "refused by the API: " + p.Reason})
			}
		}
	}

	// Pull.
	for page := 0; page < 100; page++ {
		pg, err := r.Pull(rs.Cursor)
		if err != nil {
			_ = save()
			return rep, fmt.Errorf("pull: %w", err)
		}
		for _, e := range pg.Entries {
			e.ID = normID(e.ID)
			e.Team = ""
			if e.Private || !idRe.MatchString(e.ID) {
				continue
			}
			local, err := s.Get(e.ID)
			if err == nil && (local.Private || local.IsTeam() || !newer(e.UpdatedAt, local.UpdatedAt)) {
				continue
			}
			if !e.Deleted && s.checkDeny(e.Body+"\n"+e.Source) != nil {
				rep.Refused = append(rep.Refused, Skipped{ID: e.ID, Reason: "deny list (not pulled)"})
				continue
			}
			if err := s.Put(e); err != nil {
				_ = save()
				return rep, err
			}
			rs.Pushed[e.ID] = e.UpdatedAt
			rep.Pulled++
		}
		if pg.Cursor > rs.Cursor {
			rs.Cursor = pg.Cursor
		}
		if !pg.More || len(pg.Entries) == 0 {
			break
		}
	}
	rep.SyncedAt = time.Now().UTC().Format(time.RFC3339)
	rs.LastSync = rep.SyncedAt
	sort.Slice(rep.Refused, func(i, j int) bool { return rep.Refused[i].ID < rep.Refused[j].ID })
	return rep, save()
}

func normID(id string) string {
	b := []byte(id)
	for i, c := range b {
		if c >= 'a' && c <= 'z' {
			b[i] = c - 32
		}
	}
	return string(b)
}
