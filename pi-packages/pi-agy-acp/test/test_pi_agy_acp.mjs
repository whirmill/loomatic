#!/usr/bin/env node
// Hermetic tests of pi-agy-acp (#648): the private --gemini-dir and its guards (run with sh against a fake loomux), and
// the agy-acp provider driving a fake `agy acp --stdio` (test/fake-agy.mjs) through whole turns: a new session with
// Pi's system prompt appended, the model set, text, thinking and step lines streamed; the session kept in responseId
// and resumed by a new process; a failed resume, a quota error, cancellation (answered and ignored), a stall,
// permission answers in and out of a lane, the set_config_option fallback, a missing login; and the extension's
// registration and compaction gate. Never the real agy, never a login.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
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
export function getCurrentSystemPrompt(messages) {
	return messages.filter((m) => m.role === "system").map((m) => m.content).join("\\n");
}`;
registerHooks({
	resolve(specifier, context, next) {
		if (specifier === "@earendil-works/pi-ai") {
			return { url: `data:text/javascript,${encodeURIComponent(piAi)}`, shortCircuit: true };
		}
		if (specifier === "@earendil-works/pi-coding-agent") {
			return { url: `data:text/javascript,${encodeURIComponent("export {};")}`, shortCircuit: true };
		}
		return next(specifier, context);
	},
});

const gemini = await import(`${pkg}/gemini-dir.ts`);
const provider = await import(`${pkg}/provider.ts`);
const extension = await import(`${pkg}/index.ts`);

const base = mkdtempSync(path.join(tmpdir(), "pi-agy-acp-"));
process.on("exit", () => rmSync(base, { recursive: true, force: true }));
let counter = 0;
const fresh = (name) => {
	const dir = path.join(base, `${name}-${++counter}`);
	mkdirSync(dir, { recursive: true });
	return dir;
};

const fakeAgy = path.join(pkg, "test/fake-agy.mjs");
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
	return { dir, home, env, entries, received, setPlan };
}

function providerOf(box, overrides = {}) {
	return new provider.AgyAcpProvider({
		createStream: () => {
			const events = [];
			let resolve;
			const done = new Promise((r) => { resolve = r; });
			return { events, done, push: (e) => events.push(e), end: () => resolve(events) };
		},
		systemPrompt: (messages) => messages.filter((m) => m.role === "system").map((m) => m.content).join("\n"),
		env: box.env,
		cwd: () => box.dir,
		permission: async (request) => provider.reject(request.options),
		prepare: () => gemini.prepareGeminiDir(box.env),
		...overrides,
	});
}

const model = { id: "gemini-test-medium", api: "agy-acp", provider: "agy-acp" };
const user = (text) => ({ role: "user", content: text, timestamp: 1 });
const system = (text) => ({ role: "system", content: text, timestamp: 0 });
async function turn(p, messages, options = {}) {
	const stream = p.streamSimple(model, { messages }, options);
	const events = await stream.done;
	const last = events.at(-1);
	return { events, message: last.type === "done" ? last.message : last.error, last };
}
/** Aborts controller once the fake agy has received its count-th session/prompt (the turn is then running). */
async function abortWhenPrompted(box, controller, count) {
	const deadline = Date.now() + 10_000;
	while (box.received("session/prompt").length < count && Date.now() < deadline) {
		await new Promise((resolve) => setTimeout(resolve, 20));
	}
	controller.abort();
}
const textOf = (message) => message.content.filter((b) => b.type === "text").map((b) => b.text).join("");

test("the private dir: settings and guards merged, 0700, an unreadable file stops the start", () => {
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

test("the guards' matchers and root-only answer are the antigravity component's", () => {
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

test("the lane guard hook: ask outside a lane, loomux's answer in one, fail closed without it", () => {
	const box = sandbox();
	const loomux = path.join(box.home, ".local/bin/loomux");
	const command = gemini.managedHooks(box.env)["loomatic-lane-guard"].PreToolUse[0].hooks[0].command;
	const run = (payload, env) => JSON.parse(execFileSync("sh", ["-c", command], {
		input: JSON.stringify(payload), encoding: "utf8", env: { PATH: process.env.PATH, ...env },
	}).trim());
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

test("a first turn: a new session with Pi's system prompt, the model set, text, thinking and steps streamed", async () => {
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
		assert.deepEqual(message.content.map((b) => b.type), ["thinking", "text"]);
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
		assert.equal(created.params._meta.antigravity.systemPrompt.append, "LOOMATIC CONTRACT");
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

test("a new process resumes the session its transcript names; a failed resume starts over with the transcript", async () => {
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
		assert.equal(resumed.params._meta.antigravity.systemPrompt.append, "C");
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
		assert.match(prompt[0].text, /User: one\n\nAssistant: first answer/);
		assert.deepEqual(prompt[1], { type: "text", text: "two" });
	} finally {
		q.close();
	}
});

test("a quota error keeps agy's own message (lane's quota detector reads it)", async () => {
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

test("cancelling: session/cancel ends the turn; an agy that ignores it is ended after the grace", async () => {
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

test("a turn with no update for the stall limit is cancelled as an error", async () => {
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

test("permission requests: allowed in a lane (the guards judged first), refused without anyone to ask", async () => {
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

test("no session/set_model: the model config option instead", async () => {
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

test("a missing login names the private dir's sign-in, which belongs to the user", async () => {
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

test("a replay without continuation (cache warming) is never sent to agy", async () => {
	const box = sandbox();
	const p = providerOf(box);
	const { message } = await turn(p, [user("x")], { disableContinuation: true });
	assert.equal(message.stopReason, "error");
	assert.equal(box.entries().length, 0);
});

test("the extension registers the models a start names and cancels Pi's compaction on an agy-acp model", async () => {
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
