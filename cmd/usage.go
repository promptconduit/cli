package cmd

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/promptconduit/cli/internal/eventlog"
	"github.com/spf13/cobra"
)

// `usage mcp` reads the local event log and counts MCP tool and skill calls.
// Local only: no network. Only names, counts and dates are ever decoded into
// the report; tool inputs (other than the skill name) and outputs are not.

var (
	usageToolKey   = []byte(`"tool_name"`)
	usageMCPNameRE = regexp.MustCompile(`^mcp__([A-Za-z0-9_.-]+?)__([A-Za-z0-9_.-]+)$`)
	// usageSkillRE keeps free text out of the report should a call carry
	// something other than a skill name.
	usageSkillRE = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)
)

type usageStats struct {
	Calls    int    `json:"calls"`
	Failures int    `json:"failures"`
	Sessions int    `json:"sessions"`
	LastUsed string `json:"last_used"`
}

type usageTool struct {
	Tool string `json:"tool"`
	usageStats
}

type usageServer struct {
	Server string `json:"server"`
	usageStats
	Tools []usageTool `json:"tools"`
}

type usageSkill struct {
	Skill string `json:"skill"`
	usageStats
}

type usageReport struct {
	Since      *string       `json:"since"`
	MCPServers []usageServer `json:"mcp_servers"`
	Skills     []usageSkill  `json:"skills"`
}

type usageRawCall struct {
	ToolName  string          `json:"tool_name"`
	ToolUseID string          `json:"tool_use_id"`
	Input     json.RawMessage `json:"tool_input"`
	Response  json.RawMessage `json:"tool_response"`
}

type usageEvent struct {
	HookEvent  string `json:"hook_event"`
	SessionID  string `json:"session_id"`
	CapturedAt string `json:"captured_at"`
	RawEvent   struct {
		usageRawCall
		SessionID string         `json:"session_id"`
		ToolCalls []usageRawCall `json:"tool_calls"`
	} `json:"raw_event"`
}

type usageCall struct {
	server, tool, skill, session string
	failed                       bool
	at                           time.Time
}

type usageAgg struct {
	calls, failures int
	sessions        map[string]bool
	last            time.Time
}

func (a *usageAgg) add(c *usageCall) {
	a.calls++
	if c.failed {
		a.failures++
	}
	if c.session != "" {
		if a.sessions == nil {
			a.sessions = map[string]bool{}
		}
		a.sessions[c.session] = true
	}
	if c.at.After(a.last) {
		a.last = c.at
	}
}

func (a *usageAgg) stats(loc *time.Location) usageStats {
	s := usageStats{Calls: a.calls, Failures: a.failures, Sessions: len(a.sessions)}
	if !a.last.IsZero() {
		s.LastUsed = a.last.In(loc).Format("2006-01-02")
	}
	return s
}

func usageAggFor(m map[string]*usageAgg, key string) *usageAgg {
	a := m[key]
	if a == nil {
		a = &usageAgg{}
		m[key] = a
	}
	return a
}

