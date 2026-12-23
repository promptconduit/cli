package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/promptconduit/cli/internal/client"
	"github.com/promptconduit/cli/internal/eventlog"
	"github.com/spf13/cobra"
)

// Blocking budgets. Local caps (per session, per day) live in budget.json in
// the config dir; team budgets marked "enforce" come from the statusline's
// budget cache. The Claude Code hook checks both on UserPromptSubmit and
// PreToolUse from local files only: today's and the session's spend come from
// the statusline's incremental scan of the event log, team spend from the
// cache a detached child refreshes every 10 minutes. No network on the hot
// path, and a team cache older than teamCapMaxAge is ignored, so an
// unreachable platform never blocks anyone.
const (
	budgetCapsFile  = "budget.json"
	budgetAllowFile = "budget-allow.json"
	// teamCapMaxAge is how old the team budget cache may be and still block.
	teamCapMaxAge = time.Hour
	// warnAt is the share of a blocking cap at which the agent is warned.
	warnAt = 0.8
	// allowCommand is the override every block message names.
	allowCommand = "promptconduit budget allow --for 1h"
)

// localCaps are this machine's caps. Zero means no cap. Hard caps warn at
// 80% and block at 100%; soft caps only warn, at 100%.
type localCaps struct {
	SessionUSD float64 `json:"session_usd,omitempty"`
	DayUSD     float64 `json:"day_usd,omitempty"`
	Hard       bool    `json:"hard,omitempty"`
}

func (c localCaps) any() bool { return c.SessionUSD > 0 || c.DayUSD > 0 }

// enforcedBudget is a team budget marked "enforce", as cached.
type enforcedBudget struct {
	Scope      string  `json:"scope"`
	ScopeValue string  `json:"scope_value,omitempty"`
	Label      string  `json:"label,omitempty"`
	MonthlyUSD float64 `json:"monthly_usd"`
	SpendUSD   float64 `json:"spend_usd"`
}

// budgetAllow is an override: no blocking until Until.
type budgetAllow struct {
	Until time.Time `json:"until"`
}

func budgetCapsPath() string  { return filepath.Join(client.ConfigDir(), budgetCapsFile) }
func budgetAllowPath() string { return filepath.Join(eventlog.Dir(), budgetAllowFile) }

func readLocalCaps(path string) localCaps {
	var c localCaps
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &c)
	}
	return c
}

func writeLocalCaps(path string, c localCaps) error {
	if !c.any() {
		err := os.Remove(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, data)
}

func readBudgetAllow(path string) budgetAllow {
	var a budgetAllow
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &a)
	}
	return a
}

// enforcedBudgets returns the budgets marked "enforce" from a budgets reply.
func enforcedBudgets(data map[string]interface{}) []enforcedBudget {
	budgets, _ := data["budgets"].([]interface{})
	var out []enforcedBudget
	for _, raw := range budgets {
		m, _ := raw.(map[string]interface{})
		if on, _ := m["enforce"].(bool); !on {
			continue
		}
		out = append(out, enforcedBudget{
			Scope:      jsonStr(m["scope"]),
			ScopeValue: jsonStr(m["scopeValue"]),
			Label:      jsonStr(m["label"]),
			MonthlyUSD: jsonNum(m["monthlyUsd"]),
			SpendUSD:   jsonNum(m["spendUsd"]),
		})
	}
	return out
}

// ---- the check ----

// budgetState is everything the check reads, gathered from local files.
type budgetState struct {
	Now        time.Time
	Caps       localCaps
	TodayUSD   float64
	SessionUSD float64
	// Team is the team budget cache; nil when signed out or local-only.
	Team       *budgetCache
	Repo       string
	AllowUntil time.Time
}

// budgetVerdict is what the hook does: block with Reason, or add Warn to the
// agent's context, or neither.
type budgetVerdict struct {
	Block  bool
	Reason string
	Warn   string
}

