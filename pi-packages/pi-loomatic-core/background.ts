/**
 * Ctrl+B and Ctrl+Enter: move a running `bash` tool call or user `!` command to the background, so Pi's turn goes
 * on at once (a typed or queued message is handled right away) and the command's outcome arrives later as a steer.
 * - Detach: this extension registers Pi's own bash tool again (createBashToolDefinition, same name,
 *   description, prompt snippet and renderers, so the system prompt does not change) with BashOperations that
 *   wrap Pi's local shell backend, and wraps `user_bash` (`!` / `!!`) the same way. The command runs under an
 *   abort signal of its own, linked to the turn's only while it is in the foreground; Ctrl+B or Ctrl+Enter unlinks
 *   it and returns the call with the output so far, while the same process keeps running. Its outcome (exit code,
 *   duration, last lines, log path, RESULT: line) is delivered with the lost-wake guard (wake.ts; `!!` commands
 *   notify the user without waking the model). The model's timeout is enforced here, not by the backend, so a
 *   detached command is no longer bounded by it.
 * - Ctrl+B is read with ctx.ui.onTerminalInput (ignoring Kitty key-release events) and consumed only while a
 *   foreground bash call runs; otherwise it reaches the editor (cursor left).
 * - Ctrl+Enter is read on a CustomEditor wrapper (only when the editor is focused, ignoring Kitty key-release
 *   events): when idle or given `/...`/`!...` it submits normally; when busy with text it awaits `editor.onSubmit`
 *   (so the steer is queued cleanly without racing) then detaches foreground bash calls; when busy with an empty
 *   editor it detaches foreground bash calls immediately.
 * - Running detached `pi-bg` jobs emit `mux:lane-wait` events so Rex (OSC 7501 child records) and Herdr (sidebar
 *   `$activity`/`waits`) show active background work even while Pi is idle.
 * - Compact, expandable (`Ctrl+O`) custom message renderers draw `pi-bg` and `loomux-job` completions cleanly.
 * - A widget above the editor lists running jobs (these and this pane's or lane's loomux-job jobs) only while
 *   there are any, following loomux-job's records with fs.watch plus a slow backstop. `/jobs` opens a live
 *   interactive overlay in TUI (with durations, live tail, focus `f`, stop `k`, close `Esc`), while keeping
 *   `/jobs [tail|focus|stop] [name]` and non-TUI fallback intact.
 */
import {
	closeSync, createWriteStream, existsSync, fstatSync, lstatSync, mkdirSync, openSync, readdirSync, readFileSync, readSync,
	statSync, unlinkSync, watch, writeFileSync, type FSWatcher, type WriteStream,
} from "node:fs";
import { homedir } from "node:os";
import { basename, dirname, join, relative, sep } from "node:path";
import { StringDecoder } from "node:string_decoder";
import {
	CustomEditor,
	createBashToolDefinition,
	createLocalBashOperations,
	type BashOperations,
	type ExtensionAPI,
	type ExtensionContext,
} from "@earendil-works/pi-coding-agent";
import { isKeyRelease, matchesKey } from "@earendil-works/pi-tui";
import { oneLine, summarizeCommand } from "./activity.ts";
import { createJobMessageRenderer, createJobsOverlay, type JobMessageDetails, type JobSnapshot } from "./background-ui.ts";
import { createWaker } from "./wake.ts";

export const WIDGET = "pi-bg-jobs";
export const MESSAGE_TYPE = "pi-bg";
export const JOB_MESSAGE_TYPE = "loomux-job";
export const WAIT_EVENT = "mux:lane-wait";
export const DETACH_KEY = "ctrl+b";
export const SEND_NOW_KEY = "ctrl+enter";
const TAIL_LINES = 20;
const KEEP_CHARS = 1 << 20;
const MAX_TIMEOUT_MS = 2_147_483_647;
const PRUNE_MS = 7 * 24 * 3600_000;
const FOREGROUND_TICK_MS = 1000;
const FINAL = new Set(["done", "failed", "stopped", "gone"]);
/** A burst of record writes (a temporary file, its rename) is read once, this long after its first event. */
const COALESCE_MS = 100;
/**
 * A new watch is not live at once (macOS starts an FSEvents stream asynchronously, from "now"): the records are read
 * once more this long after one opens, so a write in that gap is not missed.
 */
const SETTLE_MS = 250;

export interface Deps {
	env: NodeJS.ProcessEnv;
	home: string;
	/**
	 * Backstop period (ms) of the widget's loomux-job jobs, which otherwise follow file events: while a UI session
	 * watches, it re-arms the watches and rereads the records (a SIGKILLed runner, a failed or missed watch); 0 turns
	 * the timer off.
	 */
	pollMs: number;
	operations?: () => BashOperations;
	/** fs.watch, replaceable by a test. */
	watch?: typeof watch;
}

type State = "foreground" | "running" | "done" | "failed" | "stopped";

interface Job {
	name: string;
	command: string;
	summary: string;
	startedAt: number;
	endedAt?: number;
	state: State;
	exitCode?: number | null;
	error?: string;
	text: string;
	dropped?: boolean;
	log?: WriteStream;
	logPath?: string;
	control: AbortController;
	detach: () => void;
	announced: boolean;
	userBash?: boolean;
	excludeFromContext?: boolean;
}

interface Session {
	jobs: Map<string, Job>;
	serial: number;
	closed: boolean;
}

