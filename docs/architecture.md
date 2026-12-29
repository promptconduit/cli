# CLI architecture reference

Moved out of CLAUDE.md to keep it short.

## Event envelope v2 + enrichments

Every hook event becomes ONE payload shape (`internal/envelope`): the line
appended to `~/.promptconduit/events.jsonl` at capture time is byte-identical
to what's POSTed to `/v1/events/raw` and stored in the platform bucket.

```jsonc
{
  "schema": 2, "event_id": "…", "session_id": "…", "prompt_id": "…",
  "tool": "claude-code", "hook_event": "PostToolUse", "captured_at": "…",
  "cli_version": "…",
  "raw_event": { /* native hook payload; base64 images replaced by type, size and hash */ },
  "enrichments": { "env": {…}, "trace": {…}, "vcs": {…}, "prompt": {…}, "cost": {…},
                   "tools": {…}, "diff": {…}, "subagent": {…}, "turn": {…}, "permission": {…} }
}
```

Well-known slugs: `env` (host/os/os_version/arch/cwd, every event) · `trace`
(W3C correlation, every event) · `vcs` (normalized provider/repo/branch/PR,
git repos; tool-level events reuse a ≤5s per-cwd snapshot, see `vcsctx.go`) · `prompt` (count/shape, UserPromptSubmit) · `cost` (priced
requests, Stop / cursor stop) · `tools` (normalized tool-call list,
PostToolUse/Failure/Batch) · `diff` (working-tree shortstat vs HEAD,
Stop/SessionEnd / cursor stop+sessionEnd) · `subagent` (Start/Stop join with duration + per-agent
tokens/USD from the agent transcript, SubagentStart/Stop) · `turn`
(prompt→Stop wall-clock, Stop/StopFailure / cursor stop) · `permission`
(requested/denied + tool name, PermissionRequest/Denied) · `transcript`
(`{saved:false, path, warning}`, Claude Code Stop, present ONLY when the
transcript file is missing). `prompt` also
carries `is_interrupt` (turn-open rule computed at the source).

**Sessions without a transcript.** Claude Code saves no transcript when a
session inherits `CLAUDE_CODE_CHILD_SESSION` ("Transcript saving is off").
Hooks still fire, but cost, cost history and sync read the transcript, so
that session's spend would go missing silently. On every Claude Code Stop the
hook checks `transcript_path` (`internal/transcriptcheck`): a missing file is
recorded under `~/.config/promptconduit/transcript-missing/<session>.json`
(cleared if the file appears, pruned after 7 days), logged once at error
level, and carried on the event as the `transcript` slug. `promptconduit
status` (and `status --json`) and the `setup_status` MCP tool then warn and
name the fix: restart with `CLAUDE_CODE_FORCE_SESSION_PERSISTENCE=1`.

**Adding an enrichment** = one new file in `internal/enrich/` implementing
`Enricher` (Slug/Applies/Enrich) plus `Register()` in its `init()`. Rules:
JSON-serializable payload; failure/panic drops the slug, never the event
(except `cost` on a Claude Code Stop, which carries `{"error": ...}`); keep
the hook fast — anything slow (network) must be disk-cached and refreshed by a
detached subprocess (see `vcscache.go` / `cmd/vcsrefresh.go` for the pattern).
Readers (editor extension, platform) ignore unknown slugs, so a new slug needs
no coordinated release. The v2 envelope + slug shapes are mirrored in
`platform/app/api/src/types/envelope.ts` and `editor-extension/src/envelope.ts`
— additive-only after v2.

The cost enrichment (`enrich/cost.go`) replaced the old `cost watch --json`
feed: Claude Code Stop events price the transcript lines appended since the
last Stop (per-session offset state under `~/.config/promptconduit/enrich/`),
Cursor stop/afterAgentResponse events price their own payload. The editor
extension reads it from events.jsonl.

Every request in a Claude Code transcript lands in exactly one event's
`cost.requests`:
- The offset advances only over complete, newline-terminated lines, so a line
  still being written waits for the next read.
