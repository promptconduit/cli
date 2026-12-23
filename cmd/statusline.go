package cmd

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/promptconduit/cli/internal/client"
	"github.com/promptconduit/cli/internal/eventlog"
	"github.com/spf13/cobra"
)

// The statusline runs every time Claude Code redraws its status bar, so it
// must stay fast: session cost comes from Claude Code's own stdin payload,
// today's cost from an incremental scan of the local event log (only the
// bytes appended since the last run), and budget left from a cache that a
// detached child refreshes at most every budgetCacheTTL.
const (
	statuslineTodayFile  = "statusline-today.json"
	statuslineBudgetFile = "statusline-budget.json"
	budgetCacheTTL       = 10 * time.Minute
	// budgetRetryAfter spaces out refresh attempts when the API is failing.
	budgetRetryAfter = 2 * time.Minute
)

var (
	statuslineRefreshBudget bool
	statuslineJSON          bool
	statuslineForce         bool
	statuslineNoSync        bool
)

var statuslineCmd = &cobra.Command{
	Use:   "statusline",
	Short: "One-line AI cost for Claude Code's status bar: session, today, budget left",
	Long: `Print one line for Claude Code's status bar:

  $1.24 session · $18.90 today · $412 left of $2,000 team budget · block 62% · runs out ~16:40

Claude Code runs it with a JSON payload on stdin (its statusLine command).
The session figure is Claude Code's own session cost. Today's figure is every
priced request on this machine since local midnight, from the local event log,
across all sessions and tools. Budget left is the team's org-wide monthly
budget, shown when you are signed in and the team has one; it is cached and
refreshed in the background every 10 minutes. The 5-hour block forecast
appears once you save a plan with 'promptconduit cost plan' (see
'promptconduit cost blocks'); its limits are estimates. When an API key is
set, a sync segment shows "sync 42 pending" for events still waiting to reach
the service, or "sync ok 3m" with the age of the last successful send. It is
read from local files only and hidden in local-only mode or with --no-sync.

Set it up once with 'promptconduit statusline install', which points
"statusLine" in ~/.claude/settings.json at this command. It won't replace a
statusline you already have unless you pass --force.`,
	Example: `  promptconduit statusline install
  echo '{"cost":{"total_cost_usd":1.24}}' | promptconduit statusline
  promptconduit statusline --json < /dev/null`,
	Args:          cobra.NoArgs,
	SilenceUsage:  true,
	SilenceErrors: true,
	RunE:          runStatusline,
}

var statuslineInstallCmd = &cobra.Command{
	Use:          "install",
	Short:        "Point Claude Code's status bar at 'promptconduit statusline'",
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		path, err := claudeSettingsPath()
		if err != nil {
			return err
		}
		changed, err := installStatusline(path, exe+" statusline", statuslineForce)
		if err != nil {
			return err
		}
		if changed {
			cmd.Printf("✓ Claude Code's status bar now shows PromptConduit cost (%s). New sessions pick it up.\n", path)
		} else {
			cmd.Println("Claude Code's status bar already runs promptconduit statusline.")
		}
		return nil
	},
}

var statuslineUninstallCmd = &cobra.Command{
	Use:          "uninstall",
	Short:        "Remove 'promptconduit statusline' from Claude Code's status bar",
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		path, err := claudeSettingsPath()
		if err != nil {
			return err
		}
		removed, err := uninstallStatusline(path)
		if err != nil {
			return err
		}
		if removed {
			cmd.Println("✓ Removed promptconduit statusline from Claude Code's settings.")
		} else {
			cmd.Println("Claude Code's status bar isn't running promptconduit statusline; nothing changed.")
		}
		return nil
	},
}

