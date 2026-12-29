package cmd

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"time"

	"github.com/promptconduit/cli/internal/cost"
	"github.com/promptconduit/cli/internal/eventlog"
	"github.com/spf13/cobra"
)

// `cost subagents` reads the local event log and reports, per session, how much
// work subagents did, on which models, how much cached context each call
// re-read, and their share of the spend. Local only: no network, no telemetry.

const (
	// defaultRereadThreshold is the average cache-read tokens per subagent call
	// above which a session is flagged.
	defaultRereadThreshold = 150000
	subagentSuggestion     = "Consider running subagents on a cheaper model (for example, set the subagent model to Haiku or Sonnet) to cut re-read cost."
)

type subagentModelRow struct {
	Model     string `json:"model"`
	Subagents int    `json:"subagents"`
	Calls     int    `json:"calls"`
}

type subagentSession struct {
	SessionID            string             `json:"session_id"`
	Tool                 string             `json:"tool,omitempty"`
	Subagents            int                `json:"subagents"`
	Calls                int                `json:"calls"`
	Models               []subagentModelRow `json:"models"`
	CacheReadTokens      int64              `json:"cache_read_tokens"`
	AvgCacheReadPerCall  float64            `json:"avg_cache_read_per_call"`
	SubagentCost         float64            `json:"subagent_cost"`
	MainCost             float64            `json:"main_cost"`
	MainCalls            int                `json:"main_calls"`
	SubagentShare        float64            `json:"subagent_share"`
	CostliestModel       string             `json:"costliest_model,omitempty"`
	SubagentsOnCostliest bool               `json:"subagents_on_costliest_model"`
	Flagged              bool               `json:"flagged"`
	Reasons              []string           `json:"reasons,omitempty"`
}

type subagentReport struct {
	Days            int               `json:"days"`
	ThresholdTokens int64             `json:"reread_threshold_tokens"`
	Sessions        []subagentSession `json:"sessions"`
	Flagged         int               `json:"flagged"`
	SubagentCost    float64           `json:"subagent_cost"`
	TotalCost       float64           `json:"total_cost"`
	SubagentShare   float64           `json:"subagent_share"`
	Suggestion      string            `json:"suggestion,omitempty"`
	Currency        string            `json:"currency"`
}

// subagentEnvelope is the slice of an envelope this report reads.
type subagentEnvelope struct {
	Tool        string `json:"tool"`
	SessionID   string `json:"session_id"`
	CapturedAt  string `json:"captured_at"`
	Enrichments struct {
		Cost *struct {
			Requests []struct {
				RequestID   string      `json:"request_id"`
				Timestamp   string      `json:"ts"`
				Model       string      `json:"model"`
				ModelPriced bool        `json:"model_priced"`
				USD         cost.Cost   `json:"usd"`
				Tokens      cost.Tokens `json:"tokens"`
			} `json:"requests"`
		} `json:"cost"`
		Subagent *historySubagent `json:"subagent"`
	} `json:"enrichments"`
}

type subagentAgg struct {
	tool      string
	mainCost  float64
	mainCalls int
	subCost   float64
	subCalls  int
	subCache  int64
	agents    int
	models    map[string]*subagentModelRow
	mainModel map[string]bool
}

// modelRank orders models by price (output, then input rate); unpriced models
// rank 0 and never count as the costliest.
type modelRank func(model string) float64

func tableRank(t *cost.PriceTable) modelRank {
	return func(model string) float64 {
		if t == nil || model == "" {
			return 0
		}
		p, ok := t.ResolvePrice(model)
		if !ok {
			return 0
		}
		return p.Output*1e3 + p.Input
	}
}

