package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

var budgetNow = time.Date(2026, 12, 14, 15, 0, 0, 0, time.UTC)

func TestCheckBudgetsLocalCaps(t *testing.T) {
	cases := []struct {
		name              string
		caps              localCaps
		today, session    float64
		wantBlock, wantOK bool // wantOK: no warning either
		wantIn            string
	}{
		{"no caps", localCaps{}, 100, 100, false, true, ""},
		{"under soft cap", localCaps{DayUSD: 40}, 39, 0, false, true, ""},
		{"soft cap reached warns", localCaps{DayUSD: 40}, 41, 0, false, false, "over its $40.00 cap"},
		{"hard cap at 80% warns", localCaps{DayUSD: 40, Hard: true}, 33, 0, false, false, "82% of its $40.00 hard cap"},
		{"hard cap below 80% quiet", localCaps{DayUSD: 40, Hard: true}, 20, 0, false, true, ""},
		{"hard day cap blocks", localCaps{DayUSD: 40, Hard: true}, 40, 0, true, false, "Today's AI spend"},
		{"hard session cap blocks", localCaps{SessionUSD: 5, Hard: true}, 1, 5.5, true, false, "This session's AI spend"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := checkBudgets(budgetState{Now: budgetNow, Caps: tc.caps, TodayUSD: tc.today, SessionUSD: tc.session})
			if v.Block != tc.wantBlock {
				t.Fatalf("block = %v, want %v (%+v)", v.Block, tc.wantBlock, v)
			}
			if tc.wantOK && (v.Warn != "" || v.Reason != "") {
				t.Fatalf("want no verdict, got %+v", v)
			}
			msg := v.Reason + v.Warn
			if tc.wantIn != "" && !strings.Contains(msg, tc.wantIn) {
				t.Fatalf("%q missing %q", msg, tc.wantIn)
			}
			if v.Block && !strings.Contains(v.Reason, allowCommand) {
				t.Fatalf("block reason must name the override: %q", v.Reason)
			}
		})
	}
}

func TestCheckBudgetsOverride(t *testing.T) {
	s := budgetState{Now: budgetNow, Caps: localCaps{DayUSD: 40, Hard: true}, TodayUSD: 50, AllowUntil: budgetNow.Add(time.Hour)}
	v := checkBudgets(s)
	if v.Block || !strings.Contains(v.Warn, "not blocking: override until") {
		t.Fatalf("override should turn the block into a warning, got %+v", v)
	}
	s.AllowUntil = budgetNow.Add(-time.Minute) // expired
	if v := checkBudgets(s); !v.Block {
		t.Fatalf("expired override should block, got %+v", v)
	}
}

func TestCheckBudgetsTeam(t *testing.T) {
	team := &budgetCache{
		FetchedAt: budgetNow.Add(-5 * time.Minute),
		UserID:    "u1",
		Enforced: []enforcedBudget{
			{Scope: "repo", ScopeValue: "acme/api", Label: "acme/api", MonthlyUSD: 500, SpendUSD: 510},
			{Scope: "member", ScopeValue: "u2", MonthlyUSD: 100, SpendUSD: 200},
		},
	}
	if v := checkBudgets(budgetState{Now: budgetNow, Team: team, Repo: "acme/api"}); !v.Block || !strings.Contains(v.Reason, "acme/api") {
		t.Fatalf("enforced repo budget should block in that repo, got %+v", v)
	}
	if v := checkBudgets(budgetState{Now: budgetNow, Team: team, Repo: "acme/web"}); v.Block || v.Warn != "" {
		t.Fatalf("another repo and another member's budget don't apply, got %+v", v)
	}
	team.UserID = "u2"
	if v := checkBudgets(budgetState{Now: budgetNow, Team: team, Repo: "acme/web"}); !v.Block {
		t.Fatalf("own member budget should block, got %+v", v)
	}

	// Fail open: a cache over an hour old (platform unreachable) or from
	// last month never blocks.
	stale := *team
	stale.FetchedAt = budgetNow.Add(-2 * time.Hour)
	if v := checkBudgets(budgetState{Now: budgetNow, Team: &stale, Repo: "acme/api"}); v.Block || v.Warn != "" {
		t.Fatalf("stale cache must not block, got %+v", v)
	}
	lastMonth := *team
	lastMonth.FetchedAt = time.Date(2026, 11, 30, 23, 50, 0, 0, time.UTC)
	if v := checkBudgets(budgetState{Now: time.Date(2026, 12, 1, 0, 10, 0, 0, time.UTC), Team: &lastMonth, Repo: "acme/api"}); v.Block {
		t.Fatalf("last month's spend must not block, got %+v", v)
	}

	warn := &budgetCache{FetchedAt: budgetNow, Enforced: []enforcedBudget{{Scope: "org", MonthlyUSD: 1000, SpendUSD: 850}}}
	if v := checkBudgets(budgetState{Now: budgetNow, Team: warn}); v.Block || !strings.Contains(v.Warn, "whole-team") {
		t.Fatalf("org budget at 85%% should warn, got %+v", v)
	}
}

