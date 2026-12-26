/**
 * Root notifier for Pi (docs/notify.md): forward a root session's question to ntfy.
 *
 * When the question tool (ask_user_question, @juicesharp/rpiv-ask-user-question) is called, this bridge hands its
 * arguments to the mux component's notifier (`~/.local/bin/loomux --as=loomux-notify hook pi`), the one the Claude
 * Code, Codex and Antigravity hooks share: it keeps the questions and options only, and a detached sender posts them
 * to the machine-local ntfy server. Nothing happens in a delegated lane (inLane) but an owner-facing one (ownerFacing,
 * #490) or an advisor one (advisor, #545), without the notifier installed, or until `loomux notify on` writes `enabled = true` to loomux's notify.toml (checked here before any spawn). The spawn is detached and unawaited: the question opens at once,
 * and a notifier failure never reaches the session (the notifier logs it once in its own state directory). Without
 * the loomux binary nothing is sent (#311: no former Python notifier).
 */
import { spawn } from "node:child_process";
import { accessSync, constants, readFileSync, statSync } from "node:fs";
import { homedir } from "node:os";
import { join } from "node:path";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";

/** An executable regular file (the sh hooks' `[ -f ] && [ -x ]`): a directory or a file without x is unusable. */
export function usableExecutable(path: string): boolean {
	try {
		if (!statSync(path).isFile()) return false;
		accessSync(path, constants.X_OK);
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

/** Whether this lane answers to the owner in its own pane (#490): lane start sets LOOMATIC_LANE_REPORTS_TO=user for
 * `--owner-facing` only. The notifier then checks the lane's record, and stays silent when it does not say so. */
export function ownerFacing(env: NodeJS.ProcessEnv): boolean {
	return Boolean(env.LOOMATIC_LANE) && env.LOOMATIC_LANE_REPORTS_TO === "user";
}

/** Whether this lane is an advisor, whose questions go to the owner though it answers to its coordinator (#545): lane
 * start sets LOOMATIC_LANE_NOTIFY=owner for class advise only. The notifier then checks the lane's record, as for
 * ownerFacing. */
export function advisor(env: NodeJS.ProcessEnv): boolean {
	return Boolean(env.LOOMATIC_LANE) && env.LOOMATIC_LANE_NOTIFY === "owner";
}

export const QUESTION_TOOL = "ask_user_question";
/** The loomux binary (mux component); its notifier entry is `--as=loomux-notify`. */
const LOOMUX_REL = ".local/bin/loomux";
/** Keep in step with NotifyOn in tools/installer/internal/hconfig. */
export const ENABLED = /^[ \t]*enabled[ \t]*=[ \t]*true/m;

export interface NotifyOptions {
	env?: NodeJS.ProcessEnv;
	loomux?: string;
}

function home(env: NodeJS.ProcessEnv): string {
	return env.HOME || homedir();
}

/** The loomux binary's path. */
export function loomuxPath(env: NodeJS.ProcessEnv): string {
	return join(home(env), LOOMUX_REL);
}

/** notify.toml: the loomux one (loomux's own rule; the former ~/.config/mux one, read until v0.2.0, is not). */
export function configPath(env: NodeJS.ProcessEnv): string {
	return join(env.XDG_CONFIG_HOME || join(home(env), ".config"), "loomux", "notify.toml");
}

/** Whether this session may notify now: a root (no lane: inLane), an owner-facing lane or an advisor lane, the loomux
 * binary installed, switched on. */
export function shouldNotify(env: NodeJS.ProcessEnv, loomux = loomuxPath(env)): boolean {
	if (inLane(env) && !ownerFacing(env) && !advisor(env)) return false;
	if (!usableExecutable(loomux)) return false;
	try {
		return ENABLED.test(readFileSync(configPath(env), "utf8"));
	} catch {
		return false;
	}
}

/** Hand a question to the notifier and return at once; true when a notifier was started. */
export function notifyQuestion(input: unknown, cwd: string, options: NotifyOptions = {}): boolean {
	const env = options.env ?? process.env;
	const loomux = options.loomux ?? loomuxPath(env);
	if (!shouldNotify(env, loomux)) return false;
	try {
		const child = spawn(loomux, ["--as=loomux-notify", "hook", "pi"], {
			stdio: ["pipe", "ignore", "ignore"],
			env,
			detached: true,
		});
		child.on("error", () => {
			// the notifier could not start: nothing to send, nothing to show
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
