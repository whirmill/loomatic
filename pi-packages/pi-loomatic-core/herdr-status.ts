/**
 * Show what Pi is doing in Herdr: the Herdr counterpart of rex-status.ts, which tells Rex over OSC 7501.
 *
 * Herdr's own Pi integration (herdr-agent-state.ts) reports only the state (working, idle, blocked). This
 * reports display metadata on Pi's pane (`pane.report_metadata`, source loomatic:pi-status), as tokens a
 * sidebar row shows as `$activity` (herdr/.config/herdr/config.toml, rows_by_agent.pi):
 * - activity: "Thinking" or the running tool, from the allowlist in activity.ts (never arguments), while a run
 *   is active; then " · waiting: <names>" when waits run; only the waits when idle;
 * - waits: the lane and job waits running for this session (lane_wait, job_wait), heard on the shared
 *   `mux:lane-wait` event ({active, lane, label}) that rex-status.ts also draws as Rex child records.
 * Herdr has no child records: the waits are one line (docs/loomux.md records the gap).
 *
 * Only in TUI mode inside a Herdr pane (HERDR_ENV=1, HERDR_SOCKET_PATH, HERDR_PANE_ID); PI_HERDR_STATUS=0
 * turns it off. Reports are coalesced (the latest wins) and cleared at shutdown.
 */
import net from "node:net";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";
import { MAX_ACTIVITY_CHARS, oneLine, toolActivity } from "./activity.ts";

export const WAIT_EVENT = "mux:lane-wait";
export const SOURCE = "loomatic:pi-status";
const INTEGRATION_SOURCE = "herdr:pi"; // herdr-agent-state.ts: these tokens describe that agent
const MAX_WAITS_CHARS = 120;

export interface WaitEvent { active: boolean; lane: string; label?: string }
export type Tokens = Record<string, string | null>;
export interface HerdrStatusOptions {
	env?: NodeJS.ProcessEnv;
	send?: (request: Record<string, unknown>) => Promise<void>;
	cwd?: () => string;
	home?: string;
}

export function enabled(env: NodeJS.ProcessEnv): boolean {
	return env.HERDR_ENV === "1" && Boolean(env.HERDR_SOCKET_PATH) && Boolean(env.HERDR_PANE_ID) && env.PI_HERDR_STATUS !== "0";
}

/** The tokens for this state: null clears one. */
export function tokensFor(running: boolean, tools: string[], waits: string[]): Tokens {
	const waiting = waits.length ? oneLine(`waiting: ${waits.join(", ")}`, MAX_WAITS_CHARS)! : null;
	let doing: string | null = null;
	if (running) {
		const latest = tools.at(-1);
		doing = latest ? (tools.length > 1 ? `${latest} (+${tools.length - 1} more)` : latest) : "Thinking";
		doing = oneLine(doing, MAX_ACTIVITY_CHARS)!;
	}
	const activity = doing && waiting ? `${doing} · ${waiting}` : doing ?? waiting;
	return { activity, waits: waiting };
}

function socketSend(path: string): (request: Record<string, unknown>) => Promise<void> {
	return (request) => new Promise((resolve) => {
		let done = false;
		const finish = () => {
			if (done) return;
			done = true;
			clearTimeout(timer);
			socket.destroy();
			resolve();
		};
		const socket = net.createConnection(path);
		socket.on("error", finish);
		socket.on("connect", () => socket.write(`${JSON.stringify(request)}\n`));
		socket.on("data", finish);
		socket.on("end", finish);
		const timer = setTimeout(finish, 1500);
		timer.unref?.();
	});
}

export function createHerdrStatus(options: HerdrStatusOptions = {}) {
	const env = options.env ?? process.env;
	return function herdrStatus(pi: ExtensionAPI): void {
		if (!enabled(env)) return;
		const pane = env.HERDR_PANE_ID!;
		const send = options.send ?? socketSend(env.HERDR_SOCKET_PATH!);
		const cwd = options.cwd ?? (() => process.cwd());
		let root = false;
		let running = false;
		const tools = new Map<string, string>();
		const waits = new Map<string, string>();
		let sent = JSON.stringify({ activity: null, waits: null });
		let queued: Tokens | undefined;
		let draining: Promise<void> | undefined;
		let seq = Date.now() * 1000;

		// One drain at a time; every caller gets the running one, so awaiting it waits until the latest tokens
		// (those queued while a send was in flight included) have gone out. The loop's last check of `queued` and
		// the reset run in one step, so nothing queued in between is left behind.
		const drain = (): Promise<void> => {
			draining ??= (async () => {
				await undefined; // the body runs after `draining` is assigned
				try {
					while (queued) {
						const tokens = queued;
						queued = undefined;
						try {
							await send({
								id: `${SOURCE}:${Date.now()}:${Math.random().toString(36).slice(2)}`,
								method: "pane.report_metadata",
								params: { pane_id: pane, source: SOURCE, applies_to_source: INTEGRATION_SOURCE, seq: ++seq, tokens },
							});
						} catch {
							// a lost report: the next one carries the whole state
						}
					}
				} finally {
					draining = undefined;
				}
			})();
			return draining;
		};
		const publish = () => {
			if (!root) return;
			const tokens = tokensFor(running, [...tools.values()], [...waits.keys()]);
			const text = JSON.stringify(tokens);
			if (text === sent) return;
			sent = text;
			queued = tokens;
			void drain();
		};

		pi.events.on(WAIT_EVENT, (raw: unknown) => {
			const event = raw as Partial<WaitEvent> | undefined;
			const lane = oneLine(event?.lane, 40);
			if (!lane) return;
			if (event?.active) waits.set(lane, oneLine(event.label) ?? lane);
			else waits.delete(lane);
			publish();
		});
		pi.on("session_start", (_event, ctx) => {
			// TUI only, as Herdr's integration: RPC, JSON and print modes have no pane to show.
			if ((ctx as { mode?: string } | undefined)?.mode !== "tui") return;
			root = true;
			running = (ctx as { isIdle?: () => boolean }).isIdle?.() === false;
			publish();
		});
		pi.on("agent_start", () => {
			running = true;
			publish();
		});
		pi.on("tool_execution_start", (event) => {
			const call = event as { toolCallId: string; toolName: string; args?: unknown };
			tools.set(call.toolCallId, toolActivity(call.toolName, call.args, cwd(), options.home));
			publish();
		});
		pi.on("tool_execution_end", (event) => {
			tools.delete((event as { toolCallId: string }).toolCallId);
			publish();
		});
		pi.on("agent_settled", (_event, ctx) => {
			if ((ctx as { isIdle?: () => boolean } | undefined)?.isIdle?.() === false) return;
			running = false;
			tools.clear();
			publish();
		});
		pi.on("session_shutdown", async () => {
			running = false;
			tools.clear();
			waits.clear();
			publish();
			await drain();
			root = false;
		});
	};
}

export default createHerdrStatus();
