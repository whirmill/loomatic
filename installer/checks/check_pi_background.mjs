#!/usr/bin/env node
// Runtime check of loomatic-core's background.ts (the repository's source) on the pinned Pi 1.12.0's real bash tool
// and key parser: the override keeps Pi's bash
// (same prompt metadata, results, errors, timeout and abort), Ctrl+B moves a running call to the background
// (the turn goes on with the output so far, the command keeps running past the model's timeout and the turn's
// abort, its outcome arrives as a steer with exit code, last lines, log and RESULT line), the key passes through
// when no call runs, the widget follows running jobs (these and this pane's loomux-job jobs, never the former mux-job
// directory's), /jobs shows output, focuses a loomux-job job's own pane (its Rex block, its Herdr tab) and stops
// jobs, and a session's end stops its jobs silently.
// Temporary state directories only; the Pi SDK comes from the pinned runtime (PI_SDK_DIR or `pi` on PATH), so it runs
// with installer/sync verify's Pi probes; pi-packages/pi-loomatic-core/test/test_pi_background.mjs is the hermetic test on a stub SDK.
import assert from "node:assert/strict";
import { mkdtempSync, mkdirSync, readFileSync, rmSync, statSync, writeFileSync, existsSync } from "node:fs";
import { registerHooks } from "node:module";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import { resolvePiSdk } from "../../tests/pi-testkit/pi_sdk.mjs";

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../..");
const pkg = path.join(root, "pi-packages/pi-loomatic-core");
const sdk = resolvePiSdk();
const sdkParent = pathToFileURL(path.join(sdk, "package.json")).href;
// The package imports Pi's modules by name, as Pi's loader provides them; resolve them from the pinned SDK.
registerHooks({
	resolve(specifier, context, nextResolve) {
		if (specifier.startsWith("@earendil-works/")) {
			if (specifier === "@earendil-works/pi-coding-agent") return { url: pathToFileURL(path.join(sdk, "dist/index.js")).href, shortCircuit: true };
			return nextResolve(specifier, { ...context, parentURL: sdkParent });
		}
		return nextResolve(specifier, context);
	},
});
const { createBashToolDefinition } = await import("@earendil-works/pi-coding-agent");
const { createBackground, tailLines, muxJobs, duration, stateDir, WIDGET, MESSAGE_TYPE } = await import(`${pkg}/background.ts`);
const { wrapEditorWithPrompt } = await import(`${root}/pi-packages/pi-render/src/chrome.ts`);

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
		await sleep(20);
	}
}

function setup(env = {}) {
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
	let editorFactory;
	const selects = [];
	const pi = {
		on(name, fn) { handlers.set(name, [...(handlers.get(name) ?? []), fn]); },
		registerTool(tool) { tools.set(tool.name, tool); },
		registerCommand(name, options) { commands.set(name, options); },
		registerMessageRenderer(type, renderer) { messageRenderers.set(type, renderer); },
		registerShortcut() { throw new Error("background.ts must not register a shortcut"); },
		sendMessage(message, options) { sent.push({ message, options }); },
		getSettings() { return {}; },
		async exec(command, args) { execs.push([path.basename(command), ...args]); return { code: 0, stdout: "", stderr: "" }; },
		events: { on() {}, emit(name, payload) { events.push({ name, payload }); } },
	};
	const ctx = {
		cwd,
		hasUI: true,
		mode: "tui",
		isIdle: () => false,
		model: undefined,
		thinkingLevel: undefined,
		sessionManager: { getSessionId: () => "s1", getSessionFile: () => undefined },
		ui: {
			onTerminalInput(handler) { input = handler; return () => { input = undefined; }; },
			setWidget(key, content) { assert.equal(key, WIDGET); widgets.push(content); },
			notify(message, type) { notes.push({ message, type }); },
			async select(title, options) { selects.push({ title, options }); return selects.answer?.shift(); },
			getEditorComponent() { return editorFactory; },
			setEditorComponent(factory) { editorFactory = factory; },
		},
	};
	createBackground({ env: { XDG_STATE_HOME: state, ...env }, home, pollMs: 0 })(pi);
	const fire = async (name, event = {}) => {
		let last;
		for (const fn of handlers.get(name) ?? []) last = await fn(event, ctx);
		return last;
	};
	const bash = tools.get("bash");
	const run = (command, timeout, signal, onUpdate) => bash.execute("t1", { command, ...(timeout === undefined ? {} : { timeout }) }, signal, onUpdate, ctx);
	const makeEditor = () => editorFactory?.(
		{ terminal: { rows: 20, columns: 80 }, requestRender() {} },
		{ borderColor: (s) => s, selectList: { selectedPrefix: (s) => s, selectedText: (s) => s, description: (s) => s, scrollInfo: (s) => s, noMatch: (s) => s } },
		{ matches: () => false, getKeys: () => [] },
	);
	return { pi, ctx, tools, commands, handlers, messageRenderers, events, sent, execs, widgets, notes, selects, fire, run, key: (data) => input?.(data), hasInput: () => !!input, makeEditor };
}

