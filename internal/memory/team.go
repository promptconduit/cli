package memory

import (
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/promptconduit/cli/internal/filelock"
)

// Team memory: entries a team's owners and admins approved, pulled from the
// API into this store so search, list and the session-start context see them
// next to personal entries. A team entry has Team set to its team's id.
//
// The API is the source of truth for team entries: they are written only by
// a pull (never by Write), never pushed back by the personal sync, and a pull
// always replaces the local copy. Proposing, approving and deleting go
// through the API.

// TeamRemote reads one team's approved entries and tombstones.
type TeamRemote interface {
	PullTeam(teamID string, since int64) (PullPage, error)
}

// TeamSyncReport says what one team pull did.
type TeamSyncReport struct {
	Team    string    `json:"team"`
	Pulled  int       `json:"pulled"`
	Removed int       `json:"removed,omitempty"`
	Refused []Skipped `json:"refused"`
	Cursor  int64     `json:"cursor"`
}

func teamKey(remoteKey, teamID string) string { return remoteKey + "#team:" + teamID }

// IsTeam reports whether e came from a team.
func (e Entry) IsTeam() bool { return e.Team != "" }

// SyncTeam pulls team teamID's changes after the saved cursor into the store.
// Entries matching the deny list are not stored.
func (s *Store) SyncTeam(r TeamRemote, remoteKey, teamID string) (TeamSyncReport, error) {
	rep := TeamSyncReport{Team: teamID, Refused: []Skipped{}}
	if teamID == "" {
		return rep, errors.New("no team id")
	}
	release, ok := filelock.Exclusive(filepath.Join(s.Dir, ".sync.lock"), 30*time.Second)
	if !ok {
		return rep, errors.New("another memory sync is still running")
	}
	defer release()

	st, err := s.LoadSyncState()
	if err != nil {
		return rep, err
	}
	if st.Teams == nil {
		st.Teams = map[string]*RemoteState{}
	}
	key := teamKey(remoteKey, teamID)
	rs := st.Teams[key]
	if rs == nil {
		rs = &RemoteState{}
		st.Teams[key] = rs
	}
	save := func() error {
		rep.Cursor = rs.Cursor
		return s.SaveSyncState(st)
	}
	for page := 0; page < 100; page++ {
		pg, err := r.PullTeam(teamID, rs.Cursor)
		if err != nil {
			_ = save()
			return rep, err
		}
		for _, e := range pg.Entries {
			e.ID = normID(e.ID)
			if !idRe.MatchString(e.ID) {
				continue
			}
			if local, err := s.Get(e.ID); err == nil && !local.IsTeam() {
				// An id collision with a personal entry: never overwrite it.
				rep.Refused = append(rep.Refused, Skipped{ID: e.ID, Reason: "a personal entry has this id"})
				continue
			}
			e.Team = teamID
			e.Private = false
			if !e.Deleted && s.checkDeny(e.Body+"\n"+e.Source) != nil {
				rep.Refused = append(rep.Refused, Skipped{ID: e.ID, Reason: "deny list (not pulled)"})
				continue
			}
			if err := s.Put(e); err != nil {
				_ = save()
				return rep, err
			}
			rep.Pulled++
		}
		if pg.Cursor > rs.Cursor {
			rs.Cursor = pg.Cursor
		}
		if !pg.More || len(pg.Entries) == 0 {
			break
		}
	}
	rs.LastSync = time.Now().UTC().Format(time.RFC3339)
	return rep, save()
}

// DropTeamsExcept tombstones the team entries of every team not in keep (a
// team the user left, or one that was deleted) and forgets those teams'
// cursors for remoteKey, so rejoining pulls everything again.
func (s *Store) DropTeamsExcept(remoteKey string, keep []string) (int, error) {
	want := map[string]bool{}
	for _, t := range keep {
		want[t] = true
	}
	all, err := s.All()
	if err != nil {
		return 0, err
	}
	n := 0
	now := s.now().UTC().Format(time.RFC3339)
	for _, e := range all {
		if !e.IsTeam() || want[e.Team] || e.Deleted {
			continue
		}
		e.Deleted, e.Body, e.Source, e.UpdatedAt, e.SupersededBy = true, "", "", now, ""
		if err := s.save(e); err != nil {
			return n, err
		}
		n++
	}
	st, err := s.LoadSyncState()
	if err != nil {
		return n, err
	}
	changed := false
	for _, t := range teamsWithCursor(st.Teams, remoteKey) {
		if !want[t] {
			delete(st.Teams, teamKey(remoteKey, t))
			changed = true
		}
	}
	if changed {
		return n, s.SaveSyncState(st)
	}
	return n, nil
}

// teamsWithCursor lists the team ids that have a cursor for remoteKey.
func teamsWithCursor(m map[string]*RemoteState, remoteKey string) []string {
	prefix := remoteKey + "#team:"
	var out []string
	for k := range m {
		if len(k) > len(prefix) && k[:len(prefix)] == prefix {
			out = append(out, k[len(prefix):])
		}
	}
	return out
}

// TeamCursor is the saved pull position for a team (0 before the first pull).
func (s *Store) TeamCursor(remoteKey, teamID string) int64 {
	st, err := s.LoadSyncState()
	if err != nil || st.Teams == nil {
		return 0
	}
	if rs := st.Teams[teamKey(remoteKey, teamID)]; rs != nil {
		return rs.Cursor
	}
	return 0
}

// PromotionRefusal says why a personal entry can't be proposed to a team, or
// "" when it can.
func (s *Store) PromotionRefusal(e Entry) error {
	switch {
	case e.Deleted:
		return fmt.Errorf("%s was deleted", e.ID)
	case e.IsTeam():
		return fmt.Errorf("%s is already a team entry", e.ID)
	case e.Private:
		return fmt.Errorf("%s is private: private entries never leave this machine, so they can't be shared with a team", e.ID)
	}
	text := e.Body + "\n" + e.Source
	if s.checkDeny(text) != nil {
		return fmt.Errorf("%s matches your memory deny list", e.ID)
	}
	if LooksLikeStreetAddress(text) {
		return fmt.Errorf("%s looks like it contains a street address", e.ID)
	}
	return nil
}

// MarkTeamsSynced records that every team was just pulled.
func (s *Store) MarkTeamsSynced() error {
	st, err := s.LoadSyncState()
	if err != nil {
		return err
	}
	st.TeamsLastSync = s.now().UTC().Format(time.RFC3339)
	return s.SaveSyncState(st)
}
