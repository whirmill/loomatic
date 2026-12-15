#!/usr/bin/env node
// Hermetic test of loomatic-core's rex-status.ts: OSC 7501 encoding, child IDs,
// activation gates, zero root OSC 7501 writes (Pi 1.9.1's ProgramStatusReporter
// owns the root record), child mux:lane-wait records (lane-... / job-...), and
// the zero-context guard.
import assert from "node:assert/strict";
import path from "node:path";
import { fileURLToPath } from "node:url";

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const pkg = path.join(root, "pi/.pi/agent/packages/loomatic-core");

const {
	LANE_WAIT_EVENT,
	createRexStatusExtension,
	encodeProgramStatus,
	isOsc7501Enabled,
	laneChildId,
	sanitizeSingleLine,
	truncateUtf8,
} = await import(`${pkg}/rex-status.ts`);

function parseOsc7501(seq) {
	assert.ok(seq.startsWith("\x1b]7501;"), `Expected OSC 7501 start: ${JSON.stringify(seq)}`);
	assert.ok(seq.endsWith("\x1b\\"), `Expected ST terminator: ${JSON.stringify(seq)}`);
	const body = seq.slice("\x1b]7501;".length, -"\x1b\\".length);
	const out = {};
	for (const pair of body.split(":")) {
		const idx = pair.indexOf("=");
		assert.ok(idx > 0, `Malformed pair: ${pair}`);
		const key = pair.slice(0, idx);
		const val = pair.slice(idx + 1);
		if (key === "title" || key === "msg") {
			out[key] = Buffer.from(val, "base64").toString("utf8");
			assert.ok(!/[\x00-\x1f\x7f-\x9f]/.test(out[key]), `Control char in decoded ${key}: ${JSON.stringify(out[key])}`);
		} else {
			out[key] = val;
		}
	}
	return out;
}

function makeHarness({ env = { REX_BLOCK: "block:test-1" }, isTTY = true } = {}) {
	const writes = [];
	const handlers = new Map();
	const busListeners = new Map();
	const registered = { tools: 0, commands: 0, flags: 0, shortcuts: 0 };

	const pi = {
		on(event, handler) {
			const list = handlers.get(event) ?? [];
			list.push(handler);
			handlers.set(event, list);
		},
		events: {
			on(event, handler) {
				const list = busListeners.get(event) ?? [];
				list.push(handler);
				busListeners.set(event, list);
			},
			emit(event, payload) {
				for (const handler of busListeners.get(event) ?? []) handler(payload);
			},
		},
		registerTool() { registered.tools += 1; },
		registerCommand() { registered.commands += 1; },
		registerFlag() { registered.flags += 1; },
		registerShortcut() { registered.shortcuts += 1; },
	};

	const ext = createRexStatusExtension({
		write: (seq) => writes.push(seq),
		env,
		isTTY: () => isTTY,
	});
	ext(pi);

	return {
		writes,
		handlers,
		registered,
		async fire(eventName, event = {}, ctx = {}) {
			for (const handler of handlers.get(eventName) ?? []) {
				await handler({ type: eventName, ...event }, ctx);
			}
		},
		emitBus(eventName, payload) {
			pi.events.emit(eventName, payload);
		},
	};
}

// ---- 1. Encoding and limits ------------------------------------------------

