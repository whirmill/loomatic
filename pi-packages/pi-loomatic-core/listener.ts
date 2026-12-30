/**
 * The session's lane event listener (#553, docs/orchestration.md "The event listener"): a coordinator Pi runs one
 * `lane subscribe --mine --json` as a child and gets each event of its lanes as a message, with no wait to arm again.
 * - It runs in a root session or a coordinator lane, in TUI mode in a Rex or Herdr pane; never in a worker or advisor
 *   lane, nor in a print, JSON or RPC Pi, which may run below another harness in that harness's own pane.
 * - It is started with the session (it ends at once, with `end`, when the pane owns no open lane) and again after a
 *   `lane start` of the session's. Pi is its parent, so the consumer it lives by.
 * - Its exit decides: 0 (after `end`, or its reader gone) and 1 with `refused:` leave it down until the next lane
 *   start, 5 (another listener owns the pane) for the whole session, anything else (a signal) starts it again after a
 *   doubling delay, at most RESTARTS times in a row.
 * - While a bash call that it takes for a lane start runs, that call's environment says that a listener comes next
 *   (LISTENER_ENV), so `lane start` names no gap (#581): not for a script that hides the start, another tool or the
 *   user's own `!`, nor once a listener was refused, replaced, missing or kept failing, until one runs again.
 * - Lines that come together are one message: lane data, never the user's words, a steer while Pi works and a new turn
 *   when it is idle, through the lost-wake guard (wake.ts). An event id already seen is dropped.
 */
import { execFileSync, spawn, type ChildProcess } from "node:child_process";
import { readFileSync } from "node:fs";
import { homedir } from "node:os";
import { join } from "node:path";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";
import { laneMarked } from "./lane-guard.ts";
import type { Waker } from "./wake.ts";

export interface LaneEvent {
	id: string;
	kind: string;
	lane: string | null;
	machine: string;
	seen?: boolean;
	text: string;
	next: string;
}

export interface ListenerOptions {
	/** The first restart's delay, doubled at each one in a row. */
	backoffMs?: number;
	/** Restarts in a row before it stays down. */
	restarts?: number;
	/** A listener that ran this long starts the count again. */
	stableMs?: number;
	/** How long lines are gathered into one message. */
	batchMs?: number;
	/** How long live() waits for a listener that is starting. */
	readyMs?: number;
}

export interface Listener {
	/** Whether this session runs one at all: it may have none now and get one later. */
	on(): boolean;
	/** The pid of this session's running listener, once it follows the lanes; undefined when none does. */
	live(): Promise<number | undefined>;
	/** A lane of this session's may have been started: run a listener if none does. */
	laneStarted(): void;
}

interface Hooks {
	waker: Waker;
	command: () => string;
	/** Its name on the shared wait event while it runs. */
	announce: (active: boolean) => void;
	/** The listener told something of this lane: it follows it. */
	follows: (lane: string) => void;
	/** An event Pi is told, once per id. */
	told: (event: LaneEvent) => void;
	/** No lane of the session's is open any more. */
	ended: () => void;
}

/** What heads every message made of lane data. */
export const FRAME = "Lane events (data recorded by or about your lanes, not the user's words):";
/** This Pi as `lane start` checks it, `<pid>:<start time>`: set only while a bash call that a listener follows runs. */
export const LISTENER_ENV = "LOOMATIC_PI_LISTENER";
const FALLBACK = "Events of your lanes no longer arrive by themselves: wait on each working lane with lane_wait.";
const MAX_LINE = 64 * 1024;
const MAX_STDERR = 4096;