const newSession = (): Session => ({ jobs: new Map(), serial: 0, closed: false });

/** A loomux-job job; `focus` is the argv that brings its own pane forward (`rex focus <block>`, `herdr tab focus <tab>`). */
export interface MuxJob {
	name: string;
	backend: string;
	summary: string;
	createdAt?: number;
	block?: string;
	tab?: string;
	focus?: string[];
	log?: string;
}

/** The menu label of focusing a job's own pane, per backend. */
const FOCUS_LABEL: Record<string, string> = { rex: "Focus Rex pane", herdr: "Focus Herdr tab" };

interface EditorLike {
	handleInput(data: string): void;
	getText?(): string;
	setText?(text: string): void;
	getExpandedText?(): string;
	submitValue?(): void;
	onSubmit?: (text: string) => void | Promise<void>;
	isShowingAutocomplete?(): boolean;
	confirmAutocomplete?(): string;
}
type EditorFactory = (tui: unknown, theme: unknown, keybindings: unknown) => unknown;

function attachSendNow(editor: EditorLike, onSendNow: (ed: EditorLike) => void): void {
	const origHandleInput = editor.handleInput.bind(editor);
	editor.handleInput = (data: string) => {
		if (matchesKey(data, SEND_NOW_KEY)) {
			if (isKeyRelease(data)) return;
			if (editor.isShowingAutocomplete?.() && editor.confirmAutocomplete?.() === "applied") return;
			onSendNow(editor);
			return;
		}
		origHandleInput(data);
	};
}

function wrapEditorForSendNow(existing: EditorFactory | undefined, onSendNow: (ed: EditorLike) => void): EditorFactory {
	if (existing) {
		return (tui, theme, keybindings) => {
			const editor = existing(tui, theme, keybindings) as EditorLike | undefined;
			if (editor && typeof editor.handleInput === "function") attachSendNow(editor, onSendNow);
			return editor;
		};
	}
	return (tui, theme, keybindings) => {
		class BackgroundEditor extends CustomEditor {
			override handleInput(data: string): void {
				if (matchesKey(data, SEND_NOW_KEY)) {
					if (isKeyRelease(data)) return;
					if (this.isShowingAutocomplete() && this.confirmAutocomplete() === "applied") return;
					onSendNow(this as unknown as EditorLike);
					return;
				}
				super.handleInput(data);
			}
		}
		return new BackgroundEditor(tui as never, theme as never, keybindings as never, { embedWorkingStatus: true });
	};
}

export function stateDir(env: NodeJS.ProcessEnv, home: string): string {
	return join(env.XDG_STATE_HOME || join(home, ".local/state"), "pi-bg");
}

/** Last lines of a command's output, without terminal escapes and carriage-return overwrites. */
export function tailLines(text: string, count = TAIL_LINES): string[] {
	const lines = text.replace(/\x1b\[[0-?]*[ -/]*[@-~]/g, "").replace(/\x1b\][^\x07\x1b]*(\x07|\x1b\\)/g, "")
		.split("\n").map((line) => line.split("\r").filter(Boolean).at(-1) ?? "");
	while (lines.length && !lines.at(-1)!.trim()) lines.pop();
	return lines.slice(-count);
}

export function duration(ms: number): string {
	const seconds = Math.round(ms / 1000);
	if (seconds < 60) return `${seconds}s`;
	const minutes = Math.floor(seconds / 60);
	return minutes < 60 ? `${minutes}m ${seconds % 60}s` : `${Math.floor(minutes / 60)}h ${minutes % 60}m`;
}

function alive(pid: unknown): boolean {
	if (typeof pid !== "number" || !(pid > 0)) return false;
	try {
		process.kill(pid, 0);
		return true;
	} catch (error) {
		return (error as NodeJS.ErrnoException).code === "EPERM";
	}
}

/** The last `bytes` of a file, without reading the rest (a loomux-job log can be large). */
export function readTail(path: string, bytes = KEEP_CHARS): string {
	const fd = openSync(path, "r");
	try {
		const size = fstatSync(fd).size;
		const length = Math.min(size, bytes);
		const buffer = Buffer.alloc(length);
		let read = 0;
		while (read < length) {
			const count = readSync(fd, buffer, read, length - read, size - length + read);
			if (count === 0) break;
			read += count;
		}
		return buffer.subarray(0, read).toString("utf8");
	} finally {
		closeSync(fd);
	}
}

/**
 * The job runner's state directories, as loomux itself reads them (shared.StateDirs): loomux-job's (the former
 * mux-job's, read until v0.2.0, #310's compatibility release, is not).
 */
export function jobStateDirs(env: NodeJS.ProcessEnv, home: string): string[] {
	const state = env.XDG_STATE_HOME || join(home, ".local/state");
	return [join(state, "loomux-job")];
}

/** The job runner a /jobs stop runs: ~/.local/bin/loomux-job, else loomux-job on PATH. */
export function jobCommand(home: string): string {
	const local = join(home, ".local/bin", "loomux-job");
	return existsSync(local) ? local : "loomux-job";
}

/**
 * Running loomux-job jobs started from this pane (or this lane): the records under its state directories whose
 * owner pane is this pane's ID for their backend (REX_BLOCK, HERDR_PANE_ID). Outside a pane of a backend only its
 * records without an owner pane count, so another multiplexer's or another pane's jobs never show here. A name
 * recorded under more than one directory is the first one's (its record wins).
 */