{
	const seq = encodeProgramStatus({
		state: "working",
		app: "pi",
		id: "lane-demo",
		title: "Waiting\nfor\t\x1b[31mdemo",
		msg: "Reading\r\ndocs/rex.md\x07",
	});
	const parsed = parseOsc7501(seq);
	assert.deepEqual(parsed, {
		state: "working",
		app: "pi",
		id: "lane-demo",
		title: "Waiting for [31mdemo",
		msg: "Reading docs/rex.md",
	});

	// Clear root and clear child
	assert.equal(encodeProgramStatus({ state: "clear" }), "\x1b]7501;state=clear\x1b\\");
	assert.equal(encodeProgramStatus({ state: "clear", id: "lane-demo" }), "\x1b]7501;state=clear:id=lane-demo\x1b\\");

	// UTF-8 truncation never splits multi-byte characters and respects spec byte limits.
	const emoji = "🚀".repeat(80); // 320 UTF-8 bytes
	const truncated = truncateUtf8(emoji, 192);
	assert.equal(Buffer.byteLength(truncated, "utf8"), 192);
	assert.equal(truncated, "🚀".repeat(48));

	const encodedLong = parseOsc7501(encodeProgramStatus({ state: "working", app: "pi", id: "lane-demo", title: emoji, msg: "a".repeat(3000) }));
	assert.ok(Buffer.byteLength(encodedLong.title, "utf8") <= 192);
	assert.ok(Buffer.byteLength(encodedLong.msg, "utf8") <= 2048);
}

// ---- 2. Child IDs ----------------------------------------------------------

{
	assert.equal(laneChildId("vast-qwen4"), "lane-vast-qwen4");
	assert.equal(laneChildId("rex-agent-status"), "lane-rex-agent-status");
	assert.equal(laneChildId("job-build"), "lane-job-build");
	const uuidA = laneChildId("block:00000000-0000-7000-8000-000000000166");
	const uuidB = laneChildId("block:00000000-0000-7000-8000-000000000999");
	assert.match(uuidA, /^[A-Za-z0-9_.+-]{1,32}$/);
	assert.match(uuidB, /^[A-Za-z0-9_.+-]{1,32}$/);
	assert.notEqual(uuidA, uuidB, "Distinct long block IDs must not collide");
	assert.notEqual(laneChildId("a/b"), laneChildId("a:b"), "Distinct sanitized strings must not collide");
	assert.equal(sanitizeSingleLine("   \n\t  "), undefined);
}

// ---- 3. Activation gates ---------------------------------------------------

{
	assert.equal(isOsc7501Enabled({ REX_BLOCK: "block:1" }, true), true);
	assert.equal(isOsc7501Enabled({ PI_PROGRAM_STATUS: "1" }, true), true);
	assert.equal(isOsc7501Enabled({ REX_BLOCK: "block:1", PI_PROGRAM_STATUS: "0" }, true), false);
	assert.equal(isOsc7501Enabled({ REX_BLOCK: "block:1" }, false), false);
	assert.equal(isOsc7501Enabled({}, true), false);

	// Non-TUI modes never write anything to stdout, even in Rex with TTY.
	for (const mode of ["rpc", "json", "print"]) {
		const h = makeHarness();
		await h.fire("session_start", { reason: "startup" }, { mode, cwd: "/tmp", isIdle: () => true });
		await h.fire("agent_start");
		await h.fire("turn_start");
		await h.fire("tool_execution_start", { toolCallId: "t1", toolName: "read", args: { path: "a.ts" } }, { cwd: "/tmp" });
		h.emitBus(LANE_WAIT_EVENT, { active: true, lane: "lane-a" });
		h.emitBus(LANE_WAIT_EVENT, { active: true, lane: "job-build" });
		assert.deepEqual(h.writes, [], `Mode ${mode} must never emit OSC sequences`);
	}

	// Outside Rex (no REX_BLOCK and no PI_PROGRAM_STATUS=1), TUI mode stays completely silent.
	{
		const h = makeHarness({ env: { HERDR_ENV: "1" }, isTTY: true });
		await h.fire("session_start", { reason: "startup" }, { mode: "tui", cwd: "/tmp", isIdle: () => true });
		h.emitBus(LANE_WAIT_EVENT, { active: true, lane: "lane-a", label: "Waiting for lane-a" });
		assert.deepEqual(h.writes, [], "Outside Rex without PI_PROGRAM_STATUS=1 must emit nothing");
	}
}

// ---- 4. Zero root writes on Pi lifecycle & tool events ---------------------

