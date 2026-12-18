// Package retention finds local Claude Code transcripts that Claude Code is
// about to delete (its cleanupPeriodDays setting) and that have not been
// synced yet. It is read-only and makes no network calls.
package retention

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

const (
	// DefaultCleanupPeriodDays is Claude Code's default retention when
	// cleanupPeriodDays is not set in ~/.claude/settings.json.
	DefaultCleanupPeriodDays = 30
	// WarnWindowDays is how close to deletion a transcript must be to count
	// as at risk.
	WarnWindowDays = 7
	// SyncCommand is what to run to upload the at-risk transcripts.
	SyncCommand = "promptconduit sync claude-code"
)

// CleanupPeriodDays reads cleanupPeriodDays from <home>/.claude/settings.json.
// A missing file, unreadable or invalid JSON, a missing key or a value below 1
// all give the 30-day default.
func CleanupPeriodDays(home string) int {
	data, err := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if err != nil {
		return DefaultCleanupPeriodDays
	}
	var s struct {
		CleanupPeriodDays *float64 `json:"cleanupPeriodDays"`
	}
	if err := json.Unmarshal(data, &s); err != nil || s.CleanupPeriodDays == nil || *s.CleanupPeriodDays < 1 {
		return DefaultCleanupPeriodDays
	}
	return int(*s.CleanupPeriodDays)
}

// Report is the retention summary. Its JSON form is what `sync --dry-run
// --json` prints.
type Report struct {
	CleanupPeriodDays int    `json:"cleanup_period_days"`
	WarnWindowDays    int    `json:"warn_window_days"`
	AtRiskCount       int    `json:"at_risk_count"`
	OldestDate        string `json:"oldest_date,omitempty"` // YYYY-MM-DD of the oldest at-risk transcript's last write
	SyncCommand       string `json:"sync_command,omitempty"`
}

// Scan reports the transcripts in paths that are not synced and whose last
// write is old enough that Claude Code deletes them within WarnWindowDays (or
// is already overdue). synced is asked only about those candidates.
func Scan(paths []string, periodDays int, now time.Time, synced func(path string) bool) Report {
	if periodDays < 1 {
		periodDays = DefaultCleanupPeriodDays
	}
	r := Report{CleanupPeriodDays: periodDays, WarnWindowDays: WarnWindowDays}
	threshold := now.AddDate(0, 0, -(periodDays - WarnWindowDays))
	var oldest time.Time
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil || info.ModTime().After(threshold) {
			continue
		}
		if synced != nil && synced(p) {
			continue
		}
		r.AtRiskCount++
		if oldest.IsZero() || info.ModTime().Before(oldest) {
			oldest = info.ModTime()
		}
	}
	if r.AtRiskCount > 0 {
		r.OldestDate = oldest.Local().Format("2006-01-02")
		r.SyncCommand = SyncCommand
	}
	return r
}

// Warning is the human-readable line, or "" when nothing is at risk.
func (r Report) Warning() string {
	if r.AtRiskCount == 0 {
		return ""
	}
	noun := "transcripts are"
	if r.AtRiskCount == 1 {
		noun = "transcript is"
	}
	return fmt.Sprintf("⚠️  %d unsynced Claude Code %s within %d days of deletion (cleanupPeriodDays=%d; oldest last written %s).\n   Sync them now: %s",
		r.AtRiskCount, noun, r.WarnWindowDays, r.CleanupPeriodDays, r.OldestDate, r.SyncCommand)
}