func init() {
	statuslineCmd.Flags().BoolVar(&statuslineJSON, "json", false, "Output the figures as JSON instead of one line")
	statuslineCmd.Flags().BoolVar(&statuslineRefreshBudget, "refresh-budget", false, "Fetch the team budget into the cache now and exit")
	_ = statuslineCmd.Flags().MarkHidden("refresh-budget")
	statuslineCmd.Flags().BoolVar(&statuslineNoSync, "no-sync", false, "Hide the cloud sync segment")
	statuslineInstallCmd.Flags().BoolVar(&statuslineForce, "force", false, "Replace a statusline you already have")
	statuslineCmd.AddCommand(statuslineInstallCmd, statuslineUninstallCmd)
	rootCmd.AddCommand(statuslineCmd)
}

// statuslineInput is the part of Claude Code's statusLine payload we read.
type statuslineInput struct {
	SessionID string `json:"session_id"`
	Cost      *struct {
		TotalCostUSD *float64 `json:"total_cost_usd"`
	} `json:"cost"`
}

// statuslineFigures is what the line shows (and --json prints).
type statuslineFigures struct {
	SessionUSD    *float64 `json:"session_usd,omitempty"`
	TodayUSD      float64  `json:"today_usd"`
	BudgetLeftUSD *float64 `json:"budget_left_usd,omitempty"`
	BudgetUSD     *float64 `json:"budget_usd,omitempty"`
	BudgetTeam    string   `json:"budget_team,omitempty"`
	// Block is the 5-hour plan forecast ("block 62% · runs out ~16:40"),
	// shown once a plan is saved with 'promptconduit cost plan'.
	Block       string       `json:"block,omitempty"`
	BlockWindow *usageWindow `json:"block_window,omitempty"`
	// Sync is the cloud sync segment ("sync ok 3m", "sync 42 pending"); empty
	// in local-only mode or with --no-sync. SyncPending counts envelopes
	// still waiting to reach the service.
	Sync        string `json:"sync,omitempty"`
	SyncPending *int   `json:"sync_pending,omitempty"`
}

func runStatusline(cmd *cobra.Command, args []string) error {
	if statuslineRefreshBudget {
		return refreshBudgetCache(time.Now())
	}
	var in statuslineInput
	if stat, err := os.Stdin.Stat(); err == nil && stat.Mode()&os.ModeCharDevice == 0 {
		b, _ := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
		_ = json.Unmarshal(b, &in)
	}
	now := time.Now()
	fig := statuslineFigures{}
	if in.Cost != nil && in.Cost.TotalCostUSD != nil {
		v := *in.Cost.TotalCostUSD
		fig.SessionUSD = &v
	}
	fig.TodayUSD, _ = todayCost(eventlog.EventsJSONLPath(), filepath.Join(eventlog.Dir(), statuslineTodayFile), now, time.Local)
	fig.TodayUSD += piSpendToday(now, time.Local)

	if pc := readPlanConfig(planPath()); pc.limits().BlockUSD > 0 {
		if rep, err := loadBlocksReport(now, defaultBlocksTool, pc); err == nil && rep.Current != nil {
			fig.Block, fig.BlockWindow = statuslineBlock(rep, now), rep.Current
		}
	}

	cfg := client.LoadConfig()
	if cfg.ShouldSend() {
		bc := readBudgetCache(filepath.Join(eventlog.Dir(), statuslineBudgetFile))
		if bc.due(now) {
			spawnBudgetRefresh(filepath.Join(eventlog.Dir(), statuslineBudgetFile), bc, now)
		}
		if bc.MonthlyUSD > 0 {
			left := bc.MonthlyUSD - bc.SpendUSD
			total := bc.MonthlyUSD
			fig.BudgetLeftUSD, fig.BudgetUSD, fig.BudgetTeam = &left, &total, bc.Team
		}
		if !statuslineNoSync {
			fig.Sync, fig.SyncPending = localSyncState(cfg.APIURL, now)
		}
	}

	out := cmd.OutOrStdout()
	if statuslineJSON {
		return printMemoryJSON(out, fig)
	}
	_, _ = fmt.Fprintln(out, formatStatusline(fig))
	return nil
}