// computeSubagentReport aggregates an events.jsonl stream over the last `days`
// local calendar days (today included) into one row per session that used
// subagents, flagged when subagents ran on the costliest model in use or when
// the average cache-read tokens per subagent call exceed threshold.
func computeSubagentReport(r io.Reader, now time.Time, days int, loc *time.Location, threshold int64, rank modelRank) (subagentReport, error) {
	if days < 1 {
		return subagentReport{}, fmt.Errorf("days must be at least 1, got %d", days)
	}
	nowLocal := now.In(loc)
	start := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, -(days - 1))
	inWindow := func(ts, capturedAt string) bool {
		t, ok := requestTime(ts, capturedAt)
		if !ok {
			return false
		}
		t = t.In(loc)
		return !t.Before(start) && !t.After(nowLocal)
	}

	sessions := map[string]*subagentAgg{}
	get := func(id, tool string) *subagentAgg {
		if id == "" {
			id = "unknown"
		}
		a := sessions[id]
		if a == nil {
			a = &subagentAgg{models: map[string]*subagentModelRow{}, mainModel: map[string]bool{}}
			sessions[id] = a
		}
		if a.tool == "" {
			a.tool = tool
		}
		return a
	}
	seen := map[string]bool{}

	br := bufio.NewReader(r)
	for {
		line, readErr := br.ReadBytes('\n')
		if len(line) > 0 && (bytes.Contains(line, costEnrichmentKey) || bytes.Contains(line, subagentEnrichmentKey)) {
			var env subagentEnvelope
			if json.Unmarshal(line, &env) == nil {
				if c := env.Enrichments.Cost; c != nil {
					for _, req := range c.Requests {
						if req.RequestID == "" || seen[req.RequestID] || !inWindow(req.Timestamp, env.CapturedAt) {
							continue
						}
						seen[req.RequestID] = true
						a := get(env.SessionID, env.Tool)
						a.mainCalls++
						if req.ModelPriced {
							a.mainCost += req.USD.Total
							a.mainModel[req.Model] = true
						}
					}
				}
				if sa := env.Enrichments.Subagent; sa != nil && sa.Phase == "stop" && sa.AgentID != "" && sa.Tokens != nil {
					key := "subagent:" + sa.AgentID
					if !seen[key] && inWindow("", env.CapturedAt) {
						seen[key] = true
						a := get(env.SessionID, env.Tool)
						a.agents++
						a.subCalls += sa.Requests
						a.subCache += sa.Tokens.CacheRead
						if sa.USD != nil {
							a.subCost += sa.USD.Total
						}
						m := a.models[sa.Model]
						if m == nil {
							m = &subagentModelRow{Model: sa.Model}
							a.models[sa.Model] = m
						}
						m.Subagents++
						m.Calls += sa.Requests
					}
				}
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return subagentReport{}, readErr
		}
	}

	rep := subagentReport{Days: days, ThresholdTokens: threshold, Sessions: []subagentSession{}, Currency: cost.Currency}
	for id, a := range sessions {
		total := a.mainCost + a.subCost
		rep.TotalCost += total
		if a.agents == 0 {
			continue
		}
		s := subagentSession{
			SessionID: id, Tool: a.tool, Subagents: a.agents, Calls: a.subCalls,
			CacheReadTokens: a.subCache, SubagentCost: round4(a.subCost), MainCost: round4(a.mainCost),
			MainCalls: a.mainCalls, Models: []subagentModelRow{},
		}
		rep.SubagentCost += a.subCost
		if a.subCalls > 0 {
			s.AvgCacheReadPerCall = float64(a.subCache) / float64(a.subCalls)
		}
		if total > 0 {
			s.SubagentShare = round4(a.subCost / total)
		}
		inUse := map[string]bool{}
		for m := range a.mainModel {
			inUse[m] = true
		}
		for _, m := range a.models {
			s.Models = append(s.Models, *m)
			inUse[m.Model] = true
		}
		sort.Slice(s.Models, func(i, j int) bool {
			if s.Models[i].Calls != s.Models[j].Calls {
				return s.Models[i].Calls > s.Models[j].Calls
			}
			return s.Models[i].Model < s.Models[j].Model
		})
		top := 0.0
		for m := range inUse {
			if r := rank(m); r > top {
				top, s.CostliestModel = r, m
			}
		}
		for _, m := range s.Models {
			if top > 0 && rank(m.Model) == top {
				s.SubagentsOnCostliest = true
			}
		}
		if s.SubagentsOnCostliest {
			s.Reasons = append(s.Reasons, "subagents ran on the most expensive model in use ("+s.CostliestModel+")")
		}
		if threshold > 0 && s.AvgCacheReadPerCall > float64(threshold) {
			s.Reasons = append(s.Reasons, fmt.Sprintf("average %s cache-read tokens per subagent call exceeds %s", fmtTokens(int64(s.AvgCacheReadPerCall)), fmtTokens(threshold)))
		}
		s.Flagged = len(s.Reasons) > 0
		if s.Flagged {
			rep.Flagged++
		}
		s.AvgCacheReadPerCall = float64(int64(s.AvgCacheReadPerCall))
		rep.Sessions = append(rep.Sessions, s)
	}
	sort.Slice(rep.Sessions, func(i, j int) bool {
		if rep.Sessions[i].SubagentCost != rep.Sessions[j].SubagentCost {
			return rep.Sessions[i].SubagentCost > rep.Sessions[j].SubagentCost
		}
		return rep.Sessions[i].SessionID < rep.Sessions[j].SessionID
	})
	if rep.TotalCost > 0 {
		rep.SubagentShare = round4(rep.SubagentCost / rep.TotalCost)
	}
	rep.SubagentCost = round4(rep.SubagentCost)
	rep.TotalCost = round4(rep.TotalCost)
	if rep.Flagged > 0 {
		rep.Suggestion = subagentSuggestion
	}
	return rep, nil
}

