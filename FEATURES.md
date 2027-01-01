# FEATURES

Inventory of every user-facing capability of the `promptconduit` CLI, written from the code; a PR that adds or removes a user-facing capability updates this file.

## Capture

- **`promptconduit install claude-code`** — installs Claude Code hooks (`~/.claude/settings.json`) that capture prompts, tool calls, sessions, attachments and cost in real time.
- **`promptconduit install cursor`** — installs Cursor hooks (`~/.cursor/hooks.json`) capturing prompts, shell, MCP, file edits and exact token usage.
- **`promptconduit install gemini-cli`** — Gemini CLI hooks (`~/.gemini/settings.json`) (experimental: behind --experimental).
- **`promptconduit install codex`** — OpenAI Codex CLI hooks (`~/.codex/hooks.json`) (experimental: behind --experimental).
- **`promptconduit install copilot`** — GitHub Copilot CLI hooks (`~/.copilot/hooks/promptconduit.json`) (experimental: behind --experimental).
- **`promptconduit install grok`** — Grok Build hooks (`~/.grok/hooks/promptconduit.json`) (experimental: behind --experimental).
- **`promptconduit install pi`** — [Pi](https://github.com/earendil-works/pi): an extension (`~/.pi/agent/extensions/promptconduit.ts`) that adds the project's memory once per session, the MCP server (`~/.pi/agent/mcp.json`), local cost read from Pi's own session files, and links to your installed skills so they run as `/skill:<name>`. For a signed-in user the extension uploads each session when Pi goes idle or quits (experimental: behind --experimental).
- **Pi package** — `pi install npm:pi-promptconduit` (or `git:github.com/promptconduit/cli`): the same memory-at-start extension, the MCP server (registered while Pi runs) and the PromptConduit skill, without `install pi`; installed skills are linked for Pi too. Works alongside it: memory is added once. Without the CLI, Pi starts normally and shows one line on how to install it.
- **`promptconduit install [tool...] | all`** — interactive multi-select or several tools at once; `--no-mcp`, `--no-extension`, `--local-only`, `--experimental`.
- **`promptconduit uninstall <tool>`** — removes PromptConduit hooks from a tool.
- **Local event log** — every event is written as a v2 envelope to `~/.promptconduit/events.jsonl` before any send, with secret-looking values redacted. At 64 MB the file is closed as `events-<UTC time>.jsonl` and a new one starts.
- **Enrichments** — each event carries slug-keyed context: `env`, `trace`, `vcs` (repo, branch, commit, PR), `prompt`, `cost`, `tools`, `turn`, `subagent`, `diff`, `permission`, `transcript`.
- **Attachment capture** — extracts images, documents and text files referenced in prompts and uploads them with the event.
- **Cloud forwarding** — with an API key, events are sent to `/v1/events/raw` in batches (spooled, flushed at turn/session end; `--batch-upload=false` sends one request per event).
- **Auto-sync after a session** — on Claude Code / Cursor Stop or SessionEnd, the session transcript is uploaded in the background (debounced; cloud mode only).
- **`promptconduit sync [claude-code|cursor]`** — manually uploads historical transcripts and Claude Code plan files (`~/.claude/plans/*.md`); `--dry-run`, `--force`, `--since`, `--limit`, `--file`. `--dry-run` also warns when unsynced Claude Code transcripts are within 7 days of Claude Code's own deletion (`cleanupPeriodDays` in `~/.claude/settings.json`, default 30) and prints the command to sync them; `--dry-run --json` prints just that report (`at_risk_count`, `oldest_date`; local and read-only).
- **`promptconduit events`** — shows the local event log; `-n`, `--follow`, `--raw`, `--errors`, `--path`.
- **`promptconduit events flush`** — sends waiting and failed events now; `--dry-run` only counts them.
- **`promptconduit prune`** — trims local hook history older than the retention window (default 30 days; `--dry-run`); also runs automatically.
- **`promptconduit collect`** — local OTLP/HTTP+JSON receiver (traces, logs), NDJSON store and read-only dashboard for agent traces (partial: OTLP JSON only, no protobuf).

## Sessions

- **`promptconduit sessions`** — lists recent resumable sessions from the local event log (worktree-aware directory, branch, session id) and, in the table view, warns about unsynced transcripts near Claude Code's deletion; `--since`, `--all`, `--under`, `--json`.
- **`promptconduit sessions waits`** — how long finished turns waited for your next prompt, from the local event log (rotated files included): count, total and median wait per repository and day, and peak concurrent sessions. Subagent stops, unanswered final turns and background-task resumes are not waits; gaps above `--idle-cutoff` (default 30m) are reported separately as away time; `--since`, `--json`. Covers only events captured by installed hooks (not Pi session files), within the log's retention window. Local only, no account or network.
- **`promptconduit sessions resolve --pid <pid>`** — maps a terminal shell PID to its Claude Code session (JSON).
- **`promptconduit resume [session-id]`** — reopens a Claude Code session in the directory it ran in (`claude --resume`); partial ids accepted; `--print`.
- **`promptconduit debug trace <session_id>`** — prints the correlation trace tree (prompts, tools, subagents) for a session.

## Share

- **`promptconduit share`** — turns a project's Claude Code and Cursor sessions into one page of prompts, replies and tool calls, for take-home exercises that ask for prompt history; built and redacted locally, previewed in the browser, published as an unlisted link only after a yes; `--title`, `--name`, `--note`, `--repo`, `--since`, `--session`, `--hide`, `--redact`, `--outputs`, `--expires`, `--preview`, `--json`.
- **`promptconduit share --out <file>`** — writes the page as `.md`, `.html` or `.json`; no upload, no account.
- **`promptconduit share publish <draft-id>`** — publishes a previewed draft byte for byte, after a yes (`--yes` skips the question).
- **`promptconduit share list`** / **`share revoke <link>`** — lists live links; takes one down and deletes its content.

## Cost

- **`promptconduit cost`** / **`promptconduit cost session`** — current session's cost (total USD, tokens, per-model breakdown, cache savings), 100% local; each model entry in `--json` carries `cache_write_5m_tokens` and `cache_write_1h_tokens` (they sum to the cache-write total; each portion is priced at its own TTL rate, and a transcript with no TTL data counts as all 5m), and the human table adds a `cache-write split` line for a model when its 1h writes are non-zero; `--cwd`, `--session`, `--from`, `--to`, `--json`.
- **Pi cost** — with `install pi` or the Pi package, `cost`, `history`, `sessions`, `models`, `blocks`, `pace`, `plan-fit`, the statusline and local budgets count Pi's session files. Tokens match Pi's `/session`; forked and cloned sessions add only their new usage.
- **`promptconduit sync pi`** — uploads Pi sessions (prompts, replies, tool results, token usage) to your account; part of plain `promptconduit sync` once PromptConduit is set up in Pi. Every event id comes from the session entry, so repeats, forks and live-plus-manual syncs count once. Nothing is sent in local-only mode or signed out.
- **Context-growth warning** — `cost` / `cost session` warns when a long Claude Code session's requests have grown: with at least 30 main-thread requests, if the median input tokens (cache reads and writes included) of the latest 10 is at least 3x that of the first 10, one line shows the median input tokens and USD per request for both ends and suggests starting a fresh session. Subagent requests are excluded. `--json` adds `context_growth` (`requests`, `first_median_input_tokens`, `latest_median_input_tokens`, `ratio`, `first_median_usd`, `latest_median_usd`, `warning`), null with too little data; the USD medians are null if a compared request is unpriced. With `--from`/`--to`, only requests in the window are compared. Local only.
- **Mid-session model changes** — `cost` / `cost session` lists each main-thread request whose recorded model differs from the previous one (time, old model, new model) and counts subagent models on a separate line, so they are never reported as changes. `--json` adds `model_changes` (`ts`, `previous_model`, `new_model`) and `subagent_models` (`model`, `requests`); both are null for Cursor, whose data doesn't mark subagent requests. With `--from`/`--to`, only requests in the window are compared. It reflects what the local transcript records and cannot verify vendor-side routing. Local only.
- **`promptconduit report`** — Claude Code spend by day, model and repo from its own transcripts (`~/.claude/projects`), subagents included; needs no hooks, no account and no setup, and makes no network request. `--days` (default 30, up to 365), `--json`. It names what could cost less, each with its USD, the reason and a fix: sessions resumed after their prompt cache expired, model switches and other cache losses, what sessions load at the start, subagents on a model dearer than Sonnet 5.6, re-reading contexts above 200K tokens, and one prompt that made 5% or more of the total (shown from $1 and 1% of the total). `--json` also has `by_subagent`, `by_skill`, `by_effort`, `by_token_kind`, `cache_saved_usd`, `cache_rebuilds` and `top_prompts` (25, with the subagents and background tasks each one set off). `curl -fsSL https://promptconduit.dev/report | bash` runs it without installing anything.
- **`promptconduit report --html`** — the same report as one self-contained page, saved in `~/.promptconduit/reports` (readable by you only) and opened in the browser: each day as a line of ten-minute strokes with the cost of expired caches marked, sessions per repo for any day, findings with fixes, breakdowns by repo, model, subagent, skill and effort, token kinds against cost, and the most expensive prompts with a command to resume their session. `--output` picks the file, `--no-open` leaves the browser alone, `--no-prompts` leaves out what you typed (also with `--json`). No network; recognized secrets are masked.
- **`promptconduit cost history`** — daily cost, requests and tokens over the last N days from the local log, subagent spend included; `--days` (up to 365), `--hourly` (cost, requests and tokens by local hour of day), `--by tool` (one row per day and capture tool), `--by week` (one row per ISO week, Monday start, e.g. `2026-W53`) and `--by month` (one row per calendar month, e.g. `2026-12`): local-time roll-ups of the daily rows with cost, requests, tokens, `USD/1M tok` and `Cache hit`; `--json` rows are `period`, `cost`, `requests`, `tokens`, `usd_per_million_tokens`, `cache_hit_rate` (plus `retirements`); the oldest period covers only the days inside `--days`, and `--compare` works with them (`--json` then has `periods` in place of `days`), `--compare` (also totals the N days before the window and prints cost, requests and tokens for both periods with the percent change, `n/a` when the previous period has no data; `--json` adds `previous` and `delta_pct`), `--json`. Each day (and `--by tool` row) also shows `USD/1M tok` (cost per million tokens, priced models only) and `Cache hit` (cache-read share of input tokens), `-` when there are no tokens; `--json` adds `usd_per_million_tokens` and `cache_hit_rate` (null then). Every day row's `--json` also has `cache_write_5m_tokens` and `cache_write_1h_tokens` (summing to `cache_write`). `--anomalies` flags days whose USD per request is at least 1.5x the median of the preceding 14 days (needs 20+ requests that day and 7+ prior days of data), marking the row with its ratio; `--json` adds `anomaly` and `ratio_vs_baseline` (null when the day can't be judged) to every row. Local only; not combinable with `--hourly`, `--by` or `--compare`.
- **Model retirement warning** — `cost` / `cost session` and `cost history` (every form) print one line per model used in the reported window that has an announced retirement, with the provider, the date and whether it has passed. The local table holds Claude Opus 4.1 on Amazon Bedrock (2027-01-08) and Google Vertex AI (2026-09-14). A Bedrock or Vertex model id gets only that provider's date; otherwise the line says the dates are provider-specific. `--json` adds `retirements` (`model`, `provider`, `date`, `passed`, `provider_identified`) to the session object and to every history day, hour, week and month row. Pricing is unaffected. Local only, no network.
- **`promptconduit cost blocks`** — plan-limit forecast for subscription windows: the current 5-hour block (starts at the hour of its first request) and the week, with API-equivalent USD used, requests, tokens, burn rate per hour, percent of the plan's limit and when it runs out at that rate, plus every block this week; `--plan pro|max5|max20|custom`, `--block-usd`, `--week-usd`, `--tool` (default claude-code, or `all`), `--json`. Reads the event log incrementally (only appended bytes). `--explain` (or `--by session`) adds, for the current and previous block, the top 5 sessions by USD with tool, repo, requests and share of the block, plus a line for spend no user prompt started (subagents, background); `--json` then carries a `sessions` array (`session_id`, `usd`, `requests`, `share`) and `non_prompt` per block. Local only; friendly message on an empty log.
- **`promptconduit cost plan`** — saves the plan the forecast uses (`plan.json` in the config dir): a preset or `custom`, `--block-usd`, `--week-usd`, `--week-reset "thu 18:00"`, `--work-days mon,tue,wed,thu,fri` (the days `cost pace` budgets over; default all seven, list all seven to go back), `--clear`; `--calibrate <percent>` (with `--week` for the weekly limit) derives the limit from the percent your vendor's UI shows (API-equivalent USD used in the current window ÷ percent) and prints the new and prior limit, `--calibrate-undo` restores the previous limits, all local. Limits are estimates (vendors don't publish caps) and user-configurable.
- **`promptconduit cost plan boost`** — a temporary usage-limit promotion: set with `promptconduit cost plan boost 2 --from 2026-12-21 --to 2027-01-03` (multiplier above 1; local dates, both included), show with `cost plan boost`, remove with `cost plan boost --clear` (`cost plan --clear` removes it with the plan); `--json`. Never applied unless you set it, because eligibility and size vary. `cost blocks`, `cost pace`, `cost plan-fit`, the statusline and the `cost_blocks` MCP tool multiply the limits by it (a running window goes by today's date, a past one by its start date) and label the result (`boost` in `--json`, plus `boost_multiplier` per boosted window in `cost blocks`). `--calibrate` during a boost saves the baseline limit (percent is read against the boosted one). From 2026-12-21 to 2027-01-03, forecasts with no boost saved show a one-line note (`boost_hint`) on how to set one. All local.
- **`promptconduit cost plan history`** — lists every `--calibrate` (time, block or week window, tool, percent entered, API-equivalent USD used, implied limit) with the percent change in implied limit from the previous record for the same window and tool; `--json`; calibrations removed by `--calibrate-undo` are excluded. Recording starts with this version. The figures are estimates, affected by model mix and by how the vendor rounds its percent. All local.
- **`promptconduit cost plan-fit`** — which plan tier your recent usage would have fit: for the last `--weeks` (default 8) it prices requests at API rates, groups them into 5-hour blocks and weeks, and for each preset (pro, max5, max20, plus custom with `--block-usd`/`--week-usd`) shows the share of weeks and blocks under its estimated limit, the peak week and the monthly API-equivalent total; `--tool`, `--json` (`preset`, `weeks_under`, `blocks_under`, `peak_week_usd`, …). Limits are estimates. Local only, no network; prints a friendly message on an empty log.
- **`promptconduit cost pace`** — turns the saved weekly plan limit into a daily budget: API-equivalent USD used this week, USD remaining, days left until the reset, a recommended daily budget (what was left when today began ÷ days from then to the reset, at least one day; with working days saved by `cost plan --work-days`, ÷ working days left before the reset, today included, at least one) and today's spend against it, with status `ahead` (under budget), `on_pace` (within 10%) or `behind`; `--tool`, `--json` (`week_used_usd`, `remaining_usd`, `days_left`, `daily_budget_usd`, `today_usd`, `status`, plus `work_days` and `work_days_left` when working days are saved). Without a saved plan it exits 0 and points to `promptconduit cost plan`. `--reset-at "2026-12-25 10:00"` (local, or RFC 3339) counts an off-schedule limit reset for that run: usage before it is excluded and the output states the reset time and when the window ends; the scheduled end stays unless you add `--new-window` (a new 7-day window from the reset); `reset_at` and `new_window` in `--json`; a future, unreadable or already-ended time is an error. Limits are estimates. Local only, no network.
- **`promptconduit cost models`** — model mix per day from the local event log: requests, tokens, USD and each model's share of that day's requests. Marks a model SURPRISE when it took at least 5% of a day's requests without being the day's top model, and NEW when it wasn't seen in the N days before the window; `--days` (default 7), `--tool`, `--json` (`day`, `model`, `requests`, `tokens`, `usd`, `request_share`, `new_model`, `surprise`). Local only, no network; an empty log prints a friendly message.
- **`promptconduit cost subagents`** — per-session subagent fan-out from the local event log: subagent count, model calls, the model each subagent ran on, average cache-read tokens re-read per call, and subagents' share of spend vs the main thread. Flags sessions whose subagents ran on the most expensive model in use or whose average re-read exceeds `--reread-threshold` (default 150000) and suggests a cheaper subagent model; `--days` (default 1, today), `--json`. Local only, no network.
- **`promptconduit cost sessions`** — your most expensive sessions first from the local event log (subagent spend included): short session id, tool, repo and branch, last-activity date, USD, tokens and an `unpriced` flag; sessions with only unpriced requests sort after priced ones. `--days` (default 7), `--limit` (default 10), `--tool`, `--json` (`session_id`, `tool`, `repo`, `branch`, `usd`, `tokens`, `unpriced`). Ids work with `promptconduit resume` (Pi: `pi --session <id>`). Local only, no network.
- **`promptconduit cost prompts`** — your costliest single turns first from the local event log (subagent spend included): short session id, time, the first 60 characters of the prompt (as logged, so already secret-redacted), the model that cost the most, tokens, USD and the turn's share of the window total. `--days` (default 7), `--limit` (default 10), `--tool`, `--json` (`total_usd` plus `turns` with `session_id`, `tool`, `time`, `prompt`, `model`, `tokens`, `usd`, `share_pct`, `unpriced`). An empty log exits 0 with a friendly message. Local only, no network.
- **Missing-usage flag** — `cost`, `cost history` and `cost sessions` count requests that carried no token usage (distinct from unpriced models) and print "N request(s) (P%) had no usage data; total is a lower bound." only when the count is above 0. `--json` adds `missing_usage_requests` (session summary, each history day, each sessions row). Tokens are never estimated, so totals are unchanged.
- **`promptconduit cost refresh-pricing`** — fetches the latest public model-price table and caches it locally (opt-in).
- **`promptconduit cost refresh-card`** — downloads the PromptConduit rate card (also refreshed in the background daily).
- **`promptconduit cost reprice`** — re-derives Cursor event cost that double-counted cached tokens, with a backup; `--dry-run`.
- **`promptconduit statusline`** — one line for Claude Code's status bar: session cost, today's cost on this machine and the team's org-wide budget left (cached, refreshed in the background); with a saved plan, the 5-hour block forecast ("block 62% · runs out ~16:40"); a cloud sync segment when an API key is set (`sync ok 3m`, or `sync 42 pending` for events still spooled or queued for retry), read from local files only, with no network call, and hidden in local-only mode or with `--no-sync`; `--json`. Today's total reads only what was appended to the event log since the last run.
- **`promptconduit statusline install|uninstall`** — points Claude Code's `statusLine` setting at it (keeps an existing statusline unless `--force`), or removes it.
- **Unpriced model flagging** — models missing from the rate table report exact tokens and are flagged unpriced instead of guessed, in local cost commands and in `team spend` / `insights spend`. Cursor Router (`auto-smart`) is named as a router: Cursor routes each request without reporting the model, so it has no single price.
- **Guessed-price flag** — a new model version with no rates of its own yet (say `claude-opus-5-99`) is priced at the closest known version's rates, and `cost`, `cost history` and the MCP cost tools now say so. `--json` adds `priced_as` per model, and `fallback_priced` / `fallback_models` per history day.
- **`promptconduit insights spend`** — your synced spend across all machines: total, change vs previous period, cache savings, models (needs login).

## Usage

- **`promptconduit usage mcp`** — MCP server and skill usage from the local event log: calls, failures, distinct sessions and last-used date per MCP server (with per-tool detail) and per skill; `--since` (`14d`, `36h` or a date), `--json` (`since`, `mcp_servers[]` with `server`, `calls`, `failures`, `sessions`, `last_used`, `tools[]`; `skills[]` with `skill` and the same counts). Covers calls named `mcp__<server>__<tool>` and the `Skill` tool; no token or cost figures; never prints tool inputs or outputs. Local only; an empty log prints a friendly message.

## Insights

- **`promptconduit insights`** — personal usage summary: sessions, activity trends, streaks; `--period`, `--repo`, `--format`/`--json` (needs login).
- **`promptconduit insights tools`** — tool usage breakdown and success rates.
- **`promptconduit insights errors`** — error patterns.
- **`promptconduit insights sessions`** — recent sessions; `--limit`.
- **`promptconduit insights trends`** — agent coaching trends (plan mode, subagents, interruptions, tool success, cache hit rate) and top suggestions.

## Budgets

- **`promptconduit budget`** — blocking spend caps for Claude Code on this machine: `budget set --session 5 --day 40 [--hard]`. The hook checks them before every prompt and tool call from local figures only (no network): a soft cap warns the agent and you; a hard cap warns at 80% and blocks the prompt or tool call at 100% with the reason and the override. Session caps hold across midnight; daily caps reset at local midnight. `budget allow [--for 1h]` lets everything through for a while (`--off` ends it); `budget clear` removes caps; `--json`.
- **`promptconduit team budgets`** — monthly budgets with month-to-date, percent used, projected month-end spend and whether each blocks at the cap.
- **`promptconduit team budgets set`** — create or change a monthly budget for the whole team (`--org-wide`), one repo (`--repo`) or one member (`--member`); `--monthly` USD; `--enforce` makes the hook block everyone it covers at the cap (warn at 80%), from a cached copy that never blocks when over an hour old (owners and admins).
- **`promptconduit team budgets rm <budget-id>`** — removes a budget (owners and admins).
- **`promptconduit team alerts`** — shows budget alert channels (email always; Slack optional).

## Team

- **`promptconduit team list`** — teams you belong to, with your role and plan.
- **`promptconduit team create <name>`** — creates a team with you as owner; `--slug`, `--no-history` (by default adds your last 30 days of usage).
- **`promptconduit team invite <email>`** — invites someone and returns the invite link; `--role member|admin|viewer` (owners and admins).
- **`promptconduit team join <invite-link|token>`** — accepts an invite; `--share-history` adds your last 30 days.
- **`promptconduit team spend`** — team spend totals and breakdowns by member, repo, client, model, branch, PR and day; `--by`, `--period`, `--limit`. Shows the real vendor bill vs the estimate (variance %) when a billing source is connected.
- **`promptconduit team billing-sources`** — real vendor bills next to estimates: connected sources (key hint only), last import, billed vs estimated and variance %; `--period`, `--json`.
- **`promptconduit team billing-sources anthropic [admin-key|-]`** — connect an Anthropic Admin API key (owners; `-` reads it from stdin; checked, stored encrypted by the service, 90 days imported); `--disconnect --yes` removes it and its imported bills.
- **`promptconduit team savings`** — cache savings earned, model-mix saving opportunity, runaway sessions.
- **`promptconduit team export`** — team spend as CSV grouped by client, repo, member, pr or day; `--by`, `-o`.
- **`promptconduit team tag <repo> [client]`** — attributes a repo's spend to a client; `--clear` (owners and admins).
- **`promptconduit team members`** — lists members and roles.
- **`promptconduit team members role <email> <owner|admin|member|viewer>`** — changes a member's role (owners and admins; only owners grant admin/owner).
- **`promptconduit team members rm <email> --yes`** — removes a member (owners and admins).
- **Team global flags** — every `team` command takes `--org` (id, slug or name; or `$PROMPTCONDUIT_ORG`) and `--json`.

## Memory

- **`promptconduit memory write <text...|->`** — saves a decision, fact or lesson locally; `--kind`, `--scope`, `--source`, `--date`, `--private`, `--supersedes`.
- **`promptconduit memory search <query...>`** — hybrid search, best match first: keywords (BM25) merged by reciprocal rank fusion with meaning from a local embedding model (potion-base-8M, ~30 MB, downloaded once on first search, SHA-256 pinned, then fully offline), so a question finds entries worded differently; vectors cached per entry; falls back to keywords when the model is missing; `--keyword`, `--scope`, `--kind`, `--all`, `--limit`, `--json` (says which ranking ran).
- **`promptconduit memory embeddings [on|off|status|pull]`** — turns semantic memory search on (default) or off, or downloads its model now.
- **`promptconduit memory list`** — lists entries, newest first.
- **`promptconduit memory show <id>`** — shows one entry in full.
- **`promptconduit memory supersede <old-id> <text...|->`** — replaces an entry; the old one drops out of search.
- **`promptconduit memory delete <id>`** — erases an entry's text, keeping a tombstone id.
- **Team memory** — `memory write --team` and `memory promote <id>` propose an entry to your PromptConduit team (private entries never); owners and admins review with `memory proposals --team` and `memory approve|reject <id> --team` (`--approve` adds at once). `memory sync` pulls the team's approved entries and tombstones into the local store even with personal sync off; they show in search, list (`team` kind) and the session-start context, marked as team, and change only through the team (`memory supersede|delete` on a team entry go to the API). Leaving a team removes its entries.
- **`promptconduit memory propose`** — drafts decisions, facts and lessons from recent local Claude Code transcripts with your own AI (Claude Code subscription, or `ANTHROPIC_API_KEY`/`OPENAI_API_KEY`), no account; each transcript is read once; deny list and address guard apply; drafts that restate an entry are flagged as possible supersedes; `--since`, `--repo`, `--sessions`, `--force`, `--dry-run`, `--json`.
- **`promptconduit memory proposals`** — lists drafts waiting for approval (nothing is remembered until approved); `--status pending|approved|rejected|all`, `--json`.
- **`promptconduit memory approve <id>`** — saves a proposal as an entry with its session as `source`, superseding the entries it restates; `--new`, `--text`, `--scope`, `--kind`, `--private`.
- **`promptconduit memory reject <id>`** — drops a proposal; the same idea is not proposed again.
- **Memory at session start** — the Claude Code SessionStart hook and the Cursor sessionStart hook add this project's top memories (project scope by git remote, repo or main-checkout name, then portfolio; entries relevant to the repo's name and README first, then decisions, lessons, facts; capped size; keyword relevance only, so the hook stays fast) to each new session's context; local only.
- **`promptconduit memory context`** — prints the block a new session in this project starts with; `--dir`, `--about`, `--limit`, `--max-chars`, `--json`.
- **`promptconduit memory inject [on|off|status]`** — turns session-start memory on (default) or off, for Claude Code and Cursor.
- **PromptConduit agent skill** — `install claude-code` / `install cursor` write one embedded `SKILL.md` (search memory before asking, write settled decisions, which cost tool answers what) to `~/.claude/skills/promptconduit/` and `~/.cursor/skills/promptconduit/`; refreshed after upgrades, removed by `uninstall`. Guide: `docs/claude-code-and-cursor.md`.
- **`promptconduit memory sync [on|off|status]`** — opt-in sync of memory to your account for other machines and cloud agents, with cloud semantic-search fallback; private entries, `.deny` matches and addresses are never uploaded.

