package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/promptconduit/cli/internal/client"
	"github.com/promptconduit/cli/internal/logger"
	"github.com/promptconduit/cli/internal/memory"
	"github.com/spf13/cobra"
)

// apiMemoryRemote is the cloud copy of the memory store behind /v1/memory.
type apiMemoryRemote struct{ c *client.Client }

func decodeData(resp *client.APIResponse, v interface{}) error {
	if !resp.Success {
		return errors.New(apiErrorMessage(resp))
	}
	b, err := json.Marshal(resp.Data)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func (r apiMemoryRemote) Push(entries []memory.Entry) ([]memory.PushResult, error) {
	var out struct {
		Results []memory.PushResult `json:"results"`
	}
	err := decodeData(r.c.PushMemory(entries), &out)
	return out.Results, err
}

func (r apiMemoryRemote) Pull(since int64) (memory.PullPage, error) {
	var p memory.PullPage
	err := decodeData(r.c.PullMemory(since), &p)
	return p, err
}

// memorySyncClient returns the API client sync uses, or why sync can't run.
func memorySyncClient() (*client.Client, *client.Config, error) {
	cfg := client.LoadConfig()
	if cfg.LocalOnly {
		return nil, nil, errors.New("local-only mode is on, so memory stays on this machine (turn it off with: promptconduit config set --local-only=false)")
	}
	if !cfg.IsConfigured() {
		return nil, nil, errors.New("not signed in. Run: promptconduit login")
	}
	return client.NewClient(cfg, Version), cfg, nil
}

var memorySyncCmd = &cobra.Command{
	Use:   "sync [on|off|status]",
	Short: "Copy memory to and from your PromptConduit account (off until you turn it on)",
	Long: `Keep a copy of your memory in your PromptConduit account, so other machines
and cloud agent sessions see the same entries, and memory_search can fall back
to semantic search in the cloud when nothing matches locally.

Sync is off by default: nothing leaves this machine until you run
'promptconduit memory sync on'. Local files stay the source of truth.

  promptconduit memory sync on       turn it on and sync now
  promptconduit memory sync          push local changes, then pull the cloud's
  promptconduit memory sync status   show whether it is on and when it last ran
  promptconduit memory sync off      stop syncing (the cloud copy stays)

When it is on, 'promptconduit sync' (and the automatic sync after a session)
syncs memory too.

Team memory: if you are on a PromptConduit team, 'memory sync' (and the
automatic sync) also pulls your team's approved entries, whether or not your
own memory sync is on. That only downloads; nothing of yours is uploaded. The newest change to an entry wins. Entries marked private,
entries matching ~/.promptconduit/memory/.deny, and anything that looks like
a street address are never uploaded; the API refuses them as well.`,
	Args:         cobra.MaximumNArgs(1),
	ValidArgs:    []string{"on", "off", "status"},
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		st := memoryStore()
		w := cmd.OutOrStdout()
		action := ""
		if len(args) == 1 {
			action = args[0]
		}
		switch action {
		case "off":
			if err := st.SetSyncEnabled(false); err != nil {
				return err
			}
			return memorySyncStatus(w, st, "Memory sync is off. Nothing more leaves this machine; the cloud copy stays as it is.")
		case "status":
			return memorySyncStatus(w, st, "")
		case "on":
			if err := st.SetSyncEnabled(true); err != nil {
				return err
			}
			if _, _, err := memorySyncClient(); err != nil {
				return memorySyncStatus(w, st, "Memory sync is on, but it can't run yet: "+err.Error())
			}
		case "":
		default:
			return fmt.Errorf("unknown argument %q: use on, off or status", action)
		}
		c, cfg, err := memorySyncClient()
		if err != nil {
			if !st.SyncEnabled() {
				return errors.New("memory sync is off. Turn it on with: promptconduit memory sync on")
			}
			return err
		}
		personal := st.SyncEnabled()
		var rep memory.SyncReport
		if personal {
			if rep, err = st.Sync(apiMemoryRemote{c}, cfg.APIURL); err != nil {
				return err
			}
		}
		// Team entries are pulled for every team you are on, whether or not
		// your own memory syncs: nothing of yours is uploaded by this.
		teams, terr := syncTeamMemory(st, c, cfg)
		if terr != nil {
			logger.Debug("team memory pull failed: %v", terr)
		}
		if memFlags.json {
			out := map[string]interface{}{"personal_sync": personal, "teams": teams}
			if personal {
				out["pushed"], out["pulled"], out["refused"], out["cursor"], out["synced_at"] = rep.Pushed, rep.Pulled, rep.Refused, rep.Cursor, rep.SyncedAt
			}
			if terr != nil {
				out["team_error"] = terr.Error()
			}
			return printMemoryJSON(w, out)
		}
		if action == "on" {
			_, _ = fmt.Fprintln(w, "Memory sync is on.")
		}
		if personal {
			_, _ = fmt.Fprintf(w, "Pushed %d, pulled %d.\n", rep.Pushed, rep.Pulled)
			for _, s := range rep.Refused {
				_, _ = fmt.Fprintf(w, "Kept local: %s (%s)\n", s.ID, s.Reason)
			}
		} else {
			_, _ = fmt.Fprintln(w, "Your own memory stays on this machine (turn on copying with: promptconduit memory sync on).")
		}
		for _, t := range teams {
			if t.Removed > 0 {
				_, _ = fmt.Fprintf(w, "Removed %d entries of teams you are no longer on.\n", t.Removed)
				continue
			}
			_, _ = fmt.Fprintf(w, "Team %s: pulled %d.\n", t.Team, t.Pulled)
			for _, s := range t.Refused {
				_, _ = fmt.Fprintf(w, "  Skipped %s (%s)\n", s.ID, s.Reason)
			}
		}
		if terr != nil {
			_, _ = fmt.Fprintf(w, "Team memory wasn't pulled: %v\n", terr)
		}
		return nil
	},
}

