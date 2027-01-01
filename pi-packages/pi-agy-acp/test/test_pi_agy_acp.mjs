#!/usr/bin/env node
// Hermetic tests of pi-agy-acp (#648): the private --gemini-dir and its guards (run with sh against a fake loomux), and
// the agy-acp provider driving a fake `agy acp --stdio` (test/fake-agy.mjs) through whole turns: a new session with
// the prompt sections agy can use appended (never Pi's own), the model set, text, thinking and step lines streamed; the session kept in responseId
// and resumed by a new process; a failed resume, a quota error, cancellation (answered and ignored), a stall,
// permission answers in and out of a lane, the set_config_option fallback, a missing login; and the extension's
// registration and compaction gate. Never the real agy, never a login.
import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, statSync, writeFileSync } from "node:fs";
import { registerHooks } from "node:module";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import test from "node:test";

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../..");
const pkg = path.join(root, "pi-packages/pi-agy-acp");

// Pi supplies these at runtime; a standalone Node test gets a small stand-in of each.
const piAi = `
export function createAssistantMessageEventStream() {
	const events = []; let resolve; const done = new Promise((r) => { resolve = r; });
	return { events, done, push(event) { events.push(event); }, end() { resolve(events); } };
}
// As Pi 1.12.0's utils/transcript.js: later content is added, sections are patched by name (null removes one).
export function getCurrentSystemMessage(messages) {
	const system = messages.filter((m) => m.role === "system");
	if (!system.length) return undefined;
	const sections = new Map();
	for (const m of system) for (const [name, text] of Object.entries(m.sections ?? {})) {
		if (text === null) sections.delete(name); else sections.set(name, text);
	}
	return { role: "system", content: system.map((m) => m.content).filter(Boolean).join("\\n\\n"),
		...(sections.size ? { sections: Object.fromEntries(sections) } : {}), timestamp: 0 };
}
export function getCurrentSystemPrompt(messages) {
	const m = getCurrentSystemMessage(messages);
	return m ? [m.content, ...Object.values(m.sections ?? {})].filter(Boolean).join("\\n\\n") : "";
}`;
// Pi's own diff, by its display form alone: every old line removed, every new one added.
const piAgent = `export function generateDiffString(before, after) {
	const lines = (text, sign) => text.split("\\n").slice(0, -1).map((line, i) => sign + (i + 1) + " " + line);
	return { diff: [...lines(before, "-"), ...lines(after, "+")].join("\\n") };
}`;
registerHooks({
	resolve(specifier, context, next) {
		if (specifier === "@earendil-works/pi-ai") {
			return { url: `data:text/javascript,${encodeURIComponent(piAi)}`, shortCircuit: true };
		}
		if (specifier === "@earendil-works/pi-coding-agent") {
			return { url: `data:text/javascript,${encodeURIComponent(piAgent)}`, shortCircuit: true };
		}
		return next(specifier, context);
	},
});

const gemini = await import(`${pkg}/gemini-dir.ts`);
const provider = await import(`${pkg}/provider.ts`);
const steps = await import(`${pkg}/steps.ts`);
const extension = await import(`${pkg}/index.ts`);
const { generateDiffString } = await import("@earendil-works/pi-coding-agent");
const { getCurrentSystemMessage } = await import("@earendil-works/pi-ai");

const base = mkdtempSync(path.join(tmpdir(), "pi-agy-acp-"));
process.on("exit", () => rmSync(base, { recursive: true, force: true }));
let counter = 0;
const fresh = (name) => {
	const dir = path.join(base, `${name}-${++counter}`);
	mkdirSync(dir, { recursive: true });
	return dir;
};

const fakeAgy = path.join(pkg, "test/fake-agy.mjs");
/** Each test's bound: a turn or agy that never ends fails its test instead of stalling the run. */
const TEST_TIMEOUT_MS = 30_000;
/** Every sandbox and provider the tests made: after the last test, every provider is closed and any fake agy left
 * (with its process group) killed, so a test that failed or timed out never keeps the run alive. */
const boxes = [];
const providers = [];
test.after(async () => {
	await Promise.all(providers.map((p) => p.close()));
	for (const box of boxes) {
		for (const entry of box.entries()) {
			for (const pid of [entry.pid, entry.descendant].filter(Boolean)) {
				try {
					process.kill(-pid, "SIGKILL");
				} catch {
					try {
						process.kill(pid, "SIGKILL");
					} catch {
						// gone
					}
				}
			}
		}
	}
});

/** A sandbox: a home, a fake agy wrapper, its log and plan. */
function sandbox(plan = {}, extraEnv = {}) {
	const dir = fresh("sandbox");
	const home = path.join(dir, "home");
	mkdirSync(home, { recursive: true });
	const agy = path.join(dir, "agy");
	writeFileSync(agy, `#!/bin/sh\nexec ${JSON.stringify(process.execPath)} ${JSON.stringify(fakeAgy)} "$@"\n`);
	chmodSync(agy, 0o755);
	const log = path.join(dir, "agy.log");
	const planPath = path.join(dir, "plan.json");
	writeFileSync(planPath, JSON.stringify(plan));
	const env = {
		PATH: process.env.PATH, HOME: home, XDG_STATE_HOME: path.join(home, ".local/state"), PI_AGY_ACP_AGY: agy,
		FAKE_AGY_LOG: log, FAKE_AGY_PLAN: planPath, ...extraEnv,
	};
	const entries = () => (existsSync(log) ? readFileSync(log, "utf8").trim().split("\n").filter(Boolean).map((l) => JSON.parse(l)) : []);
	const received = (method) => entries().filter((e) => e.received?.method === method).map((e) => e.received);
	const setPlan = (next) => writeFileSync(planPath, JSON.stringify(next));
	const box = { dir, home, env, entries, received, setPlan };
	boxes.push(box);
	return box;
}

function providerOf(box, overrides = {}) {
	const made = new provider.AgyAcpProvider({
		createStream: () => {
			const events = [];
			let resolve;
			const done = new Promise((r) => { resolve = r; });
			return { events, done, push: (e) => events.push(e), end: () => resolve(events) };
		},
		promptSections: (messages) => getCurrentSystemMessage(messages)?.sections,
		env: box.env,
		cwd: () => box.dir,
		permission: async (request) => provider.reject(request.options),
		prepare: () => gemini.prepareGeminiDir(box.env),
		diff: (before, after) => generateDiffString(before, after).diff,
		...overrides,
	});
	providers.push(made);
	return made;
}

const model = { id: "gemini-test-medium", api: "agy-acp", provider: "agy-acp" };
const user = (text) => ({ role: "user", content: text, timestamp: 1 });
const section = (name, text) => `<${name}>\n${text}\n</${name}>`;
/** Pi's leading system message: its own preamble, and text as the context files. */
const system = (text) => ({ role: "system", content: "", timestamp: 0,
	sections: { preamble: "PI PREAMBLE", project_context: section("project_context", text) } });
