/**
 * Wake Pi from outside: Pi has no background command that starts a turn.
 * - the session's lane event listener (listener.ts, a coordinator's): every event of its lanes arrives as a message.
 * - lane_wait (every session but a lane that does not coordinate: `lane start` excludes it there, #642): send to a
 *   delegated lane (Herdr or Rex) and wake Pi when it settles. While the listener follows the lane it only sends: the
 *   listener tells the outcome.
 * - job_wait (everywhere, delegated lanes included): wait on loomux-job background jobs without ending
 *   the turn; each completion arrives as a steer while Pi works, or starts a turn when it is idle.
 * - job_run (in a Rex or Herdr pane): start a loomux-job job and, by default, arm job_wait's watcher on it.
 * Lost-wake guard: a wake queued while Pi works is dropped when the queue is cleared (Esc, or Alt+Up
 * restoring the queue to the editor, clears custom messages with it), so a wake not yet seen in the
 * conversation (message_end) when the agent settles is sent again.
 */
import { spawn, type ChildProcess } from "node:child_process";
import { existsSync } from "node:fs";
import { homedir } from "node:os";
import { basename, join } from "node:path";
import { Type } from "@earendil-works/pi-ai";
import { defineTool, type ExtensionAPI } from "@earendil-works/pi-coding-agent";
import { createListener, FRAME, startsLane, type ListenerOptions } from "./listener.ts";
import { createWaker } from "./wake.ts";

// Every running wait is announced on this event, {active, lane, label}: lane_wait's (lane = the lane name) and
// job_wait's (lane = "job-<name>"). herdr-status.ts shows them in Herdr's sidebar, rex-status.ts as Rex child
// records.
export const WAIT_EVENT = "mux:lane-wait";
const JOB_NAME = /^[a-z][a-z0-9-]{0,27}$/;
// A Rex or Herdr pane, where loomux-job opens its window or tab.
const inMux = (env = process.env) => Boolean(env.REX_BLOCK) || env.HERDR_ENV === "1";

// The lane engine owns submission, the two-phase wait and replacement, and loomux-job (mux component) the job
// and its wait; this package only runs them in the foreground and wakes Pi. It runs `lane` (mux component, the
// lane engine on Rex and Herdr): ~/.local/bin/lane, else `lane` on PATH.
const LOCAL_LANE = join(homedir(), ".local/bin/lane");
const laneCommand = () => (existsSync(LOCAL_LANE) ? LOCAL_LANE : "lane");
// loomux-job (mux component): ~/.local/bin/loomux-job, else loomux-job on PATH.
const jobCommand = () => [join(homedir(), ".local/bin/loomux-job")].find((local) => existsSync(local)) ?? "loomux-job";

// The running waits of one session: every live lane_wait child per lane, each until its own close, and one
// job_wait child per job; the jobs that start a lane; one reminder per lane the listener follows. Session shutdown
// starts a new generation, so a late close of an older one stays silent.
interface Session {
	waits: Map<string, Set<ChildProcess>>;
	jobWaits: Map<string, ChildProcess>;
	laneJobs: Set<string>;
	reminders: Map<string, Reminder>;
}
/** When Pi is told that a followed lane said nothing: the bound a wait's timeout is elsewhere. */
interface Reminder { minutes: number; timer: NodeJS.Timeout }
const newSession = (): Session => ({ waits: new Map(), jobWaits: new Map(), laneJobs: new Set(), reminders: new Map() });
const MAX_TIMER_MS = 2 ** 31 - 1;

/** A `lane` command run to its end: its exit and what it printed. */
function runLane(args: string[]): Promise<{ code: number | null; output: string; said: string }> {
	return new Promise((resolve) => {
		const child = spawn(laneCommand(), args, { stdio: ["ignore", "pipe", "pipe"] });
		let output = "";
		let failure = "";
		child.stdout?.on("data", (chunk) => (output += chunk));
		child.stderr?.on("data", (chunk) => (failure += chunk));
		child.on("error", (error) => {
			failure += error.message;
			if (child.pid === undefined) resolve({ code: null, output, said: failure });
		});
		child.on("close", (code) => resolve({ code, output: output.trim(), said: [output, failure].map((text) => text.trim()).filter(Boolean).join("\n") }));
	});
}

