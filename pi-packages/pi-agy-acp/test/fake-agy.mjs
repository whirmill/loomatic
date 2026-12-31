#!/usr/bin/env node
// A fake `agy acp --stdio` for pi-agy-acp's tests: newline-delimited JSON-RPC on stdin and stdout. It logs its argv,
// its working directory and every message it receives to FAKE_AGY_LOG (JSON lines) and follows FAKE_AGY_PLAN (a JSON
// file): authRequired (session/new and session/resume answer -32000), resumeFail (-32002), noSetModel (-32601), and
// turns, one per session/prompt in order, each a list of steps: {update}, {permission} (asks, logs the answer),
// {sleep: ms}, {hang: true} (no answer until session/cancel), {ignoreCancel: true} (never answers), {error},
// {stopReason, usage}. Also: withhold (a list of setup methods it never answers), initError and resumeError (an error
// answer), setModelError (session/set_model fails with it), a turn step {exit: code} (agy exits by itself), descendant
// (it starts a command in its process group that ignores SIGTERM, and logs its pid).
import { spawn } from "node:child_process";
import { appendFileSync, readFileSync } from "node:fs";

const log = (entry) => appendFileSync(process.env.FAKE_AGY_LOG, `${JSON.stringify(entry)}\n`);
const plan = process.env.FAKE_AGY_PLAN ? JSON.parse(readFileSync(process.env.FAKE_AGY_PLAN, "utf8")) : {};
const turns = plan.turns ?? [];
log({ argv: process.argv.slice(2), cwd: process.cwd(), lane: process.env.LOOMATIC_LANE ?? null, pid: process.pid });
if (plan.descendant) {
	const child = spawn("sh", ["-c", "trap '' TERM; while :; do sleep 1; done"], { stdio: "ignore" });
	log({ descendant: child.pid });
}
const withheld = new Set(plan.withhold ?? []);

let sessions = 0;
let nextId = 1000;
const waiting = new Map();
let hanging;
const send = (message) => process.stdout.write(`${JSON.stringify({ jsonrpc: "2.0", ...message })}\n`);
const answer = (id, result) => send({ id, result });
const fail = (id, code, message) => send({ id, error: { code, message } });
const ask = (method, params) => new Promise((resolve) => {
	const id = nextId++;
	waiting.set(id, resolve);
	send({ id, method, params });
});
const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
const turnCount = () => Number(process.env.FAKE_AGY_TURN_BASE ?? 0);
let turnIndex = turnCount();

async function prompt(id, params) {
	const steps = turns[turnIndex++] ?? [{ stopReason: "end_turn" }];
	for (const step of steps) {
		if (step.update) send({ method: "session/update", params: { sessionId: params.sessionId, update: step.update } });
		else if (step.permission) {
			const result = await ask("session/request_permission", { sessionId: params.sessionId, ...step.permission });
			log({ permissionAnswer: result });
		} else if (step.sleep) await sleep(step.sleep);
		else if (step.exit !== undefined) process.exit(step.exit);
		else if (step.hang) {
			hanging = { id, ignore: false };
			return;
		} else if (step.ignoreCancel) {
			hanging = { id, ignore: true };
			return;
		} else if (step.error) return fail(id, step.error.code, step.error.message);
		else if (step.stopReason) return answer(id, { stopReason: step.stopReason, ...(step.usage ? { usage: step.usage } : {}) });
	}
	answer(id, { stopReason: "end_turn" });
}

let buffer = "";
process.stdin.setEncoding("utf8");
process.stdin.on("data", (chunk) => {
	buffer += chunk;
	let index;
	while ((index = buffer.indexOf("\n")) >= 0) {
		const line = buffer.slice(0, index).trim();
		buffer = buffer.slice(index + 1);
		if (!line) continue;
		const message = JSON.parse(line);
		log({ received: message });
		if (message.method === undefined) {
			waiting.get(message.id)?.(message.result ?? message.error);
			waiting.delete(message.id);
			continue;
		}
		const { id, method, params } = message;
		if (withheld.has(method)) continue;
		switch (method) {
			case "initialize":
				if (plan.initError) fail(id, plan.initError.code, plan.initError.message);
				else answer(id, { protocolVersion: 1, agentCapabilities: { loadSession: true } });
				break;
			case "session/new":
				if (plan.authRequired) fail(id, -32000, "Authentication required");
				else answer(id, { sessionId: `s-${++sessions}`, models: { currentModelId: "default-model" } });
				break;
			case "session/resume":
				if (plan.authRequired) fail(id, -32000, "Authentication required");
				else if (plan.resumeFail) fail(id, -32002, "trajectory not found");
				else if (plan.resumeError) fail(id, plan.resumeError.code, plan.resumeError.message);
				else answer(id, { models: { currentModelId: "default-model" } });
				break;
			case "session/set_model":
				if (plan.noSetModel) fail(id, -32601, "Method not found");
				else if (plan.setModelError) fail(id, -32603, plan.setModelError);
				else answer(id, {});
				break;
			case "session/set_config_option":
				answer(id, {});
				break;
			case "session/prompt":
				prompt(id, params);
				break;
			case "session/cancel":
				if (hanging && !hanging.ignore) {
					answer(hanging.id, { stopReason: "cancelled" });
					hanging = undefined;
				}
				break;
			default:
				if (id !== undefined) fail(id, -32601, "Method not found");
		}
	}
});
process.stdin.on("end", () => process.exit(0));
