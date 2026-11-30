# Docs reference (generated)

These files are generated from the code by `make docs` (`promptconduit gen-docs`). Don't edit them by hand.

| File | Source |
|---|---|
| `cli.json` | The cobra command tree: every visible command, its usage, help text, examples and flags, plus the global flags |
| `mcp-tools.json` | The tools and prompts `promptconduit mcp` serves, with annotations and input schemas |
| `env-vars.json` | `docEnvVars` in `cmd/docs_registry.go`, checked against every env var the code and `scripts/install.sh` read |
| `config.json` | `docConfigKeys` in `cmd/docs_registry.go`, checked against the `config.json` struct and `config set` flags |

promptconduit.dev/docs renders these files from the latest release tag. CI runs `make docs-check` on every PR and before every release, so a command, flag, tool, env var or config key can't change without the reference changing with it.
