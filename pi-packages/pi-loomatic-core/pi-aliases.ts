/**
 * Several OpenAI subscription logins through aliases (#644): each [billing.pi_aliases] entry of the machine's routing
 * table, `openai-codex-<name> = "openai-codex"`, becomes a Pi provider of that name: a clone of Pi's built-in
 * openai-codex provider (its catalog, its OAuth sign-in, its transport), with its own credential in auth.json
 * (`/login openai-codex-<name>` once per machine). The aliases come from the lane engine alone (`lane route
 * --pi-aliases`, the one parser of the table); on any failure to read them none is registered.
 *
 * In an alias lane (LOOMATIC_LANE_PI_ROUTE, set by `lane start` for a route on an alias) three gates hold the route:
 * - the factory (before Pi starts its session or reports ready): the alias must be read and registrable (no built-in
 *   or models.json provider of that name), the model exactly in the catalog, the effort one the model takes as is, no
 *   --api-key; otherwise it writes the lane's configuration failure record and throws, so Pi exits 1;
 * - session_start (startup and resume): the session's model and thinking level must be the route's, and the alias's
 *   provider ours; otherwise the record, and the session shuts down;
 * - the stream wrapper, at every request: the alias, the exact model, the built-in api and base URL, an effort never
 *   above the admitted one; otherwise a terminal error and no request. It calls the built-in transport with the
 *   canonical provider (openai-codex), whose tool-call ids Pi keeps (its CODEX_TOOL_CALL_PROVIDERS), and keeps
 *   transport "auto" (WebSocket, SSE fallback).
 *
 * The wrapper also keeps the typed evidence of a failed request (pi-failure.ts): the code and reset of a WebSocket
 * error frame (onProviderStreamEvent) or of an SSE error body (a bounded clone through the per-request fetch option,
 * the response itself returned unread), so a throttle Pi words as a usage limit is never taken as quota.
 */
import { execFile } from "node:child_process";
import { existsSync, readFileSync } from "node:fs";
import { homedir } from "node:os";
import path from "node:path";
import { clearFailure, cleanCode, laneOf, writeFailure, type FailureClass } from "./pi-failure.ts";

export const ROUTE_ENV = "LOOMATIC_LANE_PI_ROUTE";
export const CANONICAL = "openai-codex";
export const ALIAS_NAME = /^openai-codex-[a-z0-9]+(-[a-z0-9]+)*$/;
const LEVELS = ["off", "minimal", "low", "medium", "high", "xhigh", "max"];
const rank = (level: string | undefined) => (level === "none" ? 0 : LEVELS.indexOf(level ?? "off"));
const ALIASES_TIMEOUT_MS = 2000;
const BODY_MAX = 16 * 1024;
// `lane` (mux component): ~/.local/bin/lane, else `lane` on PATH (read when called: HOME may differ in a probe).
const laneCommand = () => [path.join(homedir(), ".local/bin/lane")].find((local) => existsSync(local)) ?? "lane";
const ENTITLEMENT = /^(?:usage_limit_reached|usage_not_included|insufficient_quota)$/i;
const THROTTLE = /^(?:rate_limit_exceeded|rate_limited|too_many_requests)$/i;
const TAG = Symbol.for("loomatic.pi-alias");

/** An alias lane's admitted route, as `lane start` exported it. */
export interface LaneRoute { alias: string; model: string; effort?: string; maxEffort: string }

/** The lane's route: undefined outside an alias lane; an Error for one that cannot be read (a refusal). */
export function laneRoute(env: NodeJS.ProcessEnv = process.env): LaneRoute | Error | undefined {
	const raw = env[ROUTE_ENV];
	if (!raw) return undefined;
	try {
		const value = JSON.parse(raw);
		const effort = value.effort === undefined || value.effort === null ? undefined : String(value.effort);
		if (!ALIAS_NAME.test(value.alias) || typeof value.model !== "string" || !value.model || /[\s:/]/.test(value.model) ||
			(effort !== undefined && rank(effort) < 0) || rank(value.max_effort) < 0) {
			return new Error(`${ROUTE_ENV} names no valid alias route`);
		}
		return { alias: value.alias, model: value.model, effort, maxEffort: value.max_effort };
	} catch {
		return new Error(`${ROUTE_ENV} is not JSON`);
	}
}

