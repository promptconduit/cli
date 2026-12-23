package cmd

// `cost plan history`: how the limit implied by `cost plan --calibrate` moved
// over time. Records are kept in plan_history.jsonl in the config dir; there
// are no network calls.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"time"

	"github.com/promptconduit/cli/internal/client"
	"github.com/spf13/cobra"
)

const (
	planHistoryFile = "plan_history.jsonl"
	planHistoryNote = "Implied limits are estimates: they shift with your model mix and with how your vendor rounds the percent it shows."
	planHistoryHint = "No calibrations recorded yet. Read the percent your vendor's UI shows and run: promptconduit cost plan --calibrate <percent> (add --week for the weekly limit)."
)

// calibrationRecord is one line of plan_history.jsonl.
type calibrationRecord struct {
	Time     string  `json:"time"`
	Window   string  `json:"window"` // "block" or "week"
	Tool     string  `json:"tool"`
	Percent  float64 `json:"percent"`
	UsedUSD  float64 `json:"used_usd"`
	LimitUSD float64 `json:"limit_usd"`
	// BoostMultiplier is the boost divided out of LimitUSD, if one was active.
	BoostMultiplier float64 `json:"boost_multiplier,omitempty"`
}

// calibrationEntry is a record plus its change from the previous record for the
// same window and tool (nil for the first one).
type calibrationEntry struct {
	calibrationRecord
	ChangePercent *float64 `json:"change_percent,omitempty"`
}

var costPlanHistoryCmd = &cobra.Command{
	Use:   "history",
	Short: "Show how the implied plan limit changed across calibrations",
	Long: `List every 'cost plan --calibrate': the time, window (5-hour block or week),
tool, percent entered, API-equivalent USD used and the limit that implied, with
the percent change from the previous record for the same window and tool.
Calibrations removed by --calibrate-undo are not listed. ` + planHistoryNote + `
Local only.`,
	Example: `  promptconduit cost plan history
  promptconduit cost plan history --json`,
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		records, err := readPlanHistory(planHistoryPath())
		if err != nil {
			return fmt.Errorf("read calibration history: %w", err)
		}
		return printPlanHistory(cmd.OutOrStdout(), planHistoryEntries(records), costJSON)
	},
}

func init() {
	costPlanHistoryCmd.Flags().BoolVar(&costJSON, "json", false, "emit JSON")
	costPlanCmd.AddCommand(costPlanHistoryCmd)
}

func planHistoryPath() string { return filepath.Join(client.ConfigDir(), planHistoryFile) }

// planHistoryLines returns the file's non-empty lines (none if it doesn't exist).
func planHistoryLines(path string) ([][]byte, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var lines [][]byte
	for _, line := range bytes.Split(data, []byte("\n")) {
		if len(bytes.TrimSpace(line)) > 0 {
			lines = append(lines, line)
		}
	}
	return lines, nil
}

func writePlanHistory(path string, lines [][]byte) error {
	var buf bytes.Buffer
	for _, line := range lines {
		buf.Write(line)
		buf.WriteByte('\n')
	}
	return writeFileAtomic(path, buf.Bytes())
}

// readPlanHistory returns the records oldest first, skipping unreadable lines.
func readPlanHistory(path string) ([]calibrationRecord, error) {
	lines, err := planHistoryLines(path)
	if err != nil {
		return nil, err
	}
	var records []calibrationRecord
	for _, line := range lines {
		var r calibrationRecord
		if json.Unmarshal(line, &r) == nil && r.Time != "" {
			records = append(records, r)
		}
	}
	return records, nil
}

func appendPlanHistory(path string, r calibrationRecord) error {
	lines, err := planHistoryLines(path)
	if err != nil {
		return err
	}
	line, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return writePlanHistory(path, append(lines, line))
}

// removePlanHistory drops the record written at the given time.
func removePlanHistory(path, at string) error {
	lines, err := planHistoryLines(path)
	if err != nil {
		return err
	}
	kept := lines[:0]
	for _, line := range lines {
		var r calibrationRecord
		if json.Unmarshal(line, &r) == nil && r.Time == at {
			continue
		}
		kept = append(kept, line)
	}
	return writePlanHistory(path, kept)
}

func planHistoryEntries(records []calibrationRecord) []calibrationEntry {
	entries := make([]calibrationEntry, 0, len(records))
	prev := map[[2]string]float64{}
	for _, r := range records {
		e := calibrationEntry{calibrationRecord: r}
		key := [2]string{r.Window, r.Tool}
		if p := prev[key]; p > 0 {
			change := math.Round((r.LimitUSD-p)/p*1000) / 10
			e.ChangePercent = &change
		}
		prev[key] = r.LimitUSD
		entries = append(entries, e)
	}
	return entries
}

func printPlanHistory(out io.Writer, entries []calibrationEntry, asJSON bool) error {
	if asJSON {
		res := map[string]interface{}{"records": entries, "limits_are_estimates": true, "note": planHistoryNote}
		if len(entries) == 0 {
			res["message"] = planHistoryHint
		}
		return printMemoryJSON(out, res)
	}
	if len(entries) == 0 {
		_, _ = fmt.Fprintln(out, planHistoryHint)
		return nil
	}
	_, _ = fmt.Fprintf(out, "%-16s  %-6s  %-12s  %7s  %10s  %13s  %s\n",
		"TIME", "WINDOW", "TOOL", "SHOWN", "USED", "IMPLIED LIMIT", "CHANGE")
	for _, e := range entries {
		at := e.Time
		if t, err := time.Parse(time.RFC3339Nano, e.Time); err == nil {
			at = t.Local().Format("2006-01-02 15:04")
		}
		change := "-"
		if e.ChangePercent != nil {
			change = fmt.Sprintf("%+.1f%%", *e.ChangePercent)
		}
		_, _ = fmt.Fprintf(out, "%-16s  %-6s  %-12s  %6g%%  %10s  %13s  %s\n",
			at, e.Window, e.Tool, e.Percent, fmtUSD(e.UsedUSD), fmtUSD(e.LimitUSD), change)
	}
	_, _ = fmt.Fprintln(out, planHistoryNote)
	return nil
}
