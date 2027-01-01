package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/promptconduit/cli/internal/eventlog"
)

var waitsBase = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// waitsLine is one event log record at offset after waitsBase. extra is added
// to raw_event.
func waitsLine(session, event string, offset time.Duration, extra ...string) string {
	return fmt.Sprintf(`{"schema":2,"tool":"claude-code","hook_event":%q,"session_id":%q,"captured_at":%q,"raw_event":{%s},"enrichments":{"vcs":{"repo":"acme/app"}}}`,
		event, session, waitsBase.Add(offset).Format(time.RFC3339), strings.Join(extra, ",")) + "\n"
}

func waitsOf(t *testing.T, cutoff time.Duration, lines ...string) waitsReport {
	t.Helper()
	rep, err := computeWaits(strings.NewReader(strings.Join(lines, "")), time.Time{}, cutoff, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func TestWaitsCountTotalMedian(t *testing.T) {
	rep := waitsOf(t, defaultIdleCutoff,
		waitsLine("a", "UserPromptSubmit", 0),
		waitsLine("a", "Stop", time.Minute),
		waitsLine("a", "UserPromptSubmit", 2*time.Minute), // 1m
		waitsLine("a", "Stop", 3*time.Minute),
		waitsLine("a", "UserPromptSubmit", 5*time.Minute), // 2m
		waitsLine("a", "StopFailure", 6*time.Minute),
		waitsLine("a", "UserPromptSubmit", 16*time.Minute), // 10m
	)
	if rep.Waits != 3 || rep.TotalWaitSeconds != 780 || rep.MedianWaitSeconds != 120 {
		t.Fatalf("got %+v", rep.waitStats)
	}
	if len(rep.Rows) != 1 || rep.Rows[0].Repo != "acme/app" || rep.Rows[0].Day != "2026-12-01" || rep.Rows[0].waitStats != rep.waitStats {
		t.Fatalf("rows = %+v", rep.Rows)
	}
}

func TestWaitsIgnoreSubagentStopsAndUnansweredTurns(t *testing.T) {
	rep := waitsOf(t, defaultIdleCutoff,
		waitsLine("a", "UserPromptSubmit", 0),
		waitsLine("a", "SubagentStop", time.Minute, `"agent_id":"x"`),
		waitsLine("a", "subagentStop", time.Minute),
		waitsLine("a", "Stop", time.Minute, `"agent_id":"x"`),
		waitsLine("a", "UserPromptSubmit", 2*time.Minute),
		waitsLine("a", "Stop", 3*time.Minute), // resumed by a background task
		waitsLine("a", "UserPromptSubmit", 4*time.Minute, `"prompt":"<task-notification>done</task-notification>"`),
		waitsLine("a", "Stop", 5*time.Minute), // final turn
		waitsLine("b", "UserPromptSubmit", 6*time.Minute),
	)
	if rep.Waits != 0 || rep.AwayCount != 0 || len(rep.Rows) != 0 {
		t.Fatalf("got %+v rows %+v", rep.waitStats, rep.Rows)
	}
}

func TestWaitsAwayTime(t *testing.T) {
	lines := []string{
		waitsLine("a", "stop", 0),
		waitsLine("a", "beforeSubmitPrompt", time.Minute),
		waitsLine("a", "Stop", 2*time.Minute),
		waitsLine("a", "UserPromptSubmit", 2*time.Hour+2*time.Minute),
	}
	rep := waitsOf(t, defaultIdleCutoff, lines...)
	want := waitStats{Waits: 1, TotalWaitSeconds: 60, MedianWaitSeconds: 60, AwayCount: 1, AwaySeconds: 7200}
	if rep.waitStats != want {
		t.Fatalf("got %+v", rep.waitStats)
	}
	if rep = waitsOf(t, 3*time.Hour, lines...); rep.Waits != 2 || rep.AwayCount != 0 {
		t.Fatalf("longer cutoff: got %+v", rep.waitStats)
	}
}

func TestWaitsPeakConcurrency(t *testing.T) {
	rep := waitsOf(t, defaultIdleCutoff,
		waitsLine("a", "SessionStart", 0),
		waitsLine("b", "SessionStart", time.Minute),
		waitsLine("c", "SessionStart", 2*time.Minute),
		waitsLine("a", "Stop", 10*time.Minute),
		waitsLine("b", "Stop", 11*time.Minute),
		waitsLine("c", "Stop", 12*time.Minute),
		// d starts as e ends, and a comes back after sitting idle.
		waitsLine("e", "SessionStart", 3*time.Hour),
		waitsLine("e", "SessionEnd", 3*time.Hour+time.Minute),
		waitsLine("d", "SessionStart", 3*time.Hour+time.Minute),
		waitsLine("a", "UserPromptSubmit", 5*time.Hour),
	)
	if rep.PeakConcurrentSessions != 3 {
		t.Fatalf("peak = %d, want 3", rep.PeakConcurrentSessions)
	}
	rep = waitsOf(t, defaultIdleCutoff,
		waitsLine("e", "SessionStart", 0),
		waitsLine("e", "SessionEnd", time.Minute),
		waitsLine("d", "SessionStart", time.Minute),
	)
	if rep.PeakConcurrentSessions != 1 {
		t.Fatalf("back to back: peak = %d, want 1", rep.PeakConcurrentSessions)
	}
}

type noNetwork struct{ t *testing.T }

func (n noNetwork) RoundTrip(r *http.Request) (*http.Response, error) {
	n.t.Errorf("network request to %s", r.URL)
	return nil, errors.New("no network in this test")
}

func TestSessionsWaitsCommand(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("PROMPTCONDUIT_API_KEY", "")
	old := http.DefaultTransport
	http.DefaultTransport = noNetwork{t}
	t.Cleanup(func() {
		http.DefaultTransport = old
		sessionsWaitsSince, sessionsWaitsJSON = "", false
		rootCmd.SetArgs(nil)
		rootCmd.SetOut(os.Stdout)
	})
	// Update checks, card refresh, telemetry and hook migration all skip it.
	if !skipUpdateCheckFor(sessionsWaitsCmd) {
		t.Fatal("sessions waits must skip the background network checks")
	}

	// A closed segment holds the turn end, the live file the prompt.
	live := eventlog.EventsJSONLPath()
	if err := os.MkdirAll(filepath.Dir(live), 0o700); err != nil {
		t.Fatal(err)
	}
	segment := filepath.Join(filepath.Dir(live), "events-20261201T120030.000Z.jsonl")
	for path, line := range map[string]string{
		segment: waitsLine("a", "Stop", 0),
		live:    waitsLine("a", "UserPromptSubmit", time.Minute),
	} {
		if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var out bytes.Buffer
	rootCmd.SetOut(&out)
	rootCmd.SetArgs([]string{"sessions", "waits", "--since", "2026-11-01", "--json"})
	if err := rootCmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var rep waitsReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("%v in %s", err, out.String())
	}
	if rep.Waits != 1 || rep.TotalWaitSeconds != 60 || rep.Since == nil {
		t.Fatalf("got %s", out.String())
	}
}