// formatStatusline renders the one-line status.
func formatStatusline(f statuslineFigures) string {
	parts := []string{}
	if f.SessionUSD != nil {
		parts = append(parts, fmtUSD(*f.SessionUSD)+" session")
	}
	parts = append(parts, fmtUSD(f.TodayUSD)+" today")
	if f.BudgetLeftUSD != nil && f.BudgetUSD != nil {
		if *f.BudgetLeftUSD < 0 {
			parts = append(parts, fmt.Sprintf("%s over %s budget", fmtUSD(-*f.BudgetLeftUSD), fmtUSD(*f.BudgetUSD)))
		} else {
			parts = append(parts, fmt.Sprintf("%s left of %s budget", fmtUSD(*f.BudgetLeftUSD), fmtUSD(*f.BudgetUSD)))
		}
	}
	if f.Block != "" {
		parts = append(parts, f.Block)
	}
	if f.Sync != "" {
		parts = append(parts, f.Sync)
	}
	return strings.Join(parts, " · ")
}

// localSyncState reads the sync backlog and last-success time from local
// files only (spool, outbox, status.json); it never touches the network.
func localSyncState(apiURL string, now time.Time) (string, *int) {
	pending := eventlog.SpoolCount(apiURL) + eventlog.OutboxCount(apiURL)
	return syncSegment(pending, eventlog.LoadStatus().LastSuccessAt, now), &pending
}

// syncSegment is the cloud sync part of the line, from local state only:
// "sync 42 pending" while envelopes wait in the spool or outbox, otherwise
// "sync ok 3m" with the age of the last successful send. It is empty when
// there is nothing to say (no pending events and no recorded success).
func syncSegment(pending int, lastSuccessAt string, now time.Time) string {
	if pending > 0 {
		return fmt.Sprintf("sync %d pending", pending)
	}
	t, err := time.Parse(time.RFC3339, lastSuccessAt)
	if err != nil {
		return ""
	}
	age := now.Sub(t)
	switch {
	case age < time.Minute:
		return "sync ok now"
	case age < time.Hour:
		return fmt.Sprintf("sync ok %dm", int(age.Minutes()))
	case age < 48*time.Hour:
		return fmt.Sprintf("sync ok %dh", int(age.Hours()))
	default:
		return fmt.Sprintf("sync ok %dd", int(age.Hours()/24))
	}
}

// ---- today's cost, incrementally ----

// todayCache carries today's running total between statusline (and hook
// budget) runs. Offset is how far into the event log has been read; Seen
// holds today's counted request and subagent ids so a re-logged request isn't
// counted twice. Sessions is each session's spend counted so far, kept until
// the day after the session was last seen, so a session cap holds across
// midnight.
type todayCache struct {
	Day      string                  `json:"day"`
	Offset   int64                   `json:"offset"`
	Total    float64                 `json:"total"`
	Seen     map[string]bool         `json:"seen"`
	Sessions map[string]sessionSpend `json:"sessions,omitempty"`
}

// sessionSpend is one session's counted spend and the last day it grew.
type sessionSpend struct {
	USD float64 `json:"usd"`
	Day string  `json:"day"`
}

// todayCost returns the priced spend since local midnight in the event log
// at logPath, reading only what was appended since the last call (state in
// cachePath).
func todayCost(logPath, cachePath string, now time.Time, loc *time.Location) (float64, error) {
	c, err := spendSoFar(logPath, cachePath, now, loc)
	return c.Total, err
}