func fmtTokens(n int64) string {
	if n >= 1000 {
		return fmt.Sprintf("%dk", n/1000)
	}
	return fmt.Sprintf("%d", n)
}

var (
	subagentsDays      int
	subagentsThreshold int64
)

var costSubagentsCmd = &cobra.Command{
	Use:   "subagents",
	Short: "Subagent fan-out per session: models, calls, re-read context and spend share",
	Long: `Report how subagents contributed to each session in the local event log: the
subagent count and model calls, the model each subagent ran on, the average
cache-read tokens re-read per call, and subagents' share of spend vs the main
thread.

A session is flagged when its subagents ran on the most expensive model in use,
or when the average cache-read tokens per subagent call exceed
--reread-threshold (default 150000). Flagged sessions get a one-line suggestion
to run subagents on a cheaper model.

--days sets the window in local calendar days (default 1: today). Reads only
the local event log: no network.`,
	Example: `  promptconduit cost subagents
  promptconduit cost subagents --days 7 --reread-threshold 100000 --json`,
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE:         runCostSubagents,
}

func init() {
	costSubagentsCmd.Flags().IntVar(&subagentsDays, "days", 1, "number of local days to include (1-365)")
	costSubagentsCmd.Flags().Int64Var(&subagentsThreshold, "reread-threshold", defaultRereadThreshold, "flag sessions whose average cache-read tokens per subagent call exceed this")
	costSubagentsCmd.Flags().BoolVar(&costJSON, "json", false, "emit JSON instead of a table")
	costCmd.AddCommand(costSubagentsCmd)
}

func runCostSubagents(cmd *cobra.Command, args []string) error {
	if subagentsDays < 1 || subagentsDays > maxCostDays {
		return fmt.Errorf("--days must be between 1 and %d, got %d", maxCostDays, subagentsDays)
	}
	if subagentsThreshold < 0 {
		return fmt.Errorf("--reread-threshold can't be negative")
	}
	var r io.Reader = bytes.NewReader(nil)
	f, err := eventlog.Open(eventlog.EventsJSONLPath(), costWindowStart(subagentsDays))
	if err == nil {
		defer func() { _ = f.Close() }()
		r = f
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("read event log: %w", err)
	}
	table, _ := cost.LoadPriceTable()
	rep, err := computeSubagentReport(r, time.Now(), subagentsDays, time.Local, subagentsThreshold, tableRank(table))
	if err != nil {
		return fmt.Errorf("read event log: %w", err)
	}
	out := cmd.OutOrStdout()
	if costJSON {
		return printMemoryJSON(out, rep)
	}
	renderSubagentsHuman(out, rep)
	return nil
}

func renderSubagentsHuman(out io.Writer, rep subagentReport) {
	if len(rep.Sessions) == 0 {
		_, _ = fmt.Fprintf(out, "No subagent runs in the last %d day(s).\n", rep.Days)
		return
	}
	_, _ = fmt.Fprintf(out, "%-12s %9s %6s %12s %10s %8s  %s\n", "SESSION", "SUBAGENTS", "CALLS", "AVG REREAD", "SUB COST", "SHARE", "MODELS")
	for _, s := range rep.Sessions {
		id := s.SessionID
		if len(id) > 12 {
			id = id[:12]
		}
		models := ""
		for i, m := range s.Models {
			if i > 0 {
				models += ", "
			}
			models += fmt.Sprintf("%s x%d", m.Model, m.Subagents)
		}
		mark := ""
		if s.Flagged {
			mark = "  FLAG"
		}
		_, _ = fmt.Fprintf(out, "%-12s %9d %6d %12s %10.4f %7.0f%%  %s%s\n", id, s.Subagents, s.Calls,
			fmtTokens(int64(s.AvgCacheReadPerCall)), s.SubagentCost, s.SubagentShare*100, models, mark)
		for _, reason := range s.Reasons {
			_, _ = fmt.Fprintf(out, "  ! %s\n", reason)
		}
	}
	_, _ = fmt.Fprintf(out, "\nSubagents: $%.4f of $%.4f (%.0f%%) over %d day(s).\n", rep.SubagentCost, rep.TotalCost, rep.SubagentShare*100, rep.Days)
	if rep.Suggestion != "" {
		_, _ = fmt.Fprintln(out, rep.Suggestion)
	}
}
