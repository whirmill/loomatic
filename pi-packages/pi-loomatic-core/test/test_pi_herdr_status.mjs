#!/usr/bin/env node
// Hermetic test of loomatic-core's herdr-status.ts and activity.ts: Pi's activity and running waits reported
// to Herdr as pane metadata (fake Pi event bus, captured requests, no socket), the allowlist (no arguments,
// secrets or URLs), its subcommand list equal to mux-job's, and lane_wait/job_wait announcing their waits.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { createServer } from "node:net";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../..");
const pkg = path.join(root, "pi-packages/pi-loomatic-core");
const { toolActivity, summarizeCommand, SUBCOMMAND_PROGRAMS } = await import(`${pkg}/activity.ts`);
const { createHerdrStatus, tokensFor, enabled, SOURCE, WAIT_EVENT } = await import(`${pkg}/herdr-status.ts`);

const HERDR_ENV = { HERDR_ENV: "1", HERDR_SOCKET_PATH: "/nonexistent/herdr.sock", HERDR_PANE_ID: "w1:p3" };
const tick = () => new Promise((resolve) => setImmediate(resolve));

function fakePi() {
  const handlers = new Map();
  const bus = new Map();
  return {
    handlers,
    on(name, fn) { handlers.set(name, [...(handlers.get(name) ?? []), fn]); },
    events: {
      on(name, fn) { bus.set(name, [...(bus.get(name) ?? []), fn]); },
      emit(name, data) { for (const fn of bus.get(name) ?? []) fn(data); },
    },
    async fire(name, event = {}, ctx = {}) {
      for (const fn of handlers.get(name) ?? []) await fn(event, ctx);
      await tick();
      await tick();
    },
  };
}

function setup(env = HERDR_ENV) {
  const sent = [];
  const pi = fakePi();
  createHerdrStatus({ env, send: async (request) => { sent.push(request); }, cwd: () => "/work/repo", home: "/home/u" })(pi);
  return { pi, sent, tokens: () => sent.map((request) => request.params.tokens) };
}

// ---- activity allowlist --------------------------------------------------------------------------------------

{
  const cwd = "/work/repo";
  const cases = [
    ["read", { path: "/work/repo/docs/mux.md" }, "Reading docs/mux.md"],
    ["edit", { path: "/home/u/.zshrc" }, "Editing ~/.zshrc"],
    ["write", {}, "Writing file"],
    ["grep", { pattern: "password=hunter2" }, "Searching files"],
    ["bash", { command: "git status --short" }, "Running git status"],
    ["bash", { command: "PGPASSWORD=s3cret psql -h db -c 'select 1'" }, "Running psql"],
    ["bash", { command: "env TOKEN=x lane-heavy pnpm test -- --token=abc" }, "Running pnpm test"],
    ["bash", { command: "curl -H 'Authorization: Bearer x' https://example.com/?key=1" }, "Running curl"],
    ["bash", { command: "https://evil.example/x" }, "Running command"],
    ["bash", { command: "redis-cli -a hunter2 ping" }, "Running redis-cli"],
    ["bash", { command: "docker login -p hunter2 registry" }, "Running docker login"],
    ["bash", { command: "timeout 30 make check" }, "Running make check"],
    ["bash", { command: "loomem search \"secret terms\"" }, "Running loomem search"],
    ["bash", { command: "# comment\nnice -n 5 python3 bench.py" }, "Running python3"],
    ["web_search", { query: "secret thing" }, "Searching the web"],
    ["lane_wait", { lane: "herdr-parity", prompt: "go" }, "Sending to lane herdr-parity"],
    ["lane_wait", { lane: "herdr-parity", brief: true }, "Sending to lane herdr-parity"],
    ["lane_wait", { lane: "herdr-parity" }, "Waiting for lane herdr-parity"],
    ["job_wait", { jobs: ["build"] }, "Arming a job wait"],
    ["job_run", { name: "build", command: "TOKEN=hunter2 make release" }, "Starting a job"],
    ["some_mcp_tool", { token: "x" }, "Running some mcp tool"],
  ];
  for (const [tool, args, expected] of cases) {
    assert.equal(toolActivity(tool, args, cwd, "/home/u"), expected, `${tool} ${JSON.stringify(args)}`);
    assert.ok(!toolActivity(tool, args, cwd, "/home/u").includes("hunter2"));
  }
  assert.equal(summarizeCommand(""), undefined);
  assert.equal(summarizeCommand("$CMD run"), undefined);
}

