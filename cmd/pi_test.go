package cmd

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/promptconduit/cli/internal/cost"
	"github.com/promptconduit/cli/internal/eventlog"
)

func writeTestFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readTestFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestPiInstallStatusUninstall(t *testing.T) {
	home := isolatedHome(t)
	agent := filepath.Join(home, ".pi", "agent")
	settings := filepath.Join(agent, "settings.json")
	other := filepath.Join(agent, "extensions", "mine.ts")
	mcp := filepath.Join(agent, "mcp.json")
	writeTestFile(t, settings, `{"theme":"dark"}`)
	writeTestFile(t, other, "export default () => {}\n")
	writeTestFile(t, mcp, `{"mcpServers":{"docs":{"command":"docs-mcp"}},"extra":1}`)

	if inspectPi(home).Installed {
		t.Fatal("installed before install")
	}
	exe := filepath.Join(home, `odd "dir"`, "promptconduit")
	for i := 0; i < 2; i++ { // a second install changes nothing
		if err := installPi(exe); err != nil {
			t.Fatal(err)
		}
	}
	if !inspectPi(home).Installed || piExtensionBinary(home) != exe {
		t.Fatalf("status %+v, binary %q", inspectPi(home), piExtensionBinary(home))
	}
	target, ok := mcpTargetFor("pi")
	if !ok || !target.hooksInstalled(home) {
		t.Fatal("no installed MCP target for pi")
	}
	if err := target.register(home, exe); err != nil {
		t.Fatal(err)
	}
	if got := readTestFile(t, mcp); !strings.Contains(got, "docs-mcp") || !strings.Contains(got, `"promptconduit"`) {
		t.Fatalf("mcp.json after install: %s", got)
	}

	if _, err := target.unregister(home); err != nil {
		t.Fatal(err)
	}
	if err := uninstallPi(); err != nil {
		t.Fatal(err)
	}
	if piInstalled(home) {
		t.Error("extension still there")
	}
	var cfg struct {
		Servers map[string]interface{} `json:"mcpServers"`
		Extra   int                    `json:"extra"`
	}
	if err := json.Unmarshal([]byte(readTestFile(t, mcp)), &cfg); err != nil || cfg.Extra != 1 || len(cfg.Servers) != 1 || cfg.Servers["docs"] == nil {
		t.Errorf("mcp.json after uninstall: %+v (%v)", cfg, err)
	}
	if readTestFile(t, settings) != `{"theme":"dark"}` || readTestFile(t, other) != "export default () => {}\n" {
		t.Error("uninstall touched other Pi files")
	}
}

func TestPiInstallLeavesForeignFile(t *testing.T) {
	home := isolatedHome(t)
	writeTestFile(t, piExtensionPath(home), "// someone else's\n")
	if err := installPi("/bin/promptconduit"); err == nil {
		t.Error("overwrote a file that isn't ours")
	}
	if err := uninstallPi(); err != nil || readTestFile(t, piExtensionPath(home)) != "// someone else's\n" {
		t.Errorf("uninstall touched a file that isn't ours (%v)", err)
	}
}

func TestPiExtensionPlaceholder(t *testing.T) {
	if strings.Count(piExtensionSource, piBinPlaceholder) != 1 || !strings.HasPrefix(piExtensionSource, piExtensionMarker) {
		t.Error("pi_extension.ts lost its marker or binary placeholder")
	}
}

// piSessionFile writes a Pi session started in cwd that used
// 1M input tokens of claude-opus-5-5 at `at`.
func piSessionFile(t *testing.T, home, id, cwd string, at time.Time) {
	t.Helper()
	ts := at.UTC().Format("2006-01-02T15:04:05.000Z")
	writeTestFile(t, filepath.Join(home, ".pi", "agent", "sessions", "--x--", "t_"+id+".jsonl"),
		`{"type":"session","version":3,"id":"`+id+`","timestamp":"`+ts+`","cwd":"`+cwd+`"}
{"type":"message","id":"e-`+id+`","timestamp":"`+ts+`","message":{"role":"assistant","model":"claude-opus-5-5","usage":{"input":1000000,"output":0,"cacheRead":0,"cacheWrite":0,"cost":{"total":0}}}}
`)
}