func TestSameRepo(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"acme/api", "acme/api", true},
		{"Acme/API", "acme/api", true},
		{"api", "acme/api", true},
		{"acme/api", "other/api", false},
		{"acme/api", "", false},
	} {
		if got := sameRepo(tc.a, tc.b); got != tc.want {
			t.Errorf("sameRepo(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestApplyBudgetVerdict(t *testing.T) {
	block := budgetVerdict{Block: true, Reason: "over"}

	r := continueResponse("", "")
	applyBudgetVerdict(r, "UserPromptSubmit", block)
	if r["decision"] != "block" || r["reason"] != "over" {
		t.Fatalf("prompt block: %v", r)
	}

	r = continueResponse("", "")
	applyBudgetVerdict(r, "PreToolUse", block)
	hso, _ := r["hookSpecificOutput"].(map[string]interface{})
	if hso["permissionDecision"] != "deny" || hso["permissionDecisionReason"] != "over" {
		t.Fatalf("tool block: %v", r)
	}

	// A warning joins context already set for the event.
	r = continueResponse("UserPromptSubmit", "memories")
	applyBudgetVerdict(r, "UserPromptSubmit", budgetVerdict{Warn: "near cap"})
	hso, _ = r["hookSpecificOutput"].(map[string]interface{})
	if hso["additionalContext"] != "memories\n\nnear cap" || r["systemMessage"] != "near cap" {
		t.Fatalf("warn: %v", r)
	}

	// No verdict leaves the plain reply.
	r = continueResponse("", "")
	applyBudgetVerdict(r, "PreToolUse", budgetVerdict{})
	if len(r) != 1 || r["continue"] != true {
		t.Fatalf("plain reply changed: %v", r)
	}
}

func slSessionCostLine(session, reqID, ts string, usd float64) string {
	return fmt.Sprintf(`{"session_id":%q,"captured_at":%q,"enrichments":{"cost":{"requests":[{"request_id":%q,"ts":%q,"model":"m","model_priced":true,"tokens":{},"usd":{"total":%v}}]}}}`+"\n", session, ts, reqID, ts, usd)
}

func TestSpendSoFarSessionsAcrossDayRollover(t *testing.T) {
	dir := t.TempDir()
	logPath, cachePath := filepath.Join(dir, "events.jsonl"), filepath.Join(dir, "cache.json")
	loc := time.UTC
	day1 := time.Date(2026, 12, 14, 23, 0, 0, 0, loc)

	appendLog(t, logPath, slSessionCostLine("s1", "r1", "2026-12-14T22:00:00Z", 3)+
		slSessionCostLine("s2", "r2", "2026-12-14T22:30:00Z", 1))
	c, err := spendSoFar(logPath, cachePath, day1, loc)
	if err != nil || c.Total != 4 || c.Sessions["s1"].USD != 3 || c.Sessions["s2"].USD != 1 {
		t.Fatalf("day 1: %+v %v", c, err)
	}

	// Past midnight the day total starts over; the session that carries on
	// keeps its spend, so a session cap holds across midnight.
	day2 := time.Date(2026, 12, 15, 0, 30, 0, 0, loc)
	appendLog(t, logPath, slSessionCostLine("s1", "r3", "2026-12-15T00:10:00Z", 2.5))
	c, _ = spendSoFar(logPath, cachePath, day2, loc)
	if c.Total != 2.5 || c.Sessions["s1"].USD != 5.5 {
		t.Fatalf("day 2: total %v, s1 %v", c.Total, c.Sessions["s1"].USD)
	}

	// Two days on, sessions not seen since are dropped.
	day4 := time.Date(2026, 12, 17, 9, 0, 0, 0, loc)
	c, _ = spendSoFar(logPath, cachePath, day4, loc)
	if c.Total != 0 || len(c.Sessions) != 0 {
		t.Fatalf("day 4: %+v", c)
	}
}

func TestBudgetCommands(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PROMPTCONDUIT_API_KEY", "")

	run := func(args ...string) string {
		t.Helper()
		budgetSetSession, budgetSetDay, budgetSetHard, budgetSetSoft = 0, 0, false, false
		budgetClearSess, budgetClearDay, budgetAllowFor, budgetAllowOff, budgetJSON = false, false, time.Hour, false, false
		for _, c := range []*cobra.Command{budgetSetCmd, budgetClearCmd, budgetAllowCmd, budgetCmd} {
			resetFlags(c)
		}
		var out bytes.Buffer
		rootCmd.SetOut(&out)
		rootCmd.SetErr(&out)
		rootCmd.SetArgs(args)
		if err := rootCmd.Execute(); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out.String())
		}
		return out.String()
	}

	run("budget", "set", "--session", "5", "--day", "40", "--hard")
	caps := readLocalCaps(budgetCapsPath())
	if caps != (localCaps{SessionUSD: 5, DayUSD: 40, Hard: true}) {
		t.Fatalf("caps after set: %+v", caps)
	}
	run("budget", "set", "--soft")
	if c := readLocalCaps(budgetCapsPath()); c.Hard || c.DayUSD != 40 {
		t.Fatalf("--soft should keep amounts and drop hard: %+v", c)
	}
	run("budget", "clear", "--session")
	if c := readLocalCaps(budgetCapsPath()); c.SessionUSD != 0 || c.DayUSD != 40 {
		t.Fatalf("clear --session: %+v", c)
	}

	run("budget", "allow", "--for", "30m")
	a := readBudgetAllow(budgetAllowPath())
	if d := time.Until(a.Until); d < 29*time.Minute || d > 31*time.Minute {
		t.Fatalf("allow until %v", a.Until)
	}
	if out := run("budget", "--json"); !strings.Contains(out, `"allow_until"`) || !strings.Contains(out, `"day_cap_usd": 40`) {
		t.Fatalf("budget --json: %s", out)
	}
	run("budget", "allow", "--off")
	if _, err := os.Stat(budgetAllowPath()); !os.IsNotExist(err) {
		t.Fatalf("allow --off should remove the override")
	}

	run("budget", "clear")
	if _, err := os.Stat(budgetCapsPath()); !os.IsNotExist(err) {
		t.Fatalf("clear should remove the caps file")
	}
}

func TestEnforcedBudgetsFromReply(t *testing.T) {
	var data map[string]interface{}
	_ = json.Unmarshal([]byte(`{"viewerUserId":"u1","budgets":[
		{"scope":"org","monthlyUsd":1000,"spendUsd":10,"enforce":false},
		{"scope":"repo","scopeValue":"acme/api","label":"acme/api","monthlyUsd":500,"spendUsd":20,"enforce":true}]}`), &data)
	got := enforcedBudgets(data)
	if len(got) != 1 || got[0].ScopeValue != "acme/api" || got[0].MonthlyUSD != 500 {
		t.Fatalf("got %+v", got)
	}
}
