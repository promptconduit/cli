// PromptConduit extension for Pi.
//
// One source, two ways in: the Pi package (`pi install`, package.json at the
// root of this repo) loads this file as it is, and `promptconduit install pi
// --experimental` writes a copy with the binary's path filled in. That copy is
// refreshed on upgrade, so edits to it are lost.
//
// Adds this project's saved memory to the session, once, however many copies
// are loaded. When Pi goes idle or quits it also starts `promptconduit sync`
// for this session's file, which uploads it if you are signed in and does
// nothing in local-only mode. If promptconduit is missing, slow or fails, Pi
// carries on.

import { spawn } from "node:child_process";
import { accessSync, constants, readFileSync, statSync } from "node:fs";
import { homedir } from "node:os";
import { delimiter, isAbsolute, join } from "node:path";

const BIN = "__PROMPTCONDUIT_BIN__";
const MESSAGE_TYPE = "promptconduit-memory";
const TIMEOUT_MS = 3000;
const MISSING =
  "PromptConduit: the promptconduit command isn't installed, so this session has no shared memory. " +
  "Install it with: curl -fsSL https://promptconduit.dev/install | bash";

// Shared by every copy in this process, which each load as their own module:
// which copy adds memory to a session, and whether MISSING was shown.
const shared: { owners: Map<string, object>; warned: boolean } = ((globalThis as any)[
  Symbol.for("promptconduit.pi")
] ??= { owners: new Map(), warned: false });

// Which copy syncs a session. Apart from `shared`, which an older copy may
// have made.
const syncOwners: Map<string, object> = ((globalThis as any)[Symbol.for("promptconduit.pi.sync")] ??= new Map());

function isExecutable(path: string): boolean {
  try {
    accessSync(path, constants.X_OK);
    return statSync(path).isFile();
  } catch {
    return false;
  }
}

// The path `promptconduit install pi` filled in, else the first one on PATH or
// in the usual install folders. "" when there is none.
function findBinary(): string {
  if (isAbsolute(BIN) && isExecutable(BIN)) return BIN;
  const name = process.platform === "win32" ? "promptconduit.exe" : "promptconduit";
  const dirs = (process.env.PATH ?? "").split(delimiter).filter(isAbsolute);
  dirs.push("/usr/local/bin", join(homedir(), ".local", "bin"));
  return dirs.map((dir) => join(dir, name)).find(isExecutable) ?? "";
}

// `promptconduit mcp uninstall` and `install --no-mcp` record the choice here.
function mcpTurnedOff(): boolean {
  try {
    const path = join(homedir(), ".config", "promptconduit", "mcp.json");
    const state = JSON.parse(readFileSync(path, "utf8"));
    return state.disabled === true || (state.disabled_tools ?? []).includes("pi");
  } catch {
    return false;
  }
}

// Whether the model still sees the block: it is on the current branch and no
// later compaction dropped it. A resumed, cloned or reloaded session keeps it.
function hasMemory(branch: any[]): boolean {
  const compaction = branch.findLast((e) => e.type === "compaction");
  const kept = compaction ? branch.findIndex((e) => e.id === compaction.firstKeptEntryId) : 0;
  const from = kept >= 0 ? kept : branch.indexOf(compaction);
  return branch.slice(from).some((e) => e.type === "custom_message" && e.customType === MESSAGE_TYPE);
}

async function loadMemory(pi: any, bin: string, cwd: string): Promise<string> {
  let timer: any;
  const giveUp = new Promise<undefined>((resolve) => {
    timer = setTimeout(() => resolve(undefined), TIMEOUT_MS);
  });
  try {
    const run = pi.exec(bin, ["memory", "context", "--dir", cwd, "--json"], { cwd, timeout: TIMEOUT_MS });
    run.catch(() => {}); // a failure after we gave up must not surface
    const result: any = await Promise.race([run, giveUp]);
    if (!result || result.code !== 0) return "";
    const out = JSON.parse(result.stdout);
    return out.inject_enabled && typeof out.context === "string" ? out.context : "";
  } catch {
    return "";
  } finally {
    clearTimeout(timer);
  }
}

// Uploads the session in the background; it outlives Pi. The command decides
// whether anything is sent, and how often.
function syncSession(bin: string, me: object, ctx: any): void {
  try {
    const file = ctx.sessionManager.getSessionFile();
    if (!bin || !file) return; // `pi --no-session` saves none
    const session = ctx.sessionManager.getSessionId();
    if ((syncOwners.get(session) ?? me) !== me) return;
    syncOwners.set(session, me);
    const child = spawn(bin, ["sync", "pi", "--file", file, "--auto"], {
      cwd: ctx.cwd,
      detached: true,
      stdio: "ignore",
      windowsHide: true,
    });
    child.on("error", () => {});
    child.unref();
  } catch {}
}

export default function (pi: any) {
  const me = {};
  const bin = findBinary();
  // Set when there was nothing to add, so a failing or empty lookup isn't
  // repeated on every prompt.
  let nothingToAdd = false;

  // The package brings its own MCP server; `install pi` writes one to Pi's
  // mcp.json, which wins over this one. Throws when another copy registered it.
  if (bin && !isAbsolute(BIN) && !mcpTurnedOff()) {
    try {
      pi.registerMcpServer("promptconduit", { command: bin, args: ["mcp"] });
    } catch {}
  }

  pi.on("session_start", (_event: any, ctx: any) => {
    nothingToAdd = false;
    try {
      // Copies loaded before a /reload are gone, so let a live one claim it.
      shared.owners.delete(ctx.sessionManager.getSessionId());
      syncOwners.delete(ctx.sessionManager.getSessionId());
      if (bin || shared.warned) return;
      shared.warned = true;
      if (ctx.hasUI) ctx.ui.notify(MISSING, "warning");
      else console.error(MISSING);
    } catch {}
  });

  pi.on("before_agent_start", async (_event: any, ctx: any) => {
    try {
      if (!bin || nothingToAdd) return;
      const session = ctx.sessionManager.getSessionId();
      const owner = shared.owners.get(session) ?? me;
      if (owner !== me) return;
      shared.owners.set(session, me);
      if (hasMemory(ctx.sessionManager.getBranch())) return;
      const content = await loadMemory(pi, bin, ctx.cwd);
      if (!content) {
        nothingToAdd = true;
        return;
      }
      return { message: { customType: MESSAGE_TYPE, content, display: false } };
    } catch {
      nothingToAdd = true;
    }
  });

  pi.on("agent_settled", (_event: any, ctx: any) => syncSession(bin, me, ctx));
  pi.on("session_shutdown", (_event: any, ctx: any) => syncSession(bin, me, ctx));
}