- One event lists every new request, with no cap.
- Interactive Claude Code flushes the turn's last assistant line a moment after
  Stop fires, so Stop waits (at most 2s) until the transcript holds the payload's
  `last_assistant_message`.
- SessionEnd prices anything that still arrived after the last Stop.

A Stop always carries the slug: an empty `requests` list for a turn with no API
request, or `error` naming why it couldn't price (no transcript saved, state
lock busy, pricing failed or timed out). Summing `cost.totals.usd` over a
session's events (plus SubagentStop `subagent` totals) equals
`promptconduit cost session --session <id>`, which prices one session by id from
its transcript in any project folder, optionally limited to `--from/--to`.

## Auto-update

`promptconduit` checks GitHub Releases once every 24h on top-level commands
(skipped for `hook` to keep per-event latency tiny, and `upgrade` which
checks itself). When a newer version is found, it prints a one-line notice
and — unless `disable_auto_update` is set in config or
`PROMPTCONDUIT_AUTO_UPDATE=0` is set in the environment — spawns a detached
`promptconduit upgrade` subprocess that atomically replaces the binary. The
running process keeps its inode and finishes unaffected; the next invocation
runs the new build.

```bash
promptconduit upgrade           # explicit upgrade
promptconduit upgrade --check   # check-only
promptconduit config set --disable-auto-update=true   # opt out
```

Cache file: `~/.config/promptconduit/update.json`.

## Sync Command (Manual Only)

The `sync` command manually uploads AI assistant conversation transcripts to the platform. **There is no automatic sync** - you must run this command when you want to upload transcripts.

```bash
promptconduit sync              # Sync all supported tools (claude-code then cursor)
promptconduit sync claude-code  # Sync only Claude Code
promptconduit sync cursor       # Sync only Cursor
promptconduit sync --dry-run    # Preview what would be synced
promptconduit sync --force      # Re-sync already synced files
promptconduit sync --since 2025-01-01  # Filter by date
promptconduit sync --limit 10   # Sync only N most recent
```

### How Sync Works

1. Discovers transcript files from `~/.claude/projects/**/*.jsonl` and
   `~/.cursor/projects/**/agent-transcripts/**/*.jsonl`. Workflow journals
   (`<session>/subagents/workflows/<wf_id>/journal.jsonl`) are skipped: they
   are the workflow runner's log, and each agent has its own transcript
2. Parses each file, keeping every JSONL line as `RawJSON` for server-side
   categorization (`tool` is `claude-code` or `cursor`)
3. Calculates SHA256 hash to detect changes
4. Uploads via the public transcript sync API (`POST /v1/transcripts/sync/raw`,
   plus the chunked path for large files)
5. Tracks synced files in `~/.config/promptconduit/sync_state.json`
6. Rides along plan files from `~/.claude/plans/*.md` via `POST /v1/plans/sync`
   (Claude Code only), associating each plan to its session by finding the plan
   path inside a transcript (`internal/sync/plans.go`)

### Hooks vs Sync

- **Hooks** capture events in **real-time** during AI tool usage (no manual action needed)
- **Sync** uploads **historical transcripts** (must be run manually)

## Bundled cost editor extension

`internal/extension/` embeds the PromptConduit cost extension
(`embedded/promptconduit-cost.vsix`, built from the separate
`promptconduit/editor-extension` repo) into the CLI binary via `go:embed`.
`promptconduit install cursor` sideloads it with `cursor --install-extension`
(best-effort; `--no-extension` to skip). No marketplace/tokens — the extension version is
locked to the CLI's cost-feed schema, which is why it's distributed this way.

Refresh the bundled `.vsix` after the extension changes:
```bash
make refresh-extension                       # uses ../editor-extension by default
make refresh-extension EXTENSION_DIR=/path   # or point at a checkout
```
The `.vsix` lives in `internal/extension/embedded/` (deliberately NOT a `dist/` dir, which the
repo `.gitignore` excludes) and is a committed build artifact that `go:embed` requires.