// The subcommand allowlist matches loomux-job's (tools/loomux/internal/job/store.go).
{
  const core = readFileSync(path.join(root, "tools/loomux/internal/job/store.go"), "utf8");
  const block = core.match(/SubcommandPrograms\[name\] = true[\s\S]*$/) && core.match(/range strings\.Fields\(`(agent-memory[\s\S]*?)`\)/);
  assert.ok(block, "SubcommandPrograms in store.go");
  assert.deepEqual([...SUBCOMMAND_PROGRAMS].sort(), block[1].split(/\s+/).filter(Boolean).sort());
}

// ---- tokens ------------------------------------------------------------------------------------------------

assert.deepEqual(tokensFor(false, [], []), { activity: null, waits: null });
assert.deepEqual(tokensFor(true, [], []), { activity: "Thinking", waits: null });
assert.deepEqual(tokensFor(true, ["Reading a", "Running git status"], ["job-build"]),
  { activity: "Running git status (+1 more) · waiting: job-build", waits: "waiting: job-build" });
assert.deepEqual(tokensFor(false, [], ["lane-x", "job-y"]), { activity: "waiting: lane-x, job-y", waits: "waiting: lane-x, job-y" });

// ---- gating ------------------------------------------------------------------------------------------------

assert.equal(enabled(HERDR_ENV), true);
assert.equal(enabled({ ...HERDR_ENV, PI_HERDR_STATUS: "0" }), false);
assert.equal(enabled({ ...HERDR_ENV, HERDR_ENV: "" }), false);
assert.equal(enabled({ HERDR_ENV: "1", HERDR_SOCKET_PATH: "/s" }), false);
{
  const { pi } = setup({ REX_BLOCK: "block:1" });
  assert.equal(pi.handlers.size, 0, "outside Herdr it registers nothing");
}
{
  const { pi, sent } = setup();
  await pi.fire("session_start", {}, { mode: "rpc", isIdle: () => true });
  await pi.fire("agent_start");
  assert.equal(sent.length, 0, "RPC/print modes report nothing");
}

// ---- lifecycle ---------------------------------------------------------------------------------------------

{
  const { pi, sent, tokens } = setup();
  await pi.fire("session_start", {}, { mode: "tui", isIdle: () => true });
  assert.equal(sent.length, 0, "idle with no waits: nothing to clear yet");
  await pi.fire("agent_start");
  await pi.fire("tool_execution_start", { toolCallId: "t1", toolName: "bash", args: { command: "git push origin main --force" } });
  pi.events.emit(WAIT_EVENT, { active: true, lane: "job-build", label: "Waiting for job build" });
  await tick(); await tick();
  await pi.fire("tool_execution_end", { toolCallId: "t1" });
  await pi.fire("agent_settled", {}, { isIdle: () => true });
  pi.events.emit(WAIT_EVENT, { active: false, lane: "job-build" });
  await tick(); await tick();
  assert.deepEqual(tokens(), [
    { activity: "Thinking", waits: null },
    { activity: "Running git push", waits: null },
    { activity: "Running git push · waiting: job-build", waits: "waiting: job-build" },
    { activity: "Thinking · waiting: job-build", waits: "waiting: job-build" },
    { activity: "waiting: job-build", waits: "waiting: job-build" },
    { activity: null, waits: null },
  ]);
  for (const request of sent) {
    assert.equal(request.method, "pane.report_metadata");
    assert.equal(request.params.pane_id, "w1:p3");
    assert.equal(request.params.source, SOURCE);
    assert.equal(SOURCE, "loomatic:pi-status");
    assert.equal(request.params.applies_to_source, "herdr:pi");
  }
  const seqs = sent.map((request) => request.params.seq);
  assert.deepEqual(seqs, [...seqs].sort((a, b) => a - b));
  // A settle while Pi still works (a queued follow-up) keeps the activity.
  await pi.fire("agent_start");
  const before = sent.length;
  await pi.fire("agent_settled", {}, { isIdle: () => false });
  assert.equal(sent.length, before);
  // Shutdown clears everything.
  pi.events.emit(WAIT_EVENT, { active: true, lane: "lane-x" });
  await pi.fire("session_shutdown");
  assert.deepEqual(tokens().at(-1), { activity: null, waits: null });
}

