package cmd

import (
	"fmt"
	"os"

	"github.com/promptconduit/cli/internal/client"
	"github.com/spf13/cobra"
)

var configCmd = &cobra.Command{
	Use:   "config",
	Short: "Manage PromptConduit configuration",
	Long: `Manage PromptConduit configuration stored in ~/.config/promptconduit/config.json
(or $XDG_CONFIG_HOME/promptconduit/config.json when XDG_CONFIG_HOME is set).

This config file is used by hooks when environment variables are not set,
making it ideal for use with tools like Claude Code that spawn subprocesses.

Quick start:
  promptconduit login

Priority order: environment variables > config file > defaults`,
}

var configShowCmd = &cobra.Command{
	Use:   "show",
	Short: "Show current configuration",
	RunE: func(cmd *cobra.Command, args []string) error {
		cfg := client.LoadConfig()
		fc, _ := client.LoadFileConfig()

		// Check for partial env var override (common source of confusion)
		envKey := os.Getenv(client.EnvAPIKey)
		envURL := os.Getenv(client.EnvAPIURL)
		hasPartialEnvOverride := envKey != "" && envURL == ""

		cmd.Printf("API URL:     %s\n", cfg.APIURL)
		cmd.Printf("API Key:     %s\n", client.MaskAPIKey(cfg.APIKey))
		if cfg.Debug {
			cmd.Printf("Debug:       %v\n", cfg.Debug)
		}
		autoUpdate := "enabled"
		if cfg.DisableAutoUpdate {
			autoUpdate = "disabled"
		}
		cmd.Printf("Auto-update: %s\n", autoUpdate)
		usagePing := "disabled"
		if telemetryEnabled(cfg) {
			usagePing = "enabled (anonymous, daily)"
		}
		cmd.Printf("Usage ping:  %s\n", usagePing)
		eventLog := "enabled"
		if cfg.DisableEventLog {
			eventLog = "disabled"
		}
		cmd.Printf("Event log:   %s\n", eventLog)
		if cfg.RetentionDays() == 0 {
			cmd.Printf("Retention:   keep forever\n")
		} else {
			cmd.Printf("Retention:   %d days of local hook history\n", cfg.RetentionDays())
		}
		// Effective mode: Free / local-only (nothing sent) vs cloud sync. This
		// reflects ShouldSend, so "no API key" also reads as local-only.
		mode := "cloud sync"
		if !cfg.ShouldSend() {
			mode = "local-only (Free)"
		}
		cmd.Printf("Mode:        %s\n", mode)
		batch := "batched (spooled, sent in groups)"
		if !cfg.BatchUploadEnabled() {
			batch = "one request per event"
		}
		cmd.Printf("Upload:      %s\n", batch)
		if cfg.LocalOnly {
			cmd.Printf("Local-only:  on\n")
		}
		cmd.Println()
		cmd.Printf("Config:      %s\n", client.ConfigPath())

		// Show environment info if using environments
		if fc != nil && fc.CurrentEnv != "" && len(fc.Environments) > 0 {
			cmd.Printf("Env:         %s\n", fc.CurrentEnv)
		}

		// Warn about partial env var override
		if hasPartialEnvOverride {
			cmd.Println()
			cmd.Println("⚠️  Warning: PROMPTCONDUIT_API_KEY is set but PROMPTCONDUIT_API_URL is not.")
			cmd.Println("   This may cause a mismatch between API key and URL.")
			cmd.Println("   Consider unsetting PROMPTCONDUIT_API_KEY or setting PROMPTCONDUIT_API_URL too.")
		}

		return nil
	},
}

var (
	setAPIKey                string
	setAPIURL                string
	setDebug                 bool
	setDisableAutoUpdate     bool
	setDisableTelemetry      bool
	setDisableEventLog       bool
	setLocalOnly             bool
	setEventLogRetentionDays int
	setBatchUpload           bool
)

