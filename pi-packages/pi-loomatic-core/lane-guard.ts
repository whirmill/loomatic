/**
 * Lane guard for Pi (#478, docs/pi-harness.md): in a delegated lane, a bash or job_run command that names git or holds an `&` is
 * handed to the mux component's guard (`~/.local/bin/loomux --as=bg-guard pi`, the one the Claude Code, Codex and
 * Antigravity hooks run), which refuses a backgrounding `&` and a destructive git form the lane's record does not
 * grant; the call is blocked with its reason. It fails closed in a lane: without the binary, or when the guard cannot
 * start, exits non-zero, times out or answers anything but {"block": false} or {"block": true, "reason": "..."}, the
 * call is blocked. A root session (no lane marker), or LOOMUX_BG_GUARD=0, is never judged and spawns nothing.
 */
import { spawn } from "node:child_process";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";
import { inLane, loomuxPath, usableExecutable } from "./root-notify.ts";

/** Pi's shell tool. */
export const BASH_TOOL = "bash";
/** loomatic-core's job tool: its command (a string run by sh -c, or an argv) runs as a loomux-job (#478 review). */
export const JOB_TOOL = "job_run";

/** A shell word quoted for sh (an argv joined back into a command line). */
function shellQuote(word: string): string {
	return `'${word.replace(/'/g, `'\\''`)}'`;
}

/** The shell command a bash or job_run call runs; null when it names none it can read (a lane refuses it). */
export function callCommand(toolName: string, input: unknown): string | null {
	const command = (input as { command?: unknown } | undefined)?.command;
	if (typeof command === "string") return command;
	if (toolName === JOB_TOOL && Array.isArray(command) && command.length > 0 &&
		command.every((word) => typeof word === "string")) {
		return command.map(shellQuote).join(" ");
	}
	return null;
}
/** A command the guard may refuse: one naming git or holding an `&` (the hooks' prefilter, laneCandidates). */
const CANDIDATE = /git|&/;
/** Below the hooks' 10 s timeout. */
const TIMEOUT_MS = 8_000;

export interface GuardOptions {
	env?: NodeJS.ProcessEnv;
	loomux?: string;
	timeoutMs?: number;
}

/** Whether this session is a delegated lane for the guard: inLane, or LOOMATIC_LANE_GENERATION (the hooks' LaneMarked). */
export function laneMarked(env: NodeJS.ProcessEnv): boolean {
	return inLane(env) || Boolean(env.LOOMATIC_LANE_GENERATION);
}

/** The refusal when the guard cannot answer: it fails closed in a lane. */
export function guardFailed(loomux: string, why: string): string {
	return `In a lane, the lane guard (${loomux}) ${why} and refuses git and \`&\` commands: run ` +
		"`installer/sync install --yes --components mux` on this machine, or ask your coordinator.";
}

/** The reason to block command, undefined to let it run. */
export function guardCommand(command: string, cwd: string, options: GuardOptions = {}): Promise<string | undefined> {
	const env = options.env ?? process.env;
	if (env.LOOMUX_BG_GUARD === "0" || !laneMarked(env) || !CANDIDATE.test(command)) return Promise.resolve(undefined);
	const loomux = options.loomux ?? loomuxPath(env);
	if (!usableExecutable(loomux)) return Promise.resolve(guardFailed(loomux, "is not installed"));
	return new Promise((resolve) => {
		let settled = false;
		let out = "";
		const finish = (reason: string | undefined) => {
			if (settled) return;
			settled = true;
			clearTimeout(timer);
			resolve(reason);
		};
		const timer = setTimeout(() => {
			child?.kill("SIGKILL");
			finish(guardFailed(loomux, "timed out"));
		}, options.timeoutMs ?? TIMEOUT_MS);
		let child: ReturnType<typeof spawn> | undefined;
		try {
			child = spawn(loomux, ["--as=bg-guard", "pi"], { stdio: ["pipe", "pipe", "ignore"], env });
		} catch {
			finish(guardFailed(loomux, "could not start"));
			return;
		}
		child.stdout?.on("data", (chunk) => {
			out += chunk;
		});
		child.on("error", () => finish(guardFailed(loomux, "could not start")));
		child.on("close", (code) => {
			let answer: { block?: unknown; reason?: unknown } | undefined;
			try {
				answer = JSON.parse(out.trim());
			} catch {
				answer = undefined;
			}
			if (code !== 0 || !answer || typeof answer !== "object" || typeof answer.block !== "boolean") {
				finish(guardFailed(loomux, "gave no answer"));
			} else if (!answer.block) {
				finish(undefined);
			} else {
				finish(typeof answer.reason === "string" && answer.reason ? answer.reason :
					guardFailed(loomux, "refused without a reason"));
			}
		});
		child.stdin?.on("error", () => {
			// EPIPE when the guard exited before reading: its exit decides
		});
		child.stdin?.end(JSON.stringify({ command, cwd }));
	});
}

export default function (pi: ExtensionAPI) {
	pi.on("tool_call", async (event, ctx) => {
		if (event.toolName !== BASH_TOOL && event.toolName !== JOB_TOOL) return;
		const env = process.env;
		if (env.LOOMUX_BG_GUARD === "0" || !laneMarked(env)) return;
		const command = callCommand(event.toolName, event.input);
		if (command === null) {
			return { block: true, reason: guardFailed(loomuxPath(env), "could not read the call") };
		}
		const reason = await guardCommand(command, ctx.cwd);
		if (reason) return { block: true, reason };
	});
}
