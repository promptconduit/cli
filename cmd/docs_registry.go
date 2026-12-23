package cmd

// The documentation registry: every environment variable the CLI or its
// installer reads, and every key in config.json, with the words the docs
// show for it. `promptconduit gen-docs` turns this, the command tree and the
// MCP tool list into docs/reference/*.json, which promptconduit.dev renders.
//
// Tests keep it honest: TestEnvRegistryCoversSource fails when code reads an
// env var that isn't listed here (or a listed one is no longer read), and
// TestConfigRegistryCoversStruct does the same for config.json keys.

// docEnvVar is one environment variable.
type docEnvVar struct {
	Name string `json:"name"`
	// Scope is "cli" (read by the promptconduit binary) or "installer" (read
	// by the curl | bash install script).
	Scope       string `json:"scope"`
	Default     string `json:"default,omitempty"`
	Description string `json:"description"`
	// ConfigKey is the config.json key the variable overrides, if any.
	ConfigKey string `json:"config_key,omitempty"`
	// Internal variables are set by the CLI for its own child processes.
	// They are listed so the source scan passes, and left out of the docs.
	Internal bool `json:"-"`
}

var docEnvVars = []docEnvVar{
	// ---- connection ----
	{Name: "PROMPTCONDUIT_API_KEY", Scope: "cli", ConfigKey: "api_key",
		Description: "API key for sending events and for team commands. Overrides the key in config.json. Prefer `promptconduit login` or `config set --api-key-stdin`, which keep the key out of your shell history."},
	{Name: "PROMPTCONDUIT_API_URL", Scope: "cli", Default: "https://api.promptconduit.dev", ConfigKey: "api_url",
		Description: "API base URL. Overrides the URL in config.json."},
	{Name: "PROMPTCONDUIT_TIMEOUT", Scope: "cli", Default: "30", ConfigKey: "timeout_seconds",
		Description: "HTTP timeout in seconds for requests to the API. Only positive whole numbers are used."},
	{Name: "PROMPTCONDUIT_ORG", Scope: "cli",
		Description: "Default team for `team` commands, `skills install/sync --org` and team MCP tools, as an id, slug or name. `--org` wins over it."},

	// ---- capture and sending ----
	{Name: "PROMPTCONDUIT_LOCAL_ONLY", Scope: "cli", Default: "unset", ConfigKey: "local_only",
		Description: "`1`, `true` or `yes` forces local-only mode: events are written to the local event log and never sent, even with an API key."},
	{Name: "PROMPTCONDUIT_BATCH_UPLOAD", Scope: "cli", Default: "on", ConfigKey: "batch_upload",
		Description: "`0` or `false` sends each event in its own request. `1` or `true` turns batching back on when config.json turned it off."},
	{Name: "PROMPTCONDUIT_EVENT_LOG", Scope: "cli", Default: "on", ConfigKey: "disable_event_log",
		Description: "`0`, `false` or `no` stops writing the local event log (`~/.promptconduit/events.jsonl`)."},
	{Name: "PROMPTCONDUIT_EVENT_LOG_RETENTION_DAYS", Scope: "cli", Default: "30", ConfigKey: "event_log_retention_days",
		Description: "Days of local hook history to keep. `-1` keeps it forever. Overrides config.json in either direction."},
	{Name: "PROMPTCONDUIT_TOOL", Scope: "cli",
		Description: "Forces the assistant a hook event is attributed to (for example `claude-code`), instead of detecting it from the event."},

	// ---- output and prompts ----
	{Name: "PROMPTCONDUIT_QUIET", Scope: "cli", Default: "unset",
		Description: "`1` does what `--quiet` does on every command: hides update and telemetry notices and tips."},
	{Name: "PROMPTCONDUIT_NO_INPUT", Scope: "cli", Default: "unset",
		Description: "`1` does what `--no-input` does on every command: never prompt, and fail with a hint naming the flag to pass instead."},
	{Name: "PROMPTCONDUIT_NO_TIPS", Scope: "cli", Default: "unset",
		Description: "`1` hides the one-line team tip under `cost` output. `--quiet` hides it too."},
	{Name: "NO_COLOR", Scope: "cli",
		Description: "Any value turns off color output, like `--no-color`."},
	{Name: "TERM", Scope: "cli",
		Description: "`dumb` turns off color output."},
	{Name: "PROMPTCONDUIT_DEBUG", Scope: "cli", Default: "unset", ConfigKey: "debug",
		Description: "`1` or `true` turns on debug logging to the CLI log (`promptconduit logs`). `--debug` also echoes it to stderr for one run."},

	// ---- updates and telemetry ----
	{Name: "PROMPTCONDUIT_AUTO_UPDATE", Scope: "cli", Default: "on", ConfigKey: "disable_auto_update",
		Description: "`0`, `false` or `no` turns off the background update check and self-upgrade, the daily rate-card refresh, and the editor extension and MCP refresh after an upgrade."},
	{Name: "PROMPTCONDUIT_TELEMETRY", Scope: "cli", Default: "on", ConfigKey: "disable_telemetry",
		Description: "`0`, `false`, `off` or `no` turns off the anonymous daily usage ping and MCP usage events. `1` turns on MCP usage events (off by default; same as `promptconduit telemetry on`)."},
	{Name: "DO_NOT_TRACK", Scope: "cli",
		Description: "Any value other than `0`, `false`, `off` or `no` turns off the anonymous daily usage ping and MCP usage events."},
	{Name: "CI", Scope: "cli",
		Description: "When set to anything other than `0`, `false`, `off` or `no`, the anonymous daily usage ping and MCP usage events are not sent."},

	// ---- other tools' credentials the CLI uses ----
	{Name: "ANTHROPIC_API_KEY", Scope: "cli",
		Description: "Used by `skills generate --local` when there is no Claude Code subscription to use."},
	{Name: "OPENAI_API_KEY", Scope: "cli",
		Description: "Used by `skills generate --local` as a fallback when neither Claude Code nor `ANTHROPIC_API_KEY` is available."},
	{Name: "GITHUB_TOKEN", Scope: "cli",
		Description: "GitHub token for `ci audit` and `ci sync`. Checked first, then `GH_TOKEN`, then `gh auth token`."},
	{Name: "GH_TOKEN", Scope: "cli",
		Description: "GitHub token for `ci audit` and `ci sync`, used when `GITHUB_TOKEN` is unset."},

	// ---- paths ----
	{Name: "PI_CODING_AGENT_DIR", Scope: "cli", Default: "~/.pi/agent",
		Description: "Pi's own variable for its user folder: where `install pi` writes the extension and MCP entry, and where Pi's sessions and settings are read."},
	{Name: "PI_CODING_AGENT_SESSION_DIR", Scope: "cli",
		Description: "Pi's own variable for its session folder, read for cost along with the default folder and Pi's `sessionDir` setting."},
	{Name: "XDG_CONFIG_HOME", Scope: "cli", Default: "~/.config",
		Description: "Base directory for config.json: the CLI reads `$XDG_CONFIG_HOME/promptconduit/config.json`."},

	// ---- installer (curl -fsSL https://promptconduit.dev/install | bash) ----
	{Name: "PROMPTCONDUIT_VERSION", Scope: "installer", Default: "latest",
		Description: "Version to install, for example `0.42.1` or `v0.42.1`."},
	{Name: "PROMPTCONDUIT_INSTALL_DIR", Scope: "installer", Default: "/usr/local/bin",
		Description: "Directory to install the binary into. The installer uses sudo when it can't write there."},
	{Name: "PC_CAMPAIGN", Scope: "cli",
		Description: "`<source>/<campaign>` the install command was copied under. Set by promptconduit.dev; the CLI attaches it to a team checkout it starts."},

	// ---- internal ----
	{Name: "GROK_HOOK_EVENT", Scope: "cli", Internal: true,
		Description: "Set by Grok Build in its hook processes; used to attribute events to it."},
	{Name: "GROK_SESSION_ID", Scope: "cli", Internal: true,
		Description: "Set by Grok Build in its hook processes; used to attribute events to it."},
	{Name: "PATH", Scope: "cli", Internal: true,
		Description: "`status` looks on it for duplicate promptconduit binaries."},
	{Name: "PROMPTCONDUIT_AUTO_UPDATE_CHILD", Scope: "cli", Internal: true,
		Description: "Set on the background update process so it doesn't check for updates itself."},
}

