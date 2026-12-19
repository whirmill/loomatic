#!/usr/bin/env node
// Hermetic tests for loomatic-core's job_run tool (index.ts, issue #332 step 5), with a fake ~/.local/bin/loomux-job:
// - a string command runs as `loomux-job run <name> -- sh -c <command>`, an array passes verbatim, `cwd` as --cwd,
//   from the session's working directory;
// - `wait` defaults to true and arms job_wait's own watcher (session.jobWaits): a later job_wait is a no-op, and
//   job_run after job_wait arms nothing new; `wait: false` arms nothing;
// - refused outside Rex/Herdr (REX_BLOCK or HERDR_ENV=1), for an invalid job name or an empty command, before
//   anything runs; a failed `loomux-job run` is an error and arms no wait;
// - the tool's prompt cost (name, description and parameter descriptions) is a fixed, compact byte count.
import assert from "node:assert/strict";
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, realpathSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { registerHooks } from "node:module";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import { dropLaneMarkers } from "../../../tests/pi-testkit/lane_markers.mjs";

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../..");
const indexTsPath = path.join(root, "pi-packages/pi-loomatic-core/index.ts");

// Pi SDK stubs: index.ts loads under Node's type stripping without an installed Pi SDK.
const aiStub = `
export const Type = {
	Object: (properties) => properties,
	Array: (items, options) => ({ type: "array", items, ...(options ?? {}) }),
	String: (options) => ({ type: "string", ...(options ?? {}) }),
	Number: (options) => ({ type: "number", ...(options ?? {}) }),
	Boolean: (options) => ({ type: "boolean", ...(options ?? {}) }),
	Union: (anyOf, options) => ({ anyOf, ...(options ?? {}) }),
	Optional: (schema) => ({ optional: true, schema }),
};`;
registerHooks({
	resolve(specifier, context, next) {
		if (specifier === "@earendil-works/pi-ai") return { url: `data:text/javascript,${encodeURIComponent(aiStub)}`, shortCircuit: true };
		if (specifier === "@earendil-works/pi-coding-agent") {
			return { url: `data:text/javascript,${encodeURIComponent("export const defineTool = (tool) => tool;")}`, shortCircuit: true };
		}
		return next(specifier, context);
	},
});

const base = realpathSync(mkdtempSync(path.join(tmpdir(), "pi-job-run-")));
chmodSync(base, 0o700);
const home = path.join(base, "home");
const localBin = path.join(home, ".local/bin");
const work = path.join(base, "work");
const ctrl = path.join(base, "ctrl");
for (const dir of [localBin, work, ctrl]) mkdirSync(dir, { recursive: true, mode: 0o700 });
const callLog = path.join(ctrl, "calls.jsonl");

// The fake loomux-job logs every call (argv and cwd). `run` prints a start line, or fails with the code in
// ctrl/run-exit; `wait <name>` blocks until ctrl/release-<name> appears and prints it (30 s guard).
const fake = path.join(base, "fake-loomux-job.mjs");
writeFileSync(fake, `import { appendFileSync, existsSync, readFileSync } from "node:fs";
import path from "node:path";
const ctrl = ${JSON.stringify(ctrl)};
const args = process.argv.slice(2);
appendFileSync(path.join(ctrl, "calls.jsonl"), JSON.stringify({ args, cwd: process.cwd(), pid: process.pid }) + "\\n");
if (args[0] === "run") {
	const exitFile = path.join(ctrl, "run-exit");
	if (existsSync(exitFile)) {
		process.stderr.write("loomux-job: job-" + args[1] + " is already running\\n");
		process.exit(Number(readFileSync(exitFile, "utf8")));
	}
	const hold = path.join(ctrl, "run-hold");
	const finish = () => { process.stdout.write(args[1] + ": started in Rex window job-" + args[1] + "\\n"); process.exit(0); };
	if (!existsSync(hold)) finish();
	const guard = setTimeout(() => process.exit(98), 30_000);
	setInterval(() => { if (existsSync(path.join(ctrl, "run-go"))) { clearTimeout(guard); finish(); } }, 15);
} else if (args[0] === "wait") {
	const release = path.join(ctrl, "release-" + args[1]);
	const guard = setTimeout(() => process.exit(99), 30_000);
	const poll = setInterval(() => {
		if (!existsSync(release)) return;
		clearInterval(poll);
		clearTimeout(guard);
		process.stdout.write(readFileSync(release, "utf8"));
	}, 15);
} else process.exit(2);
`);
const wrapper = path.join(localBin, "loomux-job");
const quote = (value) => `'${String(value).replace(/'/g, "'\\''")}'`;
writeFileSync(wrapper, `#!/bin/sh\nexec ${quote(process.execPath)} ${quote(fake)} "$@"\n`);
chmodSync(wrapper, 0o755);

