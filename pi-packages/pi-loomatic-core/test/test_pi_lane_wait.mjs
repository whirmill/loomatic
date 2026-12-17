#!/usr/bin/env node
// Hermetic tests for loomatic-core's index.ts (lane_wait / job_wait) — issue #137:
// - Pi never kills a prior lane_wait child itself (prompt, result_file, plain re-arm).
// - Every live lane_wait child is tracked until its own close; any non-5 outcome (exit 0,
//   checkpoint exit 4, failure exit 1, external signal) of an older child is delivered even
//   when a newer child exists for that lane, regardless of which child closes first.
// - Exit 5 (REPLACED_EXIT) stays silent for both a replaced older wait and a sole wait.
// - Runtime state is per extension instance (two instances do not share lane_wait or job_wait
//   state, and shutting down one instance does not disturb the other).
// - session_shutdown kills every live child (including older waits on a lane) and silences
//   late closes across session generations.
// - The lane_wait surface (its brief/new_result options aside) and dedup/re-arm behavior stay unchanged.
// - brief / new_result (#234) map to `lane send --brief` / `--new-result`; conflicting combinations are refused
//   before anything runs.
//
// Deterministic synchronization: fake `lane` and `mux-job` CLIs block on per-invocation control
// files (atomic ready.json / release.json / exited-cleanly.json / signaled.txt), with no sleeps
// racing subprocess work.
import assert from "node:assert/strict";
import {
	chmodSync,
	existsSync,
	mkdirSync,
	mkdtempSync,
	readdirSync,
	readFileSync,
	renameSync,
	rmSync,
	writeFileSync,
} from "node:fs";
import { registerHooks } from "node:module";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import { dropLaneMarkers } from "../../../tests/pi-testkit/lane_markers.mjs";

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../..");
const indexTsPath = path.join(root, "pi-packages/pi-loomatic-core/index.ts");

// Stub Pi SDK packages so index.ts loads directly under Node's TypeScript type stripping
// without requiring an installed Pi SDK.
const aiStub = `
export const Type = {
	Object: (properties) => properties,
	Array: (items, options) => ({ items, options }),
	String: (options) => ({ type: "string", ...(options ?? {}) }),
	Number: (options) => ({ type: "number", ...(options ?? {}) }),
	Boolean: (options) => ({ type: "boolean", ...(options ?? {}) }),
	Optional: (schema) => ({ optional: true, schema }),
};`;
const agentStub = `export const defineTool = (tool) => tool;`;

registerHooks({
	resolve(specifier, context, next) {
		if (specifier === "@earendil-works/pi-ai") {
			return { url: `data:text/javascript,${encodeURIComponent(aiStub)}`, shortCircuit: true };
		}
		if (specifier === "@earendil-works/pi-coding-agent") {
			return { url: `data:text/javascript,${encodeURIComponent(agentStub)}`, shortCircuit: true };
		}
		return next(specifier, context);
	},
});

const base = mkdtempSync(path.join(tmpdir(), "pi-lane-wait-"));
const home = path.join(base, "home");
const localBin = path.join(home, ".local/bin");
const ctrlRoot = path.join(base, "ctrl");
mkdirSync(localBin, { recursive: true });
mkdirSync(ctrlRoot, { recursive: true });

// Fake CLI runner shared by ~/.local/bin/lane and ~/.local/bin/mux-job.
// Each invocation atomically claims <FAKE_CLI_CTRL>/<kind>-<seq>, installs a SIGTERM handler,
// publishes ready.json, and blocks until release.json appears.
const fakeCliScript = path.join(base, "fake-cli.mjs");
writeFileSync(
	fakeCliScript,
	`import { existsSync, mkdirSync, readFileSync, renameSync, watch, writeFileSync, writeSync } from "node:fs";
import path from "node:path";

const [kind, ...args] = process.argv.slice(2);
const ctrlDir = process.env.FAKE_CLI_CTRL;
if (!ctrlDir) {
	writeSync(2, "FAKE_CLI_CTRL not set\\n");
	process.exit(98);
}

function atomicWrite(file, content) {
	const tmp = \`\${file}.tmp.\${process.pid}.\${Math.random().toString(36).slice(2)}\`;
	writeFileSync(tmp, content);
	renameSync(tmp, file);
}

let seq = 0;
let callDir = "";
while (true) {
	seq += 1;
	callDir = path.join(ctrlDir, \`\${kind}-\${seq}\`);
	try {
		mkdirSync(callDir);
		break;
	} catch (error) {
		if (error && error.code === "EEXIST") continue;
		throw error;
	}
}

const ignoreSigterm = existsSync(path.join(ctrlDir, \`ignore-sigterm-\${kind}-\${seq}\`));
const signaledFile = path.join(callDir, "signaled.txt");
const onSigterm = () => {
	atomicWrite(signaledFile, "SIGTERM\\n");
	if (!ignoreSigterm) {
		process.off("SIGTERM", onSigterm);
		process.kill(process.pid, "SIGTERM");
	}
};
process.on("SIGTERM", onSigterm);

atomicWrite(
	path.join(callDir, "ready.json"),
	JSON.stringify({ kind, seq, pid: process.pid, args }),
);

const releaseFile = path.join(callDir, "release.json");
const exitedFile = path.join(callDir, "exited-cleanly.json");

let finished = false;
let watcher;
let pollTimer;
const guardTimer = setTimeout(() => process.exit(99), 60_000);

function maybeRelease() {
	if (finished || !existsSync(releaseFile)) return;
	finished = true;
	watcher?.close();
	clearInterval(pollTimer);
	clearTimeout(guardTimer);
	const spec = JSON.parse(readFileSync(releaseFile, "utf8"));
	const stdout = spec.stdout ?? "";
	const stderr = spec.stderr ?? "";
	const exitCode = spec.exitCode ?? 0;
	if (stdout) writeSync(1, stdout);
	if (stderr) writeSync(2, stderr);
	atomicWrite(exitedFile, JSON.stringify({ exitCode, pid: process.pid }));
	process.exit(exitCode);
}

try {
	watcher = watch(callDir, () => maybeRelease());
} catch {
	// Fall back to the polling interval below if fs.watch is unavailable.
}
pollTimer = setInterval(maybeRelease, 15);
maybeRelease();
`,
);