export function muxJobs(env: NodeJS.ProcessEnv, home: string, now = Date.now()): MuxJob[] {
	const lane = env.LOOMATIC_LANE || null;
	const jobs: MuxJob[] = [];
	for (const [backend, paneVar] of [["rex", "REX_BLOCK"], ["herdr", "HERDR_PANE_ID"]] as const) {
		const seen = new Set<string>();
		const files: [string, string][] = [];
		for (const root of jobStateDirs(env, home)) {
			let names: string[] = [];
			try {
				names = readdirSync(join(root, backend)).filter((file) => file.endsWith(".json") && !file.startsWith("."));
			} catch {
				continue;
			}
			for (const file of names.sort()) {
				if (seen.has(file)) continue;
				seen.add(file);
				files.push([root, file]);
			}
		}
		const pane = env[paneVar] || null;
		for (const [root, file] of files) {
			let record: Record<string, unknown>;
			try {
				record = JSON.parse(readFileSync(join(root, backend, file), "utf8"));
			} catch {
				continue;
			}
			const state = String(record.state ?? "starting");
			if (FINAL.has(state)) continue;
			// loomux-job's own rule: a runner that died without recording its end is gone; a record that never got a
			// runner counts as starting only briefly.
			if (record.runner_pid ? !alive(record.runner_pid) : now / 1000 - Number(record.created_at ?? 0) > 120) continue;
			if ((record.owner_lane ?? null) !== lane) continue;
			if ((record.owner_pane || null) !== pane) continue;
			const block = backend === "rex" && typeof record.block_id === "string" && record.block_id ? record.block_id : undefined;
			const tab = backend === "herdr" && typeof record.tab_id === "string" && record.tab_id ? record.tab_id : undefined;
			const createdAt = typeof record.created_at === "number" && Number.isFinite(record.created_at) ? record.created_at * 1000 : undefined;
			jobs.push({
				name: String(record.name ?? file.slice(0, -5)),
				backend,
				summary: oneLine(record.summary, 40) ?? "command",
				createdAt,
				block,
				tab,
				focus: block ? ["rex", "focus", block] : tab ? ["herdr", "tab", "focus", tab] : undefined,
				log: typeof record.log === "string" ? record.log : undefined,
			});
		}
	}
	return jobs.sort((a, b) => a.name.localeCompare(b.name));
}

/** The directories holding loomux-job's records: one per backend under each state directory. */
export function jobRecordDirs(env: NodeJS.ProcessEnv, home: string): string[] {
	return jobStateDirs(env, home).flatMap((root) => [join(root, "rex"), join(root, "herdr")]);
}

function isDirectory(path: string): boolean {
	try {
		return statSync(path).isDirectory();
	} catch {
		return false;
	}
}

/** The directory to watch for `path`: itself once it exists, else its nearest existing parent (until it appears). */
export function watchTarget(path: string): string {
	let current = path;
	while (!isDirectory(current)) {
		const parent = dirname(current);
		if (parent === current) break;
		current = parent;
	}
	return current;
}

/**
 * fs.watch on loomux-job's record directories, each through watchTarget: a record's event calls `changed` once per
 * burst and moves a watch to its directory as soon as that appears (or back to a parent when it goes, or to the new
 * directory when one is replaced). Only what can change the records counts: in a record directory a `.json` file
 * (a job's log, result, lock or temporary file does not), in a parent the next directory down, and anywhere the
 * watched directory itself or an event without a name. A watch that fails, or misses a directory, is left to the
 * caller's backstop, which calls `arm` again: no retry loop here. Nothing here keeps node alive (persistent: false,
 * unref'd timers); `close` (session_shutdown) closes every watcher.
 */
export function watchRecords(dirs: () => string[], changed: () => void, open: typeof watch = watch) {
	const watchers = new Map<string, { watcher: FSWatcher; id: string; gone: boolean }>();
	let pending: NodeJS.Timeout | undefined;
	let settle: NodeJS.Timeout | undefined;
	let closed = false;
	const identity = (path: string) => {
		try {
			const stat = statSync(path);
			return `${stat.dev}:${stat.ino}`;
		} catch {
			return "";
		}
	};
	// The names an event in `path` must carry to count: `.json` files in a record directory, the next directory down
	// towards a missing one (or null for both).
	const relevant = (path: string, targets: string[]) => {
		let records = false;
		const next = new Set<string>([basename(path)]);
		const below = path.endsWith(sep) ? path : path + sep;
		for (const dir of targets) {
			if (dir === path) records = true;
			else if (dir.startsWith(below)) next.add(relative(path, dir).split(sep)[0]);
		}
		return (filename: string | Buffer | null) =>
			typeof filename !== "string" || next.has(filename) || (records && filename.endsWith(".json"));
	};
	const arm = () => {
		if (closed) return;
		const targets = dirs();
		const wanted = new Set(targets.map(watchTarget));
		for (const [path, entry] of watchers) {
			// A directory removed or replaced since its watch was opened is watched again (or through its parent); so is one
			// whose watch reported its own removal or rename, even when a new directory reuses its inode (Linux).
			if (wanted.has(path) && !entry.gone && entry.id === identity(path)) continue;
			entry.watcher.close();
			watchers.delete(path);
		}
		let opened = false;
		for (const path of wanted) {
			if (watchers.has(path)) continue;
			const counts = relevant(path, targets);
			const self = basename(path);
			const entry = { watcher: undefined as unknown as FSWatcher, id: identity(path), gone: false };
			try {
				const watcher = open(path, { persistent: false }, (event, filename) => {
					// An event about the watched directory itself (no name, or its own name on a rename): its watch may be dead.
					if (typeof filename !== "string" || (event === "rename" && filename === self)) entry.gone = true;
					if (counts(filename)) fire();
				});
				entry.watcher = watcher;
				watcher.on("error", () => {
					watcher.close();
					if (watchers.get(path)?.watcher === watcher) watchers.delete(path);
				});
				watchers.set(path, entry);
				opened = true;
			} catch {}
		}
		// One read, no arm: a watch that fails at once cannot make a loop of it.
		if (opened) {
			clearTimeout(settle);
			settle = setTimeout(() => {
				settle = undefined;
				if (!closed) changed();
			}, SETTLE_MS);
			settle.unref?.();
		}
	};
	function fire() {
		if (closed || pending) return;
		pending = setTimeout(() => {
			pending = undefined;
			arm();
			changed();
		}, COALESCE_MS);
		pending.unref?.();
	}
	arm();
	return {
		arm,
		watched: () => [...watchers.keys()],
		close() {
			closed = true;
			clearTimeout(pending);
			pending = undefined;
			clearTimeout(settle);
			settle = undefined;
			for (const { watcher } of watchers.values()) watcher.close();
			watchers.clear();
		},
	};
}

