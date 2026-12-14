package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// memCLI runs the command tree against the HOME the test already set, so
// several calls share one memory store.
func memCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out, errb bytes.Buffer
	rootCmd.SetOut(&out)
	rootCmd.SetErr(&errb)
	rootCmd.SetArgs(args)
	defer func() {
		rootCmd.SetOut(os.Stdout)
		rootCmd.SetErr(nil)
		rootCmd.SetArgs(nil)
		resetFlags(rootCmd)
	}()
	err := Execute()
	return out.String(), err
}

func memHome(t *testing.T) string {
	t.Helper()
	home := isolatedHome(t)
	t.Setenv("PROMPTCONDUIT_AUTO_UPDATE", "0")
	t.Setenv("DO_NOT_TRACK", "1")
	return home
}

func writeMem(t *testing.T, args ...string) map[string]interface{} {
	t.Helper()
	out, err := memCLI(t, append([]string{"memory", "write", "--json"}, args...)...)
	if err != nil {
		t.Fatalf("write %v: %v", args, err)
	}
	var e map[string]interface{}
	if err := json.Unmarshal([]byte(out), &e); err != nil {
		t.Fatalf("write output %q: %v", out, err)
	}
	return e
}

func resultIDs(t *testing.T, raw string, key string) []string {
	t.Helper()
	var v map[string]json.RawMessage
	var rows []map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatalf("%q: %v", raw, err)
	}
	if err := json.Unmarshal(v[key], &rows); err != nil {
		t.Fatalf("%q: %v", raw, err)
	}
	var ids []string
	for _, r := range rows {
		ids = append(ids, r["id"].(string))
	}
	return ids
}

func TestMemoryCLIAndMCPAgree(t *testing.T) {
	home := memHome(t)
	old := writeMem(t, "--kind", "decision", "--scope", "acme", "Deploys need owner approval.")
	writeMem(t, "The dev server for acme runs on port 4005.")
	out, err := memCLI(t, "memory", "supersede", "--json", old["id"].(string), "Agents deploy routine changes right after merge.")
	if err != nil {
		t.Fatal(err)
	}
	var cur map[string]interface{}
	_ = json.Unmarshal([]byte(out), &cur)
	if cur["scope"] != "acme" || cur["kind"] != "decision" {
		t.Errorf("supersede should keep scope and kind: %v", cur)
	}
	if _, err := os.Stat(filepath.Join(home, ".promptconduit", "memory", cur["id"].(string)+".md")); err != nil {
		t.Errorf("entry file: %v", err)
	}

	cliOut, err := memCLI(t, "memory", "search", "--json", "deploy", "approval")
	if err != nil {
		t.Fatal(err)
	}
	cliIDs := resultIDs(t, cliOut, "results")
	if len(cliIDs) != 1 || cliIDs[0] != cur["id"] {
		t.Fatalf("superseded entry not hidden: %s", cliOut)
	}
	mcpIDs := resultIDs(t, toolText(callTool(t, "memory_search", `{"query":"deploy approval"}`)), "results")
	if strings.Join(mcpIDs, ",") != strings.Join(cliIDs, ",") {
		t.Errorf("MCP %v != CLI %v", mcpIDs, cliIDs)
	}

	allOut, _ := memCLI(t, "memory", "search", "--json", "--all", "deploy approval")
	allMCP := toolText(callTool(t, "memory_search", `{"query":"deploy approval","include_superseded":true}`))
	if a, b := resultIDs(t, allOut, "results"), resultIDs(t, allMCP, "results"); len(a) != 2 || strings.Join(a, ",") != strings.Join(b, ",") {
		t.Errorf("--all: CLI %v, MCP %v", a, b)
	}

	// An MCP write is visible to the CLI.
	r := callTool(t, "memory_write", `{"text":"Terraform state lives in R2.","kind":"fact","scope":"acme"}`)
	if r["isError"] == true {
		t.Fatalf("memory_write: %v", toolText(r))
	}
	listOut, _ := memCLI(t, "memory", "list", "--json", "--scope", "acme")
	if ids := resultIDs(t, listOut, "entries"); len(ids) != 3 {
		t.Errorf("list --scope acme: %s", listOut)
	}
	if out, err := memCLI(t, "memory", "list"); err != nil || !strings.Contains(out, "Terraform state") {
		t.Errorf("list table: %q %v", out, err)
	}
	if out, err := memCLI(t, "memory", "show", old["id"].(string)); err != nil || !strings.Contains(out, "superseded:  by "+cur["id"].(string)) {
		t.Errorf("show: %q %v", out, err)
	}
}

func TestMemoryWriteRespectsDenyList(t *testing.T) {
	home := memHome(t)
	dir := filepath.Join(home, ".promptconduit", "memory")
	_ = os.MkdirAll(dir, 0o700)
	_ = os.WriteFile(filepath.Join(dir, ".deny"), []byte("42 Example Lane\n"), 0o600)
	if _, err := memCLI(t, "memory", "write", "Mail goes to 42 example lane."); err == nil {
		t.Error("CLI write accepted a denied entry")
	}
	if r := callTool(t, "memory_write", `{"text":"Mail goes to 42 Example Lane."}`); r["isError"] != true {
		t.Error("MCP write accepted a denied entry")
	}
	if out, _ := memCLI(t, "memory", "list", "--json"); !strings.Contains(out, `"entries": []`) {
		t.Errorf("denied entry was saved: %s", out)
	}
}

func TestMemoryDeleteAndStdin(t *testing.T) {
	memHome(t)
	rootCmd.SetIn(strings.NewReader("Read from stdin.\n"))
	defer rootCmd.SetIn(nil)
	e := writeMem(t, "-")
	if e["body"] != "Read from stdin." {
		t.Errorf("stdin body: %v", e["body"])
	}
	if _, err := memCLI(t, "memory", "delete", e["id"].(string)); err != nil {
		t.Fatal(err)
	}
	if out, _ := memCLI(t, "memory", "search", "--json", "stdin"); !strings.Contains(out, `"results": []`) {
		t.Errorf("deleted entry still found: %s", out)
	}
}