Instead of refreshing locally, the **Refresh bundled extension** workflow
(`.github/workflows/refresh-extension.yml`) rebuilds the `.vsix` from `editor-extension` main and
opens a PR when the extension **version** changed — run it from the Actions tab
(`workflow_dispatch`), weekly via schedule, or via a `repository_dispatch` from the extension repo.
Detection is version-based (not a byte diff) because `vsce package` output isn't deterministic, so
**bump the extension's `package.json` version whenever you change it**. (Opening the PR needs the
repo's "Allow GitHub Actions to create and approve pull requests" setting.)

After a successful post-upgrade reconcile, the CLI writes an update marker
(`internal/extension/marker.go` → `~/.promptconduit/extension-update.json`) recording the newly
installed version. The running extension watches that file and, when it names a newer version than
the one it's running, offers a one-click **Reload Window** — a reload (not a restart) so the editor's
pty host survives and terminals running Claude Code keep their sessions. Keep the JSON field names in
sync with `editor-extension/src/updatePrompt.ts`.

## Live session graph (`promptconduit graph`)

`promptconduit graph` serves a live, "breathing" Session Graph in the browser —
one AI coding session as a tree of session → turns → subagents, updating in
place as your agent works. Free-tier and editor-independent: it reads
`~/.promptconduit/events.jsonl` locally, nothing is sent anywhere.

**Decoupled by design — the graph LOGIC lives in exactly one place.** The
rendering + state-building code is the editor-extension's *portable* TypeScript
core (`src/graphPanel/sessionTree.ts` + `webview/graphPanel/{render,mount,…}` —
zero vscode imports). Both the editor extension and this CLI consume it; neither
owns it. `internal/graph/` is a thin **tail-and-serve** shell:

- `internal/graph/server.go` — one `http.Server`: `GET /` serves the embedded
  page, `GET /api/events?after=<n>&limit=<m>` returns new raw envelope lines.
- `internal/graph/hub.go` — tails the event log once (`eventlog.Follow`) into an
  in-memory ring; the browser polls `/api/events` and builds the graph itself.
- `internal/graph/ui/graph.html` — the embedded page (`go:embed`), a
  self-contained build of the portable core. Committed artifact (like the
  `.vsix`); **not** in `dist/` (which `.gitignore` excludes).

Refresh the embedded page after the graph's TypeScript changes:
```bash
make refresh-graph                       # uses ../editor-extension by default
make refresh-graph EXTENSION_DIR=/path   # or point at a checkout
```
esbuild output is deterministic, so the **Refresh graph bundle** workflow
(`.github/workflows/refresh-graph.yml`) byte-diffs the rebuilt page and opens a
PR when it changed — no version bookkeeping needed (unlike the `.vsix` refresh).

## Agent surfaces: `team` and the MCP server (`promptconduit mcp`)

The product is meant to be usable without the dashboard. `promptconduit team`
(`cmd/team.go`) covers the web team page (spend, savings, budgets, client tags,
CSV, create/invite/join) with `--json` everywhere. `promptconduit mcp` serves
the same data plus local cost/sessions as MCP tools and prompts over stdio.

`promptconduit memory` (`cmd/memory.go`, store in `internal/memory/`) is a
local memory of decisions, facts and lessons: one Markdown file per entry in
`~/.promptconduit/memory/`, no network. Search is hybrid: BM25 keyword
ranking plus cosine similarity from a static embedding model
(`internal/memory/embed`, pure Go, Model2Vec format: WordPiece tokens,
mean-pooled vectors), merged by reciprocal rank fusion. The model
(potion-base-8M, ~30 MB) is not embedded in the binary: it downloads once
into `~/.promptconduit/models/` from a pinned revision with SHA-256 checks
(lazily on the first CLI search, in the background of a running MCP server,
or `memory embeddings pull`), and reads only the token rows a text needs.
Entry vectors are cached in `memory/.vectors.json` keyed by id and
`updated_at`; writes fill it, searches fill gaps. Without the model, or with
`memory embeddings off`, search is BM25 only. The SessionStart hook never
loads the model: it ranks by keyword relevance to the repo's name and README. The MCP tools
`memory_search` / `memory_write` call the same store functions. Entries are
shaped for a later sync without migration: ULID ids, `updated_at` on every
change, `supersedes` lists instead of edits, and tombstones (`deleted: true`)
for deletes. `.deny` in that folder lists patterns `write` refuses.

