# Use PromptConduit in Claude Code and Cursor

One command sets up each tool:

```bash
promptconduit install claude-code
promptconduit install cursor
```

Each install wires four things. Each one works locally, with no account.

| | Claude Code | Cursor |
|---|---|---|
| **Hooks** (capture events and cost) | `~/.claude/settings.json` | `~/.cursor/hooks.json` |
| **MCP server** (`promptconduit mcp`: cost, memory, team and skills tools) | registered with `claude mcp add --scope user` | `~/.cursor/mcp.json` |
| **Memory at session start** | `SessionStart` hook adds `additionalContext` | `sessionStart` hook adds `additional_context` |
| **PromptConduit skill** (when to search and write memory, which cost tool answers what) | `~/.claude/skills/promptconduit/SKILL.md` | `~/.cursor/skills/promptconduit/SKILL.md` |
| **Budget caps** (warn near a cap, block at a hard cap) | yes | not yet |
| **Live cost in the editor** | `promptconduit cost`, MCP `session_cost` | status-bar extension (sideloaded by install), plus the same |

Check what is installed with `promptconduit status`, or ask the agent to call `setup_status`.

## Memory at session start

A new session starts with this project's top memories in its context, under the heading "Memory (PromptConduit)". The project is matched by its git remote (`owner/name`), repo name and main-checkout folder, so worktrees get the same memories. Portfolio-wide entries come after the project's.

- See exactly what a new session gets: `promptconduit memory context`
- Turn it off for both tools: `promptconduit memory inject off` (and back on with `on`)

Nothing is sent anywhere: the block goes from the local store (`~/.promptconduit/memory/`) to the local agent.

The injected block is short (about 12 entries). For anything else the agent calls `memory_search`, and the skill tells it to search before asking you something an earlier session may have settled, and to call `memory_write` when you settle something new.

## The skill

`promptconduit install claude-code` and `promptconduit install cursor` write the same `SKILL.md`, embedded in the CLI binary, so the two tools never drift apart. After a CLI upgrade the skill is refreshed for every tool whose hooks are installed. `promptconduit uninstall <tool>` removes it.

The old `promptconduit/claude-plugins` marketplace plugin is archived. You don't need it: the skill above replaces its `getting-started` skill.

## Gaps that remain

- **Budget caps are Claude Code only.** Team caps are enforced on Claude Code's `UserPromptSubmit` and `PreToolUse` hooks. Cursor sessions count toward spend, but a cap does not block them yet.
- **Transcript warnings are Claude Code only.** A Claude Code session that saves no transcript (`claude -p --no-session-persistence`, or a child session) has its cost missing. `status` and `setup_status` show one line with the count, the newest few session ids and the fix. Records older than 7 days are dropped.
- **Cursor may need the MCP server turned on** in Cursor Settings → MCP the first time.