// checkBudgets applies the local caps and the team's enforced budgets.
// Blocking wins over warning; an active override turns blocks into warnings.
func checkBudgets(s budgetState) budgetVerdict {
	var blocks, warns []string
	capLine := func(what string, spent, limit float64, hard bool) {
		if limit <= 0 {
			return
		}
		switch {
		case spent >= limit && hard:
			blocks = append(blocks, fmt.Sprintf("%s is %s, at or over its %s hard cap", what, fmtUSD(spent), fmtUSD(limit)))
		case spent >= limit:
			warns = append(warns, fmt.Sprintf("%s is %s, over its %s cap", what, fmtUSD(spent), fmtUSD(limit)))
		case hard && spent >= warnAt*limit:
			warns = append(warns, fmt.Sprintf("%s is %s, %.0f%% of its %s hard cap; at the cap prompts and tool calls are blocked",
				what, fmtUSD(spent), spent/limit*100, fmtUSD(limit)))
		}
	}
	capLine("This session's AI spend", s.SessionUSD, s.Caps.SessionUSD, s.Caps.Hard)
	capLine("Today's AI spend on this machine", s.TodayUSD, s.Caps.DayUSD, s.Caps.Hard)

	for _, b := range applicableTeamBudgets(s.Team, s.Repo, s.Now) {
		capLine(fmt.Sprintf("The team's %s budget this month", teamBudgetName(b)), b.SpendUSD, b.MonthlyUSD, true)
	}

	allowed := s.Now.Before(s.AllowUntil)
	if allowed && len(blocks) > 0 {
		warns = append(blocks, warns...)
		warns[0] += fmt.Sprintf(" (not blocking: override until %s)", s.AllowUntil.Local().Format("15:04"))
		blocks = nil
	}
	if len(blocks) > 0 {
		return budgetVerdict{
			Block: true,
			Reason: "PromptConduit budget: " + strings.Join(blocks, "; ") + ". " +
				"To carry on for an hour run: " + allowCommand + " (or raise the cap: promptconduit budget).",
		}
	}
	if len(warns) > 0 {
		return budgetVerdict{Warn: "PromptConduit budget warning: " + strings.Join(warns, "; ") +
			". Keep the remaining work focused, and tell the user before starting anything costly."}
	}
	return budgetVerdict{}
}

// applicableTeamBudgets returns the enforced team budgets that cover this
// user in this repo. A cache older than teamCapMaxAge, or from an earlier
// month, covers nothing (fail open).
func applicableTeamBudgets(t *budgetCache, repo string, now time.Time) []enforcedBudget {
	if t == nil || len(t.Enforced) == 0 || now.Sub(t.FetchedAt) > teamCapMaxAge {
		return nil
	}
	if t.FetchedAt.UTC().Format("2006-01") != now.UTC().Format("2006-01") {
		return nil
	}
	var out []enforcedBudget
	for _, b := range t.Enforced {
		switch b.Scope {
		case "org":
			out = append(out, b)
		case "member":
			if t.UserID != "" && b.ScopeValue == t.UserID {
				out = append(out, b)
			}
		case "repo":
			if sameRepo(b.ScopeValue, repo) {
				out = append(out, b)
			}
		}
	}
	return out
}

// sameRepo matches a budget's repo against the local repo: the same name
// ("acme/api"), or the same last segment when one side has no owner.
func sameRepo(budgetRepo, repo string) bool {
	a, b := strings.ToLower(strings.TrimSpace(budgetRepo)), strings.ToLower(strings.TrimSpace(repo))
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	if strings.Contains(a, "/") && strings.Contains(b, "/") {
		return false
	}
	return a[strings.LastIndex(a, "/")+1:] == b[strings.LastIndex(b, "/")+1:]
}

func teamBudgetName(b enforcedBudget) string {
	switch b.Scope {
	case "org":
		return "whole-team"
	case "member":
		return "per-member"
	}
	if b.Label != "" {
		return b.Label
	}
	return b.ScopeValue
}

// ---- the hook side ----

// hookBudget is the verdict for this hook run (set by guardBudget).
var hookBudget budgetVerdict

// guardBudget runs the budget check for a Claude Code UserPromptSubmit or
// PreToolUse. It reads local files only; with nothing capped it costs two
// small file reads. While the team has enforced budgets, a due team-cache
// refresh runs in a detached child (refreshTeamCapsAtSessionStart finds new
// ones, as does the statusline).
func guardBudget(cfg *client.Config, sessionID, repo string, now time.Time) budgetVerdict {
	s := budgetState{Now: now, Caps: readLocalCaps(budgetCapsPath()), Repo: repo}
	if cfg.ShouldSend() {
		path := filepath.Join(eventlog.Dir(), statuslineBudgetFile)
		bc := readBudgetCache(path)
		if len(bc.Enforced) > 0 && bc.due(now) {
			spawnBudgetRefresh(path, bc, now)
		}
		s.Team = &bc
	}
	if !s.Caps.any() && len(applicableTeamBudgets(s.Team, repo, now)) == 0 {
		return budgetVerdict{}
	}
	if s.Caps.any() {
		c, _ := spendSoFar(eventlog.EventsJSONLPath(), filepath.Join(eventlog.Dir(), statuslineTodayFile), now, time.Local)
		s.TodayUSD = c.Total + piSpendToday(now, time.Local)
		s.SessionUSD = c.Sessions[sessionID].USD
	}
	s.AllowUntil = readBudgetAllow(budgetAllowPath()).Until
	return checkBudgets(s)
}

