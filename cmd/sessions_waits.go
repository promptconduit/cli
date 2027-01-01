package cmd

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/promptconduit/cli/internal/eventlog"
	"github.com/spf13/cobra"
)

// `sessions waits` reads the local event log and measures how long finished
// turns waited for the next prompt. Local only: no network. Only event names,
// ids, times and repository names reach the report.

const (
	defaultIdleCutoff = 30 * time.Minute
	waitsNoRepo       = "(no repo)"
)

// Event names across capture tools, lower-cased with underscores removed.
// Subagent stops are deliberately absent: only the main agent's turn end
// leaves the user to answer.
var (
	waitTurnEnds = map[string]bool{
		"stop": true, "stopfailure": true, "stopcancelled": true,
		"afteragent": true, "agentstop": true,
	}
	waitPrompts = map[string]bool{
		"userpromptsubmit": true, "userpromptsubmitted": true,
		"beforesubmitprompt": true, "beforeagent": true,
	}
)

type waitsEvent struct {
	HookEvent  string `json:"hook_event"`
	SessionID  string `json:"session_id"`
	CapturedAt string `json:"captured_at"`
	RawEvent   struct {
		SessionID string `json:"session_id"`
		AgentID   string `json:"agent_id"`
		Prompt    string `json:"prompt"`
	} `json:"raw_event"`
	Enrichments struct {
		VCS struct {
			Repo string `json:"repo"`
		} `json:"vcs"`
	} `json:"enrichments"`
}

type waitStats struct {
	Waits             int     `json:"waits"`
	TotalWaitSeconds  float64 `json:"total_wait_seconds"`
	MedianWaitSeconds float64 `json:"median_wait_seconds"`
	AwayCount         int     `json:"away_count"`
	AwaySeconds       float64 `json:"away_seconds"`
}

type waitRow struct {
	Repo string `json:"repo"`
	Day  string `json:"day"`
	waitStats
}

type waitsReport struct {
	Since             *string `json:"since"`
	IdleCutoffSeconds float64 `json:"idle_cutoff_seconds"`
	waitStats
	PeakConcurrentSessions int       `json:"peak_concurrent_sessions"`
	Rows                   []waitRow `json:"rows"`
}

type waitAgg struct {
	waits []time.Duration // at or under the idle cutoff
	away  []time.Duration // above it
}

func (a *waitAgg) stats() waitStats {
	s := waitStats{Waits: len(a.waits), AwayCount: len(a.away)}
	for _, d := range a.away {
		s.AwaySeconds += d.Seconds()
	}
	slices.Sort(a.waits)
	for _, d := range a.waits {
		s.TotalWaitSeconds += d.Seconds()
	}
	if n := len(a.waits); n > 0 {
		s.MedianWaitSeconds = (a.waits[(n-1)/2] + a.waits[n/2]).Seconds() / 2
	}
	return s
}

// computeWaits aggregates an events.jsonl stream. A zero since means no bound.
//
// A wait runs from a main-agent turn ending to the next prompt in the same
// session, and belongs to the repository and local day of the turn's end. A
// later turn end replaces an unanswered one.
func computeWaits(r io.Reader, since time.Time, cutoff time.Duration, loc *time.Location) (waitsReport, error) {
	type turnEnd struct {
		at   time.Time
		repo string
	}
	type rowKey struct{ day, repo string }
	pending := map[string]turnEnd{}      // session -> unanswered turn end
	activity := map[string][]time.Time{} // session -> event times
	rows := map[rowKey]*waitAgg{}
	total := &waitAgg{}

	br := bufio.NewReader(r)
	for {
		line, readErr := br.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var env waitsEvent
			// A type mismatch in one field still leaves the others decoded.
			_ = json.Unmarshal(line, &env)
			session := env.SessionID
			if session == "" {
				session = env.RawEvent.SessionID
			}
			at, err := time.Parse(time.RFC3339, env.CapturedAt)
			if session != "" && err == nil && (since.IsZero() || !at.Before(since)) {
				activity[session] = append(activity[session], at)
				event := strings.ToLower(strings.ReplaceAll(env.HookEvent, "_", ""))
				switch {
				case waitTurnEnds[event] && env.RawEvent.AgentID == "":
					pending[session] = turnEnd{at: at, repo: env.Enrichments.VCS.Repo}
				case waitPrompts[event]:
					end, ok := pending[session]
					delete(pending, session)
					// A background task reporting back restarts the agent
					// by itself: nobody was being waited for.
					if !ok || at.Before(end.at) || strings.HasPrefix(strings.TrimSpace(env.RawEvent.Prompt), "<task-notification>") {
						break
					}
					repo := end.repo
					if repo == "" {
						repo = env.Enrichments.VCS.Repo
					}
					if repo == "" {
						repo = waitsNoRepo
					}
					key := rowKey{day: end.at.In(loc).Format("2006-01-02"), repo: repo}
					row := rows[key]
					if row == nil {
						row = &waitAgg{}
						rows[key] = row
					}
					gap := at.Sub(end.at)
					for _, a := range []*waitAgg{row, total} {
						if gap > cutoff {
							a.away = append(a.away, gap)
						} else {
							a.waits = append(a.waits, gap)
						}
					}
				}
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return waitsReport{}, readErr
		}
	}

	rep := waitsReport{
		IdleCutoffSeconds:      cutoff.Seconds(),
		waitStats:              total.stats(),
		PeakConcurrentSessions: peakConcurrent(activity, cutoff),
		Rows:                   []waitRow{},
	}
	for k, a := range rows {
		rep.Rows = append(rep.Rows, waitRow{Repo: k.repo, Day: k.day, waitStats: a.stats()})
	}
	sort.Slice(rep.Rows, func(i, j int) bool {
		if rep.Rows[i].Day != rep.Rows[j].Day {
			return rep.Rows[i].Day > rep.Rows[j].Day
		}
		return rep.Rows[i].Repo < rep.Rows[j].Repo
	})
	return rep, nil
}

