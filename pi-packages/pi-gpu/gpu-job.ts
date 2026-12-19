/**
 * The job runner of the opt-in GPU kits (pi-gpu's /gpu extension, one runner per installed provider): a launcher
 * command runs as a `loomux-job` (Rex or Herdr, docs/loomux.md) under one fixed name per kit, its output goes to the
 * kit's private log, a JSON record in the kit's state directory lets a later Pi reattach, and a widget follows it until
 * the launcher's exit marker or loomux-job's final state. Where only the former names are installed (a home the loomux
 * switchover, #310, has not reached), it runs mux-job and mux. Not an extension (pi-gpu's package.json does not list it): the
 * extension imports it by relative path; each provider's spec comes from the provider interface (loomgpu provider
 * describe).
 * Zero npm dependencies; no network, launcher or loomux call at import.
 */
import { execFile } from "node:child_process";
import { chmodSync, existsSync, mkdirSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { homedir } from "node:os";
import { promisify } from "node:util";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";

export const exec = promisify(execFile);
export const HOME = homedir();
export const ENV = { ...process.env, PATH: `${HOME}/.local/bin:${process.env.PATH ?? ""}` };
/** A kit's record: `job` is the loomux-job name, `run` this run's ID, `backend` the backend it was started on. */
export type Job = { run: string; job: string; backend: string; command: string; args: string[]; served?: string };

export function text(path: string): string {
	try { return readFileSync(path, "utf8").trim(); } catch { return ""; }
}
export const quote = (s: string) => `'${s.replaceAll("'", "'\\''")}'`;

/** Pi's completion items: ITEMS that start with the prefix. */
export function complete(prefix: string, items: string[]) {
	return items.filter(item => item.startsWith(prefix)).map(value => ({ value, label: value }));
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

/** loomux-job's job name rule (its job package's NAME): lowercase kebab, at most 28 characters. */
export const JOB_NAME = /^[a-z][a-z0-9-]{0,27}$/;
export const NO_BACKEND = "No multiplexer backend chosen: the GPU kits run their jobs with loomux-job (Rex or Herdr). " +
	"Run `loomux backend set rex|herdr` on this machine (or start Pi inside Rex or Herdr); nothing was started.";

/** The environment every job gets from Pi: where things are and the locale, never a credential. */
export const COMMON_ENV = ["PATH", "HOME", "USER", "LOGNAME", "SHELL", "TMPDIR", "TZ", "LANG", "LC_ALL", "XDG_CONFIG_HOME",
	"XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "PI_CODING_AGENT_DIR"];
export const COMMON_PREFIXES = ["LC_"];
// Names bash itself owns: assigning them in the snapshot would fail (read-only) or mislead the shell.
const SHELL_OWNED = new Set(["BASHOPTS", "BASH_VERSINFO", "EUID", "PPID", "SHELLOPTS", "UID", "_"]);

/** The allowlisted part of `source`, plus `extra`: the only variables a job sees (it starts from `env -i`). */
export function allowedEnv(source: NodeJS.ProcessEnv, names: string[], prefixes: string[], extra: Record<string, string> = {}) {
	const keep = new Set([...COMMON_ENV, ...names]);
	const all = [...COMMON_PREFIXES, ...prefixes];
	const out: Record<string, string> = {};
	for (const [key, value] of Object.entries(source)) {
		if (value === undefined || !/^[A-Za-z_][A-Za-z0-9_]*$/.test(key) || SHELL_OWNED.has(key)) continue;
		if (keep.has(key) || all.some(prefix => key.startsWith(prefix))) out[key] = value;
	}
	return { ...out, ...extra };
}

// The job's shell (`env -i PATH=... bash -c`, bash 3.2 or later): $0 `gpu <provider>-job` (its hint names
// `/gpu <provider> log`), $1 the snapshot (sourced, then removed, whatever happens next), $2 the kit log, $3 the
// marker, then the launcher and its arguments. Nothing of the snapshot is
// printed. The launcher runs in the foreground (signals and terminal as before) with its output in the kit log, so a
// process it leaves behind (the SSH proxy) holds that file, never loomux-job's PTY: the job still ends with the launcher.
// The launcher appends (>>): a writer it leaves behind then also appends, never overwriting the exit marker.
// The window shows the log live: a follower subshell copies the emptied log from a read descriptor (fd 3, offset
// shared) every 0.2 s. When the launcher exits, the shell sends the follower TERM (its trap waits for a running `cat`,
// so no chunk is cut), reaps it and copies the rest itself; the follower also quits once this shell is gone.
export const SCRIPT = [
	'snapshot=$1 log=$2 marker=$3; shift 3',
	'trap \'rm -f -- "$snapshot"\' EXIT',
	'[ -r "$snapshot" ] || { echo "[$marker] its environment snapshot is missing; not running"; exit 125; }',
	'. "$snapshot"; rm -f -- "$snapshot"',
	'umask 077',
	'echo "[$marker] ${1##*/} ${2:-}: output below and in $log (Pi: /${0%-job} log)"',
	': >"$log"; exec 3<"$log"',
	'( trap \'exit 0\' TERM; while kill -0 "$$" 2>/dev/null; do cat <&3; sleep 0.2; done ) & follower=$!',
	'"$@" 3<&- >>"$log" 2>&1; rc=$?',
	'kill -TERM "$follower" 2>/dev/null; wait "$follower"; cat <&3; exec 3<&-',
	'echo "[$marker] exit $rc" >>"$log"; echo "[$marker] exit $rc"',
	'exit "$rc"',
].join("\n");

export type JobSpec = {
	/** The /gpu provider, widget key and model provider: "azure", "vast", "colab". */
	name: string;
	cli: string;
	/** The exit marker's tag: the job's shell appends `[marker] exit <rc>` to the log. */
	marker: string;
	state: string;
	log: string;
	job: string;
	/** The loomux-job name (JOB_NAME): one per kit (Colab: per session), so loomux-job refuses a second live run. */
	muxName: string;
	/** A new run is `${prefix}-${pid}-${ms}`; a recorded one must match `run`. */
	prefix: string;
	run: RegExp;
	/** The busy notice when a job is still running. */
	busy: string;
	/** The kit's own variables passed from Pi (exact names, then prefixes), on top of COMMON_ENV. */
	envNames: string[];
	envPrefixes: string[];
	/** Variables set for this run (Colab's cancel file, its opt-in HF token), from Pi's environment. */
	envExtra?: (run: string, source: NodeJS.ProcessEnv) => Record<string, string>;
	/** The notice when the job ends; its level is info on success, else warning. */
	notice: (info: Job, ok: boolean, log: string) => string;
	/** The model id a successful start in this session switches to, if any. */
	model: (info: Job) => string | undefined;
};

/** Calls loomux-job (or loomux) with Pi's environment, pinned to `backend` when given (both selection variables:
 * loomux reads LOOMUX_BACKEND first, the former commands MUX_BACKEND); its former name (mux-job, mux) only when the
 * loomux one is not installed. */
async function mux(tool: "loomux" | "loomux-job", args: string[], backend?: string, timeout = 60_000) {
	const env = backend ? { ...ENV, LOOMUX_BACKEND: backend, MUX_BACKEND: backend } : ENV;
	try { return await exec(tool, args, { env, timeout }); }
	catch (error: any) {
		if (error.code !== "ENOENT") throw error;
		return exec(tool.replace(/^loomux/, "mux"), args, { env, timeout });
	}
}

/** The backend loomux-job would use here; throws NO_BACKEND when none is chosen (never a fallback). */
export async function muxBackend(): Promise<string> {
	let out;
	try { out = await mux("loomux", ["backend", "--json"], undefined, 15_000); }
	catch (error: any) {
		if (error.code === "ENOENT") throw new Error("loomux is not installed: sync the Loomatic mux component (loomux-job runs the GPU kits' jobs)");
		throw new Error(`loomux backend failed: ${`${error.stderr ?? ""}`.trim().split("\n").slice(-3).join(" ") || error.message}`);
	}
	const backend = JSON.parse(out.stdout).backend;
	if (backend !== "rex" && backend !== "herdr") throw new Error(NO_BACKEND);
	return backend;
}

/** One kit's job state; create it once per module so a reloaded extension stops the previous poller. */
export function gpuJob(spec: JobSpec) {
	if (!JOB_NAME.test(spec.muxName)) throw new Error(`invalid loomux-job name ${spec.muxName}`);
	let timer: ReturnType<typeof setInterval> | undefined;
	let generation = 0;
	const snapshots = `${spec.state}/env`;
	function job(): Job | undefined {
		try {
			const info = JSON.parse(text(spec.job));
			if (spec.run.test(info.run) && info.job === spec.muxName && ["rex", "herdr"].includes(info.backend)) return info;
		} catch { /* no job */ }
	}
	/** True while loomux-job runs the recorded job, false once it ended (or it no longer has it), undefined if unknown. */
	async function active(info: Job): Promise<boolean | undefined> {
		try {
			const out = await mux("loomux-job", ["status", info.job, "--json"], info.backend, 30_000);
			const state = JSON.parse(out.stdout).jobs?.[0]?.state;
			return typeof state === "string" ? !["done", "failed", "stopped", "gone"].includes(state) : undefined;
		} catch (error: any) {
			return /no job named|no such job|recorded under neither/.test(`${error.stderr ?? ""}${error.stdout ?? ""}`) ? false : undefined;
		}
	}
	/** The log's last lines, for `/gpu <name> log`. */
	const recent = (lines = 30) => text(spec.log).split("\n").slice(-lines).join("\n");
	const snapshotOf = (run: string) => `${snapshots}/${run}`;

	/** Hooks Pi (with `hooks` false the caller runs `resume`/`clear` from its own session hooks). */
	function attach(pi: ExtensionAPI, hooks = true) {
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
			let checked = 0;
			const tick = async () => {
				if (busy) return;
				busy = true;
				try {
					const info = job();
					if (!info) return clear(ctx);
					ctx.ui.setWidget(spec.name, [`${spec.name} ${info.args.join(" ")}`, ...text(spec.log).split("\n").slice(-7)]);
					// The marker ends a run that finished; loomux-job's state (every 5 s) ends one stopped or closed by hand.
					if (!exitLine(spec.marker, "\\d+").test(text(spec.log))) {
						if (Date.now() - checked < 5000) return;
						checked = Date.now();
						if ((await active(info)) !== false) return;
					}
					if (currentGeneration !== generation) return;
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
			const backend = await muxBackend();
			mkdirSync(snapshots, { recursive: true, mode: 0o700 });
			chmodSync(snapshots, 0o700);
			// Earlier runs of this kit are over (checked above): their snapshots, if any survived, go now.
			for (const name of readdirSync(snapshots)) if (name.startsWith(`${spec.prefix}-`)) rmSync(`${snapshots}/${name}`, { force: true });
			const run = `${spec.prefix}-${process.pid}-${Date.now()}`;
			const snapshot = snapshotOf(run);
			const env = allowedEnv(ENV, spec.envNames, spec.envPrefixes, spec.envExtra?.(run, ENV) ?? {});
			writeFileSync(snapshot, Object.entries(env).map(([key, value]) => `export ${key}=${quote(value)}\n`).join(""), { mode: 0o600, flag: "wx" });
			// A fresh log: an exit marker in it is this run's.
			writeFileSync(spec.log, "", { mode: 0o600 });
			const command = ["env", "-i", `PATH=${ENV.PATH}`, "bash", "-c", SCRIPT, `gpu ${spec.name}-job`, snapshot, spec.log, spec.marker, spec.cli, ...args];
			try {
				await mux("loomux-job", ["run", spec.muxName, "--cwd", process.cwd(), "--", ...command], backend);
			} catch (error: any) {
				rmSync(snapshot, { force: true });
				const said = `${error.stderr ?? ""}`.trim();
				if (error.code === "ENOENT") throw new Error("loomux-job is not installed: sync the Loomatic mux component");
				// "loomux backend set" or the former "mux backend set": no backend chosen.
				if (/mux backend set/.test(said)) throw new Error(NO_BACKEND);
				throw new Error(`loomux-job run ${spec.muxName} failed: ${said.split("\n").slice(-6).join("\n") || error.message}`);
			}
			writeFileSync(spec.job, JSON.stringify({ run, job: spec.muxName, backend, command: args[0], args, served }), { mode: 0o600 });
			follow(ctx, true);
		}
		/** Stops the recorded job (loomux-job stop: its process group, then its window), if any, and forgets it. Returns
		 * false when the stop failed and the job may still run: its record stays (and is followed again), so the next
		 * down still finds it; the caller's down then runs the launcher itself. */
		async function stop(ctx: any): Promise<boolean> {
			const info = job();
			clear(ctx);
			if (info && (await active(info)) !== false) {
				try { await mux("loomux-job", ["stop", info.job], info.backend, 60_000); }
				catch {
					if ((await active(info)) !== false) {
						follow(ctx);
						return false;
					}
				}
			}
			if (info) rmSync(snapshotOf(info.run), { force: true });
			rmSync(spec.job, { force: true });
			return true;
		}
		// Reattach only a recorded local job; never call the provider implicitly.
		const resume = (ctx: any) => { if (existsSync(spec.job)) follow(ctx); };
		if (hooks) {
			pi.on("session_start", async (_event, ctx) => resume(ctx));
			pi.on("session_shutdown", async (_event, ctx) => clear(ctx));
		}
		return { clear, follow, resume, start, stop };
	}
	return { job, active, recent, attach };
}
