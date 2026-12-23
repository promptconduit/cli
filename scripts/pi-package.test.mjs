// Tests the Pi package without Pi: what npm would publish, and the extension
// against a stub of Pi's API. Run: node --test scripts/pi-package.test.mjs
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { afterEach, beforeEach, test } from "node:test";
import { fileURLToPath, pathToFileURL } from "node:url";

const root = fileURLToPath(new URL("..", import.meta.url));
const source = readFileSync(join(root, "cmd/pi_extension.ts"), "utf8");
const { HOME, PATH } = process.env;
let dir, home, bin, errors;
const { error } = console;

beforeEach(() => {
  dir = mkdtempSync(join(tmpdir(), "pi-package-"));
  home = join(dir, "home");
  bin = join(dir, "bin");
  mkdirSync(home);
  mkdirSync(bin);
  process.env.HOME = home;
  process.env.PATH = bin;
  delete globalThis[Symbol.for("promptconduit.pi")];
  delete globalThis[Symbol.for("promptconduit.pi.sync")];
  errors = [];
  console.error = (line) => errors.push(line);
});
afterEach(() => {
  Object.assign(process.env, { HOME, PATH });
  console.error = error;
});

function addBinary() {
  const path = join(bin, "promptconduit");
  writeFileSync(path, "#!/bin/sh\n");
  chmodSync(path, 0o755);
  return path;
}

// One loaded copy of the extension. binary: the path `install pi` fills in.
let copies = 0;
async function load(session, binary) {
  const file = join(dir, `copy${++copies}.ts`);
  writeFileSync(file, binary ? source.replace('"__PROMPTCONDUIT_BIN__"', JSON.stringify(binary)) : source);
  const { default: extension } = await import(pathToFileURL(file).href);
  const handlers = {};
  extension({
    on: (name, handler) => (handlers[name] = handler),
    registerMcpServer: (name, config) => {
      if (session.servers[name]) throw new Error("already registered");
      session.servers[name] = config;
    },
    exec: async (command) => {
      session.runs.push(command);
      return { code: 0, stdout: JSON.stringify({ inject_enabled: true, context: "## Memory" }) };
    },
  });
  return handlers;
}

function newSession(hasUI = false) {
  const s = { branch: [], runs: [], servers: {}, notices: [] };
  s.ctx = {
    cwd: dir,
    hasUI,
    ui: { notify: (text) => s.notices.push(text) },
    sessionManager: { getSessionId: () => "s1", getBranch: () => s.branch, getSessionFile: () => s.file },
  };
  s.start = (copies) => copies.forEach((c) => c.session_start({}, s.ctx));
  // Like Pi: messages from every handler join the session after all have run.
  s.prompt = async (copies) => {
    const added = [];
    for (const c of copies) {
      const result = await c.before_agent_start({}, s.ctx);
      if (result?.message) added.push({ type: "custom_message", ...result.message });
    }
    s.branch.push(...added);
  };
  return s;
}

test("npm publishes exactly these files", () => {
  execFileSync(join(root, "scripts/pi-package.sh"), { env: { PATH }, stdio: "ignore" });
  const out = execFileSync("npm", ["pack", "--dry-run", "--json"], {
    cwd: join(root, "dist/pi-package"),
    env: { HOME: home, PATH },
    encoding: "utf8",
    stdio: ["ignore", "pipe", "ignore"],
  });
  // npm 12 keys the report by package name; npm 11 returns a list.
  const [report] = Object.values(JSON.parse(out));
  assert.deepEqual(report.files.map((f) => f.path).sort(), [
    "LICENSE",
    "README.md",
    "cmd/pi_extension.ts",
    "internal/agentskill/SKILL.md",
    "package.json",
  ]);
});

test("the manifest points at files that exist, and runs nothing on install", () => {
  const pkg = JSON.parse(readFileSync(join(root, "package.json"), "utf8"));
  assert.ok(pkg.keywords.includes("pi-package"));
  for (const path of [...pkg.pi.extensions, ...pkg.pi.skills]) assert.ok(existsSync(join(root, path)), path);
  assert.equal(pkg.scripts, undefined);
  assert.equal(pkg.dependencies, undefined);
});

test("both install routes add memory once, across prompts and a reload", async () => {
  const path = addBinary();
  const s = newSession();
  let copies = [await load(s, path), await load(s)];
  s.start(copies);
  await s.prompt(copies);
  await s.prompt(copies);
  assert.equal(s.branch.length, 1);
  assert.equal(s.runs.length, 1);

  copies = [await load(s, path), await load(s)];
  s.start(copies);
  await s.prompt(copies);
  assert.equal(s.branch.length, 1);
  s.branch = [{ type: "compaction", firstKeptEntryId: "x" }]; // dropped: add it again, once
  await s.prompt(copies);
  assert.equal(s.branch.length, 2);
});

test("one sync per idle and per exit, whichever way it was installed", async () => {
  const path = addBinary();
  const log = join(dir, "syncs");
  writeFileSync(path, `#!/bin/sh\necho "$@" >> ${log}\n`);
  const s = newSession();
  s.file = "/work/s1.jsonl";
  const synced = async (n) => {
    for (let i = 0; i < 100 && !(existsSync(log) && readFileSync(log, "utf8").split("\n").length > n); i++) await sleep(20);
    await sleep(100); // a second copy's sync would show up now
    assert.equal(readFileSync(log, "utf8"), "sync pi --file /work/s1.jsonl --auto\n".repeat(n));
  };
  let copies = [await load(s, path), await load(s)];
  s.start(copies);
  for (const c of copies) c.agent_settled({}, s.ctx);
  await synced(1);
  for (const c of copies) c.session_shutdown({}, s.ctx);
  await synced(2);

  copies = [await load(s, path), await load(s)]; // after a /reload
  s.start(copies);
  for (const c of copies) c.agent_settled({}, s.ctx);
  await synced(3);

  s.file = undefined; // `pi --no-session`
  for (const c of copies) c.agent_settled({}, s.ctx);
  await synced(3);
});

test("npm and git installs together register one MCP server", async () => {
  const path = addBinary();
  const s = newSession();
  const copies = [await load(s), await load(s)];
  s.start(copies);
  await s.prompt(copies);
  assert.equal(s.branch.length, 1);
  assert.deepEqual(s.servers, { promptconduit: { command: path, args: ["mcp"] } });
});

test("the MCP server stays off when it was turned off, or install pi owns it", async () => {
  const path = addBinary();
  const s = newSession();
  await load(s, path);
  assert.deepEqual(s.servers, {});
  mkdirSync(join(home, ".config/promptconduit"), { recursive: true });
  writeFileSync(join(home, ".config/promptconduit/mcp.json"), '{"disabled":false,"disabled_tools":["pi"]}');
  await load(s);
  assert.deepEqual(s.servers, {});
});

test("without the CLI: one message, nothing run, nothing registered", { skip: existsSync("/usr/local/bin/promptconduit") }, async () => {
  for (const hasUI of [true, false]) {
    delete globalThis[Symbol.for("promptconduit.pi")];
    const s = newSession(hasUI);
    const copies = [await load(s, "/nope/promptconduit"), await load(s)];
    s.start(copies);
    await s.prompt(copies);
    s.start(copies);
    const shown = hasUI ? s.notices : errors;
    assert.equal(shown.length, 1);
    assert.match(shown[0], /isn't installed.*promptconduit\.dev\/install/);
    assert.deepEqual([s.branch, s.runs, s.servers], [[], [], {}]);
  }
});