// computeUsage aggregates an events.jsonl stream. A zero since means no bound.
// One call can be logged twice (its PostToolUse event and its batch), so calls
// are merged by session and tool_use_id; either record can mark it failed.
func computeUsage(r io.Reader, since time.Time, loc *time.Location) (usageReport, error) {
	var calls []*usageCall
	seen := map[string]*usageCall{}

	br := bufio.NewReader(r)
	for {
		line, readErr := br.ReadBytes('\n')
		if len(line) > 0 && bytes.Contains(line, usageToolKey) {
			var env usageEvent
			// A type mismatch in one field still leaves the others decoded.
			_ = json.Unmarshal(line, &env)
			at, err := time.Parse(time.RFC3339, env.CapturedAt)
			inWindow := since.IsZero() || (err == nil && !at.Before(since))
			var raws []usageRawCall
			switch strings.ToLower(env.HookEvent) {
			case "posttooluse", "posttoolusefailure":
				raws = []usageRawCall{env.RawEvent.usageRawCall}
			case "posttoolbatch":
				raws = env.RawEvent.ToolCalls
			}
			session := env.SessionID
			if session == "" {
				session = env.RawEvent.SessionID
			}
			for _, raw := range raws {
				if !inWindow {
					break
				}
				c, ok := parseUsageCall(raw)
				if !ok {
					continue
				}
				c.session, c.at = session, at
				c.failed = c.failed || strings.EqualFold(env.HookEvent, "PostToolUseFailure")
				if raw.ToolUseID != "" {
					key := session + "\x00" + raw.ToolUseID
					if prev := seen[key]; prev != nil {
						prev.failed = prev.failed || c.failed
						continue
					}
					seen[key] = c
				}
				calls = append(calls, c)
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return usageReport{}, readErr
		}
	}
	return buildUsageReport(calls, loc), nil
}

// parseUsageCall keeps MCP and skill calls and drops every other tool.
func parseUsageCall(raw usageRawCall) (*usageCall, bool) {
	c := &usageCall{}
	if m := usageMCPNameRE.FindStringSubmatch(raw.ToolName); m != nil {
		c.server, c.tool = m[1], m[2]
	} else if raw.ToolName == "Skill" {
		var in struct {
			Skill string `json:"skill"`
		}
		_ = json.Unmarshal(raw.Input, &in)
		c.skill = strings.TrimPrefix(strings.TrimSpace(in.Skill), "/")
		if !usageSkillRE.MatchString(c.skill) {
			return nil, false
		}
	} else {
		return nil, false
	}
	// Non-object responses (MCP content blocks, strings) carry no flags.
	var resp struct {
		IsError     any `json:"is_error"`
		IsErrorAlt  any `json:"isError"`
		Interrupted any `json:"interrupted"`
	}
	if json.Unmarshal(raw.Response, &resp) == nil {
		c.failed = resp.IsError == true || resp.IsErrorAlt == true || resp.Interrupted == true
	}
	return c, true
}

func buildUsageReport(calls []*usageCall, loc *time.Location) usageReport {
	servers := map[string]*usageAgg{}
	tools := map[string]map[string]*usageAgg{}
	skills := map[string]*usageAgg{}
	for _, c := range calls {
		if c.skill != "" {
			usageAggFor(skills, c.skill).add(c)
			continue
		}
		usageAggFor(servers, c.server).add(c)
		if tools[c.server] == nil {
			tools[c.server] = map[string]*usageAgg{}
		}
		usageAggFor(tools[c.server], c.tool).add(c)
	}

	rep := usageReport{MCPServers: []usageServer{}, Skills: []usageSkill{}}
	for _, name := range usageOrder(servers) {
		s := usageServer{Server: name, usageStats: servers[name].stats(loc), Tools: []usageTool{}}
		for _, tool := range usageOrder(tools[name]) {
			s.Tools = append(s.Tools, usageTool{Tool: tool, usageStats: tools[name][tool].stats(loc)})
		}
		rep.MCPServers = append(rep.MCPServers, s)
	}
	for _, name := range usageOrder(skills) {
		rep.Skills = append(rep.Skills, usageSkill{Skill: name, usageStats: skills[name].stats(loc)})
	}
	return rep
}

// usageOrder returns the names with the most calls first, then by name.
func usageOrder(m map[string]*usageAgg) []string {
	names := make([]string, 0, len(m))
	for n := range m {
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool {
		if m[names[i]].calls != m[names[j]].calls {
			return m[names[i]].calls > m[names[j]].calls
		}
		return names[i] < names[j]
	})
	return names
}

var (
	usageMCPSince string
	usageMCPJSON  bool
)

var usageCmd = &cobra.Command{
	Use:   "usage",
	Short: "Which MCP servers and skills you use, from the local event log",
	Example: `  promptconduit usage mcp
  promptconduit usage mcp --since 7d --json`,
}

var usageMCPCmd = &cobra.Command{
	Use:   "mcp",
	Short: "Calls, failures and sessions per MCP server, tool and skill",
	Long: `Count the MCP tool calls and skill invocations in the local event log: calls,
failures, distinct sessions and last-used date per MCP server (with each of its
tools) and per skill. It counts usage and reliability, not tokens or cost.

A call is counted once it has a result in the log. MCP calls are recognized by
their mcp__<server>__<tool> name, and skills by the Skill tool; calls a capture
tool records any other way are not listed. Tool inputs and outputs are never
printed. The log keeps the retention window (30 days by default, see
'promptconduit prune'). Reads only the local event log: no network.`,
	Example: `  promptconduit usage mcp
  promptconduit usage mcp --since 7d
  promptconduit usage mcp --since 2026-12-01 --json`,
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE:         runUsageMCP,
}

func init() {
	usageMCPCmd.Flags().StringVar(&usageMCPSince, "since", "", "only calls since then: 14d, 36h or a date (2026-12-01)")
	usageMCPCmd.Flags().BoolVar(&usageMCPJSON, "json", false, "emit JSON instead of a table")
	usageCmd.AddCommand(usageMCPCmd)
	rootCmd.AddCommand(usageCmd)
}

func runUsageMCP(cmd *cobra.Command, args []string) error {
	var since time.Time
	if usageMCPSince != "" {
		var err error
		if since, err = parseSince(usageMCPSince, time.Now()); err != nil {
			return err
		}
	}
	var r io.Reader = bytes.NewReader(nil)
	f, err := eventlog.Open(eventlog.EventsJSONLPath(), since)
	if err == nil {
		defer func() { _ = f.Close() }()
		r = f
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("read event log: %w", err)
	}
	rep, err := computeUsage(r, since, time.Local)
	if err != nil {
		return fmt.Errorf("read event log: %w", err)
	}
	if !since.IsZero() {
		s := since.Format(time.RFC3339)
		rep.Since = &s
	}
	out := cmd.OutOrStdout()
	if usageMCPJSON {
		return printMemoryJSON(out, rep)
	}
	renderUsageHuman(out, rep)
	return nil
}

func renderUsageHuman(out io.Writer, rep usageReport) {
	if len(rep.MCPServers) == 0 && len(rep.Skills) == 0 {
		_, _ = fmt.Fprintln(out, "No MCP or skill calls in the local event log yet. Use one in a session with hooks installed, then run this again.")
		return
	}
	row := func(name string, s usageStats) {
		_, _ = fmt.Fprintf(out, "%-44s %7d %8d %8d  %s\n", name, s.Calls, s.Failures, s.Sessions, s.LastUsed)
	}
	header := func(title string) {
		_, _ = fmt.Fprintf(out, "%-44s %7s %8s %8s  %s\n", title, "CALLS", "FAILURES", "SESSIONS", "LAST USED")
	}
	if len(rep.MCPServers) > 0 {
		header("MCP SERVER / TOOL")
		for _, s := range rep.MCPServers {
			row(s.Server, s.usageStats)
			for _, t := range s.Tools {
				row("  "+t.Tool, t.usageStats)
			}
		}
	}
	if len(rep.Skills) > 0 {
		if len(rep.MCPServers) > 0 {
			_, _ = fmt.Fprintln(out)
		}
		header("SKILL")
		for _, s := range rep.Skills {
			row(s.Skill, s.usageStats)
		}
	}
}
