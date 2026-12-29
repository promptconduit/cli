package cmd

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/promptconduit/cli/internal/client"
	"github.com/promptconduit/cli/internal/cost"
	"github.com/promptconduit/cli/internal/eventlog"
	intsync "github.com/promptconduit/cli/internal/sync"
)

// Pi (https://github.com/earendil-works/pi) support is one extension file plus
// an MCP entry. Pi has no shell hooks: the extension adds the memory block to
// each session, and cost is read from Pi's own session files
// (internal/cost/pi.go) when a report runs. For a signed-in user the extension
// also starts a sync of the session, which builds its events from the same
// file (pi_sync.go). Local skill
// detection reads them too (internal/sync/pi.go), and installed skills are
// linked where Pi finds them (skills_files.go). The session files are only
// read while the extension or our Pi package is installed.

//go:embed pi_extension.ts
var piExtensionSource string

const (
	piExtensionFile = "promptconduit.ts"
	// piExtensionMarker is the first line of the file; install and uninstall
	// only touch a file that starts with it.
	piExtensionMarker = "// PromptConduit extension for Pi."
	piBinPlaceholder  = `"__PROMPTCONDUIT_BIN__"`
)

func piExtensionPath(home string) string {
	return filepath.Join(cost.PiAgentDir(home), "extensions", piExtensionFile)
}

func piInstalled(home string) bool {
	data, err := os.ReadFile(piExtensionPath(home))
	return err == nil && bytes.HasPrefix(data, []byte(piExtensionMarker))
}

// piPackageInstalled reports whether the user added our Pi package with
// `pi install` (npm or git; package.json at the root of this repo). Pi lists
// packages in its user settings, as a string or as {"source": ...}.
func piPackageInstalled(home string) bool {
	data, err := os.ReadFile(filepath.Join(cost.PiAgentDir(home), "settings.json"))
	if err != nil {
		return false
	}
	var settings struct {
		Packages []json.RawMessage `json:"packages"`
	}
	if json.Unmarshal(data, &settings) != nil {
		return false
	}
	for _, raw := range settings.Packages {
		var source string
		if json.Unmarshal(raw, &source) != nil {
			var entry struct {
				Source string `json:"source"`
			}
			_ = json.Unmarshal(raw, &entry)
			source = entry.Source
		}
		if piPackageRe.MatchString(source) {
			return true
		}
	}
	return false
}

var piPackageRe = regexp.MustCompile(`^npm:pi-promptconduit(@.*)?$|github\.com[/:]promptconduit/cli(\.git)?(@.*)?$`)

// piActive reports whether PromptConduit runs in Pi, however it got there.
func piActive(home string) bool { return piInstalled(home) || piPackageInstalled(home) }

func piExtensionContent(exe string) ([]byte, error) {
	bin, err := json.Marshal(exe)
	if err != nil {
		return nil, err
	}
	return []byte(strings.Replace(piExtensionSource, piBinPlaceholder, string(bin), 1)), nil
}

// writePiExtension writes our extension, refusing to replace a file of the
// same name that isn't ours.
func writePiExtension(home, exe string) (path string, changed bool, err error) {
	path = piExtensionPath(home)
	content, err := piExtensionContent(exe)
	if err != nil {
		return path, false, err
	}
	old, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return path, false, err
	case bytes.Equal(old, content):
		return path, false, nil
	case !bytes.HasPrefix(old, []byte(piExtensionMarker)):
		return path, false, fmt.Errorf("%s exists and isn't ours; move it away and try again", path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return path, false, err
	}
	return path, true, intsync.WriteFileAtomic(path, content, 0o644)
}