const appendOf = (request) => request.params._meta?.antigravity.systemPrompt.append;
async function turn(p, messages, options = {}) {
	const stream = p.streamSimple(model, { messages }, options);
	const events = await stream.done;
	const last = events.at(-1);
	return { events, message: last.type === "done" ? last.message : last.error, last };
}
/** Whether a process is still there. */
function alive(pid) {
	try {
		process.kill(pid, 0);
		return true;
	} catch (error) {
		return error.code === "EPERM";
	}
}
/** Waits until predicate holds (bounded): whether it did. */
async function until(predicate, ms = 10_000) {
	for (const deadline = Date.now() + ms; Date.now() < deadline;) {
		if (predicate()) return true;
		await new Promise((resolve) => setTimeout(resolve, 20));
	}
	return predicate();
}
/** The pids of the fake agy processes started, in order. */
const pids = (box) => box.entries().filter((e) => e.pid).map((e) => e.pid);
/** Aborts controller once the fake agy has received its count-th session/prompt (the turn is then running). */
async function abortWhenPrompted(box, controller, count) {
	const deadline = Date.now() + 10_000;
	while (box.received("session/prompt").length < count && Date.now() < deadline) {
		await new Promise((resolve) => setTimeout(resolve, 20));
	}
	controller.abort();
}
const textOf = (message) => message.content.filter((b) => b.type === "text").map((b) => b.text).join("");

test("the private dir: settings and guards merged, 0700, an unreadable file stops the start", { timeout: TEST_TIMEOUT_MS }, () => {
	const box = sandbox();
	const dir = gemini.geminiDir(box.env);
	assert.equal(dir, path.join(box.home, ".local/state/pi-agy-acp/gemini"));
	mkdirSync(path.join(dir, "antigravity-cli"), { recursive: true });
	mkdirSync(path.join(dir, "config"), { recursive: true });
	writeFileSync(path.join(dir, "antigravity-cli/settings.json"), JSON.stringify({ useG1Credits: true, model: "kept" }));
	writeFileSync(path.join(dir, "config/hooks.json"), JSON.stringify({ other: { Stop: [] } }));
	assert.equal(gemini.prepareGeminiDir(box.env), dir);
	assert.equal(statSync(dir).mode & 0o777, 0o700);
	assert.deepEqual(JSON.parse(readFileSync(path.join(dir, "antigravity-cli/settings.json"), "utf8")), { useG1Credits: false, model: "kept" });
	const hooks = JSON.parse(readFileSync(path.join(dir, "config/hooks.json"), "utf8"));
	assert.deepEqual(Object.keys(hooks).sort(), ["loomatic-lane-guard", "loomatic-root-only", "other"]);
	assert.equal(hooks["loomatic-root-only"].PreToolUse[0].matcher, gemini.SUBAGENT_TOOLS);
	assert.equal(hooks["loomatic-lane-guard"].PreToolUse[0].matcher, "^run_command$");
	writeFileSync(path.join(dir, "config/hooks.json"), "[1]");
	assert.throws(() => gemini.prepareGeminiDir(box.env), /hooks\.json is not a JSON object/);
	assert.equal(readFileSync(path.join(dir, "config/hooks.json"), "utf8"), "[1]");
	assert.equal(gemini.geminiDir({ ...box.env, PI_AGY_ACP_GEMINI_DIR: "/x/y" }), "/x/y");
});

