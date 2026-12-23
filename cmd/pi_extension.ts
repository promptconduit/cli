// PromptConduit extension for Pi.
// Written by `promptconduit install pi --experimental` and refreshed on
// upgrade, so edits are lost. Remove it with `promptconduit uninstall pi`.
//
// Adds this project's saved memory to the session, once. If promptconduit is
// missing, slow or fails, Pi carries on without it.

const BIN = "__PROMPTCONDUIT_BIN__";
const MESSAGE_TYPE = "promptconduit-memory";
const TIMEOUT_MS = 3000;

// Whether the model still sees the block: it is on the current branch and no
// later compaction dropped it. A resumed, cloned or reloaded session keeps it.
function hasMemory(branch: any[]): boolean {
  const compaction = branch.findLast((e) => e.type === "compaction");
  const kept = compaction ? branch.findIndex((e) => e.id === compaction.firstKeptEntryId) : 0;
  const from = kept >= 0 ? kept : branch.indexOf(compaction);
  return branch.slice(from).some((e) => e.type === "custom_message" && e.customType === MESSAGE_TYPE);
}

async function loadMemory(pi: any, cwd: string): Promise<string> {
  let timer: any;
  const giveUp = new Promise<undefined>((resolve) => {
    timer = setTimeout(() => resolve(undefined), TIMEOUT_MS);
  });
  try {
    const run = pi.exec(BIN, ["memory", "context", "--dir", cwd, "--json"], { cwd, timeout: TIMEOUT_MS });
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

export default function (pi: any) {
  // Set when there was nothing to add, so a failing or empty lookup isn't
  // repeated on every prompt.
  let nothingToAdd = false;
  pi.on("session_start", () => {
    nothingToAdd = false;
  });
  pi.on("before_agent_start", async (_event: any, ctx: any) => {
    try {
      if (nothingToAdd || hasMemory(ctx.sessionManager.getBranch())) return;
      const content = await loadMemory(pi, ctx.cwd);
      if (!content) {
        nothingToAdd = true;
        return;
      }
      return { message: { customType: MESSAGE_TYPE, content, display: false } };
    } catch {
      nothingToAdd = true;
    }
  });
}