func installPi(exePath string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("failed to get home directory: %w", err)
	}
	path, _, err := writePiExtension(home, exePath)
	if err != nil {
		return err
	}
	fmt.Println("✓ Installed the PromptConduit extension for Pi (experimental)")
	fmt.Printf("  %s\n", path)
	fmt.Println()
	fmt.Println("Each Pi session starts with this project's memory, and Pi's session files count in the")
	fmt.Println("local cost reports: `promptconduit cost`, `cost history --by tool`, `cost sessions --tool pi`.")
	if client.LoadConfig().ShouldSend() {
		fmt.Println("You are signed in, so Pi sessions are uploaded from now on, like Claude Code's: prompts, replies")
		fmt.Println("and token usage. `promptconduit sync pi` adds earlier sessions. To keep everything on this")
		fmt.Println("machine: promptconduit config set --local-only=true")
	} else {
		fmt.Println("Nothing from Pi is uploaded while you are signed out or in local-only mode.")
	}
	fmt.Println("Restart Pi (or run /reload) to load the extension.")
	fmt.Println()
	fmt.Println("`promptconduit skills generate --local` now learns from Pi too, and skills it installs")
	fmt.Println("work in Pi as /skill:<name>.")
	linked, notes, err := linkInstalledSkillsForPi()
	if linked > 0 {
		fmt.Printf("  %d installed skill%s linked for Pi\n", linked, pluralS(linked))
	}
	for _, n := range notes {
		fmt.Printf("  %s\n", n)
	}
	if err != nil {
		fmt.Printf("  Couldn't link installed skills for Pi: %v\n", err)
	}
	fmt.Println()
	return nil
}

func uninstallPi() error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("failed to get home directory: %w", err)
	}
	if piPackageInstalled(home) {
		fmt.Println("The PromptConduit Pi package is managed by Pi: see `pi list`, then `pi remove <source>`.")
	} else if err := unlinkSkillsFromPi(); err != nil {
		fmt.Printf("• Couldn't remove every skill link made for Pi: %v\n", err)
	}
	if !piInstalled(home) {
		fmt.Println("No PromptConduit extension found for Pi - nothing to uninstall")
		return nil
	}
	path := piExtensionPath(home)
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("failed to remove %s: %w", path, err)
	}
	fmt.Printf("Successfully removed the PromptConduit extension from Pi (%s)\n", path)
	return nil
}

// reconcilePiExtension runs once after a CLI upgrade, so an installed
// extension follows the binary.
func reconcilePiExtension() {
	home, err := os.UserHomeDir()
	if err != nil || !piInstalled(home) {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		return
	}
	if exe, err = stableExecutablePath(exe); err == nil {
		_, _, _ = writePiExtension(home, exe)
	}
}

func inspectPi(home string) toolInstallStatus {
	s := newToolStatus(cost.ToolPi, "Pi")
	s.Installed = piActive(home)
	switch {
	case !s.Installed:
		s.Detail = "no extension"
	case !piInstalled(home):
		s.Detail = "Pi package"
	}
	return s
}

var piBinRe = regexp.MustCompile(`(?m)^const BIN = ("(?:[^"\\]|\\.)*");$`)

// piExtensionBinary is the binary the installed extension calls ("" if none).
func piExtensionBinary(home string) string {
	if !piInstalled(home) {
		return ""
	}
	data, _ := os.ReadFile(piExtensionPath(home))
	var bin string
	if m := piBinRe.FindSubmatch(data); m != nil {
		_ = json.Unmarshal(m[1], &bin)
	}
	return bin
}

// ---- cost ----

// piSource returns what reading Pi's sessions needs; ok is false when
// PromptConduit isn't installed for Pi.
func piSource() (dirs []string, table *cost.PriceTable, ok bool, err error) {
	home, err := os.UserHomeDir()
	if err != nil || !piActive(home) {
		return nil, nil, false, nil
	}
	table, err = cost.LoadPriceTable()
	if err != nil {
		return nil, nil, false, fmt.Errorf("load pricing table: %w", err)
	}
	cwd, _ := os.Getwd()
	return cost.PiSessionDirs(home, cwd), table, true, nil
}

