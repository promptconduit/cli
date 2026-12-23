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
	"github.com/spf13/cobra"
)

// costSessionRow is one session's spend in the window. Unpriced is true when
// any of its requests used a model missing from the rate table (tokens are
// counted, cost is not).
type costSessionRow struct {
	SessionID string  `json:"session_id"`
	Tool      string  `json:"tool"`
	Repo      string  `json:"repo"`
	Branch    string  `json:"branch"`
	Date      string  `json:"date"`
	USD       float64 `json:"usd"`
	Tokens    int64   `json:"tokens"`
	Unpriced  bool    `json:"unpriced"`
	// Requests counts the session's requests; MissingUsageRequests those with
	// no token usage (never estimated).
	Requests             int `json:"requests"`
	MissingUsageRequests int `json:"missing_usage_requests"`

	last   time.Time
	priced int // priced requests; 0 with Unpriced means an unpriced-only session
}

// sessionsEnvelope is the slice of a v2 envelope that cost sessions reads.
type sessionsEnvelope struct {
	Tool        string `json:"tool"`
	SessionID   string `json:"session_id"`
	CapturedAt  string `json:"captured_at"`
	Enrichments struct {
		VCS *struct {
			Repo   string `json:"repo"`
			Branch string `json:"branch"`
		} `json:"vcs"`
		Cost     *historyEnvelopeCost `json:"cost"`
		Subagent *historySubagent     `json:"subagent"`
	} `json:"enrichments"`
}

type historyEnvelopeCost = struct {
	Requests []struct {
		RequestID   string `json:"request_id"`
		Timestamp   string `json:"ts"`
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
}

// aggregateCostSessions sums the `cost` and `subagent` enrichments of an
// events.jsonl stream per session for the last `days` calendar days in loc,
// like aggregateCostHistory (requests counted once, malformed lines skipped).
// tool, when non-empty, keeps only that capture tool. Rows are sorted priced
// sessions first by USD descending, then unpriced-only sessions by tokens.
func aggregateCostSessions(r io.Reader, now time.Time, days int, loc *time.Location, tool string) ([]costSessionRow, error) {
	if days < 1 {
		return nil, fmt.Errorf("days must be at least 1, got %d", days)
	}
	nowLocal := now.In(loc)
	start := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, -(days - 1))

	bySession := map[string]*costSessionRow{}
	seen := map[string]bool{}
	br := bufio.NewReader(r)
	for {
		line, readErr := br.ReadBytes('\n')
		if len(line) > 0 && (bytes.Contains(line, costEnrichmentKey) || bytes.Contains(line, subagentEnrichmentKey)) {
			sessionLine(line, start, nowLocal, loc, tool, seen, bySession)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return nil, readErr
		}
	}

	out := make([]costSessionRow, 0, len(bySession))
	for _, s := range bySession {
		s.Date = s.last.In(loc).Format("2006-01-02")
		out = append(out, *s)
	}
	unpricedOnly := func(s costSessionRow) bool { return s.Unpriced && s.priced == 0 }
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if unpricedOnly(a) != unpricedOnly(b) {
			return !unpricedOnly(a)
		}
		if unpricedOnly(a) {
			if a.Tokens != b.Tokens {
				return a.Tokens > b.Tokens
			}
		} else if a.USD != b.USD {
			return a.USD > b.USD
		}
		return a.SessionID < b.SessionID
	})
	return out, nil
}

func sessionLine(line []byte, start, nowLocal time.Time, loc *time.Location, tool string, seen map[string]bool, bySession map[string]*costSessionRow) {
	var env sessionsEnvelope
	if err := json.Unmarshal(line, &env); err != nil || env.SessionID == "" {
		return
	}
	if tool != "" && env.Tool != tool {
		return
	}
	inWindow := func(ts string) (time.Time, bool) {
		t, ok := requestTime(ts, env.CapturedAt)
		if !ok {
			return t, false
		}
		t = t.In(loc)
		return t, !t.Before(start) && !t.After(nowLocal)
	}
	row := func(t time.Time) *costSessionRow {
		s := bySession[env.SessionID]
		if s == nil {
			s = &costSessionRow{SessionID: env.SessionID, Tool: env.Tool}
			bySession[env.SessionID] = s
		}
		if t.After(s.last) {
			s.last = t
		}
		if v := env.Enrichments.VCS; v != nil {
			if v.Repo != "" {
				s.Repo = v.Repo
			}
			if v.Branch != "" {
				s.Branch = v.Branch
			}
		}
		return s
	}

	if c := env.Enrichments.Cost; c != nil {
		for _, req := range c.Requests {
			if req.RequestID == "" || seen[req.RequestID] {
				continue
			}
			t, ok := inWindow(req.Timestamp)
			if !ok {
				continue
			}
			seen[req.RequestID] = true
			s := row(t)
			s.Requests++
			if req.Tokens.Input+req.Tokens.Output+req.Tokens.CacheRead+req.Tokens.CacheWrite == 0 {
				s.MissingUsageRequests++
			}
			s.Tokens += req.Tokens.Input + req.Tokens.Output + req.Tokens.CacheRead + req.Tokens.CacheWrite
			if req.ModelPriced {
				s.USD += req.USD.Total
				s.priced++
			} else {
				s.Unpriced = true
			}
		}
	}

	sa := env.Enrichments.Subagent
	if sa == nil || sa.Phase != "stop" || sa.AgentID == "" || sa.Tokens == nil || seen["subagent:"+sa.AgentID] {
		return
	}
	t, ok := inWindow("")
	if !ok {
		return
	}
	seen["subagent:"+sa.AgentID] = true
	s := row(t)
	s.Requests += sa.Requests
	s.Tokens += tokenSum(*sa.Tokens)
	usd := 0.0
	if sa.USD != nil {
		usd = sa.USD.Total
	}
	s.USD += usd
	unpriced := sa.UnpricedRequests > 0
	if sa.ModelPriced != nil {
		unpriced = !*sa.ModelPriced
	} else if usd == 0 && tokenSum(*sa.Tokens) > 0 {
		unpriced = true
	}
	if unpriced {
		s.Unpriced = true
	} else {
		s.priced++
	}
}