// forEachEnv applies fn to every stored environment profile.
func forEachEnv(fc *client.FileConfig, fn func(*client.Config)) {
	for _, c := range fc.Environments {
		if c != nil {
			fn(c)
		}
	}
}

var configSetCmd = &cobra.Command{
	Use:   "set",
	Short: "Set configuration values",
	Long: `Set configuration values in ~/.config/promptconduit/config.json
(or $XDG_CONFIG_HOME/promptconduit/config.json when XDG_CONFIG_HOME is set).

When an environment is active (see "config env use"), --api-key, --api-url and
--debug-mode apply to that environment's profile. The other flags are global and
replace any value set inside an individual environment.

Examples:
  # Basic setup (most users)
  pbpaste | promptconduit config set --api-key-stdin

  # With custom API URL
  promptconduit config set --api-key-stdin --api-url=http://localhost:8787 < key.txt

  # Enable debug mode
  promptconduit config set --debug-mode

  # Opt out of automatic background upgrades
  promptconduit config set --disable-auto-update=true

  # Re-enable automatic background upgrades
  promptconduit config set --disable-auto-update=false

  # Opt out of the anonymous daily usage ping
  promptconduit config set --disable-telemetry=true

  # Opt out of the local event log (~/.promptconduit/events.jsonl)
  promptconduit config set --disable-event-log=true

  # Free / local-only mode: capture events locally, never send to the cloud
  promptconduit config set --local-only=true

  # Re-enable cloud sync (events sent when an API key is set)
  promptconduit config set --local-only=false

  # Keep 90 days of local hook history (default is 30)
  promptconduit config set --event-log-retention-days=90

  # Never prune local hook history
  promptconduit config set --event-log-retention-days=-1

  # Send each event in its own request instead of batching (default: batched)
  promptconduit config set --batch-upload=false`,
	RunE: func(cmd *cobra.Command, args []string) error {
		fc, err := client.LoadFileConfig()
		if err != nil {
			return fmt.Errorf("failed to load config: %w", err)
		}

		if fc == nil {
			fc = &client.FileConfig{}
		}

		// Connection settings (api key, api url, debug) are per-environment:
		// when an environment profile is active, GetCurrentConfig reads them
		// from that profile and ignores the top-level fields, so write them
		// there. The opt-out flags below stay top-level global defaults.
		conn := &client.Config{APIKey: fc.APIKey, APIURL: fc.APIURL, Debug: fc.Debug}
		active := fc.ActiveEnv()
		if active != nil {
			conn = active
		}

		// Update values if provided
		changed := false
		if setAPIKey != "" {
			conn.APIKey = setAPIKey
			changed = true
		}
		if cmd.Flags().Changed("api-url") {
			conn.APIURL = setAPIURL
			changed = true
		}
		if cmd.Flags().Changed("debug-mode") {
			conn.Debug = setDebug
			changed = true
		}
		if active == nil {
			fc.APIKey, fc.APIURL, fc.Debug = conn.APIKey, conn.APIURL, conn.Debug
		}
		// The remaining flags are global defaults. GetCurrentConfig lets a
		// per-env value win over them (true ORs in, a non-zero retention
		// overrides), so clear each env's copy when setting the global one:
		// otherwise --local-only=false would report "saved" and change nothing.
		if cmd.Flags().Changed("disable-auto-update") {
			fc.DisableAutoUpdate = setDisableAutoUpdate
			forEachEnv(fc, func(c *client.Config) { c.DisableAutoUpdate = false })
			changed = true
		}
		if cmd.Flags().Changed("disable-telemetry") {
			fc.DisableTelemetry = setDisableTelemetry
			forEachEnv(fc, func(c *client.Config) { c.DisableTelemetry = false })
			changed = true
		}
		if cmd.Flags().Changed("disable-event-log") {
			fc.DisableEventLog = setDisableEventLog
			forEachEnv(fc, func(c *client.Config) { c.DisableEventLog = false })
			changed = true
		}
		if cmd.Flags().Changed("local-only") {
			fc.LocalOnly = setLocalOnly
			forEachEnv(fc, func(c *client.Config) { c.LocalOnly = false })
			changed = true
		}
		if cmd.Flags().Changed("event-log-retention-days") {
			fc.EventLogRetentionDays = setEventLogRetentionDays
			forEachEnv(fc, func(c *client.Config) { c.EventLogRetentionDays = 0 })
			changed = true
		}
		if cmd.Flags().Changed("batch-upload") {
			v := setBatchUpload
			fc.BatchUpload = &v
			forEachEnv(fc, func(c *client.Config) { c.BatchUpload = nil })
			changed = true
		}

		if !changed {
			if flagDebug {
				// --debug is the global "debug output for this run" flag;
				// saving debug mode moved to --debug-mode.
				return usageError{fmt.Errorf("--debug only prints debug output for this run. To save debug mode, use: promptconduit config set --debug-mode")}
			}
			return fmt.Errorf("no values provided. Use --api-key-stdin, --api-key, --api-url, --debug-mode, --disable-auto-update, --disable-telemetry, --disable-event-log, --local-only, --event-log-retention-days, or --batch-upload")
		}

		if err := client.SaveFileConfig(fc); err != nil {
			return fmt.Errorf("failed to save config: %w", err)
		}

		cmd.Println("Configuration saved")
		if active != nil {
			cmd.Printf("  Environment: %s\n", fc.CurrentEnv)
		}
		if conn.APIKey != "" {
			cmd.Printf("  API Key:     %s\n", client.MaskAPIKey(conn.APIKey))
		}
		if conn.APIURL != "" {
			cmd.Printf("  API URL:     %s\n", conn.APIURL)
		}
		if cmd.Flags().Changed("debug-mode") || conn.Debug {
			cmd.Printf("  Debug:       %v\n", conn.Debug)
		}
		if cmd.Flags().Changed("disable-auto-update") {
			state := "enabled"
			if fc.DisableAutoUpdate {
				state = "disabled"
			}
			cmd.Printf("  Auto-update: %s\n", state)
		}
		if cmd.Flags().Changed("disable-telemetry") {
			state := "enabled"
			if fc.DisableTelemetry {
				state = "disabled"
			}
			cmd.Printf("  Usage ping:  %s\n", state)
		}
		if cmd.Flags().Changed("disable-event-log") {
			state := "enabled"
			if fc.DisableEventLog {
				state = "disabled"
			}
			cmd.Printf("  Event log:   %s\n", state)
		}
		if cmd.Flags().Changed("local-only") {
			if fc.LocalOnly {
				cmd.Printf("  Mode:        local-only (Free) — events captured locally, nothing sent\n")
			} else {
				cmd.Printf("  Mode:        cloud sync — events sent when an API key is set\n")
			}
		}
		if cmd.Flags().Changed("event-log-retention-days") {
			if fc.EventLogRetentionDays < 0 {
				cmd.Printf("  Retention:   keep forever (local hook history never pruned)\n")
			} else {
				cmd.Printf("  Retention:   %d days of local hook history\n", (&client.Config{EventLogRetentionDays: fc.EventLogRetentionDays}).RetentionDays())
			}
		}
		if cmd.Flags().Changed("batch-upload") {
			if setBatchUpload {
				cmd.Printf("  Upload:      batched (spooled, sent in groups)\n")
			} else {
				cmd.Printf("  Upload:      one request per event\n")
			}
		}

		return nil
	},
}

