package memory

import (
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"
)

// fakeCloud behaves like /v1/memory: newest updated_at wins, a per-user seq
// is the pull cursor, private and street-address entries are refused.
type fakeCloud struct {
	rows   map[string]Entry
	seq    map[string]int64
	n      int64
	pushed [][]Entry
}

func newFakeCloud() *fakeCloud { return &fakeCloud{rows: map[string]Entry{}, seq: map[string]int64{}} }

func (f *fakeCloud) Push(es []Entry) ([]PushResult, error) {
	f.pushed = append(f.pushed, es)
	var out []PushResult
	for _, e := range es {
		if e.Private || LooksLikeStreetAddress(e.Body) {
			out = append(out, PushResult{ID: e.ID, Status: "refused", Reason: "private"})
			continue
		}
		if cur, ok := f.rows[e.ID]; ok && !newer(e.UpdatedAt, cur.UpdatedAt) {
			out = append(out, PushResult{ID: e.ID, Status: "unchanged"})
			continue
		}
		f.n++
		f.rows[e.ID] = e
		f.seq[e.ID] = f.n
		out = append(out, PushResult{ID: e.ID, Status: "stored"})
	}
	return out, nil
}

func (f *fakeCloud) Pull(since int64) (PullPage, error) {
	var ids []string
	for id, s := range f.seq {
		if s > since {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return f.seq[ids[i]] < f.seq[ids[j]] })
	p := PullPage{Cursor: since}
	for _, id := range ids {
		p.Entries = append(p.Entries, f.rows[id])
		p.Cursor = f.seq[id]
	}
	return p, nil
}

func (f *fakeCloud) sent() int {
	n := 0
	for _, b := range f.pushed {
		n += len(b)
	}
	return n
}

func TestSyncIsOffByDefault(t *testing.T) {
	s := testStore(t)
	mustWrite(t, s, Entry{Body: "a fact"})
	if s.SyncEnabled() {
		t.Fatal("sync must be off for a new store")
	}
	st, err := s.LoadSyncState()
	if err != nil || st.Enabled {
		t.Fatalf("state %+v, %v", st, err)
	}
	if err := s.SetSyncEnabled(true); err != nil {
		t.Fatal(err)
	}
	if !s.SyncEnabled() {
		t.Fatal("sync should be on")
	}
}

func TestSyncNeverUploadsPrivateDenyOrAddress(t *testing.T) {
	s := testStore(t)
	ok := mustWrite(t, s, Entry{Body: "Merge your own PRs once CI is green."})
	mustWrite(t, s, Entry{Body: "a private thing", Private: true})
	mustWrite(t, s, Entry{Body: "the launch codename is bluebird"})
	mustWrite(t, s, Entry{Body: "Ship it to 12 Example Oak Ct, Springfield."})
	// Deny list added after the entry was written: still kept local.
	if err := os.WriteFile(filepath.Join(s.Dir, DenyFile), []byte("bluebird\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cloud := newFakeCloud()
	rep, err := s.Sync(cloud, "https://api.test")
	if err != nil {
		t.Fatal(err)
	}
	if cloud.sent() != 1 || cloud.pushed[0][0].ID != ok.ID {
		t.Fatalf("sent %+v, want only %s", cloud.pushed, ok.ID)
	}
	if rep.Pushed != 1 || len(rep.Refused) != 2 {
		t.Fatalf("report %+v", rep)
	}
	// A second sync sends nothing new.
	if _, err := s.Sync(cloud, "https://api.test"); err != nil {
		t.Fatal(err)
	}
	if cloud.sent() != 1 {
		t.Fatalf("resent: %d", cloud.sent())
	}
}

func TestSyncCarriesEntriesAndTombstonesToAnotherMachine(t *testing.T) {
	a, b := testStore(t), testStore(t)
	cloud := newFakeCloud()
	old := mustWrite(t, a, Entry{Kind: KindDecision, Body: "Ask the owner before merging."})
	cur := mustWrite(t, a, Entry{Kind: KindDecision, Body: "Agents merge green PRs.", Supersedes: []string{old.ID}})
	if _, err := a.Sync(cloud, "k"); err != nil {
		t.Fatal(err)
	}
	rep, err := b.Sync(cloud, "k")
	if err != nil {
		t.Fatal(err)
	}
	if rep.Pulled != 2 {
		t.Fatalf("pulled %d", rep.Pulled)
	}
	hits, _ := b.Search("merge PRs", Filter{})
	if len(hits) != 1 || hits[0].ID != cur.ID {
		t.Fatalf("on b: %+v (supersedes must travel)", hits)
	}
	// B pushes nothing back: what it pulled is already in the cloud.
	before := cloud.sent()
	if _, err := b.Sync(cloud, "k"); err != nil {
		t.Fatal(err)
	}
	if cloud.sent() != before {
		t.Fatal("b re-pushed what it pulled")
	}

	// Delete on A reaches B.
	if _, err := a.Delete(cur.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Sync(cloud, "k"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Sync(cloud, "k"); err != nil {
		t.Fatal(err)
	}
	got, err := b.Get(cur.ID)
	if err != nil || !got.Deleted || got.Body != "" {
		t.Fatalf("tombstone on b: %+v %v", got, err)
	}
}

func TestSyncNewestWinsAndKeepsPrivateLocal(t *testing.T) {
	s := testStore(t)
	cloud := newFakeCloud()
	e := mustWrite(t, s, Entry{Body: "local version"})
	priv := mustWrite(t, s, Entry{Body: "mine", Private: true})
	if _, err := s.Sync(cloud, "k"); err != nil {
		t.Fatal(err)
	}
	// An older cloud copy does not overwrite; a newer one does.
	stale := e
	stale.Body, stale.UpdatedAt = "stale", "2020-01-01T00:00:00Z"
	cloud.n++
	cloud.rows[e.ID], cloud.seq[e.ID] = stale, cloud.n
	// A cloud row with a private entry's id never replaces it.
	other := priv
	other.Private, other.Body, other.UpdatedAt = false, "overwritten", time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	cloud.n++
	cloud.rows[priv.ID], cloud.seq[priv.ID] = other, cloud.n
	if _, err := s.Sync(cloud, "k"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(e.ID); got.Body != "local version" {
		t.Fatalf("stale cloud copy won: %q", got.Body)
	}
	if got, _ := s.Get(priv.ID); got.Body != "mine" {
		t.Fatalf("private entry overwritten: %q", got.Body)
	}
	fresh := e
	fresh.Body, fresh.UpdatedAt = "edited elsewhere", time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	cloud.n++
	cloud.rows[e.ID], cloud.seq[e.ID] = fresh, cloud.n
	if _, err := s.Sync(cloud, "k"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(e.ID); got.Body != "edited elsewhere" {
		t.Fatalf("newer cloud copy lost: %q", got.Body)
	}
}

func TestLooksLikeStreetAddress(t *testing.T) {
	for _, s := range []string{"12 Example Oak Ct", "lives at 400 north maple avenue, ny", "9 Elm St."} {
		if !LooksLikeStreetAddress(s) {
			t.Errorf("missed %q", s)
		}
	}
	for _, s := range []string{"Merge your own PRs once CI is green.", "Keep 3 detectors; drop 2 after the trial.", "Use port 4005 for web", "Run 1st pass at 10 pm"} {
		if LooksLikeStreetAddress(s) {
			t.Errorf("false hit %q", s)
		}
	}
}