const savedEnv = { ...process.env };
dropLaneMarkers();
for (const key of ["REX_BLOCK", "HERDR_ENV"]) delete process.env[key];
process.env.HOME = home;

const { default: registerCore, WAIT_EVENT } = await import(pathToFileURL(indexTsPath).href);

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
async function until(check, what, ms = 15_000) {
	const deadline = Date.now() + ms;
	while (!check()) {
		if (Date.now() > deadline) throw new Error(`timed out waiting for ${what}`);
		await sleep(15);
	}
}
const calls = () => (existsSync(callLog) ? readFileSync(callLog, "utf8").trim().split("\n").filter(Boolean).map((line) => JSON.parse(line)) : []);
const waitCalls = () => calls().filter((call) => call.args[0] === "wait");
const alive = (pid) => {
	try {
		process.kill(pid, 0);
		return true;
	} catch {
		return false;
	}
};
function release(name, text) {
	const file = path.join(ctrl, `release-${name}`);
	writeFileSync(`${file}.tmp`, text);
	renameSync(`${file}.tmp`, file);
}

function makeInstance() {
	const tools = new Map();
	const handlers = new Map();
	const sent = [];
	const waitEvents = [];
	registerCore({
		registerTool: (tool) => tools.set(tool.name, tool),
		on: (event, fn) => handlers.set(event, [...(handlers.get(event) ?? []), fn]),
		events: { emit: (event, payload) => event === WAIT_EVENT && waitEvents.push(payload) },
		sendMessage: (message, options) => sent.push({ message, options }),
	});
	const ctx = { isIdle: () => true, cwd: work };
	return {
		tools,
		sent,
		waitEvents,
		shutdown: async () => { for (const fn of handlers.get("session_shutdown") ?? []) await fn({ type: "session_shutdown" }, ctx); },
		jobRun: (params, signal) => tools.get("job_run").execute("call", params, signal, undefined, ctx),
		jobWait: (params) => tools.get("job_wait").execute("call", params, undefined, undefined, ctx),
	};
}

const instances = [];
const results = [];
async function runCase(name, env, fn) {
	rmSync(callLog, { force: true });
	for (const file of ["run-exit", "run-hold", "run-go"]) rmSync(path.join(ctrl, file), { force: true });
	for (const key of ["REX_BLOCK", "HERDR_ENV"]) delete process.env[key];
	Object.assign(process.env, env);
	try {
		await fn(() => {
			const inst = makeInstance();
			instances.push(inst);
			return inst;
		});
		results.push(true);
		console.log(`PASS ${name}`);
	} catch (error) {
		results.push(false);
		console.error(`FAIL ${name}\n${error?.stack || error}`);
	} finally {
		while (instances.length) await instances.pop().shutdown();
		for (const call of calls()) if (alive(call.pid)) process.kill(call.pid, "SIGKILL");
	}
}

