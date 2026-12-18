package cmd

import (
	"os"
	"time"

	"github.com/promptconduit/cli/internal/retention"
	"github.com/promptconduit/cli/internal/sync"
)

// claudeRetentionReport scans the local Claude Code transcripts for unsynced
// ones near Claude Code's deletion (cleanupPeriodDays). Read-only, no network.
func claudeRetentionReport() retention.Report {
	home, err := os.UserHomeDir()
	if err != nil {
		return retention.Report{CleanupPeriodDays: retention.DefaultCleanupPeriodDays, WarnWindowDays: retention.WarnWindowDays}
	}
	var paths []string
	if parser, err := sync.NewClaudeCodeParser(); err == nil {
		paths, _ = parser.GetTranscriptPaths()
	}
	sm, err := sync.NewStateManager()
	isSynced := func(path string) bool {
		if err != nil {
			return false
		}
		hash, herr := sync.CalculateFileHash(path)
		return herr == nil && sm.IsSynced(path, hash)
	}
	return retention.Scan(paths, retention.CleanupPeriodDays(home), time.Now(), isSynced)
}
