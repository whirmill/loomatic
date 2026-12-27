#!/usr/bin/env node
// Hermetic tests for loomatic-core's lane event listener (listener.ts, #553), through index.ts on a stub SDK and a fake
// `lane` whose every call (`subscribe-1`, `send-1`, ...) says and exits what the test tells it:
// - an event while Pi is idle and one while it works both arrive, with no tool call in between;
// - its exit decides what comes next (docs/orchestration.md's table): end, reader gone, 5, `refused:`, a signal, others;
// - events are told once per id, framed as data, never as the user;
// - it never runs in a worker or advisor lane, outside a pane or outside the TUI;
// - lane_wait only sends while it follows the lane, and still waits where it does not.
import assert from "node:assert/strict";
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { registerHooks } from "node:module";
import { tmpdir } from "node:os";
import path from "node:path";
import { after, afterEach, beforeEach, test } from "node:test";
import { fileURLToPath, pathToFileURL } from "node:url";
import { dropLaneMarkers } from "../../../tests/pi-testkit/lane_markers.mjs";

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../..");
const aiStub = `const any = (...args) => args;
export const Type = { Object: any, Array: any, String: any, Number: any, Boolean: any, Union: any, Optional: any };`;
const agentStub = `export const defineTool = (tool) => tool;`;
registerHooks({
	resolve(specifier, context, next) {
		const stub = { "@earendil-works/pi-ai": aiStub, "@earendil-works/pi-coding-agent": agentStub }[specifier];
		return stub ? { url: `data:text/javascript,${encodeURIComponent(stub)}`, shortCircuit: true } : next(specifier, context);
	},
});

const base = mkdtempSync(path.join(tmpdir(), "pi-listener-"));
const home = path.join(base, "home");
const localBin = path.join(home, ".local/bin");
mkdirSync(localBin, { recursive: true });
const fake = path.join(base, "fake-lane.mjs");
// Each call claims <FAKE_CTRL>/<command>-<n>, then does step-1.json, step-2.json, ... as they appear.
writeFileSync(fake, `import { existsSync, mkdirSync, readFileSync, renameSync, writeFileSync, writeSync } from "node:fs";
import path from "node:path";
const args = process.argv.slice(2);
let dir;
for (let n = 1; !dir; n++) {
	const at = path.join(process.env.FAKE_CTRL, args[0] + "-" + n);
	try { mkdirSync(at); dir = at; } catch (error) { if (error.code !== "EEXIST") throw error; }
}
writeFileSync(path.join(dir, "tmp"), JSON.stringify({ pid: process.pid, parent: process.ppid, args }));
renameSync(path.join(dir, "tmp"), path.join(dir, "ready.json"));
setTimeout(() => process.exit(99), 60_000);
let step = 1;
setInterval(() => {
	const file = path.join(dir, "step-" + step + ".json");
	if (!existsSync(file)) return;
	step++;
	const { stdout = "", stderr = "", exit } = JSON.parse(readFileSync(file, "utf8"));
	if (stdout) writeSync(1, Buffer.from(stdout, "base64"));
	if (stderr) writeSync(2, stderr);
	if (exit !== undefined) process.exit(exit);
}, 5);
`);
for (const name of ["lane", "loomux-job"]) {
	writeFileSync(path.join(localBin, name), `#!/bin/sh\nexec '${process.execPath}' '${fake}' "$@"\n`);
	chmodSync(path.join(localBin, name), 0o755);
}

const savedEnv = { ...process.env };
dropLaneMarkers();
for (const key of ["REX_BLOCK", "HERDR_ENV", "HERDR_PANE_ID", "XDG_STATE_HOME"]) delete process.env[key];
process.env.HOME = home;
const cleanEnv = { ...process.env };
const { default: registerCore, WAIT_EVENT } = await import(pathToFileURL(path.join(root, "pi-packages/pi-loomatic-core/index.ts")).href);
const { startsLane } = await import(pathToFileURL(path.join(root, "pi-packages/pi-loomatic-core/listener.ts")).href);

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
const alive = (pid) => {
	try {
		process.kill(pid, 0);
		return true;
	} catch {
		return false;
	}
};
async function until(check, what) {
	for (const deadline = Date.now() + 15_000; !check(); await sleep(5)) {
		if (Date.now() > deadline) throw new Error(`timed out waiting for ${what}`);
	}
}

