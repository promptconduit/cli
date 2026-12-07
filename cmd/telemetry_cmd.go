package cmd

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"

	"github.com/promptconduit/cli/internal/client"
	"github.com/promptconduit/cli/internal/mcpevents"
	"github.com/promptconduit/cli/internal/outbound"
	"github.com/promptconduit/cli/internal/telemetry"
	"github.com/spf13/cobra"
)

var telemetryCmd = &cobra.Command{
	Use:   "telemetry [status|on|off|reset]",
	Short: "Show or change what the CLI sends about its own use",
	Long: `Show or change the CLI's two kinds of anonymous telemetry:

  Daily usage ping   on unless you opt out: one ping a day to count installs.
  MCP usage events   OFF by default: which agent app (Claude Code, Cursor, ...)
                     started 'promptconduit mcp' and which tool it called,
                     whether it failed and how long it took (bucketed).

  promptconduit telemetry          # same as status
  promptconduit telemetry on       # turn on MCP usage events (and the daily ping)
  promptconduit telemetry off      # turn both off
  promptconduit telemetry reset    # new random install ids

Neither ever sends costs, prompts, session or transcript content, paths,
repo, branch or file names, model names, team or account names, or tool
arguments and results. MCP usage events are only turned on by this command or
PROMPTCONDUIT_TELEMETRY=1; an agent can't turn them on. 'promptconduit mcp
--offline', PROMPTCONDUIT_TELEMETRY=0 and DO_NOT_TRACK=1 always turn them off.`,
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		return printTelemetryStatus(cmd.OutOrStdout())
	},
}

var telemetryStatusCmd = &cobra.Command{
	Use:          "status",
	Short:        "Show what is on and what would be sent",
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		return printTelemetryStatus(cmd.OutOrStdout())
	},
}

var telemetryOnCmd = &cobra.Command{
	Use:          "on",
	Short:        "Turn on MCP usage events and the daily usage ping",
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := setConfigTelemetryDisabled(false); err != nil {
			return err
		}
		dir := client.ConfigDir()
		st := telemetry.Load(dir)
		st.MCPEvents = true
		if st.MCPInstallID == "" {
			id, err := telemetry.NewMCPInstallID()
			if err != nil {
				return err
			}
			st.MCPInstallID = id
		}
		// This output describes the ping too, so it counts as its notice.
		if st.NoticeShownAt.IsZero() {
			st.MarkNoticeShown()
		}
		if err := telemetry.Save(dir, st); err != nil {
			return err
		}
		w := cmd.OutOrStdout()
		_, _ = fmt.Fprintln(w, "✓ MCP usage events are on. When an agent uses 'promptconduit mcp', the CLI sends:")
		_, _ = fmt.Fprintln(w, "    a random install id, the CLI version, your OS family, the agent app's name and version,")
		_, _ = fmt.Fprintln(w, "    and for each tool call the tool name, whether it failed and a latency bucket.")
		_, _ = fmt.Fprintln(w, "  Never costs, prompts, session content, paths, repo/branch/file names, model, team or account names,")
		_, _ = fmt.Fprintln(w, "  or tool arguments and results. Turn it off with: promptconduit telemetry off")
		_, _ = fmt.Fprintln(w, "✓ The anonymous daily usage ping is on.")
		return printTelemetryOverrides(w)
	},
}

var telemetryOffCmd = &cobra.Command{
	Use:          "off",
	Short:        "Turn off MCP usage events and the daily usage ping",
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		dir := client.ConfigDir()
		st := telemetry.Load(dir)
		st.MCPEvents = false
		if err := telemetry.Save(dir, st); err != nil {
			return err
		}
		if err := setConfigTelemetryDisabled(true); err != nil {
			return err
		}
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), "✓ Telemetry is off: no MCP usage events and no daily usage ping.")
		return nil
	},
}

var telemetryResetCmd = &cobra.Command{
	Use:          "reset",
	Short:        "Replace the random install ids with new ones",
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		dir := client.ConfigDir()
		st := telemetry.Load(dir)
		st.InstallID = "" // Save assigns a new one
		if st.MCPInstallID != "" || st.MCPEvents {
			id, err := telemetry.NewMCPInstallID()
			if err != nil {
				return err
			}
			st.MCPInstallID = id
		}
		if err := telemetry.Save(dir, st); err != nil {
			return err
		}
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), "✓ New random install ids. Nothing links them to the old ones.")
		return nil
	},
}

