#!/usr/bin/env node
// Hermetic test of loomatic-core's background.ts on a stub Pi SDK: a stub bash tool (Pi's execute contract:
// operations.exec with onData, the abort signal and the model's timeout) and fake processes the test drives, so
// it needs no installed Pi. Covers the override's wiring, Ctrl+B (detach, the output that stops reaching Pi's
// buffer, structuredContent, a split UTF-8 tail, the outcome steer), no detach while a command is being stopped,
// the model's timeout, per-entry pruning, loomux-job jobs of this pane only, /jobs (bounded tail, stop on the job's
// backend), the widget following loomux-job's records by file events (#148: a state directory created later, records
// replaced through a temporary file, a job's log and other files ignored, the backstop all along for a SIGKILLed runner
// and a watch that fails or misses, no UI no watch, the watchers closed and never keeping node alive) and the end of
// the session. Pi's real bash tool and key parser run in check_pi_background.mjs.
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { EventEmitter } from "node:events";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, renameSync, rmSync, symlinkSync, utimesSync, watch, writeFileSync } from "node:fs";
import { registerHooks } from "node:module";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../..");
const pkg = path.join(root, "pi-packages/pi-loomatic-core");

// Pi's bash tool, reduced to the contract background.ts relies on; every chunk Pi's own buffer receives is
// counted in globalThis.piBuffer.
const agentStub = `
export function createLocalBashOperations() { throw new Error("the test passes its own operations"); }
export function createBashToolDefinition(cwd, options = {}) {
  return {
    name: "bash", label: "bash", description: "Run a command", promptSnippet: "bash", parameters: { type: "object" },
    outputSchema: { type: "object" }, renderCall() {},
    async execute(id, params, signal, onUpdate, ctx) {
      let out = "";
      const onData = (data) => { globalThis.piBuffer.push(String(data)); out += String(data); onUpdate?.({ content: [{ type: "text", text: out }] }); };
      let result;
      try {
        result = await options.operations.exec(params.command, cwd, { onData, signal, timeout: params.timeout });
      } catch (error) {
        if (error.message === "aborted") throw new Error(out + "Command aborted");
        if (error.message.startsWith("timeout:")) throw new Error(out + "Command timed out after " + error.message.slice(8) + " seconds");
        throw error;
      }
      const structuredContent = { output: out, truncated: false, exit_code: result.exitCode, wall_time_seconds: 0 };
      if (result.exitCode !== 0) return { content: [{ type: "text", text: out + "Command exited with code " + result.exitCode }], structuredContent, isError: true };
      return { content: [{ type: "text", text: out }], structuredContent };
    },
  };
}`;
const tuiStub = `export const matchesKey = (data, key) => key === "ctrl+b" && (data === "\\x02" || data === "\\x1b[98;5u");`;
registerHooks({
	resolve(specifier, context, next) {
		if (specifier === "@earendil-works/pi-coding-agent") return { url: `data:text/javascript,${encodeURIComponent(agentStub)}`, shortCircuit: true };
		if (specifier === "@earendil-works/pi-tui") return { url: `data:text/javascript,${encodeURIComponent(tuiStub)}`, shortCircuit: true };
		return next(specifier, context);
	},
});
globalThis.piBuffer = [];
const { createBackground, tailLines, muxJobs, duration, stateDir, readTail, WIDGET, MESSAGE_TYPE, jobStateDirs, jobCommand,
	jobRecordDirs, watchTarget, watchRecords } =
	await import(`${pkg}/background.ts`);

const base = mkdtempSync(path.join(tmpdir(), "pi-bg-test-"));
const home = path.join(base, "home");
const state = path.join(base, "state");
const cwd = path.join(base, "work");
mkdirSync(cwd, { recursive: true });
const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
async function until(check, what, ms = 5000) {
	const end = Date.now() + ms;
	while (!check()) {
		if (Date.now() > end) throw new Error(`timed out waiting for ${what}`);
		await sleep(10);
	}
}

// Fake processes: the test writes their output and ends them. The turn's abort ends one at once, unless its
// command starts with "slow-stop" (a process still tearing down when Ctrl+B comes).
const procs = [];
const operations = () => ({
	exec(command, _cwd, options) {
		return new Promise((resolve, reject) => {
			const proc = {
				command,
				emit: (data) => options.onData(Buffer.isBuffer(data) ? data : Buffer.from(data)),
				exit: (exitCode) => resolve({ exitCode }),
				fail: (message) => reject(new Error(message)),
				signal: options.signal,
			};
			procs.push(proc);
			options.signal?.addEventListener("abort", () => { if (!command.startsWith("slow-stop")) proc.fail("aborted"); }, { once: true });
		});
	},
});