var configPathCmd = &cobra.Command{
	Use:   "path",
	Short: "Show the config file path",
	Run: func(cmd *cobra.Command, args []string) {
		cmd.Println(client.ConfigPath())
	},
}

// Environment management subcommands (power user feature)
var configEnvCmd = &cobra.Command{
	Use:   "env",
	Short: "Manage multiple environments (advanced)",
	Long: `Manage multiple environment configurations for switching between
local development, staging, and production.

Most users don't need this - just use 'promptconduit login'`,
}

var configEnvListCmd = &cobra.Command{
	Use:   "list",
	Short: "List configured environments",
	RunE: func(cmd *cobra.Command, args []string) error {
		fc, err := client.LoadFileConfig()
		if err != nil {
			return fmt.Errorf("failed to load config: %w", err)
		}

		if fc == nil || len(fc.Environments) == 0 {
			cmd.Println("No environments configured.")
			cmd.Println("Add one with: promptconduit config env add <name> --api-key-stdin")
			return nil
		}

		for name, env := range fc.Environments {
			marker := "  "
			if name == fc.CurrentEnv {
				marker = "→ "
			}
			cmd.Printf("%s%s: %s (%s)\n", marker, name, env.APIURL, client.MaskAPIKey(env.APIKey))
		}

		return nil
	},
}