`promptconduit memory sync` (`cmd/memory_sync.go`, engine in
`internal/memory/sync.go`) keeps a copy in the user's account through
`POST /v1/memory` (upsert by id), `GET /v1/memory?since=<cursor>` (pull) and
`GET /v1/memory/search` (semantic + keyword). It is off until
`memory sync on`; the switch, the pull cursor and what was last pushed live in
`.sync.json` in the store folder, per API URL. Push first, then pull; the
newest `updated_at` wins and `supersedes` travels with the entry. Private
entries, `.deny` matches and street-address lines are never uploaded (the API
refuses them too), and a pulled entry never replaces a private local one.
When on, `promptconduit sync` runs it afterwards (the automatic per-session
sync at most every 5 minutes), and MCP `memory_search` asks the cloud copy
when nothing matches locally.

- `internal/mcp/` is a hand-rolled MCP server (JSON-RPC 2.0, newline-delimited;
  protocol 2025-06-18 with 2025-03-26 / 2024-11-05 fallback). The official Go
  SDK needs a newer Go than this module's 1.21.
- **stdout is protocol only.** `mcp` is in `skipUpdateCheckFor`, so it never
  shows update or telemetry banners. Diagnostics go to stderr (`PROMPTCONDUIT_DEBUG`).
- Tools (`cmd/mcp_tools.go`) reuse the CLI's code paths (`latestSessionCost`,
  `loadCostHistory`, `sessions.ReadRecent`, the team client), so the agent and
  the terminal agree. Every tool sets annotations: writes are not read-only,
  and `team_remove_budget` is destructive.
- Registration (`cmd/mcp_register.go`): Claude Code goes through
  `claude mcp add --scope user`. We never write `~/.claude.json` (Claude Code
  owns it); we only read it to detect registration. Cursor
  (`~/.cursor/mcp.json`), Gemini (`~/.gemini/settings.json`) and Pi
  (`~/.pi/agent/mcp.json`) get a merge of
  `mcpServers.promptconduit`. `install` registers, and `uninstall` removes.
  After a CLI upgrade, `reconcileMCP` registers once for tools whose hooks are
  installed, unless the user opted out (`mcp uninstall` / `install --no-mcp`
  set `disabled` in `~/.config/promptconduit/mcp.json`).

## Pi (experimental)

Pi has no shell hooks. `cmd/pi.go` writes one
extension file (`cmd/pi_extension.ts`, embedded) that runs
`promptconduit memory context` before the session's first prompt and adds the
result as a hidden message. It never blocks Pi for more than 3 seconds and
swallows every error.

The same file is also a Pi package: `package.json` at the repo root points Pi
at `cmd/pi_extension.ts` and `internal/agentskill/SKILL.md`, so `pi install
git:github.com/promptconduit/cli` loads them from the clone. Loaded that way,
the binary placeholder is unfilled: the extension looks for `promptconduit` on
PATH and registers the MCP server itself. Copies loaded side by side agree
through a `globalThis` entry on which one adds memory to a session.
`scripts/pi-package.sh` stages the npm package (`pi-promptconduit`), and
`.github/workflows/pi-package.yml` publishes it when `version` in
`package.json` changes. The package has its own version, not the CLI's.

Cost is read, never captured: `internal/cost/pi.go` parses Pi's session files
when a report runs, and `openCostLog` appends the result to the event log
stream in memory as `tool: "pi"` lines, so each report counts Pi with the code
it already has. `events.jsonl` isn't written. Requests
are keyed by Pi's entry id and timestamp, which `/fork` and `/clone` copy
unchanged, so copied usage counts once. The fixtures in
`internal/cost/testdata/pi` are recorded sessions with Pi's own totals.