export default function (pi: ExtensionAPI, options: { listener?: ListenerOptions } = {}) {
	const waker = createWaker(pi);
	const deliver = waker.deliver;
	let session = newSession();
	// `lane wait` children (their lane's prompt already sent) with their bound, and those the listener made needless.
	const plainWaits = new WeakMap<ChildProcess, number>();
	const superseded = new WeakSet<ChildProcess>();

	const forget = (own: Session, lane: string) => {
		clearTimeout(own.reminders.get(lane)?.timer);
		own.reminders.delete(lane);
	};
	// A lane may work for ever, or its state never be told (a Codex lane on Herdr stays `unknown`): the listener has no
	// event for that, so its silence is said once, `minutes` after the last event or lane_wait.
	const remind = (own: Session, lane: string, minutes: number) => {
		forget(own, lane);
		const reminder: Reminder = {
			minutes,
			timer: setTimeout(async () => {
				const rows = await laneRows();
				if (session !== own || own.reminders.get(lane) !== reminder) return; // an event came meanwhile
				own.reminders.delete(lane);
				const row = rows?.find((found) => found.lane === lane);
				if (rows && !row) return; // closed
				deliver({ customType: "lane", deliverAs: "steer", content: `${FRAME}\n- silent ${lane}: no event from ${lane} in ${minutes} min` +
					`${row?.state ? ` (its state now: ${JSON.stringify(row.state)})` : ""}; it may be stuck\n  next: lane read ${lane}` });
			}, Math.min(minutes * 60_000, MAX_TIMER_MS)),
		};
		own.reminders.set(lane, reminder);
	};

	const listener = createListener(pi, {
		waker,
		command: laneCommand,
		announce: (active) => pi.events.emit(WAIT_EVENT, { active, lane: "events", ...(active ? { label: "Listening to its lanes" } : {}) }),
		// A wait armed while no listener followed the lane would tell its outcome a second time. Its bound stays.
		follows: (lane) => {
			for (const child of session.waits.get(lane) ?? []) {
				const minutes = plainWaits.get(child);
				if (minutes === undefined || superseded.has(child)) continue;
				superseded.add(child);
				child.kill();
				remind(session, lane, minutes);
			}
		},
		told: ({ lane, kind }) => {
			const reminder = lane ? session.reminders.get(lane) : undefined;
			if (!lane || !reminder) return;
			if (kind === "result" || kind === "gone") forget(session, lane); // it owes nothing more
			else remind(session, lane, reminder.minutes);
		},
		ended: () => {
			for (const lane of [...session.reminders.keys()]) forget(session, lane);
		},
	}, options.listener);

	// One `loomux-job wait` child per job in this session's jobWaits, shared by job_wait and job_run: false when the
	// job is already waited on (nothing new runs).
	const armJobWait = (name: string, minutes: number): boolean => {
		const own = session;
		const jobWaits = own.jobWaits;
		if (jobWaits.has(name)) return false;
		const child = spawn(jobCommand(),
			["wait", name, "--foreground", "--timeout-min", String(minutes)], { stdio: ["ignore", "pipe", "pipe"] });
		let output = "";
		let failure = "";
		child.stdout?.on("data", (chunk) => (output += chunk));
		child.stderr?.on("data", (chunk) => (failure += chunk));
		child.on("error", (error) => (failure = error.message));
		// A wait stopped at shutdown stays silent; any other end, an error included, is the job's news.
		child.on("close", (code, signal) => {
			if (session !== own || jobWaits.get(name) !== child) return;
			jobWaits.delete(name);
			if (own.laneJobs.delete(name)) listener.laneStarted();
			pi.events.emit(WAIT_EVENT, { active: false, lane: `job-${name}` });
			const content = code === 0 && output.trim() ? output.trim()
				: `loomux-job wait ${name} failed (${signal ? `signal ${signal}` : `exit ${code}`})${failure.trim() ? `: ${failure.trim()}` : ""}${output.trim() ? `\n${output.trim()}` : ""}. Check it with loomux-job status ${name}.`;
			deliver({ customType: "loomux-job", content, deliverAs: "steer" });
		});
		jobWaits.set(name, child);
		pi.events.emit(WAIT_EVENT, { active: true, lane: `job-${name}`, label: `Waiting for job ${name}` });
		return true;
	};

	pi.registerTool(defineTool({
		name: "job_wait",
		label: "Job wait",
		description: "Wait in the background for loomux-job jobs (started with `loomux-job run <name> -- <command>`) and return at once: keep working. Each job's outcome (exit code, duration, last output lines, its RESULT: line, or a timeout) arrives as a message when it finishes: a steer while you work, a new turn when you are idle. Do not poll it with loomux-job status or sleep. Calling it again for a job already waited on changes nothing.",
		parameters: Type.Object({
			jobs: Type.Array(Type.String({ description: "loomux-job name" }), { minItems: 1, description: "Names of the jobs to wait for, each reported on its own" }),
			timeout_minutes: Type.Optional(Type.Number({ description: "Bound for each wait, sized to the job (default 60)" })),
		}),
		async execute(_toolCallId, params, _signal, _onUpdate, ctx) {
			waker.use(ctx);
			const minutes = params.timeout_minutes ?? 60;
			if (!(minutes > 0)) throw new Error("timeout_minutes must be positive");
			const names = [...new Set(params.jobs)];
			const bad = names.filter((name) => !JOB_NAME.test(name));
			if (bad.length) throw new Error(`not a loomux-job name: ${bad.join(", ")} (lowercase kebab, at most 28 characters)`);
			const armed: string[] = [];
			const already: string[] = [];
			for (const name of names) (armJobWait(name, minutes) ? armed : already).push(name);
			const parts = [];
			if (armed.length) parts.push(`Waiting for ${armed.join(", ")} (up to ${minutes} min each); each outcome arrives as a message.`);
			if (already.length) parts.push(`Already waiting for ${already.join(", ")}.`);
			parts.push("Keep working; do not poll.");
			return { content: [{ type: "text", text: parts.join(" ") }], details: undefined };
		},
	}));

	// Pi's model cannot background bash: job_run starts the job (`loomux-job run`, argv only, so a string goes through
	// `sh -c`) and, unless wait is false, arms job_wait's own watcher on it.
	pi.registerTool(defineTool({
		name: "job_run",
		label: "Job run",
		description: "Start a long command as a loomux-job job (own unfocused Rex window or Herdr tab) and return at once. With wait (default) its outcome arrives as a message, as with job_wait: keep working, do not poll. Rex/Herdr only.",
		parameters: Type.Object({
			name: Type.String({ description: "Job name, lowercase kebab" }),
			command: Type.Union([Type.String(), Type.Array(Type.String(), { minItems: 1 })], { description: "A string runs via sh -c, an array as argv" }),
			cwd: Type.Optional(Type.String({ description: "Directory (default: here)" })),
			wait: Type.Optional(Type.Boolean({ description: "Wait on it (default true)" })),
		}),
		async execute(_toolCallId, params, signal, _onUpdate, ctx) {
			waker.use(ctx);
			if (!inMux()) throw new Error("job_run needs a Rex or Herdr pane (REX_BLOCK or HERDR_ENV=1); run the command with bash instead");
			const name = params.name;
			if (!JOB_NAME.test(name)) throw new Error(`not a loomux-job name: ${name} (lowercase kebab, at most 28 characters)`);
			const command = params.command;
			const argv = typeof command === "string" ? ["sh", "-c", command] : command;
			const empty = typeof command === "string" ? !command.trim()
				: !Array.isArray(command) || !command.length || typeof command[0] !== "string" || !command[0].trim();
			if (empty) throw new Error("command is empty");
			const args = ["run", name, ...(params.cwd !== undefined ? ["--cwd", params.cwd] : []), "--", ...argv];
			const own = session; // a session_shutdown while loomux-job run starts must not arm a wait in the next session
			const started = await new Promise<{ code: number | null; stopped: string | null; failure: string; output: string }>((resolve) => {
				const child = spawn(jobCommand(), args, { cwd: ctx?.cwd || process.cwd(), stdio: ["ignore", "pipe", "pipe"], signal });
				let output = "";
				let failure = "";
				child.stdout?.on("data", (chunk) => (output += chunk));
				child.stderr?.on("data", (chunk) => (output += chunk));
				child.on("error", (error) => (failure = error.message));
				child.on("close", (code, stopped) => resolve({ code, stopped, failure, output: output.trim() }));
			});
			if (signal?.aborted) throw new Error(`job_run ${name} cancelled; job_wait ${name} or loomux-job status ${name} says whether it started`);
			if (started.code !== 0) {
				const how = started.stopped ? `stopped by ${started.stopped}` : `exit ${started.code}`;
				const said = [started.output, started.failure].filter(Boolean).join("\n");
				throw new Error(`loomux-job run ${name} failed (${how})${said ? `: ${said}` : ""}`);
			}
			if (session === own && startsLane(command)) own.laneJobs.add(name); // looked at once the job ended
			const next = params.wait === false ? `Not waited on: job_wait ${name} gets its outcome.`
				: session !== own ? `Not waited on: the session ended while it started; job_wait ${name} gets its outcome.`
				: `${armJobWait(name, 60) ? "Waiting for" : "Already waiting for"} ${name} (up to 60 min); its outcome arrives as a message. Keep working; do not poll.`;
			return { content: [{ type: "text", text: [started.output, next].filter(Boolean).join("\n") }], details: undefined };
		},
	}));

	pi.on("session_shutdown", async () => {
		const ended = session;
		session = newSession();
		waker.clear();
		for (const lane of [...ended.reminders.keys()]) forget(ended, lane);
		for (const [lane, children] of ended.waits) {
			for (const child of children) child.kill();
			pi.events.emit(WAIT_EVENT, { active: false, lane });
		}
		for (const [name, child] of ended.jobWaits) {
			child.kill();
			pi.events.emit(WAIT_EVENT, { active: false, lane: `job-${name}` });
		}
	});

	pi.registerTool(defineTool({
		name: "lane_wait",
		label: "Lane wait",
		description: "Send to a delegated lane (Herdr or Rex) and/or wait for it, in the background, and return at once. With `prompt` it submits that text first (use it for every prompt or relayed reply); with `brief` it submits the kickoff prompt of the lane's brief (`lane brief` wrote it) and waits on the brief's result file; `new_result` with `prompt` gives the task a new result file, named in the prompt, and waits on it; with none of them it re-arms the wait (after answering a dialog with send-keys, or after an inspected timeout). The wait follows the lane's current assignment: with a result file (from `brief` or `new_result`) it ends at the file's final RESULT: line, at blocked or at the timeout, never at idle; without one it ends when the lane settles (idle, done or blocked), times out or fails. The lane gets up to 20 s to resume, so a stale dialog state does not end the wait; a follow-up message wakes you with the outcome. A checkpoint the lane records (`lane checkpoint`) also wakes you with a CHECKPOINT outcome while the lane keeps working: act on it, then call again without `prompt` or `brief` to re-arm. In a coordinator whose lane events arrive by themselves it only submits (its answer says so) and `timeout_minutes` bounds the lane's silence: never re-arm there. Otherwise your turn ends after this call; calling it again without `prompt` or `brief` for an armed lane changes nothing.",
		parameters: Type.Object({
			lane: Type.String({ description: "The lane's name (its agent name) or pane ID" }),
			prompt: Type.Optional(Type.String({ description: "Text to submit to the lane before waiting" })),
			brief: Type.Optional(Type.Boolean({ description: "Submit the kickoff prompt of the lane's brief (written by `lane brief`) and wait on its result file; excludes prompt and new_result" })),
			new_result: Type.Optional(Type.Boolean({ description: "With prompt, a new task: allocate a new result file in the lane's directory, name it in the prompt and wait on it" })),
			timeout_minutes: Type.Optional(Type.Number({ description: "Bound for the wait, sized to the task (default 60)" })),
		}),
		async execute(_toolCallId, params, signal, _onUpdate, ctx) {
			waker.use(ctx);
			const minutes = params.timeout_minutes ?? 60;
			if (!(minutes > 0)) throw new Error("timeout_minutes must be positive");
			const lane = params.lane;
			const brief = params.brief === true;
			const newResult = params.new_result === true;
			// The lane engine refuses these too; refused here, the call fails at once instead of waking Pi later.
			if (brief && (params.prompt !== undefined || newResult)) {
				throw new Error("brief submits the brief's kickoff prompt and waits on its result file: it excludes prompt and new_result");
			}
			if (newResult && params.prompt === undefined) throw new Error("new_result names the new result file in the prompt: it needs prompt");
			const own = session;
			const waits = own.waits;
			const target = brief ? ["send", lane, "--brief"] : params.prompt === undefined ? ["wait", lane]
				: ["send", lane, params.prompt, ...(newResult ? ["--new-result"] : [])];
			// One background wait child for the lane: `argv` is its lane command, `label` what the wait event shows.
			const arm = (argv: string[], label: string) => {
				const command = laneCommand();
				const child = spawn(command,
					[...argv, "--timeout-min", String(minutes), "--foreground"], { stdio: ["ignore", "pipe", "pipe"] });
				if (argv[0] === "wait") plainWaits.set(child, minutes);
				let output = "";
				let failure = "";
				child.stdout?.on("data", (chunk) => (output += chunk));
				child.stderr?.on("data", (chunk) => (failure += chunk));
				child.on("error", (error) => (failure = error.message));
				// A wait of a shut-down session stays silent, and so does one a newer send or wait replaced (exit 5, the
				// lane engine's REPLACED_EXIT) or the listener made needless before it had an outcome (exit 0 or 4); any
				// other end of any live wait, an older one's included, a signal, a checkpoint (exit 4, its outcome on
				// stdout) or a refusal (exit 1 or 2) too, wakes the coordinator. The lane stays armed until its last live
				// wait closes.
				child.on("close", (code, signal) => {
					const children = waits.get(lane);
					if (session !== own || !children?.delete(child)) return;
					if (!children.size) {
						waits.delete(lane);
						pi.events.emit(WAIT_EVENT, { active: false, lane });
					}
					if (code === 5 || (superseded.has(child) && code !== 0 && code !== 4)) return;
					if (superseded.has(child) && code === 0) forget(own, lane); // it had its outcome after all
					const content = output.trim() || `Lane ${lane}: ${basename(command)} failed (${signal ? `signal ${signal}` : `exit ${code}`}${failure.trim() ? `: ${failure.trim()}` : ""}). Inspect the lane and its pane.`;
					deliver({ customType: "lane", content, deliverAs: "followUp" });
				});
				waits.set(lane, (waits.get(lane) ?? new Set()).add(child));
				pi.events.emit(WAIT_EVENT, { active: true, lane, label });
			};
			// `terminate` ends the turn after this tool batch: a wait's wake arrives as a follow-up
			// only once the turn is over, and some models keep calling instead of stopping.
			const answer = (text: string, terminate: boolean) => ({
				content: [{ type: "text" as const, text }], details: undefined, ...(terminate ? { terminate } : {}),
			});
			const armed = `Armed: a message wakes you when ${lane} settles or within ${minutes} min. The turn ends now.`;
			const already = `Already armed for ${lane}; the turn ends now and a message wakes you.`;

			// A wait the listener made needless is ending: it covers nothing.
			const waiting = () => [...(waits.get(lane) ?? [])].some((child) => !superseded.has(child));

			// The session has a listener, or gets one back: only the send is left to do, and a wait only on a lane it does not
			// follow now (another coordinator's, one on a machine its stream does not serve, none running). That wait is a
			// child of its own, never the send's, so that the listener's first line of the lane can stop it.
			if (listener.on()) {
				const pid = await unlessAborted(listener.live(), signal, `lane_wait ${lane} cancelled: nothing was sent`);
				if (session !== own) throw new Error(`lane_wait ${lane}: the session ended; nothing was sent`);
				const bound = `If none comes in ${minutes} min, a message says so.`;
				const work = (async () => {
					if (target[0] === "wait") {
						if (waiting()) return answer(already, true);
						if (pid !== undefined && await followed(lane, pid)) {
							if (session === own) remind(own, lane, minutes);
							return answer(`${lane} needs no wait: its events arrive by themselves as messages. ${bound} The turn ends now.`, true);
						}
					} else {
						const sent = await runLane([...target, "--no-wait"]);
						if (sent.code !== 0) throw new Error(`lane send ${lane} failed (exit ${sent.code ?? "none"})${sent.said ? `: ${sent.said}` : ""}`);
						if (pid !== undefined && sent.output.includes(`Your listener (pid ${pid}) carries on.`)) {
							if (session === own) remind(own, lane, minutes);
							return answer(`${sent.output}\nIts events arrive by themselves as messages: arm no wait and do not poll. ${bound} Go on, or end your turn.`, false);
						}
						if (session === own && waiting()) return answer(`${sent.output}\n${already}`, true);
					}
					if (session !== own) return answer(`No wait is armed on ${lane}: the session ended meanwhile.`, false);
					arm(["wait", lane], `Waiting for ${lane}${target[0] === "wait" ? "" : " (sent)"}`);
					return answer(armed, true);
				})();
				return await unlessAborted(work, signal, `lane_wait ${lane} cancelled; what it had begun goes on: lane status says whether the prompt was sent`);
			}
			if (target[0] === "wait" && waiting()) return answer(already, true);
			// A prior wait on the lane is never killed here: the lane engine replaces it (exit 5) or it delivers.
			arm(target, brief || newResult ? `Waiting for ${lane} (result)`
				: params.prompt !== undefined ? `Waiting for ${lane} (sent)` : `Waiting for ${lane}`);
			return answer(armed, true);
		},
	}));
}