export function createBackground(deps: Deps) {
	return function (pi: ExtensionAPI) {
		const waker = createWaker(pi);
		let session = newSession();
		const foreground = new Set<Job>();
		let currentCtx: ExtensionContext | undefined;
		let ui: ExtensionContext["ui"] | undefined;
		let timer: NodeJS.Timeout | undefined;
		let watcher: ReturnType<typeof watchRecords> | undefined;
		let unsubscribe: (() => void) | undefined;
		let shown = "";
		let sendingNow = false;
		const dir = stateDir(deps.env, deps.home);

		const messageRenderer = createJobMessageRenderer();
		pi.registerMessageRenderer?.(MESSAGE_TYPE, messageRenderer as never);
		pi.registerMessageRenderer?.(JOB_MESSAGE_TYPE, messageRenderer as never);

		const running = (own = session) => [...own.jobs.values()].filter((job) => job.state === "running");

		const announce = (job: Job, active: boolean) => {
			if (active) {
				if (job.announced) return;
				job.announced = true;
				pi.events.emit(WAIT_EVENT, { active: true, lane: job.name, label: `Background ${job.name}: ${job.summary}` });
			} else if (job.announced) {
				job.announced = false;
				pi.events.emit(WAIT_EVENT, { active: false, lane: job.name });
			}
		};

		const refresh = () => {
			if (!ui) return;
			const mux = muxJobs(deps.env, deps.home);
			const items = [...running().map((job) => `${job.name} ${job.summary}`),
				...mux.map((job) => `${job.name} ${job.summary} (loomux-job)`)];
			const text = items.length
				? `⏵ ${items.slice(0, 3).join(" · ")}${items.length > 3 ? ` · +${items.length - 3}` : ""} — /jobs`
				: "";
			if (text === shown) return;
			shown = text;
			ui.setWidget(WIDGET, text ? [text] : undefined);
		};

		const append = (job: Job, chunk: string) => {
			job.text += chunk;
			if (job.text.length > 2 * KEEP_CHARS) {
				job.text = job.text.slice(-KEEP_CHARS);
				job.dropped = true;
			}
			job.log?.write(chunk);
		};

		const finish = (job: Job, own: Session, error?: unknown) => {
			job.endedAt = Date.now();
			announce(job, false);
			if (job.state === "running") {
				job.state = error === undefined && job.exitCode === 0 ? "done" : "failed";
				if (error !== undefined && job.exitCode === undefined) job.error = oneLine(error instanceof Error ? error.message : String(error), 300);
			}
			const elapsed = duration(job.endedAt - job.startedAt);
			const verdict = job.state === "done" ? "RESULT: done"
				: job.state === "stopped" ? "RESULT: BLOCKED stopped"
				: `RESULT: BLOCKED ${job.exitCode == null ? (job.error ?? "no exit code") : `exit ${job.exitCode}`}`;
			const head = job.state === "stopped"
				? `Background job ${job.name} (${job.summary}) was stopped by the user after ${elapsed}.`
				: `Background job ${job.name} (${job.summary}) ended: ${job.exitCode == null ? job.error ?? "no exit code" : `exit ${job.exitCode}`} after ${elapsed}.`;
			const tail = tailLines(job.text);
			const commandLine = oneLine(job.command, 200) ?? job.summary;
			const content = [head, `Command: ${commandLine}`, ...(job.logPath ? [`Log: ${job.logPath}`] : []),
				...(tail.length ? ["Last lines:", ...tail] : ["(no output)"]), verdict].join("\n");
			const details: JobMessageDetails = {
				job: job.name,
				summary: job.summary,
				command: commandLine,
				state: job.state,
				exitCode: job.exitCode ?? null,
				...(job.error ? { error: job.error } : {}),
				duration: elapsed,
				...(job.logPath ? { logPath: job.logPath } : {}),
				tail,
			};
			const log = job.log;
			job.log = undefined;
			const logPath = job.logPath;
			log?.end(() => {
				try {
					if (logPath) writeFileSync(`${logPath.slice(0, -4)}.result`, `${content}\n`, { mode: 0o600 });
				} catch {}
			});
			// Jobs stopped by the end of the session (or a replaced session) leave only their files.
			if (session !== own || own.closed) return;
			refresh();
			// `!!` commands are excluded from model context: inform the user without waking the model.
			if (job.excludeFromContext) {
				ui?.notify(head, job.state === "done" ? "info" : "warning");
				return;
			}
			// User `!` commands match stock Pi semantics: recorded for the next prompt without starting an
			// unrequested LLM turn, while notifying the user immediately.
			if (job.userBash) {
				pi.sendMessage({ customType: MESSAGE_TYPE, content, display: true, details }, { deliverAs: "nextTurn" });
				ui?.notify(head, job.state === "done" ? "info" : "warning");
				return;
			}
			// A deliberate stop is the user's own act: it reaches the model with the next prompt and wakes nobody.
			if (job.state === "stopped") pi.sendMessage({ customType: MESSAGE_TYPE, content, display: true, details }, { deliverAs: "nextTurn" });
			else waker.deliver({ customType: MESSAGE_TYPE, content, deliverAs: "steer", details: details as Record<string, unknown> });
		};

		const moveToBackground = (job: Job, own: Session) => {
			try {
				mkdirSync(dir, { recursive: true, mode: 0o700 });
				const logPath = join(dir, `${process.pid}-${job.startedAt.toString(36)}-${job.name}.log`);
				// Opened at once: the path the tool result names exists when the model reads it.
				job.log = createWriteStream("", { fd: openSync(logPath, "a", 0o600) });
				job.logPath = logPath;
				job.log.on("error", () => (job.log = undefined));
				if (job.dropped) job.log.write("[earlier output dropped]\n");
				job.log.write(job.text);
			} catch {
				job.log = undefined;
			}
			job.state = "running";
			own.jobs.set(job.name, job);
			announce(job, true);
		};

		const detachForeground = () => {
			for (const job of [...foreground]) job.detach();
		};

		const handleSendNow = (editor: EditorLike) => {
			const raw = (editor.getExpandedText?.() ?? editor.getText?.() ?? "").trim();
			// Empty editor: detach immediately regardless of sendingNow (there is no submit to order against).
			if (!raw) {
				if (foreground.size) detachForeground();
				return;
			}
			const isSlashCommand = /^\/[a-zA-Z0-9_:-]+(?:\s|$)/.test(raw);
			const plainSubmit = !currentCtx || currentCtx.isIdle() || isSlashCommand || raw.startsWith("!");
			if (plainSubmit) {
				// Use the editor's own submitValue() when available (clears text, pastes, undo stack and history
				// browsing before calling onSubmit, matching Enter), and never hold sendingNow so a `!cmd` started
				// with Ctrl+Enter can be detached immediately with a second Ctrl+Enter.
				if (typeof editor.submitValue === "function") {
					try {
						editor.submitValue();
					} catch (err) {
						ui?.notify(oneLine(err instanceof Error ? err.message : String(err), 200) ?? "Submit failed", "error");
					}
				} else {
					editor.setText?.("");
					void Promise.resolve()
						.then(() => editor.onSubmit?.(raw))
						.catch((err) => {
							ui?.notify(oneLine(err instanceof Error ? err.message : String(err), 200) ?? "Submit failed", "error");
						});
				}
				return;
			}
			if (sendingNow) return;
			sendingNow = true;
			void Promise.resolve()
				.then(() => editor.onSubmit?.(raw))
				.then(() => {
					if (foreground.size) detachForeground();
				})
				.catch((err) => {
					ui?.notify(oneLine(err instanceof Error ? err.message : String(err), 200) ?? "Submit failed", "error");
				})
				.finally(() => {
					sendingNow = false;
				});
		};

		const template = createBashToolDefinition(process.cwd());
		pi.registerTool({
			...template,
			async execute(toolCallId, params, signal, onUpdate, ctx) {
				if (ctx) {
					currentCtx = ctx;
					waker.use(ctx);
				}
				const own = session;
				const settings = (pi.getSettings?.() ?? {}) as { shellPath?: string; shellCommandPrefix?: string };
				const local = deps.operations?.() ?? createLocalBashOperations({ shellPath: settings.shellPath });
				let resolveMoved: () => void = () => {};
				const moved = new Promise<"moved">((resolve) => (resolveMoved = () => resolve("moved")));
				let ticker: NodeJS.Timeout | undefined;
				const stopTicker = () => {
					if (!ticker) return;
					clearInterval(ticker);
					ticker = undefined;
				};
				const job: Job = {
					name: `bg-${++own.serial}`,
					command: params.command,
					summary: summarizeCommand(params.command) ?? "command",
					startedAt: Date.now(),
					state: "foreground",
					text: "",
					control: new AbortController(),
					announced: false,
					detach: () => {
						// A command already being stopped (the turn's abort or the model's timeout) is not detached.
						if (job.state !== "foreground" || job.control.signal.aborted) return;
						stopTicker();
						moveToBackground(job, own);
						resolveMoved();
					},
				};
				let lastUpdate: { content: Array<{ type: "text"; text: string }>; details?: unknown } | undefined;
				const emitUpdate = onUpdate && ((update: { content: Array<{ type: "text"; text: string }>; details?: unknown }) => {
					if (job.state !== "foreground") return;
					lastUpdate = update;
					const baseDetails = update.details && typeof update.details === "object" ? (update.details as Record<string, unknown>) : {};
					onUpdate({
						...update,
						details: { ...baseDetails, backgroundable: true, elapsedMs: Date.now() - job.startedAt },
					} as never);
				});
				const decoder = new StringDecoder("utf8");
				const operations: BashOperations = {
					async exec(command, cwd, options) {
						const seconds = options.timeout;
						// An invalid timeout keeps the backend's own error.
						if (seconds !== undefined && !(Number.isFinite(seconds) && seconds > 0 && seconds * 1000 <= MAX_TIMEOUT_MS)) {
							return local.exec(command, cwd, options);
						}
						let timedOut = false;
						const deadline = seconds === undefined ? undefined : setTimeout(() => {
							if (job.state !== "foreground") return;
							timedOut = true;
							job.control.abort();
						}, seconds * 1000);
						try {
							const result = await local.exec(command, cwd, {
								...options,
								timeout: undefined,
								onData: (data) => {
									// Once detached, Pi's own output buffer (and its temp file) gets nothing more.
									if (job.state === "foreground") options.onData(data);
									append(job, decoder.write(data));
								},
							});
							job.exitCode = result.exitCode;
							return result;
						} catch (error) {
							if (timedOut) throw new Error(`timeout:${seconds}`);
							throw error;
						} finally {
							if (deadline) clearTimeout(deadline);
							const rest = decoder.end();
							if (rest) append(job, rest);
						}
					},
				};
				const definition = createBashToolDefinition(ctx?.cwd || process.cwd(),
					{ operations, commandPrefix: settings.shellCommandPrefix, shellPath: settings.shellPath });
				const abort = () => job.control.abort();
				if (signal?.aborted) abort();
				signal?.addEventListener("abort", abort, { once: true });
				let run;
				let first;
				try {
					if (emitUpdate && ctx?.mode === "tui") {
						ticker = setInterval(() => {
							if (job.state !== "foreground") return stopTicker();
							emitUpdate(lastUpdate ?? { content: [{ type: "text", text: job.text }] });
						}, FOREGROUND_TICK_MS);
						ticker.unref?.();
					}
					run = definition.execute(toolCallId, params, job.control.signal, emitUpdate as never, ctx);
					foreground.add(job);
					first = await Promise.race([run, moved]);
				} finally {
					stopTicker();
					foreground.delete(job);
					signal?.removeEventListener("abort", abort);
				}
				if (first !== "moved") return first;
				refresh();
				run.then(() => finish(job, own), (error) => finish(job, own, error));
				const tail = tailLines(job.text);
				const lines = tailLines(job.text, Number.MAX_SAFE_INTEGER);
				return {
					content: [{
						type: "text",
						text: [`The user moved this command to the background (Ctrl+B) as job ${job.name}; it keeps running. Its outcome (exit code and last output lines) arrives as a message when it ends: do not poll or wait for it, and do not run it again.`,
							job.logPath ? `Log: ${job.logPath}` : "",
							tail.length ? `Output so far:\n${tail.join("\n")}` : "No output so far."].filter(Boolean).join("\n"),
					}],
					details: {
						backgroundJob: job.name,
						summary: job.summary,
						...(job.logPath ? { logPath: job.logPath } : {}),
						outputSoFar: tail,
					},
					// For codemode scripts, which read a tool with an outputSchema through structuredContent. The command
					// has no exit code yet: -1, with the job's name and log beside it.
					structuredContent: {
						output: tail.join("\n"),
						truncated: !!job.dropped || lines.length > tail.length,
						exit_code: -1,
						wall_time_seconds: Math.round((Date.now() - job.startedAt) / 100) / 10,
						background_job: job.name,
						...(job.logPath ? { log_path: job.logPath } : {}),
					},
				};
			},
		});

		// User `!` / `!!` bash commands can also be moved to background with Ctrl+B or Ctrl+Enter.
		pi.on("user_bash", (event, ctx) => {
			if (ctx) {
				currentCtx = ctx;
				waker.use(ctx);
			}
			const own = session;
			const settings = (pi.getSettings?.() ?? {}) as { shellPath?: string };
			const local = deps.operations?.() ?? createLocalBashOperations({ shellPath: settings.shellPath });
			const operations: BashOperations = {
				async exec(command, cwd, options) {
					let resolveMoved: () => void = () => {};
					const moved = new Promise<"moved">((resolve) => (resolveMoved = () => resolve("moved")));
					const job: Job = {
						name: `bg-${++own.serial}`,
						command: event.command || command,
						summary: summarizeCommand(event.command || command) ?? "command",
						startedAt: Date.now(),
						state: "foreground",
						text: "",
						control: new AbortController(),
						announced: false,
						userBash: true,
						excludeFromContext: Boolean(event.excludeFromContext),
						detach: () => {
							if (job.state !== "foreground" || job.control.signal.aborted) return;
							moveToBackground(job, own);
							resolveMoved();
						},
					};
					const decoder = new StringDecoder("utf8");
					const abort = () => job.control.abort();
					if (options.signal?.aborted) abort();
					options.signal?.addEventListener("abort", abort, { once: true });
					const run = local.exec(command, cwd, {
						...options,
						signal: job.control.signal,
						onData: (data) => {
							if (job.state === "foreground") options.onData(data);
							append(job, decoder.write(data));
						},
					}).then((res) => {
						const rest = decoder.end();
						if (rest) append(job, rest);
						job.exitCode = res.exitCode;
						return res;
					}, (error) => {
						const rest = decoder.end();
						if (rest) append(job, rest);
						throw error;
					});
					foreground.add(job);
					let first;
					try {
						first = await Promise.race([run, moved]);
					} finally {
						foreground.delete(job);
						options.signal?.removeEventListener("abort", abort);
					}
					if (first !== "moved") return first;
					const prefix = job.text && !job.text.endsWith("\n") ? "\n" : "";
					options.onData(Buffer.from(`${prefix}[Moved to background as ${job.name} — /jobs]\n`));
					refresh();
					run.then(() => finish(job, own), (error) => finish(job, own, error));
					return { exitCode: null };
				},
			};
			return { operations };
		});

		pi.on("session_start", (_event, ctx) => {
			// Stop any previous session's running jobs if shutdown did not run before replacement.
			const prev = session;
			prev.closed = true;
			for (const job of running(prev)) {
				job.state = "stopped";
				announce(job, false);
				job.control.abort();
			}
			session = newSession();
			currentCtx = ctx;
			shown = "";
			waker.use(ctx);
			let files: string[] = [];
			try {
				files = readdirSync(dir);
			} catch {}
			// Each entry on its own: another Pi may prune the same directory; only plain files are removed.
			for (const file of files) {
				try {
					const path = join(dir, file);
					const stat = lstatSync(path);
					if (stat.isFile() && Date.now() - stat.mtimeMs > PRUNE_MS) unlinkSync(path);
				} catch {}
			}
			if (!ctx.hasUI) return;
			ui = ctx.ui;
			if (ctx.mode === "tui" && typeof ctx.ui.setEditorComponent === "function") {
				const existing = ctx.ui.getEditorComponent?.() as EditorFactory | undefined;
				ctx.ui.setEditorComponent(wrapEditorForSendNow(existing, handleSendNow) as never);
			}
			unsubscribe?.();
			unsubscribe = ctx.ui.onTerminalInput((data) => {
				if (isKeyRelease(data) || !foreground.size || !matchesKey(data, DETACH_KEY)) return undefined;
				detachForeground();
				return { consume: true };
			});
			watcher?.close();
			watcher = watchRecords(() => jobRecordDirs(deps.env, deps.home), refresh, deps.watch);
			// The backstop, all along while the session watches: one cheap read per period covers what file events
			// cannot (a runner killed by SIGKILL writes nothing; a watch that failed, or missed a directory appearing).
			clearInterval(timer);
			timer = undefined;
			if (deps.pollMs > 0) {
				timer = setInterval(() => {
					watcher?.arm();
					refresh();
				}, deps.pollMs);
				timer.unref?.();
			}
			refresh();
		});

		pi.on("session_shutdown", () => {
			watcher?.close();
			watcher = undefined;
			clearInterval(timer);
			timer = undefined;
			unsubscribe?.();
			unsubscribe = undefined;
			waker.clear();
			const ended = session;
			ended.closed = true;
			session = { jobs: new Map(), serial: 0, closed: true };
			for (const job of running(ended)) {
				job.state = "stopped";
				announce(job, false);
				job.control.abort();
			}
			ui?.setWidget(WIDGET, undefined);
			ui = undefined;
			currentCtx = undefined;
			shown = "";
		});

		const describe = (name: string): { label: string; job?: Job; mux?: MuxJob } | undefined => {
			const job = session.jobs.get(name);
			if (job) {
				const age = duration((job.endedAt ?? Date.now()) - job.startedAt);
				return { job, label: `${job.name} · ${job.state}${job.exitCode != null && job.state !== "running" ? ` (exit ${job.exitCode})` : ""} · ${age} · ${job.summary}` };
			}
			const mux = muxJobs(deps.env, deps.home).find((entry) => entry.name === name);
			return mux && { mux, label: `${mux.name} · running (loomux-job, ${mux.backend}) · ${mux.summary}` };
		};
		const names = () => [...[...session.jobs.keys()].reverse(), ...muxJobs(deps.env, deps.home).map((job) => job.name)];

		const snapshots = (): JobSnapshot[] => {
			const piJobs: JobSnapshot[] = [...session.jobs.values()].reverse().map((job) => ({
				name: job.name,
				kind: "pi-bg",
				state: job.state,
				exitCode: job.exitCode,
				summary: job.summary,
				command: oneLine(job.command, 200),
				startedAt: job.startedAt,
				endedAt: job.endedAt,
				logPath: job.logPath,
				tail: () => tailLines(job.text),
			}));
			const external: JobSnapshot[] = muxJobs(deps.env, deps.home).map((mux) => ({
				name: mux.name,
				kind: "loomux-job",
				backend: mux.backend,
				state: "running",
				summary: mux.summary,
				startedAt: mux.createdAt,
				logPath: mux.log,
				focus: mux.focus,
				tail: () => {
					if (!mux.log) return [];
					try {
						return tailLines(readTail(mux.log));
					} catch {
						return [];
					}
				},
			}));
			return [...piJobs, ...external];
		};

		const stopJob = async (entry: { job?: Job; mux?: MuxJob }, name: string): Promise<{ ok: boolean; message: string }> => {
			if (entry.job) {
				if (entry.job.state !== "running") return { ok: true, message: `${name} is not running.` };
				entry.job.state = "stopped";
				entry.job.control.abort();
				return { ok: true, message: `Stopping ${name}.` };
			}
			const command = jobCommand(deps.home);
			// On the job's own backend, which the dispatcher would not pick in a Herdr pane inside a Rex terminal.
			const backend = entry.mux!.backend;
			const result = await pi.exec("env", [`LOOMUX_BACKEND=${backend}`, command, "stop", name],
				{ timeout: 60_000 });
			refresh();
			return result.code === 0
				? { ok: true, message: `Stopped ${name}.` }
				: { ok: false, message: `loomux-job stop ${name} failed: ${oneLine(result.stderr, 200) ?? `exit ${result.code}`}` };
		};

		const focusJob = async (entry: { job?: Job; mux?: MuxJob }, name: string): Promise<string | undefined> => {
			if (!entry.mux?.focus) {
				return `${name} has no pane of its own: ${entry.job ? "it runs inside Pi" : "its record names none yet"}.`;
			}
			const [command, ...rest] = entry.mux.focus;
			const result = await pi.exec(command, rest, { timeout: 10_000 });
			if (result.code !== 0) {
				return `${entry.mux.focus.slice(0, -1).join(" ")} failed: ${oneLine(result.stderr, 200) ?? `exit ${result.code}`}`;
			}
			return undefined;
		};

		const act = async (action: string, name: string, ctx: ExtensionContext) => {
			const entry = describe(name);
			if (!entry) return ctx.ui.notify(`/jobs: no job ${name}`, "warning");
			if (action === "tail") {
				let text = entry.job?.text ?? "";
				if (entry.mux?.log) {
					try {
						text = readTail(entry.mux.log);
					} catch {}
				}
				const tail = tailLines(text);
				return ctx.ui.notify([entry.label, ...(tail.length ? tail : ["(no output yet)"])].join("\n"), "info");
			}
			if (action === "focus") {
				const err = await focusJob(entry, name);
				if (err) ctx.ui.notify(err, entry.mux?.focus ? "error" : "warning");
				return;
			}
			if (action === "stop") {
				const outcome = await stopJob(entry, name);
				ctx.ui.notify(outcome.message, outcome.ok ? "info" : "error");
				return;
			}
			ctx.ui.notify(`/jobs: unknown action ${action} (tail, focus or stop)`, "warning");
		};

		pi.registerCommand("jobs", {
			description: "Background jobs (Ctrl+B / Ctrl+Enter and loomux-job): inspect live output, focus pane, or stop",
			getArgumentCompletions: (prefix: string) => {
				const words = prefix.split(/\s+/);
				const options = words.length > 1 ? names().map((name) => `${words[0]} ${name}`) : [...names(), "tail", "focus", "stop"];
				const items = options.filter((value) => value.startsWith(prefix)).map((value) => ({ value, label: value }));
				return items.length ? items : null;
			},
			handler: async (args, ctx) => {
				const words = args.trim().split(/\s+/).filter(Boolean);
				let action = ["tail", "focus", "stop"].includes(words[0] ?? "") ? words.shift() : undefined;
				let name = words[0];
				const all = names();
				if (!action && ctx.hasUI && ctx.mode === "tui" && typeof ctx.ui.custom === "function") {
					if (!all.length) {
						return ctx.ui.notify("No background jobs. Ctrl+B or Ctrl+Enter moves a running bash command here; loomux-job runs long ones in their own pane.", "info");
					}
					if (name && !describe(name)) return ctx.ui.notify(`/jobs: no job ${name}`, "warning");
					await ctx.ui.custom<void>(
						(tui, theme, _kb, done) => createJobsOverlay({
							list: snapshots,
							initialName: name,
							formatDuration: duration,
							tui,
							theme,
							done: () => done(undefined),
							onStop: async (snap) => {
								const entry = describe(snap.name);
								if (!entry) return `No job ${snap.name}.`;
								return (await stopJob(entry, snap.name)).message;
							},
							onFocus: async (snap) => {
								const entry = describe(snap.name);
								if (!entry) return `No job ${snap.name}.`;
								return await focusJob(entry, snap.name);
							},
						}),
						{ overlay: true, overlayOptions: { width: "85%", maxHeight: "80%", anchor: "center" } },
					);
					refresh();
					return;
				}
				if (!name) {
					if (!all.length) return ctx.ui.notify("No background jobs. Ctrl+B or Ctrl+Enter moves a running bash command here; loomux-job runs long ones in their own pane.", "info");
					const labels = all.map((entry) => describe(entry)?.label ?? entry);
					if (!ctx.hasUI) return ctx.ui.notify(labels.join("\n"), "info");
					const picked = await ctx.ui.select("Background jobs", labels);
					if (picked === undefined) return;
					name = all[labels.indexOf(picked)];
				}
				if (!action) {
					const entry = describe(name!);
					if (!entry) return ctx.ui.notify(`/jobs: no job ${name}`, "warning");
					const choices = ["Show output", ...(entry.mux?.focus ? [FOCUS_LABEL[entry.mux.backend] ?? "Focus job pane"] : []),
						...(entry.mux || entry.job?.state === "running" ? ["Stop"] : [])];
					if (!ctx.hasUI || choices.length === 1) action = "tail";
					else {
						const picked = await ctx.ui.select(entry.label, choices);
						if (picked === undefined) return;
						action = picked === "Show output" ? "tail" : picked === "Stop" ? "stop" : "focus";
					}
				}
				await act(action!, name!, ctx);
			},
		});
	};
}

export default createBackground({ env: process.env, home: homedir(), pollMs: 60_000 });