## Skills

- **`promptconduit skills generate --local`** — detects skills from local Claude Code, Codex, Copilot and Pi (with `install pi` or the Pi package) transcripts using your own AI subscription, no account; `--tool`, `--repo`, `--force`, `--dry-run`.
- **`promptconduit skills generate`** — runs skill detection on the platform over your synced transcripts.
- **`promptconduit skills list`** — lists detected skills; `--filter new|ready|outdated|removed|all`, `--type`, `--approved`, `--repo`, `--limit`, `--format`.
- **`promptconduit skills patterns`** — recurring prompt themes that skill detection is based on.
- **`promptconduit skills approve|reject [name|uuid]`** — marks a skill approved (Ready) or rejected (Removed).
- **`promptconduit skills install [name|uuid]`** — writes an approved skill to `.claude/skills/<name>/SKILL.md`, and links it into `.agents/skills/<name>` when Pi is set up; `--all`, `--scope project|global`, `--force`.
- **`promptconduit skills install --org <team>`** — installs the team's merged skill bundle for this repo (`.claude/skills/INDEX.md` + per-skill files); `--repo`.
- **`promptconduit skills uninstall [name]`** — removes installed skills; `--all`, `--force`.
- **`promptconduit skills sync`** — installs approved skills to `~/.claude/commands/`; `--org` pulls the team bundle instead; `--dir`.
- **`promptconduit skills retire|keep [name|uuid]`** — archives an outdated skill and removes its installed copies (not one you edited), or keeps it and hides its "may be outdated" flag for 30 days.
- **`promptconduit skills delete [name|uuid]`** — soft-deletes a skill on the platform and removes its installed copies (not one you edited); `--yes`.
- **`promptconduit skills impact`** — compares per-repo session cost before vs after the first approved skill.