interface LaneRow { lane?: string; state?: string; listened?: boolean; listener?: { pid?: number } | null }

/** `lane status --json`'s rows; undefined when it gives none. It takes no lane name, so it asks every machine. */
async function laneRows(): Promise<LaneRow[] | undefined> {
	const { code, output } = await runLane(["status", "--json"]);
	try {
		const rows = JSON.parse(output);
		return code === 0 && Array.isArray(rows) ? rows : undefined;
	} catch {
		return undefined;
	}
}

/** Whether the listener running as pid follows lane now: `listened` is of that lane, `listener` only of its coordinator. */
async function followed(lane: string, pid: number): Promise<boolean> {
	return (await laneRows())?.some((row) => row.lane === lane && row.listened === true && row.listener?.pid === pid) ?? false;
}

/** work's outcome, or an error at once when the call is cancelled: work itself is never cut short (a half-typed prompt). */
function unlessAborted<T>(work: Promise<T>, signal: AbortSignal | undefined, why: string): Promise<T> {
	if (!signal) return work;
	return new Promise((resolve, reject) => {
		const abort = () => reject(new Error(why));
		if (signal.aborted) abort();
		else signal.addEventListener("abort", abort, { once: true });
		work.then(resolve, reject).finally(() => signal.removeEventListener("abort", abort));
	});
}
