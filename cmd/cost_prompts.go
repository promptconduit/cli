package cmd

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/promptconduit/cli/internal/eventlog"
	"github.com/spf13/cobra"
)

// promptPreviewLen is how many characters of a prompt the report shows.
const promptPreviewLen = 60

// costPromptRow is one turn: the prompt that opened it and everything it cost
// (every request of the tool-use loop plus the subagents it spawned).
type costPromptRow struct {
	SessionID string  `json:"session_id"`
	Tool      string  `json:"tool"`
	Time      string  `json:"time"`
	Prompt    string  `json:"prompt"`
	Model     string  `json:"model"`
	Tokens    int64   `json:"tokens"`
	USD       float64 `json:"usd"`
	SharePct  float64 `json:"share_pct"`
	Unpriced  bool    `json:"unpriced"`

	at        time.Time
	modelUSD  map[string]float64
	modelToks map[string]int64
}

// costPromptsReport is the --json shape.
type costPromptsReport struct {
	Days     int             `json:"days"`
	TotalUSD float64         `json:"total_usd"`
	Turns    []costPromptRow `json:"turns"`
}

// promptsEnvelope is the slice of a v2 envelope that cost prompts reads.
type promptsEnvelope struct {
	Tool       string `json:"tool"`
	HookEvent  string `json:"hook_event"`
	SessionID  string `json:"session_id"`
	PromptID   string `json:"prompt_id"`
	CapturedAt string `json:"captured_at"`
	RawEvent   struct {
		Prompt string `json:"prompt"`
	} `json:"raw_event"`
	Enrichments struct {
		Cost *struct {
			Requests []struct {
				RequestID   string `json:"request_id"`
				Timestamp   string `json:"ts"`
				Model       string `json:"model"`
				ModelPriced bool   `json:"model_priced"`
				Tokens      struct {
					Input      int64 `json:"input"`
					Output     int64 `json:"output"`
					CacheRead  int64 `json:"cache_read"`
					CacheWrite int64 `json:"cache_write"`
				} `json:"tokens"`
				USD struct {
					Total float64 `json:"total"`
				} `json:"usd"`
			} `json:"requests"`
		} `json:"cost"`
		Subagent *historySubagent `json:"subagent"`
	} `json:"enrichments"`
}

var (
	promptSubmitEvent = []byte(`"hook_event":"UserPromptSubmit"`)
	promptSubmitCur   = []byte(`"hook_event":"beforeSubmitPrompt"`)
)

// previewPrompt collapses whitespace and cuts the text to promptPreviewLen
// characters. The event log is already secret-redacted when written, so the
// text is shown as logged.
func previewPrompt(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > promptPreviewLen {
		return string(r[:promptPreviewLen])
	}
	return s
}