// piEnvelopes renders Pi's usage since `since` as event-log lines (one per
// session, in memory only), so every report counts it with the code it
// already has. A request copied by /fork or /clone appears once.
func piEnvelopes(since time.Time) ([]byte, error) {
	dirs, table, ok, err := piSource()
	if err != nil || !ok {
		return nil, err
	}
	var buf bytes.Buffer
	for _, s := range cost.DedupePiSessions(cost.ReadPiSessions(dirs, since, table)) {
		if len(s.Requests) == 0 {
			continue
		}
		enrichments := map[string]interface{}{"cost": map[string]interface{}{"requests": s.Requests}}
		if s.Cwd != "" {
			enrichments["vcs"] = map[string]string{"repo": filepath.Base(s.Cwd)}
		}
		line, err := json.Marshal(map[string]interface{}{
			"tool": cost.ToolPi, "session_id": s.ID, "captured_at": s.StartedAt,
			// Pi only spends in answer to a prompt.
			"prompt_id": s.ID, "enrichments": enrichments,
		})
		if err != nil {
			return nil, err
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	return buf.Bytes(), nil
}

// openCostLog opens the event log followed by Pi's usage since `since`. With
// neither, the error is os.ErrNotExist, as for a missing log.
func openCostLog(since time.Time) (io.ReadCloser, error) {
	pi, err := piEnvelopes(since)
	if err != nil {
		return nil, err
	}
	f, err := eventlog.Open(eventlog.EventsJSONLPath(), since)
	switch {
	case len(pi) == 0:
		if err != nil {
			return nil, err
		}
		return f, nil
	case errors.Is(err, os.ErrNotExist):
		return io.NopCloser(bytes.NewReader(pi)), nil
	case err != nil:
		return nil, err
	}
	// The newline ends a last log line a hook is still writing.
	return struct {
		io.Reader
		io.Closer
	}{io.MultiReader(f, strings.NewReader("\n"), bytes.NewReader(pi)), f}, nil
}

// costWindowStart is a safe lower bound for a report over the last n days.
func costWindowStart(n int) time.Time { return time.Now().AddDate(0, 0, -(n + 1)) }

// piSpendToday is Pi's priced spend since local midnight. Like the event-log
// scan beside it, it reports 0 rather than fail a statusline or a hook.
func piSpendToday(now time.Time, loc *time.Location) float64 {
	n := now.In(loc)
	start := time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, loc)
	lines, err := piEnvelopes(start)
	if err != nil || len(lines) == 0 {
		return 0
	}
	days, err := aggregateCostHistory(bytes.NewReader(lines), now, 1, loc)
	if err != nil || len(days) == 0 {
		return 0
	}
	return days[0].CostTotal
}

// withPiUsage adds Pi's per-minute usage since cutoff to a plan-window
// report that counts it (--tool pi or all).
func withPiUsage(ms []usageMinute, tool string, cutoff, now time.Time) ([]usageMinute, error) {
	if tool != cost.ToolPi && tool != "all" {
		return ms, nil
	}
	lines, err := piEnvelopes(cutoff)
	if err != nil {
		return ms, err
	}
	rows := map[string]*costDay{}
	seen := map[string]bool{}
	bucket := func(t time.Time, tool string) (string, costDay) {
		unix := strconv.FormatInt(t.Truncate(time.Minute).Unix(), 10)
		return unix, costDay{Day: unix, Tool: tool}
	}
	for _, line := range bytes.Split(lines, []byte("\n")) {
		if len(line) > 0 {
			aggregateLineBy(line, cutoff, now, time.UTC, seen, rows, bucket)
		}
	}
	out := append([]usageMinute(nil), ms...)
	for _, d := range rows {
		unix, _ := strconv.ParseInt(d.Day, 10, 64)
		out = append(out, usageMinute{
			Minute: unix, Tool: d.Tool, USD: d.CostTotal, Requests: d.Requests,
			Tokens: d.Input + d.Output + d.CacheRead + d.CacheWrite,
		})
	}
	return pruneMinutes(out, cutoff), nil
}

// newestPiSession totals the most recently used Pi session started in cwd
// (in any folder when all is set).
func newestPiSession(cwd string, all bool) (cost.SessionSummary, bool, error) {
	dirs, table, ok, err := piSource()
	if err != nil || !ok {
		return cost.SessionSummary{}, false, err
	}
	want := resolvePath(cwd)
	s, ok := cost.NewestPiSession(dirs, table, func(s cost.PiSession) bool {
		return all || resolvePath(s.Cwd) == want
	})
	if !ok {
		return cost.SessionSummary{}, false, nil
	}
	return s.Summary(), true, nil
}

// piSessionByID totals one Pi session's requests in [from, to].
func piSessionByID(id string, from, to time.Time) (cost.SessionSummary, bool, error) {
	dirs, table, ok, err := piSource()
	if err != nil || !ok {
		return cost.SessionSummary{}, false, err
	}
	s, ok := cost.FindPiSession(dirs, id, table)
	if !ok {
		return cost.SessionSummary{}, false, nil
	}
	return s.Within(from, to).Summary(), true, nil
}

// newerSummary reports whether a was active after b.
func newerSummary(a, b cost.SessionSummary) bool {
	ta, errA := time.Parse(time.RFC3339Nano, a.UpdatedAt)
	tb, errB := time.Parse(time.RFC3339Nano, b.UpdatedAt)
	return errA == nil && (errB != nil || ta.After(tb))
}
