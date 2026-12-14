package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// fakeTeamMemAPI is one team ("o1", Acme) with the team memory routes, plus the
// personal /v1/memory push (recorded in pushed).
type fakeTeamMemAPI struct {
	mu      sync.Mutex
	entries []map[string]interface{}
	seq     int
	n       int
	pushed  []map[string]interface{}
	srv     *httptest.Server
}

func newFakeTeamAPI(t *testing.T) *fakeTeamMemAPI {
	t.Helper()
	f := &fakeTeamMemAPI{}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	t.Setenv("PROMPTCONDUIT_API_URL", f.srv.URL)
	t.Setenv("PROMPTCONDUIT_API_KEY", "k")
	return f
}

func (f *fakeTeamMemAPI) find(id string) map[string]interface{} {
	for _, e := range f.entries {
		if e["id"] == id {
			return e
		}
	}
	return nil
}

func (f *fakeTeamMemAPI) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	send := func(v interface{}) { _ = json.NewEncoder(w).Encode(v) }
	base := "/v1/organizations/o1/memory"
	switch {
	case r.URL.Path == "/v1/organizations":
		send(map[string]interface{}{"organizations": []map[string]interface{}{{"id": "o1", "name": "Acme", "slug": "acme", "role": "owner"}}})
	case r.Method == "POST" && r.URL.Path == "/v1/memory":
		b, _ := io.ReadAll(r.Body)
		var in struct {
			Entries []map[string]interface{} `json:"entries"`
		}
		_ = json.Unmarshal(b, &in)
		var res []map[string]interface{}
		for _, e := range in.Entries {
			f.pushed = append(f.pushed, e)
			res = append(res, map[string]interface{}{"id": e["id"], "status": "stored"})
		}
		send(map[string]interface{}{"results": res})
	case r.URL.Path == "/v1/memory":
		send(map[string]interface{}{"entries": []interface{}{}, "cursor": 0, "more": false})
	case r.Method == "POST" && r.URL.Path == base:
		var in map[string]interface{}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &in)
		if in["private"] == true {
			w.WriteHeader(400)
			send(map[string]interface{}{"detail": "private"})
			return
		}
		f.n++
		e := map[string]interface{}{
			"id": fmt.Sprintf("01JTEAM%019d", f.n), "team": "o1", "status": "pending", "seq": 0,
			"scope": in["scope"], "kind": in["kind"], "date": "2026-12-14", "updated_at": "2026-12-14T12:00:00Z",
			"source": in["source"], "supersedes": in["supersedes"], "promoted_from": in["promoted_from"],
			"private": false, "deleted": false, "body": in["body"],
		}
		if in["scope"] == "" || in["scope"] == nil {
			e["scope"] = "portfolio"
		}
		if in["kind"] == "" || in["kind"] == nil {
			e["kind"] = "fact"
		}
		if in["approve"] == true {
			f.seq++
			e["status"], e["seq"] = "approved", f.seq
		}
		f.entries = append(f.entries, e)
		w.WriteHeader(201)
		send(map[string]interface{}{"entry": e})
	case r.URL.Path == base+"/sync":
		since, _ := strconv.Atoi(r.URL.Query().Get("since"))
		var out []map[string]interface{}
		for _, e := range f.entries {
			if s := e["seq"].(int); s > since {
				out = append(out, e)
			}
		}
		if out == nil {
			out = []map[string]interface{}{}
		}
		send(map[string]interface{}{"entries": out, "cursor": f.seq, "more": false})
	case r.Method == "GET" && r.URL.Path == base:
		var out []map[string]interface{}
		for _, e := range f.entries {
			if st := r.URL.Query().Get("status"); st == "all" || e["status"] == st {
				out = append(out, e)
			}
		}
		send(map[string]interface{}{"entries": out, "canReview": true, "canPropose": true, "pending": len(out)})
	case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/approve"):
		e := f.find(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, base+"/"), "/approve"))
		if e == nil {
			w.WriteHeader(404)
			send(map[string]interface{}{"detail": "no such team memory proposal"})
			return
		}
		var in map[string]interface{}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &in)
		if v, ok := in["body"].(string); ok {
			e["body"] = v
		}
		f.seq++
		e["status"], e["seq"] = "approved", f.seq
		send(map[string]interface{}{"entry": e})
	case r.Method == "DELETE" && strings.HasPrefix(r.URL.Path, base+"/"):
		e := f.find(strings.TrimPrefix(r.URL.Path, base+"/"))
		if e == nil {
			w.WriteHeader(404)
			send(map[string]interface{}{"detail": "no such team memory entry"})
			return
		}
		f.seq++
		e["deleted"], e["body"], e["seq"], e["updated_at"] = true, "", f.seq, "2026-12-14T13:00:00Z"
		send(map[string]interface{}{"entry": e})
	default:
		http.NotFound(w, r)
	}
}

