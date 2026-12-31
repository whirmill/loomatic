/**
 * A Pi lane's typed failure record (#644): `.meta/pi-failure.json` in the lane's own state directory, written by
 * pi-aliases.ts and read by the lane engine on both backends (its startup check, wait, watch and status). One atomic
 * file, 0600, replaced by rename, never appended:
 *
 *   {"v": 1, "generation", "at" (seconds), "attempt", "route" ("<provider>/<model>"), "class", "code"?, "resets_at"?,
 *    "message"}
 *
 * class is "configuration" (the alias gate refused the lane: never a quota, a login failure or a chain walk),
 * "entitlement" (a usage-limit code: the route's quota or plan), "throttle" (a rate limit: never quota) or
 * "unclassified". code and resets_at are the provider's own (allowlisted: a short code, a number), message Pi's error
 * text sanitized and capped. Only a lane whose start record here has kind pi and this generation writes it; the next
 * agent_start clears it, and an older attempt never replaces a newer one's record.
 */
import { existsSync, mkdirSync, readFileSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { homedir } from "node:os";
import path from "node:path";

export const FAILURE_FILE = "pi-failure.json";
export const FAILURE_CLASSES = ["configuration", "entitlement", "throttle", "unclassified"] as const;
export type FailureClass = (typeof FAILURE_CLASSES)[number];
const LANE_NAME = /^[A-Za-z0-9][A-Za-z0-9._-]*$/;
const MESSAGE_MAX = 1000;
const CODE = /^[a-z0-9_.:-]{1,64}$/i;

export interface Failure {
	attempt: number;
	route: string;
	class: FailureClass;
	code?: string;
	resetsAt?: number;
	message: string;
}

/** The lane this Pi runs as: its name and generation, or undefined outside a lane. */
export function laneOf(env: NodeJS.ProcessEnv = process.env): { lane: string; generation: string } | undefined {
	const lane = env.LOOMATIC_LANE ?? "";
	const generation = env.LOOMATIC_LANE_GENERATION ?? "";
	return LANE_NAME.test(lane) && generation ? { lane, generation } : undefined;
}

/** The lane's metadata directory: ${XDG_STATE_HOME:-~/.local/state}/lane/<lane>/.meta (the lane engine's). */
export function metaDir(lane: string, env: NodeJS.ProcessEnv = process.env): string {
	const state = env.XDG_STATE_HOME || path.join(env.HOME || homedir(), ".local/state");
	return path.join(state, "lane", lane, ".meta");
}

/** Whether this process is the lane's Pi: its start record here has kind pi and this generation. */
function ownLane(env: NodeJS.ProcessEnv): { lane: string; generation: string; dir: string } | undefined {
	const own = laneOf(env);
	if (!own) return undefined;
	const dir = metaDir(own.lane, env);
	try {
		const record = JSON.parse(readFileSync(path.join(dir, "lane.json"), "utf8"));
		if (record?.kind !== "pi" || String(record?.generation) !== own.generation) return undefined;
	} catch {
		return undefined;
	}
	return { ...own, dir };
}

/** Pi's error text made safe to keep: control characters dropped, credential shapes (Bearer tokens, JWTs, sk- keys,
 * mixed-case high-entropy tokens) redacted, capped; error codes and paths kept (PR #661 review B2). */
export function sanitize(text: string): string {
	const clean = String(text ?? "")
		.replace(/[\u0000-\u001f\u007f]+/g, " ")
		.replace(/\bBearer\s+\S+/gi, "[redacted]")
		.replace(/\beyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+(?:\.[A-Za-z0-9_-]+)?/g, "[redacted]") // a JWT
		.replace(/\bsk-[A-Za-z0-9_-]{8,}/g, "[redacted]") // an API key
		// a high-entropy token: mixed case and digits; never a lowercase snake_case code or a path's segments
		.replace(/[A-Za-z0-9_\-+=]{24,}/g, (run) => (/[A-Z]/.test(run) && /[a-z]/.test(run) && /[0-9]/.test(run) ? "[redacted]" : run))
		.replace(/\s+/g, " ")
		.trim();
	const bytes = Buffer.from(clean, "utf8");
	return bytes.length <= MESSAGE_MAX ? clean : bytes.subarray(0, MESSAGE_MAX).toString("utf8").replace(/\uFFFD+$/, "");
}

/** A provider's code, kept only when it is a short plain code. */
export function cleanCode(code: unknown): string | undefined {
	return typeof code === "string" && CODE.test(code) ? code : undefined;
}

let newest = 0; // the newest attempt this process wrote: an older one never replaces it

/** Writes the lane's failure record (atomic, 0600); false when this is no Pi lane's process or the attempt is older. */
export function writeFailure(failure: Failure, env: NodeJS.ProcessEnv = process.env, now = Date.now()): boolean {
	const own = ownLane(env);
	if (!own || failure.attempt < newest) return false;
	newest = failure.attempt;
	const entry: Record<string, unknown> = {
		v: 1,
		generation: own.generation,
		at: Math.round(now) / 1000,
		attempt: failure.attempt,
		route: failure.route,
		class: FAILURE_CLASSES.includes(failure.class) ? failure.class : "unclassified",
	};
	const code = cleanCode(failure.code);
	if (code) entry.code = code;
	if (typeof failure.resetsAt === "number" && Number.isFinite(failure.resetsAt) && failure.resetsAt > 0) {
		entry.resets_at = failure.resetsAt;
	}
	entry.message = sanitize(failure.message);
	mkdirSync(own.dir, { recursive: true, mode: 0o700 });
	const target = path.join(own.dir, FAILURE_FILE);
	const temporary = `${target}.${process.pid}.tmp`;
	writeFileSync(temporary, JSON.stringify(entry), { mode: 0o600 });
	renameSync(temporary, target);
	return true;
}

/** Clears the record (the next agent_start): a failure is about one turn. */
export function clearFailure(env: NodeJS.ProcessEnv = process.env): void {
	const own = ownLane(env);
	if (!own) return;
	const target = path.join(own.dir, FAILURE_FILE);
	if (existsSync(target)) rmSync(target, { force: true });
}

/** For tests: forget the newest attempt written. */
export function resetFailureState(): void {
	newest = 0;
}