try {
	// ---- helpers ---------------------------------------------------------------------------------------------
	assert.deepEqual(tailLines("a\nb\x1b[31mred\x1b[0m\nprogress 10%\rprogress 100%\n\n"), ["a", "bred", "progress 100%"]);
	assert.deepEqual(tailLines(Array.from({ length: 30 }, (_, i) => `l${i}`).join("\n")).length, 20);
	assert.equal(duration(4_400), "4s");
	assert.equal(duration(125_000), "2m 5s");
	assert.equal(duration(3_725_000), "1h 2m");
	assert.equal(stateDir({}, "/h"), "/h/.local/state/pi-bg");

	// ---- the override is Pi's bash: same name, prompt metadata and schema; one command; no shortcut -------------
	{
		const t = setup();
		assert.deepEqual([...t.tools.keys()], ["bash"]);
		assert.deepEqual([...t.commands.keys()], ["jobs"]);
		const builtin = createBashToolDefinition(cwd);
		const bash = t.tools.get("bash");
		for (const key of ["name", "label", "description", "promptSnippet", "promptGuidelines", "parameters", "outputSchema"]) {
			assert.deepEqual(bash[key], builtin[key], key);
		}
		assert.equal(typeof bash.renderCall, "function");
		// Foreground calls behave like Pi's bash.
		await t.fire("session_start");
		assert.ok(t.hasInput());
		let result = await t.run("echo hi");
		assert.equal(result.content[0].text, "hi\n");
		assert.equal(result.structuredContent.exit_code, 0);
		result = await t.run("echo out; exit 3");
		assert.equal(result.isError, true);
		assert.match(result.content[0].text, /out\n+Command exited with code 3/);
		await assert.rejects(t.run("echo slow; sleep 5", 0.3), /slow\n+Command timed out after 0.3 seconds/);
		await assert.rejects(t.run("echo x", -1), /Invalid timeout/);
		const controller = new AbortController();
		const aborted = t.run("sleep 5", undefined, controller.signal);
		await sleep(100);
		controller.abort();
		await assert.rejects(aborted, /Command aborted/);
		// Ctrl+B with no bash call running reaches the editor (cursor left).
		assert.equal(t.key("\x02"), undefined);
		assert.deepEqual(t.sent, []);
		assert.ok(t.widgets.every((content) => content === undefined));
		await t.fire("session_shutdown");
		assert.equal(t.hasInput(), false);
	}

	// ---- Ctrl+B: detach, keep running past timeout and abort, deliver the outcome ------------------------------
	{
		const t = setup();
		await t.fire("session_start");
		const controller = new AbortController();
		let updates = 0;
		let afterDetach = 0;
		let detached = false;
		const call = t.run("echo start; sleep 0.8; echo end; exit 4", 0.4, controller.signal, () => { updates++; if (detached) afterDetach++; });
		await until(() => updates > 1, "first output");
		assert.equal(t.key("x"), undefined, "other keys pass through");
		assert.deepEqual(t.key("\x02"), { consume: true });
		detached = true;
		const result = await call;
		assert.equal(result.isError, undefined);
		const text = result.content[0].text;
		assert.match(text, /moved this command to the background \(Ctrl\+B\) as job bg-1/);
		assert.match(text, /Output so far:\nstart/);
		const log = text.match(/Log: (\S+)/)[1];
		assert.deepEqual({ ...result.structuredContent, wall_time_seconds: 0 },
			{ output: "start", truncated: false, exit_code: -1, wall_time_seconds: 0, background_job: "bg-1", log_path: log });
		assert.ok(log.startsWith(path.join(state, "pi-bg") + path.sep));
		assert.equal(statSync(log).mode & 0o777, 0o600);
		assert.equal(statSync(path.dirname(log)).mode & 0o777, 0o700);
		assert.match(t.widgets.at(-1)[0], /bg-1 echo/);
		assert.match(t.widgets.at(-1)[0], /\/jobs$/);
		// Ctrl+B again with nothing in the foreground passes through.
		assert.equal(t.key("\x02"), undefined);
		// The turn's abort (Esc) and the model's 0.4 s timeout no longer reach it.
		controller.abort();
		await until(() => t.sent.length === 1, "the outcome", 5000);
		const { message, options } = t.sent[0];
		assert.equal(message.customType, MESSAGE_TYPE);
		assert.deepEqual(options, { triggerTurn: true, deliverAs: "steer" });
		assert.equal(typeof message.details.wake, "string");
		assert.match(message.content, /^Background job bg-1 \(echo\) ended: exit 4 after \ds\./);
		assert.match(message.content, /\nLast lines:\nstart\nend\nRESULT: BLOCKED exit 4$/);
		assert.match(message.content, new RegExp(`Log: ${log.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}`));
		assert.equal(afterDetach, 0, "no tool updates after the call returned");
		assert.equal(t.widgets.at(-1), undefined, "the widget goes away with the last job");
		await until(() => existsSync(log.replace(/\.log$/, ".result")), "the result file");
		assert.equal(readFileSync(log, "utf8"), "start\nend\n");
		assert.equal(readFileSync(log.replace(/\.log$/, ".result"), "utf8"), `${message.content}\n`);
		// /jobs tail shows the finished job's last lines.
		await t.commands.get("jobs").handler("tail bg-1", t.ctx);
		assert.match(t.notes.at(-1).message, /^bg-1 · failed \(exit 4\) · \ds · echo\nstart\nend$/);

		// A successful job, through the Kitty-protocol form of Ctrl+B.
		const ok = t.run("echo one; sleep 0.3; echo two");
		await sleep(150);
		assert.deepEqual(t.key("\x1b[98;5u"), { consume: true });
		assert.match((await ok).content[0].text, /job bg-2/);
		await until(() => t.sent.length === 2, "the second outcome");
		assert.match(t.sent[1].message.content, /ended: exit 0 after/);
		assert.match(t.sent[1].message.content, /RESULT: done$/);

		// /jobs stop: the user's stop reaches the model with the next prompt and wakes nobody.
		const long = t.run("sleep 30");
		await sleep(150);
		t.key("\x02");
		await long;
		// Pick the job, then the action; Esc at the action menu does nothing.
		t.selects.answer = ["bg-3 · running · 0s · sleep"];
		await t.commands.get("jobs").handler("", t.ctx);
		const [pick, menu] = t.selects.slice(-2);
		assert.equal(pick.title, "Background jobs");
		assert.equal(pick.options[0], "bg-3 · running · 0s · sleep");
		assert.match(pick.options[1], /^bg-2 · done \(exit 0\) · \ds · echo$/);
		assert.match(pick.options[2], /^bg-1 · failed \(exit 4\) · \ds · echo$/);
		assert.deepEqual(menu.options, ["Show output", "Stop"]);
		assert.equal(t.sent.length, 2);
		t.selects.answer = ["Stop"];
		await t.commands.get("jobs").handler("bg-3", t.ctx);
		assert.deepEqual(t.selects.at(-1).options, ["Show output", "Stop"]);
		await until(() => t.sent.length === 3, "the stop notice");
		assert.deepEqual(t.sent[2].options, { deliverAs: "nextTurn" });
		assert.match(t.sent[2].message.content, /^Background job bg-3 \(sleep\) was stopped by the user after/);
		assert.match(t.sent[2].message.content, /RESULT: BLOCKED stopped$/);
		await t.commands.get("jobs").handler("focus bg-1", t.ctx);
		assert.match(t.notes.at(-1).message, /bg-1 has no pane of its own: it runs inside Pi/);

		// The end of the session stops its jobs silently.
		const orphan = t.run("sleep 30");
		await sleep(100);
		t.key("\x02");
		await orphan;
		await t.fire("session_shutdown");
		await sleep(300);
		assert.equal(t.sent.length, 3);
		assert.equal(t.widgets.at(-1), undefined);
	}

	// ---- loomux-job jobs: the widget and /jobs (focus, stop, tail) --------------------------------------------
	{
		// loomux-job's records; the former mux-job's (#310, read until v0.2.0) are not read
		const jobsDir = path.join(state, "loomux-job", "rex");
		const formerDir = path.join(state, "mux-job", "rex");
		mkdirSync(jobsDir, { recursive: true });
		mkdirSync(formerDir, { recursive: true });
		const record = (name, fields, dir = jobsDir) => writeFileSync(path.join(dir, `${name}.json`), JSON.stringify({ name, summary: "pnpm test", created_at: Date.now() / 1000, ...fields }));
		const mine = { owner_lane: null, owner_pane: "block:me", runner_pid: process.pid, state: "running" };
		writeFileSync(path.join(jobsDir, "tests.log"), "compiling\n\x1b[32mok\x1b[0m 12 tests\n");
		record("tests", { ...mine, block_id: "block:job-tests", log: path.join(jobsDir, "tests.log") });
		record("other-pane", { ...mine, owner_pane: "block:other" });
		record("lane-job", { ...mine, owner_lane: "some-lane" });
		record("finished", { ...mine, state: "done" });
		record("dead", { ...mine, runner_pid: 999_999_999 });
		record("stale-start", { owner_lane: null, owner_pane: "block:me", state: "starting", created_at: Date.now() / 1000 - 600 });
		record("plain", { ...mine, owner_pane: null });
		record("tests", { ...mine, block_id: "block:former-tests", summary: "a former record of the name" }, formerDir);
		record("former-only", { ...mine }, formerDir);
		// Another multiplexer's root job: never in a Rex pane's list (it has no Herdr pane ID to compare).
		mkdirSync(path.join(state, "loomux-job", "herdr"), { recursive: true });
		writeFileSync(path.join(state, "loomux-job", "herdr", "herdr-root.json"), JSON.stringify({ ...mine, name: "herdr-root", summary: "make", owner_pane: "w1:p2", tab_id: "w1:t4", created_at: Date.now() / 1000 }));
		const env = { XDG_STATE_HOME: state, REX_BLOCK: "block:me" };
		assert.deepEqual(muxJobs(env, home).map((job) => job.name), ["tests"]);
		assert.deepEqual(muxJobs({ XDG_STATE_HOME: state }, home).map((job) => job.name), ["plain"]);
		assert.deepEqual(muxJobs({ XDG_STATE_HOME: state, HERDR_PANE_ID: "w1:p2" }, home).map((job) => job.name), ["herdr-root", "plain"]);
		assert.deepEqual(muxJobs({ ...env, LOOMATIC_LANE: "some-lane" }, home).map((job) => job.name), ["lane-job"]);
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
		await t.commands.get("jobs").handler("stop nope", t.ctx);
		assert.match(t.notes.at(-1).message, /no job nope/);
		await t.fire("session_shutdown");
		// In a Herdr pane: its own root job, focused on its tab and stopped on Herdr.
		const h = setup({ HERDR_PANE_ID: "w1:p2" });
		await h.fire("session_start");
		h.selects.answer = ["Focus Herdr tab"];
		await h.commands.get("jobs").handler("herdr-root", h.ctx);
		assert.deepEqual(h.selects.at(-1).options, ["Show output", "Focus Herdr tab", "Stop"]);
		assert.deepEqual(h.execs.at(-1), ["herdr", "tab", "focus", "w1:t4"]);
		await h.commands.get("jobs").handler("stop herdr-root", h.ctx);
		assert.deepEqual(h.execs.at(-1), ["env", "LOOMUX_BACKEND=herdr", "loomux-job", "stop", "herdr-root"]);
		await h.fire("session_shutdown");
	}

	// ---- Ctrl+Enter, Kitty key release, user_bash, mux:lane-wait, message renderers, real editor composition ----
	{
		const t = setup();
		let idle = false;
		t.ctx.isIdle = () => idle;
		assert.ok(t.messageRenderers.has(MESSAGE_TYPE));
		assert.ok(t.messageRenderers.has("loomux-job"));
		await t.fire("session_start");
		// Real composition of loomatic-core's BackgroundEditor wrapped by pi-render's wrapEditorWithPrompt (managed order).
		const wrappedFactory = wrapEditorWithPrompt(t.ctx.ui.getEditorComponent(), () => (g) => g);
		const editor = wrappedFactory(
			{ terminal: { rows: 20, columns: 80 }, requestRender() {} },
			{ borderColor: (s) => s, selectList: { selectedPrefix: (s) => s, selectedText: (s) => s, description: (s) => s, scrollInfo: (s) => s, noMatch: (s) => s } },
			{ matches: () => false, getKeys: () => [] },
		);
		assert.ok(editor);
		assert.equal(editor.embedWorkingStatus, true);
		assert.equal(editor.getPaddingX(), 2);
		assert.ok(editor.render(40)[1].startsWith("❯ "));
		const submitted = [];
		// Mirrors Pi's real onSubmit: streaming branch clears the editor, idle branch does NOT clear it.
		editor.onSubmit = async (text) => {
			if (!idle && !text.startsWith("!")) {
				editor.setText("");
				await sleep(20);
			}
			submitted.push(text);
		};
		// B1 on real CustomEditor: idle Ctrl+Enter submits AND clears editor text.
		idle = true;
		editor.setText("hello idle");
		editor.handleInput("\x1b[13;5u");
		assert.deepEqual(submitted, ["hello idle"]);
		assert.equal(editor.getText(), "", "real CustomEditor cleared on idle Ctrl+Enter");
		idle = false;
		submitted.length = 0;

		const call = t.run("echo start; sleep 0.6; echo done");
		await sleep(120);
		// Real pi-tui key parser: Kitty release events must not detach.
		assert.equal(t.key("\x1b[98;5:3u"), undefined);
		editor.handleInput("\x1b[13;5:3u");
		await sleep(20);
		assert.equal(t.events.length, 0);
		// Real Kitty Ctrl+Enter with typed text submits first, then detaches.
		editor.setText("steer now");
		editor.handleInput("\x1b[13;5u");
		const res = await call;
		assert.deepEqual(submitted, ["steer now"]);
		assert.equal(editor.getText(), "");
		assert.equal(res.details.backgroundJob, "bg-1");
		assert.equal(t.events.at(-1).payload.active, true);
		assert.equal(t.events.at(-1).payload.lane, "bg-1");
		await until(() => t.sent.length === 1, "Ctrl+Enter job finished");
		assert.equal(t.events.at(-1).payload.active, false);

		// B2 + N3 on real CustomEditor: `!cmd` started via Ctrl+Enter clears editor, detaches on second Ctrl+Enter,
		// and finishes with nextTurn + notify (no unrequested wake).
		idle = true;
		const chunks = [];
		let bangDone = false;
		editor.onSubmit = async (text) => {
			if (text.startsWith("!")) {
				const ub = await t.fire("user_bash", { type: "user_bash", command: text.slice(1).trim(), excludeFromContext: false, cwd });
				const ubRes = await ub.operations.exec(text.slice(1).trim(), cwd, { onData: (d) => chunks.push(String(d)) });
				assert.equal(ubRes.exitCode, null);
				bangDone = true;
			}
		};
		editor.setText("!echo hi; sleep 0.5; echo bye");
		editor.handleInput("\x1b[13;5u");
		assert.equal(editor.getText(), "");
		await sleep(120);
		editor.handleInput("\x1b[13;5u");
		await until(() => bangDone, "second Ctrl+Enter detaches real !cmd");
		assert.match(chunks.join(""), /\[Moved to background as bg-2 — \/jobs\]/);
		await until(() => t.sent.length === 2, "user_bash finished");
		assert.deepEqual(t.sent[1].options, { deliverAs: "nextTurn" });
		assert.match(t.sent[1].message.content, /RESULT: done$/);
		await t.fire("session_shutdown");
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

console.log("pi background runtime check passed");