func readCostLog(t *testing.T) string {
	t.Helper()
	f, err := openCostLog(costWindowStart(7))
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestPiCostInReports(t *testing.T) {
	home := isolatedHome(t)
	now := time.Now()
	const id = "01a2a14b-0000-7000-8000-0000000000aa"
	piSessionFile(t, home, id, "/work/demo", now)

	if got := readCostLog(t); got != "" {
		t.Fatalf("Pi was read without being installed: %s", got)
	}
	if piSpendToday(now, time.Local) != 0 {
		t.Fatal("Pi spend counted without being installed")
	}
	if err := installPi("/bin/promptconduit"); err != nil {
		t.Fatal(err)
	}

	// An event log with a last line still being written.
	log := `{"tool":"cursor","partial`
	writeTestFile(t, eventlog.EventsJSONLPath(), log)
	merged := readCostLog(t)
	days, err := aggregateCostHistory(strings.NewReader(merged), now, 7, time.Local)
	if err != nil || len(days) != 1 || days[0].Requests != 1 || days[0].Input != 1000000 || days[0].CostTotal <= 0 {
		t.Fatalf("history = %+v (%v)", days, err)
	}
	if got := piSpendToday(now, time.Local); got != days[0].CostTotal {
		t.Errorf("today = %v, want %v", got, days[0].CostTotal)
	}
	if readTestFile(t, eventlog.EventsJSONLPath()) != log {
		t.Error("the event log was written to")
	}

	cutoff := now.Add(-time.Hour)
	for tool, want := range map[string]int{"pi": 1, "all": 1, "claude-code": 0} {
		if ms, err := withPiUsage(nil, tool, cutoff, now.Add(time.Minute)); err != nil || len(ms) != want {
			t.Errorf("withPiUsage(%s) = %+v (%v), want %d", tool, ms, err, want)
		}
	}

	s, ok, err := newestPiSession("/work/demo", false)
	if err != nil || !ok || s.SessionID != id || s.Tool != cost.ToolPi {
		t.Errorf("newest = %+v %v %v", s, ok, err)
	}
	if _, ok, _ := newestPiSession("/work/elsewhere", false); ok {
		t.Error("found a session of another folder")
	}
	if s, ok, err := piSessionByID(id, time.Time{}, time.Time{}); err != nil || !ok || s.Requests != 1 {
		t.Errorf("by id = %+v %v %v", s, ok, err)
	}
	if s, _, _ := piSessionByID(id, now.Add(time.Hour), time.Time{}); s.Requests != 0 {
		t.Errorf("window ignored: %+v", s)
	}
}

func TestSessionLabel(t *testing.T) {
	const id = "01a2a14b-0000-7000-8000-0000000000aa"
	if got := sessionLabel(id, "pi"); got != "000000aa" {
		t.Errorf("pi label %q", got)
	}
	if got := sessionLabel(id, "claude-code"); got != shortSessionID(id) {
		t.Errorf("claude label %q", got)
	}
}

func TestReconcilePiExtensionRefreshes(t *testing.T) {
	home := isolatedHome(t)
	reconcilePiExtension()
	if fileExists(piExtensionPath(home)) {
		t.Fatal("added the extension to a machine without it")
	}
	writeTestFile(t, piExtensionPath(home), piExtensionMarker+"\n// old version\n")
	reconcilePiExtension()
	if bytes.Contains([]byte(readTestFile(t, piExtensionPath(home))), []byte("old version")) {
		t.Error("extension not refreshed")
	}
}

func TestPiPackageCountsAsInstalled(t *testing.T) {
	home := isolatedHome(t)
	settings := filepath.Join(home, ".pi", "agent", "settings.json")
	for source, want := range map[string]bool{
		`"npm:pi-promptconduit"`:                                   true,
		`"npm:pi-promptconduit@0.1.0"`:                             true,
		`"git:github.com/promptconduit/cli"`:                       true,
		`"https://github.com/promptconduit/cli.git@v1"`:            true,
		`{"source":"git:git@github.com:promptconduit/cli@v1"}`:     true,
		`"npm:pi-promptconduit-other"`:                             false,
		`"git:github.com/promptconduit/client"`:                    false,
		`{"source":"npm:@example/pi-tools","extensions":["a.ts"]}`: false,
	} {
		writeTestFile(t, settings, `{"packages":["npm:x",`+source+`]}`)
		if got := piActive(home); got != want {
			t.Errorf("%s: active = %v, want %v", source, got, want)
		}
	}

	writeTestFile(t, settings, `{"packages":["npm:pi-promptconduit"]}`)
	piSessionFile(t, home, "01a2a14b-0000-7000-8000-0000000000aa", "/work/demo", time.Now())
	if piSpendToday(time.Now(), time.Local) <= 0 {
		t.Error("cost ignores the Pi package")
	}
	if s := inspectPi(home); !s.Installed || s.Detail != "Pi package" {
		t.Errorf("status = %+v", s)
	}
	target, _ := mcpTargetFor("pi")
	if !target.available(home, mcpState{}) || target.available(home, mcpState{DisabledTools: []string{"pi"}}) {
		t.Error("MCP status ignores the Pi package or the opt-out")
	}
	if err := uninstallPi(); err != nil || !piPackageInstalled(home) {
		t.Errorf("uninstall touched Pi's settings (%v)", err)
	}
}