var (
	envAPIKey string
	envAPIURL string
	envDebug  bool
)

var configEnvAddCmd = &cobra.Command{
	Use:   "add <name>",
	Short: "Add or update an environment",
	Long: `Add or update a named environment configuration.

Examples:
  promptconduit config env add local --api-key-stdin --api-url=http://localhost:8787 < key.txt
  pbpaste | promptconduit config env add prod --api-key-stdin`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		envName := args[0]
		if flagDebug && !cmd.Flags().Changed("debug-mode") {
			_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "note: --debug only prints debug output for this run; to save debug mode for this environment, add --debug-mode")
		}

		if envAPIKey == "" {
			return fmt.Errorf("an API key is required: pass --api-key-stdin (recommended) or --api-key")
		}

		fc, err := client.LoadFileConfig()
		if err != nil {
			return fmt.Errorf("failed to load config: %w", err)
		}

		if fc == nil {
			fc = &client.FileConfig{}
		}

		if fc.Environments == nil {
			fc.Environments = make(map[string]*client.Config)
		}

		// Adding a name that exists updates it: only what was passed changes.
		env, verb := fc.Environments[envName], "Updated"
		if env == nil {
			env, verb = &client.Config{APIURL: client.DefaultAPIURL}, "Added"
			fc.Environments[envName] = env
		}
		env.APIKey = envAPIKey
		if envAPIURL != "" {
			env.APIURL = envAPIURL
		}
		if cmd.Flags().Changed("debug-mode") {
			env.Debug = envDebug
		}

		// Auto-switch to first environment added
		if fc.CurrentEnv == "" {
			fc.CurrentEnv = envName
		}

		if err := client.SaveFileConfig(fc); err != nil {
			return fmt.Errorf("failed to save config: %w", err)
		}

		cmd.Printf("%s environment '%s'\n", verb, envName)
		if fc.CurrentEnv == envName {
			cmd.Printf("  (currently active)\n")
		}

		return nil
	},
}

var configEnvUseCmd = &cobra.Command{
	Use:   "use <name>",
	Short: "Switch to an environment",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		envName := args[0]

		fc, err := client.LoadFileConfig()
		if err != nil {
			return fmt.Errorf("failed to load config: %w", err)
		}

		if fc == nil || fc.Environments == nil {
			return fmt.Errorf("no environments configured")
		}

		if _, ok := fc.Environments[envName]; !ok {
			cmd.Printf("Environment '%s' not found. Available:\n", envName)
			for name := range fc.Environments {
				cmd.Printf("  - %s\n", name)
			}
			return fmt.Errorf("environment not found")
		}

		fc.CurrentEnv = envName
		if err := client.SaveFileConfig(fc); err != nil {
			return fmt.Errorf("failed to save config: %w", err)
		}

		env := fc.Environments[envName]
		cmd.Printf("→ %s (%s)\n", envName, env.APIURL)

		return nil
	},
}

