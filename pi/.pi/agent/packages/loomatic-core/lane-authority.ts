/**
 * Lane authority for Pi: inside a delegated lane, refuse bash commands the brief did not grant; in every
 * session, a lane or a coordinator, refuse backgrounding `&`.
 *
 * `lane start --allow cap,...` sets LOOMATIC_LANE and LOOMATIC_LANE_ALLOW in the lane's
 * pane. The policy lives in the mux component's ~/.local/lib/mux/lane_authority.py, shared
 * with the Claude Code, Codex and Antigravity hooks: before spawning python3 asynchronously,
 * this bridge applies the two-tier prefilter (keywords
 * `*push*|*send-pack*|*merge*|*accept*|*forge*task*|*kubectl*|*helm*` plus the backgrounding `&` candidate regex
 * skipping `&&`, `2>&1`, `>&`, `<&`, `&>`, `|&`, `;&`) so safe bash calls return at once
 * without blocking Pi's event loop, and blocks refused calls with the guard's reason
 * (background `&`, gh pr merge, forge-task ready/finish, git push to a non-owning remote
 * or default branch, kubectl/helm on a production context). Outside a lane (a coordinator: inLane false) only the backgrounding `&` candidate regex applies and the guard checks that rule alone (no capability
 * checks). The guard runs on the Python the Loomatic bootstrap recorded (~/.local/lib/loomatic/python3), never a
 * python3 on PATH that may be too old, and isolated (GUARD_FLAGS: python -I, as the hook commands run it), so no
 * inherited PYTHONPATH, PYTHONPYCACHEPREFIX or user site can run code or redirect its bytecode before it decides.
 * Fail closed inside a lane (principle 6): a command the prefilter sends to the guard is refused, with one line
 * naming the cause and the fix, when the guard is not installed, its interpreter is unusable, or the guard cannot
 * start, crashes, times out, exits non-zero or answers anything but exactly {block: boolean, reason: string}
 * (isGuardReply), and a bash call naming no command is refused too; a coordinator is then allowed (never locked out
 * of its bash tool). Friction against mistakes, not a security boundary (see
 * mux/lib/lane_authority.py for accepted prefilter gaps). Never exits 69.
 */
import { spawn } from "node:child_process";
import { accessSync, constants, existsSync, statSync } from "node:fs";
import { homedir } from "node:os";
import { dirname, isAbsolute, join } from "node:path";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";

const GUARD_REL = ".local/lib/mux/lane_authority.py";
/** The interpreter the Loomatic bootstrap records for every managed hook: scripts/harness_config.py's HOOK_PYTHON. */
const PYTHON_REL = ".local/lib/loomatic/python3";
/** The guard's interpreter flags: scripts/harness_config.py's GUARD_ISOLATED (issue #118). */
const GUARD_FLAGS = ["-I"];
/** Above the guard's own deadline (lane_auth/cli.py GUARD_DEADLINE_S, 12 s), as the sh hooks' 15 s timeout. */
const DEFAULT_TIMEOUT_MS = 15_000;

function defaultGuard(env: NodeJS.ProcessEnv): string {
	return join(env.HOME || homedir(), GUARD_REL);
}

/** The recorded interpreter (the refusal names it when it is unusable). */
export function defaultPython(env: NodeJS.ProcessEnv): string {
	return join(env.HOME || homedir(), PYTHON_REL);
}

/** The refusal when the recorded interpreter is missing: scripts/harness_config.py's hook_python_missing, in substance. */
export function pythonMissing(python: string): string {
	return `Loomatic: no Python 3.11+ recorded at ${python} (the interpreter of the managed hooks): rerun ` +
		"python3 scripts/bootstrap.py install --yes --skip-dependency-install from the Loomatic checkout with " +
		`Python 3.11+ to record it, or restore the link alone: mkdir -p ${dirname(python)} && ln -sfn ` +
		`<absolute path of a Python 3.11+> ${python}`;
}

/** The refusal when the guard itself cannot decide: scripts/harness_config.py's lane_guard_problem, in substance. */
export function guardProblem(guard: string, cause: string): string {
	return `Loomatic: the lane authority guard (${guard}) ${cause}, so this lane refuses the command it would check ` +
		"(fail closed). Rerun python3 scripts/bootstrap.py install --yes --skip-dependency-install from the Loomatic " +
		"checkout to reinstall it (mux component), or ask the coordinator to run the step.";
}

export const GUARD_ABSENT = "is not installed";
export const GUARD_FAILED = "failed, timed out or gave no valid answer";

/** An executable regular file (the sh hooks' `[ -f ] && [ -x ]`): a directory or a file without x is unusable. */
export function usablePython(python: string): boolean {
	try {
		if (!statSync(python).isFile()) return false;
		accessSync(python, constants.X_OK);
		return true;
	} catch {
		return false;
	}
}

/** Keyword prefilter: keep in step with scripts/harness_config.py and mux/lib/lane_authority.py
 * (`push` also holds `http-push`; `send-pack` pushes without a pre-push hook; `accept` is glab's `mr accept`). */
export const LANE_PREFILTER = /push|send-pack|merge|accept|forge[\s\S]*task|kubectl|helm/;
/** Forge API calls (gh api, glab api, by any path to the program), which may delete or rewrite a ref without any
 * keyword above: scripts/harness_config.py LANE_API_PREFILTER_CASE. */
export const LANE_API_PREFILTER = /gh[\s\S]*api|glab[\s\S]*api/;
/** Background `&` candidate prefilter: skips `&&`, `2>&1`, `>&`, `<&`, `&>`, `|&`, `;&` without spawning python3. */
export const BG_AMPERSAND_PREFILTER = /(^|[^&><|;])&([^&>]|$)/;

