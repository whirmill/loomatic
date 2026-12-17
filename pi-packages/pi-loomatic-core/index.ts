/**
 * Wake Pi from outside: Pi has no background command that starts a turn.
 * - lane_wait (every session, delegated lanes included): send to a delegated lane (Herdr or Rex) and wake Pi when it
 *   settles.
 * - job_wait (everywhere, delegated lanes included): wait on mux-job background jobs without ending
 *   the turn; each completion arrives as a steer while Pi works, or starts a turn when it is idle.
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
import { createWaker } from "./wake.ts";

// Every running wait is announced on this event, {active, lane, label}: lane_wait's (lane = the lane name) and
// job_wait's (lane = "job-<name>"). herdr-status.ts shows them in Herdr's sidebar, rex-status.ts as Rex child
// records.
export const WAIT_EVENT = "mux:lane-wait";
const JOB_NAME = /^[a-z][a-z0-9-]{0,27}$/;

// The lane engine owns submission, the two-phase wait and replacement, and mux-job (mux component) the job
// and its wait; this package only runs them in the foreground and wakes Pi. It runs `lane` (mux component, the
// lane engine on Rex and Herdr): ~/.local/bin/lane, else `lane` on PATH.
const LOCAL_LANE = join(homedir(), ".local/bin/lane");
const laneCommand = () => (existsSync(LOCAL_LANE) ? LOCAL_LANE : "lane");
const LOCAL_JOB = join(homedir(), ".local/bin/mux-job");

// The running waits of one session: every live lane_wait child per lane, each until its own close, and one
// job_wait child per job. Session shutdown starts a new generation, so a late close of an older one stays silent.
interface Session { waits: Map<string, Set<ChildProcess>>; jobWaits: Map<string, ChildProcess> }
const newSession = (): Session => ({ waits: new Map(), jobWaits: new Map() });

export default function (pi: ExtensionAPI) {
	const waker = createWaker(pi);
	const deliver = waker.deliver;
	let session = newSession();

	pi.registerTool(defineTool({
		name: "job_wait",
		label: "Job wait",
		description: "Wait in the background for mux-job jobs (started with `mux-job run <name> -- <command>`) and return at once: keep working. Each job's outcome (exit code, duration, last output lines, its RESULT: line, or a timeout) arrives as a message when it finishes: a steer while you work, a new turn when you are idle. Do not poll it with mux-job status or sleep. Calling it again for a job already waited on changes nothing.",
		parameters: Type.Object({
			jobs: Type.Array(Type.String({ description: "mux-job name" }), { minItems: 1, description: "Names of the jobs to wait for, each reported on its own" }),
			timeout_minutes: Type.Optional(Type.Number({ description: "Bound for each wait, sized to the job (default 60)" })),
		}),
		async execute(_toolCallId, params, _signal, _onUpdate, ctx) {
			waker.use(ctx);
			const minutes = params.timeout_minutes ?? 60;
			if (!(minutes > 0)) throw new Error("timeout_minutes must be positive");
			const names = [...new Set(params.jobs)];
			const bad = names.filter((name) => !JOB_NAME.test(name));
			if (bad.length) throw new Error(`not a mux-job name: ${bad.join(", ")} (lowercase kebab, at most 28 characters)`);
			const armed: string[] = [];
			const already: string[] = [];
			const own = session;
			const jobWaits = own.jobWaits;
			for (const name of names) {
				if (jobWaits.has(name)) {
					already.push(name);
					continue;
				}
				const child = spawn(existsSync(LOCAL_JOB) ? LOCAL_JOB : "mux-job",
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
					pi.events.emit(WAIT_EVENT, { active: false, lane: `job-${name}` });
					const content = code === 0 && output.trim() ? output.trim()
						: `mux-job wait ${name} failed (${signal ? `signal ${signal}` : `exit ${code}`})${failure.trim() ? `: ${failure.trim()}` : ""}${output.trim() ? `\n${output.trim()}` : ""}. Check it with mux-job status ${name}.`;
					deliver({ customType: "mux-job", content, deliverAs: "steer" });
				});
				jobWaits.set(name, child);
				pi.events.emit(WAIT_EVENT, { active: true, lane: `job-${name}`, label: `Waiting for job ${name}` });
				armed.push(name);
			}
			const parts = [];
			if (armed.length) parts.push(`Waiting for ${armed.join(", ")} (up to ${minutes} min each); each outcome arrives as a message.`);
			if (already.length) parts.push(`Already waiting for ${already.join(", ")}.`);
			parts.push("Keep working; do not poll.");
			return { content: [{ type: "text", text: parts.join(" ") }], details: undefined };
		},
	}));

	pi.on("session_shutdown", async () => {
		const ended = session;
		session = newSession();
		waker.clear();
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
		description: "Send to a delegated lane (Herdr or Rex) and/or wait for it, in the background, and return at once. With `prompt` it submits that text first (use it for every prompt or relayed reply); with `brief` it submits the kickoff prompt of the lane's brief (`lane brief` wrote it) and waits on the brief's result file; `new_result` with `prompt` gives the task a new result file, named in the prompt, and waits on it; with none of them it re-arms the wait (after answering a dialog with send-keys, or after an inspected timeout). The lane gets up to 20 s to resume, so a stale dialog state does not end the wait; when it settles (idle, done or blocked), times out or fails, a follow-up message wakes you; with `result_file` it ends at the file's final RESULT: line, at blocked or at the timeout instead. A checkpoint the lane records (`lane checkpoint`) also wakes you with a CHECKPOINT outcome while the lane keeps working: act on it, then call again without `prompt` or `brief` to re-arm. Your turn ends after this call; calling it again without `prompt`, `brief` or `result_file` for an armed lane changes nothing.",
		parameters: Type.Object({
			lane: Type.String({ description: "The lane's name (its agent name) or pane ID" }),
			prompt: Type.Optional(Type.String({ description: "Text to submit to the lane before waiting" })),
			brief: Type.Optional(Type.Boolean({ description: "Submit the kickoff prompt of the lane's brief (written by `lane brief`) and wait on its result file; excludes prompt, new_result and result_file" })),
			new_result: Type.Optional(Type.Boolean({ description: "With prompt, a new task: allocate a new result file in the lane's directory, name it in the prompt and wait on it; excludes result_file" })),
			result_file: Type.Optional(Type.String({ description: "Absolute path of the lane's result file, for a lane that went idle while its own background job still runs: the wait ends when the file ends with a RESULT: line or the lane is blocked, not when it goes idle or done; it replaces an armed wait" })),
			timeout_minutes: Type.Optional(Type.Number({ description: "Bound for the wait, sized to the task (default 60)" })),
		}),
		async execute(_toolCallId, params, _signal, _onUpdate, ctx) {
			waker.use(ctx);
			const minutes = params.timeout_minutes ?? 60;
			if (!(minutes > 0)) throw new Error("timeout_minutes must be positive");
			const lane = params.lane;
			const brief = params.brief === true;
			const newResult = params.new_result === true;
			// The lane engine refuses these too; refused here, the call fails at once instead of waking Pi later.
			if (brief && (params.prompt !== undefined || newResult || params.result_file !== undefined)) {
				throw new Error("brief submits the brief's kickoff prompt and waits on its result file: it excludes prompt, new_result and result_file");
			}
			if (newResult && params.prompt === undefined) throw new Error("new_result names the new result file in the prompt: it needs prompt");
			if (newResult && params.result_file !== undefined) throw new Error("new_result allocates the result file: it excludes result_file");
			const own = session;
			const waits = own.waits;
			// `terminate` ends the turn after this tool batch: the wake arrives as a follow-up
			// only once the turn is over, and some models keep calling instead of stopping.
			if (params.prompt === undefined && !brief && params.result_file === undefined && waits.has(lane)) {
				return {
					content: [{ type: "text", text: `Already armed for ${lane}; the turn ends now and a message wakes you.` }],
					details: undefined,
					terminate: true,
				};
			}
			// A prior wait on the lane is never killed here: the lane engine replaces it (exit 5) or it delivers.
			const args = [...(brief ? ["send", lane, "--brief"] : params.prompt === undefined ? ["wait", lane] : ["send", lane, params.prompt]),
				...(newResult ? ["--new-result"] : []),
				...(params.result_file === undefined ? [] : ["--until-file", params.result_file])];
			const command = laneCommand();
			const child = spawn(command,
				[...args, "--timeout-min", String(minutes), "--foreground"], { stdio: ["ignore", "pipe", "pipe"] });
			let output = "";
			let failure = "";
			child.stdout?.on("data", (chunk) => (output += chunk));
			child.stderr?.on("data", (chunk) => (failure += chunk));
			child.on("error", (error) => (failure = error.message));
			// A wait of a shut-down session stays silent, and so does one a newer send or wait replaced (exit 5, the
			// lane engine's REPLACED_EXIT); any other end of any live wait, an older one's included, a signal, a
			// checkpoint (exit 4, its outcome on stdout) or a wait not armed over an unacknowledged result (exit 2,
			// on stdout) too, wakes the coordinator. The lane stays armed until its last live wait closes.
			child.on("close", (code, signal) => {
				const children = waits.get(lane);
				if (session !== own || !children?.delete(child)) return;
				if (!children.size) {
					waits.delete(lane);
					pi.events.emit(WAIT_EVENT, { active: false, lane });
				}
				if (code === 5) return;
				const content = output.trim() || `Lane ${lane}: ${basename(command)} failed (${signal ? `signal ${signal}` : `exit ${code}`}${failure.trim() ? `: ${failure.trim()}` : ""}). Inspect the lane and its pane.`;
				deliver({ customType: "lane", content, deliverAs: "followUp" });
			});
			waits.set(lane, (waits.get(lane) ?? new Set()).add(child));
			pi.events.emit(WAIT_EVENT, {
				active: true,
				lane,
				label: params.result_file || brief || newResult
					? `Waiting for ${lane} (result)`
					: params.prompt !== undefined
						? `Waiting for ${lane} (sent)`
						: `Waiting for ${lane}`,
			});
			return {
				content: [{ type: "text", text: `Armed: a message wakes you when ${lane} settles or within ${minutes} min. The turn ends now.` }],
				details: undefined,
				terminate: true,
			};
		},
	}));
}