var configEnvRemoveCmd = &cobra.Command{
	Use:   "remove <name>",
	Short: "Remove an environment",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		envName := args[0]

		fc, err := client.LoadFileConfig()
		if err != nil {
			return fmt.Errorf("failed to load config: %w", err)
		}

		if fc == nil || fc.Environments == nil {
			return fmt.Errorf("no environments configured")
		}

		if _, ok := fc.Environments[envName]; !ok {
			return fmt.Errorf("environment '%s' not found", envName)
		}

		delete(fc.Environments, envName)

		if fc.CurrentEnv == envName {
			fc.CurrentEnv = ""
			for name := range fc.Environments {
				fc.CurrentEnv = name
				break
			}
		}

		if err := client.SaveFileConfig(fc); err != nil {
			return fmt.Errorf("failed to save config: %w", err)
		}

		cmd.Printf("Removed environment '%s'\n", envName)

		return nil
	},
}

// configSetEnvCmd is a shortcut for switching environments
var configSetEnvCmd = &cobra.Command{
	Use:   "set-env <name>",
	Short: "Switch to an environment (shortcut for 'config env use')",
	Long: `Switch to a named environment configuration.

Examples:
  promptconduit config set-env local
  promptconduit config set-env prod
  promptconduit config set-env dev`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		// Delegate to the env use command
		return configEnvUseCmd.RunE(cmd, args)
	},
}

func init() {
	// Main config commands
	configCmd.AddCommand(configShowCmd)
	configCmd.AddCommand(configSetCmd)
	configCmd.AddCommand(configPathCmd)
	configCmd.AddCommand(configEnvCmd)
	configCmd.AddCommand(configSetEnvCmd) // Shortcut for env use

	// config set flags
	configSetCmd.Flags().StringVar(&setAPIKey, "api-key", "", apiKeyFlagHelp)
	addAPIKeyStdinFlag(configSetCmd, &setAPIKey)
	configSetCmd.Flags().StringVar(&setAPIURL, "api-url", "", "API URL (default: https://api.promptconduit.dev)")
	configSetCmd.Flags().BoolVar(&setDebug, "debug-mode", false, "Save debug mode: hooks write debug lines to the CLI log")
	configSetCmd.Flags().BoolVar(&setDisableAutoUpdate, "disable-auto-update", false, "Disable the background self-upgrade check")
	configSetCmd.Flags().BoolVar(&setDisableTelemetry, "disable-telemetry", false, "Disable the anonymous daily usage ping")
	configSetCmd.Flags().BoolVar(&setDisableEventLog, "disable-event-log", false, "Disable the local event log written to ~/.promptconduit/")
	configSetCmd.Flags().BoolVar(&setLocalOnly, "local-only", false, "Free / local-only mode: capture events locally, never send to the cloud")
	configSetCmd.Flags().IntVar(&setEventLogRetentionDays, "event-log-retention-days", 0, "Days of local hook history to keep (default 30; -1 = keep forever)")
	configSetCmd.Flags().BoolVar(&setBatchUpload, "batch-upload", true, "Upload events in batches (default true); false sends one request per event")

	// Environment subcommands
	configEnvCmd.AddCommand(configEnvListCmd)
	configEnvCmd.AddCommand(configEnvAddCmd)
	configEnvCmd.AddCommand(configEnvUseCmd)
	configEnvCmd.AddCommand(configEnvRemoveCmd)

	// config env add flags
	configEnvAddCmd.Flags().StringVar(&envAPIKey, "api-key", "", apiKeyFlagHelp+" (this or --api-key-stdin is required)")
	addAPIKeyStdinFlag(configEnvAddCmd, &envAPIKey)
	configEnvAddCmd.Flags().StringVar(&envAPIURL, "api-url", "", "API URL")
	configEnvAddCmd.Flags().BoolVar(&envDebug, "debug-mode", false, "Save debug mode for this environment")
}