/** The machine's aliases from `lane route --pi-aliases` (bounded): alias -> target; throws on any failure. */
export function readAliases(command = laneCommand(), timeoutMs = ALIASES_TIMEOUT_MS,
	env: NodeJS.ProcessEnv = process.env): Promise<Record<string, string>> {
	return new Promise((resolve, reject) => {
		execFile(command, ["route", "--pi-aliases"], { timeout: timeoutMs, env, maxBuffer: 64 * 1024 }, (error, stdout) => {
			if (error) return reject(new Error(`lane route --pi-aliases failed (${error.killed ? "timed out" : `exit ${error.code ?? "?"}`})`));
			let value: unknown;
			try {
				value = JSON.parse(String(stdout));
			} catch {
				return reject(new Error("lane route --pi-aliases printed no JSON"));
			}
			if (!value || typeof value !== "object" || Array.isArray(value)) return reject(new Error("lane route --pi-aliases printed no object"));
			const aliases: Record<string, string> = {};
			for (const [alias, target] of Object.entries(value as Record<string, unknown>)) {
				if (!ALIAS_NAME.test(alias) || target !== CANONICAL) return reject(new Error(`lane route --pi-aliases: invalid alias ${JSON.stringify(alias)}`));
				aliases[alias] = target;
			}
			resolve(aliases);
		});
	});
}

/** The providers a models.json in Pi's agent dir declares (a collision refuses the alias); throws on a bad file. */
export function modelsJsonProviders(env: NodeJS.ProcessEnv = process.env): Set<string> {
	const dir = env.PI_CODING_AGENT_DIR ? env.PI_CODING_AGENT_DIR.replace(/^~(?=$|\/)/, env.HOME || homedir()) : path.join(env.HOME || homedir(), ".pi/agent");
	const file = path.join(dir, "models.json");
	if (!existsSync(file)) return new Set();
	const value = JSON.parse(readFileSync(file, "utf8").replace(/^\uFEFF/, ""));
	return new Set(Object.keys(value?.providers ?? {}));
}

/** The Pi runtime pieces the aliases use (injected in the tests). */
export interface Runtime {
	builtin: () => any; // a fresh built-in openai-codex Provider
	builtinIds: () => string[]; // every built-in provider id
	clamp: (model: any, level: string) => string; // Pi's clampThinkingLevel
	errorStream: (model: any, message: string, signal?: AbortSignal) => any; // a stream that ends in that error
}

/** The pinned Pi's own pieces, loaded where Pi maps its modules for extensions. */
export async function piRuntime(): Promise<Runtime> {
	const all: any = await import("@earendil-works/pi-ai/providers/all");
	const ai: any = await import("@earendil-works/pi-ai");
	return {
		builtin: () => all.builtinProviders().find((provider: any) => provider.id === CANONICAL),
		builtinIds: () => [...new Set([...all.getBuiltinProviders(), ...all.builtinProviders().map((provider: any) => provider.id)])],
		clamp: ai.clampThinkingLevel,
		errorStream: (model, message, signal) => ai.lazyStream(model, async () => { throw new Error(message); }, undefined, signal),
	};
}

/** Typed evidence of one request attempt's failure: the provider's code and reset, read before Pi words them. */
export interface Evidence { code?: string; resetsAt?: number; status?: number }

/** One alias session's request bookkeeping: attempts in order, the latest one's evidence. */
export class Attempts {
	current = 0;
	evidence = new Map<number, Evidence>();
	start(): number {
		this.current += 1;
		this.evidence.delete(this.current - 1);
		return this.current;
	}
	note(attempt: number, found: Evidence) {
		if (attempt !== this.current) return; // a late write of an older attempt
		this.evidence.set(attempt, { ...this.evidence.get(attempt), ...found });
	}
	latest(): Evidence | undefined { return this.evidence.get(this.current); }
}

/** The evidence of an error payload (an SSE body's or a WebSocket frame's): code and resets_at only. */
export function errorEvidence(payload: any): Evidence | undefined {
	const error = payload?.error && typeof payload.error === "object" ? payload.error : payload?.response?.error ?? payload;
	if (!error || typeof error !== "object") return undefined;
	const code = cleanCode(error.code) ?? cleanCode(error.type);
	const resets = typeof error.resets_at === "number" && Number.isFinite(error.resets_at) ? error.resets_at : undefined;
	return code || resets !== undefined ? { code, resetsAt: resets } : undefined;
}

/** A failure's class from its evidence: a usage-limit code is entitlement, a rate-limit code (or a bare 429) a
 * throttle, anything else unclassified (the lane engine then reads Pi's text, as for any Pi route). */
export function evidenceClass(found: Evidence | undefined): FailureClass | undefined {
	if (!found) return undefined;
	if (found.code && ENTITLEMENT.test(found.code)) return "entitlement";
	if (found.code && THROTTLE.test(found.code)) return "throttle";
	if (!found.code && found.status === 429) return "throttle";
	return found.code ? "unclassified" : undefined;
}

