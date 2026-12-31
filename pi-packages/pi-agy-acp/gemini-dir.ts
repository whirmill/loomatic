/**
 * The private `--gemini-dir` that `agy acp` runs on (#648): Antigravity's own login, never `~/.gemini`'s contract,
 * skills or hooks. Before each start of `agy acp` the package writes two files there, merged into what is already
 * there (agy may save its own keys and a user may add groups):
 * - `antigravity-cli/settings.json`: `useG1Credits: false` (no Google AI credits: principle 4);
 * - `config/hooks.json`: two PreToolUse groups this package owns, the root-only one (agy's native subagents, swarm and
 *   workflows always denied, as the antigravity component's `loomatic-root-only` group) and the lane guard (in a
 *   delegated lane, a `run_command` naming git or holding an `&` is judged by `loomux --as=bg-guard agy`, failing
 *   closed when that binary is missing or gives no answer; elsewhere `ask`, the normal permission flow).
 * A file it cannot read as a JSON object stops the start (fail closed): it is never overwritten.
 */
import { chmodSync, existsSync, mkdirSync, readFileSync, renameSync, writeFileSync } from "node:fs";
import { homedir } from "node:os";
import { dirname, join } from "node:path";

/** The settings file under the private dir (agy's app data dir, `antigravity-cli`, as in `~/.gemini`). */
export const SETTINGS_REL = join("antigravity-cli", "settings.json");
/** The hooks file under the private dir (agy reads `<gemini dir>/config/hooks.json`). */
export const HOOKS_REL = join("config", "hooks.json");
/** The hook groups this package owns (the antigravity component's names). */
export const ROOT_ONLY_GROUP = "loomatic-root-only";
export const LANE_GUARD_GROUP = "loomatic-lane-guard";
/** agy's native subagents, swarm and workflows, grouped and anchored (antigravitycfg.SubagentTools). */
export const SUBAGENT_TOOLS = "^(invoke_subagent|define_subagent|manage_subagents|send_message|" +
	"swarm|post_message|read_board|swarm_wait|run_workflow)$";
/** agy's shell tool (antigravitycfg.CommandTools). */
export const COMMAND_TOOLS = "^run_command$";
/** The root-only answer (antigravitycfg.Deny). */
export const DENY = `{"decision":"deny","reason":"Root-only harness: no native subagents. Delegate to a separate ` +
	`root session through Rex or Herdr (orchestration skill)."}`;
/** agy's neutral PreToolUse answer: the normal permission flow (hconfig.AgyPass). */
export const PASS = `{"decision":"ask"}`;

function home(env: NodeJS.ProcessEnv): string {
	return env.HOME || homedir();
}

/** The private dir: PI_AGY_ACP_GEMINI_DIR, else `${XDG_STATE_HOME:-~/.local/state}/pi-agy-acp/gemini`. */
export function geminiDir(env: NodeJS.ProcessEnv): string {
	if (env.PI_AGY_ACP_GEMINI_DIR) return env.PI_AGY_ACP_GEMINI_DIR;
	return join(env.XDG_STATE_HOME || join(home(env), ".local", "state"), "pi-agy-acp", "gemini");
}

/** The mux component's loomux (~/.local/bin/loomux). */
export function loomuxPath(env: NodeJS.ProcessEnv): string {
	return join(home(env), ".local", "bin", "loomux");
}