func init() {
	telemetryCmd.AddCommand(telemetryStatusCmd, telemetryOnCmd, telemetryOffCmd, telemetryResetCmd)
	rootCmd.AddCommand(telemetryCmd)
}

// setConfigTelemetryDisabled sets disable_telemetry globally and clears each
// env's copy, like `config set --disable-telemetry`. A config file that can't
// be parsed is an error rather than being overwritten.
func setConfigTelemetryDisabled(disabled bool) error {
	fc, err := client.LoadFileConfig()
	if err != nil {
		return fmt.Errorf("can't read %s: %w", client.ConfigPath(), err)
	}
	if fc == nil {
		if !disabled {
			return nil // nothing to clear
		}
		fc = &client.FileConfig{}
	}
	fc.DisableTelemetry = disabled
	forEachEnv(fc, func(c *client.Config) { c.DisableTelemetry = false })
	return client.SaveFileConfig(fc)
}

func printTelemetryStatus(w io.Writer) error {
	cfg := client.LoadConfig()
	st := telemetry.Load(client.ConfigDir())
	onOff := func(b bool) string {
		if b {
			return "on"
		}
		return "off"
	}
	_, _ = fmt.Fprintf(w, "Daily usage ping:  %s\n", onOff(telemetryEnabled(cfg)))
	mcpOn := telemetry.MCPEventsEnabled(st.MCPEvents, false, cfg.DisableTelemetry, Version)
	mcpLine := onOff(mcpOn)
	if !mcpOn && !st.MCPEvents {
		mcpLine += " (opt-in: promptconduit telemetry on)"
	}
	_, _ = fmt.Fprintf(w, "MCP usage events:  %s\n", mcpLine)
	if mcpOn {
		_, _ = fmt.Fprintf(w, "  sent to %s%s: install id, CLI version, OS family, agent app name/version,\n", cfg.APIURL, mcpevents.Path)
		_, _ = fmt.Fprintln(w, "  and per tool call the tool name, failed or not, latency bucket")
	}
	return printTelemetryOverrides(w)
}

// printTelemetryOverrides names the environment that forces telemetry off.
func printTelemetryOverrides(w io.Writer) error {
	for _, k := range []string{"DO_NOT_TRACK", telemetry.EnvTelemetry, "CI"} {
		if v := os.Getenv(k); v != "" {
			_, _ = fmt.Fprintf(w, "  note: %s=%s is set in this shell\n", k, v)
		}
	}
	if !telemetry.Enabled(false, Version) && os.Getenv("DO_NOT_TRACK") == "" && os.Getenv("CI") == "" {
		_, _ = fmt.Fprintln(w, "  note: this is a development build, which never sends telemetry")
	}
	return nil
}

// newMCPEventRecorder returns a recorder for this `promptconduit mcp`
// session, or nil when MCP usage events are off (the default).
func newMCPEventRecorder(offline bool) *mcpevents.Recorder {
	cfg := client.LoadConfig()
	dir := client.ConfigDir()
	st := telemetry.Load(dir)
	if !telemetry.MCPEventsEnabled(st.MCPEvents, offline, cfg.DisableTelemetry, Version) {
		return nil
	}
	// Same fail-closed rule as the ping: an unreadable config means off.
	if _, err := client.LoadFileConfig(); err != nil {
		return nil
	}
	if st.MCPInstallID == "" {
		// Opted in through PROMPTCONDUIT_TELEMETRY=1 alone.
		id, err := telemetry.NewMCPInstallID()
		if err != nil {
			return nil
		}
		st.MCPInstallID = id
		if telemetry.Save(dir, st) != nil {
			return nil
		}
	}
	hc := &http.Client{Transport: outbound.New(filepath.Join(dir, outbound.MirrorFileName), http.DefaultTransport)}
	send := mcpevents.HTTPSender(hc, cfg.APIURL, "promptconduit-mcp/"+Version)
	return mcpevents.New(st.MCPInstallID, Version, runtime.GOOS, send)
}