// refreshTeamCapsAtSessionStart refreshes the team budget cache in a
// detached child when it's due, so a budget an owner just marked "enforce"
// reaches the hook by the next session.
func refreshTeamCapsAtSessionStart(cfg *client.Config, now time.Time) {
	if !cfg.ShouldSend() {
		return
	}
	path := filepath.Join(eventlog.Dir(), statuslineBudgetFile)
	if bc := readBudgetCache(path); bc.due(now) {
		spawnBudgetRefresh(path, bc, now)
	}
}

// repoFromEnrichments is the vcs slug's repo ("owner/name"), or "".
func repoFromEnrichments(enrichments map[string]json.RawMessage) string {
	raw, ok := enrichments["vcs"]
	if !ok {
		return ""
	}
	var v struct {
		Repo string `json:"repo"`
	}
	_ = json.Unmarshal(raw, &v)
	return v.Repo
}

// applyBudgetVerdict adds the verdict to a Claude Code hook reply. A block
// on UserPromptSubmit stops the prompt (decision "block", the reason shown to
// the user); on PreToolUse it denies the tool call (the reason goes to the
// agent). A warning on UserPromptSubmit goes into the agent's context and is
// shown to the user too.
func applyBudgetVerdict(response map[string]interface{}, event string, v budgetVerdict) {
	switch {
	case v.Block && event == "UserPromptSubmit":
		response["decision"] = "block"
		response["reason"] = v.Reason
	case v.Block && event == "PreToolUse":
		response["hookSpecificOutput"] = map[string]interface{}{
			"hookEventName":            "PreToolUse",
			"permissionDecision":       "deny",
			"permissionDecisionReason": v.Reason,
		}
	case v.Warn != "" && event == "UserPromptSubmit":
		hso, _ := response["hookSpecificOutput"].(map[string]interface{})
		if hso == nil {
			hso = map[string]interface{}{"hookEventName": event}
		}
		if prev, _ := hso["additionalContext"].(string); prev != "" {
			hso["additionalContext"] = prev + "\n\n" + v.Warn
		} else {
			hso["additionalContext"] = v.Warn
		}
		response["hookSpecificOutput"] = hso
		response["systemMessage"] = v.Warn
	}
}

// ---- commands ----

var (
	budgetSetSession float64
	budgetSetDay     float64
	budgetSetHard    bool
	budgetSetSoft    bool
	budgetClearSess  bool
	budgetClearDay   bool
	budgetAllowFor   time.Duration
	budgetAllowOff   bool
	budgetJSON       bool
)

var budgetCmd = &cobra.Command{
	Use:   "budget",
	Short: "Spend caps that warn or stop the agent: per session, per day, and enforced team budgets",
	Long: `Show this machine's spend caps and what they're at now.

Caps are checked by the Claude Code hook before every prompt and tool call,
from local figures only (no network):

  - a soft cap warns the agent (and you) once spend reaches it;
  - a hard cap (--hard) warns at 80% and blocks prompts and tool calls at
    100%, with the reason and the override command.

Team budgets an owner marked "enforce" (promptconduit team budgets set
--enforce) block the same way for everyone they cover. They're read from a
cache refreshed in the background (at session start, and every 10 minutes
while any are enforced); a cache over an hour old
never blocks, so an unreachable service can't strand you.

Blocked mid-task? 'promptconduit budget allow' lets everything through for
an hour (--for to change it).`,
	Example: `  promptconduit budget
  promptconduit budget set --session 5 --day 40 --hard
  promptconduit budget allow --for 1h
  promptconduit budget clear`,
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE:         runBudgetShow,
}