function setup(env = {}, deps = {}) {
	const tools = new Map();
	const commands = new Map();
	const handlers = new Map();
	const sent = [];
	const execs = [];
	const widgets = [];
	const notes = [];
	let input;
	const selects = [];
	const pi = {
		on(name, fn) { handlers.set(name, [...(handlers.get(name) ?? []), fn]); },
		registerTool(tool) { tools.set(tool.name, tool); },
		registerCommand(name, options) { commands.set(name, options); },
		registerShortcut() { throw new Error("background.ts must not register a shortcut"); },
		sendMessage(message, options) { sent.push({ message, options }); },
		getSettings() { return {}; },
		async exec(command, args) { execs.push([command, ...args.map((arg) => (arg.includes("/") ? path.basename(arg) : arg))]); return { code: 0, stdout: "", stderr: "" }; },
		events: { on() {}, emit() {} },
	};
	const ctx = {
		cwd,
		hasUI: true,
		mode: "tui",
		isIdle: () => false,
		sessionManager: { getSessionId: () => "s1", getSessionFile: () => undefined },
		ui: {
			onTerminalInput(handler) { input = handler; return () => { input = undefined; }; },
			setWidget(key, content) { assert.equal(key, WIDGET); widgets.push(content); },
			notify(message, type) { notes.push({ message, type }); },
			async select(title, options) { selects.push({ title, options }); return selects.answer?.shift(); },
		},
	};
	createBackground({ env: { XDG_STATE_HOME: state, ...env }, home, pollMs: 0, operations, ...deps })(pi);
	const fire = async (name, event = {}) => { for (const fn of handlers.get(name) ?? []) await fn(event, ctx); };
	const bash = tools.get("bash");
	const run = (command, timeout, signal, onUpdate) => bash.execute("t1", { command, ...(timeout === undefined ? {} : { timeout }) }, signal, onUpdate, ctx);
	return { ctx, tools, commands, sent, execs, widgets, notes, selects, fire, run, key: (data) => input?.(data), hasInput: () => !!input };
}