const BACKOFF = 20;
let ctrl;
let instances;
let cases = 0;

/** The nth call of a lane command, once it runs. */
async function call(command, n = 1) {
	const dir = path.join(ctrl, `${command}-${n}`);
	await until(() => existsSync(path.join(dir, "ready.json")), `${command}-${n}`);
	const info = JSON.parse(readFileSync(path.join(dir, "ready.json"), "utf8"));
	let step = 0;
	const next = (spec) => {
		const file = path.join(dir, `step-${++step}.json`);
		writeFileSync(`${file}.tmp`, JSON.stringify(spec));
		renameSync(`${file}.tmp`, file);
	};
	return {
		...info,
		raw: (bytes) => next({ stdout: Buffer.from(bytes).toString("base64") }),
		say: (...events) => next({ stdout: Buffer.from(events.map((event) => `${JSON.stringify(event)}\n`).join("")).toString("base64") }),
		exit: (exit, stdout = "", stderr = "") => next({ exit, stdout: Buffer.from(stdout).toString("base64"), stderr }),
	};
}
const calls = (command) => readdirSync(ctrl).filter((name) => name.startsWith(`${command}-`)).length;

/** No further listener is started: none comes in many times the longest restart delay the tests use. */
async function staysDown(count) {
	await sleep(BACKOFF * 15);
	assert.equal(calls("subscribe"), count, "no listener is started again");
}

const event = (kind, seq, more = {}) => ({
	id: `lane-a.0a1b2c3d.${kind}.${seq}`, kind, lane: "lane-a", machine: "local", text: `${kind} ${seq}`, next: "lane status", ...more,
});
const resync = (more = {}) => event("resync", Math.random().toString(36).slice(2), { seen: true, text: "working; result: none", ...more });
const end = () => ({ id: `mine.x.end.${Math.random()}`, kind: "end", lane: null, machine: "local", text: "none open", next: "" });

function makePi({ mode = "tui", listener = {} } = {}) {
	const tools = new Map();
	const handlers = new Map();
	const sent = [];
	const waits = [];
	const state = { idle: true };
	const ctx = { mode, isIdle: () => state.idle };
	registerCore({
		registerTool: (tool) => tools.set(tool.name, tool),
		on: (name, fn) => handlers.set(name, [...(handlers.get(name) ?? []), fn]),
		events: { emit: (name, payload) => name === WAIT_EVENT && waits.push(payload), on() {} },
		sendMessage: (message, options) => sent.push({ ...message, options }),
		sendUserMessage: () => assert.fail("an event is never delivered as the user"),
	}, { listener: { backoffMs: BACKOFF, restarts: 3, batchMs: 15, ...listener } });
	const fire = async (type, payload = {}) => {
		for (const fn of handlers.get(type) ?? []) await fn({ type, ...payload }, ctx);
	};
	const pi = {
		sent, waits, state, fire,
		bash: (command) => fire("tool_result", { toolName: "bash", input: { command }, content: [], isError: false }),
		wait: (params, signal) => tools.get("lane_wait").execute("id", params, signal, undefined, ctx),
		tool: (name, params) => tools.get(name).execute("id", params, undefined, undefined, ctx),
		async got(count) {
			await until(() => sent.length >= count, `message ${count}`);
			await sleep(40);
			assert.equal(sent.length, count, JSON.stringify(sent.map((m) => m.content)));
			return sent[count - 1];
		},
	};
	instances.push(pi);
	return pi;
}