test("the guards' matchers and root-only answer are the antigravity component's", { timeout: TEST_TIMEOUT_MS }, () => {
	const source = readFileSync(path.join(root, "tools/installer/internal/antigravitycfg/antigravitycfg.go"), "utf8");
	const goString = (name) => {
		const found = source.match(new RegExp(`\\b${name}\\s*=\\s*((?:\`[^\`]*\`|"[^"]*")(?:\\s*\\+\\s*(?:\`[^\`]*\`|"[^"]*"))*)`));
		assert.ok(found, name);
		return [...found[1].matchAll(/`([^`]*)`|"([^"]*)"/g)].map((m) => m[1] ?? m[2]).join("");
	};
	assert.equal(gemini.SUBAGENT_TOOLS, goString("SubagentTools"));
	assert.equal(gemini.COMMAND_TOOLS, goString("CommandTools"));
	assert.equal(gemini.DENY, goString("Deny"));
	const hooks = gemini.managedHooks({ HOME: "/h" });
	const rootOnly = hooks["loomatic-root-only"].PreToolUse[0].hooks[0];
	assert.equal(execFileSync("sh", ["-c", rootOnly.command], { encoding: "utf8" }).trim(), gemini.DENY);
});

test("the lane guard hook: ask outside a lane, loomux's answer in one, fail closed without it", { timeout: TEST_TIMEOUT_MS }, () => {
	const box = sandbox();
	const loomux = path.join(box.home, ".local/bin/loomux");
	const command = gemini.managedHooks(box.env)["loomatic-lane-guard"].PreToolUse[0].hooks[0].command;
	// The hook may answer and exit before it reads its input (outside a lane, or a command it lets through): a write to
	// its closed stdin is then EPIPE, which is no failure of the hook; its exit status and answer are what count.
	const run = (payload, env) => {
		const done = spawnSync("sh", ["-c", command], { input: JSON.stringify(payload), encoding: "utf8", env: { PATH: process.env.PATH, ...env } });
		if (done.error && done.error.code !== "EPIPE") throw done.error;
		assert.equal(done.status, 0, done.stderr);
		return JSON.parse(done.stdout.trim());
	};
	const git = { toolName: "run_command", toolInput: { CommandLine: "git reset --hard" } };
	assert.deepEqual(run(git, {}), { decision: "ask" });
	assert.deepEqual(run(git, { LOOMATIC_LANE: "l", LOOMUX_BG_GUARD: "0" }), { decision: "ask" });
	assert.deepEqual(run({ toolName: "run_command", toolInput: { CommandLine: "ls" } }, { LOOMATIC_LANE: "l" }), { decision: "ask" });
	const missing = run(git, { LOOMATIC_LANE: "l" });
	assert.equal(missing.decision, "deny");
	assert.match(missing.reason, /is not installed/);
	mkdirSync(path.dirname(loomux), { recursive: true });
	const calls = path.join(box.dir, "loomux.args");
	writeFileSync(loomux, `#!/bin/sh\nprintf '%s\\n' "$@" > '${calls}'\ncat >/dev/null\nprintf '%s\\n' '{"decision":"deny","reason":"granted no reset"}'\n`);
	chmodSync(loomux, 0o755);
	assert.deepEqual(run(git, { LOOMATIC_LANE_GENERATION: "3" }), { decision: "deny", reason: "granted no reset" });
	assert.deepEqual(readFileSync(calls, "utf8").trim().split("\n"), ["--as=bg-guard", "agy"]);
	writeFileSync(loomux, "#!/bin/sh\ncat >/dev/null\n");
	const silent = run({ toolName: "run_command", toolInput: { CommandLine: "make &" } }, { LOOMATIC_LANE: "l" });
	assert.equal(silent.decision, "deny");
	assert.match(silent.reason, /gave no answer/);
});

test("a first turn: a new session with the context files appended, the model set, text, thinking and steps streamed", { timeout: TEST_TIMEOUT_MS }, async () => {
	const box = sandbox({
		turns: [[
			{ update: { sessionUpdate: "agent_thought_chunk", content: { type: "text", text: "plan" } } },
			{ update: { sessionUpdate: "tool_call", toolCallId: "t1", title: "ls -la", kind: "execute", status: "pending" } },
			{ update: { sessionUpdate: "agent_message_chunk", content: { type: "text", text: "Done." } } },
			{ update: { sessionUpdate: "tool_call", toolCallId: "t2", title: "rm x", kind: "execute" } },
			{ update: { sessionUpdate: "tool_call_update", toolCallId: "t2", status: "failed" } },
			{ stopReason: "end_turn", usage: { inputTokens: 10, outputTokens: 5, totalTokens: 15 } },
		]],
	});
	const p = providerOf(box);
	try {
		const { events, message } = await turn(p, [system("LOOMATIC CONTRACT"), user("hello")]);
		assert.equal(events[0].type, "start");
		assert.equal(events.at(-1).type, "done");
		assert.equal(message.stopReason, "stop");
		assert.equal(message.responseId, "agy-acp:s-1");
		// Each step is a block of its own, and no block or event is a tool call.
		assert.deepEqual(message.content.map((b) => b.type), ["thinking", "text", "text", "text"]);
		assert.equal(message.content[0].thinking, "plan");
		assert.equal(textOf(message), "› execute: ls -la\nDone.\n› execute: rm x\n› failed: execute: rm x\n");
		assert.equal(message.usage.input, 10);
		assert.equal(message.usage.totalTokens, 15);
		const [start] = box.entries();
		assert.deepEqual(start.argv, ["acp", "--stdio", "--gemini-dir", path.join(box.home, ".local/state/pi-agy-acp/gemini"),
			"--include-default-customizations=false"]);
		const [created] = box.received("session/new");
		assert.equal(created.params.cwd, box.dir);
		assert.deepEqual(created.params.mcpServers, []);
		assert.equal(appendOf(created), section("project_context", "LOOMATIC CONTRACT"));
		const [init] = box.received("initialize");
		assert.equal(init.params.clientCapabilities.terminal, false);
		assert.deepEqual(box.received("session/set_model").map((m) => m.params), [{ sessionId: "s-1", modelId: model.id }]);
		assert.deepEqual(box.received("session/prompt")[0].params.prompt, [{ type: "text", text: "hello" }]);

		// The next turn in this process: the same session, only the new user message, no model change.
		const second = await turn(p, [system("LOOMATIC CONTRACT"), user("hello"), message, user("and now?")]);
		assert.equal(second.message.responseId, "agy-acp:s-1");
		assert.equal(box.received("session/new").length, 1);
		assert.equal(box.received("session/resume").length, 0);
		assert.equal(box.received("session/set_model").length, 1);
		assert.deepEqual(box.received("session/prompt")[1].params.prompt, [{ type: "text", text: "and now?" }]);
	} finally {
		p.close();
	}
});

// agy 1.6.1's own notifications (recorded 2027-01-01), shortened to the fields the package reads.
const stepUpdate = (id, kind, title, rest) => ({ update: { sessionUpdate: "tool_call_update", toolCallId: id, kind, title, status: "completed", ...rest } });
const stepStart = (id, kind, title, rest) => ({ update: { sessionUpdate: "tool_call", toolCallId: id, kind, title, status: "in_progress", ...rest } });
const textContent = (text) => [{ type: "content", content: { type: "text", text } }];
const commandEnd = (code, output) => ({ rawOutput: { output: `Command exited with code ${code}.\n\nCommand output:\n${output}`, exit_code: code },
	content: textContent(`Command exited with code ${code}.\n\nCommand output:\n${output}`) });

test("agy's steps: one text block each, in turn order, with output, diff and failure; never a tool call", { timeout: TEST_TIMEOUT_MS }, async () => {
	const box = sandbox();
	const file = path.join(box.dir, "a.txt");
	box.setPlan({ turns: [[
		stepStart("r", "read", "File ../../a.txt", { rawInput: { Path: file } }),
		stepUpdate("r", "read", "File ../../a.txt", { rawOutput: "Showing lines 1-3 of 3\nalpha\nbeta\ngamma", content: textContent("Showing lines 1-3 of 3\nalpha\nbeta\ngamma") }),
		{ update: { sessionUpdate: "agent_message_chunk", content: { type: "text", text: "Editing." } } },
		stepStart("e", "edit", "File ../../a.txt", { rawInput: { Path: file, Target: "beta", Replacement: "delta" } }),
		stepStart("x", "execute", "ls /nonexistent-x"),
		{ update: { sessionUpdate: "tool_call_update", toolCallId: "x", kind: "execute", title: "ls /nonexistent-x", status: "pending" } },
		// The later step ends first, and agy talks before the edit ends: each result still goes to its own step.
		stepUpdate("x", "execute", "ls /nonexistent-x", commandEnd(1, "ls: /nonexistent-x: No such file or directory\r\n")),
		{ update: { sessionUpdate: "agent_message_chunk", content: { type: "text", text: "Done." } } },
		stepUpdate("e", "edit", "File ../../a.txt", { rawOutput: {}, content: [{ type: "diff", path: file, oldText: "beta\n", newText: "delta\n" }] }),
		stepStart("o", "execute", "cat \u001b[31mx"),
		stepUpdate("o", "execute", "cat x", commandEnd(0, "\u001b[31m```\u001b[0m\r\n")),
		stepStart("q", "other", "never ends"),
		{ stopReason: "end_turn" },
	]] });
	const p = providerOf(box);
	const { events, message } = await turn(p, [user("go")]);
	assert.equal(message.stopReason, "stop");
	assert.deepEqual(message.content.map((block) => block.text), [
		"› read: a.txt\n```text\nRead 3 lines\n```\n",
		"Editing.\n",
		"› edit: a.txt\n```diff\n-1 beta\n+1 delta\n```\n",
		"› execute: ls /nonexistent-x\n```text\nls: /nonexistent-x: No such file or directory\n```\n› failed (exit code 1): execute: ls /nonexistent-x\n",
		"Done.\n",
		"› execute: cat x\n````text\n```\n````\n",
		"› other: never ends\n",
	]);
	assert.ok(message.content.every((block) => block.type === "text"));
	assert.deepEqual(events.filter((event) => /^tool/i.test(event.type)), []);
	// The stream is well formed: each block starts once, its deltas add up to its text, and it ends once with it.
	message.content.forEach((block, index) => {
		const own = events.filter((event) => event.contentIndex === index);
		assert.equal(own[0].type, "text_start");
		assert.equal(own.filter((event) => event.type === "text_delta").map((event) => event.delta).join(""), block.text);
		assert.deepEqual(own.filter((event) => event.type === "text_end").map((event) => event.content), [block.text]);
		assert.equal(own.at(-1).type, "text_end");
	});
});

test("a step's output and diff are bounded: the start kept, a failed step's end", { timeout: TEST_TIMEOUT_MS }, () => {
	const diff = (before, after) => generateDiffString(before, after).diff;
	const many = Array.from({ length: 50 }, (_, index) => `line ${index + 1}`).join("\n");
	const ended = (rest) => steps.stepResult("execute: x", { status: "completed", ...rest }, diff).split("\n");
	const ok = ended(commandEnd(0, many));
	assert.deepEqual([ok[1], ok[20], ok[21], ok.length], ["line 1", "line 20", "… +30 lines", 24]);
	const bad = ended(commandEnd(2, many));
	assert.deepEqual([bad[1], bad[2], bad[21]], ["… +30 lines", "line 31", "line 50"]);
	assert.equal(ended(commandEnd(0, "y".repeat(5_000)))[1].length, 301);
	const big = ended({ content: [{ type: "diff", path: "b", newText: `${many}\n${many}\n` }] });
	assert.deepEqual([big[1], big[61]], ["+1 line 1", "… +40 lines"]);
	const huge = ended({ content: [{ type: "diff", path: "b", newText: "z\n".repeat(400_000) }] });
	assert.equal(huge[1], "(too large to compare)");
	assert.equal(steps.stepResult("execute: x", { status: "in_progress" }, diff), undefined);
	assert.equal(steps.stepLabel({ kind: "read", title: "File x", rawInput: { Path: "/etc/hosts" } }, "/tmp/w"), "read: /etc/hosts");
	assert.equal(steps.stepLabel({ title: "odd\nname" }, "/tmp/w"), "other: odd name");
});

test("a new process resumes the session its transcript names; a failed resume starts over with the transcript", { timeout: TEST_TIMEOUT_MS }, async () => {
	const box = sandbox();
	const earlier = { role: "assistant", provider: "agy-acp", api: "agy-acp", model: model.id, responseId: "agy-acp:s-old",
		content: [{ type: "text", text: "first answer" }], usage: {}, stopReason: "stop", timestamp: 2 };
	const p = providerOf(box);
	try {
		const { message } = await turn(p, [system("C"), user("one"), earlier, user("two")]);
		assert.equal(message.stopReason, "stop");
		assert.equal(message.responseId, "agy-acp:s-old");
		const [resumed] = box.received("session/resume");
		assert.equal(resumed.params.sessionId, "s-old");
		assert.equal(appendOf(resumed), section("project_context", "C"));
		assert.equal(box.received("session/new").length, 0);
		assert.deepEqual(box.received("session/prompt")[0].params.prompt, [{ type: "text", text: "two" }]);
	} finally {
		p.close();
	}

	const again = sandbox({ resumeFail: true });
	const q = providerOf(again);
	try {
		const { message } = await turn(q, [system("C"), user("one"), earlier, user("two")]);
		assert.equal(message.responseId, "agy-acp:s-1");
		assert.match(textOf(message), /^› agy could not resume session s-old \(trajectory not found\)/);
		const prompt = again.received("session/prompt")[0].params.prompt;
		assert.equal(prompt.length, 2);
		assert.equal(appendOf(again.received("session/new")[0]), section("project_context", "C"));
		assert.match(prompt[0].text, /User: one\n\nAssistant: first answer/);
		assert.deepEqual(prompt[1], { type: "text", text: "two" });
	} finally {
		q.close();
	}
});

/** Runs body with the extension's own provider (as Pi would call it) on the sandbox's environment. */
async function withExtension(box, body) {
	const saved = { ...process.env };
	Object.assign(process.env, box.env);
	const handlers = {};
	let streamSimple;
	try {
		extension.default({
			registerProvider: (_name, config) => { streamSimple = config.streamSimple; },
			on: (event, handler) => { handlers[event] = handler; },
		});
		await body({ streamSimple });
	} finally {
		await handlers.session_shutdown?.({}, {});
		for (const name of Object.keys(process.env)) if (!(name in saved)) delete process.env[name];
		Object.assign(process.env, saved);
	}
}

test("only the sections agy can use are appended, in Pi's order, by a new, a resumed and a switched session alike", { timeout: TEST_TIMEOUT_MS }, async () => {
	// Pi 1.12.0's sections in its order (core/system-prompt.js; an extension's own come last), and two it does not have.
	const kept = {
		project_context: section("project_context", "# Pi contract\n<docs>\nquoted by a context file\n</docs>"),
		skills: section("skills", "SKILL LIST"),
		model: section("model", "You are powered by the model M."),
		cwd: section("cwd", "/work"),
		engram_memory: section("engram_memory", "MEMORY"),
	};
	const prompt = {
		role: "system", content: "FORCED OR LATER TEXT", timestamp: 0,
		sections: {
			preamble: "You are a coding assistant running inside pi.",
			tools: section("tools", "- bash: PI TOOL"), rules: section("rules", "- PI RULE"), docs: section("docs", "PI DOCS"),
			addendum: section("addendum", "ADDENDUM"),
			project_context: kept.project_context, skills: kept.skills, model: kept.model, cwd: kept.cwd,
			unknown_section: section("unknown_section", "UNKNOWN"), engram_memory: kept.engram_memory,
		},
	};
	const expected = Object.values(kept).join("\n\n");
	const box = sandbox();
	let answer;
	await withExtension(box, async (p) => {
		answer = (await turn(p, [prompt, user("one")])).message;
		assert.equal(answer.stopReason, "stop", answer.errorMessage);
		assert.equal(appendOf(box.received("session/new")[0]), expected);
	});
	// A new Pi process resumes the session.
	await withExtension(box, async (p) => {
		const { message } = await turn(p, [prompt, user("one"), answer, user("two")]);
		assert.equal(message.stopReason, "stop", message.errorMessage);
		assert.equal(appendOf(box.received("session/resume")[0]), expected);
	});
	// Another model answered in between: Pi patched its sections, then patched them back.
	await withExtension(box, async (p) => {
		const patch = (sections) => ({ role: "system", content: "", sections, timestamp: 3 });
		const other = { role: "assistant", provider: "openai-codex", api: "openai-codex-responses", model: "gpt-x",
			content: [{ type: "text", text: "other" }], usage: {}, stopReason: "stop", timestamp: 4 };
		const { message } = await turn(p, [prompt, user("one"), answer,
			patch({ model: section("model", "OTHER MODEL"), rules: section("rules", "- OTHER RULE") }), user("two"), other,
			patch({ model: kept.model, rules: null }), user("three")]);
		assert.equal(message.stopReason, "stop", message.errorMessage);
		assert.equal(appendOf(box.received("session/resume")[1]), expected);
	});
	// A later patch that leaves a net change (a new engram_memory, model removed) is what agy gets, not the first prompt.
	await withExtension(box, async (p) => {
		const patch = (sections) => ({ role: "system", content: "", sections, timestamp: 5 });
		const { message } = await turn(p, [prompt, user("one"), answer,
			patch({ engram_memory: section("engram_memory", "MEMORY TWO"), model: null }), user("four")]);
		assert.equal(message.stopReason, "stop", message.errorMessage);
		assert.equal(appendOf(box.received("session/resume")[2]),
			[kept.project_context, kept.skills, kept.cwd, section("engram_memory", "MEMORY TWO")].join("\n\n"));
	});
	assert.equal(box.received("session/new").length, 1);
});

test("a prompt without a section agy can use appends nothing", { timeout: TEST_TIMEOUT_MS }, async () => {
	const own = { preamble: "PI PREAMBLE", tools: section("tools", "t"), rules: section("rules", "r"), docs: section("docs", "d") };
	for (const prompt of [
		{ role: "system", content: "", sections: own, timestamp: 0 },
		// An extension's forced prompt: text without sections, whatever tags it holds.
		{ role: "system", content: `PI PREAMBLE\n\n${section("project_context", "c")}`, timestamp: 0 },
	]) {
		const box = sandbox();
		await withExtension(box, async (p) => {
			const { message } = await turn(p, [prompt, user("one")]);
			assert.equal(message.stopReason, "stop", message.errorMessage);
			assert.equal(box.received("session/new")[0].params._meta, undefined);
		});
	}
});

test("a quota error keeps agy's own message (lane's quota detector reads it)", { timeout: TEST_TIMEOUT_MS }, async () => {
	const quota = "Individual quota reached. Please upgrade your plan or wait for the quota to reset.";
	const box = sandbox({ turns: [[{ error: { code: -32603, message: quota } }]] });
	const p = providerOf(box);
	try {
		const { last, message } = await turn(p, [user("hi")]);
		assert.equal(last.type, "error");
		assert.equal(message.stopReason, "error");
		assert.equal(message.errorMessage, quota);
		assert.equal(message.responseId, "agy-acp:s-1");
	} finally {
		p.close();
	}
});

const chunk = (text) => ({ update: { sessionUpdate: "agent_message_chunk", content: { type: "text", text } } });
// agy's text on 2027-01-01 (#648), its turn ended with end_turn after its own retries.
const EXHAUSTED = "RESOURCE_EXHAUSTED (code 429): Resource has been exhausted (e.g. check quota).";

test("an error agy reports as its last line of a turn it ends normally is the turn's error", { timeout: TEST_TIMEOUT_MS }, async () => {
	const quota = "Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 5h34m51s.";
	const step = { update: { sessionUpdate: "tool_call", toolCallId: "t1", title: "ls", kind: "execute" } };
	const box = sandbox({
		turns: [
			[chunk(`\n\u26a0 ${EXHAUSTED}\n`), { stopReason: "end_turn" }],
			[chunk("Reading."), step, chunk("\n\u26a0\ufe0f UNAVAILABLE "), chunk("(code 503): overloaded\n"), { stopReason: "end_turn" }],
			[chunk(`\n\u26a0 ${quota}\n`), { stopReason: "end_turn" }],
		],
	});
	const p = providerOf(box);
	try {
		const messages = [user("hi")];
		for (const expected of [EXHAUSTED, "UNAVAILABLE (code 503): overloaded", quota]) {
			const { last, message } = await turn(p, messages);
			assert.equal(last.type, "error", expected);
			assert.equal(last.reason, "error");
			assert.equal(message.stopReason, "error");
			assert.equal(message.errorMessage, expected);
			assert.equal(message.responseId, "agy-acp:s-1"); // agy holds the prompt: the next turn goes on in its session
			messages.push(message, user("go on"));
		}
		assert.equal(box.received("session/new").length, 1);
	} finally {
		await p.close();
	}
});

test("an agy error an answer only mentions, or that agy went on after, is no error", { timeout: TEST_TIMEOUT_MS }, async () => {
	const step = { update: { sessionUpdate: "tool_call", toolCallId: "t1", title: "ls", kind: "execute" } };
	const box = sandbox({
		turns: [
			[chunk(`The log says:\n\u26a0 ${EXHAUSTED}\nIt is a throttle.`), { stopReason: "end_turn" }],
			[chunk(`The lane failed with \u26a0 ${EXHAUSTED}`), { stopReason: "end_turn" }],
			[chunk(`\n\u26a0 ${EXHAUSTED}\n`), step, { stopReason: "end_turn" }],
			[chunk("\u26a0 Two tests were not run."), { stopReason: "end_turn" }],
		],
	});
	const p = providerOf(box);
	try {
		for (let index = 0; index < 4; index++) {
			const { last, message } = await turn(p, [user("hi")]);
			assert.equal(last.type, "done", `turn ${index}: ${message.errorMessage}`);
			assert.equal(message.stopReason, "stop");
		}
	} finally {
		await p.close();
	}
});

test("an answer that ends with a warning-shaped line of its own is no error", { timeout: TEST_TIMEOUT_MS }, async () => {
	const quota = "Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 5h34m51s.";
	const answers = [
		// The reviews' counterexamples (#648).
		"\u26a0 Individual quota reached does not apply to this successful run.",
		"\u26a0 Individual quota reached is the banner agy shows.",
		`The banner to look for is:\n\u26a0 ${EXHAUSTED}`,
		`The failure log ends with:\n\u26a0 ${EXHAUSTED}`,
		// The same with agy's line ends, so the wording alone decides.
		"\n\u26a0 Individual quota reached does not apply to this successful run.\n",
		"\n\u26a0 Individual quota reached is the banner agy shows.\n",
		"\n\u26a0 Individual quota reached. That is the banner agy shows.\n",
		`\n\u26a0 ${quota} That is the banner agy shows.\n`,
		"\n\u26a0 NOTE (code 12): the script exits early.\n",
		"\n\u26a0 RESOURCE_EXHAUSTED (code 429) is a throttle.\n",
		"\n\u26a0 RESOURCE_EXHAUSTED (code 8): gRPC's number, which agy does not show.\n",
		// An indented quotation, and one followed by a blank line.
		`The log:\n    \u26a0 ${EXHAUSTED}\n`,
		`The log:\n\u26a0 ${EXHAUSTED}\n\n`,
	];
	const box = sandbox({ turns: answers.map((text) => [chunk(text), { stopReason: "end_turn" }]) });
	const p = providerOf(box);
	try {
		for (const text of answers) {
			const { last, message } = await turn(p, [user("hi")]);
			assert.equal(last.type, "done", `${JSON.stringify(text)}: ${message.errorMessage}`);
			assert.equal(message.stopReason, "stop");
		}
	} finally {
		await p.close();
	}
});

test("in a lane, that error writes the failure record the lane engine reads, typed", { timeout: TEST_TIMEOUT_MS }, async () => {
	const core = await import(`${root}/pi-packages/pi-loomatic-core/pi-aliases.ts`);
	const box = sandbox({ turns: [[chunk(`\n\u26a0 ${EXHAUSTED}\n`), { stopReason: "end_turn" }]] },
		{ LOOMATIC_LANE: "rev-acp", LOOMATIC_LANE_GENERATION: "g1" });
	const meta = path.join(box.home, ".local/state/lane/rev-acp/.meta");
	mkdirSync(meta, { recursive: true });
	writeFileSync(path.join(meta, "lane.json"), JSON.stringify({ kind: "pi", generation: "g1" }));
	const handlers = new Map();
	await core.default({ on: (event, handler) => handlers.set(event, handler), registerProvider() {} }, {
		env: box.env, argv: [],
		runtime: { builtin: () => ({ id: "openai-codex", streamSimple() {}, getModels: () => [] }), builtinIds: () => [], clamp: (_m, level) => level },
	});
	const p = providerOf(box);
	try {
		await handlers.get("agent_start")();
		const { message } = await turn(p, [user("hi")]);
		await handlers.get("message_end")({ message });
		assert.ok(existsSync(path.join(meta, "pi-failure.json")), "no failure record: the lane would settle as done");
		const record = JSON.parse(readFileSync(path.join(meta, "pi-failure.json"), "utf8"));
		assert.equal(record.generation, "g1");
		assert.equal(record.route, "agy-acp/gemini-test-medium");
		assert.equal(record.class, "throttle");
		assert.equal(record.code, "RESOURCE_EXHAUSTED");
		assert.equal(record.message, EXHAUSTED);
	} finally {
		await p.close();
	}
});

test("cancelling: session/cancel ends the turn; an agy that ignores it is ended after the grace", { timeout: TEST_TIMEOUT_MS }, async () => {
	const box = sandbox({ turns: [[{ hang: true }]] });
	const p = providerOf(box, { cancelGraceMs: 300 });
	try {
		const controller = new AbortController();
		const pending = turn(p, [user("long")], { signal: controller.signal });
		await abortWhenPrompted(box, controller, 1);
		const { last, message } = await pending;
		assert.equal(last.type, "error");
		assert.equal(last.reason, "aborted");
		assert.equal(message.stopReason, "aborted");
		assert.deepEqual(box.received("session/cancel").map((m) => m.params), [{ sessionId: "s-1" }]);

		box.setPlan({ turns: [[{ ignoreCancel: true }]] });
		p.close();
		const ignoring = new AbortController();
		const stuck = turn(p, [user("long")], { signal: ignoring.signal });
		await abortWhenPrompted(box, ignoring, 2);
		const ended = await stuck;
		assert.equal(ended.message.stopReason, "aborted");
		assert.equal(box.entries().filter((e) => e.argv).length, 2);

		// The next turn starts agy again and resumes the session.
		box.setPlan({});
		const next = await turn(p, [user("long"), ended.message, user("again")]);
		assert.equal(next.message.stopReason, "stop");
		assert.equal(box.entries().filter((e) => e.argv).length, 3);
		assert.equal(box.received("session/resume").at(-1).params.sessionId, ended.message.responseId.slice("agy-acp:".length));
	} finally {
		p.close();
	}
});

test("a turn with no update for the stall limit is cancelled as an error", { timeout: TEST_TIMEOUT_MS }, async () => {
	const box = sandbox({ turns: [[{ hang: true }]] }, { PI_AGY_ACP_STALL_S: "0.3" });
	const p = providerOf(box);
	try {
		const { message } = await turn(p, [user("x")]);
		assert.equal(message.stopReason, "error");
		assert.match(message.errorMessage, /sent no update for 0\.3 s: the turn was cancelled/);
		assert.equal(box.received("session/cancel").length, 1);
	} finally {
		p.close();
	}
});

test("permission requests: allowed in a lane (the guards judged first), refused without anyone to ask", { timeout: TEST_TIMEOUT_MS }, async () => {
	const options = [{ optionId: "no", kind: "reject_once", name: "Reject" }, { optionId: "always", kind: "allow_always" },
		{ optionId: "once", kind: "allow_once", name: "Allow" }];
	const plan = { turns: [[{ permission: { toolCall: { title: "npm test" }, options } }, { stopReason: "end_turn" }]] };
	const lane = sandbox(plan, { LOOMATIC_LANE: "review-1" });
	const p = providerOf(lane);
	try {
		await turn(p, [user("x")]);
		assert.deepEqual(lane.entries().find((e) => e.permissionAnswer).permissionAnswer, { outcome: { outcome: "selected", optionId: "once" } });
		assert.equal(lane.entries()[0].lane, "review-1");
	} finally {
		p.close();
	}
	const rootBox = sandbox(plan);
	const q = providerOf(rootBox);
	try {
		await turn(q, [user("x")]);
		assert.deepEqual(rootBox.entries().find((e) => e.permissionAnswer).permissionAnswer, { outcome: { outcome: "selected", optionId: "no" } });
	} finally {
		q.close();
	}
	assert.deepEqual(provider.laneAllow([{ optionId: "a", kind: "allow_always" }]), { outcome: "selected", optionId: "a" });
	assert.deepEqual(provider.reject([{ optionId: "a", kind: "allow_once" }]), { outcome: "cancelled" });
});

test("no session/set_model: the model config option instead", { timeout: TEST_TIMEOUT_MS }, async () => {
	const box = sandbox({ noSetModel: true });
	const p = providerOf(box);
	try {
		const { message } = await turn(p, [user("x")]);
		assert.equal(message.stopReason, "stop");
		assert.deepEqual(box.received("session/set_config_option").map((m) => m.params),
			[{ sessionId: "s-1", configId: "model", value: model.id }]);
	} finally {
		p.close();
	}
});

test("a missing login names the private dir's sign-in, which belongs to the user", { timeout: TEST_TIMEOUT_MS }, async () => {
	const box = sandbox({ authRequired: true });
	const p = providerOf(box);
	try {
		const { message } = await turn(p, [user("x")]);
		assert.equal(message.stopReason, "error");
		assert.match(message.errorMessage, /^Authentication required: agy is not signed in for pi-agy-acp's private dir/);
		assert.ok(message.errorMessage.includes(`agy acp --gemini-dir '${path.join(box.home, ".local/state/pi-agy-acp/gemini")}' --login`));
	} finally {
		p.close();
	}
});

test("a replay without continuation (cache warming) is never sent to agy", { timeout: TEST_TIMEOUT_MS }, async () => {
	const box = sandbox();
	const p = providerOf(box);
	const { message } = await turn(p, [user("x")], { disableContinuation: true });
	assert.equal(message.stopReason, "error");
	assert.equal(box.entries().length, 0);
});

test("the extension registers the models a start names and cancels Pi's compaction on an agy-acp model", { timeout: TEST_TIMEOUT_MS }, async () => {
	assert.deepEqual(extension.modelIds(["pi", "--model", "agy-acp/gemini-x-high:low", "--model=agy-acp/claude-y", "--model", "openai/z"],
		{ PI_AGY_ACP_MODELS: " gemini-x-high, extra " }), ["gemini-x-high", "claude-y", "extra"]);
	const registered = [];
	const handlers = {};
	const savedArgv = process.argv;
	process.argv = ["node", "pi", "--model", "agy-acp/gemini-z"];
	try {
		extension.default({
			registerProvider: (name, config) => registered.push({ name, config }),
			on: (event, handler) => { handlers[event] = handler; },
		});
	} finally {
		process.argv = savedArgv;
	}
	assert.equal(registered.length, 1);
	assert.equal(registered[0].name, "agy-acp");
	assert.equal(registered[0].config.api, "agy-acp");
	assert.deepEqual(registered[0].config.models.map((m) => [m.id, m.reasoning, m.cost.input]), [["gemini-z", false, 0]]);
	assert.equal(typeof registered[0].config.streamSimple, "function");
	assert.deepEqual(await handlers.session_before_compact({}, { model: { provider: "agy-acp" } }), { cancel: true });
	assert.equal(await handlers.session_before_compact({}, { model: { provider: "openai-codex" } }), undefined);
	await handlers.session_shutdown({}, {});
});

// Review fixes (#660): the setup of a turn is owned, bounded and cancellable; ending agy ends its whole group.
for (const method of ["initialize", "session/new", "session/resume", "session/set_model"]) {
	test(`a turn whose ${method} agy never answers is cancelled and agy ended`, { timeout: TEST_TIMEOUT_MS }, async () => {
		const box = sandbox({ withhold: [method] });
		const p = providerOf(box, { killGraceMs: 300 });
		const earlier = { role: "assistant", provider: "agy-acp", api: "agy-acp", model: model.id, responseId: "agy-acp:s-old",
			content: [{ type: "text", text: "a" }], usage: {}, stopReason: "stop", timestamp: 2 };
		const messages = method === "session/resume" ? [user("one"), earlier, user("two")] : [user("one")];
		const controller = new AbortController();
		const pending = turn(p, messages, { signal: controller.signal });
		assert.ok(await until(() => box.received(method).length === 1), `${method} was not asked`);
		const began = Date.now();
		controller.abort();
		const { message } = await pending;
		assert.equal(message.stopReason, "aborted");
		assert.ok(Date.now() - began < 5_000, "the turn did not end promptly");
		assert.equal(alive(pids(box)[0]), false, "agy outlived the cancelled setup");
		// The prompt never reached agy: the session to resume is named, but as no history boundary.
		if (method === "session/resume") assert.equal(message.responseId, "agy-acp-pending:s-old");
		await p.close();
	});
}

test("a setup agy does not answer within the stall limit fails the turn and ends agy", { timeout: TEST_TIMEOUT_MS }, async () => {
	const box = sandbox({ withhold: ["initialize"] }, { PI_AGY_ACP_STALL_S: "0.3" });
	const p = providerOf(box, { killGraceMs: 300 });
	const { message } = await turn(p, [user("x")]);
	assert.equal(message.stopReason, "error");
	assert.match(message.errorMessage, /did not answer its setup .* for 0\.3 s/);
	assert.equal(alive(pids(box)[0]), false);
});

test("closing owns an agy that is still initializing", { timeout: TEST_TIMEOUT_MS }, async () => {
	const box = sandbox({ withhold: ["initialize"] });
	const p = providerOf(box, { killGraceMs: 300 });
	const pending = turn(p, [user("x")]);
	assert.ok(await until(() => box.received("initialize").length === 1));
	await p.close();
	assert.equal(alive(pids(box)[0]), false, "close left the initializing agy");
	const { message } = await pending;
	assert.equal(message.stopReason, "error");
});

test("an initialize agy refuses for its login ends agy and names the private dir's sign-in", { timeout: TEST_TIMEOUT_MS }, async () => {
	const box = sandbox({ initError: { code: -32000, message: "Authentication required" } });
	const p = providerOf(box, { killGraceMs: 300 });
	const { message } = await turn(p, [user("x")]);
	assert.match(message.errorMessage, /^Authentication required: agy is not signed in for pi-agy-acp's private dir/);
	assert.ok(await until(() => !alive(pids(box)[0])));
});

test("ending agy ends its group: a command that ignores SIGTERM is killed after the grace, close and cancel alike", { timeout: TEST_TIMEOUT_MS }, async () => {
	const box = sandbox({ descendant: true });
	const p = providerOf(box, { killGraceMs: 300 });
	await turn(p, [user("x")]);
	const descendant = box.entries().find((e) => e.descendant).descendant;
	assert.ok(alive(descendant));
	await p.close();
	assert.equal(alive(pids(box)[0]), false);
	assert.equal(alive(descendant), false, "a command of agy's outlived close");

	const again = sandbox({ descendant: true, turns: [[{ ignoreCancel: true }]] });
	const q = providerOf(again, { killGraceMs: 300, cancelGraceMs: 200 });
	const controller = new AbortController();
	const pending = turn(q, [user("long")], { signal: controller.signal });
	await abortWhenPrompted(again, controller, 1);
	const { message } = await pending;
	assert.equal(message.stopReason, "aborted");
	assert.equal(alive(again.entries().find((e) => e.descendant).descendant), false, "a command of agy's outlived the turn");
});

test("a resume agy fails for another reason fails the turn and keeps the session (no new one)", { timeout: TEST_TIMEOUT_MS }, async () => {
	const box = sandbox({ resumeError: { code: -32603, message: "internal error" } });
	const p = providerOf(box, { killGraceMs: 300 });
	const earlier = { role: "assistant", provider: "agy-acp", api: "agy-acp", model: model.id, responseId: "agy-acp:s-old",
		content: [{ type: "text", text: "a" }], usage: {}, stopReason: "stop", timestamp: 2 };
	const other = { role: "assistant", provider: "openai-codex", api: "openai-codex-responses", model: "gpt-x",
		content: [{ type: "toolCall", id: "c1", name: "bash", arguments: { command: "ls db" } }], usage: {}, stopReason: "toolUse",
		timestamp: 4 };
	const result = { role: "toolResult", toolCallId: "c1", toolName: "bash", content: [{ type: "text", text: "schema.sql" }],
		isError: false, timestamp: 5 };
	const failedTurn = [user("one"), earlier, user("two"), other, result, user("Critical new constraint: preserve the database")];
	const { message } = await turn(p, failedTurn);
	assert.equal(message.stopReason, "error");
	assert.equal(message.errorMessage, "internal error");
	// The session is named for the next resume, but the prompt never reached agy: no history boundary.
	assert.equal(message.responseId, "agy-acp-pending:s-old");
	assert.equal(box.received("session/new").length, 0);

	// The next turn resumes s-old and sends everything agy has not received, in order: the history before the failed
	// turn, its user message, then the new one.
	box.setPlan({});
	const next = await turn(p, [...failedTurn, message, user("Continue using that constraint")]);
	assert.equal(next.message.stopReason, "stop");
	assert.equal(next.message.responseId, "agy-acp:s-old");
	assert.equal(box.received("session/resume").at(-1).params.sessionId, "s-old");
	assert.equal(box.received("session/new").length, 0);
	const sent = box.received("session/prompt")[0].params.prompt.map((block) => block.text).join("\n");
	const order = ["User: two", "(the assistant called tool bash", "(tool bash returned: schema.sql)",
		"Critical new constraint: preserve the database", "Continue using that constraint"].map((part) => sent.indexOf(part));
	assert.ok(order.every((at) => at >= 0), sent);
	assert.deepEqual([...order].sort((a, b) => a - b), order, sent);
	await p.close();
});

test("a session opened by a turn that failed before its prompt is resumed with the whole transcript", { timeout: TEST_TIMEOUT_MS }, async () => {
	const box = sandbox({ setModelError: "model unavailable" });
	const p = providerOf(box, { killGraceMs: 300 });
	const { message } = await turn(p, [system("C"), user("one")]);
	assert.equal(message.stopReason, "error");
	assert.equal(message.responseId, "agy-acp-pending:s-1");
	box.setPlan({});
	const next = await turn(p, [system("C"), user("one"), message, user("two")]);
	assert.equal(next.message.stopReason, "stop");
	assert.equal(box.received("session/resume").at(-1).params.sessionId, "s-1");
	assert.equal(box.received("session/new").length, 1);
	const prompt = box.received("session/prompt")[0].params.prompt;
	assert.match(prompt[0].text, /User: one/);
	assert.deepEqual(prompt.at(-1), { type: "text", text: "two" });
	await p.close();
});

test("an agy that exits by itself mid-turn: the turn and shutdown end only once its group is gone", { timeout: TEST_TIMEOUT_MS }, async () => {
	const box = sandbox({ descendant: true, turns: [[{ sleep: 100 }, { exit: 7 }]] });
	const p = providerOf(box, { killGraceMs: 1_500 });
	const { message } = await turn(p, [user("x")]);
	assert.equal(message.stopReason, "error");
	assert.match(message.errorMessage, /agy acp exited \(code 7\)/);
	const descendant = box.entries().find((e) => e.descendant).descendant;
	assert.equal(alive(descendant), false, "the turn ended before agy's group was gone");
	assert.equal(alive(pids(box)[0]), false);

	// Shutdown while that cleanup is still running waits for it (repeated and concurrent calls alike).
	const again = sandbox({ descendant: true, turns: [[{ sleep: 100 }, { exit: 7 }]] });
	const q = providerOf(again, { killGraceMs: 1_500 });
	const pending = turn(q, [user("x")]);
	assert.ok(await until(() => pids(again).length === 1 && !alive(pids(again)[0])), "agy did not exit");
	const late = again.entries().find((e) => e.descendant).descendant;
	assert.ok(alive(late), "the SIGTERM-ignoring command must still be there while the cleanup runs");
	await Promise.all([q.close(), q.close()]);
	assert.equal(alive(late), false, "close returned before the exited agy's group was gone");
	await q.close();
	await pending;
});

test("the exit fallback ends a group whose cleanup is still running", { timeout: TEST_TIMEOUT_MS }, async () => {
	const box = sandbox({ descendant: true, turns: [[{ sleep: 100 }, { exit: 7 }]] });
	const p = providerOf(box, { killGraceMs: 20_000 });
	const pending = turn(p, [user("x")]);
	assert.ok(await until(() => pids(box).length === 1 && !alive(pids(box)[0])), "agy did not exit");
	const descendant = box.entries().find((e) => e.descendant).descendant;
	assert.ok(alive(descendant));
	const began = Date.now();
	p.closeNow();
	assert.ok(await until(() => !alive(descendant), 2_000), "closeNow left the exited agy's group");
	assert.ok(Date.now() - began < 2_000);
	await pending;
});

test("switching away from agy-acp and back sends the other model's answers and tool results, in order, unexecuted", { timeout: TEST_TIMEOUT_MS }, async () => {
	const box = sandbox();
	const p = providerOf(box);
	try {
		const agyAnswer = { role: "assistant", provider: "agy-acp", api: "agy-acp", model: model.id, responseId: "agy-acp:s-old",
			content: [{ type: "text", text: "agy one" }], usage: {}, stopReason: "stop", timestamp: 2 };
		const other = { role: "assistant", provider: "openai-codex", api: "openai-codex-responses", model: "gpt-x",
			content: [{ type: "text", text: "Checking." }, { type: "toolCall", id: "c1", name: "bash", arguments: { command: "ls db" } }],
			usage: {}, stopReason: "toolUse", timestamp: 4 };
		const result = { role: "toolResult", toolCallId: "c1", toolName: "bash", content: [{ type: "text", text: "schema.sql" }],
			isError: false, timestamp: 5 };
		const otherText = { role: "assistant", provider: "openai-codex", api: "openai-codex-responses", model: "gpt-x",
			content: [{ type: "text", text: "Critical new constraint: preserve the database" }], usage: {}, stopReason: "stop", timestamp: 6 };
		const messages = [user("one"), agyAnswer, user("two"), other, result, otherText, user("Continue using that constraint")];
		const { message } = await turn(p, messages);
		assert.equal(message.stopReason, "stop");
		assert.equal(box.received("session/resume")[0].params.sessionId, "s-old");
		const prompt = box.received("session/prompt")[0].params.prompt;
		assert.equal(prompt.length, 2);
		const text = prompt[0].text;
		const order = ["User: two", "Assistant: Checking.", "(the assistant called tool bash: {\"command\":\"ls db\"})",
			"(tool bash returned: schema.sql)", "Assistant: Critical new constraint: preserve the database"]
			.map((part) => text.indexOf(part));
		assert.ok(order.every((at) => at >= 0), text);
		assert.deepEqual([...order].sort((a, b) => a - b), order, text);
		assert.match(text, /^Meanwhile in this conversation \(another model answered; its tool calls already ran, do not run them again\)/);
		assert.deepEqual(prompt[1], { type: "text", text: "Continue using that constraint" });
	} finally {
		await p.close();
	}
});

test("the lane guard on agy's own payload: an escaped &, a failing or killed loomux denied, loomux's stderr kept", { timeout: TEST_TIMEOUT_MS }, () => {
	const box = sandbox();
	const loomux = path.join(box.home, ".local/bin/loomux");
	mkdirSync(path.dirname(loomux), { recursive: true });
	const command = gemini.managedHooks(box.env)["loomatic-lane-guard"].PreToolUse[0].hooks[0].command;
	// agy's PreToolUse payload as its Go encoder writes it (tools/loomux/internal/bgguard): `&` as \u0026.
	const payload = '{"toolCall":{"name":"run_command","args":{"CommandLine":"make test \\u0026"}}}';
	const run = (script) => {
		writeFileSync(loomux, `#!/bin/sh\n${script}\n`);
		chmodSync(loomux, 0o755);
		const done = spawnSync("sh", ["-c", command], { input: payload, encoding: "utf8", env: { PATH: process.env.PATH, LOOMATIC_LANE: "l" } });
		return { answer: JSON.parse(done.stdout.trim()), stderr: done.stderr, status: done.status };
	};
	const seen = path.join(box.dir, "seen");
	const ok = run(`cat > '${seen}'; echo 'guard diagnostics' >&2; printf '%s\\n' '{"decision":"deny","reason":"no &"}'`);
	assert.deepEqual(ok.answer, { decision: "deny", reason: "no &" });
	assert.equal(readFileSync(seen, "utf8").trim(), payload);
	assert.match(ok.stderr, /guard diagnostics/);
	for (const [name, script] of [["exits non-zero", `cat >/dev/null; printf '%s\\n' '{"decision":"ask"}'; exit 3`],
		["is killed", "cat >/dev/null; kill -9 $$"]]) {
		const failed = run(script);
		assert.equal(failed.status, 0, name);
		assert.equal(failed.answer.decision, "deny", name);
		assert.match(failed.answer.reason, /gave no answer/, name);
		assert.doesNotMatch(failed.stderr, /Killed/, name);
	}
});

test("--provider agy-acp with a bare --model registers it too", { timeout: TEST_TIMEOUT_MS }, () => {
	assert.deepEqual(extension.modelIds(["pi", "--provider", "agy-acp", "--model", "gemini-x-high"], {}), ["gemini-x-high"]);
	assert.deepEqual(extension.modelIds(["pi", "--provider=agy-acp", "--model=claude-y:low"], {}), ["claude-y"]);
	assert.deepEqual(extension.modelIds(["pi", "--provider", "openai", "--model", "gpt-x"], {}), []);
	assert.deepEqual(extension.modelIds(["pi", "--continue"], {}), []);
});