/** A word quoted for sh. */
export function shellQuote(word: string): string {
	return `'${word.replace(/'/g, `'\\''`)}'`;
}

/** The lane guard's denial when loomux cannot judge (it fails closed in a lane). */
export function laneDeny(loomux: string, why: string): string {
	return JSON.stringify({
		decision: "deny",
		reason: `In a lane, the lane guard (${loomux}) ${why} and refuses this call: run ` +
			"`installer/sync install --yes --components mux` on this machine, or ask your coordinator.",
	});
}

/** The lane guard's command (POSIX sh): outside a lane, or with LOOMUX_BG_GUARD=0, `ask`; in a lane, a payload that
 * names git or holds an `&` (raw or as the \u0026 escape) goes to `loomux --as=bg-guard agy`, whose answer is printed;
 * without the binary, or without an answer (it failed, was killed or printed nothing), a denial. Any other payload:
 * `ask`. It always exits 0 with a decision. As hconfig's laneGuardPart: loomux's own stderr reaches agy's (fd 3), and
 * only the shell's own messages (a killed child's job notice) are dropped. */
export function laneGuardCommand(loomux: string): string {
	const pass = `printf '%s\\n' ${shellQuote(PASS)}`;
	const bin = shellQuote(loomux);
	return `[ "\${LOOMUX_BG_GUARD:-}" != 0 ] && [ -n "\${LOOMATIC_LANE:-}\${LOOMATIC_LANE_GENERATION:-}" ] || ` +
		`{ ${pass}; exit 0; }; i=$(cat); case $i in *git*|*'&'*|*'\\u0026'*) ;; *) ${pass}; exit 0;; esac; ` +
		`if [ -f ${bin} ] && [ -x ${bin} ]; then o=$({ printf '%s\\n' "$i" | ${bin} --as=bg-guard agy 2>&3 3>&-; } 3>&2 2>/dev/null) && ` +
		`[ -n "$o" ] && { printf '%s\\n' "$o"; exit 0; }; printf '%s\\n' ${shellQuote(laneDeny(loomux, "gave no answer"))}; ` +
		`exit 0; fi; printf '%s\\n' ${shellQuote(laneDeny(loomux, "is not installed"))}; exit 0`;
}

/** The hook groups this package owns, in agy's hooks.json shape. */
export function managedHooks(env: NodeJS.ProcessEnv): Record<string, unknown> {
	const command = (text: string, timeout: number) => ({ type: "command", command: text, timeout });
	return {
		[ROOT_ONLY_GROUP]: {
			PreToolUse: [{ matcher: SUBAGENT_TOOLS, hooks: [command(`printf '%s\\n' ${shellQuote(DENY)}`, 5)] }],
		},
		[LANE_GUARD_GROUP]: {
			PreToolUse: [{ matcher: COMMAND_TOOLS, hooks: [command(laneGuardCommand(loomuxPath(env)), 10)] }],
		},
	};
}

/** A JSON object file's contents ({} when absent); throws on anything else (fail closed). */
function readObject(path: string): Record<string, unknown> {
	if (!existsSync(path)) return {};
	const value: unknown = JSON.parse(readFileSync(path, "utf8"));
	if (value === null || typeof value !== "object" || Array.isArray(value)) throw new Error("not a JSON object");
	return value as Record<string, unknown>;
}

/** Writes value to path (0600, through a temporary file) when its JSON differs from what is there. */
function writeObject(path: string, value: Record<string, unknown>, before: Record<string, unknown>): void {
	const text = `${JSON.stringify(value, null, 2)}\n`;
	if (existsSync(path) && JSON.stringify(before) === JSON.stringify(value)) return;
	mkdirSync(dirname(path), { recursive: true, mode: 0o700 });
	const temporary = `${path}.tmp-${process.pid}`;
	writeFileSync(temporary, text, { mode: 0o600 });
	renameSync(temporary, path);
}

/** Prepares the private dir (0700) and its two files; the dir. Throws, naming the file, on one it cannot read. */
export function prepareGeminiDir(env: NodeJS.ProcessEnv): string {
	const dir = geminiDir(env);
	mkdirSync(dir, { recursive: true, mode: 0o700 });
	chmodSync(dir, 0o700);
	const files: [string, (current: Record<string, unknown>) => Record<string, unknown>][] = [
		[join(dir, SETTINGS_REL), (current) => ({ ...current, useG1Credits: false })],
		[join(dir, HOOKS_REL), (current) => ({ ...current, ...managedHooks(env) })],
	];
	for (const [path, merge] of files) {
		let current: Record<string, unknown>;
		try {
			current = readObject(path);
		} catch (error) {
			throw new Error(`pi-agy-acp: ${path} is not a JSON object (${(error as Error).message}): fix or remove it; ` +
				"agy acp is not started without its guards and settings");
		}
		writeObject(path, merge(current), current);
	}
	return dir;
}