{
	const h = makeHarness();

	// Zero-context guard & no root lifecycle hooks registered.
	assert.deepEqual(h.registered, { tools: 0, commands: 0, flags: 0, shortcuts: 0 });
	assert.equal(h.handlers.has("session_before_compact"), false);
	assert.equal(h.handlers.has("context_with_system"), false);
	for (const rootEvent of [
		"agent_start",
		"turn_start",
		"tool_execution_start",
		"tool_execution_end",
		"turn_end",
		"agent_end",
		"agent_settled",
		"ui_prompt_start",
		"ui_prompt_end",
		"session_compact",
		"session_compact_failed",
		"session_info_changed",
	]) {
		assert.equal(h.handlers.has(rootEvent), false, `Must not register root lifecycle handler for ${rootEvent}`);
	}

	const tuiCtx = {
		mode: "tui",
		cwd: "/Users/alice/work/example-repo",
		isIdle: () => false,
		sessionManager: { getSessionName: () => "Fix Rex tooltip" },
	};

	await h.fire("session_start", { reason: "startup" }, tuiCtx);
	await h.fire("session_info_changed", { name: "Renamed" }, tuiCtx);
	await h.fire("agent_start", {}, tuiCtx);
	await h.fire("turn_start", {}, tuiCtx);
	await h.fire("tool_execution_start", { toolCallId: "t1", toolName: "read", args: { path: "docs/rex.md" } }, tuiCtx);
	await h.fire("tool_execution_start", { toolCallId: "t2", toolName: "bash", args: { command: "git status" } }, tuiCtx);
	await h.fire("tool_execution_end", { toolCallId: "t2", toolName: "bash" }, tuiCtx);
	await h.fire("tool_execution_end", { toolCallId: "t1", toolName: "read" }, tuiCtx);
	await h.fire("ui_prompt_start", { kind: "select", title: "Pick one" }, tuiCtx);
	await h.fire("ui_prompt_end", { kind: "select", title: "Pick one" }, tuiCtx);
	await h.fire("session_compact", {}, tuiCtx);
	await h.fire("session_compact_failed", {}, tuiCtx);
	await h.fire("turn_end", {}, tuiCtx);
	await h.fire("agent_end", {}, tuiCtx);
	await h.fire("agent_settled", { aborted: false }, tuiCtx);

	assert.deepEqual(h.writes, [], "rex-status.ts must emit 0 root OSC 7501 writes across all agent/turn/tool events");
}

// ---- 5. Child mux:lane-wait records (lane-... & job-...) and shutdown ------