var (
	costSessionsDays  int
	costSessionsLimit int
	costSessionsTool  string
)

var costSessionsCmd = &cobra.Command{
	Use:   "sessions",
	Short: "Most expensive sessions first, from the local event log",
	Long: `List your most expensive AI coding sessions in the last --days days, highest
cost first. Each row shows the session id (short), tool, repo and branch, last
activity date, cost in USD, tokens and whether any request used a model missing
from the rate table. Sessions whose requests are all unpriced sort after the
priced ones. Subagent spend is included.

Session ids work with 'promptconduit resume' (a short prefix is accepted). With
--json the id is the full session id. Reads the local event log only: no
network.`,
	Example: `  promptconduit cost sessions
  promptconduit cost sessions --days 30 --limit 5 --tool claude-code --json`,
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE:         runCostSessions,
}

func init() {
	costSessionsCmd.Flags().IntVar(&costSessionsDays, "days", 7, "number of days to include (1-365)")
	costSessionsCmd.Flags().IntVar(&costSessionsLimit, "limit", 10, "maximum sessions to list")
	costSessionsCmd.Flags().StringVar(&costSessionsTool, "tool", "", "only this capture tool (e.g. claude-code, cursor)")
	costSessionsCmd.Flags().BoolVar(&costJSON, "json", false, "emit JSON instead of a table")
	costCmd.AddCommand(costSessionsCmd)
}

const shortSessionIDLen = 8

func shortSessionID(id string) string {
	if len(id) > shortSessionIDLen {
		return id[:shortSessionIDLen]
	}
	return id
}

// sessionLabel is the id a table row shows. Pi's ids start with the time, so
// sessions started close together share a prefix: its rows show the end.
func sessionLabel(id, tool string) string {
	if tool == cost.ToolPi && len(id) > shortSessionIDLen {
		return id[len(id)-shortSessionIDLen:]
	}
	return shortSessionID(id)
}

func runCostSessions(cmd *cobra.Command, args []string) error {
	out := cmd.OutOrStdout()
	if costSessionsDays < 1 || costSessionsDays > maxCostDays {
		return fmt.Errorf("--days must be between 1 and %d, got %d", maxCostDays, costSessionsDays)
	}
	if costSessionsLimit < 1 {
		return fmt.Errorf("--limit must be at least 1, got %d", costSessionsLimit)
	}
	var rows []costSessionRow
	f, err := openCostLog(costWindowStart(costSessionsDays))
	switch {
	case os.IsNotExist(err):
	case err != nil:
		return fmt.Errorf("read event log: %w", err)
	default:
		defer func() { _ = f.Close() }()
		rows, err = aggregateCostSessions(f, time.Now(), costSessionsDays, time.Local, costSessionsTool)
		if err != nil {
			return fmt.Errorf("read event log: %w", err)
		}
	}
	if len(rows) > costSessionsLimit {
		rows = rows[:costSessionsLimit]
	}

	if costJSON {
		if rows == nil {
			rows = []costSessionRow{}
		}
		data, err := json.Marshal(rows)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintln(out, string(data))
		return nil
	}
	if len(rows) == 0 {
		_, _ = fmt.Fprintf(out, "No AI sessions with requests in the last %d day(s).\n", costSessionsDays)
		return nil
	}
	_, _ = fmt.Fprintf(out, "%-9s %-12s %-28s %-10s %12s %14s %s\n", "SESSION", "TOOL", "REPO / BRANCH", "DATE", "COST (USD)", "TOKENS", "")
	var reqs, missing int
	hasPi := false
	for _, s := range rows {
		reqs += s.Requests
		hasPi = hasPi || s.Tool == cost.ToolPi
		missing += s.MissingUsageRequests
		rb := s.Repo
		if s.Branch != "" {
			rb += "@" + s.Branch
		}
		flag := ""
		if s.Unpriced {
			flag = "unpriced"
		}
		_, _ = fmt.Fprintf(out, "%-9s %-12s %-28.28s %-10s %12.4f %14d %s\n", sessionLabel(s.SessionID, s.Tool), s.Tool, rb, s.Date, s.USD, s.Tokens, flag)
	}
	printMissingUsageNote(out, missing, reqs)
	if hasPi {
		_, _ = fmt.Fprintln(out, "Pi rows show the end of the session id: reopen one with `pi --session <full id>` (ids are in --json).")
	}
	_, _ = fmt.Fprintln(out, "Resume one with `promptconduit resume <session>`. \"unpriced\": a model missing from the rate table, so its cost is not counted.")
	return nil
}