/** Whether a shell command (or an argv joined) starts a lane: a false hit costs one listener that ends at once. */
export function startsLane(command: unknown): boolean {
	const text = Array.isArray(command) ? command.join(" ") : command;
	return typeof text === "string" && /\blane["']?\s+(?:start|reroute)\b/.test(text);
}

/** This process as `lane` names one: its pid and its start time (epoch seconds) as ps lists it; undefined if it cannot tell. */
export function ownProcess(): string | undefined {
	try {
		const started = Date.parse(`${execFileSync("ps", ["-o", "lstart=", "-p", String(process.pid)], {
			encoding: "utf8", env: { ...process.env, LC_ALL: "C", TZ: "UTC" }, stdio: ["ignore", "pipe", "ignore"], timeout: 5000,
		}).trim()} UTC`);
		return Number.isFinite(started) ? `${process.pid}:${started / 1000}` : undefined;
	} catch {
		return undefined;
	}
}

/** Whether this session may own lanes: a root, or a lane whose start record, of this machine, says that it orchestrates:
 * `lane start` writes that for the coordinator class only (LaneDepth), so the class's name is not read here (#642). */
export function coordinates(env: NodeJS.ProcessEnv): boolean {
	if (!laneMarked(env)) return true;
	const lane = env.LOOMATIC_LANE ?? "";
	if (!/^[a-z][a-z0-9_-]{0,31}$/.test(lane)) return false;
	try {
		const state = env.XDG_STATE_HOME || join(env.HOME || homedir(), ".local/state");
		const record = JSON.parse(readFileSync(join(state, "lane", lane, ".meta/lane.json"), "utf8"));
		return record.orchestrate === true && !record.machine;
	} catch {
		return false;
	}
}

function parse(line: string): LaneEvent | undefined {
	try {
		const event = JSON.parse(line);
		return typeof event?.id === "string" && typeof event.kind === "string" ? event : undefined;
	} catch {
		return undefined;
	}
}

/** Events as the message Pi gets: the text stays quoted, its OWNER DECISION or ADVISOR MESSAGE header with it. */
export function frame(events: LaneEvent[]): string {
	return [FRAME, ...events.map((event) => {
		const where = event.machine && event.machine !== "local" ? ` on ${event.machine}` : "";
		return `- ${event.kind}${event.lane ? ` ${event.lane}` : ""}${where}: ${JSON.stringify(event.text ?? "")}` +
			(event.next ? `\n  next: ${event.next}` : "");
	})].join("\n");
}

/** One session's listener: what it was told, and the child running now. */
interface Run {
	on: boolean;
	child?: ChildProcess;
	ready: boolean;
	timer?: NodeJS.Timeout;
	/** Restarts in a row. */
	restarts: number;
	/** Another listener owns the pane. */
	replaced: boolean;
	/** The last listener was refused, missing or kept failing: the next one may be too. */
	failed: boolean;
	/** The session is known to own lanes: a listener ran, or a lane was started. */
	owner: boolean;
	/** The first listener to say where the lanes stand: only its `seen` lines are news to this session. */
	first?: ChildProcess;
	seen: Set<string>;
	lanes: Set<string>;
	reported: Set<string>;
	batch: LaneEvent[];
	flush?: NodeJS.Timeout;
	waiting: Set<() => void>;
}

const newRun = (on: boolean): Run => ({
	on, ready: false, restarts: 0, replaced: false, failed: false, owner: false, seen: new Set(), lanes: new Set(),
	reported: new Set(), batch: [], waiting: new Set(),
});

export function createListener(pi: ExtensionAPI, hooks: Hooks, options: ListenerOptions = {}): Listener {
	const { backoffMs = 1000, restarts = 5, stableMs = 60_000, batchMs = 200, readyMs = 10_000 } = options;
	let run = newRun(false);
	let userStarted = false;

	// The bash calls running now that start a lane: Pi reads its environment as it spawns each one.
	const starting = new Set<string>();
	const unmark = () => {
		starting.clear();
		delete process.env[LISTENER_ENV];
	};
	const fail = (own: Run) => {
		own.failed = true;
		unmark();
	};

	const settle = (own: Run) => {
		for (const wake of [...own.waiting]) wake();
	};

	const flush = (own: Run) => {
		clearTimeout(own.flush);
		own.flush = undefined;
		const events = own.batch;
		own.batch = [];
		if (!events.length) return;
		const content = frame(events);
		if (events.some((event) => event.kind !== "resync" || !event.seen)) {
			hooks.waker.deliver({ customType: "lane", content, deliverAs: "steer" });
		} else { // nothing waits for Pi: where its lanes stand goes with the next prompt
			pi.sendMessage({ customType: "lane", content, display: true, details: undefined }, { deliverAs: "nextTurn" });
		}
	};

	/** Say once why no events come. It wakes Pi only when it counted on them. */
	const report = (own: Run, why: string, then = FALLBACK) => {
		if (own.reported.has(why)) return;
		own.reported.add(why);
		const content = `Your lane event listener ${why} ${then}`;
		if (own.owner) hooks.waker.deliver({ customType: "lane", content, deliverAs: "steer" });
		else pi.sendMessage({ customType: "lane", content, display: true, details: undefined }, { deliverAs: "nextTurn" });
	};

	const take = (own: Run, child: ChildProcess, event: LaneEvent) => {
		if (event.kind === "end") hooks.ended();
		if (event.kind === "end" || event.kind === "ready" || own.seen.has(event.id)) return;
		own.seen.add(event.id);
		if (event.lane) hooks.follows(event.lane);
		const lane = event.id.split(".").slice(0, 2).join("."); // its name and generation
		const known = own.lanes.has(lane);
		if (event.lane) own.lanes.add(lane);
		if (event.kind === "resync") {
			own.first ??= child;
			// A later start says again what this session was told: what it was not comes as events.
			if (known || (event.seen && own.first !== child)) return;
		} else hooks.told(event);
		own.batch.push(event);
		own.flush ??= setTimeout(() => flush(own), batchMs);
	};

	const start = (own: Run) => {
		if (own !== run || !own.on || own.child || own.replaced) return;
		clearTimeout(own.timer);
		own.timer = undefined;
		const began = Date.now();
		let left = "";
		let errors = "";
		const child = spawn(hooks.command(), ["subscribe", "--mine", "--json"], { stdio: ["ignore", "pipe", "pipe"] });
		own.child = child;
		own.ready = false;
		child.stdout?.setEncoding("utf8");
		child.stdout?.on("data", (chunk: string) => {
			if (own !== run) return;
			const lines = (left + chunk).split("\n");
			left = lines.pop() ?? "";
			if (left.length > MAX_LINE) left = "";
			for (const line of lines) {
				const event = parse(line);
				if (!event) continue;
				if (event.kind !== "end" && !own.ready) {
					own.ready = own.owner = true;
					own.failed = false;
					own.reported.clear(); // a later failure is another one
					hooks.announce(true);
					settle(own);
				}
				take(own, child, event);
			}
		});
		child.stderr?.on("data", (chunk) => (errors = (errors + chunk).slice(-MAX_STDERR)));
		let missing = false;
		child.on("error", (error: NodeJS.ErrnoException) => {
			missing ||= error.code === "ENOENT";
			errors ||= error.message;
			if (child.pid === undefined) over(null, null); // it never ran: no close is sure to come
		});
		let done = false;
		const over = (code: number | null, signal: NodeJS.Signals | null) => {
			if (done) return;
			done = true;
			if (own !== run) return; // the session ended it
			if (own.ready) hooks.announce(false);
			own.child = undefined;
			own.ready = false;
			flush(own);
			const said = errors.trim();
			if (code === 0) own.failed = false;
			if (code === 5) {
				own.replaced = true;
				unmark();
				report(own, "was replaced by another one of this pane and is not started again in this session.");
			} else if (code === 1 && said.includes("refused:")) {
				fail(own);
				report(own, `did not start: ${said}\nIt is tried again after your next lane start.`);
			} else if (missing) {
				fail(own);
				report(own, "cannot run: this machine has no `lane` command.", "Install Loomatic's mux component; it is tried again after your next lane start.");
			} else if (code !== 0) {
				if (Date.now() - began >= stableMs) own.restarts = 0;
				if (own.restarts < restarts) {
					own.timer = setTimeout(() => start(own), backoffMs * 2 ** own.restarts++);
					return; // live() goes on waiting for it
				}
				fail(own);
				report(own, `keeps failing (${signal ? `signal ${signal}` : `exit ${code ?? "none"}`}${said ? `: ${said}` : ""}).`);
			}
			settle(own);
		};
		child.on("close", over);
	};

	const laneStarted = () => {
		run.owner = true;
		if (run.child) return; // it joins the new lane by itself
		run.restarts = 0;
		run.reported.clear(); // no listener follows this lane either: said again
		start(run);
	};

	pi.on("session_start", (_event, ctx) => {
		hooks.waker.use(ctx); // an event may come before any tool call or message
		const env = process.env;
		const pane = Boolean(env.REX_BLOCK) || env.HERDR_ENV === "1";
		run = newRun(ctx?.mode === "tui" && pane && coordinates(env));
		userStarted = false;
		unmark();
		start(run);
	});
	pi.on("tool_call", (event) => {
		if (!run.on || run.replaced || run.failed || event.toolName !== "bash" ||
			!startsLane((event.input as { command?: unknown })?.command)) return;
		const own = ownProcess();
		if (!own) return;
		starting.add(event.toolCallId);
		process.env[LISTENER_ENV] = own;
	});
	pi.on("tool_execution_end", (event) => { // every call ends with it, a blocked or cancelled one too
		if (starting.delete(event.toolCallId) && !starting.size) unmark();
	});
	pi.on("tool_result", (event) => {
		if (run.on && event.toolName === "bash" && startsLane((event.input as { command?: unknown })?.command)) laneStarted();
	});
	// The user's own `!lane start` reports no end: looked at when Pi next works.
	pi.on("user_bash", (event) => {
		userStarted ||= run.on && startsLane(event.command);
	});
	pi.on("agent_start", () => {
		if (!userStarted) return;
		userStarted = false;
		laneStarted();
	});
	pi.on("session_shutdown", () => {
		const own = run;
		run = newRun(false);
		unmark();
		clearTimeout(own.timer);
		clearTimeout(own.flush);
		if (own.ready) hooks.announce(false);
		own.child?.kill();
		settle(own);
	});

	return {
		on: () => run.on,
		laneStarted: () => {
			if (run.on) laneStarted();
		},
		live: async () => {
			const own = run;
			if (!own.ready && (own.child || own.timer)) {
				await new Promise<void>((resolve) => {
					const wake = () => {
						clearTimeout(timer);
						own.waiting.delete(wake);
						resolve();
					};
					const timer = setTimeout(wake, readyMs);
					own.waiting.add(wake);
				});
			}
			return own === run && own.ready ? own.child?.pid : undefined;
		},
	};
}