function writeWrapper(name, kind) {
	const target = path.join(localBin, name);
	const esc = (value) => `'${String(value).replace(/'/g, "'\\''")}'`;
	writeFileSync(target, `#!/bin/sh\nexec ${esc(process.execPath)} ${esc(fakeCliScript)} ${esc(kind)} "$@"\n`);
	chmodSync(target, 0o755);
}
writeWrapper("lane", "lane");
writeWrapper("mux-job", "job");

// Clean lane markers and point HOME + PATH to our temporary fake bin BEFORE importing index.ts
// so module-level homedir() lookups (if any) resolve to the fake ~/.local/bin/lane and mux-job.
const savedEnv = { ...process.env };
dropLaneMarkers();
process.env.HOME = home;
process.env.PATH = `${localBin}${path.delimiter}${process.env.PATH ?? "/usr/bin:/bin"}`;

const { default: registerCore, WAIT_EVENT } = await import(pathToFileURL(indexTsPath).href);

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

function atomicWrite(file, content) {
	const tmp = `${file}.tmp.${process.pid}.${Math.random().toString(36).slice(2)}`;
	writeFileSync(tmp, content);
	renameSync(tmp, file);
}

function alive(pid) {
	try {
		process.kill(pid, 0);
		return true;
	} catch {
		return false;
	}
}

async function until(check, what, ms = 15_000) {
	const deadline = Date.now() + ms;
	while (!check()) {
		if (Date.now() > deadline) throw new Error(`timed out waiting for ${what}`);
		await sleep(15);
	}
}

async function waitReady(ctrlDir, kind, seq) {
	const readyPath = path.join(ctrlDir, `${kind}-${seq}`, "ready.json");
	await until(() => existsSync(readyPath), `${kind}-${seq} ready.json`);
	const info = JSON.parse(readFileSync(readyPath, "utf8"));
	return {
		...info,
		dir: path.join(ctrlDir, `${kind}-${seq}`),
		signaledPath: path.join(ctrlDir, `${kind}-${seq}`, "signaled.txt"),
		exitedPath: path.join(ctrlDir, `${kind}-${seq}`, "exited-cleanly.json"),
		releasePath: path.join(ctrlDir, `${kind}-${seq}`, "release.json"),
	};
}

function releaseCall(call, spec = {}) {
	atomicWrite(call.releasePath, JSON.stringify({ exitCode: 0, stdout: "", stderr: "", ...spec }));
}

async function waitReaped(call) {
	await until(() => !alive(call.pid), `${call.kind}-${call.seq} (pid ${call.pid}) to be reaped`);
}

async function waitForCountOrSettled(getCount, expected, ms = 1500) {
	const deadline = Date.now() + ms;
	while (getCount() < expected && Date.now() < deadline) {
		await sleep(15);
	}
}

function makeInstance({ isIdle = () => true } = {}) {
	const tools = new Map();
	const handlers = new Map();
	const sent = [];
	const waitEvents = [];
	const pi = {
		registerTool(tool) {
			tools.set(tool.name, tool);
		},
		on(event, fn) {
			handlers.set(event, [...(handlers.get(event) ?? []), fn]);
		},
		events: {
			emit(event, payload) {
				if (event === WAIT_EVENT) waitEvents.push(payload);
			},
		},
		sendMessage(message, options) {
			sent.push({ message, options });
		},
	};
	registerCore(pi);
	const ctx = { isIdle };
	const fire = async (event, payload = {}, eventCtx = ctx) => {
		for (const fn of handlers.get(event) ?? []) {
			await fn({ type: event, ...payload }, eventCtx);
		}
	};
	return {
		tools,
		handlers,
		sent,
		waitEvents,
		ctx,
		fire,
		laneWait: (params, callCtx = ctx) => tools.get("lane_wait").execute("call", params, undefined, undefined, callCtx),
		jobWait: (params, callCtx = ctx) => tools.get("job_wait").execute("call", params, undefined, undefined, callCtx),
	};
}

function hasInactive(events, lane, fromIndex = 0) {
	return events.slice(fromIndex).some((ev) => ev.active === false && ev.lane === lane);
}

const results = [];
let caseCounter = 0;