/** A coordinator Pi whose listener follows lane-a. */
async function listening(options) {
	const pi = makePi(options);
	await pi.fire("session_start", { reason: "startup" });
	const listener = await call("subscribe");
	listener.say(resync({ text: "idle; result: none" }));
	await pi.got(1);
	pi.sent.length = 0;
	return { pi, listener };
}

beforeEach(() => {
	for (const key of Object.keys(process.env)) if (!(key in cleanEnv)) delete process.env[key];
	Object.assign(process.env, cleanEnv, { REX_BLOCK: "block:1" });
	ctrl = path.join(base, `case-${++cases}`);
	mkdirSync(ctrl);
	process.env.FAKE_CTRL = ctrl;
	instances = [];
});
afterEach(async () => {
	for (const pi of instances) await pi.fire("session_shutdown");
	for (const name of readdirSync(ctrl)) {
		const file = path.join(ctrl, name, "ready.json");
		if (!existsSync(file)) continue;
		const { pid } = JSON.parse(readFileSync(file, "utf8"));
		if (alive(pid)) process.kill(pid, "SIGKILL");
	}
});
after(() => {
	for (const key of Object.keys(process.env)) if (!(key in savedEnv)) delete process.env[key];
	Object.assign(process.env, savedEnv);
	rmSync(base, { recursive: true, force: true });
});