// Shutdown waits for its clear to go out, with a send in flight or none: a send that takes time (a socket) must
// not let session_shutdown resolve, and Pi exit, before the clear is delivered.
{
  const fire = async (pi, name, ctx = {}) => { for (const fn of pi.handlers.get(name) ?? []) await fn({}, ctx); };
  for (const inFlight of [true, false]) {
    const completed = [];
    const pi = fakePi();
    const send = (request) => new Promise((resolve) => setTimeout(() => {
      completed.push(request.params.tokens);
      resolve();
    }, 20));
    createHerdrStatus({ env: HERDR_ENV, send, cwd: () => "/" })(pi);
    await fire(pi, "session_start", { mode: "tui", isIdle: () => false });
    if (!inFlight) await new Promise((resolve) => setTimeout(resolve, 60));
    await fire(pi, "session_shutdown");
    assert.deepEqual(completed, [{ activity: "Thinking", waits: null }, { activity: null, waits: null }],
      `shutdown ${inFlight ? "behind a send in flight" : "with none in flight"} waits for its clear`);
  }
  // A send that fails loses that report only: the next one still goes out.
  const sent = [];
  const pi = fakePi();
  let first = true;
  createHerdrStatus({ env: HERDR_ENV, send: async (request) => {
    if (first) { first = false; throw new Error("socket gone"); }
    sent.push(request.params.tokens);
  }, cwd: () => "/" })(pi);
  await fire(pi, "session_start", { mode: "tui", isIdle: () => false });
  await fire(pi, "session_shutdown");
  assert.deepEqual(sent, [{ activity: null, waits: null }]);
}

// The real socket transport: one newline-delimited JSON request to HERDR_SOCKET_PATH.
{
  const dir = mkdtempSync(path.join(tmpdir().length < 60 ? tmpdir() : "/tmp", "phs-"));
  const sock = path.join(dir, "h.sock");
  const received = [];
  const server = createServer((conn) => {
    let buffer = "";
    conn.on("data", (chunk) => {
      buffer += chunk;
      if (buffer.includes("\n")) {
        received.push(JSON.parse(buffer.split("\n")[0]));
        conn.end(`${JSON.stringify({ id: "x", result: { type: "ok" } })}\n`);
      }
    });
  });
  await new Promise((resolve) => server.listen(sock, resolve));
  const pi = fakePi();
  createHerdrStatus({ env: { ...HERDR_ENV, HERDR_SOCKET_PATH: sock }, cwd: () => "/" })(pi);
  await pi.fire("session_start", {}, { mode: "tui", isIdle: () => false });
  for (let i = 0; i < 50 && received.length === 0; i += 1) await new Promise((resolve) => setTimeout(resolve, 20));
  server.close();
  rmSync(dir, { recursive: true, force: true });
  assert.equal(received.length, 1);
  assert.deepEqual(received[0].params.tokens, { activity: "Thinking", waits: null });
}

// ---- lane_wait and job_wait announce their waits on the shared event ----------------------------------------

{
  const index = readFileSync(path.join(pkg, "index.ts"), "utf8");
  assert.match(index, /export const WAIT_EVENT = "mux:lane-wait";/);
  // armed (lane_wait), ended (lane_wait and job_wait), job_wait armed, shutdown
  assert.ok((index.match(/pi\.events\.emit\(WAIT_EVENT/g) ?? []).length >= 5, "every wait start and end is announced");
  const manifest = JSON.parse(readFileSync(path.join(pkg, "package.json"), "utf8"));
  assert.ok(manifest.pi.extensions.includes("./herdr-status.ts"));
  for (const file of ["activity.ts", "herdr-status.ts"]) assert.ok(manifest.files.includes(file), file);
}

console.log("pi herdr-status tests passed");