{
	const h = makeHarness();
	const tuiCtx = {
		mode: "tui",
		cwd: "/Users/alice/work/example-repo",
		isIdle: () => true,
	};
	await h.fire("session_start", { reason: "startup" }, tuiCtx);
	assert.deepEqual(h.writes, []);

	// Invalid payloads are ignored.
	h.emitBus(LANE_WAIT_EVENT, null);
	h.emitBus(LANE_WAIT_EVENT, { active: true, lane: "   " });
	assert.deepEqual(h.writes, []);

	// Emit lane child record.
	h.emitBus(LANE_WAIT_EVENT, { active: true, lane: "vast-qwen4", label: "Waiting for vast-qwen4 (result)" });
	assert.deepEqual(parseOsc7501(h.writes.at(-1)), {
		state: "working",
		app: "pi",
		id: "lane-vast-qwen4",
		title: "Waiting for vast-qwen4 (result)",
	});

	// Duplicate active event with identical payload is deduplicated.
	const countAfterLane = h.writes.length;
	h.emitBus(LANE_WAIT_EVENT, { active: true, lane: "vast-qwen4", label: "Waiting for vast-qwen4 (result)" });
	assert.equal(h.writes.length, countAfterLane);

	// Updating label re-emits the child record.
	h.emitBus(LANE_WAIT_EVENT, { active: true, lane: "vast-qwen4", label: "Waiting for vast-qwen4 (checkpoint)" });
	assert.deepEqual(parseOsc7501(h.writes.at(-1)), {
		state: "working",
		app: "pi",
		id: "lane-vast-qwen4",
		title: "Waiting for vast-qwen4 (checkpoint)",
	});

	// Emit job child record (job-...).
	h.emitBus(LANE_WAIT_EVENT, { active: true, lane: "job-build", label: "Waiting for job build" });
	assert.deepEqual(parseOsc7501(h.writes.at(-1)), {
		state: "working",
		app: "pi",
		id: "lane-job-build",
		title: "Waiting for job build",
	});

	// Missing label falls back to "Waiting for <lane>".
	h.emitBus(LANE_WAIT_EVENT, { active: true, lane: "job-lint" });
	assert.deepEqual(parseOsc7501(h.writes.at(-1)), {
		state: "working",
		app: "pi",
		id: "lane-job-lint",
		title: "Waiting for job-lint",
	});

	// Full agent turn while waits are armed produces 0 additional writes.
	const countBeforeTurn = h.writes.length;
	await h.fire("agent_start", {}, tuiCtx);
	await h.fire("turn_start", {}, tuiCtx);
	await h.fire("tool_execution_start", { toolCallId: "t1", toolName: "bash", args: { command: "git status" } }, tuiCtx);
	await h.fire("tool_execution_end", { toolCallId: "t1", toolName: "bash" }, tuiCtx);
	await h.fire("turn_end", {}, tuiCtx);
	await h.fire("agent_end", {}, tuiCtx);
	await h.fire("agent_settled", { aborted: false }, tuiCtx);
	assert.equal(h.writes.length, countBeforeTurn, "Turn events must emit 0 root writes and leave child records intact");

	// Deactivating one clears only that child; repeating deactivate is a no-op.
	h.emitBus(LANE_WAIT_EVENT, { active: false, lane: "vast-qwen4" });
	assert.deepEqual(parseOsc7501(h.writes.at(-1)), { state: "clear", id: "lane-vast-qwen4" });
	const countAfterClear = h.writes.length;
	h.emitBus(LANE_WAIT_EVENT, { active: false, lane: "vast-qwen4" });
	assert.equal(h.writes.length, countAfterClear);

	// Deactivating job-lint clears its child record.
	h.emitBus(LANE_WAIT_EVENT, { active: false, lane: "job-lint" });
	assert.deepEqual(parseOsc7501(h.writes.at(-1)), { state: "clear", id: "lane-job-lint" });

	// session_shutdown clears all remaining child records and never emits a root state=clear.
	await h.fire("session_shutdown", { reason: "quit" }, tuiCtx);
	assert.deepEqual(parseOsc7501(h.writes.at(-1)), { state: "clear", id: "lane-job-build" });
	assert.ok(!h.writes.some((w) => w === "\x1b]7501;state=clear\x1b\\"), "Root clear belongs to Pi's terminal.stop()");

	// Events after shutdown emit nothing.
	const countAfterShutdown = h.writes.length;
	h.emitBus(LANE_WAIT_EVENT, { active: true, lane: "after-shutdown" });
	assert.equal(h.writes.length, countAfterShutdown);

	// Every emitted OSC 7501 sequence across the entire test must carry a child id (0 root writes ever).
	for (const seq of h.writes) {
		const parsed = parseOsc7501(seq);
		assert.ok(parsed.id, `Expected only child OSC 7501 records, got root write: ${JSON.stringify(parsed)}`);
	}
}

// ---- 6. session_start resets stale children from an earlier session --------

{
	const h = makeHarness();
	const tuiCtx = { mode: "tui", cwd: "/tmp", isIdle: () => true };
	await h.fire("session_start", { reason: "startup" }, tuiCtx);
	h.emitBus(LANE_WAIT_EVENT, { active: true, lane: "stale-lane", label: "Waiting for stale-lane" });
	await h.fire("session_start", { reason: "reload" }, tuiCtx);
	assert.deepEqual(parseOsc7501(h.writes.at(-1)), { state: "clear", id: "lane-stale-lane" });
}

console.log("rex-status.ts encoding, child-id, zero-root-write, gating and child-record tests passed");
