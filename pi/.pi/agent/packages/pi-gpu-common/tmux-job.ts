/**
 * The tmux job runner shared by the opt-in GPU kits (pi-azure, pi-vast, pi-colab): a launcher command runs in a
 * fresh tmux server, its output goes to a private log, a JSON record lets a later Pi reattach, and a widget follows
 * it until the launcher's exit marker. Not a Pi package (no pi.extensions): each kit imports it by relative path.
 * Zero npm dependencies; no network, launcher or tmux call at import.
 */
import { execFile } from "node:child_process";
import { existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { homedir } from "node:os";
import { promisify } from "node:util";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";

export const exec = promisify(execFile);
export const HOME = homedir();
export const ENV = { ...process.env, PATH: `${HOME}/.local/bin:${process.env.PATH ?? ""}` };
export type Job = { session: string; command: string; args: string[]; served?: string };

export function text(path: string): string {
	try { return readFileSync(path, "utf8").trim(); } catch { return ""; }
}
export const quote = (s: string) => `'${s.replaceAll("'", "'\\''")}'`;

/** The subcommands for a bare prefix, else `args(prefix)`; Pi's completion items, filtered by the prefix. */
export function complete(prefix: string, subs: string[], args: (p: string) => string[]) {
	const p = prefix.trimStart();
	const items = p.includes(" ") ? args(p) : subs;
	return items.filter(item => item.startsWith(p)).map(value => ({ value, label: value }));
}

/** Runs a launcher subcommand; on failure throws its last lines (the launchers never print credentials), else `fallback`. */
export async function runTail(cli: string, args: string[], fallback: string, timeout = 180_000): Promise<string> {
	try {
		const out = await exec(cli, args, { env: ENV, timeout });
		return `${out.stdout}\n${out.stderr}`.trim();
	} catch (error: any) {
		const tail = `${error.stdout ?? ""}\n${error.stderr ?? ""}`.trim().split("\n").slice(-12).join("\n");
		throw new Error(tail || fallback);
	}
}

/** Matches the `[marker] exit <rc>` line the job's shell appends to its log (rc: a regex fragment). */
const exitLine = (marker: string, rc: string) => new RegExp(`^\\[${marker.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}\\] exit ${rc}$`, "m");

/** The log's last 12 lines without the exit marker: the summary a job such as a bench leaves. */
export function summary(log: string, marker: string): string {
	const exit = exitLine(marker, "\\d+");
	return log.split("\n").filter(line => !exit.test(line)).slice(-12).join("\n");
}

export type JobSpec = {
	/** The command, widget key and model provider: "azure", "vast", "colab". */
	name: string;
	cli: string;
	/** The exit marker's tag: the job's shell appends `[marker] exit <rc>` to the log. */
	marker: string;
	state: string;
	log: string;
	job: string;
	/** A new session is `${prefix}-${pid}-${ms}`; a recorded one must match `session`. */
	prefix: string;
	session: RegExp;
	/** The busy notice when a job is still running. */
	busy: string;
	/** Shell run before the launcher (after umask), e.g. exports naming the session. */
	setup?: (session: string) => string;
	/** Starts the detached tmux server (default: tmux with a 30 s timeout, its own error). */
	spawn?: (args: string[]) => Promise<unknown>;
	/** The notice when the job ends; its level is info on success, else warning. */
	notice: (info: Job, ok: boolean, log: string) => string;
	/** The model id a successful start in this session switches to, if any. */
	model: (info: Job) => string | undefined;
};

/** One kit's job state; create it once per module so a reloaded extension stops the previous poller. */
export function tmuxJob(spec: JobSpec) {
	let timer: ReturnType<typeof setInterval> | undefined;
	let generation = 0;
	function job(): Job | undefined {
		try {
			const info = JSON.parse(text(spec.job));
			if (spec.session.test(info.session)) return info;
		} catch { /* no job */ }
	}
	async function active(info: Job): Promise<boolean | undefined> {
		try { await exec("tmux", ["-L", info.session, "has-session", "-t", `=${info.session}`], { env: ENV, timeout: 10_000 }); return true; }
		catch (error: any) {
			return error.code === 1 && /no server running|can't find session|No such file/.test(error.stderr ?? "") ? false : undefined;
		}
	}
	/** The log's last lines, for `/<name> log`. */
	const recent = (lines = 30) => text(spec.log).split("\n").slice(-lines).join("\n");

	function attach(pi: ExtensionAPI) {
		function clear(ctx: any) {
			generation++;
			if (timer) clearInterval(timer);
			timer = undefined;
			ctx.ui.setWidget(spec.name, undefined);
		}
		// Only an explicit start switches the model on success; a job reattached after a Pi restart may no longer describe the live instance.
		function follow(ctx: any, switchOnSuccess = false) {
			clear(ctx);
			const currentGeneration = generation;
			let busy = false;
			const tick = async () => {
				if (busy) return;
				busy = true;
				try {
					const info = job();
					if (!info) return clear(ctx);
					ctx.ui.setWidget(spec.name, [`${spec.name} ${info.args.join(" ")}`, ...text(spec.log).split("\n").slice(-7)]);
					const running = await active(info);
					if (currentGeneration !== generation || running !== false) return;
					clear(ctx);
					rmSync(spec.job, { force: true });
					const log = text(spec.log);
					const ok = exitLine(spec.marker, "0").test(log);
					ctx.ui.notify(spec.notice(info, ok, log), ok ? "info" : "warning");
					const id = switchOnSuccess && ok ? spec.model(info) : undefined;
					if (id) {
						const model = ctx.modelRegistry.find(spec.name, id);
						if (model) await pi.setModel(model);
					}
				} finally { busy = false; }
			};
			timer = setInterval(() => void tick(), 1500);
			void tick();
		}
		async function start(args: string[], ctx: any, served?: string) {
			const previous = job();
			if (previous && (await active(previous)) !== false) return ctx.ui.notify(spec.busy, "warning");
			mkdirSync(spec.state, { recursive: true, mode: 0o700 });
			const session = `${spec.prefix}-${process.pid}-${Date.now()}`;
			const shell = `umask 077; ${spec.setup?.(session) ?? ""}${[spec.cli, ...args].map(quote).join(" ")} >${quote(spec.log)} 2>&1; rc=$?; echo "[${spec.marker}] exit $rc" >>${quote(spec.log)}`;
			// A fresh, config-free tmux server: closing Pi does not stop the job, and nothing stale is inherited
			// (the human's pre-existing tmux server never lends its environment).
			const tmux = ["-L", session, "-f", "/dev/null", "new-session", "-d", "-s", session, "bash", "-c", shell];
			await (spec.spawn ? spec.spawn(tmux) : exec("tmux", tmux, { env: ENV, timeout: 30_000 }));
			writeFileSync(spec.job, JSON.stringify({ session, command: args[0], args, served }), { mode: 0o600 });
			follow(ctx, true);
		}
		/** Kills the recorded job's tmux session, if any, and forgets it. */
		async function stop(ctx: any) {
			const info = job();
			clear(ctx);
			if (info && (await active(info)) !== false) {
				try { await exec("tmux", ["-L", info.session, "kill-session", "-t", `=${info.session}`], { env: ENV, timeout: 10_000 }); }
				catch { /* the launcher's own state still drives down */ }
			}
			rmSync(spec.job, { force: true });
		}
		// Reattach only a recorded local job; never call the provider implicitly.
		pi.on("session_start", async (_event, ctx) => { if (existsSync(spec.job)) follow(ctx); });
		pi.on("session_shutdown", async (_event, ctx) => clear(ctx));
		return { clear, follow, start, stop };
	}
	return { job, active, recent, attach };
}
