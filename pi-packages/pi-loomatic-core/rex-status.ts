/**
 * Report Pi's background lane and job waits to Rex (and any OSC 7501 terminal) as child
 * Program Status records (`id` + `title`) driven by the `mux:lane-wait` events of index.ts (lane_wait, job_wait).
 *
 * Pi 1.8.0's built-in ProgramStatusReporter natively owns the root OSC 7501 record (`idle`,
 * `working`, `blocked`, `done`, `error`, `"Compacting context"`, `app=pi`). This extension emits
 * zero root OSC 7501 records and registers no model tools, commands, flags, shortcuts, or root
 * lifecycle hooks.
 */
import { createHash } from "node:crypto";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";

export const LANE_WAIT_EVENT = "mux:lane-wait";

const APP_NAME = "pi";
const CONTROL_CHARS = /[\x00-\x1f\x7f-\x9f]+/g;
const ID_SEGMENT = /^[A-Za-z0-9_.+-]{1,32}$/;
const MAX_TITLE_BYTES = 192;
const MAX_MSG_BYTES = 2048;
const MAX_LABEL_CHARS = 80;
const MAX_CHILD_ID_BYTES = 32;

export interface OscProgramStatus {
	state: "idle" | "working" | "done" | "blocked" | "error" | "clear";
	id?: string;
	app?: string;
	kind?: "permission" | "question" | "auth";
	progress?: number;
	title?: string;
	msg?: string;
}

export interface LaneWaitEventPayload {
	active: boolean;
	lane: string;
	label?: string;
}

export interface RexStatusOptions {
	write?: (sequence: string) => void;
	env?: NodeJS.ProcessEnv;
	isTTY?: () => boolean;
}

export function isOsc7501Enabled(
	env: NodeJS.ProcessEnv = process.env,
	isTTY = Boolean(process.stdout.isTTY),
): boolean {
	if (env.PI_PROGRAM_STATUS === "0") return false;
	if (!isTTY) return false;
	return Boolean(env.REX_BLOCK) || env.PI_PROGRAM_STATUS === "1";
}

export function truncateUtf8(text: string, maxBytes: number): string {
	if (Buffer.byteLength(text, "utf8") <= maxBytes) return text;
	let bytes = 0;
	let end = 0;
	for (const char of text) {
		const size = Buffer.byteLength(char, "utf8");
		if (bytes + size > maxBytes) break;
		bytes += size;
		end += char.length;
	}
	return text.slice(0, end);
}

export function sanitizeSingleLine(text: string | undefined, maxChars?: number): string | undefined {
	if (typeof text !== "string") return undefined;
	const cleaned = text.replace(CONTROL_CHARS, " ").replace(/\s+/g, " ").trim();
	if (!cleaned) return undefined;
	if (maxChars !== undefined && cleaned.length > maxChars) {
		const chars = [...cleaned];
		if (chars.length > maxChars) {
			return `${chars.slice(0, Math.max(1, maxChars - 1)).join("").trimEnd()}…`;
		}
	}
	return cleaned;
}

export function laneChildId(lane: string): string {
	const raw = String(lane ?? "").trim() || "lane";
	const direct = `lane-${raw}`;
	if (ID_SEGMENT.test(direct) && Buffer.byteLength(direct, "utf8") <= MAX_CHILD_ID_BYTES) {
		return direct;
	}
	const hash = createHash("sha256").update(raw).digest("hex").slice(0, 6);
	const cleaned = raw
		.replace(/[^A-Za-z0-9_.+-]+/g, "-")
		.replace(/^-+|-+$/g, "");
	const prefix = "lane-";
	const suffix = `-${hash}`;
	const budget = MAX_CHILD_ID_BYTES - prefix.length - suffix.length;
	const core = cleaned.slice(0, budget).replace(/-+$/g, "") || "task";
	return `${prefix}${core}${suffix}`;
}

export function encodeProgramStatus(status: OscProgramStatus): string {
	if (status.state === "clear") {
		const pairs = ["state=clear"];
		if (status.id && ID_SEGMENT.test(status.id)) pairs.push(`id=${status.id}`);
		return `\x1b]7501;${pairs.join(":")}\x1b\\`;
	}
	const pairs = [`state=${status.state}`];
	if (status.app && ID_SEGMENT.test(status.app)) pairs.push(`app=${status.app}`);
	if (status.id && ID_SEGMENT.test(status.id)) pairs.push(`id=${status.id}`);
	if (status.state === "blocked" && status.kind) pairs.push(`kind=${status.kind}`);
	if (
		(status.state === "working" || status.state === "blocked") &&
		status.progress !== undefined &&
		Number.isFinite(status.progress)
	) {
		pairs.push(`progress=${Math.min(100, Math.max(0, Math.round(status.progress)))}`);
	}
	const title = sanitizeSingleLine(status.title);
	if (title) {
		const bounded = truncateUtf8(title, MAX_TITLE_BYTES);
		if (bounded) pairs.push(`title=${Buffer.from(bounded, "utf8").toString("base64")}`);
	}
	const msg = sanitizeSingleLine(status.msg);
	if (msg) {
		const bounded = truncateUtf8(msg, MAX_MSG_BYTES);
		if (bounded) pairs.push(`msg=${Buffer.from(bounded, "utf8").toString("base64")}`);
	}
	return `\x1b]7501;${pairs.join(":")}\x1b\\`;
}

export function createRexStatusExtension(options: RexStatusOptions = {}) {
	const write = options.write ?? ((seq: string) => {
		process.stdout.write(seq);
	});
	const env = options.env ?? process.env;
	const isTTY = options.isTTY ?? (() => Boolean(process.stdout.isTTY));

	return function rexStatusExtension(pi: ExtensionAPI): void {
		let active = false;
		const childSequences = new Map<string, string>();

		function clearAllChildren(): void {
			for (const id of childSequences.keys()) {
				write(encodeProgramStatus({ state: "clear", id }));
			}
			childSequences.clear();
		}

		pi.events.on(LANE_WAIT_EVENT, (raw) => {
			if (!active || !raw || typeof raw !== "object") return;
			const data = raw as Partial<LaneWaitEventPayload>;
			if (typeof data.lane !== "string" || !data.lane.trim()) return;
			const id = laneChildId(data.lane);
			if (data.active) {
				const title =
					sanitizeSingleLine(data.label, MAX_LABEL_CHARS) ??
					sanitizeSingleLine(`Waiting for ${data.lane}`, MAX_LABEL_CHARS) ??
					"Waiting for lane";
				const seq = encodeProgramStatus({
					state: "working",
					app: APP_NAME,
					id,
					title,
				});
				if (childSequences.get(id) === seq) return;
				childSequences.set(id, seq);
				write(seq);
				return;
			}
			if (childSequences.delete(id)) {
				write(encodeProgramStatus({ state: "clear", id }));
			}
		});

		pi.on("session_start", (_event, ctx) => {
			clearAllChildren();
			active = ctx?.mode === "tui" && isOsc7501Enabled(env, isTTY());
		});

		pi.on("session_shutdown", () => {
			clearAllChildren();
			active = false;
		});
	};
}

export default createRexStatusExtension();
