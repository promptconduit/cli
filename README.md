# PromptConduit CLI

PromptConduit is your coding agent's memory: it records every Claude Code and Cursor session on your machine, turns the work you repeat into skills, and shows what each session costs.

Your agent forgets everything when the session ends. This open-source CLI writes each session to a local JSONL file (`~/.promptconduit/events.jsonl`) with git context and exact cost, and turns what you keep re-teaching it into Claude Code skills. No account needed: your sessions stay on your machine unless you sign in to sync.

[![CI](https://github.com/promptconduit/cli/actions/workflows/test.yml/badge.svg)](https://github.com/promptconduit/cli/actions/workflows/test.yml)
[![GitHub Stars](https://img.shields.io/github/stars/promptconduit/cli?style=social)](https://github.com/promptconduit/cli/stargazers)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](https://opensource.org/licenses/MIT)
[![Go](https://img.shields.io/badge/go-1.21+-blue.svg)](https://go.dev/dl/)

## No Account? Start Here

See what Claude Code has cost you, by day, model and repo:

```bash
curl -fsSL https://promptconduit.dev/report | bash
```

It downloads the CLI to a temporary folder, runs `promptconduit report` and deletes it. The report reads Claude Code's own transcripts in `~/.claude/projects`. Nothing is installed or uploaded.

With the CLI installed, `promptconduit report --html` turns the same data into a page and opens it:

![A month of Claude Code use drawn as a strip chart: one line per day, one stroke per ten minutes](docs/images/report.png)

It shows every day in ten-minute strokes, what you could change and what each of those cost (expired prompt caches, heavy session starts, subagents on a premium model), and the prompts that cost the most. The page is one file in `~/.promptconduit/reports` that loads nothing from the network. It holds the start of some of your prompts, with secrets masked where they were recognized; `--no-prompts` leaves them out for a page you want to share.

Turn your existing AI coding transcripts into reusable Claude Code skills — **no sign-up required**.

```bash
# Install
curl -fsSL https://promptconduit.dev/install | bash

# Generate skills from your transcripts (uses your Claude Code subscription)
promptconduit skills generate --local
```

Skills are written directly to `~/.claude/skills/` and show up in Claude Code's `/` autocomplete immediately. Reads from Claude Code, OpenAI Codex CLI, GitHub Copilot CLI and, once [set up](#pi-experimental), Pi — whichever you have installed.

[Jump to full local skills docs →](#local-skill-generation)

Using Claude Code or Cursor? `promptconduit install claude-code` / `promptconduit install cursor` sets up hooks, the MCP server, memory at session start and the PromptConduit skill. See [Use PromptConduit in Claude Code and Cursor](docs/claude-code-and-cursor.md) for what each tool gets.

---

## Overview

PromptConduit CLI captures prompts, tool executions, and session events from AI coding assistants into a local event log. Signing in to the PromptConduit platform is optional: it syncs those events so a team can share skills and see spend per member, repo, client and pull request.

### Supported Tools

**Real-time hooks** (written to `~/.promptconduit/events.jsonl` with no account; a [platform account](https://promptconduit.dev) is only required to sync events to the cloud):

| Tool | Events Captured |
|------|-----------------|
| [Claude Code](https://claude.ai/code) | Prompts, Tools, Sessions, Attachments, Cost |
| [Cursor](https://cursor.com) | Prompts, Shell, MCP, Files, Cost |

**Experimental** (opt in with `--experimental`). The hooks install and capture events, but cost tracking and the dashboard aren't verified for these tools yet:

| Tool | Events Captured |
|------|-----------------|
| [Gemini CLI](https://geminicli.com) | Prompts, Tools, Sessions |
| [OpenAI Codex CLI](https://github.com/openai/codex) | Prompts, Tools, Permissions, Sessions |
| [GitHub Copilot CLI](https://github.com/github/copilot-cli) | Prompts, Tools, Subagents, Errors, Sessions |
| [Grok Build](https://docs.x.ai/build/features/hooks) | Prompts, Tools, Sessions, Subagents |
| [Pi](https://github.com/earendil-works/pi) | Prompts and token usage, from Pi's session files ([details](#pi-experimental)) |

```bash
promptconduit install codex --experimental
```

#### Pi (experimental)

```bash
pi install npm:pi-promptconduit
```

or from git: `pi install git:github.com/promptconduit/cli`.

That adds our [Pi package](docs/pi-package.md): shared memory, the MCP server
and a skill. It needs the `promptconduit` command, and says so if it's missing.
Or let the CLI set up memory and the MCP server itself. With both, memory is
still added once:

```bash
promptconduit install pi --experimental
```

[Pi](https://github.com/earendil-works/pi) has no hooks to capture events
with, so everything is read from its own session files:

- **Cloud sync, only when you're signed in.** Each time Pi goes idle, the
  extension uploads that session: prompts, replies, tool results and token
  usage, as for Claude Code. `promptconduit sync pi` uploads earlier sessions.
  A forked or cloned session sends only its own entries, and sending a session
  again adds nothing. Signed out or in local-only mode, nothing from Pi is
  uploaded.
- **Cost.** `promptconduit cost` and its `history`, `sessions`, `models`,
  `blocks`, `pace` and `plan-fit` reports read Pi's own session files when they
  run. Tokens match Pi's `/session`, abandoned branches included, and a session
  made with `/fork` or `/clone` adds only its new usage. A model in our rate
  table is priced from it, so it costs the same in every tool; any other keeps
  the cost Pi recorded. That makes totals differ from Pi's when Pi shows $0 for
  a subscription, or uses other rates. `cost prompts` and `cost subagents` don't
  cover Pi, and neither does a folder given only with `pi --session-dir`.
- **Memory.** A small extension (from the package, or written to
  `~/.pi/agent/extensions/promptconduit.ts`) adds the project's saved memory
  once per session. If `promptconduit` is missing or slow, Pi carries on
  without it.
- **Skills.** `promptconduit skills generate --local` learns from your Pi
  sessions too (a forked or cloned session adds only its new prompts). It sends
  short prompt excerpts to the AI you use for it, as for every other tool.
  Installed skills work in both tools: `/name` in Claude Code, `/skill:name` in
  Pi. There is one file, `.claude/skills/<name>/SKILL.md`, and a link to it in
  `.agents/skills/<name>`, where Pi looks, so Pi reports no name collision. If
  Pi already has its own skill with that name, that one is left alone and no
  link is made. Creating links on Windows needs Developer Mode; otherwise add
  your `.claude/skills` folder to `skills` in Pi's `settings.json`.
- **MCP.** The package registers the PromptConduit server while Pi runs;
  `install pi` adds it to `~/.pi/agent/mcp.json`.

`promptconduit uninstall pi` removes what `install pi` wrote and the skill links
(kept while the package is still there), and nothing else.
Remove the package with `pi remove npm:pi-promptconduit` (or the git source).

**Local skill generation** (no account required):

| Tool | Transcript Location |
|------|---------------------|
| Claude Code | `~/.claude/projects/**/*.jsonl` |
| OpenAI Codex CLI | `~/.codex/**/*.jsonl` |
| GitHub Copilot CLI | `~/.copilot/session-state/**/*.jsonl` |

### Attachment Support

The CLI automatically extracts and uploads attachments from prompts:

- **Images**: JPEG, PNG, GIF, WebP, SVG, BMP, TIFF, HEIC
- **Documents**: PDF, Word (.doc/.docx), Excel (.xls/.xlsx), PowerPoint (.ppt/.pptx)
- **Text**: Plain text, CSV, HTML, Markdown, JSON, XML

## Installation

### Quick Install

```bash
curl -fsSL https://promptconduit.dev/install | bash
```

Or with your API key pre-configured:

```bash
curl -fsSL https://promptconduit.dev/install | bash -s -- YOUR_API_KEY
```

### From Source

```bash
git clone https://github.com/promptconduit/cli.git
cd cli
make build
make install
```

### Download Binary

Download the latest release for your platform from the [releases page](https://github.com/promptconduit/cli/releases).

### Staying up to date

Once installed, `promptconduit` checks GitHub releases at most once every 24 hours
in the background. When a newer version is published it prints a one-line notice
to stderr and applies the upgrade in the background (atomic self-replace; the
running process is unaffected). The next invocation runs the new version.

```bash
promptconduit upgrade         # upgrade now (interactive)
promptconduit upgrade --check # only check; don't download

# Opt out of background upgrades:
promptconduit config set --disable-auto-update=true
# Or via environment:
PROMPTCONDUIT_AUTO_UPDATE=0 promptconduit ...
```

The check uses the unauthenticated GitHub API (60 requests/hour/IP) and is
cached at `~/.config/promptconduit/update.json`.

## Platform Quick Start

> **No account?** See [No Account? Start Here](#no-account-start-here) above.

![PromptConduit dashboard — sessions, skills, and recent activity](docs/screenshot-dashboard.png)

### 1. Set up

```bash
promptconduit init
```

The interactive wizard signs you in through your browser, detects your installed
AI tools, and installs their hooks — the whole setup in one command. Sign up at
[promptconduit.dev](https://promptconduit.dev) first if you don't have an account.

### 2. Verify

```bash
promptconduit status
```

<details>
<summary>Prefer to set it up manually?</summary>

```bash
promptconduit login                  # browser sign-in; saves your key to config
promptconduit install claude-code    # or: cursor (experimental: gemini-cli | codex | copilot | grok | pi, with --experimental)
promptconduit status
```

For CI or scripted setups, set the key directly instead of the browser flow:

```bash
promptconduit config set --api-key="your-api-key"   # ~/.config/promptconduit/config.json
```

</details>

## Commands

```bash
# Install hooks for a tool
promptconduit install <tool>

# Uninstall hooks from a tool
promptconduit uninstall <tool>

# Show installation status
promptconduit status

# Test API connectivity
promptconduit test

# Generate skills locally (no account needed)
promptconduit skills generate --local [flags]

# Generate skills via platform (requires account)
promptconduit skills generate [flags]

# Pull your team's skills for this repo (every teammate's approved skills, merged)
# into .claude/skills/INDEX.md + .claude/skills/<name>/SKILL.md
promptconduit skills sync --org <team> [--repo <repo>]

# Sync transcripts (manual)
promptconduit sync [tool] [flags]

# Show version
promptconduit version

# Upgrade to the latest release
promptconduit upgrade

# Tail outbound HTTP traffic in real time (great for debugging hooks)
promptconduit watch
promptconduit watch --verbose    # also pretty-print request/response bodies
promptconduit watch --lines 20   # backfill the last 20 entries before going live

# Team AI spend, savings, budgets and client tags (add --json for agents)
promptconduit team [subcommand]

# Share a project's prompts and tool calls as one link (you preview it first)
promptconduit share

# Local memory of decisions, facts and lessons (cloud sync is opt-in)
promptconduit memory write|search|list|show|supersede|delete|sync
```

Every command has examples under `promptconduit <command> --help`.

### Scripting and global flags

These flags work on every command:

| Flag | Environment | Effect |
|------|-------------|--------|
| `--no-input` | `PROMPTCONDUIT_NO_INPUT=1` | Never prompt; fail with a hint naming the flag to pass instead |
| `--no-color` | `NO_COLOR=1` | No ANSI color (also off when output isn't a terminal or `TERM=dumb`) |
| `-q`, `--quiet` | `PROMPTCONDUIT_QUIET=1` | Hide update and telemetry notices, and tips |
| `--debug` | — | Print debug logging, such as each HTTP request, to stderr |
| `-v`, `--version` | — | Print the version |

Output goes to stdout and errors to stderr. The exit status is 0 on success and
1 on failure. `status` exits 1 when no AI tool has PromptConduit hooks installed:

```bash
promptconduit status >/dev/null || promptconduit install claude-code
promptconduit status --json | jq '.tools[] | select(.installed) | .tool'
```

Pass API keys on stdin rather than as a flag, which leaks into shell history
and the process list:

```bash
promptconduit config set --api-key-stdin < key.txt
promptconduit init --api-key-stdin --yes < key.txt
```

### Share how you built something

Some take-home exercises ask for your prompt history. `promptconduit share`
turns the project's Claude Code and Cursor sessions into one page: your
prompts, the replies and the tool calls.

```bash
cd my-take-home
promptconduit share                        # preview in your browser, then publish
promptconduit share --hide 4,9             # leave prompts out (the gap stays visible)
promptconduit share --redact "Acme Corp"   # mask a word everywhere
promptconduit share --out PROMPTS.md       # or a .html file: no upload, no account
promptconduit share list
promptconduit share revoke <link>          # take it down and delete the page
```

- It reads the transcripts the tools already keep, so it works for sessions
  from before you installed PromptConduit. Claude Code deletes transcripts
  after 30 days by default.
- The page is built on your machine. Access tokens, passwords, private keys,
  email addresses and your account name are masked; files that usually hold
  credentials, prompts typed in another folder and edits outside the project are
  left out. Tool output is left out unless you pass `--outputs`.
- No filter catches everything. The preview is the exact page a reader gets:
  read it before you say yes.
- Links are unlisted, not indexed, and expire after 90 days (`--expires 30d`,
  or `never`). Anyone who has the link can read the page.

Your agent can do it too: ask it to share your prompts. `share_preview`
builds a draft and opens it in your browser, and `share_publish`, marked
destructive so your client can ask first, uploads that draft.

### Team spend from your terminal (or your agent)

Everything on the web team page is also a command, so you can ask your
coding agent "what did we spend on AI this week, and are we over budget?"
and it can answer, and act, without anyone opening a dashboard. Every
subcommand takes `--json`.

```bash
promptconduit team                                   # teams you belong to
promptconduit team create "Acme Eng"                 # start a team (free up to 3 people)
promptconduit team invite dev@example.com            # prints an invite link
promptconduit team join <invite-link>                # accept an invite

promptconduit team spend --period 7d                 # totals + top members, repos, models
promptconduit team spend --by client --json          # one breakdown: member|repo|client|model|branch|pr|day
promptconduit team savings                           # cache savings, model mix, runaway sessions
promptconduit team export --by member -o spend.csv   # CSV: client|repo|member|pr|day

promptconduit team budgets                           # month-to-date and projected spend per budget
promptconduit team budgets set --org-wide --monthly 2000
promptconduit team budgets set --repo acme/api --monthly 500
promptconduit team budgets set --member dev@example.com --monthly 150
promptconduit team budgets rm <budget-id>

promptconduit team tag acme/api "Acme Corp"          # roll a repo's spend up to a client
promptconduit team tag acme/api --clear
```

If you belong to more than one team, pass `--org <id|slug|name>` or set
`PROMPTCONDUIT_ORG`. Budgets, tags and invites need an owner or admin.

### CI cost audit: what your GitHub Actions minutes cost

Agents push and merge far more often than people, and every push runs CI.
`ci audit` adds up a repo's GitHub Actions spend from GitHub's rate card,
flags the waste and matches each run to the agent session whose commit
triggered it. It runs entirely on your machine with your own GitHub token
(`GITHUB_TOKEN`, `GH_TOKEN`, or `gh auth token`), reads only Actions
metadata (runs and jobs: no logs, artifacts or code), and never writes to
the repo. No account needed.

```bash
promptconduit ci audit                       # this repo, last 30 days
promptconduit ci audit acme/api --since 2026-11-01 --until 2026-11-30
promptconduit ci audit --json -o audit.json  # for an agent or a spreadsheet
promptconduit ci sync --since 2026-11-01     # signed in: CI $ next to token $ for your team
```

The report shows the month's total; the waste it found with the $ next to
each fix (re-tests after merge, repo-wide bursts, per-PR push storms,
superseded runs a `concurrency` group would cancel, slow-job outliers, spike
days); the top PRs and workflows; and, from your local event log, CI $ next
to token $ per agent session. It is an estimate: each job is rounded up to
the minute like GitHub does, standard runners are free on public repos, and
your plan's included minutes are not subtracted.

### MCP server: ask your agent

The CLI includes a [Model Context Protocol](https://modelcontextprotocol.io)
server, so Claude Code, Cursor, Gemini CLI and Pi can answer cost questions
themselves: "what has this session cost?", "what did we spend on AI this
week?", "is any budget about to run over?". `promptconduit install` registers it
for those tools automatically (skip with `--no-mcp`).

```bash
promptconduit mcp install            # register with every tool PromptConduit is installed for
promptconduit mcp install cursor     # or name tools: claude-code, cursor, gemini-cli, pi
promptconduit mcp uninstall          # remove everywhere (and don't re-add after upgrades)
promptconduit mcp tools              # list what agents see
promptconduit mcp status --json      # where it is registered (machine-readable)
```

| Tool | Needs an account | What it does |
|------|------------------|--------------|
| `session_cost` | no | Cost of the current session (tokens, per-model USD) |
| `cost_history` | no | Daily cost on this machine |
| `cost_report` | no | Claude Code spend by day, model, repo, subagent and skill, what could cost less, and the most expensive prompts |
| `cost_report_page` | no | The same report saved as an HTML page with charts (writes one file on this machine) |
| `recent_sessions` | no | Recent sessions with their resume ids |
| `setup_status` | no | What's installed, signed in, local or syncing |
| `memory_search`, `memory_write` | no | Search and add to the [local memory](#memory-decisions-your-agents-remember) |
| `memory_proposals`, `memory_approve`, `memory_reject` | no | Review entries drafted from your sessions ([proposals](#proposals-memories-drafted-from-your-sessions)) |
| `share_preview` | no | Build a [share page](#share-how-you-built-something) on this machine to look at |
| `share_publish`, `share_list`, `share_revoke` | yes | Publish a previewed draft, list links, take one down |
| `team_spend`, `team_savings`, `team_budgets`, `team_export_csv`, `team_list` | yes | Team spend by member, repo, client, model, PR and day, savings levers, budgets, CSV |
| `team_set_budget`, `team_remove_budget`, `team_tag_repo`, `team_invite`, `team_create`, `team_join` | yes | Change team settings (marked as writes, so your agent asks first) |

The local tools read only files on your machine. The server also ships three
prompts that show up as slash commands in Claude Code: `spend_review`,
`budget_check` and `session_cost`.

To register it with another MCP client, point it at `promptconduit mcp` (stdio).
For Claude Code by hand: `claude mcp add --scope user promptconduit -- "$(which promptconduit)" mcp`.

### Memory: decisions your agents remember

A local store of short decisions, facts and lessons, so an agent can look up
what you already settled instead of asking again. It is local-first: entries
are Markdown files in `~/.promptconduit/memory/`, one per entry, and nothing
is sent over the network unless you turn on sync (below). Search is hybrid:
keyword ranking (BM25) merged with meaning from a small local embedding model,
so "who merges PRs" also finds entries that say it in other words. The model
(potion-base-8M, about 30 MB) downloads once on the first search into
`~/.promptconduit/models/`; after that search works offline. Without it,
search ranks by keywords. `memory embeddings off` keeps it keyword-only for
good; `--keyword` does it for one search.

```bash
promptconduit memory write --kind decision --scope acme-api "Merge your own PRs once CI is green."
promptconduit memory search "who merges PRs"          # best match first; add --json for scripts
promptconduit memory list --scope acme-api            # that project's entries plus portfolio-wide ones
promptconduit memory supersede <id> "Merges need a second reviewer."   # old entry drops out of search
promptconduit memory search --all "merge"             # include superseded entries
promptconduit memory search --keyword "merge"         # keywords only, no embedding model
promptconduit memory embeddings pull                  # download the search model now (status, on, off)
promptconduit memory show <id>
promptconduit memory delete <id>                      # erase the text, keep a tombstone
```

Each entry has an `id` (ULID), a `scope` (`portfolio` or a project name), a
`kind` (`decision`, `fact` or `lesson`), a `date`, an `updated_at`, an optional
`source` (URL or id), the ids it `supersedes`, and a `private` flag. Agents
reach the same store through the MCP tools `memory_search` and
`memory_write`, which return the same results as the CLI.

To keep something out of memory for good (an address, a key prefix), list it
in `~/.promptconduit/memory/.deny`, one pattern per line: plain text matches
case-insensitively, a line starting with `re:` is a regular expression, and
`#` starts a comment. `memory write` refuses any entry that matches.

#### Proposals: memories drafted from your sessions

You don't have to write every entry yourself. `memory propose` reads your
recent Claude Code transcripts on this machine and drafts the decisions, facts
and lessons worth keeping. Drafts wait for you; nothing is remembered until
you approve it.

```bash
promptconduit memory propose                  # this project's sessions from the last 14 days
promptconduit memory propose --since 30d --repo ''   # every project
promptconduit memory proposals                # what's waiting
promptconduit memory approve <id>             # save it (source = the session it came from)
promptconduit memory approve <id> --text "..." --scope acme-api   # edit as you save
promptconduit memory reject <id>              # drop it; the same idea isn't proposed again
```

Drafting uses your own AI, like `skills generate --local`: the Claude Code CLI
(your subscription) when it's installed, else `ANTHROPIC_API_KEY` or
`OPENAI_API_KEY`. It needs no PromptConduit account and uploads nothing.
Each transcript is read once (`--force` reads it again). Drafts that match
`.deny` or contain a street address are dropped. A draft that restates an
existing entry is flagged as a possible supersede: approving it replaces that
entry, and `--new` keeps both. Agents review the same queue with the MCP tools
`memory_proposals`, `memory_approve` and `memory_reject`, and the editor
extension's **Browse Memory** command lists them too.

**Sync (off by default).** To use the same memory on other machines and in
cloud agent sessions, keep a copy in your PromptConduit account:

```bash
promptconduit memory sync on       # turn it on and sync now (needs promptconduit login)
promptconduit memory sync          # push local changes, then pull the cloud's
promptconduit memory sync status
promptconduit memory sync off      # stop; the cloud copy stays
```

Local files stay the source of truth, and the newest change to an entry wins.
Entries marked `--private`, entries matching `.deny`, and anything that looks
like a street address are never uploaded. When sync is on, `promptconduit sync`
syncs memory too, and `memory_search` falls back to semantic search over the
cloud copy when nothing matches locally.

### Tail outbound traffic

`promptconduit watch` streams every HTTP request the CLI makes to the
platform — hook envelope sends, transcript syncs, insights queries,
skills traffic — to your terminal as it happens. Useful for answering
"is my hook actually sending anything when Claude Code fires?" without
spelunking the debug log.

Each request appears as a one-line summary by default:

```
15:30:42  POST  /v1/events/raw  3.2KB  → 200 (87ms)
```

Add `--verbose` to also see the pretty-printed JSON body underneath
each summary.

Implementation note: every request the CLI makes is mirrored to
`~/.config/promptconduit/outbound.ndjson` (mode `0600`). Authorization,
Cookie, and similar credential headers are redacted before write;
bodies are capped at 64KB per row and the file rotates to
`outbound.ndjson.1` when it crosses 50MB. Update-check traffic from
`internal/updater` uses a separate HTTP client and is **not** mirrored
— that traffic is predictable and noisy and isn't what `watch` is for.

### Sync Command

The `sync` command uploads conversation transcripts to the platform. With an API key, SessionEnd and Stop hooks upload that session's transcript automatically. `promptconduit sync` with no flags is the backfill for history that was never uploaded — local-only mode, or sessions from before you signed in.

```bash
# Sync all supported tools
promptconduit sync

# Sync only Claude Code transcripts
promptconduit sync claude-code

# Sync only Cursor transcripts
promptconduit sync cursor

# Preview what would be synced (no uploads)
promptconduit sync --dry-run

# Force re-sync already synced files
promptconduit sync --force

# Only sync transcripts newer than a date
promptconduit sync --since 2025-01-01

# Limit to N most recent transcripts
promptconduit sync --limit 10
```

**How it works:**
- Discovers JSONL transcript files from `~/.claude/projects/` and `~/.cursor/projects/*/agent-transcripts/` (parent sessions and subagents)
- Uploads each line as raw JSON via the public transcript sync API (`tool: "claude-code"` or `tool: "cursor"`)
- Tracks synced files in `~/.config/promptconduit/sync_state.json` to avoid duplicates
- Plan files from `~/.claude/plans/` ride along with Claude Code sync only
- Use `--dry-run` first to preview, then run without flags to sync

**Hooks vs Sync:**
- **Hooks** capture events in real-time during AI tool usage (automatic after installation)
- **Sync** uploads historical transcripts (must be run manually when needed)

### Local Skill Generation

Extract reusable skills from your AI coding transcripts — **no platform account required**. Uses your existing Claude Code subscription (or an API key) to analyze patterns and write skill files directly to `~/.claude/skills/`.

```bash
# Analyze all tools, write skills globally
promptconduit skills generate --local

# Analyze only Claude Code transcripts
promptconduit skills generate --local --tool claude-code

# Scope skills to current git repo
promptconduit skills generate --local --repo owner/repo

# Re-analyze previously seen transcripts
promptconduit skills generate --local --force

# Preview what would be generated
promptconduit skills generate --local --dry-run
```

**AI provider auto-detection** (in priority order):
1. `claude` CLI binary in PATH — uses your existing [Claude Code](https://claude.ai/code) / claude.ai Pro subscription
2. `ANTHROPIC_API_KEY` env var — direct Anthropic API access
3. `OPENAI_API_KEY` env var — OpenAI fallback (gpt-4o-mini)

**How it works:**
- Reads transcripts from Claude Code, OpenAI Codex CLI, GitHub Copilot and [Pi](#pi-experimental) (whichever are installed)
- Requires ≥ 5 new conversations to detect patterns (use `--force` to override)
- Writes `SKILL.md` files with YAML frontmatter to `~/.claude/skills/<name>/`, or the repo's `.claude/skills/<name>/` when run in one, and never overwrites one you edited
- `promptconduit skills uninstall <name>` removes a skill it wrote
- Tracks analyzed transcripts by SHA256 hash in `~/.config/promptconduit/local_skills_state.json`
- Skills appear immediately in Claude Code's `/` autocomplete

**Output example:**
```
Analyzing 47 local transcripts (global)...
  claude-code: 41 sessions
  pi: 6 sessions
Using Claude Code (claude CLI).

Detected 3 skills:

  /ci-monitor  (workflow, 90%)
    CI Monitor
    Check CI status and fix failures until green.
    → Written to: /Users/you/.claude/skills/ci-monitor/SKILL.md

3 skills written. Use them with /ci-monitor, etc.
```

## Free Tier — Local-Only Mode

Until you sign in, PromptConduit is local: every event is captured to a file on
your machine and **none of your event data is sent to the cloud**. If you sign
in (`promptconduit login`, free accounts included), your sessions sync: prompts,
replies, tool output and costs are uploaded to your account. Local-only mode
stops that. Without an account, the only automatic network calls are the update check, the public rate-card
refresh, and an anonymous daily usage ping you can turn off (see
[Anonymous usage ping](#anonymous-usage-ping)). MCP usage events are off
unless you turn them on (see [MCP usage events](#mcp-usage-events-opt-in)).

Local-only mode is the default whenever no API key is configured — installing
hooks and capturing events works with no account at all. You can also opt in
explicitly (useful if you have a key but want to stay local):

```bash
# Capture locally, never send — even if an API key is set
promptconduit config set --local-only=true

# Or enable it at install time
promptconduit install claude-code --local-only

# Or per-invocation via environment variable
PROMPTCONDUIT_LOCAL_ONLY=1 ...
```

`promptconduit status` shows whether you're in **Free (local-only)** or
**Cloud sync** mode. To enable cloud sync later, set an API key and turn
local-only off (`promptconduit config set --local-only=false`).

### The local event capture log (`events.jsonl`)

Every captured event is written — **before any network send** — to:

```
~/.promptconduit/events.jsonl
```

This file is the durable, send-independent record of your events. It is written
in **both** Free and Cloud modes (in Cloud mode the same envelope is then also
sent to the platform). Each line is exactly one event envelope — the same JSON
the CLI would POST to `/v1/events/raw`.

When it reaches 64 MB, the CLI renames it to `events-<UTC time>.jsonl` (the time
it was closed) in the same folder and starts a new `events.jsonl`. A tool that
reads the log directly should read those files too, in name order, before
`events.jsonl`. No record in a closed file is newer than the time in its name, so
you can skip the ones that are too old for you.

A line looks like this:

```json
{"envelope_version":"1.2","tool":"claude-code","hook_event":"UserPromptSubmit","captured_at":"2026-06-23T21:11:57Z","native_payload":{ ... },"enrichment":{ ... }}
```

This format is a stable contract for local tooling (e.g. an editor extension
that reads `events.jsonl` to show a live cost estimator). Secrets matching
well-known patterns (API keys, bearer tokens) are redacted before write; the
log keeps 30 days by default (see `promptconduit prune`). Disable all local logging — including
this file — with `PROMPTCONDUIT_EVENT_LOG=0` or
`promptconduit config set --disable-event-log=true`.

> Note: `events.jsonl` (raw events, captured before send) is distinct from
> `events.ndjson` (the send-outcome diagnostics log, written only when an event
> is actually sent).

## Cost status-bar extension (Cursor)

The CLI **bundles** the PromptConduit cost editor extension and sideloads it into
Cursor automatically when you install hooks:

```bash
promptconduit install cursor   # wires hooks AND installs the cost status-bar extension
```

The extension is embedded in the CLI binary (no marketplace, no separate
download) and installed via Cursor's `cursor --install-extension` CLI, so its
version is always locked to the CLI's cost-feed schema. It reads the same local
cost feed `promptconduit cost` produces and shows live request/session cost — and
the cost-reduction signals — right in the status bar.

- **Skip it:** `promptconduit install cursor --no-extension`
- **Cursor CLI not found?** The install step is skipped with a hint — open Cursor
  and run *“Shell Command: Install 'cursor' command in PATH”*, then re-run
  `promptconduit install cursor`. The hooks are installed either way.
- The extension source lives in
  [promptconduit/editor-extension](https://github.com/promptconduit/editor-extension);
  the bundled `.vsix` is refreshed with `make refresh-extension`.

## Configuration

The CLI supports multiple configuration methods with the following priority:

1. **Environment variables** (highest priority)
2. **Config file** (`~/.config/promptconduit/config.json`)
3. **Defaults** (lowest priority)

### Config File (Recommended)

The config file supports multiple environments, making it easy to switch between local development, staging, and production:

```bash
# Show current configuration
promptconduit config show

# Set API key for current environment (read from stdin, not a flag)
promptconduit config set --api-key-stdin < key.txt

# Set API URL (for local development)
promptconduit config set --api-url=http://localhost:8787

# Enable debug mode
promptconduit config set --debug-mode=true

# Show config file path
promptconduit config path
```

### Multi-Environment Setup

Create environments for local, dev, and prod:

```bash
# Create local environment
promptconduit config env add local \
  --api-key=sk_local_key \
  --api-url=http://localhost:8787 \
  --debug-mode

# Create dev environment
promptconduit config env add dev \
  --api-key=sk_dev_key \
  --api-url=https://dev-api.promptconduit.dev

# Create prod environment
promptconduit config env add prod \
  --api-key=sk_prod_key \
  --api-url=https://api.promptconduit.dev
```

### Switching Environments

```bash
# Switch environments
promptconduit config env use local
promptconduit config env use prod

# Shorthand alias
promptconduit config set-env local

# List all environments
promptconduit config env list

# Show current environment
promptconduit config show
```

**Important**: After switching environments, start a **new Claude Code session** for the hooks to pick up the new configuration. The `--continue` flag preserves the old environment.

### Environment Variables

Environment variables override config file settings:

| Variable | Required | Default | Description |
|----------|----------|---------|-------------|
| `PROMPTCONDUIT_API_KEY` | Yes | - | Your API key |
| `PROMPTCONDUIT_API_URL` | No | `https://api.promptconduit.dev` | API endpoint |
| `PROMPTCONDUIT_DEBUG` | No | `false` | Enable debug logging |
| `PROMPTCONDUIT_TIMEOUT` | No | `30` | HTTP timeout in seconds |
| `PROMPTCONDUIT_TOOL` | No | Auto-detect | Force specific adapter |
| `PROMPTCONDUIT_BATCH_UPLOAD` | No | on | `0`/`false` sends one request per event instead of [batching](#how-events-are-uploaded) |
| `PROMPTCONDUIT_TELEMETRY` | No | on | `0`/`false`/`off` disables the [anonymous usage ping](#anonymous-usage-ping) and [MCP usage events](#mcp-usage-events-opt-in); `1` turns MCP usage events on |
| `DO_NOT_TRACK` | No | unset | `1` disables the [anonymous usage ping](#anonymous-usage-ping) and [MCP usage events](#mcp-usage-events-opt-in) |
| `PC_CAMPAIGN` | No | unset | `<source>/<campaign>` to credit `login` / checkout to (see [Privacy & Security](#privacy--security)) |
| `PROMPTCONDUIT_NO_INPUT` | No | unset | `1` never prompts (same as `--no-input`) |
| `PROMPTCONDUIT_QUIET` | No | unset | `1` hides update and telemetry notices and tips (same as `--quiet`) |
| `PROMPTCONDUIT_NO_TIPS` | No | unset | `1` hides the occasional tip under `cost` output (shown at most weekly, never once you've used `team`) |
| `NO_COLOR` | No | unset | Any value disables color (same as `--no-color`) |

> **Warning**: If using multi-environment config, avoid setting `PROMPTCONDUIT_API_KEY` in your shell profile. The env var will override the config file's environment-specific key, which can cause mismatches (e.g., prod API key with local URL). Use the config file exclusively or env vars exclusively, but not both.

### Debug Mode

Enable debug mode to log hook activity:

```bash
# Via config
promptconduit config set --debug-mode=true

# Via environment variable
export PROMPTCONDUIT_DEBUG=1

# For one command, printed to stderr as well
promptconduit test --debug
```

Debug logs are written to the CLI log (`promptconduit logs --path` prints where;
usually `~/.config/promptconduit/logs/promptconduit.log`).

## Architecture

```
┌─────────────────────────────────────────────────────────────┐
│                     AI Coding Tools                          │
├─────────────┬─────────────────────┬─────────────────────────┤
│ Claude Code │       Cursor        │      Gemini CLI         │
└──────┬──────┴──────────┬──────────┴───────────┬─────────────┘
       │                 │                      │
       └─────────────────┼──────────────────────┘
                         ▼
              ┌─────────────────────┐
              │   promptconduit     │  ← Hook receives raw JSON
              │      hook           │    from stdin
              └──────────┬──────────┘
                         │
              ┌──────────▼──────────┐
              │   Raw Envelope      │  ← Wraps event with
              │   + Git Context     │    metadata & repo state
              └──────────┬──────────┘
                         │
              ┌──────────▼──────────┐
              │   Upload spool      │  ← Appended locally; hook
              │  (spool-*.jsonl)    │    returns immediately
              └──────────┬──────────┘
                         │
              ┌──────────▼──────────┐
              │  Batch flusher      │  ← Detached; POSTs up to 100
              │  (subprocess)       │    events per request to
              └──────────┬──────────┘    /v1/events/raw/batch
                         │
              ┌──────────▼──────────┐
              │  PromptConduit API  │  ← Server-side adapters
              │  (normalization)    │    transform to canonical
              └─────────────────────┘
```

### Key Design Principles

- **Thin client**: The CLI wraps raw events in an envelope — all normalization happens server-side
- **Never blocks tools**: Hook always returns immediately with success
- **Batched, async sending**: Events are spooled locally and sent in groups by a detached subprocess (see [How events are uploaded](#how-events-are-uploaded))
- **Rich context**: Captures git state (branch, commit, dirty files, etc.)
- **Attachment extraction**: Parses transcripts to extract images and documents
- **Multipart uploads**: Attachments sent efficiently via multipart form data
- **Graceful degradation**: Unknown events are silently skipped

### How events are uploaded

Every hook invocation is its own short-lived process, and an active session
fires one per tool call. Rather than making one HTTP request per event, the
hook appends the envelope to a local upload spool,
`~/.promptconduit/spool-<target>.jsonl` (one file per API URL), and returns.
A detached `promptconduit hook --flush-spool` process sends the spool to
`POST /v1/events/raw/batch`, up to 100 events (about 900 KB) per request:

- **When**: once 20 events are waiting or the oldest is 5 seconds old, and
  right away at the end of a turn or session (Claude Code `Stop` /
  `StopFailure` / `SessionEnd`, Cursor `stop` / `sessionEnd`).
  `promptconduit status`, `promptconduit events flush` and `promptconduit sync`
  also send anything waiting.
- **One flusher at a time**: a lock file serializes flushers; a lock left by a
  killed flusher is broken after 2 minutes.
- **Nothing lost**: entries leave the spool only after the server accepted or
  permanently rejected them. Network errors, 401/403, 408, 429 and 5xx keep them
  for the next flush (with exponential backoff up to 5 minutes). A crash
  mid-flush can resend a batch; the server ignores duplicate event IDs.
- **Older servers**: if the batch endpoint answers 404 or 405, the flusher sends
  each event to `/v1/events/raw` instead and remembers that for an hour.
- **Exceptions**: events with image/document attachments go straight to
  `/v1/events/raw` as multipart. With the event log disabled
  (`disable_event_log`) nothing can be written under `~/.promptconduit`, so
  events are sent one per request.

To go back to one request per event:

```bash
promptconduit config set --batch-upload=false   # or PROMPTCONDUIT_BATCH_UPLOAD=0
```

`promptconduit status` shows how many events are waiting and how the last
flush went (`status --json` has it under `event_log.upload`).

## Wire format

The CLI is intentionally thin: it forwards each AI tool's raw hook event
untouched in `native_payload`, plus an `enrichment` block of locally
computed context (git, host, correlation IDs). The platform's server-side
adapters do the categorization and normalization. That keeps the CLI
small and lets the platform evolve event taxonomy without forcing CLI
upgrades.

The envelope is currently at version `1.2`:

```json
{
  "envelope_version": "1.2",
  "cli_version": "v0.5.0",
  "tool": "claude-code",
  "hook_event": "UserPromptSubmit",
  "captured_at": "2026-05-16T13:04:11Z",
  "native_payload": {
    "session_id": "abc123",
    "hook_event_name": "UserPromptSubmit",
    "prompt": "Refactor the auth module",
    "cwd": "/Users/me/my-project"
  },
  "enrichment": {
    "git": {
      "repo_name": "my-project",
      "branch": "main",
      "commit_hash": "abc123",
      "is_dirty": true,
      "remote_url": "git@github.com:me/my-project.git"
    },
    "source": "github",
    "correlation": {
      "trace_id": "151a9441671718243f44d5b0fa183894",
      "span_id": "143855046e61e7f8"
    },
    "host": "my-laptop",
    "os": "darwin",
    "arch": "arm64"
  }
}
```

Field reference:

| Field | Description |
| --- | --- |
| `envelope_version` | Schema version. Currently `1.2`. |
| `cli_version` | Version of `promptconduit` that produced the event. |
| `tool` | `claude-code`, `cursor`, `gemini-cli`, `codex`, `copilot`, `grok`, or `unknown`. |
| `hook_event` | The tool's native hook event name (e.g. `UserPromptSubmit`, `preToolUse`). Not canonicalized — that happens server-side. |
| `captured_at` | ISO 8601 timestamp at the moment the hook fired. |
| `native_payload` | Raw JSON the tool wrote to the hook's stdin. Pass-through. |
| `enrichment.git` | Repo metadata derived from `cwd` (branch, dirty state, commit hash, remote). Omitted when not in a git repo. |
| `enrichment.source` | Git provider derived from the remote URL (`github`, `gitlab`, `bitbucket`, `azure`). |
| `enrichment.correlation` | W3C Trace Context-compatible IDs so events stitch into a single trace. `trace_id` is stable per session; `span_id` is unique per event. |
| `enrichment.host`, `os`, `arch` | Machine identity, runtime GOOS, runtime GOARCH. |
| `attachments` | When present: array of `{attachment_id, filename, content_type, size_bytes, type}`. Binary data is sent as a separate multipart field. |

Image and document bytes ride alongside the envelope as multipart parts
on the same `/v1/events/raw` request — never embedded as base64 in the
JSON.

### Headless Mode (claude -p)

PromptConduit hooks work in Claude Code's headless/print mode (`claude -p "..."`) without any changes. Hooks fire and capture events identically in both interactive and non-interactive sessions.

**`--bare` mode limitation:** When running `claude --bare -p "..."`, Claude Code skips auto-discovery of hooks and settings, so PromptConduit hooks will not fire. To capture events in bare mode, explicitly pass your settings file:

```bash
claude --bare -p "your prompt" --settings ~/.claude/settings.json
```

Note: `--bare` is expected to become the default for `-p` in a future Claude Code release. The `--settings` workaround ensures capture until that changes.

## Development

### Prerequisites

- Go 1.21+
- Git

### Building

```bash
# Build binary
make build

# Run tests
make test

# Build for all platforms
make build-all

# Create snapshot release
make snapshot
```

### Project Structure

```
.
├── cmd/                    # CLI commands
│   ├── root.go             # Root command + background update-check wiring
│   ├── install.go          # Install hooks for AI tools (5 tools)
│   ├── uninstall.go        # Remove hooks
│   ├── status.go           # Show installation status
│   ├── test.go             # Test API connectivity
│   ├── hook.go             # Hook entry point (receives raw events)
│   ├── config.go           # Config management
│   ├── sync.go             # Manual transcript sync
│   ├── upgrade.go          # `promptconduit upgrade` (self-replace)
│   ├── watch.go            # `promptconduit watch` (tail outbound traffic)
│   ├── insights.go         # Personal usage insights
│   ├── team.go             # Team spend, savings, budgets, client tags, invites
│   ├── mcp*.go             # MCP server command, tools/prompts, agent registration
│   ├── skills.go           # Skill detection (platform)
│   ├── skills_local.go     # Skill detection (local, no account)
│   ├── correlation.go      # W3C trace_id/span_id helpers
│   └── debug.go            # Internal debugging commands
├── internal/
│   ├── envelope/           # Raw event envelope types (v1.2)
│   ├── client/             # HTTP client with multipart upload
│   ├── correlation/        # W3C trace_id/span_id generation + persistence
│   ├── git/                # Git context extraction
│   ├── outbound/           # http.RoundTripper that mirrors outbound traffic
│   │                       # to outbound.ndjson (drives `watch`)
│   ├── sync/               # Transcript sync and parsing
│   │   ├── claudecode.go   # Claude Code transcript parser
│   │   ├── state.go        # Sync state management
│   │   └── types.go        # Parser interface and types
│   ├── transcript/         # Transcript parsing & attachment extraction
│   └── updater/            # GitHub-release version check + atomic self-replace
├── scripts/
│   └── install.sh          # Curl installer
├── .goreleaser.yaml        # Release configuration
├── Makefile                # Build commands
└── go.mod                  # Go module
```

## Privacy & Security

- **Open Source**: Full transparency on what data is captured
- **What's captured**: each hook event as the AI tool sent it, which can include
  your prompts, the replies, tool inputs and tool output, plus git context and
  cost
- **What's uploaded**: nothing until you sign in. Then those events and your
  Claude Code and Pi session transcripts go to your account; Cursor transcripts
  go only when you run `promptconduit sync`. Common secret formats are masked and
  images in tool results are left out. Files you attach to a Claude Code prompt
  are uploaded as they are
- **Secure**: HTTPS with API key authentication
- **Non-blocking**: Never interferes with your workflow
- **Free / local-only tier**: With no API key (or `--local-only`), events are
  captured to `~/.promptconduit/events.jsonl` and **nothing is sent to the
  cloud**. See [Free Tier — Local-Only Mode](#free-tier--local-only-mode).
- **Local event capture log**: Every event is written to
  `~/.promptconduit/events.jsonl` (mode `0644`) before any send, with secrets
  redacted; kept 30 days by default. Disable with `PROMPTCONDUIT_EVENT_LOG=0`.
- **Local outbound mirror**: Every HTTP request the CLI makes is also
  written to `~/.config/promptconduit/outbound.ndjson` (mode `0600`,
  owner-only) so you can tail it with `promptconduit watch`.
  Authorization, Cookie, and any header matching `token` / `secret` /
  `key` is redacted to `***` before write. Bodies are capped at 64KB
  per row; the file rotates to `outbound.ndjson.1` at 50MB.
- **Background self-upgrade**: A once-per-24h GitHub releases check
  fetches `/repos/promptconduit/cli/releases/latest` (no auth, no
  payload uploaded). Disable with
  `promptconduit config set --disable-auto-update=true` or
  `PROMPTCONDUIT_AUTO_UPDATE=0`.
- **Anonymous usage ping**: see [below](#anonymous-usage-ping).
- **MCP usage events**: off unless you turn them on; see [below](#mcp-usage-events-opt-in).
- **Shared pages**: `promptconduit share` uploads one page, only after you
  have previewed it and said yes; `share revoke` deletes it. Drafts stay in
  `~/.promptconduit/shares/` (mode `0600`) for a week. See
  [Share how you built something](#share-how-you-built-something).
- **Install campaign**: if you copied the install command from a
  promptconduit.dev visit that came from a campaign link, the command carries
  `PC_CAMPAIGN=<source>/<campaign>` and the installer saves it to
  `~/.config/promptconduit/campaign`. For 30 days `promptconduit login` adds
  it to the sign-in page URL as `utm_source` / `utm_campaign`, and
  `team billing checkout` passes it with the checkout, so the sign-up is
  credited to that link. Nothing else is sent, and without a campaign nothing
  is saved or added. Delete the file to drop it.

### Anonymous usage ping

To count active installs, the CLI sends **one anonymous ping per day** to
`POST /v1/ping` on the configured API URL (`https://api.promptconduit.dev` by
default). This is the complete payload:

| Field | Example | What it is |
|-------|---------|------------|
| `install_id` | `3f2b8c1e-…` | Random UUID generated on your machine (stored in `~/.config/promptconduit/telemetry.json`) |
| `cli_version` | `0.28.0` | CLI version |
| `os`, `arch` | `darwin`, `arm64` | Operating system and CPU architecture |
| `tools` | `["claude-code","cursor"]` | Which AI tools have PromptConduit hooks installed |
| `extension_version` | `0.23.0` | Installed cost extension version, if any |
| `logged_in` | `false` | Whether an API key is configured |

It never includes your name, email, file paths, repository or branch names,
prompts, or costs, and the server does not store your IP address with it. The
request is mirrored to `outbound.ndjson` like every other request, so
`promptconduit watch` shows it.

- **Notice first.** Nothing is sent until an interactive command has printed a
  one-time notice. Hooks never print, and never send before that.
- **Never blocks.** The send runs in a detached background process.
- **Opt out** with any of:
  `promptconduit config set --disable-telemetry=true`, `DO_NOT_TRACK=1`, or
  `PROMPTCONDUIT_TELEMETRY=0`. It is also off when `CI` is set, and only
  tagged release builds send it (local `make` and snapshot builds never do).
  If `config.json` can't be parsed, the ping stays off rather than guessing.
  `promptconduit config show` reports the current state.

### MCP usage events (opt-in)

**Off by default.** If you turn them on, `promptconduit mcp` (the MCP server
your agents start) tells us which agent app uses it and which tools it calls,
so we know which tools are worth improving. Nothing is sent until you run:

```bash
promptconduit telemetry on       # or set PROMPTCONDUIT_TELEMETRY=1
promptconduit telemetry status   # what's on, and where it goes
promptconduit telemetry off      # turns off these events and the daily ping
promptconduit telemetry reset    # new random install ids
```

The CLI never asks you to turn them on, and an agent's tool call can't turn
them on. `promptconduit mcp --offline`, `PROMPTCONDUIT_TELEMETRY=0`,
`DO_NOT_TRACK=1` and `CI` always turn them off, as does
`promptconduit config set --disable-telemetry=true`.

When on, batches go to `POST /v1/mcp-events` on the configured API URL. This
is the complete payload:

| Field | Example | What it is |
|-------|---------|------------|
| `v` | `1` | Payload version |
| `install_id` | `9c1d…` (32 hex) | Random id made on your machine, separate from the daily ping's |
| `version` | `0.40.0` | CLI version |
| `os` | `macos` | `macos`, `linux`, `windows` or `other` |
| `client`, `client_version` | `claude-code`, `2.1.0` | The agent app's name and version from MCP `initialize` (`[a-z0-9._+-]` only, else `other`) |
| `events[].event` | `mcp_tool_called` | `mcp_session_start` or `mcp_tool_called` |
| `events[].tool` | `team_spend` | Which tool was called |
| `events[].error` | `true` | Present when the call failed |
| `events[].latency` | `lt1s` | `lt1s`, `1-10s` or `10s+` |

It never includes costs or token counts, prompts, session or transcript
content, file paths, repository, branch or file names, model names, team or
account names, or tool arguments and results. Events are sent in batches (20
events, every 5 minutes, or when the session ends) in the background with a
3-second timeout, so a tool call never waits on them, and failures are
dropped. Each request is mirrored to `outbound.ndjson`, so
`promptconduit watch` shows exactly what was sent.

## License

[MIT](LICENSE) - Copyright (c) 2026 PromptConduit

## Links

- [PromptConduit Website](https://promptconduit.dev)
- [Documentation](https://promptconduit.dev/docs)
- [Use PromptConduit in Claude Code and Cursor](docs/claude-code-and-cursor.md)
- [Issue Tracker](https://github.com/promptconduit/cli/issues)