// spendSoFar brings the cache at cachePath up to date with the event log at
// logPath and returns it. The event log is append-only except when prune
// rewrites it; a shorter file than the saved offset means a rewrite, so it
// rescans.
func spendSoFar(logPath, cachePath string, now time.Time, loc *time.Location) (todayCache, error) {
	nowLocal := now.In(loc)
	day := nowLocal.Format("2006-01-02")
	start := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, loc)

	var c todayCache
	if b, err := os.ReadFile(cachePath); err == nil {
		_ = json.Unmarshal(b, &c)
	}
	f, err := os.Open(logPath)
	if errors.Is(err, os.ErrNotExist) {
		return todayCache{Day: day}, nil
	}
	if err != nil {
		return c, err
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return c, err
	}
	if st.Size() < c.Offset {
		c = todayCache{} // the log was rewritten (prune): rescan from the top
	}
	if c.Day != day {
		// A new day keeps the offset: everything before it was logged
		// before now, and today's requests are counted from here on.
		c.Day, c.Total, c.Seen = day, 0, nil
		yesterday := start.AddDate(0, 0, -1).Format("2006-01-02")
		for id, s := range c.Sessions {
			if s.Day < yesterday {
				delete(c.Sessions, id)
			}
		}
	}
	if c.Seen == nil {
		c.Seen = map[string]bool{}
	}
	if c.Sessions == nil {
		c.Sessions = map[string]sessionSpend{}
	}
	if st.Size() == c.Offset {
		return c, nil
	}
	if _, err := f.Seek(c.Offset, io.SeekStart); err != nil {
		return c, err
	}

	r := bufio.NewReaderSize(f, 256<<10)
	read := c.Offset
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 && line[len(line)-1] == '\n' {
			read += int64(len(line))
			if bytes.Contains(line, costEnrichmentKey) || bytes.Contains(line, subagentEnrichmentKey) {
				byDay := map[string]*costDay{}
				aggregateLine(line, start, nowLocal, loc, c.Seen, byDay)
				if d := byDay[day]; d != nil && d.CostTotal != 0 {
					c.Total += d.CostTotal
					if sid := lineSessionID(line); sid != "" {
						s := c.Sessions[sid]
						s.USD += d.CostTotal
						s.Day = day
						c.Sessions[sid] = s
					}
				}
			}
		}
		// A partial last line (a hook mid-write) is left for next time.
		if err != nil {
			break
		}
	}
	c.Offset = read
	if b, err := json.Marshal(c); err == nil {
		_ = writeFileAtomic(cachePath, b)
	}
	return c, nil
}

// lineSessionID is the session id of one event-log line ("" if none).
func lineSessionID(line []byte) string {
	var e struct {
		SessionID string `json:"session_id"`
	}
	_ = json.Unmarshal(line, &e)
	return e.SessionID
}

// ---- budget cache ----

// budgetCache is the team's org-wide budget as of FetchedAt.
type budgetCache struct {
	FetchedAt   time.Time `json:"fetched_at"`
	AttemptedAt time.Time `json:"attempted_at"`
	Team        string    `json:"team,omitempty"`
	MonthlyUSD  float64   `json:"monthly_usd,omitempty"`
	SpendUSD    float64   `json:"spend_usd,omitempty"`
	// UserID and Enforced feed the hook's team caps (budget.go): the
	// signed-in user's id and the team's budgets marked "enforce".
	UserID   string           `json:"user_id,omitempty"`
	Enforced []enforcedBudget `json:"enforced,omitempty"`
}

func (b budgetCache) due(now time.Time) bool {
	return now.Sub(b.FetchedAt) > budgetCacheTTL && now.Sub(b.AttemptedAt) > budgetRetryAfter
}

func readBudgetCache(path string) budgetCache {
	var b budgetCache
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &b)
	}
	return b
}

// spawnBudgetRefresh starts a detached `statusline --refresh-budget` and
// marks the attempt first, so concurrent redraws don't each start one.
func spawnBudgetRefresh(path string, b budgetCache, now time.Time) {
	b.AttemptedAt = now
	if data, err := json.Marshal(b); err == nil {
		_ = writeFileAtomic(path, data)
	}
	exe, err := os.Executable()
	if err != nil {
		return
	}
	c := exec.Command(exe, "statusline", "--refresh-budget")
	detachProcess(c)
	if c.Start() == nil && c.Process != nil {
		_ = c.Process.Release()
	}
}