func TestTeamMemoryPromoteApproveSyncDelete(t *testing.T) {
	memHome(t)
	api := newFakeTeamAPI(t)

	mine := writeMem(t, "--kind", "decision", "--scope", "acme-api", "Deploy only after the smoke test passes.")
	secret := writeMem(t, "--private", "My own private note.")

	if _, err := memCLI(t, "memory", "promote", secret["id"].(string)); err == nil || !strings.Contains(err.Error(), "private") {
		t.Fatalf("promoting a private entry: %v", err)
	}
	if _, err := memCLI(t, "memory", "write", "--team", "--private", "nope"); err == nil {
		t.Fatal("write --team --private was accepted")
	}

	out, err := memCLI(t, "memory", "promote", mine["id"].(string))
	if err != nil || !strings.Contains(out, "(pending)") {
		t.Fatalf("promote = %q, %v", out, err)
	}
	prop := api.entries[0]
	if prop["promoted_from"] != mine["id"] || prop["kind"] != "decision" || prop["scope"] != "acme-api" {
		t.Fatalf("proposal = %v", prop)
	}

	out, err = memCLI(t, "memory", "proposals", "--team")
	if err != nil || !strings.Contains(out, prop["id"].(string)) {
		t.Fatalf("proposals --team = %q, %v", out, err)
	}

	// Approving pulls the team at once: the entry is local, marked team.
	if out, err = memCLI(t, "memory", "approve", prop["id"].(string), "--team"); err != nil || !strings.Contains(out, "Approved") {
		t.Fatalf("approve --team = %q, %v", out, err)
	}
	teamID := prop["id"].(string)
	e, err := memoryStore().Get(teamID)
	if err != nil || e.Team != "o1" || e.Body != "Deploy only after the smoke test passes." {
		t.Fatalf("local team entry = %+v, %v", e, err)
	}
	if out, _ = memCLI(t, "memory", "list"); !strings.Contains(out, "team decision") {
		t.Fatalf("list doesn't mark team entries: %q", out)
	}
	proj := filepath.Join(t.TempDir(), "acme-api")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, _ = memCLI(t, "memory", "context", "--dir", proj); !strings.Contains(out, "[team decision, acme-api") {
		t.Fatalf("session context doesn't carry the team entry: %q", out)
	}

	// Personal sync never uploads team entries.
	if _, err := memCLI(t, "memory", "sync", "on"); err != nil {
		t.Fatal(err)
	}
	for _, p := range api.pushed {
		if p["id"] == teamID || p["team"] != nil {
			t.Fatalf("team entry pushed to personal memory: %v", p)
		}
	}

	// A team entry can't be deleted locally; delete goes through the team and propagates.
	if out, err = memCLI(t, "memory", "delete", teamID); err != nil || !strings.Contains(out, "Deleted") {
		t.Fatalf("delete team entry = %q, %v", out, err)
	}
	if e, _ = memoryStore().Get(teamID); !e.Deleted {
		t.Fatalf("team entry not tombstoned locally: %+v", e)
	}
}

func TestTeamMemoryWriteApproveAndSupersede(t *testing.T) {
	memHome(t)
	api := newFakeTeamAPI(t)
	out, err := memCLI(t, "memory", "write", "--team", "--approve", "--kind", "decision", "Merge your own PRs once CI is green.")
	if err != nil || !strings.Contains(out, "(approved)") {
		t.Fatalf("write --team --approve = %q, %v", out, err)
	}
	old := api.entries[0]["id"].(string)
	if _, err := memoryStore().Get(old); err != nil {
		t.Fatalf("approved write not pulled: %v", err)
	}
	// Superseding a team entry proposes the replacement to the team.
	if out, err = memCLI(t, "memory", "supersede", old, "Merges need one review from 2027."); err != nil || !strings.Contains(out, "(pending)") {
		t.Fatalf("supersede team entry = %q, %v", out, err)
	}
	if sup := api.entries[1]["supersedes"].([]interface{}); len(sup) != 1 || sup[0] != old {
		t.Fatalf("supersedes = %v", api.entries[1]["supersedes"])
	}
}

func TestMemorySyncPullsTeamWhilePersonalOff(t *testing.T) {
	memHome(t)
	api := newFakeTeamAPI(t)
	api.seq = 1
	api.entries = append(api.entries, map[string]interface{}{
		"id": "01JTEAM0000000000000000001", "team": "o1", "status": "approved", "seq": 1, "scope": "portfolio", "kind": "fact",
		"date": "2026-12-14", "updated_at": "2026-12-14T12:00:00Z", "source": "", "supersedes": []string{}, "private": false,
		"deleted": false, "body": "Staging lives at dev.example.test.",
	})
	out, err := memCLI(t, "memory", "sync")
	if err != nil || !strings.Contains(out, "Team o1: pulled 1") {
		t.Fatalf("sync = %q, %v", out, err)
	}
	if len(api.pushed) != 0 {
		t.Fatalf("pushed personal memory while off: %v", api.pushed)
	}
	if out, _ := memCLI(t, "memory", "search", "--keyword", "staging"); !strings.Contains(out, "01JTEAM0000000000000000001") {
		t.Fatalf("pulled team entry not searchable: %q", out)
	}
}