// peakConcurrent is the most sessions active at once. A session is active from
// one event to the next while they are no more than cutoff apart, so a session
// left open overnight does not count for the hours it sat idle.
func peakConcurrent(activity map[string][]time.Time, cutoff time.Duration) int {
	type edge struct {
		at    time.Time
		delta int
	}
	var edges []edge
	for _, times := range activity {
		slices.SortFunc(times, time.Time.Compare)
		start := 0
		for i := range times {
			if i+1 < len(times) && times[i+1].Sub(times[i]) <= cutoff {
				continue
			}
			// A lone event still counts; one session ending as another
			// starts is not an overlap.
			end := times[i]
			if !end.After(times[start]) {
				end = end.Add(time.Nanosecond)
			}
			edges = append(edges, edge{times[start], 1}, edge{end, -1})
			start = i + 1
		}
	}
	sort.Slice(edges, func(i, j int) bool {
		if !edges[i].at.Equal(edges[j].at) {
			return edges[i].at.Before(edges[j].at)
		}
		return edges[i].delta < edges[j].delta
	})
	active, peak := 0, 0
	for _, e := range edges {
		active += e.delta
		peak = max(peak, active)
	}
	return peak
}

var (
	sessionsWaitsSince  string
	sessionsWaitsCutoff time.Duration
	sessionsWaitsJSON   bool
)

var sessionsWaitsCmd = &cobra.Command{
	Use:   "waits",
	Short: "How long finished turns waited for your next prompt",
	Long: `Measure, from the local event log, how long your agents waited for you: the
time from a main-agent turn ending to the next prompt in the same session.
Reports the count, total and median wait per repository and day, and the peak
number of sessions active at the same time. Subagent stops, a final turn with no
following prompt, and turns the agent resumed by itself after a background task
are not waits. Gaps longer than --idle-cutoff (default 30m) count as away time
and are reported separately.

Only events captured by installed hooks are covered, as far back as the log's
retention window (30 days by default, see 'promptconduit prune'). Pi sessions
are not in the event log. Reads only the local event log: no network, and no
account needed.`,
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE:         runSessionsWaits,
}

func init() {
	sessionsWaitsCmd.Flags().StringVar(&sessionsWaitsSince, "since", "", "only events since then: 14d, 36h or a date (2026-12-01)")
	sessionsWaitsCmd.Flags().DurationVar(&sessionsWaitsCutoff, "idle-cutoff", defaultIdleCutoff, "gaps longer than this are away time")
	sessionsWaitsCmd.Flags().BoolVar(&sessionsWaitsJSON, "json", false, "emit JSON instead of a table")
	sessionsCmd.AddCommand(sessionsWaitsCmd)
}

func runSessionsWaits(cmd *cobra.Command, args []string) error {
	if sessionsWaitsCutoff <= 0 {
		return fmt.Errorf("--idle-cutoff must be above 0, got %s", sessionsWaitsCutoff)
	}
	var since time.Time
	if sessionsWaitsSince != "" {
		var err error
		if since, err = parseSince(sessionsWaitsSince, time.Now()); err != nil {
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
	rep, err := computeWaits(r, since, sessionsWaitsCutoff, time.Local)
	if err != nil {
		return fmt.Errorf("read event log: %w", err)
	}
	if !since.IsZero() {
		s := since.Format(time.RFC3339)
		rep.Since = &s
	}
	out := cmd.OutOrStdout()
	if sessionsWaitsJSON {
		return printMemoryJSON(out, rep)
	}
	renderWaits(out, rep)
	return nil
}

func renderWaits(out io.Writer, rep waitsReport) {
	if len(rep.Rows) == 0 {
		_, _ = fmt.Fprintln(out, "No waits in the local event log yet. Send a follow-up prompt in a session with hooks installed, then run this again.")
		return
	}
	dur := func(seconds float64) string {
		return time.Duration(seconds * float64(time.Second)).Round(time.Second).String()
	}
	tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	row := func(day, repo string, s waitStats) {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%s\t%d\t%s\n",
			day, repo, s.Waits, dur(s.TotalWaitSeconds), dur(s.MedianWaitSeconds), s.AwayCount, dur(s.AwaySeconds))
	}
	_, _ = fmt.Fprintln(tw, "DAY\tREPO\tWAITS\tTOTAL\tMEDIAN\tAWAY\tAWAY TOTAL")
	for _, r := range rep.Rows {
		row(r.Day, r.Repo, r.waitStats)
	}
	row("all", "", rep.waitStats)
	_ = tw.Flush()
	_, _ = fmt.Fprintf(out, "\nPeak concurrent sessions: %d\n", rep.PeakConcurrentSessions)
}