/** The per-request fetch: a non-2xx answer's bounded clone read for its evidence; the response returned untouched. */
export function evidenceFetch(inner: typeof fetch | undefined, onEvidence: (found: Evidence) => void): typeof fetch {
	const base = inner ?? globalThis.fetch;
	return (async (input: any, init?: any) => {
		const response: Response = await base(input, init);
		if (!response.ok) {
			const found: Evidence = { status: response.status };
			try {
				const reader = response.clone().body?.getReader();
				let text = "";
				const decoder = new TextDecoder();
				while (reader && text.length < BODY_MAX) {
					const { done, value } = await reader.read();
					if (done) break;
					text += decoder.decode(value, { stream: true });
				}
				await reader?.cancel().catch(() => {});
				Object.assign(found, errorEvidence(JSON.parse(text.slice(0, BODY_MAX))) ?? {});
			} catch {}
			onEvidence(found);
		}
		return response;
	}) as typeof fetch;
}

/** What the wrapper refuses in a request, or undefined. */
export function requestProblem(alias: string, base: any, route: LaneRoute | undefined, model: any, reasoning: string | undefined,
	clamp: Runtime["clamp"]): string | undefined {
	const builtin = base.getModels().find((item: any) => item.id === model?.id);
	if (model?.provider !== alias) return `the request names provider ${model?.provider}, not ${alias}`;
	if (!builtin) return `model ${model?.id} is no ${CANONICAL} model`;
	if (route && model.id !== route.model) return `the request names model ${model.id}, not the lane's ${route.model}`;
	if (model.api !== builtin.api) return `the request's api ${model.api} is not ${CANONICAL}'s ${builtin.api}`;
	if ((model.baseUrl ?? base.baseUrl) !== (builtin.baseUrl ?? base.baseUrl)) return `the request's base URL is not ${CANONICAL}'s`;
	if (route) {
		const effective = clamp(model, reasoning ?? "off");
		const admitted = route.effort ?? route.maxEffort;
		if (rank(effective) > rank(admitted)) return `effort ${effective} is above the lane's admitted ${admitted}`;
	}
	return undefined;
}

/** The alias provider: the built-in openai-codex one under the alias's name, OAuth only, every request guarded. */
export function aliasProvider(alias: string, base: any, runtime: Runtime, options: {
	route?: LaneRoute; attempts: Attempts; refuse: (why: string) => void;
}): any {
	const models = base.getModels().map((model: any) => ({ ...model, provider: alias }));
	const guarded = (kind: "stream" | "streamSimple") => (model: any, context: any, request: any = {}) => {
		const reasoning = kind === "streamSimple" ? request?.reasoning : request?.reasoningEffort;
		const problem = requestProblem(alias, base, options.route, model, reasoning, runtime.clamp);
		if (problem) {
			options.refuse(problem);
			return runtime.errorStream(model, `alias ${alias}: ${problem}; no request was sent (a configuration refusal)`, request?.signal);
		}
		const attempt = options.attempts.start();
		const note = (found: Evidence) => options.attempts.note(attempt, found);
		const onEvent = request?.onProviderStreamEvent;
		return base[kind]({ ...model, provider: CANONICAL }, context, {
			...request,
			fetch: evidenceFetch(request?.fetch, note),
			onProviderStreamEvent: async (event: any, inner: any) => {
				if (event?.type === "error" || event?.type === "response.failed") {
					const found = errorEvidence(event);
					if (found) note(found);
				}
				return onEvent?.(event, inner);
			},
		});
	};
	return {
		id: alias,
		name: `OpenAI Codex (${alias})`,
		baseUrl: base.baseUrl,
		headers: base.headers,
		auth: { oauth: base.auth.oauth }, // OAuth only: never an API key or an environment key
		getModels: () => models,
		getAllModels: () => models,
		getDefaultModelId: base.getDefaultModelId,
		chatApis: base.chatApis,
		stream: guarded("stream"),
		streamSimple: guarded("streamSimple"),
		[TAG]: alias,
	};
}

/** Whether provider is this extension's alias provider. */
export const isAliasProvider = (provider: any, alias: string) => provider?.[TAG] === alias;

/** The session's identity check: undefined when its model and thinking level are the lane's route. */
export function sessionProblem(route: LaneRoute, model: any, level: string, provider: any, clamp: Runtime["clamp"]): string | undefined {
	if (model?.provider !== route.alias || model?.id !== route.model) {
		return `the session runs ${model?.provider}/${model?.id}, not the lane's ${route.alias}/${route.model}`;
	}
	if (!isAliasProvider(provider, route.alias)) return `provider ${route.alias} is not this extension's alias (another registration replaced it)`;
	const effective = clamp(model, level);
	if (route.effort !== undefined && (level !== route.effort || effective !== route.effort)) {
		return `the session's thinking level is ${level} (effective ${effective}), not the lane's ${route.effort}`;
	}
	if (route.effort === undefined && rank(effective) > rank(route.maxEffort)) {
		return `the session's thinking level ${effective} is above max_effort ${route.maxEffort}`;
	}
	return undefined;
}