func memorySyncStatus(w io.Writer, st *memory.Store, msg string) error {
	s, err := st.LoadSyncState()
	if err != nil {
		return err
	}
	cfg := client.LoadConfig()
	var last string
	var cursor int64
	if rs := s.Remotes[cfg.APIURL]; rs != nil {
		last, cursor = rs.LastSync, rs.Cursor
	}
	if memFlags.json {
		return printMemoryJSON(w, map[string]interface{}{
			"enabled": s.Enabled, "api_url": cfg.APIURL, "last_sync": last, "cursor": cursor, "signed_in": cfg.IsConfigured(),
		})
	}
	if msg != "" {
		_, _ = fmt.Fprintln(w, msg)
		return nil
	}
	state := "off"
	if s.Enabled {
		state = "on"
	}
	_, _ = fmt.Fprintf(w, "Memory sync is %s.\n", state)
	if last != "" {
		_, _ = fmt.Fprintf(w, "Last synced with %s at %s.\n", cfg.APIURL, last)
	} else if s.Enabled {
		_, _ = fmt.Fprintln(w, "It hasn't run yet. Run: promptconduit memory sync")
	} else {
		_, _ = fmt.Fprintln(w, "Turn it on with: promptconduit memory sync on")
	}
	return nil
}

// memoryAutoSyncEvery throttles the memory sync that rides along with
// transcript sync.
const memoryAutoSyncEvery = 5 * time.Minute

// autoMemorySync runs after `promptconduit sync` when memory sync is on. It
// never fails the transcript sync; problems go to the debug log.
func autoMemorySync(force bool) {
	st := memoryStore()
	c, cfg, err := memorySyncClient()
	if err != nil {
		logger.Debug("memory sync skipped: %v", err)
		return
	}
	if !force {
		if s, err := st.LoadSyncState(); err == nil {
			last := s.TeamsLastSync
			if s.Enabled {
				last = ""
				if rs := s.Remotes[cfg.APIURL]; rs != nil {
					last = rs.LastSync
				}
			}
			if t, err := time.Parse(time.RFC3339, last); err == nil && time.Since(t) < memoryAutoSyncEvery {
				return
			}
		}
	}
	if st.SyncEnabled() {
		rep, err := st.Sync(apiMemoryRemote{c}, cfg.APIURL)
		if err != nil {
			logger.Debug("memory sync failed: %v", err)
		} else {
			logger.Debug("memory sync: pushed %d, pulled %d, kept local %d", rep.Pushed, rep.Pulled, len(rep.Refused))
		}
	}
	if teams, err := syncTeamMemory(st, c, cfg); err != nil {
		logger.Debug("team memory pull failed: %v", err)
	} else {
		logger.Debug("team memory pull: %d teams changed", len(teams))
	}
}

// cloudMemorySearch asks the cloud copy when sync is on. ok is false when
// sync is off or the call fails (local results stand alone then).
func cloudMemorySearch(query, scope, kind string, limit int) (results []map[string]interface{}, ok bool) {
	st := memoryStore()
	if !st.SyncEnabled() {
		return nil, false
	}
	c, _, err := memorySyncClient()
	if err != nil {
		return nil, false
	}
	var out struct {
		Results []map[string]interface{} `json:"results"`
	}
	if err := decodeData(c.SearchMemory(query, scope, kind, limit), &out); err != nil {
		logger.Debug("cloud memory search failed: %v", err)
		return nil, false
	}
	return out.Results, true
}

func init() {
	memorySyncCmd.Flags().BoolVar(&memFlags.json, "json", false, "Output JSON")
	memoryCmd.AddCommand(memorySyncCmd)
}