## Graph

- **`promptconduit graph`** — serves a live local Session Graph in the browser (sessions, turns with tool activity and cost, nested subagents, worktree badges) from the local event log; `--addr`, `--backfill`, `--no-open`.

## MCP tools

- **`promptconduit mcp`** — stdio MCP server exposing cost, team, skills and memory tools; `--offline` never sends MCP usage events.
- **`promptconduit mcp install|uninstall [tool...]`** — registers or removes the server with Claude Code, Cursor, Gemini CLI or Pi (auto-registered by `install`; re-added after upgrades unless uninstalled).
- **`promptconduit mcp tools`** — lists the exposed tools.
- **`promptconduit mcp status`** — shows where the server is registered; `--json`.
- **`session_cost`** — newest session's cost so far in a workspace (local).
- **`cost_history`** — daily cost on this machine over recent days (local).
- **`cost_report`** — Claude Code spend by day, model, repo, subagent, skill and effort from its transcripts, with findings, fixes and the 10 most expensive prompts; `no_prompts` leaves their text out (local).
- **`cost_report_page`** — saves that report as an HTML page and returns its path (local; writes one file).
- **`cost_blocks`** — 5-hour block and weekly plan usage, burn rate and projected time the estimated limit runs out (local, read-only).
- **`recent_sessions`** — resumable sessions on this machine with directory, branch, last prompt (local).
- **`setup_status`** — which tools have hooks and MCP installed, sign-in and sync state, missing-transcript warnings (local).
- **`memory_search`** — hybrid (keyword + local embeddings) search of local memory, `keyword` for BM25 only; the model downloads in the background on first use; cloud semantic fallback when sync is on.
- **`memory_write`** — saves a decision, fact or lesson, optionally superseding older entries.
- **`memory_proposals` / `memory_approve` / `memory_reject`** — review memory entries drafted from sessions by `memory propose`; approve (optionally edited, superseding what it restates) or reject.
- **`team_memory_propose` / `team_memory_proposals` / `team_memory_approve` / `team_memory_reject` / `team_memory_delete`** — the team's shared memory: propose or promote, list, and (owners and admins) approve, reject or delete; approve, reject and delete are marked destructive.
- **`my_spend`** — your synced spend across machines.
- **`my_insights`** — your synced usage summary: sessions, streaks, top tools, error patterns.
- **`my_trends`** — your agent coaching trends and suggestions.
- **`team_list`** — your teams with role and plan.
- **`team_spend`** — team spend totals, cache savings and breakdowns, plus billed vs estimated per connected vendor.
- **`team_billing_sources`** — connected vendor bills and billed vs estimated USD with variance %.
- **`team_disconnect_billing_source`** — remove a vendor admin key and its imported bills (owners; destructive, needs `confirm: true`).
- **`team_ci`** — team GitHub Actions spend and CI waste for a period.
- **`team_savings`** — where the team could spend less.
- **`team_budgets`** — budgets with month-to-date and projected spend.
- **`team_export_csv`** — team spend as CSV text.
- **`team_set_budget`** — creates or changes a monthly budget; `enforce` makes it block agents at the cap.
- **`team_remove_budget`** — deletes a budget.
- **`team_tag_repo`** — attributes a repo's spend to a client.
- **`team_invite`** — invites someone and returns the link.
- **`team_create`** — creates a team.
- **`team_join`** — accepts an invite link.
- **`team_members`** — members with email, name, role and id.
- **`team_set_member_role`** — changes a member's role.
- **`team_remove_member`** — removes a member.
- **`team_connect_slack`** — posts budget alerts to Slack via an incoming webhook.
- **`team_disconnect_slack`** — stops Slack budget alerts.
- **`team_billing`** — plan, seats, subscription status, trial end.
- **`team_billing_checkout`** — returns a checkout URL for the Team or Growth plan.
- **`team_billing_portal`** — returns a billing portal URL.
- **`skills_list`** — detected skills with state and health.
- **`skills_patterns`** — recurring prompt themes.
- **`skills_impact`** — before/after cost of approved skills.
- **`skills_generate`** — runs skill detection on synced transcripts.
- **`skills_approve`** / **`skills_reject`** — approves or rejects a skill.
- **`skills_retire`** / **`skills_keep`** — archives or keeps an outdated skill.
- **`skills_install`** — installs an approved skill to `.claude/skills/<name>/SKILL.md`.
- **`skills_delete`** — soft-deletes a skill.
- **`share_preview`** — builds a share page locally, opens it in the browser and returns the draft.
- **`share_publish`** — publishes a previewed draft and returns its link; marked destructive so clients ask first.
- **`share_list`** / **`share_revoke`** — lists or takes down share links.
- **MCP prompts `spend_review`, `budget_check`, `session_cost`, `skills_review`** — slash-command prompts for a spend review, budget check, session cost and skills triage.

