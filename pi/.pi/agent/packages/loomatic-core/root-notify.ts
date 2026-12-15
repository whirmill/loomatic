/**
 * Root notifier for Pi (docs/notify.md): forward a root session's question to ntfy.
 *
 * When the question tool (ask_user_question, @juicesharp/rpiv-ask-user-question) is called, this bridge hands its
 * arguments to the mux component's ~/.local/lib/mux/mux_notify.py (`hook pi`), the notifier the Claude Code,
 * Codex and Antigravity hooks share: it keeps the questions and options only, and a detached sender posts them
 * to the machine-local ntfy server. Nothing happens in a delegated lane (inLane), without the
 * notifier installed, or until `mux notify on` writes `enabled = true` to notify.toml (checked here before any
 * spawn). The spawn is detached and unawaited: the question opens at once, and a notifier failure never reaches
 * the session (the notifier logs it once in its own state directory). The notifier runs on the Python the Loomatic
 * bootstrap recorded (defaultPython: mux_notify.py needs 3.11+), never a python3 on PATH that may be too old; without
 * a usable one nothing is sent.
 */
import { spawn } from "node:child_process";
import { accessSync, constants, existsSync, readFileSync, statSync } from "node:fs";
import { homedir } from "node:os";
import { join } from "node:path";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";

/** The interpreter the Loomatic bootstrap records for every managed hook: scripts/harness_config.py's HOOK_PYTHON. */
const PYTHON_REL = ".local/lib/loomatic/python3";

/** The recorded interpreter. */
export function defaultPython(env: NodeJS.ProcessEnv): string {
	return join(env.HOME || homedir(), PYTHON_REL);
}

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

/** Whether this session is a delegated lane: LOOMATIC_LANE set (lane start exports it before the harness runs),
 * LOOMATIC_LANE_SHIMS (a lane started before the guard's retirement, #167), or a lane started before the rename to
 * Loomatic (any non-empty DOTFILES_LANE*). */
export function inLane(env: NodeJS.ProcessEnv): boolean {
	if (env.LOOMATIC_LANE || env.LOOMATIC_LANE_SHIMS) return true;
	return Object.entries(env).some(([key, value]) =>
		Boolean(value) && (key === "DOTFILES_LANE" || key.startsWith("DOTFILES_LANE_")));
}

export const QUESTION_TOOL = "ask_user_question";
const NOTIFIER_REL = ".local/lib/mux/mux_notify.py";
/** Keep in step with NOTIFY_ON in scripts/harness_config.py. */
export const ENABLED = /^[ \t]*enabled[ \t]*=[ \t]*true/m;

export interface NotifyOptions {
	env?: NodeJS.ProcessEnv;
	python?: string;
	notifier?: string;
}

function home(env: NodeJS.ProcessEnv): string {
	return env.HOME || homedir();
}

export function notifierPath(env: NodeJS.ProcessEnv): string {
	return join(home(env), NOTIFIER_REL);
}

export function configPath(env: NodeJS.ProcessEnv): string {
	return join(env.XDG_CONFIG_HOME || join(home(env), ".config"), "mux", "notify.toml");
}

/** Whether this session may notify now: a root (no lane: inLane), the notifier installed, switched on. */
export function shouldNotify(env: NodeJS.ProcessEnv, notifier = notifierPath(env)): boolean {
	if (inLane(env)) return false;
	if (!existsSync(notifier)) return false;
	try {
		return ENABLED.test(readFileSync(configPath(env), "utf8"));
	} catch {
		return false;
	}
}

/** Hand a question to the notifier and return at once; true when a notifier was started. */
export function notifyQuestion(input: unknown, cwd: string, options: NotifyOptions = {}): boolean {
	const env = options.env ?? process.env;
	const notifier = options.notifier ?? notifierPath(env);
	if (!shouldNotify(env, notifier)) return false;
	const python = options.python ?? defaultPython(env);
	if (!usablePython(python)) return false;
	try {
		const child = spawn(python, [notifier, "hook", "pi"], {
			stdio: ["pipe", "ignore", "ignore"],
			env,
			detached: true,
		});
		child.on("error", () => {
			// the interpreter could not start: nothing to send, nothing to show
		});
		child.stdin?.on("error", () => {
			// EPIPE when the notifier exited before reading
		});
		child.stdin?.end(JSON.stringify({ input, cwd }));
		child.unref();
		return true;
	} catch {
		return false;
	}
}

export default function (pi: ExtensionAPI) {
	pi.on("tool_call", async (event, ctx) => {
		if (event.toolName !== QUESTION_TOOL) return;
		notifyQuestion(event.input, ctx.cwd);
	});
}