// aggregateCostPrompts groups the `cost` and `subagent` enrichments of an
// events.jsonl stream by turn (session + prompt id) for the last `days`
// calendar days in loc and returns the turns by USD descending, limited to
// `limit` (0 = all) along with the window's total USD, which every share is
// measured against. Requests are counted once; a request or subagent without
// a prompt id belongs to the session's latest prompt. tool, when non-empty,
// keeps only that capture tool.
func aggregateCostPrompts(r io.Reader, now time.Time, days, limit int, loc *time.Location, tool string) ([]costPromptRow, float64, error) {
	if days < 1 {
		return nil, 0, fmt.Errorf("days must be at least 1, got %d", days)
	}
	nowLocal := now.In(loc)
	start := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, -(days - 1))

	type turnKey struct{ session, prompt string }
	turns := map[turnKey]*costPromptRow{}
	texts := map[turnKey]string{}
	lastPrompt := map[string]string{} // session -> latest prompt id
	seen := map[string]bool{}
	total := 0.0

	br := bufio.NewReader(r)
	for {
		line, readErr := br.ReadBytes('\n')
		isPrompt := bytes.Contains(line, promptSubmitEvent) || bytes.Contains(line, promptSubmitCur)
		if len(line) > 0 && (isPrompt || bytes.Contains(line, costEnrichmentKey) || bytes.Contains(line, subagentEnrichmentKey)) {
			var env promptsEnvelope
			if json.Unmarshal(line, &env) == nil && env.SessionID != "" && (tool == "" || env.Tool == tool) {
				if isPrompt && env.PromptID != "" {
					lastPrompt[env.SessionID] = env.PromptID
					texts[turnKey{env.SessionID, env.PromptID}] = env.RawEvent.Prompt
				}
				pid := env.PromptID
				if pid == "" {
					pid = lastPrompt[env.SessionID]
				}
				key := turnKey{env.SessionID, pid}
				add := func(ts string, model string, toks int64, usd float64, priced bool) {
					t, ok := requestTime(ts, env.CapturedAt)
					if !ok {
						return
					}
					t = t.In(loc)
					if t.Before(start) || t.After(nowLocal) {
						return
					}
					row := turns[key]
					if row == nil {
						row = &costPromptRow{SessionID: env.SessionID, Tool: env.Tool, modelUSD: map[string]float64{}, modelToks: map[string]int64{}}
						turns[key] = row
					}
					if row.at.IsZero() || t.Before(row.at) {
						row.at = t
					}
					row.Tokens += toks
					row.modelToks[model] += toks
					if priced {
						row.USD += usd
						row.modelUSD[model] += usd
						total += usd
					} else {
						row.Unpriced = true
					}
				}
				if c := env.Enrichments.Cost; c != nil {
					for _, req := range c.Requests {
						if req.RequestID == "" || seen[req.RequestID] {
							continue
						}
						if _, ok := requestTime(req.Timestamp, env.CapturedAt); !ok {
							continue
						}
						seen[req.RequestID] = true
						toks := req.Tokens.Input + req.Tokens.Output + req.Tokens.CacheRead + req.Tokens.CacheWrite
						add(req.Timestamp, req.Model, toks, req.USD.Total, req.ModelPriced)
					}
				}
				if sa := env.Enrichments.Subagent; sa != nil && sa.Phase == "stop" && sa.AgentID != "" && sa.Tokens != nil && !seen["subagent:"+sa.AgentID] {
					seen["subagent:"+sa.AgentID] = true
					usd := 0.0
					if sa.USD != nil {
						usd = sa.USD.Total
					}
					toks := tokenSum(*sa.Tokens)
					priced := sa.UnpricedRequests == 0
					if sa.ModelPriced != nil {
						priced = *sa.ModelPriced
					} else if usd == 0 && toks > 0 {
						priced = false
					}
					add("", sa.Model, toks, usd, priced)
				}
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return nil, 0, readErr
		}
	}

	out := make([]costPromptRow, 0, len(turns))
	for k, row := range turns {
		row.Prompt = previewPrompt(texts[k])
		row.Model = dominantModel(row.modelUSD, row.modelToks)
		row.Time = row.at.Format(time.RFC3339)
		if total > 0 {
			row.SharePct = row.USD / total * 100
		}
		out = append(out, *row)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.USD != b.USD {
			return a.USD > b.USD
		}
		if a.Tokens != b.Tokens {
			return a.Tokens > b.Tokens
		}
		if !a.at.Equal(b.at) {
			return a.at.After(b.at)
		}
		return a.SessionID < b.SessionID
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, total, nil
}

// dominantModel is the model that cost the turn the most (most tokens when
// nothing was priced).
func dominantModel(usd map[string]float64, toks map[string]int64) string {
	best, bestUSD, bestToks := "", -1.0, int64(-1)
	for m, t := range toks {
		u := usd[m]
		if u > bestUSD || (u == bestUSD && (t > bestToks || (t == bestToks && m < best))) {
			best, bestUSD, bestToks = m, u, t
		}
	}
	return best
}

var (
	costPromptsDays  int
	costPromptsLimit int
	costPromptsTool  string
)

var costPromptsCmd = &cobra.Command{
	Use:   "prompts",
	Short: "Costliest single turns first, from the local event log",
	Long: `Rank individual turns (one prompt and everything it triggered) by cost in the
last --days days, highest first. Each row shows the session id (short), the
time, the first 60 characters of the prompt, the model that cost the most, tokens, cost
in USD and the turn's share of the window's total. Subagent spend is included.

Prompt text comes from the local event log, where secret-looking strings are
already redacted. Reads the local event log only: no network.`,
	Example: `  promptconduit cost prompts
  promptconduit cost prompts --days 30 --limit 3 --tool claude-code --json`,
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE:         runCostPrompts,
}

func init() {
	costPromptsCmd.Flags().IntVar(&costPromptsDays, "days", 7, "number of days to include (1-365)")
	costPromptsCmd.Flags().IntVar(&costPromptsLimit, "limit", 10, "maximum turns to list")
	costPromptsCmd.Flags().StringVar(&costPromptsTool, "tool", "", "only this capture tool (e.g. claude-code, cursor)")
	costPromptsCmd.Flags().BoolVar(&costJSON, "json", false, "emit JSON instead of a table")
	costCmd.AddCommand(costPromptsCmd)
}

func runCostPrompts(cmd *cobra.Command, args []string) error {
	out := cmd.OutOrStdout()
	if costPromptsDays < 1 || costPromptsDays > maxCostDays {
		return fmt.Errorf("--days must be between 1 and %d, got %d", maxCostDays, costPromptsDays)
	}
	if costPromptsLimit < 1 {
		return fmt.Errorf("--limit must be at least 1, got %d", costPromptsLimit)
	}
	var (
		rows  []costPromptRow
		total float64
	)
	// The whole log: a turn's prompt can be older than the window.
	f, err := eventlog.Open(eventlog.EventsJSONLPath(), time.Time{})
	switch {
	case os.IsNotExist(err):
	case err != nil:
		return fmt.Errorf("read event log: %w", err)
	default:
		defer func() { _ = f.Close() }()
		rows, total, err = aggregateCostPrompts(f, time.Now(), costPromptsDays, costPromptsLimit, time.Local, costPromptsTool)
		if err != nil {
			return fmt.Errorf("read event log: %w", err)
		}
	}

	if costJSON {
		if rows == nil {
			rows = []costPromptRow{}
		}
		data, err := json.Marshal(costPromptsReport{Days: costPromptsDays, TotalUSD: total, Turns: rows})
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintln(out, string(data))
		return nil
	}
	if len(rows) == 0 {
		_, _ = fmt.Fprintf(out, "No AI turns with requests in the last %d day(s).\n", costPromptsDays)
		return nil
	}
	_, _ = fmt.Fprintf(out, "%-9s %-16s %-60s %-22s %12s %10s %6s\n", "SESSION", "TIME", "PROMPT", "MODEL", "TOKENS", "COST (USD)", "SHARE")
	for _, r := range rows {
		prompt := r.Prompt
		if prompt == "" {
			prompt = "(prompt not in log)"
		}
		flag := ""
		if r.Unpriced {
			flag = " unpriced"
		}
		_, _ = fmt.Fprintf(out, "%-9s %-16s %-60s %-22.22s %12d %10.4f %5.1f%%%s\n",
			shortSessionID(r.SessionID), r.at.Format("2006-01-02 15:04"), prompt, r.Model, r.Tokens, r.USD, r.SharePct, flag)
	}
	_, _ = fmt.Fprintf(out, "Window total: $%.4f. \"unpriced\": a model missing from the rate table, so part of that turn's cost is not counted.\n", total)
	return nil
}
