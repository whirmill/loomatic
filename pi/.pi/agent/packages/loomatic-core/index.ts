/**
 * Wake Pi from outside: Pi has no background command that starts a turn.
 * - lane_wait (coordinators only): send to a delegated lane (Herdr or Rex) and wake Pi when it settles.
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
import { inLane } from "./lane-authority.ts";
import { createWaker } from "./wake.ts";

// Every running wait is announced on this event, {active, lane, label}: lane_wait's (lane = the lane name) and
// job_wait's (lane = "job-<name>"). herdr-status.ts shows them in Herdr's sidebar, rex-status.ts as Rex child
// records.
export const WAIT_EVENT = "mux:lane-wait";
const JOB_NAME = /^[a-z][a-z0-9-]{0,27}$/;

// The lane engine owns submission, the two-phase wait and replacement, and mux-job (mux component) the job
// and its wait; this package only runs them in the foreground and wakes Pi. It runs the neutral `lane` (mux
// component: herdr-lane on Herdr, the Rex backend on Rex), else herdr-lane (herdr component) where no `lane`
// is installed.
const LOCAL_LANE = join(homedir(), ".local/bin/lane");
const LOCAL_HERDR_LANE = join(homedir(), ".local/bin/herdr-lane");
const laneCommand = () => [LOCAL_LANE, LOCAL_HERDR_LANE].find((file) => existsSync(file)) ?? "herdr-lane";
const LOCAL_JOB = join(homedir(), ".local/bin/mux-job");
const waits = new Map<string, ChildProcess>();
const jobWaits = new Map<string, ChildProcess>();

export default function (pi: ExtensionAPI) {
	const waker = createWaker(pi);
	const deliver = waker.deliver;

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
					if (jobWaits.get(name) !== child) return;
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
		const running = [...waits.entries(), ...[...jobWaits.entries()].map(([name, child]) => [`job-${name}`, child] as const)];
		waits.clear();
		jobWaits.clear();
		waker.clear();
		for (const [lane, child] of running) {
			child.kill();
			pi.events.emit(WAIT_EVENT, { active: false, lane });
		}
	});

	// A delegated lane is never a coordinator: lane start exports LOOMATIC_LANE before Pi runs, so a lane registers
	// no lane_wait, nor does an unnamed or pre-rename one (inLane). job_wait and the sibling bridges still load.
	if (inLane(process.env)) return;
	pi.registerTool(defineTool({
		name: "lane_wait",
		label: "Lane wait",
		description: "Send to a delegated lane (Herdr or Rex) and/or wait for it, in the background, and return at once. With `prompt` it submits that text first (use it for every prompt or relayed reply); without, it re-arms the wait (after answering a dialog with send-keys, or after an inspected timeout). The lane gets up to 20 s to resume, so a stale dialog state does not end the wait; when it settles (idle, done or blocked), times out or fails, a follow-up message wakes you; with `result_file` it ends at the file's final RESULT: line, at blocked or at the timeout instead. A checkpoint the lane records (`lane checkpoint`, or a `checkpoint_file` line) also wakes you with a CHECKPOINT outcome while the lane keeps working: act on it, then call again without `prompt` to re-arm. Your turn ends after this call; calling it again without `prompt`, `result_file` or `checkpoint_file` for an armed lane changes nothing.",
		parameters: Type.Object({
			lane: Type.String({ description: "The lane's name (its agent name) or pane ID" }),
			prompt: Type.Optional(Type.String({ description: "Text to submit to the lane before waiting" })),
			result_file: Type.Optional(Type.String({ description: "Absolute path of the lane's result file, for a lane that went idle while its own background job still runs: the wait ends when the file ends with a RESULT: line or the lane is blocked, not when it goes idle or done; it replaces an armed wait" })),
			checkpoint_file: Type.Optional(Type.String({ description: "Absolute path of a progress file the lane writes: a line matching checkpoint_pattern appended after the last send wakes you as a checkpoint" })),
			checkpoint_pattern: Type.Optional(Type.String({ description: "Regular expression for checkpoint_file lines (default ^CHECKPOINT)" })),
			timeout_minutes: Type.Optional(Type.Number({ description: "Bound for the wait, sized to the task (default 60)" })),
		}),
		async execute(_toolCallId, params, _signal, _onUpdate, ctx) {
			waker.use(ctx);
			const minutes = params.timeout_minutes ?? 60;
			if (!(minutes > 0)) throw new Error("timeout_minutes must be positive");
			const lane = params.lane;
			// `terminate` ends the turn after this tool batch: the wake arrives as a follow-up
			// only once the turn is over, and some models keep calling instead of stopping.
			if (params.prompt === undefined && params.result_file === undefined && params.checkpoint_file === undefined
				&& waits.has(lane)) {
				return {
					content: [{ type: "text", text: `Already armed for ${lane}; the turn ends now and a message wakes you.` }],
					details: undefined,
					terminate: true,
				};
			}
			waits.get(lane)?.kill();
			const args = [...(params.prompt === undefined ? ["wait", lane] : ["send", lane, params.prompt]),
				...(params.result_file === undefined ? [] : ["--until-file", params.result_file]),
				...(params.checkpoint_file === undefined ? [] : ["--checkpoint-file", params.checkpoint_file]),
				...(params.checkpoint_pattern === undefined ? [] : ["--checkpoint-pattern", params.checkpoint_pattern])];
			const command = laneCommand();
			const child = spawn(command,
				[...args, "--timeout-min", String(minutes), "--foreground"], { stdio: ["ignore", "pipe", "pipe"] });
			let output = "";
			let failure = "";
			child.stdout?.on("data", (chunk) => (output += chunk));
			child.stderr?.on("data", (chunk) => (failure += chunk));
			child.on("error", (error) => (failure = error.message));
			// A replaced or shut-down wait is no longer the lane's current one and stays silent, and so
			// does one a newer send or wait from elsewhere replaced (exit 5, the lane engine's REPLACED_EXIT);
			// any other end, a signal, a checkpoint (exit 4, its outcome on stdout) or a wait not armed over an
			// unacknowledged result (exit 2, on stdout) included, wakes the coordinator.
			child.on("close", (code, signal) => {
				if (waits.get(lane) !== child) return;
				waits.delete(lane);
				pi.events.emit(WAIT_EVENT, { active: false, lane });
				if (code === 5) return;
				const content = output.trim() || `Lane ${lane}: ${basename(command)} failed (${signal ? `signal ${signal}` : `exit ${code}`}${failure.trim() ? `: ${failure.trim()}` : ""}). Inspect the lane and its pane.`;
				deliver({ customType: "herdr-lane", content, deliverAs: "followUp" });
			});
			waits.set(lane, child);
			pi.events.emit(WAIT_EVENT, {
				active: true,
				lane,
				label: params.result_file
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
