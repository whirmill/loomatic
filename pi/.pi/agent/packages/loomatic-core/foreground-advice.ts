/**
 * Foreground advice for Pi (issue #75): warn-only, never blocks a bash call.
 *
 * The classifier is the mux component's ~/.local/lib/mux/foreground_advice.py, shared with the Claude Code and
 * Codex PreToolUse hooks. On a bash `tool_call` whose command holds one of the candidate words (PREFILTER, the
 * sh hooks' FOREGROUND_ADVICE_CASE in scripts/harness_config.py), it starts `foreground_advice.py pi` asynchronously
 * with `{"command": ...}` on stdin and returns nothing, so the classifier runs while the command runs. On that
 * call's `tool_result` it awaits the classifier (bounded by TIMEOUT_MS) and, when it advises, appends one text block
 * naming `mux-job run` and the job_wait tool to the result; `details` and the original blocks are kept. A blocked or
 * aborted call never reaches `tool_result`, so `tool_execution_end` drops its entry.
 *
 * Fail open: without the script, with an interpreter that cannot start, crashes, exits non-zero or outlives the
 * timeout, nothing is appended. The interpreter is the one the Loomatic bootstrap recorded
 * (~/.local/lib/loomatic/python3), else the python3 on PATH (the script needs only Python 3.9).
 */
import { spawn } from "node:child_process";
import { accessSync, constants, existsSync, statSync } from "node:fs";
import { homedir } from "node:os";
import { join } from "node:path";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";

const SCRIPT_REL = ".local/lib/mux/foreground_advice.py";
/** scripts/harness_config.py's HOOK_PYTHON. */
const PYTHON_REL = ".local/lib/loomatic/python3";
/** The sh hooks' timeout (5 s). */
const TIMEOUT_MS = 5_000;

/** Command words that can make the classifier advise; keep in step with scripts/harness_config.py
 * FOREGROUND_ADVICE_CASE. Anything else spawns nothing. */
export const PREFILTER =
	/docker|podman|ssh|scp|rsync|mosh|rex|brew|npm|pnpm|yarn|uv|pip|bootstrap|pytest|py\.test|check_all|curl|wget|clone/;

function home(env: NodeJS.ProcessEnv): string {
	return env.HOME || homedir();
}

function usable(python: string): boolean {
	try {
		if (!statSync(python).isFile()) return false;
		accessSync(python, constants.X_OK);
		return true;
	} catch {
		return false;
	}
}

/** The classifier's advice line for `command`, or undefined; never rejects. */
export function classify(command: string, env: NodeJS.ProcessEnv = process.env): Promise<string | undefined> {
	const script = join(home(env), SCRIPT_REL);
	if (!existsSync(script)) return Promise.resolve(undefined);
	const recorded = join(home(env), PYTHON_REL);
	const python = usable(recorded) ? recorded : "python3";
	return new Promise<string | undefined>((resolve) => {
		let settled = false;
		let stdout = "";
		let child: ReturnType<typeof spawn>;
		const finish = (advice: string | undefined) => {
			if (settled) return;
			settled = true;
			clearTimeout(timer);
			resolve(advice);
		};
		const timer = setTimeout(() => {
			try {
				child?.kill("SIGKILL");
			} catch {
				// ignore kill errors
			}
			finish(undefined);
		}, TIMEOUT_MS);
		timer.unref?.();
		try {
			child = spawn(python, ["-I", script, "pi"], { stdio: ["pipe", "pipe", "ignore"], env });
		} catch {
			finish(undefined);
			return;
		}
		child.stdout?.setEncoding("utf8");
		child.stdout?.on("data", (chunk: string) => {
			stdout += chunk;
		});
		child.on("error", () => finish(undefined));
		child.on("close", (code, signal) => {
			const line = stdout.trim();
			finish(code === 0 && signal === null && line ? line : undefined);
		});
		child.stdin?.on("error", () => {
			// Ignore EPIPE if the classifier exited before reading stdin.
		});
		child.stdin?.end(JSON.stringify({ command }));
	});
}

export default function (pi: ExtensionAPI) {
	const pending = new Map<string, Promise<string | undefined>>();

	pi.on("tool_call", (event) => {
		if (event.toolName !== "bash") return;
		const command = typeof event.input?.command === "string" ? event.input.command : "";
		if (!command.trim() || !PREFILTER.test(command)) return;
		pending.set(event.toolCallId, classify(command));
	});

	pi.on("tool_result", async (event) => {
		const advice = pending.get(event.toolCallId);
		if (!advice) return;
		pending.delete(event.toolCallId);
		const line = await advice;
		if (!line) return;
		return { content: [...(event.content ?? []), { type: "text", text: `\n[Loomatic] ${line}` }] };
	});

	pi.on("tool_execution_end", (event) => {
		pending.delete(event.toolCallId);
	});
}