// docConfigKey is one key in config.json (top level, or per environment
// under "environments").
type docConfigKey struct {
	Key         string `json:"key"`
	Type        string `json:"type"`
	Default     string `json:"default,omitempty"`
	Description string `json:"description"`
	// SetFlag is the `promptconduit config set` flag that writes the key.
	SetFlag string `json:"set_flag,omitempty"`
	// Env is the environment variable that overrides the key.
	Env string `json:"env,omitempty"`
}

var docConfigKeys = []docConfigKey{
	{Key: "api_key", Type: "string", SetFlag: "--api-key / --api-key-stdin", Env: "PROMPTCONDUIT_API_KEY",
		Description: "API key used to send events and call team endpoints. Written by `promptconduit login` and `init`."},
	{Key: "api_url", Type: "string", Default: "https://api.promptconduit.dev", SetFlag: "--api-url", Env: "PROMPTCONDUIT_API_URL",
		Description: "API base URL."},
	{Key: "debug", Type: "bool", Default: "false", SetFlag: "--debug-mode", Env: "PROMPTCONDUIT_DEBUG",
		Description: "Hooks write debug lines to the CLI log (`promptconduit logs`)."},
	{Key: "timeout_seconds", Type: "int", Default: "30", Env: "PROMPTCONDUIT_TIMEOUT",
		Description: "HTTP timeout in seconds."},
	{Key: "disable_auto_update", Type: "bool", Default: "false", SetFlag: "--disable-auto-update", Env: "PROMPTCONDUIT_AUTO_UPDATE",
		Description: "Turns off the background update check and self-upgrade, the daily rate-card refresh, and the editor extension and MCP refresh after an upgrade."},
	{Key: "disable_telemetry", Type: "bool", Default: "false", SetFlag: "--disable-telemetry", Env: "PROMPTCONDUIT_TELEMETRY",
		Description: "Turns off the anonymous daily usage ping and MCP usage events. `promptconduit telemetry off` sets it."},
	{Key: "disable_event_log", Type: "bool", Default: "false", SetFlag: "--disable-event-log", Env: "PROMPTCONDUIT_EVENT_LOG",
		Description: "Stops writing the local event log in `~/.promptconduit/`."},
	{Key: "local_only", Type: "bool", Default: "false", SetFlag: "--local-only", Env: "PROMPTCONDUIT_LOCAL_ONLY",
		Description: "Local-only mode: capture events locally and never send them, even with an API key."},
	{Key: "event_log_retention_days", Type: "int", Default: "30", SetFlag: "--event-log-retention-days", Env: "PROMPTCONDUIT_EVENT_LOG_RETENTION_DAYS",
		Description: "Days of local hook history to keep. `-1` keeps it forever."},
	{Key: "batch_upload", Type: "bool", Default: "true", SetFlag: "--batch-upload", Env: "PROMPTCONDUIT_BATCH_UPLOAD",
		Description: "Upload events in batches from a background process. `false` sends one request per event."},
	{Key: "current_env", Type: "string",
		Description: "Name of the active environment in `environments`. When unset, the top-level keys apply. Switch it with `promptconduit config env use <name>`."},
	{Key: "environments", Type: "object",
		Description: "Named environments (for example `local`, `dev`, `prod`), each holding the keys above. Manage them with `promptconduit config env`."},
}