var budgetSetCmd = &cobra.Command{
	Use:   "set",
	Short: "Set a per-session and/or per-day cap (USD); --hard blocks at the cap",
	Example: `  promptconduit budget set --day 40
  promptconduit budget set --session 5 --day 40 --hard
  promptconduit budget set --soft`,
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE:         runBudgetSet,
}

var budgetClearCmd = &cobra.Command{
	Use:          "clear",
	Short:        "Remove the local caps (--session or --day for just one)",
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE:         runBudgetClear,
}

var budgetAllowCmd = &cobra.Command{
	Use:   "allow",
	Short: "Let prompts and tool calls through past any cap for a while (default 1h)",
	Long: `Stop budget caps from blocking for a while (default one hour). Warnings
still show. --off ends the override now.`,
	Example: `  promptconduit budget allow
  promptconduit budget allow --for 30m
  promptconduit budget allow --off`,
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE:         runBudgetAllow,
}

func init() {
	budgetCmd.Flags().BoolVar(&budgetJSON, "json", false, "Output as JSON")
	budgetSetCmd.Flags().Float64Var(&budgetSetSession, "session", 0, "Cap per Claude Code session in USD (0 removes it)")
	budgetSetCmd.Flags().Float64Var(&budgetSetDay, "day", 0, "Cap per day on this machine in USD, since local midnight (0 removes it)")
	budgetSetCmd.Flags().BoolVar(&budgetSetHard, "hard", false, "Block prompts and tool calls at the cap (warn at 80%)")
	budgetSetCmd.Flags().BoolVar(&budgetSetSoft, "soft", false, "Only warn at the cap (the default)")
	budgetClearCmd.Flags().BoolVar(&budgetClearSess, "session", false, "Remove only the session cap")
	budgetClearCmd.Flags().BoolVar(&budgetClearDay, "day", false, "Remove only the daily cap")
	budgetAllowCmd.Flags().DurationVar(&budgetAllowFor, "for", time.Hour, "How long to let everything through")
	budgetAllowCmd.Flags().BoolVar(&budgetAllowOff, "off", false, "End the override now")
	budgetCmd.AddCommand(budgetSetCmd, budgetClearCmd, budgetAllowCmd)
	rootCmd.AddCommand(budgetCmd)
}

// budgetView is what `budget` shows (and --json prints).
type budgetView struct {
	SessionCapUSD float64          `json:"session_cap_usd,omitempty"`
	DayCapUSD     float64          `json:"day_cap_usd,omitempty"`
	Hard          bool             `json:"hard"`
	TodayUSD      float64          `json:"today_usd"`
	AllowUntil    *time.Time       `json:"allow_until,omitempty"`
	TeamEnforced  []enforcedBudget `json:"team_enforced,omitempty"`
	TeamCheckedAt *time.Time       `json:"team_checked_at,omitempty"`
}

func runBudgetShow(cmd *cobra.Command, args []string) error {
	now := time.Now()
	caps := readLocalCaps(budgetCapsPath())
	c, _ := spendSoFar(eventlog.EventsJSONLPath(), filepath.Join(eventlog.Dir(), statuslineTodayFile), now, time.Local)
	v := budgetView{SessionCapUSD: caps.SessionUSD, DayCapUSD: caps.DayUSD, Hard: caps.Hard, TodayUSD: c.Total + piSpendToday(now, time.Local)}
	if a := readBudgetAllow(budgetAllowPath()); now.Before(a.Until) {
		v.AllowUntil = &a.Until
	}
	if client.LoadConfig().ShouldSend() {
		bc := readBudgetCache(filepath.Join(eventlog.Dir(), statuslineBudgetFile))
		if !bc.FetchedAt.IsZero() {
			v.TeamEnforced, v.TeamCheckedAt = bc.Enforced, &bc.FetchedAt
		}
	}
	if budgetJSON {
		return printMemoryJSON(cmd.OutOrStdout(), v)
	}
	writeBudgetView(cmd.OutOrStdout(), v)
	return nil
}