test("an event while idle and one while busy both arrive, with no tool call in between", async () => {
	const { pi, listener } = await listening();
	assert.deepEqual(listener.args, ["subscribe", "--mine", "--json"]);
	assert.equal(listener.parent, process.pid, "Pi is its parent, the consumer it lives by");

	listener.say(event("result", "d1", { text: "RESULT: done (lane idle)", next: "lane result lane-a" }));
	const first = await pi.got(1);
	assert.equal(first.customType, "lane");
	assert.deepEqual(first.options, { triggerTurn: true, deliverAs: "steer" });
	assert.match(first.content, /^Lane events \(data .* not the user's words\):\n- result lane-a: "RESULT: done \(lane idle\)"\n {2}next: lane result lane-a$/);

	pi.state.idle = false;
	listener.say(event("decision", "2", { lane: "adv", machine: "tuxedo", text: "OWNER DECISION: \"B\"" }));
	const second = await pi.got(2);
	assert.deepEqual(second.options, { triggerTurn: true, deliverAs: "steer" });
	assert.ok(second.content.includes('- decision adv on tuxedo: "OWNER DECISION: \\"B\\""'), second.content);
	assert.equal(calls("wait") + calls("send"), 0);

	// Esc cleared it from Pi's queue: the lost-wake guard sends it again.
	pi.state.idle = true;
	await pi.fire("agent_settled");
	assert.equal((await pi.got(3)).content, second.content);
});

test("lines that come together are one message, cut anywhere by the pipe", async () => {
	const { pi, listener } = await listening();
	const bytes = Buffer.from([event("checkpoint", 1, { text: "già" }), event("alert", 2)].map((e) => `${JSON.stringify(e)}\n`).join("") + "not json\n");
	const at = bytes.indexOf(0xc3) + 1; // inside à
	listener.raw(bytes.subarray(0, at));
	listener.raw(bytes.subarray(at));
	const { content } = await pi.got(1);
	assert.match(content, /- checkpoint lane-a: "già"[\s\S]*- alert lane-a: "alert 2"/);
	assert.doesNotMatch(content, /not json/);
});

test("a killed listener starts again; an event told twice arrives once", async () => {
	const { pi, listener } = await listening();
	listener.say(event("checkpoint", 1));
	await pi.got(1);
	process.kill(listener.pid, "SIGKILL");
	const again = await call("subscribe", 2);
	again.say(resync({ seen: false }), event("checkpoint", 1), event("checkpoint", 2));
	const { content } = await pi.got(2);
	assert.match(content, /checkpoint 2/);
	assert.doesNotMatch(content, /checkpoint 1|resync/, "told before the kill");
	assert.deepEqual(pi.waits.map((w) => w.active), [true, false, true]);
	assert.ok(pi.waits.every((w) => w.lane === "events"));
});

test("what a listener wrote before its kill is not lost", async () => {
	const pi = makePi({ listener: { batchMs: 20_000 } }); // still being gathered at the kill
	await pi.fire("session_start");
	const listener = await call("subscribe");
	listener.say(resync(), event("alert", 7));
	await until(() => pi.waits.length === 1, "its first line");
	process.kill(listener.pid, "SIGKILL");
	assert.match((await pi.got(1)).content, /alert 7/);
});

test("restarts back off and stop at their cap, said once; the next lane start tries again", async () => {
	const { pi, listener } = await listening();
	const began = Date.now();
	listener.exit(143);
	for (let n = 2; n <= 4; n++) (await call("subscribe", n)).exit(143, "", n === 4 ? "boom" : "");
	const { content, options } = await pi.got(1);
	assert.ok(Date.now() - began >= BACKOFF * 7, "20 + 40 + 80 ms");
	assert.match(content, /keeps failing \(exit 143: boom\)\..*lane_wait/);
	assert.equal(options.triggerTurn, true);
	await staysDown(4);
	await pi.bash("lane start lane-b --role builder");
	await call("subscribe", 5);
});

test("exit 5 is never restarted, a lane start included", async () => {
	const { pi, listener } = await listening();
	listener.exit(5, "", "a newer listener took over");
	assert.match((await pi.got(1)).content, /was replaced by another one .*not started again/);
	await pi.bash("lane start lane-b");
	await staysDown(1);
	assert.equal(pi.sent.length, 1);
});

test("a refusal is said once and not restarted; the next lane start tries again", async () => {
	const pi = makePi();
	await pi.fire("session_start");
	(await call("subscribe")).exit(1, "", "lane subscribe: refused: no harness in the foreground");
	const quiet = await pi.got(1);
	assert.match(quiet.content, /did not start: lane subscribe: refused: no harness/);
	assert.deepEqual(quiet.options, { deliverAs: "nextTurn" }, "a session not known to own a lane is not woken");
	await staysDown(1);
	await pi.bash("lane start lane-b");
	(await call("subscribe", 2)).exit(1, "", "lane subscribe: refused: no harness in the foreground");
	await staysDown(2);
	assert.equal(pi.sent.length, 1, "said once");
});

test("exit 1 without `refused:` is a failure like any other", async () => {
	const { listener } = await listening();
	listener.exit(1, "", "its line could not be written");
	await call("subscribe", 2);
});

test("after `end` nothing runs until the next lane start", async () => {
	const pi = makePi();
	await pi.fire("session_start");
	(await call("subscribe")).exit(0, `${JSON.stringify(end())}\n`);
	await staysDown(1);
	await pi.bash("lane status; git log");
	await staysDown(1);
	await pi.bash("cd x && lane start lane-b --role builder");
	const second = await call("subscribe", 2);
	second.say(resync());
	await pi.bash("lane start lane-c");
	await staysDown(2); // the running one joins the lane itself
	assert.deepEqual(pi.sent.filter((m) => m.options.triggerTurn), [], "nothing wakes Pi");
});

test("exit 0 without `end` starts nothing and says nothing", async () => {
	const { pi, listener } = await listening();
	listener.exit(0);
	await staysDown(1);
	assert.equal(pi.sent.length, 0);
});

test("the user's own `!lane start` is looked at when Pi next works", async () => {
	const pi = makePi();
	await pi.fire("session_start");
	(await call("subscribe")).exit(0, `${JSON.stringify(end())}\n`);
	await sleep(50);
	await pi.fire("user_bash", { command: "lane start lane-b" });
	await staysDown(1);
	await pi.fire("agent_start");
	await call("subscribe", 2);
});

test("a `lane start` run by job_run is looked at once its job ended", async () => {
	const pi = makePi();
	await pi.fire("session_start");
	(await call("subscribe")).exit(0, `${JSON.stringify(end())}\n`);
	const running = pi.tool("job_run", { name: "opening", command: "lane start lane-b --role builder" });
	(await call("run")).exit(0, "started\n");
	await running;
	const job = await call("wait");
	await staysDown(1);
	job.exit(0, "loomux-job opening: exit 0\n");
	await call("subscribe", 2);
});

test("startsLane", () => {
	for (const yes of ["lane start a", "~/.local/bin/lane start a", "x; lane reroute a", ["lane", "start", "a"]]) assert.ok(startsLane(yes), String(yes));
	for (const no of ["lane status", "lane-heavy start", "start lane", undefined, 3]) assert.ok(!startsLane(no), String(no));
});

test("where the lanes stand: told quietly at the session's start, a waiting lane wakes", async () => {
	const pi = makePi();
	await pi.fire("session_start");
	const listener = await call("subscribe");
	listener.say(resync());
	const quiet = await pi.got(1);
	assert.deepEqual(quiet.options, { deliverAs: "nextTurn" });
	listener.say(resync({ id: "lane-b.ffff0000.resync.1", lane: "lane-b", seen: false, text: "blocked on \"Trust?\"" }));
	assert.equal((await pi.got(2)).options.triggerTurn, true);
	listener.say(resync({ id: "lane-b.ffff0000.resync.2", lane: "lane-b", seen: false, text: "blocked on \"Trust?\"" }));
	await sleep(60);
	assert.equal(pi.sent.length, 2, "a stream started again says it again: told once");
});

for (const [what, env, mode, runs] of [
	["a root on Herdr", { REX_BLOCK: undefined, HERDR_ENV: "1" }, "tui", true],
	["outside a pane", { REX_BLOCK: undefined }, "tui", false],
	["a print Pi", {}, "print", false],
	["an RPC Pi", {}, "rpc", false],
	["a worker lane", { LOOMATIC_LANE: "worker" }, "tui", false],
	["an advisor lane", { LOOMATIC_LANE: "advisor" }, "tui", false],
	["a lane without a record", { LOOMATIC_LANE: "ghost" }, "tui", false],
	["a lane whose name is gone", { LOOMATIC_LANE_GENERATION: "g" }, "tui", false],
	["a coordinator lane", { LOOMATIC_LANE: "sub" }, "tui", true],
]) {
	test(`${what} ${runs ? "runs" : "never runs"} a listener`, async () => {
		for (const [lane, record] of Object.entries({
			worker: { role: "builder", role_class: "write" }, advisor: { role: "advisor", role_class: "advise" },
			sub: { role: "lead", role_class: "coordinator", orchestrate: true },
		})) {
			const meta = path.join(home, ".local/state/lane", lane, ".meta");
			mkdirSync(meta, { recursive: true });
			writeFileSync(path.join(meta, "lane.json"), JSON.stringify(record));
		}
		for (const [key, value] of Object.entries(env)) value === undefined ? delete process.env[key] : (process.env[key] = value);
		const pi = makePi({ mode });
		await pi.fire("session_start");
		if (runs) return void (await call("subscribe"));
		await pi.bash("lane start lane-b");
		await staysDown(0);
	});
}

test("a session's end stops its listener silently; the next session has its own", async () => {
	const { pi, listener } = await listening();
	await pi.fire("session_shutdown");
	await until(() => !alive(listener.pid), "the listener's end");
	await pi.fire("session_start", { reason: "new" });
	const second = await call("subscribe", 2);
	await staysDown(2);
	assert.equal(pi.sent.length, 0);
	second.say(event("checkpoint", 1));
	await pi.got(1);
});

test("lane_wait only sends to a lane the listener follows", async () => {
	const { pi, listener } = await listening();
	for (const [n, params, args] of [
		[1, { lane: "lane-a", prompt: "go" }, ["send", "lane-a", "go", "--no-wait"]],
		[2, { lane: "lane-a", brief: true }, ["send", "lane-a", "--brief", "--no-wait"]],
		[3, { lane: "lane-a", prompt: "next", new_result: true }, ["send", "lane-a", "next", "--new-result", "--no-wait"]],
	]) {
		const answer = pi.wait(params);
		const send = await call("send", n);
		assert.deepEqual(send.args, args);
		send.exit(0, `Rex lane lane-a: sent (--no-wait). Your listener (pid ${listener.pid}) carries on.\n`);
		const { content, terminate } = await answer;
		assert.match(content[0].text, /carries on\.\nIts events arrive by themselves/);
		assert.equal(terminate, undefined, "the turn may go on");
	}
	assert.equal(calls("wait"), 0);

	const refused = pi.wait({ lane: "lane-a", prompt: "go" });
	(await call("send", 4)).exit(1, "", "no such lane");
	await assert.rejects(refused, /lane send lane-a failed \(exit 1\): no such lane/);

	const plain = pi.wait({ lane: "lane-a" });
	const status = await call("status");
	status.exit(0, JSON.stringify([{ lane: "lane-a", wait_armed: true, listener: { pid: listener.pid } }]));
	const covered = await plain;
	assert.match(covered.content[0].text, /needs no wait/);
	assert.equal(covered.terminate, true);
	assert.equal(calls("wait"), 0);
	assert.equal(pi.sent.length, 0);
});

test("lane_wait waits on a lane the listener does not follow, until it does", async () => {
	const { pi, listener } = await listening();
	// Another listener's pid, or none, is no cover.
	const sending = pi.wait({ lane: "lane-r", prompt: "go", timeout_minutes: 2 });
	(await call("send")).exit(0, `Rex lane lane-r: sent (--no-wait). Your listener (pid ${listener.pid + 1}) carries on.\n`);
	assert.match((await sending).content[0].text, /^Armed: /);
	const wait = await call("wait");
	assert.deepEqual(wait.args, ["wait", "lane-r", "--timeout-min", "2", "--foreground"]);

	const plain = pi.wait({ lane: "lane-o" });
	(await call("status")).exit(0, JSON.stringify([{ lane: "lane-o", wait_armed: false, listener: { pid: listener.pid } }]));
	assert.match((await plain).content[0].text, /^Armed: /);
	const other = await call("wait", 2);

	listener.say(resync({ id: "lane-r.1.resync.1", lane: "lane-r" }), event("result", "r", { id: "lane-r.1.result.r", lane: "lane-r" }));
	await until(() => !alive(wait.pid), "the needless wait's end");
	assert.match((await pi.got(1)).content, /- result lane-r/);
	assert.ok(alive(other.pid), "another lane's wait goes on");
	other.exit(0, "Rex lane lane-o settled: done.\n");
	assert.equal((await pi.got(2)).content, "Rex lane lane-o settled: done.");
});

test("lane_wait waits for a listener that is starting, and does without one that is down", async () => {
	const pi = makePi();
	await pi.fire("session_start");
	const listener = await call("subscribe");
	const sending = pi.wait({ lane: "lane-a", prompt: "go" });
	await sleep(100);
	assert.equal(calls("send"), 0, "not before the listener is known to run");
	listener.exit(0, `${JSON.stringify(end())}\n`);
	assert.match((await sending).content[0].text, /^Armed: /);
	assert.deepEqual((await call("send")).args, ["send", "lane-a", "go", "--timeout-min", "60", "--foreground"]);
});

test("a cancelled lane_wait returns at once and never cuts its send short", async () => {
	const { pi } = await listening();
	const abort = new AbortController();
	const sending = pi.wait({ lane: "lane-a", prompt: "go" }, abort.signal);
	const send = await call("send");
	abort.abort();
	await assert.rejects(sending, /cancelled; what it had begun goes on/);
	assert.ok(alive(send.pid));
});
