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
export class CustomEditor {
  constructor(tui, theme, keybindings, options = {}) {
    this.tui = tui; this.theme = theme; this.keybindings = keybindings; this.options = options;
    this.embedWorkingStatus = options.embedWorkingStatus ?? false;
    this.text = ""; this.actionHandlers = new Map(); this.handled = []; this.autocomplete = false;
  }
  getText() { return this.text; }
  setText(t) { this.text = t; }
  getExpandedText() { return this.text; }
  submitValue() {
    const val = this.getExpandedText().trim();
    this.text = "";
    this.onSubmit?.(val);
  }
  isShowingAutocomplete() { return this.autocomplete; }
  confirmAutocomplete() { return this.autocomplete ? "applied" : "none"; }
  handleInput(data) { this.handled.push(data); }
}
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
const tuiStub = `
const strip = (s) => s.replace(/\\x1b\\[[0-9;]*m/g, "");
export const isKeyRelease = (data) => /:3[u~A-Z]$/.test(data);
export const matchesKey = (data, key) => {
  if (key === "ctrl+b") return data === "\\x02" || data === "\\x1b[98;5u" || data === "\\x1b[98;5:3u";
  if (key === "ctrl+enter") return data === "\\x1b[13;5u" || data === "\\x1b[13;5:3u" || data === "\\x1b[27;5;13~";
  if (key === "escape") return data === "\\x1b" || data === "\\x1b[27u";
  if (key === "ctrl+c") return data === "\\x03";
  if (key === "up") return data === "\\x1b[A";
  if (key === "down") return data === "\\x1b[B";
  if (key === "enter") return data === "\\r" || data === "\\n";
  return false;
};
export const visibleWidth = (s) => [...strip(s)].length;
export const truncateToWidth = (s, w, ellipsis = "…") => {
  const plain = strip(s);
  if ([...plain].length <= w) return s;
  if (w <= 0) return "";
  const take = Math.max(0, w - [...ellipsis].length);
  return [...plain].slice(0, take).join("") + ellipsis;
};`;
registerHooks({
	resolve(specifier, context, next) {
		if (specifier === "@earendil-works/pi-coding-agent") return { url: `data:text/javascript,${encodeURIComponent(agentStub)}`, shortCircuit: true };
		if (specifier === "@earendil-works/pi-tui") return { url: `data:text/javascript,${encodeURIComponent(tuiStub)}`, shortCircuit: true };
		return next(specifier, context);
	},
});
globalThis.piBuffer = [];
const { createBackground, tailLines, muxJobs, duration, stateDir, readTail, WIDGET, MESSAGE_TYPE, JOB_MESSAGE_TYPE,
	WAIT_EVENT, SEND_NOW_KEY, jobStateDirs, jobCommand, jobRecordDirs, watchTarget, watchRecords } =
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

