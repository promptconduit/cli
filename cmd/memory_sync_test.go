package cmd

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fakeMemoryAPI stores pushed entries and serves pull and search.
func fakeMemoryAPI(t *testing.T) (*httptest.Server, *[]map[string]interface{}) {
	t.Helper()
	var rows []map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "POST" && r.URL.Path == "/v1/memory":
			b, _ := io.ReadAll(r.Body)
			var in struct {
				Entries []map[string]interface{} `json:"entries"`
			}
			_ = json.Unmarshal(b, &in)
			var res []map[string]interface{}
			for _, e := range in.Entries {
				if e["private"] == true {
					res = append(res, map[string]interface{}{"id": e["id"], "status": "refused", "reason": "private"})
					continue
				}
				rows = append(rows, e)
				res = append(res, map[string]interface{}{"id": e["id"], "status": "stored"})
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"results": res})
		case r.URL.Path == "/v1/memory":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"entries": []interface{}{}, "cursor": len(rows), "more": false})
		case r.URL.Path == "/v1/memory/search":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"query": r.URL.Query().Get("q"), "semantic": true, "results": []map[string]interface{}{
				{"id": "01JF3Q00000000000000000001", "body": "Terraform everything.", "score": 0.016, "match": "semantic"},
			}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &rows
}

func TestMemorySyncOffByDefault(t *testing.T) {
	memHome(t)
	srv, rows := fakeMemoryAPI(t)
	t.Setenv("PROMPTCONDUIT_API_URL", srv.URL)
	t.Setenv("PROMPTCONDUIT_API_KEY", "k")
	writeMem(t, "a decision")

	out, err := memCLI(t, "memory", "sync", "status")
	if err != nil || !strings.Contains(out, "Memory sync is off") {
		t.Fatalf("status = %q, %v", out, err)
	}
	// With sync off, `memory sync` only pulls team memory: nothing is uploaded.
	if out, err := memCLI(t, "memory", "sync"); err != nil || !strings.Contains(out, "stays on this machine") {
		t.Fatalf("sync while off = %q, %v", out, err)
	}
	if len(*rows) != 0 {
		t.Fatalf("uploaded while off: %v", *rows)
	}
	// The ride-along after `promptconduit sync` does nothing while off.
	autoMemorySync(true)
	if len(*rows) != 0 {
		t.Fatalf("uploaded while off: %v", *rows)
	}
	// MCP search doesn't reach the cloud either.
	sc := callTool(t, "memory_search", `{"query":"infrastructure"}`)["structuredContent"].(map[string]interface{})
	if sc["origin"] != nil {
		t.Fatalf("cloud used while off: %v", sc)
	}
}

func TestMemorySyncOnPushesAndFallsBack(t *testing.T) {
	memHome(t)
	srv, rows := fakeMemoryAPI(t)
	t.Setenv("PROMPTCONDUIT_API_URL", srv.URL)
	t.Setenv("PROMPTCONDUIT_API_KEY", "k")
	writeMem(t, "Merge your own PRs once CI is green.")
	writeMem(t, "--private", "my own note")

	out, err := memCLI(t, "memory", "sync", "on")
	if err != nil || !strings.Contains(out, "Memory sync is on") || !strings.Contains(out, "Pushed 1") {
		t.Fatalf("on = %q, %v", out, err)
	}
	if len(*rows) != 1 || (*rows)[0]["body"] != "Merge your own PRs once CI is green." {
		t.Fatalf("uploaded %v", *rows)
	}

	// Nothing local matches: memory_search asks the cloud copy.
	sc := callTool(t, "memory_search", `{"query":"infrastructure as code"}`)["structuredContent"].(map[string]interface{})
	if sc["origin"] != "cloud" {
		t.Fatalf("no cloud fallback: %v", sc)
	}
	// A local match never goes to the cloud.
	sc = callTool(t, "memory_search", `{"query":"merge PRs"}`)["structuredContent"].(map[string]interface{})
	if sc["origin"] != nil {
		t.Fatalf("local hit went to the cloud: %v", sc)
	}

	out, err = memCLI(t, "memory", "sync", "off")
	if err != nil || !strings.Contains(out, "off") {
		t.Fatalf("off = %q, %v", out, err)
	}
}