// refreshBudgetCache fetches the org-wide budget of the user's team (the
// team named by PROMPTCONDUIT_ORG, else the only one) into the cache. With
// no team or no org-wide budget the cache records none.
func refreshBudgetCache(now time.Time) error {
	path := filepath.Join(eventlog.Dir(), statuslineBudgetFile)
	b := readBudgetCache(path)
	b.AttemptedAt = now
	c, err := newTeamClient()
	if err != nil {
		return err
	}
	org, err := resolveTeamOrgFor(c, "")
	if err != nil {
		// No team (or several and none picked): nothing to show.
		b = budgetCache{FetchedAt: now, AttemptedAt: now}
		data, _ := json.Marshal(b)
		return writeFileAtomic(path, data)
	}
	resp := c.ListBudgets(org.ID)
	if !resp.Success {
		data, _ := json.Marshal(b)
		_ = writeFileAtomic(path, data)
		return teamAPIError("failed to list budgets", resp)
	}
	b = budgetCache{FetchedAt: now, AttemptedAt: now, Team: org.Name}
	b.MonthlyUSD, b.SpendUSD = orgWideBudget(resp.Data)
	b.UserID = jsonStr(resp.Data["viewerUserId"])
	b.Enforced = enforcedBudgets(resp.Data)
	data, err := json.Marshal(b)
	if err != nil {
		return err
	}
	return writeFileAtomic(path, data)
}

// orgWideBudget returns the org-wide budget's monthly amount and
// month-to-date spend from a budgets response (0, 0 when there is none).
func orgWideBudget(data map[string]interface{}) (monthly, spend float64) {
	budgets, _ := data["budgets"].([]interface{})
	for _, raw := range budgets {
		m, _ := raw.(map[string]interface{})
		if jsonStr(m["scope"]) == "org" {
			return jsonNum(m["monthlyUsd"]), jsonNum(m["spendUsd"])
		}
	}
	return 0, 0
}

// ---- settings.json ----

func claudeSettingsPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to get home directory: %w", err)
	}
	return filepath.Join(home, ".claude", "settings.json"), nil
}

func isOurStatusline(v interface{}) bool {
	m, _ := v.(map[string]interface{})
	cmd, _ := m["command"].(string)
	return strings.Contains(cmd, "promptconduit") && strings.HasSuffix(strings.TrimSpace(cmd), " statusline")
}

// installStatusline sets "statusLine" in the Claude Code settings at path.
// It keeps a statusline the user already has unless force is set.
func installStatusline(path, command string, force bool) (bool, error) {
	settings, err := readSettingsMap(path)
	if err != nil {
		return false, err
	}
	if cur, ok := settings["statusLine"]; ok {
		if m, _ := cur.(map[string]interface{}); m != nil && m["command"] == command {
			return false, nil
		}
		if !isOurStatusline(cur) && !force {
			return false, fmt.Errorf("a statusLine is already set in %s; rerun with --force to replace it", path)
		}
	}
	settings["statusLine"] = map[string]interface{}{"type": "command", "command": command, "padding": 0}
	return true, writeSettingsMap(path, settings)
}

// uninstallStatusline removes "statusLine" from the settings at path when it
// runs promptconduit; another statusline is left alone.
func uninstallStatusline(path string) (bool, error) {
	settings, err := readSettingsMap(path)
	if err != nil {
		return false, err
	}
	if !isOurStatusline(settings["statusLine"]) {
		return false, nil
	}
	delete(settings, "statusLine")
	return true, writeSettingsMap(path, settings)
}

func readSettingsMap(path string) (map[string]interface{}, error) {
	settings := map[string]interface{}{}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return settings, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &settings); err != nil {
		return nil, fmt.Errorf("failed to parse %s: %w", path, err)
	}
	return settings, nil
}

func writeSettingsMap(path string, settings map[string]interface{}) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// writeFileAtomic writes data to path through a temp file and a rename.
func writeFileAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-"+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), path)
}
