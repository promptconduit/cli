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

// `cost models` reads the local event log and shows, per day and model, the
// requests, tokens and USD plus each model's share of that day's requests.
// Local only: no network, no telemetry.

// modelSurpriseShare is the request share at which a model that is not the
// day's top model is marked as a surprise.
const modelSurpriseShare = 0.05

type costModelRow struct {
	Day          string  `json:"day"`
	Model        string  `json:"model"`
	Requests     int     `json:"requests"`
	Tokens       int64   `json:"tokens"`
	USD          float64 `json:"usd"`
	RequestShare float64 `json:"request_share"`
	NewModel     bool    `json:"new_model"`
	// Surprise marks a model with at least modelSurpriseShare of the day's
	// requests that was not the day's top model.
	Surprise bool `json:"surprise"`
}

type modelsEnvelope struct {
	Tool        string `json:"tool"`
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
	} `json:"enrichments"`
}

type modelAgg struct {
	requests int
	tokens   int64
	usd      float64
}

// computeModelMix aggregates an events.jsonl stream into per-day, per-model
// rows for the last `days` local calendar days (today included), newest day
// first. The `days` days before that window are read only to decide new_model:
// a model is new when it appears in the window but not in that prior window
// (and the prior window has data at all, so a first run flags nothing). tool
// restricts to one capture tool when non-empty. Requests without a request_id
// are skipped and repeats count once.
func computeModelMix(r io.Reader, now time.Time, days int, loc *time.Location, tool string) ([]costModelRow, error) {
	if days < 1 {
		return nil, fmt.Errorf("days must be at least 1, got %d", days)
	}
	nowLocal := now.In(loc)
	start := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, -(days - 1))
	priorStart := start.AddDate(0, 0, -days)

	perDay := map[string]map[string]*modelAgg{}
	priorModels := map[string]bool{}
	seen := map[string]bool{}

	br := bufio.NewReader(r)
	for {
		line, readErr := br.ReadBytes('\n')
		if len(line) > 0 && bytes.Contains(line, costEnrichmentKey) {
			var env modelsEnvelope
			if json.Unmarshal(line, &env) == nil && env.Enrichments.Cost != nil && (tool == "" || env.Tool == tool) {
				for _, req := range env.Enrichments.Cost.Requests {
					if req.RequestID == "" || seen[req.RequestID] {
						continue
					}
					t, ok := requestTime(req.Timestamp, env.CapturedAt)
					if !ok {
						continue
					}
					t = t.In(loc)
					if t.Before(priorStart) || t.After(nowLocal) {
						continue
					}
					seen[req.RequestID] = true
					model := req.Model
					if model == "" {
						model = "unknown"
					}
					if t.Before(start) {
						priorModels[model] = true
						continue
					}
					day := t.Format("2006-01-02")
					m := perDay[day]
					if m == nil {
						m = map[string]*modelAgg{}
						perDay[day] = m
					}
					a := m[model]
					if a == nil {
						a = &modelAgg{}
						m[model] = a
					}
					a.requests++
					a.tokens += req.Tokens.Input + req.Tokens.Output + req.Tokens.CacheRead + req.Tokens.CacheWrite
					if req.ModelPriced {
						a.usd += req.USD.Total
					}
				}
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return nil, readErr
		}
	}

	rows := []costModelRow{}
	for day, models := range perDay {
		total := 0
		topModel, topReqs := "", 0
		for name, a := range models {
			total += a.requests
			if a.requests > topReqs || (a.requests == topReqs && name < topModel) {
				topModel, topReqs = name, a.requests
			}
		}
		for name, a := range models {
			share := float64(a.requests) / float64(total)
			rows = append(rows, costModelRow{
				Day: day, Model: name, Requests: a.requests, Tokens: a.tokens,
				USD: round4(a.usd), RequestShare: round4(share),
				NewModel: len(priorModels) > 0 && !priorModels[name],
				Surprise: name != topModel && share >= modelSurpriseShare,
			})
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Day != rows[j].Day {
			return rows[i].Day > rows[j].Day
		}
		if rows[i].Requests != rows[j].Requests {
			return rows[i].Requests > rows[j].Requests
		}
		return rows[i].Model < rows[j].Model
	})
	return rows, nil
}

var (
	modelsDays int
	modelsTool string
)

var costModelsCmd = &cobra.Command{
	Use:   "models",
	Short: "Model mix per day: requests, tokens, USD and share, with surprises flagged",
	Long: `Show, for each of the last N days, which models handled your requests: requests,
tokens and USD per model, plus each model's share of that day's requests.

A model is marked SURPRISE when it took at least 5% of a day's requests but was
not that day's top model, and NEW when it did not appear in the N days before
the window (nothing is marked NEW when those days have no data).

--days sets the window in local calendar days (default 7). --tool limits the
report to one capture tool. Reads only the local event log: no network.`,
	Example: `  promptconduit cost models
  promptconduit cost models --days 14 --tool claude-code --json`,
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE:         runCostModels,
}

func init() {
	costModelsCmd.Flags().IntVar(&modelsDays, "days", 7, "number of local days to include (1-365)")
	costModelsCmd.Flags().StringVar(&modelsTool, "tool", "", "only this capture tool (e.g. claude-code, cursor)")
	costModelsCmd.Flags().BoolVar(&costJSON, "json", false, "emit JSON instead of a table")
	costCmd.AddCommand(costModelsCmd)
}

func runCostModels(cmd *cobra.Command, args []string) error {
	if modelsDays < 1 || modelsDays > maxCostDays {
		return fmt.Errorf("--days must be between 1 and %d, got %d", maxCostDays, modelsDays)
	}
	var r io.Reader = bytes.NewReader(nil)
	f, err := os.Open(eventlog.EventsJSONLPath())
	if err == nil {
		defer func() { _ = f.Close() }()
		r = f
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("read event log: %w", err)
	}
	rows, err := computeModelMix(r, time.Now(), modelsDays, time.Local, modelsTool)
	if err != nil {
		return fmt.Errorf("read event log: %w", err)
	}
	out := cmd.OutOrStdout()
	if costJSON {
		return printMemoryJSON(out, rows)
	}
	renderModelsHuman(out, rows, modelsDays)
	return nil
}

func renderModelsHuman(out io.Writer, rows []costModelRow, days int) {
	if len(rows) == 0 {
		_, _ = fmt.Fprintf(out, "No priced AI requests in the last %d day(s).\n", days)
		return
	}
	_, _ = fmt.Fprintf(out, "%-12s %-32s %9s %12s %11s %7s\n", "DAY", "MODEL", "REQUESTS", "TOKENS", "COST (USD)", "SHARE")
	for _, r := range rows {
		mark := ""
		if r.NewModel {
			mark += "  NEW"
		}
		if r.Surprise {
			mark += "  SURPRISE"
		}
		_, _ = fmt.Fprintf(out, "%-12s %-32s %9d %12d %11.4f %6.1f%%%s\n", r.Day, r.Model, r.Requests, r.Tokens, r.USD, r.RequestShare*100, mark)
	}
	_, _ = fmt.Fprintf(out, "SURPRISE: at least %.0f%% of the day's requests but not the day's top model. NEW: not seen in the previous %d day(s).\n", modelSurpriseShare*100, days)
}
