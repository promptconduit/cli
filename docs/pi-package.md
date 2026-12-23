# PromptConduit for Pi

One memory shared across [Pi](https://github.com/earendil-works/pi), Claude Code
and Cursor. Settle something in one of them ("deploy on Tuesdays", "use pnpm,
not npm") and the next session in any of them starts out knowing it.

```bash
pi install npm:pi-promptconduit
```

or from git:

```bash
pi install git:github.com/promptconduit/cli
```

It uses the free, open source `promptconduit` command. If you don't have it yet:

```bash
curl -fsSL https://promptconduit.dev/install | bash
```

The package never downloads or runs an installer. Without the command, Pi
starts as usual and shows one line saying how to add it.

## What you get

- **Memory at session start.** The decisions, facts and lessons saved for this
  project are added once per session. If the command is slow or fails, Pi
  carries on without them.
- **Tools for your agent.** The PromptConduit MCP server, so Pi can search
  memory, save to it, and tell you what a session cost.
- **A skill** that tells the agent when to check memory before asking you, and
  when to save what you settled.
- **Cost.** `promptconduit cost` counts Pi's sessions next to Claude Code and
  Cursor.

- **Team spend, if you sign in.** After `promptconduit login`, each Pi session
  is uploaded when Pi goes idle: prompts, replies, tool results and token usage,
  as for Claude Code. `promptconduit sync pi` adds earlier sessions.

Signed out, or in local-only mode (`promptconduit config set
--local-only=true`), nothing from Pi is uploaded.

## Good to know

- To save memories from Claude Code or Cursor too, run `promptconduit install`.
- `promptconduit install pi --experimental` sets up the same memory, MCP server
  and cost without this package. Having both is fine: memory is added once.
- Turn off the MCP server with `promptconduit mcp uninstall pi`, and memory at
  session start with `promptconduit memory inject off`.
- Remove the package with `pi remove npm:pi-promptconduit` (or the git source).

Docs: https://promptconduit.dev/docs/pi

MIT licensed. Source: https://github.com/promptconduit/cli