/** The factory's checks of an alias lane: undefined when the route can start. */
export function laneProblem(route: LaneRoute, aliases: Record<string, string>, base: any, clamp: Runtime["clamp"],
	argv: string[]): string | undefined {
	if (aliases[route.alias] !== CANONICAL) return `alias ${route.alias} is not declared in this machine's [billing.pi_aliases]`;
	const model = base.getModels().find((item: any) => item.id === route.model);
	if (!model) return `model ${route.model} is not in ${CANONICAL}'s catalog (exactly; Pi would otherwise make one up)`;
	if (route.effort !== undefined && clamp(model, route.effort) !== route.effort) {
		return `effort ${route.effort} is not one model ${route.model} takes (Pi would change it to ${clamp(model, route.effort)})`;
	}
	if (argv.some((arg) => arg === "--api-key" || arg.startsWith("--api-key="))) return "--api-key is refused on an alias route (OAuth only)";
	return undefined;
}

export interface Options { env?: NodeJS.ProcessEnv; argv?: string[]; runtime?: Runtime; aliases?: () => Promise<Record<string, string>> }

export default async function (pi: any, options: Options = {}) {
	const env = options.env ?? process.env;
	const route = laneRoute(env);
	const attempts = new Attempts();
	let admitted: LaneRoute | undefined;
	// Every Pi lane's failure record (the Herdr backend sees no Pi error text): the turn's last error, with the alias
	// route's typed evidence; cleared at the next agent_start. A root session writes none (laneOf, and the start
	// record's kind and generation, pi-failure.ts).
	if (laneOf(env)) {
		pi.on("agent_start", async () => clearFailure(env));
		pi.on("message_end", async (event: any) => {
			const message = event?.message;
			if (message?.role !== "assistant" || message?.stopReason !== "error") return;
			const found = admitted ? attempts.latest() : undefined;
			const where = admitted ? `${admitted.alias}/${admitted.model}` : `${message.provider}/${message.model}`;
			writeFailure({ attempt: attempts.current, route: where, class: evidenceClass(found) ?? "unclassified", code: found?.code,
				resetsAt: found?.resetsAt, message: String(message.errorMessage ?? "") }, env);
		});
	}
	const refuse = (why: string): never => {
		if (laneOf(env)) {
			writeFailure({ attempt: Number.MAX_SAFE_INTEGER, route: route instanceof Error || !route ? "pi" : `${route.alias}/${route.model}`,
				class: "configuration", message: `alias route refused: ${why}` }, env);
		}
		throw new Error(`pi-loomatic-core: alias route refused: ${why} (a configuration refusal; no request was sent)`);
	};
	if (route instanceof Error) refuse(route.message);
	let aliases: Record<string, string>;
	try {
		aliases = await (options.aliases ?? (() => readAliases(undefined, undefined, env)))();
	} catch (error) {
		if (route) refuse((error as Error).message);
		return; // a root session: no alias
	}
	if (!route && Object.keys(aliases).length === 0) return;
	const runtime = options.runtime ?? (await piRuntime());
	const base = runtime.builtin();
	if (!base) return route ? refuse(`Pi has no built-in ${CANONICAL} provider`) : undefined;
	let declared: Set<string>;
	try {
		declared = modelsJsonProviders(env);
	} catch {
		return route ? refuse("models.json in Pi's agent dir cannot be read") : undefined;
	}
	const builtins = new Set(runtime.builtinIds());
	const taken = Object.keys(aliases).filter((alias) => builtins.has(alias) || declared.has(alias));
	if (taken.length) return route ? refuse(`provider ${taken.join(", ")} already exists (built in or in models.json)`) : undefined;
	if (route) {
		const problem = laneProblem(route as LaneRoute, aliases, base, runtime.clamp, options.argv ?? process.argv);
		if (problem) refuse(problem);
		admitted = route as LaneRoute;
	}
	const refused = (why: string) => {
		if (admitted) writeFailure({ attempt: attempts.current + 1, route: `${admitted.alias}/${admitted.model}`, class: "configuration",
			message: `alias request refused: ${why}` }, env);
	};
	for (const alias of Object.keys(aliases).sort()) {
		pi.registerProvider(aliasProvider(alias, alias === admitted?.alias ? base : runtime.builtin(), runtime,
			{ route: alias === admitted?.alias ? admitted : undefined, attempts, refuse: refused }));
	}
	if (!admitted) return;
	const lane = admitted;
	pi.on("session_start", async (event: any, ctx: any) => {
		const problem = sessionProblem(lane, ctx.model, pi.getThinkingLevel(), ctx.modelRegistry?.getProvider?.(lane.alias), runtime.clamp);
		if (!problem) return;
		writeFailure({ attempt: Number.MAX_SAFE_INTEGER, route: `${lane.alias}/${lane.model}`, class: "configuration",
			message: `alias route refused: ${problem}` }, env);
		ctx.shutdown();
	});
}