/** Whether the guard must read the command: inside a lane, a capability keyword or a backgrounding `&` candidate;
 * for a coordinator (`lane` false), only the `&` candidate. */
export function matchesPrefilter(command: string, lane = true): boolean {
	return (lane && (LANE_PREFILTER.test(command) || LANE_API_PREFILTER.test(command))) ||
		(command.includes("&") && BG_AMPERSAND_PREFILTER.test(command));
}

export interface LaneRefusalOptions {
	guard?: string;
	env?: NodeJS.ProcessEnv;
	python?: string;
	timeoutMs?: number;
}

/** Inside a delegated lane, as the guard (lane_auth/lanes.py in_lane) counts one: LOOMATIC_LANE set, the lane's
 * shims named (LOOMATIC_LANE_SHIMS: an unnamed lane, or one whose LOOMATIC_LANE was unset), or a variable of a lane
 * started before the rename (DOTFILES_LANE, DOTFILES_LANE_*). Such a lane holds no capability and fails closed; it
 * is never a coordinator (system review carbon-b F13). */
export function inLane(env: NodeJS.ProcessEnv): boolean {
	if (env.LOOMATIC_LANE || env.LOOMATIC_LANE_SHIMS) return true;
	return Object.entries(env).some(([key, value]) =>
		Boolean(value) && (key === "DOTFILES_LANE" || key.startsWith("DOTFILES_LANE_")));
}

/** The guard's `pi` reply exactly as lane_auth/cli.py prints it: an object holding `block` (a boolean) and `reason`
 * (a string) and nothing else. Any other reply, `{"block": false}` included, is no decision (fail closed in a lane). */
export function isGuardReply(reply: unknown): reply is { block: boolean; reason: string } {
	if (typeof reply !== "object" || reply === null || Array.isArray(reply)) return false;
	const keys = Object.keys(reply).sort();
	const { block, reason } = reply as { block?: unknown; reason?: unknown };
	return keys.length === 2 && keys[0] === "block" && keys[1] === "reason" && typeof block === "boolean" &&
		typeof reason === "string";
}

/** The cause a lane refuses a bash tool call with when it names no command (the guard's "found no command"). */
export const NO_COMMAND = "found no command in Pi's bash tool call (a missing, renamed, non-string or empty `command`)";

export async function laneRefusal(
	command: string,
	cwd: string,
	guardOrOptions?: string | LaneRefusalOptions,
): Promise<string | undefined> {
	const options: LaneRefusalOptions =
		typeof guardOrOptions === "string" ? { guard: guardOrOptions } : (guardOrOptions ?? {});
	const env = options.env ?? process.env;
	const guard = options.guard ?? defaultGuard(env);
	const python = options.python ?? defaultPython(env);
	const timeoutMs = options.timeoutMs ?? DEFAULT_TIMEOUT_MS;

	const lane = inLane(env);
	if (!matchesPrefilter(command, lane)) return undefined;
	// Fail closed inside a lane only: a coordinator is never locked out of its bash tool.
	const failed = lane ? guardProblem(guard, GUARD_FAILED) : undefined;
	if (!existsSync(guard)) return lane ? guardProblem(guard, GUARD_ABSENT) : undefined;
	if (isAbsolute(python) && !usablePython(python)) return lane ? pythonMissing(python) : undefined;

	return await new Promise<string | undefined>((resolve) => {
		let settled = false;
		let stdout = "";
		const finish = (reason: string | undefined) => {
			if (settled) return;
			settled = true;
			clearTimeout(timer);
			resolve(reason);
		};

		let child: ReturnType<typeof spawn>;
		try {
			child = spawn(python, [...GUARD_FLAGS, guard, "pi"], {
				stdio: ["pipe", "pipe", "ignore"],
				env,
			});
		} catch {
			resolve(failed);
			return;
		}

		const timer = setTimeout(() => {
			try {
				child.kill("SIGTERM");
			} catch {
				// ignore kill errors
			}
			finish(failed);
		}, timeoutMs);
		timer.unref?.();

		child.stdout?.setEncoding("utf8");
		child.stdout?.on("data", (chunk: string) => {
			stdout += chunk;
		});
		child.on("error", () => finish(failed));
		child.on("close", (code, signal) => {
			if (code !== 0 || signal !== null || !stdout) {
				finish(failed);
				return;
			}
			let reply: unknown;
			try {
				reply = JSON.parse(stdout);
			} catch {
				finish(failed);
				return;
			}
			if (!isGuardReply(reply)) {
				finish(failed);
				return;
			}
			finish(reply.block ? reply.reason || "Refused by the lane authority guard." : undefined);
		});
		child.stdin?.on("error", () => {
			// Ignore EPIPE if the guard exited before reading stdin.
		});
		child.stdin?.end(JSON.stringify({ command, cwd }));
	});
}

export default function (pi: ExtensionAPI) {
	pi.on("tool_call", async (event, ctx) => {
		if (event.toolName !== "bash") return;
		const command = typeof event.input?.command === "string" ? event.input.command : "";
		// Fail closed inside a lane: a bash call whose `command` is missing, renamed, not a string or empty never
		// reaches the guard, so it is refused (as the guard refuses a payload naming no command); a coordinator is
		// not affected.
		if (!command) {
			if (!inLane(process.env)) return;
			return { block: true, reason: guardProblem(defaultGuard(process.env), NO_COMMAND) };
		}
		const reason = await laneRefusal(command, ctx.cwd);
		if (reason) return { block: true, reason };
	});
}