func writeBudgetView(out io.Writer, v budgetView) {
	kind := "soft (warns)"
	if v.Hard {
		kind = "hard (warns at 80%, blocks at 100%)"
	}
	if v.SessionCapUSD <= 0 && v.DayCapUSD <= 0 {
		_, _ = fmt.Fprintln(out, "No local caps. Set one: promptconduit budget set --session 5 --day 40 --hard")
	} else {
		_, _ = fmt.Fprintf(out, "Local caps, %s:\n", kind)
		if v.SessionCapUSD > 0 {
			_, _ = fmt.Fprintf(out, "  per session  %s\n", fmtUSD(v.SessionCapUSD))
		}
		if v.DayCapUSD > 0 {
			_, _ = fmt.Fprintf(out, "  per day      %s (%s spent today)\n", fmtUSD(v.DayCapUSD), fmtUSD(v.TodayUSD))
		}
	}
	if len(v.TeamEnforced) > 0 {
		_, _ = fmt.Fprintln(out, "\nEnforced team budgets (block at 100%):")
		for _, b := range v.TeamEnforced {
			_, _ = fmt.Fprintf(out, "  %-12s %s of %s this month\n", teamBudgetName(b), fmtUSD(b.SpendUSD), fmtUSD(b.MonthlyUSD))
		}
	}
	if v.TeamCheckedAt != nil {
		_, _ = fmt.Fprintf(out, "\nTeam budgets checked %s.\n", v.TeamCheckedAt.Local().Format("Jan 2 15:04"))
	}
	if v.AllowUntil != nil {
		_, _ = fmt.Fprintf(out, "\nOverride on: nothing is blocked until %s (end it: promptconduit budget allow --off).\n",
			v.AllowUntil.Local().Format("15:04"))
	}
}

func runBudgetSet(cmd *cobra.Command, args []string) error {
	f := cmd.Flags()
	if !f.Changed("session") && !f.Changed("day") && !f.Changed("hard") && !f.Changed("soft") {
		return fmt.Errorf("pass --session and/or --day (USD), and --hard to block at the cap")
	}
	if budgetSetHard && budgetSetSoft {
		return fmt.Errorf("pass --hard or --soft, not both")
	}
	if budgetSetSession < 0 || budgetSetDay < 0 {
		return fmt.Errorf("caps must be 0 (none) or more")
	}
	path := budgetCapsPath()
	caps := readLocalCaps(path)
	if f.Changed("session") {
		caps.SessionUSD = budgetSetSession
	}
	if f.Changed("day") {
		caps.DayUSD = budgetSetDay
	}
	if f.Changed("hard") {
		caps.Hard = budgetSetHard
	}
	if f.Changed("soft") && budgetSetSoft {
		caps.Hard = false
	}
	if !caps.any() {
		return fmt.Errorf("no cap to set: pass --session or --day with an amount above 0")
	}
	if err := writeLocalCaps(path, caps); err != nil {
		return err
	}
	// Bring the incremental scan up to date now, so the first hook check
	// after setting a cap reads only what's new.
	c, _ := spendSoFar(eventlog.EventsJSONLPath(), filepath.Join(eventlog.Dir(), statuslineTodayFile), time.Now(), time.Local)
	writeBudgetView(cmd.OutOrStdout(), budgetView{SessionCapUSD: caps.SessionUSD, DayCapUSD: caps.DayUSD, Hard: caps.Hard, TodayUSD: c.Total + piSpendToday(time.Now(), time.Local)})
	return nil
}

func runBudgetClear(cmd *cobra.Command, args []string) error {
	path := budgetCapsPath()
	caps := readLocalCaps(path)
	switch {
	case budgetClearSess || budgetClearDay:
		if budgetClearSess {
			caps.SessionUSD = 0
		}
		if budgetClearDay {
			caps.DayUSD = 0
		}
	default:
		caps = localCaps{}
	}
	if err := writeLocalCaps(path, caps); err != nil {
		return err
	}
	if caps.any() {
		cmd.Println("✓ Cap removed.")
	} else {
		cmd.Println("✓ No local caps.")
	}
	return nil
}

func runBudgetAllow(cmd *cobra.Command, args []string) error {
	path := budgetAllowPath()
	if budgetAllowOff {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		cmd.Println("✓ Override ended: caps block again.")
		return nil
	}
	if budgetAllowFor <= 0 || budgetAllowFor > 24*time.Hour {
		return fmt.Errorf("--for must be between 1m and 24h")
	}
	until := time.Now().Add(budgetAllowFor)
	data, err := json.Marshal(budgetAllow{Until: until})
	if err != nil {
		return err
	}
	if err := writeFileAtomic(path, data); err != nil {
		return err
	}
	cmd.Printf("✓ Budget caps won't block until %s. Warnings still show.\n", until.Format("15:04"))
	return nil
}