try {
	// ---- helpers ---------------------------------------------------------------------------------------------
	assert.deepEqual(tailLines("a\nb\x1b[31mred\x1b[0m\nprogress 10%\rprogress 100%\n\n"), ["a", "bred", "progress 100%"]);
	assert.equal(tailLines(Array.from({ length: 30 }, (_, i) => `l${i}`).join("\n")).length, 20);
	assert.equal(duration(4_400), "4s");
	assert.equal(duration(125_000), "2m 5s");
	assert.equal(duration(3_725_000), "1h 2m");
	assert.equal(stateDir({}, "/h"), "/h/.local/state/pi-bg");
	mkdirSync(home, { recursive: true });
	const big = path.join(home, "big.log");
	writeFileSync(big, `${"x".repeat(3 << 20)}\nlast line\n`);
	const tail = readTail(big);
	assert.equal(tail.length, 1 << 20);
	assert.ok(tail.endsWith("\nlast line\n"));
	assert.equal(readTail(big, 5), "line\n");

	// ---- wiring: one bash tool on Pi's definition, one command, no shortcut; foreground calls pass through -------
	{
		const t = setup();
		assert.deepEqual([...t.tools.keys()], ["bash"]);
		assert.deepEqual([...t.commands.keys()], ["jobs"]);
		assert.equal(t.tools.get("bash").description, "Run a command");
		await t.fire("session_start");
		assert.ok(t.hasInput());
		let call = t.run("echo hi");
		procs.at(-1).emit("hi\n");
		procs.at(-1).exit(0);
		assert.equal((await call).content[0].text, "hi\n");
		call = t.run("false");
		procs.at(-1).exit(3);
		assert.equal((await call).isError, true);
		// The model's timeout is enforced by background.ts and reported as Pi reports it.
		call = t.run("sleep", 0.05);
		await assert.rejects(call, /Command timed out after 0.05 seconds/);
		// Ctrl+B with no bash call running reaches the editor.
		assert.equal(t.key("\x02"), undefined);
		assert.deepEqual(t.sent, []);
		await t.fire("session_shutdown");
		assert.equal(t.hasInput(), false);
	}

	// ---- Ctrl+B: detach, Pi's buffer stops, structuredContent, outcome with a split UTF-8 tail -----------------
	{
		const t = setup();
		await t.fire("session_start");
		const controller = new AbortController();
		const call = t.run("make all", 30, controller.signal);
		const proc = procs.at(-1);
		proc.emit("start\n");
		assert.equal(t.key("x"), undefined, "other keys pass through");
		const before = globalThis.piBuffer.length;
		assert.deepEqual(t.key("\x02"), { consume: true });
		const result = await call;
		assert.equal(result.isError, undefined);
		assert.match(result.content[0].text, /moved this command to the background \(Ctrl\+B\) as job bg-1/);
		assert.match(result.content[0].text, /Output so far:\nstart/);
		const log = result.content[0].text.match(/Log: (\S+)/)[1];
		assert.deepEqual({ ...result.structuredContent, wall_time_seconds: 0 },
			{ output: "start", truncated: false, exit_code: -1, wall_time_seconds: 0, background_job: "bg-1", log_path: log });
		assert.match(t.widgets.at(-1)[0], /bg-1 make/);
		// The turn's abort no longer reaches it; its output goes to the job alone, not to Pi's buffer.
		controller.abort();
		assert.equal(proc.signal.aborted, false);
		proc.emit("end\n");
		proc.emit(Buffer.from([0x6f, 0x6b, 0x0a, 0xc3]));
		assert.equal(globalThis.piBuffer.length, before);
		proc.exit(4);
		await until(() => t.sent.length === 1, "the outcome");
		const { message, options } = t.sent[0];
		assert.equal(message.customType, MESSAGE_TYPE);
		assert.deepEqual(options, { triggerTurn: true, deliverAs: "steer" });
		assert.match(message.content, /^Background job bg-1 \(make all\) ended: exit 4 after \ds\./);
		// The lone trailing byte is flushed by decoder.end() as a replacement character, not dropped.
		assert.match(message.content, /\nLast lines:\nstart\nend\nok\n�\nRESULT: BLOCKED exit 4$/);
		await until(() => existsSync(log.replace(/\.log$/, ".result")), "the result file");
		assert.equal(readFileSync(log, "utf8"), "start\nend\nok\n�");
		assert.equal(t.widgets.at(-1), undefined, "the widget goes away with the last job");

		// The Kitty form of Ctrl+B; then /jobs stop delivers its notice with the next prompt.
		const second = t.run("sleep 30");
		assert.deepEqual(t.key("\x1b[98;5u"), { consume: true });
		assert.match((await second).content[0].text, /job bg-2/);
		t.selects.answer = ["Stop"];
		await t.commands.get("jobs").handler("bg-2", t.ctx);
		assert.deepEqual(t.selects.at(-1).options, ["Show output", "Stop"]);
		assert.equal(procs.at(-1).signal.aborted, true);
		await until(() => t.sent.length === 2, "the stop notice");
		assert.deepEqual(t.sent[1].options, { deliverAs: "nextTurn" });
		assert.match(t.sent[1].message.content, /RESULT: BLOCKED stopped$/);

		// No detach while the turn's abort is tearing the command down: it ends as aborted, with no job.
		const stopping = new AbortController();
		const torn = t.run("slow-stop", undefined, stopping.signal);
		stopping.abort();
		assert.deepEqual(t.key("\x02"), { consume: true });
		procs.at(-1).fail("aborted");
		await assert.rejects(torn, /Command aborted/);
		await t.commands.get("jobs").handler("tail bg-3", t.ctx);
		assert.match(t.notes.at(-1).message, /no job bg-3/);

		// The end of the session stops its jobs silently.
		const orphan = t.run("sleep 60");
		t.key("\x02");
		await orphan;
		await t.fire("session_shutdown");
		assert.equal(procs.at(-1).signal.aborted, true);
		await sleep(50);
		assert.equal(t.sent.length, 2);
	}

	// ---- pruning: each entry on its own; only old plain files go --------------------------------------------
	{
		const dir = stateDir({ XDG_STATE_HOME: state }, home);
		mkdirSync(path.join(dir, "0-subdir"), { recursive: true });
		symlinkSync(path.join(dir, "missing"), path.join(dir, "1-dangling"));
		const old = path.join(dir, "2-old.log");
		const fresh = path.join(dir, "3-fresh.log");
		writeFileSync(old, "old");
		writeFileSync(fresh, "fresh");
		const past = Date.now() / 1000 - 8 * 24 * 3600;
		utimesSync(old, past, past);
		utimesSync(path.join(dir, "0-subdir"), past, past);
		const t = setup();
		await t.fire("session_start");
		assert.equal(existsSync(old), false);
		assert.ok(existsSync(fresh));
		assert.ok(existsSync(path.join(dir, "0-subdir")));
		await t.fire("session_shutdown");
	}

	// ---- loomux-job jobs: this pane's only, /jobs focus, bounded tail, stop on the job's backend (Rex and Herdr) ----
	{
		const rex = path.join(state, "loomux-job", "rex");
		const herdr = path.join(state, "loomux-job", "herdr");
		mkdirSync(rex, { recursive: true });
		mkdirSync(herdr, { recursive: true });
		const record = (dir, name, fields) => writeFileSync(path.join(dir, `${name}.json`), JSON.stringify({ name, summary: "pnpm test", created_at: Date.now() / 1000, ...fields }));
		const mine = { owner_lane: null, owner_pane: "block:me", runner_pid: process.pid, state: "running" };
		writeFileSync(path.join(rex, "tests.log"), "compiling\n\x1b[32mok\x1b[0m 12 tests\n");
		record(rex, "tests", { ...mine, block_id: "block:job-tests", log: path.join(rex, "tests.log") });
		record(rex, "other-pane", { ...mine, owner_pane: "block:other" });
		record(rex, "lane-job", { ...mine, owner_lane: "some-lane" });
		record(rex, "finished", { ...mine, state: "done" });
		record(rex, "dead", { ...mine, runner_pid: 999_999_999 });
		record(rex, "stale-start", { owner_lane: null, owner_pane: "block:me", state: "starting", created_at: Date.now() / 1000 - 600 });
		record(rex, "plain", { ...mine, owner_pane: null });
		writeFileSync(path.join(herdr, "herdr-root.log"), "building\nbuilt\n");
		record(herdr, "herdr-root", { ...mine, owner_pane: "w1:p2", pane_id: "w1:p9", tab_id: "w1:t4", log: path.join(herdr, "herdr-root.log") });
		record(herdr, "herdr-no-tab", { ...mine, owner_pane: "w1:p2" });
		const env = { XDG_STATE_HOME: state, REX_BLOCK: "block:me" };
		assert.deepEqual(muxJobs(env, home).map((job) => job.name), ["tests"]);
		assert.deepEqual(muxJobs({ ...env, LOOMATIC_LANE: "some-lane" }, home).map((job) => job.name), ["lane-job"]);
		assert.deepEqual(muxJobs({ XDG_STATE_HOME: state }, home).map((job) => job.name), ["plain"]);
		assert.deepEqual(muxJobs({ XDG_STATE_HOME: state, HERDR_PANE_ID: "w1:p2" }, home).map((job) => job.name), ["herdr-no-tab", "herdr-root", "plain"]);
		const t = setup({ REX_BLOCK: "block:me" });
		await t.fire("session_start");
		assert.deepEqual(t.widgets.at(-1), ["⏵ tests pnpm test (loomux-job) — /jobs"]);
		t.selects.answer = ["Focus Rex pane"];
		await t.commands.get("jobs").handler("tests", t.ctx);
		assert.deepEqual(t.selects.at(-1).options, ["Show output", "Focus Rex pane", "Stop"]);
		assert.deepEqual(t.execs.at(-1), ["rex", "focus", "block:job-tests"]);
		await t.commands.get("jobs").handler("tail tests", t.ctx);
		assert.equal(t.notes.at(-1).message, "tests · running (loomux-job, rex) · pnpm test\ncompiling\nok 12 tests");
		await t.commands.get("jobs").handler("stop tests", t.ctx);
		assert.deepEqual(t.execs.at(-1), ["env", "LOOMUX_BACKEND=rex", "loomux-job", "stop", "tests"]);
		await t.commands.get("jobs").handler("stop herdr-root", t.ctx);
		assert.match(t.notes.at(-1).message, /no job herdr-root/);
		await t.fire("session_shutdown");
		// The same /jobs on Herdr: the widget, the job's last lines, focus on its own tab, stop on its backend.
		const h = setup({ HERDR_PANE_ID: "w1:p2" });
		await h.fire("session_start");
		assert.deepEqual(h.widgets.at(-1), ["⏵ herdr-no-tab pnpm test (loomux-job) · herdr-root pnpm test (loomux-job) · plain pnpm test (loomux-job) — /jobs"]);
		h.selects.answer = ["Focus Herdr tab"];
		await h.commands.get("jobs").handler("herdr-root", h.ctx);
		assert.deepEqual(h.selects.at(-1).options, ["Show output", "Focus Herdr tab", "Stop"]);
		assert.deepEqual(h.execs.at(-1), ["herdr", "tab", "focus", "w1:t4"]);
		await h.commands.get("jobs").handler("focus herdr-root", h.ctx);
		assert.deepEqual(h.execs.at(-1), ["herdr", "tab", "focus", "w1:t4"]);
		await h.commands.get("jobs").handler("tail herdr-root", h.ctx);
		assert.equal(h.notes.at(-1).message, "herdr-root · running (loomux-job, herdr) · pnpm test\nbuilding\nbuilt");
		// A record that names no tab yet offers no focus, and refuses one.
		await h.commands.get("jobs").handler("herdr-no-tab", h.ctx);
		assert.deepEqual(h.selects.at(-1).options, ["Show output", "Stop"]);
		const ran = h.execs.length;
		await h.commands.get("jobs").handler("focus herdr-no-tab", h.ctx);
		assert.equal(h.execs.length, ran);
		assert.match(h.notes.at(-1).message, /herdr-no-tab has no pane of its own/);
		await h.commands.get("jobs").handler("stop herdr-root", h.ctx);
		assert.deepEqual(h.execs.at(-1), ["env", "LOOMUX_BACKEND=herdr", "loomux-job", "stop", "herdr-root"]);
		await h.commands.get("jobs").handler("stop tests", h.ctx);
		assert.match(h.notes.at(-1).message, /no job tests/);
		await h.fire("session_shutdown");
	}

	// ---- the widget follows loomux-job's records by file events, with a slow backstop all along (#148) -----------
	{
		const watched = path.join(base, "watched");
		mkdirSync(watched);
		// A directory nothing writes to, made now so its own creation's events are past when it is watched below.
		const quiet = path.join(base, "quiet", "loomux-job", "rex");
		mkdirSync(quiet, { recursive: true });
		const env = { XDG_STATE_HOME: path.join(watched, "state"), REX_BLOCK: "block:w" };
		const rex = path.join(watched, "state", "loomux-job", "rex");
		const content = (name, fields) => JSON.stringify({
			name, summary: "make build", owner_lane: null, owner_pane: "block:w", runner_pid: process.pid, state: "running", ...fields });
		const record = (name, fields) => writeFileSync(path.join(rex, `${name}.json`), content(name, fields));
		// loomux-job's own write (shared.ReplaceFile): a dot-prefixed temporary file renamed over the record.
		const replace = (name, fields) => {
			const temp = path.join(rex, `.${name}.json.${process.pid}.tmp`);
			writeFileSync(temp, content(name, fields));
			renameSync(temp, path.join(rex, `${name}.json`));
		};
		const fsWatchers = () => process.getActiveResourcesInfo().filter((type) => type === "FSEventWrap").length;
		const shows = (t, text) => JSON.stringify(t.widgets.at(-1)) === JSON.stringify(text === undefined ? undefined : [text]);
		// Every watch a session opens goes through deps.watch: its options, and whether it is still open.
		const open = new Set();
		const options = [];
		const tracked = (path_, opts, listener) => {
			options.push(opts);
			const watcher = watch(path_, opts, listener);
			open.add(watcher);
			watcher.on("close", () => open.delete(watcher));
			return watcher;
		};
		// A closed watcher's handle goes at the next turn of the event loop (the earlier sections' included).
		await sleep(50);
		const before = fsWatchers();
		// pollMs 0: no timer at all, so only a file event can change the widget.
		const t = setup(env, { watch: tracked });
		await t.fire("session_start");
		assert.deepEqual(t.widgets, [], "no state directory, nothing shown");
		assert.ok(open.size > 0, "the session watches loomux-job's state (through a parent while it is missing)");
		// Nothing the watch holds keeps node alive (a Pi that never reaches session_shutdown still exits).
		assert.ok(options.every((opts) => opts?.persistent === false), `watch options ${JSON.stringify(options)}`);
		assert.equal(fsWatchers(), before, "no referenced watcher handle");
		// Past the settle read of a new watch (COALESCE_MS + SETTLE_MS): from here on, only a file event refreshes it.
		await sleep(400);
		// The state directory is created after the start: its records are picked up.
		mkdirSync(rex, { recursive: true });
		record("w1");
		await until(() => shows(t, "⏵ w1 make build (loomux-job) — /jobs"), "a record created in a state directory made after the start");
		// A record updated (written in place, then replaced through a temporary file), then ended, then removed; another
		// one created.
		record("w1", { summary: "make deploy" });
		await until(() => shows(t, "⏵ w1 make deploy (loomux-job) — /jobs"), "an updated record");
		replace("w1", { summary: "make release" });
		await until(() => shows(t, "⏵ w1 make release (loomux-job) — /jobs"), "a record replaced through a temporary file");
		record("w1", { state: "done" });
		await until(() => shows(t, undefined), "an ended record");
		replace("w2");
		await until(() => shows(t, "⏵ w2 make build (loomux-job) — /jobs"), "a second record, written through a temporary file");
		rmSync(path.join(rex, "w2.json"));
		await until(() => shows(t, undefined), "a removed record");
		// The state directory removed and made again within one burst: the new directory is watched, not the old one's
		// inode (inotify follows an inode; FSEvents, a path).
		rmSync(path.join(watched, "state"), { recursive: true });
		mkdirSync(rex, { recursive: true });
		await sleep(400);
		record("w3");
		await until(() => shows(t, "⏵ w3 make build (loomux-job) — /jobs"), "a record in a state directory made again");
		rmSync(path.join(rex, "w3.json"));
		await until(() => shows(t, undefined), "a removed record in the new directory");
		// The end of the session closes every watcher: no later event reaches the widget.
		await t.fire("session_shutdown");
		await sleep(50);
		assert.equal(open.size, 0, "every watcher closed on session_shutdown");
		const count = t.widgets.length;
		record("w4");
		await sleep(400);
		assert.equal(t.widgets.length, count, "no refresh after the end of the session");
		rmSync(path.join(rex, "w4.json"));

		// The helpers: a missing directory is watched through its nearest existing parent; a new watch reads the records
		// once more after it settles (an FSEvents stream starts asynchronously), once, without an event.
		assert.deepEqual(jobRecordDirs(env, home), [rex, path.join(watched, "state", "loomux-job", "herdr")]);
		assert.equal(watchTarget(path.join(watched, "none", "loomux-job", "rex")), watched);
		assert.equal(watchTarget(rex), rex);
		const reads = [];
		const probe = watchRecords(() => [quiet, path.join(base, "quiet", "none", "rex")], () => reads.push(Date.now()));
		assert.deepEqual(probe.watched().sort(), [path.join(base, "quiet"), quiet].sort());
		await until(() => reads.length === 1, "the settle read of a new watch");
		await sleep(400);
		assert.equal(reads.length, 1, "one settle read, no loop");
		// A job's log, result, lock and temporary files are not records: writing them, again and again, reads nothing
		// (inotify reports every write to a log).
		for (let i = 0; i < 5; i++) {
			writeFileSync(path.join(quiet, "build.log"), `line ${i}\n`, { flag: "a" });
			await sleep(150);
		}
		writeFileSync(path.join(quiet, "build.log.1"), "old\n");
		writeFileSync(path.join(quiet, "build.result"), "RESULT: done\n");
		writeFileSync(path.join(quiet, "build.lock"), "");
		writeFileSync(path.join(quiet, ".build.json.1.tmp"), "{}");
		await sleep(400);
		assert.equal(reads.length, 1, "a job's log, result, lock or temporary file read the records");
		// The temporary file renamed over a record is read.
		renameSync(path.join(quiet, ".build.json.1.tmp"), path.join(quiet, "build.json"));
		await until(() => reads.length === 2, "a read after a record replaced through a temporary file");
		await sleep(400);
		// A burst of writes is read once (a few times at most, when its events arrive in batches), not once per event.
		for (let i = 0; i < 20; i++) writeFileSync(path.join(quiet, `burst-${i}.json`), "{}");
		await until(() => reads.length > 2, "a read after a burst of writes");
		await sleep(400);
		assert.ok(reads.length - 2 <= 4, `a burst of 20 writes read ${reads.length - 2} times`);
		probe.close();

		// A watch that reports its own directory removed or renamed is opened again, even when the directory there now has
		// the same identity (Linux may give a directory made again the inode of the one removed): its old watch is dead.
		const opens = [];
		const fakeOpen = (dir, _opts, listener) => {
			const watcher = new EventEmitter();
			watcher.close = () => {};
			opens.push({ dir, listener });
			return watcher;
		};
		const changes = [];
		const selfProbe = watchRecords(() => [quiet], () => changes.push(Date.now()), fakeOpen);
		assert.equal(opens.length, 1, "one watch on the record directory");
		await until(() => changes.length === 1, "the settle read of the fake watch");
		opens[0].listener("rename", path.basename(quiet));
		await until(() => opens.length === 2, "the watch opened again after its directory reported itself gone");
		opens[1].listener("rename", null);
		await until(() => opens.length === 3, "the watch opened again after an event with no name");
		// A record event, and a change naming the directory itself (macOS reports some that way), are read, never reopened.
		const readsBefore = changes.length;
		opens[2].listener("change", "x.json");
		await until(() => changes.length > readsBefore, "the read after a record event");
		const readsAfter = changes.length;
		opens[2].listener("change", path.basename(quiet));
		await until(() => changes.length > readsAfter, "the read after a change naming the directory");
		assert.equal(opens.length, 3, "a record event or a change naming the directory does not reopen the watch");
		selfProbe.close();

		// A watcher left open does not keep node alive: a process that watches, sees a record written and never closes
		// its watcher exits on its own.
		const child = spawn(process.execPath, ["--input-type=module", "-e", `
			import { registerHooks } from "node:module";
			import { writeFileSync } from "node:fs";
			const stubs = ${JSON.stringify({ "@earendil-works/pi-coding-agent": agentStub, "@earendil-works/pi-tui": tuiStub })};
			registerHooks({ resolve(specifier, context, next) {
				if (stubs[specifier]) return { url: "data:text/javascript," + encodeURIComponent(stubs[specifier]), shortCircuit: true };
				return next(specifier, context);
			} });
			const { watchRecords } = await import(process.argv[1]);
			watchRecords(() => [process.argv[2]], () => {});
			setTimeout(() => writeFileSync(process.argv[2] + "/x.json", "{}"), 300);
		`, `${pkg}/background.ts`, quiet], { stdio: ["ignore", "ignore", "inherit"] });
		let limit;
		const exit = await Promise.race([new Promise((resolve) => child.once("exit", resolve)),
			new Promise((resolve) => { limit = setTimeout(resolve, 5000, "still running"); })]);
		clearTimeout(limit);
		child.kill("SIGKILL");
		assert.equal(exit, 0, "a process still watching exits on its own");

		// The backstop, all along while the session watches: it rereads the records every pollMs and re-arms the watches.
		// A watch that never reports (a missed directory, inotify's reused inode, a moved parent): the record is still shown.
		const fake = (log) => (path_, opts) => {
			log.push(path_);
			const watcher = new EventEmitter();
			watcher.close = () => watcher.emit("close");
			return watcher;
		};
		const deaf = [];
		const idle = setup(env, { pollMs: 100, watch: fake(deaf) });
		await idle.fire("session_start");
		assert.ok(deaf.length > 0, "the session watches through deps.watch");
		await sleep(250);
		record("missed");
		await until(() => shows(idle, "⏵ missed make build (loomux-job) — /jobs"), "the backstop reading a record no event reported", 2000);
		rmSync(path.join(rex, "missed.json"));
		await until(() => shows(idle, undefined), "the backstop reading the record gone", 2000);
		await idle.fire("session_shutdown");

		// A watch that fails (at once, or later with an error) is armed again by the backstop, which reads the records
		// meanwhile.
		const armed = [];
		let broken = true;
		let failing;
		const flaky = (path_, opts) => {
			armed.push(path_);
			if (broken) throw Object.assign(new Error("watch failed"), { code: "EMFILE" });
			failing = fake([])(path_, opts);
			return failing;
		};
		const f = setup(env, { pollMs: 100, watch: flaky });
		await f.fire("session_start");
		assert.ok(armed.length > 0, "the session watches through deps.watch");
		broken = false;
		await until(() => failing, "the backstop arming a watch that failed at once", 2000);
		// The error comes while idle, past the new watch's settle read (COALESCE_MS + SETTLE_MS).
		await sleep(400);
		failing.emit("error", Object.assign(new Error("watch lost"), { code: "ENOSPC" }));
		const again = armed.length;
		await until(() => armed.length > again, "the backstop arming a watch that failed later", 2000);
		record("flaky");
		await until(() => shows(f, "⏵ flaky make build (loomux-job) — /jobs"), "a record read while a watch fails", 2000);
		rmSync(path.join(rex, "flaky.json"));
		await until(() => shows(f, undefined), "the record gone");
		await f.fire("session_shutdown");

		// A session without a UI shows no widget, so it watches nothing and runs no backstop.
		const quietLog = [];
		const n = setup(env, { pollMs: 50, watch: fake(quietLog) });
		n.ctx.hasUI = false;
		record("headless");
		await n.fire("session_start");
		await sleep(250);
		assert.deepEqual(quietLog, [], "a session without a UI opens no watcher");
		assert.deepEqual(n.widgets, [], "a session without a UI refreshes no widget");
		await n.fire("session_shutdown");
		rmSync(path.join(rex, "headless.json"));

		// A runner killed by SIGKILL writes nothing: the backstop drops its job.
		const runner = spawn("sleep", ["60"], { stdio: "ignore" });
		try {
			await new Promise((resolve) => runner.once("spawn", resolve));
			const b = setup(env, { pollMs: 100 });
			record("killed", { runner_pid: runner.pid });
			await b.fire("session_start");
			assert.ok(shows(b, "⏵ killed make build (loomux-job) — /jobs"));
			// The record's own write events are read first: after this, only the backstop can notice the kill.
			await sleep(400);
			const exited = new Promise((resolve) => runner.once("exit", resolve));
			runner.kill("SIGKILL");
			await exited;
			await until(() => shows(b, undefined), "the backstop dropping a SIGKILLed runner's job");
			await b.fire("session_shutdown");
		} finally {
			runner.kill("SIGKILL");
		}
		rmSync(path.join(rex, "killed.json"));
		await sleep(50);
		assert.equal(fsWatchers(), before);
	}

	// ---- the loomux rename (#310) after its compatibility release (v0.2.0): only loomux-job's state is read and only ----
	// ---- loomux-job is run; the former mux-job's records and command are not ----
	{
		const renamed = path.join(base, "renamed");
		const env = { XDG_STATE_HOME: path.join(renamed, "state") };
		const renamedHome = path.join(renamed, "home");
		const job = (dir, name, summary) => {
			mkdirSync(path.join(renamed, "state", dir, "rex"), { recursive: true });
			writeFileSync(path.join(renamed, "state", dir, "rex", `${name}.json`), JSON.stringify({
				name, state: "running", runner_pid: process.pid, owner_pane: "block:r1", summary }));
		};
		job("mux-job", "before", "old run");
		const listed = () => muxJobs({ ...env, REX_BLOCK: "block:r1" }, renamedHome).map((entry) => `${entry.name} ${entry.summary}`);
		assert.deepEqual(listed(), [], "a former mux-job record is not listed");
		job("loomux-job", "after", "new run");
		job("mux-job", "both", "former record");
		job("loomux-job", "both", "loomux record");
		assert.deepEqual(listed(), ["after new run", "both loomux record"]);
		assert.deepEqual(jobStateDirs(env, renamedHome), [path.join(renamed, "state", "loomux-job")]);
		assert.deepEqual(jobStateDirs({}, renamedHome), [path.join(renamedHome, ".local/state", "loomux-job")]);
		assert.equal(jobCommand(renamedHome), "loomux-job");
		mkdirSync(path.join(renamedHome, ".local/bin"), { recursive: true });
		writeFileSync(path.join(renamedHome, ".local/bin/mux-job"), "");
		assert.equal(jobCommand(renamedHome), "loomux-job", "the former mux-job is never run");
		writeFileSync(path.join(renamedHome, ".local/bin/loomux-job"), "");
		assert.equal(jobCommand(renamedHome), path.join(renamedHome, ".local/bin/loomux-job"));
	}

	// ---- package wiring --------------------------------------------------------------------------------------
	{
		const manifest = JSON.parse(readFileSync(path.join(pkg, "package.json"), "utf8"));
		assert.ok(manifest.pi.extensions.includes("./background.ts"));
		for (const file of ["background.ts", "wake.ts", "activity.ts"]) assert.ok(manifest.files.includes(file), file);
	}
} finally {
	rmSync(base, { recursive: true, force: true });
}

console.log("pi background tests passed");
