#!/usr/bin/env node
// Hermetic test of loomatic-core's lane-guard.ts (#478): in a temporary HOME, a Pi lane's bash call that names git or
// holds an `&` is handed to the mux component's guard (`~/.local/bin/loomux --as=bg-guard pi`, a recording fake here:
// the guard itself is tools/loomux/internal/bgguard's, tested there per form and harness) and blocked with its reason;
// a granted form the guard allows runs. It fails closed in a lane (no binary, a failing, silent, malformed or slow
// guard: blocked); a root session, a command with neither git nor `&`, another tool or LOOMUX_BG_GUARD=0 spawns nothing.
import assert from "node:assert/strict";
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../..");
const mod = await import(`${root}/pi-packages/pi-loomatic-core/lane-guard.ts`);
const { default: register, guardCommand, laneMarked, callCommand, BASH_TOOL, JOB_TOOL } = mod;

const base = mkdtempSync(path.join(tmpdir(), "pi-lane-guard-"));
const home = path.join(base, "home");
const calls = path.join(base, "calls");
const loomux = path.join(home, ".local/bin/loomux");
mkdirSync(path.dirname(loomux), { recursive: true });
// A recording guard: its arguments and stdin, then the answer given (a shell snippet).
const guard = (answer) => `#!/bin/sh\nout="${calls}/$$"\nprintf '%s\\n' "$@" > "$out.args"\ncat > "$out.stdin"\n` +
	`mv "$out.args" "$out.done"\n${answer}\n`;
const runs = () => (existsSync(calls) ? readdirSync(calls).filter((name) => name.endsWith(".done")).sort() : [])
	.map((name) => ({
		args: readFileSync(path.join(calls, name), "utf8").trimEnd().split("\n"),
		stdin: JSON.parse(readFileSync(path.join(calls, name.replace(/\.done$/, ".stdin")), "utf8")),
	}));
const clear = () => { rmSync(calls, { recursive: true, force: true }); mkdirSync(calls); };
const lane = (extra = {}) => ({ HOME: home, PATH: process.env.PATH, LANG: "C.UTF-8", LOOMATIC_LANE: "lane-a",
	LOOMATIC_LANE_GENERATION: "g1", ...extra });
const rootEnv = { HOME: home, PATH: process.env.PATH, LANG: "C.UTF-8", REX_BLOCK: "block:root" };
const forms = ["git reset --hard", "git checkout -- a.go", "git restore a.go", "git clean -fd", "git stash drop",
	"git branch -D x", "git push --force", "git push --force-with-lease", "npm run dev &"];
const blockAnswer = `printf '%s\\n' '{"block":true,"reason":"GUARD SAYS NO"}'`;