function setup(env = {}, deps = {}, opts = {}) {
	const tools = new Map();
	const commands = new Map();
	const handlers = new Map();
	const messageRenderers = new Map();
	const events = [];
	const sent = [];
	const execs = [];
	const widgets = [];
	const notes = [];
	let input;
	let editorFactory = opts.existingEditorFactory;
	let idle = false;
	const selects = [];
	const overlays = [];
	const pi = {
		on(name, fn) { handlers.set(name, [...(handlers.get(name) ?? []), fn]); },
		registerTool(tool) { tools.set(tool.name, tool); },
		registerCommand(name, options) { commands.set(name, options); },
		registerMessageRenderer(type, renderer) { messageRenderers.set(type, renderer); },
		registerShortcut() { throw new Error("background.ts must not register a shortcut"); },
		sendMessage(message, options) { sent.push({ message, options }); },
		getSettings() { return {}; },
		async exec(command, args) { execs.push([command, ...args.map((arg) => (arg.includes("/") ? path.basename(arg) : arg))]); return { code: 0, stdout: "", stderr: "" }; },
		events: { on() {}, emit(name, payload) { events.push({ name, payload }); } },
	};
	const theme = { fg: (_token, text) => text, bold: (text) => text };
	const ctx = {
		cwd,
		hasUI: true,
		mode: "tui",
		isIdle: () => idle,
		sessionManager: { getSessionId: () => "s1", getSessionFile: () => undefined },
		ui: {
			onTerminalInput(handler) { input = handler; return () => { input = undefined; }; },
			setWidget(key, content) { assert.equal(key, WIDGET); widgets.push(content); },
			notify(message, type) { notes.push({ message, type }); },
			async select(title, options) { selects.push({ title, options }); return selects.answer?.shift(); },
			getEditorComponent() { return editorFactory; },
			setEditorComponent(factory) { editorFactory = factory; },
			...(opts.withCustom ? {
				async custom(factory, options) {
					return await new Promise((resolve) => {
						let renders = 0;
						const tui = { requestRender() { renders++; } };
						const comp = factory(tui, theme, {}, (res) => { comp.dispose?.(); resolve(res); });
						overlays.push({ comp, options, renders: () => renders });
						if (opts.onOverlay) opts.onOverlay(comp, options, tui);
					});
				},
			} : {}),
		},
	};
	createBackground({ env: { XDG_STATE_HOME: state, ...env }, home, pollMs: 0, operations, ...deps })(pi);
	const fire = async (name, event = {}) => {
		let last;
		for (const fn of handlers.get(name) ?? []) last = await fn(event, ctx);
		return last;
	};
	const bash = tools.get("bash");
	const run = (command, timeout, signal, onUpdate) => bash.execute("t1", { command, ...(timeout === undefined ? {} : { timeout }) }, signal, onUpdate, ctx);
	const makeEditor = () => editorFactory?.({}, {}, {});
	return {
		ctx, tools, commands, messageRenderers, events, sent, execs, widgets, notes, selects, overlays, theme,
		fire, run, key: (data) => input?.(data), hasInput: () => !!input, makeEditor, setIdle: (v) => { idle = v; },
	};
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

	// ---- Ctrl+Enter send-now + detach, Kitty key-release guard, user_bash, mux:lane-wait, session switch, -----
	// ---- message renderers, and interactive /jobs overlay (#706) -----------------------------------------------
	{
		assert.equal(SEND_NOW_KEY, "ctrl+enter");
		assert.equal(WAIT_EVENT, "mux:lane-wait");
		const t = setup();
		assert.ok(t.messageRenderers.has(MESSAGE_TYPE), "pi-bg message renderer registered");
		assert.ok(t.messageRenderers.has(JOB_MESSAGE_TYPE), "loomux-job message renderer registered");
		await t.fire("session_start");
		const editor = t.makeEditor();
		assert.ok(editor, "BackgroundEditor registered in TUI");
		assert.equal(editor.embedWorkingStatus, true, "BackgroundEditor keeps Pi's embedded working status");
		const order = [];
		// Mirrors Pi's real onSubmit: streaming branch clears the editor, idle branch does NOT clear it (the editor's
		// submitValue() must clear it), and `!cmd` awaits the user_bash execution.
		editor.onSubmit = async (text) => {
			order.push(`submit-start:${text}`);
			if (text.startsWith("!")) {
				const ub = await t.fire("user_bash", { type: "user_bash", command: text.slice(1).trim(), excludeFromContext: false, cwd });
				await ub.operations.exec(text.slice(1).trim(), cwd, { onData: () => {} });
			} else if (!t.ctx.isIdle() && !/^\/[a-zA-Z0-9_:-]+(?:\s|$)/.test(text)) {
				editor.setText("");
				await sleep(25);
			}
			order.push(`submit-done:${text}`);
		};

		// Kitty key-release on Ctrl+B and Ctrl+Enter is ignored while bash runs.
		const updates = [];
		const call = t.run("npm test", undefined, undefined, (u) => updates.push(u));
		const proc = procs.at(-1);
		proc.emit("running\n");
		assert.equal(updates.at(-1).details.backgroundable, true);
		assert.equal(typeof updates.at(-1).details.elapsedMs, "number");
		assert.equal(t.key("\x1b[98;5:3u"), undefined, "Ctrl+B key release must not detach");
		editor.handleInput("\x1b[13;5:3u");
		await sleep(10);
		assert.equal(t.events.length, 0, "Ctrl+Enter key release must not detach");

		// Busy + text in editor: Ctrl+Enter awaits onSubmit BEFORE detaching (no steer race).
		editor.setText("check the logs too");
		editor.handleInput("\x1b[13;5u");
		const res = await call;
		order.push("detached");
		assert.deepEqual(order, ["submit-start:check the logs too", "submit-done:check the logs too", "detached"]);
		assert.equal(editor.getText(), "");
		assert.equal(res.details.backgroundJob, "bg-1");
		assert.equal(res.details.summary, "npm test");
		assert.deepEqual(res.details.outputSoFar, ["running"]);
		assert.ok(res.details.logPath);
		// mux:lane-wait announced active on detach and cleared on finish.
		assert.deepEqual(t.events.at(-1), {
			name: WAIT_EVENT,
			payload: { active: true, lane: "bg-1", label: "Background bg-1: npm test" },
		});
		proc.exit(0);
		await until(() => t.sent.length === 1, "bg-1 finish");
		assert.deepEqual(t.events.at(-1), { name: WAIT_EVENT, payload: { active: false, lane: "bg-1" } });
		assert.equal(t.sent[0].message.details.job, "bg-1");
		assert.equal(t.sent[0].message.details.state, "done");

		// Busy + empty editor: Ctrl+Enter detaches immediately.
		editor.setText("");
		const call2 = t.run("sleep 9");
		editor.handleInput("\x1b[13;5u");
		const res2 = await call2;
		assert.equal(res2.details.backgroundJob, "bg-2");

		// Busy + Unix path starting with `/` (not a slash command): submits as steer and detaches!
		order.length = 0;
		const callPath = t.run("sleep 11");
		editor.setText("/tmp/foo.log fails");
		editor.handleInput("\x1b[13;5u");
		assert.equal((await callPath).details.backgroundJob, "bg-3");
		assert.ok(order.includes("submit-done:/tmp/foo.log fails"));

		// Idle + text in editor (or /command while busy): Ctrl+Enter clears editor and submits without detaching (B1).
		order.length = 0;
		const call3 = t.run("sleep 10");
		editor.setText("/jobs");
		editor.handleInput("\x1b[13;5u");
		await until(() => order.includes("submit-done:/jobs"), "slash submit");
		assert.equal(editor.getText(), "", "slash command submit clears editor");
		assert.equal(t.events.filter((e) => e.payload.lane === "bg-4").length, 0);
		t.setIdle(true);
		editor.setText("hello idle");
		editor.handleInput("\x1b[13;5u");
		await until(() => order.includes("submit-done:hello idle"), "idle submit");
		assert.equal(editor.getText(), "", "idle Ctrl+Enter clears editor so a second press does not resend");
		assert.equal(t.events.filter((e) => e.payload.lane === "bg-4").length, 0);
		t.setIdle(false);
		// Autocomplete open: Ctrl+Enter applies suggestion and does not submit or detach.
		editor.autocomplete = true;
		editor.setText("auto");
		editor.handleInput("\x1b[13;5u");
		await sleep(15);
		assert.ok(!order.includes("submit-start:auto"));
		editor.autocomplete = false;
		procs.at(-1).exit(0);
		await call3;

		// B2: `!cmd` started with Ctrl+Enter clears editor and CAN be detached with a second Ctrl+Enter.
		order.length = 0;
		t.setIdle(true);
		editor.setText("!sleep 300");
		editor.handleInput("\x1b[13;5u");
		assert.equal(editor.getText(), "", "!cmd Ctrl+Enter clears editor");
		await until(() => procs.at(-1)?.command === "sleep 300", "!sleep started");
		const bangProc = procs.at(-1);
		editor.handleInput("\x1b[13;5u");
		await until(() => order.includes("submit-done:!sleep 300"), "second Ctrl+Enter detaches !sleep");
		// N3: detached `!` delivers with nextTurn + notify (never wakes the model unasked).
		const notesBeforeBang = t.notes.length;
		const sentBeforeBang = t.sent.length;
		bangProc.exit(0);
		await until(() => t.sent.length > sentBeforeBang && t.notes.length > notesBeforeBang, "! finish");
		assert.deepEqual(t.sent.at(-1).options, { deliverAs: "nextTurn" });
		assert.match(t.notes.at(-1).message, /^Background job bg-5 \(sleep\) ended: exit 0/);
		t.setIdle(false);

		// N1: synchronous throw and async rejection in onSubmit do not wedge sendingNow or escape unhandled.
		const origSubmit = editor.onSubmit;
		const syncCall = t.run("sleep 20");
		editor.onSubmit = () => { throw new Error("sync boom"); };
		editor.setText("will throw");
		editor.handleInput("\x1b[13;5u");
		await until(() => t.notes.at(-1)?.message === "sync boom", "sync throw notified");
		editor.setText("");
		editor.handleInput("\x1b[13;5u");
		assert.equal((await syncCall).details.backgroundJob, "bg-6", "Ctrl+Enter still works after sync throw");

		const asyncCall = t.run("sleep 21");
		editor.onSubmit = async () => { throw new Error("async boom"); };
		editor.setText("will reject");
		editor.handleInput("\x1b[13;5u");
		await until(() => t.notes.at(-1)?.message === "async boom", "async rejection notified");
		editor.setText("");
		editor.handleInput("\x1b[13;5u");
		assert.equal((await asyncCall).details.backgroundJob, "bg-7", "Ctrl+Enter still works after rejection");
		editor.onSubmit = origSubmit;

		// user_bash (`!` and `!!`): `!` detaches and delivers nextTurn + notify; `!!` detaches and only notifies.
		const ub1 = await t.fire("user_bash", { type: "user_bash", command: "make build", excludeFromContext: false, cwd });
		assert.ok(ub1?.operations);
		const userChunks = [];
		const ub1Run = ub1.operations.exec("make build", cwd, { onData: (d) => userChunks.push(String(d)) });
		const ub1Proc = procs.at(-1);
		ub1Proc.emit("compiling\n");
		assert.deepEqual(t.key("\x02"), { consume: true });
		const ub1Res = await ub1Run;
		assert.equal(ub1Res.exitCode, null);
		assert.match(userChunks.join(""), /\[Moved to background as bg-8 — \/jobs\]/);
		const sentBeforeUb1 = t.sent.length;
		ub1Proc.emit("built\n");
		ub1Proc.exit(0);
		await until(() => t.sent.length > sentBeforeUb1, "user_bash ! finish");
		assert.deepEqual(t.sent.at(-1).options, { deliverAs: "nextTurn" });
		assert.match(t.sent.at(-1).message.content, /^Background job bg-8 \(make build\) ended: exit 0/);

		const ub2 = await t.fire("user_bash", { type: "user_bash", command: "tail -f x", excludeFromContext: true, cwd });
		const ub2Run = ub2.operations.exec("tail -f x", cwd, { onData: () => {} });
		const ub2Proc = procs.at(-1);
		editor.setText("");
		editor.handleInput("\x1b[13;5u");
		assert.equal((await ub2Run).exitCode, null);
		const sentBefore = t.sent.length;
		const notesBefore = t.notes.length;
		ub2Proc.exit(0);
		await until(() => t.notes.length > notesBefore, "!! notify");
		await sleep(30);
		assert.equal(t.sent.length, sentBefore, "!! must not wake or send a message to the model");
		assert.match(t.notes.at(-1).message, /^Background job bg-9 \(tail\) ended: exit 0/);

		// Session replacement (/new): previous jobs are cleared and a slow-stopping old job never leaks into new session.
		const slow = t.run("slow-stop old");
		const slowProc = procs.at(-1);
		assert.deepEqual(t.key("\x02"), { consume: true });
		await slow;
		const sentBeforeSwitch = t.sent.length;
		await t.fire("session_shutdown");
		await t.fire("session_start");
		// Old job finishes AFTER the new session started: must stay silent and absent from /jobs.
		slowProc.fail("aborted");
		await sleep(40);
		assert.equal(t.sent.length, sentBeforeSwitch, "old session job must not message new session");
		await t.commands.get("jobs").handler("tail bg-1", t.ctx);
		assert.match(t.notes.at(-1).message, /no job bg-1/, "previous session jobs cleared on session_start");
		await t.fire("session_shutdown");
	}

	// ---- Wrapping an existing editor factory preserves its handleInput while adding Ctrl+Enter ----------------
	{
		const forwarded = [];
		const existingFactory = () => ({
			text: "",
			getText() { return this.text; },
			handleInput(d) { forwarded.push(d); },
		});
		const t = setup({}, {}, { existingEditorFactory: existingFactory });
		await t.fire("session_start");
		const editor = t.makeEditor();
		editor.handleInput("a");
		assert.deepEqual(forwarded, ["a"]);
		const call = t.run("sleep 5");
		editor.handleInput("\x1b[13;5u");
		const res = await call;
		assert.equal(res.details.backgroundJob, "bg-1");
		assert.deepEqual(forwarded, ["a"], "Ctrl+Enter consumed before wrapped editor");
		await t.fire("session_shutdown");
	}

	// ---- Message renderers (pi-bg and loomux-job) and interactive /jobs overlay -------------------------------
	{
		const t = setup({ REX_BLOCK: "block:ov" }, {}, {
			withCustom: true,
			onOverlay: (comp, options) => {
				assert.equal(options.overlay, true);
				const firstRender = comp.render(80).join("\n");
				assert.match(firstRender, /Background jobs \(2 running · 2 total\)/);
				assert.match(firstRender, /bg-1/);
				assert.match(firstRender, /live output line/);
				// Navigate down to mux job, refresh, then focus (which closes on success).
				comp.handleInput("\x1b[B");
				const secondRender = comp.render(80).join("\n");
				assert.match(secondRender, /ext-job/);
				assert.match(secondRender, /f focus/);
				comp.handleInput("r");
				assert.match(comp.render(80).join("\n"), /Refreshed/);
				// Key release ignored.
				comp.handleInput("\x1b[13;5:3u");
				// Focus external job closes overlay cleanly.
				comp.handleInput("f");
			},
		});
		// Message renderer: compact collapsed, full expanded, sanitized control escapes.
		const bgRenderer = t.messageRenderers.get(MESSAGE_TYPE);
		const collapsed = bgRenderer({
			customType: MESSAGE_TYPE,
			content: "raw",
			details: {
				job: "bg-1", summary: "npm test", command: "npm test", state: "done", exitCode: 0, duration: "4s",
				logPath: "/tmp/bg-1.log", tail: ["l1", "l2", "l3", "\x1b[31ml4\x1b[0m"],
			},
		}, { expanded: false, outputPad: 1, keyText: () => "ctrl+o" }, t.theme).render(80).join("\n");
		assert.match(collapsed, /⏺ Background\(bg-1 · npm test\) \(exit 0 · 4s\)/);
		assert.match(collapsed, /… \+1 line \(ctrl\+o to expand\)/);
		assert.match(collapsed, /l4/);
		assert.ok(!collapsed.includes("\x1b[31m"));
		const expanded = bgRenderer({
			customType: MESSAGE_TYPE,
			content: "raw",
			details: {
				job: "bg-1", summary: "npm test", command: "npm test", state: "done", exitCode: 0, duration: "4s",
				logPath: "/tmp/bg-1.log", tail: ["l1", "l2"],
			},
		}, { expanded: true, outputPad: 1 }, t.theme).render(80).join("\n");
		assert.match(expanded, /Command: npm test/);
		assert.match(expanded, /Log: \/tmp\/bg-1\.log/);
		assert.match(expanded, /RESULT: done/);

		const jobRenderer = t.messageRenderers.get(JOB_MESSAGE_TYPE);
		// Real loomux-job result format (`tools/loomux/internal/job/runner.go`).
		const realLoomuxResult = [
			"loomux-job build: exit 0 after 12s (make test)",
			"started 18:00:00, ended 18:00:12; cwd /repo",
			"log: /tmp/build.log (loomux-job log build)",
			"last 2 lines of output:",
			"  compiling",
			"  ok 42 tests",
			"RESULT: done",
		].join("\n");
		const jobRendered = jobRenderer({
			customType: JOB_MESSAGE_TYPE,
			content: realLoomuxResult,
		}, { expanded: false, outputPad: 1, keyText: () => "ctrl+o" }, t.theme).render(80).join("\n");
		assert.match(jobRendered, /⏺ Job\(build · make test\) \(exit 0 after 12s\)/);
		assert.match(jobRendered, /compiling/);
		assert.match(jobRendered, /ok 42 tests/);
		assert.ok(!jobRendered.includes("started 18:00:00"), "metadata hidden when collapsed");
		const jobExpanded = jobRenderer({
			customType: JOB_MESSAGE_TYPE,
			content: realLoomuxResult,
		}, { expanded: true, outputPad: 1 }, t.theme).render(80).join("\n");
		assert.match(jobExpanded, /Log: \/tmp\/build\.log/);
		assert.match(jobExpanded, /RESULT: done/);

		// N5: short terminal (24 rows -> 19-row overlay budget) keeps hints and bottom border inside the budget.
		const shortTest = setup({ REX_BLOCK: "block:ov" }, {}, {
			withCustom: true,
			onOverlay: (comp, _options, tui) => {
				tui.terminal = { rows: 24 };
				const rows = comp.render(80);
				assert.ok(rows.length <= 19, `short terminal overlay ${rows.length} rows exceeds 19`);
				assert.match(rows.at(-2), /Esc close/);
				assert.match(rows.at(-1), /^╰.*╯$/);
				comp.handleInput("\x1b");
			},
		});
		await shortTest.fire("session_start");
		const manyLines = shortTest.run("echo many");
		procs.at(-1).emit(Array.from({ length: 25 }, (_, i) => `out-${i}`).join("\n") + "\n");
		shortTest.key("\x02");
		await manyLines;
		await shortTest.commands.get("jobs").handler("", shortTest.ctx);
		await shortTest.fire("session_shutdown");

		// Create a running loomux-job record and a running pi-bg job, then open /jobs overlay.
		const rex = path.join(state, "loomux-job", "rex");
		mkdirSync(rex, { recursive: true });
		writeFileSync(path.join(rex, "ext-job.log"), "ext line\n");
		writeFileSync(path.join(rex, "ext-job.json"), JSON.stringify({
			name: "ext-job", summary: "cargo test", owner_lane: null, owner_pane: "block:ov",
			runner_pid: process.pid, state: "running", block_id: "block:job-ext",
			log: path.join(rex, "ext-job.log"), created_at: Date.now() / 1000 - 15,
		}));
		await t.fire("session_start");
		const c = t.run("echo live");
		procs.at(-1).emit("live output line\n");
		t.key("\x02");
		await c;
		await t.commands.get("jobs").handler("", t.ctx);
		assert.deepEqual(t.execs.at(-1), ["rex", "focus", "block:job-ext"]);
		// Stop via overlay (`k`) and close via `Esc`.
		const stopTest = setup({ REX_BLOCK: "block:ov" }, {}, {
			withCustom: true,
			onOverlay: (comp) => {
				comp.handleInput("k");
				setTimeout(() => comp.handleInput("\x1b"), 25);
			},
		});
		await stopTest.fire("session_start");
		const c2 = stopTest.run("sleep 99");
		const c2Proc = procs.at(-1);
		stopTest.key("\x02");
		await c2;
		await stopTest.commands.get("jobs").handler("", stopTest.ctx);
		assert.equal(c2Proc.signal.aborted, true, "k in /jobs overlay stops selected pi-bg job");
		await stopTest.fire("session_shutdown");
		await t.fire("session_shutdown");
		rmSync(path.join(rex, "ext-job.json"));
	}

	// ---- package wiring --------------------------------------------------------------------------------------
	{
		const manifest = JSON.parse(readFileSync(path.join(pkg, "package.json"), "utf8"));
		assert.ok(manifest.pi.extensions.includes("./background.ts"));
		for (const file of ["background.ts", "background-ui.ts", "wake.ts", "activity.ts"]) assert.ok(manifest.files.includes(file), file);
	}
} finally {
	rmSync(base, { recursive: true, force: true });
}

console.log("pi background tests passed");
