---
name: promptconduit
description: Use PromptConduit's local memory and cost tools. Search memory before asking the user something an earlier session may have settled, write a memory when the user settles a decision, and answer questions about what AI coding costs (this session, recent days, the team).
---

# PromptConduit

PromptConduit is installed on this machine. It records what your sessions do and cost, and it keeps a local memory of decisions, facts and lessons from earlier sessions. You reach it through the `promptconduit` MCP server (tool names below) or the `promptconduit` command.

## Memory: check before you ask, save what gets settled

A new session already starts with this project's top memories in its context (the block headed "Memory (PromptConduit)"), when memory injection is on. That block is a short list, not everything.

- **Before you ask the user a question** that an earlier session may have answered (a preference, a convention, which option they picked), call `memory_search` with a few words from the question. If a decision covers it, follow it and say so instead of asking.
- **When the user settles something later sessions will meet again**, call `memory_write`: a decision ("use pnpm, not npm"), a fact about the project, or a lesson learned the hard way. Put the reason in the body. If it replaces an older entry, pass `supersedes` with that entry's id.
- Don't save what the code or git history already records, or what only matters to this conversation.

Command-line equivalents: `promptconduit memory search "<words>"`, `promptconduit memory write`, and `promptconduit memory context` (prints the block a new session starts with).

## Cost: answer it from the data

When the user asks what this session, a day or the team has cost, use the tools instead of guessing:

- `session_cost`: the current session.
- `cost_history`: daily totals for recent days.
- `cost_report`: Claude Code spend by day, model, repo, subagent and skill, from its transcripts, with `findings`: what could cost less, why, and the fix. Use it when the user asks how to spend less. Findings overlap, so never add them up.
- `cost_report_page`: the same report as an HTML page with charts. Use it when the user wants to see it, then open the returned path.
- `recent_sessions`: recent sessions you can resume.
- `setup_status`: what is installed and signed in, plus warnings (for example sessions that saved no transcript, so their cost is missing).
- `team_spend`, `team_budgets` and the other `team_*` tools: the team product (they need `promptconduit login`). Confirm with the user before any tool that changes shared team settings.

Amounts are USD. Periods are 7d, 30d or 90d.

## If something looks wrong

If the `promptconduit` command isn't installed, tell the user how to add it: `curl -fsSL https://promptconduit.dev/install | bash`. Don't run the installer unless they ask.

Run `promptconduit status` (or call `setup_status`). It reports the hooks, the MCP server and any warnings, each with its fix.

Docs: https://promptconduit.dev/docs/agents