try {
	clear();
	assert.equal(laneMarked(lane()), true);
	assert.equal(laneMarked({ LOOMATIC_LANE_GENERATION: "g1" }), true);
	assert.equal(laneMarked(rootEnv), false);
	assert.equal(callCommand(JOB_TOOL, { command: ["git", "it's"] }), "'git' 'it'\\''s'");
	assert.equal(callCommand(BASH_TOOL, { command: ["git"] }), null, "bash takes a string only");

	// Each form in a lane goes to the guard, as `--as=bg-guard pi` with {command, cwd}, and is blocked by its answer.
	writeFileSync(loomux, guard(blockAnswer), { mode: 0o755 });
	for (const form of forms) {
		clear();
		assert.equal(await guardCommand(form, base, { env: lane() }), "GUARD SAYS NO", form);
		assert.deepEqual(runs(), [{ args: ["--as=bg-guard", "pi"], stdin: { command: form, cwd: base } }], form);
	}

	// A form the guard allows (the lane's record grants it) runs.
	writeFileSync(loomux, guard(`printf '%s\\n' '{"block":false}'`), { mode: 0o755 });
	clear();
	assert.equal(await guardCommand("git push --force", base, { env: lane() }), undefined);
	assert.equal(runs().length, 1);

	// Nothing is spawned for a root session, a command with neither git nor `&`, or the user's switch.
	writeFileSync(loomux, guard(blockAnswer), { mode: 0o755 });
	clear();
	for (const form of forms) assert.equal(await guardCommand(form, base, { env: rootEnv }), undefined, `root ${form}`);
	assert.equal(await guardCommand("ls -la && echo ok", base, { env: lane() }), "GUARD SAYS NO", "&& is a candidate");
	clear();
	assert.equal(await guardCommand("ls -la", base, { env: lane() }), undefined);
	assert.equal(await guardCommand("git reset --hard", base, { env: lane({ LOOMUX_BG_GUARD: "0" }) }), undefined);
	assert.deepEqual(runs(), []);

	// It fails closed in a lane: no binary, a non-zero exit, no answer, a malformed one, a block without a reason, a
	// guard too slow.
	for (const [name, answer] of [
		["exit 2", `printf '%s\\n' '{"block":false}'; exit 2`],
		["silent", "true"],
		["malformed", "printf 'DENY\\n'"],
		["no block key", `printf '%s\\n' '{"reason":"x"}'`],
		["no reason", `printf '%s\\n' '{"block":true}'`],
	]) {
		writeFileSync(loomux, guard(answer), { mode: 0o755 });
		const reason = await guardCommand("git reset --hard", base, { env: lane() });
		assert.match(reason ?? "", /lane guard .* refuses this call/, name);
	}
	writeFileSync(loomux, guard("exec sleep 5"), { mode: 0o755 });
	assert.match(await guardCommand("git reset --hard", base, { env: lane(), timeoutMs: 300 }) ?? "", /timed out/);
	rmSync(loomux);
	assert.match(await guardCommand("git reset --hard", base, { env: lane() }) ?? "", /is not installed/);
	assert.equal(await guardCommand("ls", base, { env: lane() }), undefined, "no candidate: no guard needed");

	// The extension registers only tool_call, judges bash and job_run calls only, and blocks with the guard's reason.
	writeFileSync(loomux, guard(blockAnswer), { mode: 0o755 });
	const handlers = new Map();
	register({ on: (event, handler) => handlers.set(event, handler) });
	assert.deepEqual([...handlers.keys()], ["tool_call"]);
	const saved = { ...process.env };
	try {
		for (const key of Object.keys(process.env)) if (key.startsWith("LOOMATIC_LANE") || key === "LOOMUX_BG_GUARD") {
			delete process.env[key];
		}
		process.env.HOME = home;
		clear();
		assert.equal(await handlers.get("tool_call")({ toolName: BASH_TOOL, input: { command: "git reset --hard" } },
			{ cwd: base }), undefined, "a root is not judged");
		process.env.LOOMATIC_LANE = "lane-a";
		assert.deepEqual(await handlers.get("tool_call")({ toolName: BASH_TOOL, input: { command: "git clean -f" } },
			{ cwd: base }), { block: true, reason: "GUARD SAYS NO" });
		assert.equal(await handlers.get("tool_call")({ toolName: "read", input: { path: "git" } }, { cwd: base }),
			undefined, "another tool");
		const unread = await handlers.get("tool_call")({ toolName: BASH_TOOL, input: {} }, { cwd: base });
		assert.equal(unread.block, true, "a bash call without a command is refused in a lane");
		assert.match(unread.reason, /could not read the call and refuses this call/, "the unread call's own wording");
		assert.equal(runs().length, 1);
		// #478 review: job_run's command (a string or an argv) is judged too.
		clear();
		assert.deepEqual(await handlers.get("tool_call")({ toolName: JOB_TOOL,
			input: { name: "clean", command: "git clean -fdx" } }, { cwd: base }), { block: true, reason: "GUARD SAYS NO" });
		assert.deepEqual(await handlers.get("tool_call")({ toolName: JOB_TOOL,
			input: { name: "srv", command: ["sh", "-c", "npm run dev &"] } }, { cwd: base }),
			{ block: true, reason: "GUARD SAYS NO" });
		assert.deepEqual(runs().map((run) => run.stdin.command), ["git clean -fdx", "'sh' '-c' 'npm run dev &'"]);
		assert.equal((await handlers.get("tool_call")({ toolName: JOB_TOOL, input: { name: "x", command: 7 } },
			{ cwd: base })).block, true, "a job_run without a readable command is refused in a lane");
	} finally {
		for (const key of Object.keys(process.env)) if (!(key in saved)) delete process.env[key];
		Object.assign(process.env, saved);
	}
	console.log("pi lane guard: ok");
} finally {
	rmSync(base, { recursive: true, force: true });
}