## Editor

- **Cost status-bar extension sideload** — `promptconduit install cursor` installs the bundled cost extension (live request/session cost in the status bar) into Cursor; skip with `--no-extension`.
- **Extension auto-update** — after a CLI upgrade, an already-installed extension in Cursor or VS Code is updated to the bundled version and a reload prompt marker is written.
- **Session auto-restore engine** — `sessions --json` / `resume` back the extension's reopening of interrupted Claude Code sessions.

## CI

- **`promptconduit ci audit [owner/repo]`** — local GitHub Actions cost and waste report (re-tests after merge, agent PR bursts, push storms, superseded runs, slow jobs) matched to agent sessions; `--since`, `--until`, `--days`, `--top`, `--no-sessions`, `-o`, `--json`.
- **`promptconduit ci sync [owner/repo]`** — uploads Actions job metadata so CI spend shows next to token spend for the team; `--since`, `--until`, `--days`, `--json`.

## Slack

- **`promptconduit team alerts slack [incoming-webhook-url]`** — sends budget alerts (80% and 100%) to a Slack channel; `--disconnect --yes` stops it (owners and admins).

## Billing

- **`promptconduit team billing`** — team plan, seats and subscription status.
- **`promptconduit team billing checkout --tier team|growth`** — starts a subscription; `--open` (owners and admins).
- **`promptconduit team billing portal`** — opens the billing portal to change plan, update card or cancel; `--open` (owners and admins).