async function runCase(name, fn) {
	caseCounter += 1;
	const ctrlDir = path.join(ctrlRoot, `case-${caseCounter}`);
	mkdirSync(ctrlDir, { recursive: true });
	process.env.FAKE_CLI_CTRL = ctrlDir;
	const instances = [];
	const track = (opts) => {
		const inst = makeInstance(opts);
		instances.push(inst);
		return inst;
	};
	try {
		await fn({ ctrlDir, track });
		results.push({ name, ok: true });
		console.log(`PASS ${name}`);
	} catch (error) {
		results.push({ name, ok: false, error });
		console.error(`FAIL ${name}`);
		console.error(error?.stack || String(error));
	} finally {
		// Shut down all instances and kill any still-running fake children so failures never leak processes.
		for (const inst of instances) {
			try {
				await inst.fire("session_shutdown");
			} catch {
				// Best-effort cleanup.
			}
		}
		if (existsSync(ctrlDir)) {
			for (const entry of readdirSync(ctrlDir)) {
				const ready = path.join(ctrlDir, entry, "ready.json");
				if (!existsSync(ready)) continue;
				try {
					const { pid } = JSON.parse(readFileSync(ready, "utf8"));
					if (alive(pid)) process.kill(pid, "SIGKILL");
				} catch {
					// Already exited.
				}
			}
		}
	}
}