Cloud sync reads the same files (`cmd/pi_sync.go`, `internal/sync/pi_upload.go`).
When Pi settles or quits, the extension starts a detached
`promptconduit sync pi --file <session> --auto`, which exits at once unless
`ShouldSend()`, and is debounced like every auto-sync. `sync pi` runs the same
code over the history. It builds one `UserPromptSubmit` envelope per prompt and
one `Stop` with a `cost` slug per request, sends them in batches past the spool,
then uploads the transcript. An event's id is a hash of the entry's id and
timestamp, so the server ignores one it has, whichever way it came. An entry
belongs to the oldest session holding it. A session is marked synced only when
all of it was delivered. Events older than an hour name the repo but no branch
or PR, because the folder may have moved on since.

Local skill detection reads the same files through `internal/sync/pi.go`. It
reads them together, oldest session first, and gives each entry to the first
session holding it, so copied history never looks like repeated work.

Skills have one real file, `.claude/skills/<name>/SKILL.md`. Pi doesn't read
that folder, so `cmd/skills_files.go` links `.agents/skills/<name>` to it. Pi
compares real paths, so a link raises no name collision where a copy would.
Files and links are recorded in `skills-installed.json`; uninstall, retire,
delete and a team bundle that drops a skill all go through `removeSkillFiles`,
which keeps a `SKILL.md` edited since install.

## Key Design Decisions

- **Server-side adapters**: The CLI sends raw events; all transformation happens in platform adapters
- **Config file over env vars**: Prefer `~/.config/promptconduit/config.json` for multi-environment setups
- **Async, batched sending**: the hook appends each envelope to a per-target
  upload spool (`eventlog.AppendSpool` → `~/.promptconduit/spool-<hash>.jsonl`)
  and a detached `hook --flush-spool` process ships it to
  `POST /v1/events/raw/batch` (≤100 events / ~900 KB per request) once it's due
  (20 events or 5s old) or at Stop/SessionEnd (`internal/client/batch.go`,
  `internal/eventlog/spool.go`). Entries are removed only after accept/permanent
  reject; 404/405 falls back to `/v1/events/raw` for 1h (state in
  `.spool-<hash>.state.json`). Attachments keep the multipart single path;
  `batch_upload=false` / `PROMPTCONDUIT_BATCH_UPLOAD=0` or a disabled event log
  restore the legacy per-event detached sender.
- **Capture is decoupled from sending**: `processHookEvent` always builds the
  envelope and writes it to the local capture log (`eventlog.RecordCapture` →
  `~/.promptconduit/events.jsonl`) *before* deciding whether to send. The single
  send gate is `cfg.ShouldSend()` (`internal/client/config.go`) = API key set
  AND not local-only. This is what makes the Free tier work.

## Free / local-only tier

The **Free tier** is enforced entirely client-side: when `cfg.ShouldSend()` is
false — i.e. no API key, or `local_only` is set (config `local_only`, flag
`--local-only`, or `PROMPTCONDUIT_LOCAL_ONLY=1`) — events are captured to
`~/.promptconduit/events.jsonl` and **never POSTed**. No platform change is
required. A missing API key is a normal Free state, not an error (the old
`not_configured` drop/error path was removed).

ONE local event log under `~/.promptconduit/`:
- `events.jsonl` — v2 envelopes, one per line, written at capture time (before
  send) for *every* event. The stable substrate every local reader consumes.
- `events-<UTC time>.jsonl` — closed segments of the same log. At 64 MB the next
  capture renames `events.jsonl` to a segment named after that moment. Go code
  reads the log through `internal/eventlog/segments.go` (`Open`, `Files`, `Tail`,
  `TailBytes`, `Resume`, `Follow`), never by opening `events.jsonl` itself.
  Retention deletes a segment whole once it was closed before the window. The
  editor extension's reader is `closedLogFiles` in its `src/eventPaths.ts`.

(`events.ndjson` was removed in the v2 redesign; send outcomes live in
`status.json`/`errors.log`, raw HTTP diagnostics in `outbound.ndjson` via
`promptconduit watch`.) Gated by `PROMPTCONDUIT_EVENT_LOG` (on by default).