const REX = { REX_BLOCK: "block:test" };
try {
	await runCase("a string command runs via sh -c and waits by default; job_wait is then a no-op", REX, async (track) => {
		const inst = track();
		const result = await inst.jobRun({ name: "build", command: "make test && echo 'ok done'" });
		assert.deepEqual(calls()[0].args, ["run", "build", "--", "sh", "-c", "make test && echo 'ok done'"]);
		assert.equal(calls()[0].cwd, work, "loomux-job run starts from the session's working directory");
		assert.match(result.content[0].text, /^build: started in Rex window job-build\nWaiting for build \(up to 60 min\)/);
		assert.equal(result.terminate, undefined, "job_run does not end the turn");
		await until(() => waitCalls().length === 1, "the wait to start");
		assert.deepEqual(waitCalls()[0].args, ["wait", "build", "--foreground", "--timeout-min", "60"]);
		assert.deepEqual(inst.waitEvents, [{ active: true, lane: "job-build", label: "Waiting for job build" }]);

		const again = await inst.jobWait({ jobs: ["build"] });
		assert.match(again.content[0].text, /Already waiting for build\./, "job_wait shares job_run's watcher");
		await sleep(100);
		assert.equal(waitCalls().length, 1, "job_wait starts no second wait");

		release("build", "build: exit 0 in 3s\nRESULT: done\n");
		await until(() => inst.sent.length === 1, "the job's outcome");
		assert.equal(inst.sent[0].message.content, "build: exit 0 in 3s\nRESULT: done");
		assert.equal(inst.sent[0].options.deliverAs, "steer");
		assert.deepEqual(inst.waitEvents.at(-1), { active: false, lane: "job-build" });
	});

	await runCase("an array passes verbatim, cwd as --cwd, wait false arms nothing (Herdr)", { HERDR_ENV: "1" }, async (track) => {
		const inst = track();
		const result = await inst.jobRun({ name: "lint", command: ["npm", "run", "lint", "--", "a b;c"], cwd: "sub dir", wait: false });
		assert.deepEqual(calls().map((call) => call.args), [["run", "lint", "--cwd", "sub dir", "--", "npm", "run", "lint", "--", "a b;c"]]);
		assert.match(result.content[0].text, /Not waited on: job_wait lint gets its outcome\./);
		await sleep(150);
		assert.equal(waitCalls().length, 0, "wait false starts no wait");
		assert.deepEqual(inst.waitEvents, []);
	});

	await runCase("job_run after job_wait arms no second watcher", REX, async (track) => {
		const inst = track();
		await inst.jobWait({ jobs: ["deploy"] });
		const result = await inst.jobRun({ name: "deploy", command: ["./release.sh"] });
		assert.match(result.content[0].text, /Already waiting for deploy/);
		await sleep(100);
		assert.equal(waitCalls().length, 1);
	});

	for (const [label, env] of [["no backend", {}], ["HERDR_ENV=0", { HERDR_ENV: "0" }], ["empty REX_BLOCK", { REX_BLOCK: "" }]]) {
		await runCase(`refused outside Rex/Herdr (${label})`, env, async (track) => {
			const inst = track();
			await assert.rejects(inst.jobRun({ name: "build", command: "make" }), /needs a Rex or Herdr pane/);
			assert.deepEqual(calls(), [], "nothing runs");
		});
	}

	await runCase("an invalid job name or an empty command is refused before anything runs", REX, async (track) => {
		const inst = track();
		for (const name of ["Build", "-x", "1st", "a b", "x".repeat(29), "job_1", ""]) {
			await assert.rejects(inst.jobRun({ name, command: "make" }), /not a loomux-job name/, name);
		}
		for (const command of ["", "  ", [], [""], ["  "]]) {
			await assert.rejects(inst.jobRun({ name: "build", command }), /command is empty/, JSON.stringify(command));
		}
		assert.deepEqual(calls(), [], "nothing runs");
		assert.deepEqual(inst.waitEvents, []);
	});

	await runCase("Esc while loomux-job run starts cancels it and arms no wait", REX, async (track) => {
		const inst = track();
		writeFileSync(path.join(ctrl, "run-hold"), "");
		const abort = new AbortController();
		const running = inst.jobRun({ name: "build", command: "make" }, abort.signal);
		for (let i = 0; i < 200 && calls().length === 0; i++) await sleep(10);
		abort.abort();
		await assert.rejects(running, /job_run build cancelled/);
		await sleep(100);
		assert.equal(waitCalls().length, 0);
		assert.deepEqual(inst.waitEvents, []);
	});

	await runCase("a session that ends while loomux-job run starts arms no wait in the next one", REX, async (track) => {
		const inst = track();
		writeFileSync(path.join(ctrl, "run-hold"), "");
		const running = inst.jobRun({ name: "build", command: "make" });
		for (let i = 0; i < 200 && calls().length === 0; i++) await sleep(10);
		await inst.shutdown();
		writeFileSync(path.join(ctrl, "run-go"), "");
		const result = await running;
		assert.match(result.content[0].text, /Not waited on: the session ended while it started/);
		await sleep(100);
		assert.equal(waitCalls().length, 0);
	});

	await runCase("a failed loomux-job run is an error and arms no wait", REX, async (track) => {
		const inst = track();
		writeFileSync(path.join(ctrl, "run-exit"), "1");
		await assert.rejects(inst.jobRun({ name: "build", command: "make" }), /loomux-job run build failed \(exit 1\): loomux-job: job-build is already running/);
		await sleep(100);
		assert.equal(waitCalls().length, 0);
		assert.deepEqual(inst.waitEvents, []);
	});

	await runCase("the prompt cost stays compact", REX, async (track) => {
		const tool = track().tools.get("job_run");
		const texts = [tool.name, tool.description];
		const walk = (schema) => {
			if (!schema || typeof schema !== "object") return;
			if (typeof schema.description === "string") texts.push(schema.description);
			for (const value of Object.values(schema)) walk(value);
		};
		walk(tool.parameters);
		const bytes = texts.reduce((sum, text) => sum + Buffer.byteLength(text, "utf8"), 0);
		// Change this number only with a deliberate change of the tool's wording.
		assert.equal(bytes, 338, `job_run prompt bytes: ${texts.join(" | ")}`);
		assert.ok(bytes <= 400, "job_run's description and parameter descriptions stay under 400 bytes");
	});

	const failed = results.filter((ok) => !ok).length;
	if (failed) {
		console.error(`FAIL test_pi_job_run.mjs (${results.length - failed} passed, ${failed} failed)`);
		process.exitCode = 1;
	} else console.log(`PASS test_pi_job_run.mjs (${results.length}/${results.length})`);
} finally {
	for (const key of Object.keys(process.env)) if (!(key in savedEnv)) delete process.env[key];
	Object.assign(process.env, savedEnv);
	rmSync(base, { recursive: true, force: true });
}