try {
	// 1. Pi never kills a prior wait itself when a newer lane_wait runs (prompt, result_file, plain re-arm).
	await runCase("1. Pi never kills a prior wait itself", async ({ ctrlDir, track }) => {
		const inst = track();

		await inst.laneWait({ lane: "alpha", timeout_minutes: 1 });
		const c1 = await waitReady(ctrlDir, "lane", 1);
		assert.deepEqual(c1.args, ["wait", "alpha", "--timeout-min", "1", "--foreground"]);

		await inst.laneWait({ lane: "alpha", prompt: "continue", timeout_minutes: 2 });
		const c2 = await waitReady(ctrlDir, "lane", 2);
		assert.deepEqual(c2.args, ["send", "alpha", "continue", "--timeout-min", "2", "--foreground"]);
		assert.equal(existsSync(c1.signaledPath), false, "Pi must not send SIGTERM to prior wait on prompt");
		assert.equal(alive(c1.pid), true, "prior wait must remain alive when a prompt wait starts");

		const resultFile = path.join(ctrlDir, "result.md");
		await inst.laneWait({ lane: "alpha", result_file: resultFile, timeout_minutes: 3 });
		const c3 = await waitReady(ctrlDir, "lane", 3);
		assert.deepEqual(c3.args, ["wait", "alpha", "--until-file", resultFile, "--timeout-min", "3", "--foreground"]);
		assert.equal(existsSync(c1.signaledPath), false, "prior wait 1 must not be signaled on result_file");
		assert.equal(existsSync(c2.signaledPath), false, "prior wait 2 must not be signaled on result_file");
		assert.equal(alive(c1.pid), true, "prior wait 1 must remain alive on result_file");
		assert.equal(alive(c2.pid), true, "prior wait 2 must remain alive on result_file");

		// Releasing older waits with exit 5 proves each stayed alive until CLI replacement and stayed silent.
		for (const prior of [c1, c2]) {
			releaseCall(prior, { exitCode: 5, stdout: `replaced ${prior.seq} (exit 5)\n` });
			await waitReaped(prior);
			assert.equal(existsSync(prior.exitedPath), true, `wait ${prior.seq} must exit cleanly on its own`);
		}
		assert.equal(hasInactive(inst.waitEvents, "alpha"), false, "alpha stays active while wait 3 is still running");

		releaseCall(c3, { exitCode: 0, stdout: "Lane alpha settled: done.\n" });
		await waitReaped(c3);
		await until(() => inst.sent.length === 1 && hasInactive(inst.waitEvents, "alpha"), "wait 3 wake and inactive event");
		assert.equal(inst.sent.length, 1);
		assert.equal(inst.sent[0].message.content, "Lane alpha settled: done.");
	});

	// 2. Older child's non-5 outcomes are delivered even when a newer child exists for that lane.
	await runCase("2. older child's non-5 outcomes are delivered while a newer child is live", async ({ ctrlDir, track }) => {
		let idle = false;
		const inst = track({ isIdle: () => idle });

		// Subcase A: exit 0 while newer child is live, including lost-wake guard integration.
		await inst.laneWait({ lane: "alpha", timeout_minutes: 1 });
		const c1 = await waitReady(ctrlDir, "lane", 1);
		await inst.laneWait({ lane: "alpha", prompt: "follow-up", timeout_minutes: 1 });
		const c2 = await waitReady(ctrlDir, "lane", 2);

		releaseCall(c1, { exitCode: 0, stdout: "Lane alpha settled: done (from older wait).\n" });
		await waitReaped(c1);
		await waitForCountOrSettled(() => inst.sent.length, 1);

		assert.equal(inst.sent.length, 1, "older child's exit 0 outcome must be delivered while newer child exists");
		assert.equal(inst.sent[0].message.customType, "lane");
		assert.equal(inst.sent[0].message.content, "Lane alpha settled: done (from older wait).");
		assert.deepEqual(inst.sent[0].options, { triggerTurn: true, deliverAs: "followUp" });
		assert.equal(typeof inst.sent[0].message.details?.wake, "string", "older child wake carries a lost-wake token");
		assert.equal(hasInactive(inst.waitEvents, "alpha"), false, "alpha must not emit active:false while newer wait is live");

		// Lost-wake guard (wake.ts): queued while busy and cleared before message_end -> re-sent once on settle.
		idle = true;
		await inst.fire("agent_settled", { aborted: true });
		assert.equal(inst.sent.length, 2, "lost-wake guard must re-deliver an older child's dropped wake");
		assert.equal(inst.sent[1].message.content, "Lane alpha settled: done (from older wait).");
		assert.notEqual(inst.sent[1].message.details.wake, inst.sent[0].message.details.wake);
		await inst.fire("message_end", {
			message: { role: "custom", customType: "lane", content: inst.sent[1].message.content, details: inst.sent[1].message.details },
		});
		await inst.fire("agent_settled", { aborted: false });
		assert.equal(inst.sent.length, 2, "delivered wake is not re-sent again");

		releaseCall(c2, { exitCode: 0, stdout: "Lane alpha settled: done (from newer wait).\n" });
		await waitReaped(c2);
		await until(() => inst.sent.length === 3 && hasInactive(inst.waitEvents, "alpha"), "newer wait wake and inactive event");
		assert.equal(inst.sent[2].message.content, "Lane alpha settled: done (from newer wait).");

		// Subcase B: older checkpoint (exit 4), older failure (exit 1, empty stdout), and older external signal
		// while a newer child is still running on the same lane.
		await inst.laneWait({ lane: "beta", timeout_minutes: 1 });
		const b1 = await waitReady(ctrlDir, "lane", 3);
		await inst.laneWait({ lane: "beta", prompt: "p2", timeout_minutes: 1 });
		const b2 = await waitReady(ctrlDir, "lane", 4);
		await inst.laneWait({ lane: "beta", prompt: "p3", timeout_minutes: 1 });
		const b3 = await waitReady(ctrlDir, "lane", 5);
		await inst.laneWait({ lane: "beta", prompt: "p4", timeout_minutes: 1 });
		const b4 = await waitReady(ctrlDir, "lane", 6);

		releaseCall(b1, { exitCode: 4, stdout: "Rex lane beta: CHECKPOINT mid-task (still working)\n" });
		await waitReaped(b1);
		await waitForCountOrSettled(() => inst.sent.length, 4);
		assert.equal(inst.sent.length, 4, "older child's exit 4 checkpoint must be delivered");
		assert.equal(inst.sent[3].message.content, "Rex lane beta: CHECKPOINT mid-task (still working)");

		releaseCall(b2, { exitCode: 1, stdout: "", stderr: "transport error\n" });
		await waitReaped(b2);
		await waitForCountOrSettled(() => inst.sent.length, 5);
		assert.equal(inst.sent.length, 5, "older child's exit 1 failure must be delivered");
		assert.match(inst.sent[4].message.content, /^Lane beta: lane failed \(exit 1: transport error\)\./);

		// External signal (not from Pi) killing older child b3 must also wake Pi.
		process.kill(b3.pid, "SIGTERM");
		await waitReaped(b3);
		await waitForCountOrSettled(() => inst.sent.length, 6);
		assert.equal(inst.sent.length, 6, "older child killed externally by signal must deliver failure wake");
		assert.match(inst.sent[5].message.content, /^Lane beta: lane failed \(signal SIGTERM\)\./);

		assert.equal(hasInactive(inst.waitEvents, "beta"), false, "beta stays active until its last live child closes");

		releaseCall(b4, { exitCode: 0, stdout: "Lane beta: RESULT: done\n" });
		await waitReaped(b4);
		await until(() => inst.sent.length === 7 && hasInactive(inst.waitEvents, "beta"), "last beta child wake and inactive event");
		assert.equal(inst.sent[6].message.content, "Lane beta: RESULT: done");
	});

	// 3. Order independence: newer child closes first, older child still holds armed state and delivers outcome.
	await runCase("3. newer child closes first; older child still delivers outcome and holds active status", async ({ ctrlDir, track }) => {
		const inst = track();

		await inst.laneWait({ lane: "gamma", timeout_minutes: 1 });
		const c1 = await waitReady(ctrlDir, "lane", 1);
		await inst.laneWait({ lane: "gamma", prompt: "ping", timeout_minutes: 1 });
		const c2 = await waitReady(ctrlDir, "lane", 2);

		// Newer child closes first (e.g., exit 2 not armed).
		releaseCall(c2, { exitCode: 2, stdout: "lane wait: not armed (not a lane result)\n" });
		await waitReaped(c2);
		await until(() => inst.sent.length === 1, "newer child close wake");
		assert.equal(inst.sent[0].message.content, "lane wait: not armed (not a lane result)");

		// Older child is still live: gamma must stay active and plain lane_wait must see it as already armed.
		assert.equal(alive(c1.pid), true, "older child must still be alive after newer child closes");
		assert.equal(hasInactive(inst.waitEvents, "gamma"), false, "gamma must remain active while older child is live");
		const dedup = await inst.laneWait({ lane: "gamma", timeout_minutes: 1 });
		assert.equal(dedup.terminate, true);
		assert.match(dedup.content[0].text, /Already armed for gamma/);
		assert.equal(existsSync(path.join(ctrlDir, "lane-3")), false, "plain lane_wait must not spawn when older child is still live");

		releaseCall(c1, { exitCode: 0, stdout: "Lane gamma: RESULT: done\n" });
		await waitReaped(c1);
		await waitForCountOrSettled(() => inst.sent.length, 2);
		assert.equal(inst.sent.length, 2, "older child outcome must be delivered after newer child already closed");
		assert.equal(inst.sent[1].message.content, "Lane gamma: RESULT: done");
		await until(() => hasInactive(inst.waitEvents, "gamma"), "gamma inactive event after last child closes");
	});

	// 4. Exit 5 (REPLACED_EXIT) stays silent for both a replaced older wait and a sole externally replaced wait.
	await runCase("4. exit 5 (REPLACED_EXIT) stays silent", async ({ ctrlDir, track }) => {
		const inst = track();

		// Part A: older wait replaced by newer wait exits 5 cleanly (never killed by Pi) and stays silent.
		await inst.laneWait({ lane: "delta", timeout_minutes: 1 });
		const c1 = await waitReady(ctrlDir, "lane", 1);
		await inst.laneWait({ lane: "delta", prompt: "supersede", timeout_minutes: 1 });
		const c2 = await waitReady(ctrlDir, "lane", 2);

		releaseCall(c1, {
			exitCode: 5,
			stdout: "Lane delta: wait replaced by a newer wait (exit 5: not a lane result, ignore it).\n",
		});
		await waitReaped(c1);
		assert.equal(existsSync(c1.signaledPath), false, "replaced older wait must not have been killed by Pi");
		assert.equal(existsSync(c1.exitedPath), true, "replaced older wait must exit 5 on its own");
		assert.equal(hasInactive(inst.waitEvents, "delta"), false, "delta stays active while replacing wait runs");

		releaseCall(c2, { exitCode: 0, stdout: "Lane delta settled: done.\n" });
		await waitReaped(c2);
		await until(() => inst.sent.length === 1 && hasInactive(inst.waitEvents, "delta"), "replacing wait wake");
		assert.equal(inst.sent.length, 1, "exit 5 of replaced older wait must stay silent");
		assert.equal(inst.sent[0].message.content, "Lane delta settled: done.");

		// Part B: sole wait replaced externally exits 5 -> silent and clears active state so re-arm works.
		await inst.laneWait({ lane: "epsilon", timeout_minutes: 1 });
		const c3 = await waitReady(ctrlDir, "lane", 3);
		releaseCall(c3, {
			exitCode: 5,
			stdout: "Lane epsilon: wait replaced externally (exit 5: not a lane result, ignore it).\n",
		});
		await waitReaped(c3);
		await until(() => hasInactive(inst.waitEvents, "epsilon"), "sole exit-5 wait clears active event");

		// Causal sentinel: re-arm epsilon with plain lane_wait (proves active map cleared) and finish exit 0.
		const rearmed = await inst.laneWait({ lane: "epsilon", timeout_minutes: 1 });
		assert.match(rearmed.content[0].text, /^Armed:/, "lane must be re-armable after sole exit-5 wait closes");
		const c4 = await waitReady(ctrlDir, "lane", 4);
		releaseCall(c4, { exitCode: 0, stdout: "Lane epsilon: sentinel ok\n" });
		await waitReaped(c4);
		await until(() => inst.sent.length === 2, "sentinel wake");
		assert.equal(inst.sent.length, 2, "sole exit-5 wait must produce no wake");
		assert.equal(inst.sent[1].message.content, "Lane epsilon: sentinel ok");
	});

	// 5. Runtime state is per extension instance (two instances share neither lane_wait nor job_wait state).
	await runCase("5. per-extension-instance runtime state (lane_wait and job_wait isolated)", async ({ ctrlDir, track }) => {
		const instA = track();
		const instB = track();

		// Part A: lane_wait isolation.
		const aLane = await instA.laneWait({ lane: "shared", timeout_minutes: 1 });
		assert.match(aLane.content[0].text, /^Armed:/);
		const laneA = await waitReady(ctrlDir, "lane", 1);

		const bLane = await instB.laneWait({ lane: "shared", timeout_minutes: 1 });
		assert.doesNotMatch(bLane.content[0].text, /Already armed/, "instance B must not see instance A's armed lane");
		assert.match(bLane.content[0].text, /^Armed:/);
		const laneB = await waitReady(ctrlDir, "lane", 2);
		assert.notEqual(laneA.pid, laneB.pid);
		assert.equal(alive(laneA.pid), true, "instance B arming the same lane must not kill instance A's child");

		// Shutting down instance A kills only A's child and leaves B's child alive and delivering its wake.
		await instA.fire("session_shutdown");
		await waitReaped(laneA);
		assert.equal(existsSync(laneB.signaledPath), false, "instance A shutdown must not signal instance B's wait");
		assert.equal(alive(laneB.pid), true, "instance A shutdown must leave instance B's wait alive");

		releaseCall(laneB, { exitCode: 0, stdout: "Lane shared settled: done (instB).\n" });
		await waitReaped(laneB);
		await until(() => instB.sent.length === 1 && hasInactive(instB.waitEvents, "shared"), "instB lane wake");
		assert.equal(instB.sent[0].message.content, "Lane shared settled: done (instB).");
		assert.equal(instA.sent.length, 0, "instA stays silent after shutdown");

		// Part B: job_wait isolation (re-register fresh instA2 and instB2).
		const instA2 = track();
		const instB2 = track();
		const aJob = await instA2.jobWait({ jobs: ["build"], timeout_minutes: 1 });
		assert.match(aJob.content[0].text, /Waiting for build/);
		const jobA = await waitReady(ctrlDir, "job", 1);

		const bJob = await instB2.jobWait({ jobs: ["build"], timeout_minutes: 1 });
		assert.doesNotMatch(bJob.content[0].text, /Already waiting for build/, "instance B must not see instance A's job_wait");
		assert.match(bJob.content[0].text, /Waiting for build/);
		const jobB = await waitReady(ctrlDir, "job", 2);
		assert.notEqual(jobA.pid, jobB.pid);

		await instA2.fire("session_shutdown");
		await waitReaped(jobA);
		assert.equal(existsSync(jobB.signaledPath), false, "instance A2 shutdown must not signal instance B2's job_wait");
		assert.equal(alive(jobB.pid), true, "instance A2 shutdown must leave instance B2's job_wait alive");

		releaseCall(jobB, { exitCode: 0, stdout: "mux-job build: exit 0\nRESULT: done\n" });
		await waitReaped(jobB);
		await until(() => instB2.sent.length === 1 && hasInactive(instB2.waitEvents, "job-build"), "instB2 job wake");
		assert.equal(instB2.sent[0].message.customType, "mux-job");
		assert.equal(instB2.sent[0].options.deliverAs, "steer");
		assert.equal(instB2.sent[0].message.content, "mux-job build: exit 0\nRESULT: done");
		assert.equal(instA2.sent.length, 0, "instA2 stays silent after shutdown");
	});

	// 6. Session shutdown kills every live child (including older waits) and silences late closes
	// across session generations (including when a new session generation arms the same lane).
	await runCase("6. session shutdown kills all live waits and silences late closes across generations", async ({ ctrlDir, track }) => {
		// Pre-mark calls 1, 2 (lane) and 1 (job) to record SIGTERM without dying immediately so we can
		// deterministically drive late exit-0 closes after session_shutdown.
		writeFileSync(path.join(ctrlDir, "ignore-sigterm-lane-1"), "");
		writeFileSync(path.join(ctrlDir, "ignore-sigterm-lane-2"), "");
		writeFileSync(path.join(ctrlDir, "ignore-sigterm-job-1"), "");

		const inst = track();
		await inst.laneWait({ lane: "zeta", timeout_minutes: 1 });
		const c1 = await waitReady(ctrlDir, "lane", 1);
		await inst.laneWait({ lane: "zeta", prompt: "more", timeout_minutes: 1 });
		const c2 = await waitReady(ctrlDir, "lane", 2);
		await inst.jobWait({ jobs: ["lint"], timeout_minutes: 1 });
		const j1 = await waitReady(ctrlDir, "job", 1);

		assert.equal(existsSync(c1.signaledPath), false, "older wait must not be signaled before session_shutdown");

		const eventsBeforeShutdown = inst.waitEvents.length;
		await inst.fire("session_shutdown");
		assert.equal(hasInactive(inst.waitEvents, "zeta", eventsBeforeShutdown), true, "shutdown clears zeta wait event");
		assert.equal(hasInactive(inst.waitEvents, "job-lint", eventsBeforeShutdown), true, "shutdown clears job-lint wait event");

		await until(() => existsSync(c1.signaledPath), "shutdown SIGTERM to older lane wait");
		await until(() => existsSync(c2.signaledPath), "shutdown SIGTERM to newer lane wait");
		await until(() => existsSync(j1.signaledPath), "shutdown SIGTERM to job wait");

		// Release older child c1 before any next session starts: its late exit-0 close must stay silent.
		releaseCall(c1, { exitCode: 0, stdout: "stale gen1 c1 outcome\n" });
		await waitReaped(c1);
		assert.equal(existsSync(c1.exitedPath), true);

		// Start a new session generation on the same instance and arm zeta again (child c3).
		await inst.fire("session_start", { reason: "new" });
		const eventsBeforeGen2 = inst.waitEvents.length;
		const gen2Arm = await inst.laneWait({ lane: "zeta", timeout_minutes: 1 });
		assert.match(gen2Arm.content[0].text, /^Armed:/, "new generation must be able to arm zeta");
		const c3 = await waitReady(ctrlDir, "lane", 3);

		// Release remaining gen-1 children (c2 and j1) with exit 0 while gen-2 child c3 is active.
		releaseCall(c2, { exitCode: 0, stdout: "stale gen1 c2 outcome\n" });
		releaseCall(j1, { exitCode: 0, stdout: "stale gen1 job outcome\n" });
		await waitReaped(c2);
		await waitReaped(j1);

		// Causal proof: complete gen-2 child c3; when c3's wake arrives, c1/c2/j1's closes have already run.
		assert.equal(hasInactive(inst.waitEvents, "zeta", eventsBeforeGen2), false, "gen-1 late closes must not clear gen-2 wait");
		assert.equal(hasInactive(inst.waitEvents, "job-lint", eventsBeforeGen2), false, "gen-1 job late close must not emit active:false after shutdown");
		releaseCall(c3, { exitCode: 0, stdout: "Lane zeta: gen2 outcome\n" });
		await waitReaped(c3);
		await until(() => inst.sent.length === 1 && hasInactive(inst.waitEvents, "zeta", eventsBeforeGen2), "gen-2 wake");

		assert.equal(inst.sent.length, 1, "all pre-shutdown late closes must remain silent");
		assert.equal(inst.sent[0].message.content, "Lane zeta: gen2 outcome");
	});

	// 7. The lane_wait surface (its brief/new_result options aside) and dedup/re-arm behavior otherwise unchanged.
	await runCase("7. plain lane_wait surface and behavior otherwise unchanged", async ({ ctrlDir, track }) => {
		const inst = track();
		assert.deepEqual([...inst.tools.keys()].sort(), ["job_wait", "lane_wait"], "no new tool registered");
		assert.deepEqual(
			Object.keys(inst.tools.get("lane_wait").parameters).sort(),
			["brief", "lane", "new_result", "prompt", "result_file", "timeout_minutes"],
			"lane_wait exposes only the supported parameters",
		);

		// In a delegated lane, lane_wait registers too (#167: any lane may send to and wait on lanes).
		const prevLane = process.env.LOOMATIC_LANE;
		process.env.LOOMATIC_LANE = "lane-worker";
		try {
			const laneInst = track();
			assert.deepEqual([...laneInst.tools.keys()], ["job_wait", "lane_wait"], "a delegated lane registers both");
		} finally {
			if (prevLane === undefined) delete process.env.LOOMATIC_LANE;
			else process.env.LOOMATIC_LANE = prevLane;
		}

		await assert.rejects(inst.laneWait({ lane: "eta", timeout_minutes: 0 }), /timeout_minutes must be positive/);
		await assert.rejects(inst.laneWait({ lane: "eta", timeout_minutes: -5 }), /timeout_minutes must be positive/);

		const armed1 = await inst.laneWait({ lane: "eta", timeout_minutes: 1 });
		assert.equal(armed1.terminate, true);
		assert.match(armed1.content[0].text, /^Armed:.*eta.*1 min/);
		assert.deepEqual(inst.waitEvents.at(-1), { active: true, lane: "eta", label: "Waiting for eta" });
		const c1 = await waitReady(ctrlDir, "lane", 1);

		// Plain lane_wait while already armed returns Already armed without spawning a second child.
		const dup1 = await inst.laneWait({ lane: "eta", timeout_minutes: 1 });
		assert.equal(dup1.terminate, true);
		assert.match(dup1.content[0].text, /Already armed for eta/);
		assert.equal(existsSync(path.join(ctrlDir, "lane-2")), false, "plain lane_wait on armed lane spawns nothing");

		// Prompt arms a second child; once child 1 finishes, child 2 still keeps eta armed.
		const armed2 = await inst.laneWait({ lane: "eta", prompt: "go", timeout_minutes: 1 });
		assert.equal(armed2.terminate, true);
		assert.match(armed2.content[0].text, /^Armed:/);
		assert.deepEqual(inst.waitEvents.at(-1), { active: true, lane: "eta", label: "Waiting for eta (sent)" });
		const c2 = await waitReady(ctrlDir, "lane", 2);

		releaseCall(c1, { exitCode: 0, stdout: "Lane eta: first outcome\n" });
		await waitReaped(c1);
		await waitForCountOrSettled(() => inst.sent.length, 1);
		assert.equal(inst.sent.length, 1, "first child's outcome must be delivered");
		assert.equal(inst.sent[0].message.content, "Lane eta: first outcome");

		const dup2 = await inst.laneWait({ lane: "eta", timeout_minutes: 1 });
		assert.equal(dup2.terminate, true);
		assert.match(dup2.content[0].text, /Already armed for eta/);
		assert.equal(existsSync(path.join(ctrlDir, "lane-3")), false, "eta stays armed while child 2 is still live");

		releaseCall(c2, { exitCode: 0, stdout: "Lane eta: second outcome\n" });
		await waitReaped(c2);
		await until(() => inst.sent.length === 2 && hasInactive(inst.waitEvents, "eta"), "eta second outcome and inactive");
		assert.equal(inst.sent[1].message.content, "Lane eta: second outcome");

		// Once all children for eta have closed, plain lane_wait arms fresh again.
		const eventsBeforeRearm = inst.waitEvents.length;
		const armed3 = await inst.laneWait({ lane: "eta", timeout_minutes: 1 });
		assert.equal(armed3.terminate, true);
		assert.match(armed3.content[0].text, /^Armed:/);
		const c3 = await waitReady(ctrlDir, "lane", 3);
		releaseCall(c3, { exitCode: 0, stdout: "Lane eta: third outcome\n" });
		await waitReaped(c3);
		await until(() => inst.sent.length === 3 && hasInactive(inst.waitEvents, "eta", eventsBeforeRearm), "eta third outcome");
		assert.equal(inst.sent[2].message.content, "Lane eta: third outcome");
	});

	// 8. The lane_wait description no longer documents file-based checkpoint fields.
	await runCase("8. lane_wait description excludes checkpoint_file", async ({ track }) => {
		const inst = track();
		assert.doesNotMatch(inst.tools.get("lane_wait").description, /checkpoint_file/);
	});

	// 9. Unexpected legacy checkpoint fields never reach lane argv.
	await runCase("9. unexpected checkpoint fields are not forwarded", async ({ ctrlDir, track }) => {
		const inst = track();
		await inst.laneWait({
			lane: "theta",
			checkpoint_file: path.join(ctrlDir, "unexpected.log"),
			checkpoint_pattern: "^CP:",
			timeout_minutes: 1,
		});
		const call = await waitReady(ctrlDir, "lane", 1);
		assert.equal(call.args.includes("--checkpoint-file"), false);
		assert.equal(call.args.includes("--checkpoint-pattern"), false);
		releaseCall(call, { exitCode: 0, stdout: "Lane theta: settled\n" });
		await waitReaped(call);
	});

	// 10. brief and new_result (#234) run `lane send --brief` and `lane send <prompt> --new-result`.
	await runCase("10. brief and new_result map to lane send --brief and --new-result", async ({ ctrlDir, track }) => {
		const inst = track();

		const briefed = await inst.laneWait({ lane: "iota", brief: true, timeout_minutes: 1 });
		assert.equal(briefed.terminate, true);
		assert.match(briefed.content[0].text, /^Armed:/);
		const c1 = await waitReady(ctrlDir, "lane", 1);
		assert.deepEqual(c1.args, ["send", "iota", "--brief", "--timeout-min", "1", "--foreground"]);
		assert.deepEqual(inst.waitEvents.at(-1), { active: true, lane: "iota", label: "Waiting for iota (result)" });

		// brief is a send: on an armed lane it runs again rather than reporting "Already armed".
		const again = await inst.laneWait({ lane: "iota", brief: true, timeout_minutes: 1 });
		assert.match(again.content[0].text, /^Armed:/);
		const c2 = await waitReady(ctrlDir, "lane", 2);
		assert.deepEqual(c2.args, ["send", "iota", "--brief", "--timeout-min", "1", "--foreground"]);

		await inst.laneWait({ lane: "kappa", prompt: "next task", new_result: true, timeout_minutes: 2 });
		const c3 = await waitReady(ctrlDir, "lane", 3);
		assert.deepEqual(c3.args, ["send", "kappa", "next task", "--new-result", "--timeout-min", "2", "--foreground"]);
		assert.deepEqual(inst.waitEvents.at(-1), { active: true, lane: "kappa", label: "Waiting for kappa (result)" });

		// false is the same as leaving them out.
		await inst.laneWait({ lane: "lambda", prompt: "go", brief: false, new_result: false, timeout_minutes: 1 });
		const c4 = await waitReady(ctrlDir, "lane", 4);
		assert.deepEqual(c4.args, ["send", "lambda", "go", "--timeout-min", "1", "--foreground"]);

		releaseCall(c1, { exitCode: 5 });
		releaseCall(c2, { exitCode: 0, stdout: "Lane iota: result.md ends with 'RESULT: done'.\n" });
		releaseCall(c3, { exitCode: 0, stdout: "Lane kappa: result ends with 'RESULT: done'.\n" });
		releaseCall(c4, { exitCode: 0, stdout: "Lane lambda settled: done.\n" });
		for (const call of [c1, c2, c3, c4]) await waitReaped(call);
		await until(() => inst.sent.length === 3, "the three outcomes");
		assert.deepEqual(inst.sent.map((s) => s.message.content).sort(), [
			"Lane iota: result.md ends with 'RESULT: done'.",
			"Lane kappa: result ends with 'RESULT: done'.",
			"Lane lambda settled: done.",
		]);
	});

	// 11. brief excludes prompt, new_result and result_file; new_result needs prompt and excludes result_file. A
	// refused call runs nothing and arms nothing.
	await runCase("11. conflicting brief, new_result, prompt and result_file are refused", async ({ ctrlDir, track }) => {
		const inst = track();
		const resultFile = path.join(ctrlDir, "result.md");
		for (const params of [
			{ prompt: "do it", brief: true },
			{ brief: true, new_result: true },
			{ brief: true, result_file: resultFile },
		]) {
			await assert.rejects(inst.laneWait({ lane: "mu", timeout_minutes: 1, ...params }), /brief .*excludes prompt, new_result and result_file/);
		}
		await assert.rejects(inst.laneWait({ lane: "mu", new_result: true, timeout_minutes: 1 }), /new_result .*needs prompt/);
		await assert.rejects(
			inst.laneWait({ lane: "mu", prompt: "do it", new_result: true, result_file: resultFile, timeout_minutes: 1 }),
			/new_result .*excludes result_file/,
		);
		await sleep(100);
		assert.deepEqual(readdirSync(ctrlDir).filter((entry) => entry.startsWith("lane-")), [], "a refused call runs no lane");
		assert.deepEqual(inst.waitEvents, [], "a refused call arms nothing");
	});

	const passed = results.filter((r) => r.ok).length;
	const failed = results.length - passed;
	if (failed > 0) {
		console.error(`FAIL test_pi_lane_wait.mjs (${passed} passed, ${failed} failed)`);
		process.exitCode = 1;
	} else {
		console.log(`PASS test_pi_lane_wait.mjs (${passed}/${results.length})`);
	}
} finally {
	for (const key of Object.keys(process.env)) {
		if (!(key in savedEnv)) delete process.env[key];
	}
	Object.assign(process.env, savedEnv);
	rmSync(base, { recursive: true, force: true });
}