## Setup & config

- **`promptconduit init`** — interactive setup wizard; `--yes`, `--tools`, `--local-only`, `--api-key-stdin`, `--experimental`.
- **`promptconduit login`** — browser sign-in that stores an API key; `--no-browser`, `--api-url`.
- **`promptconduit status`** — installation and config status, exits 1 when no tool is hooked; `--json`.
- **`promptconduit test`** — tests API connectivity.
- **`promptconduit config show|path`** — shows the configuration or its file path.
- **`promptconduit config set`** — sets `--api-key-stdin`, `--api-url`, `--debug-mode`, `--disable-auto-update`, `--disable-telemetry`, `--disable-event-log`, `--local-only`, `--event-log-retention-days`, `--batch-upload`.
- **`promptconduit config env list|add|use|remove`** / **`config set-env <name>`** — manage multiple environments (local, dev, prod).
- **`promptconduit upgrade`** — upgrades the binary in place from GitHub Releases; `--check`, `--force`.
- **Background auto-update** — once-per-day release check that upgrades in the background (opt out via `--disable-auto-update` or `PROMPTCONDUIT_AUTO_UPDATE=0`).
- **`promptconduit logs`** — views the CLI log; `--tail`, `--follow`, `--path`, `--clear`.
- **`promptconduit watch`** — tails every outbound HTTP request the CLI makes; `--verbose`, `--lines`.
- **`promptconduit feedback [message]`** — sends feedback to the team (anonymous unless signed in); `--category`.
- **`promptconduit version`** — prints the version.
- **Global flags** — `--no-input`, `--no-color`, `-q/--quiet`, `--debug`, `-v/--version` on every command.
- **Tips** — an occasional one-line team tip under `cost` output (at most weekly; off with `PROMPTCONDUIT_NO_TIPS=1` or `--quiet`).

## Privacy

- **Local-only mode** — `--local-only` (or no API key) captures events locally and never sends them to the cloud.
- **`promptconduit config set --disable-event-log`** — turns off the local event log (also `PROMPTCONDUIT_EVENT_LOG=0`).
- **Secret redaction** — secret-looking values in captured events and credential headers in the outbound mirror are redacted before write.
- **`promptconduit telemetry status|on|off|reset`** — shows or changes the anonymous daily usage ping and opt-in MCP usage events; `reset` rotates install ids.
- **Ping opt-out** — `--disable-telemetry`, `DO_NOT_TRACK=1`, `PROMPTCONDUIT_TELEMETRY=0` or `CI` disable telemetry; nothing is sent before a one-time notice.
- **API key on stdin** — `--api-key-stdin` on `init`, `config set` and `config env add` keeps keys out of shell history.
