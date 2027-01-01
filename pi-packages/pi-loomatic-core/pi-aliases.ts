/**
 * Several OpenAI subscription logins through aliases (#644): each [billing.pi_aliases] entry of the machine's routing
 * table, `openai-codex-<name> = "openai-codex"`, becomes a Pi provider of that name: a clone of Pi's built-in
 * openai-codex provider (its catalog, its OAuth sign-in, its transport), with its own credential in auth.json
 * (`/login openai-codex-<name>` once per machine). The aliases come from the lane engine alone (`lane route
 * --pi-aliases`, the one parser of the table); on any failure to read them none is registered.
 *
 * The owner's addition (2026-12-31): a table with pi_oauth_subscriptions = ["openai"] makes Pi's built-in openai a
 * subscription route through its stored OAuth sign-in ("Sign in with ChatGPT"); Pi's openai also takes an API key
 * (OPENAI_API_KEY, metered), so in a lane on such a route the extension replaces it with an OAuth-only clone, guarded
 * as an alias is, and drops OPENAI_API_KEY from Pi's environment before any provider resolves its auth.
 *
 * In a subscription lane (LOOMATIC_LANE_PI_ROUTE, set by `lane start` for a route on an alias or an opted-in OAuth
 * provider) three gates hold the route:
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
import { existsSync, lstatSync, readFileSync, statSync } from "node:fs";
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
// How long an error body's clone is read for its evidence (a slow or trickling body yields its status only).
const EVIDENCE_MS = 2000;
// auth.json read retries while Pi rewrites it (its lock held, or a parse error), as the lane engine's login check.
const AUTH_TRIES = 5;
const AUTH_PAUSE_MS = 200;
const sleep = (ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms));
// `lane` (mux component): ~/.local/bin/lane, else `lane` on PATH (read when called: HOME may differ in a probe).
const laneCommand = () => [path.join(homedir(), ".local/bin/lane")].find((local) => existsSync(local)) ?? "lane";
const ENTITLEMENT = /^(?:usage_limit_reached|usage_not_included|insufficient_quota|subscription_sharing_(?:workplace_individual_)?usage_limit_exceeded)$/i;
const THROTTLE = /^(?:rate_limit_exceeded|rate_limited|too_many_requests|resource_exhausted)$/i;
/** agy's error as pi-agy-acp reports it (#648): `<STATUS> (code <n>): <message>`. */
const AGY_ERROR = /^([A-Z][A-Z_]+) \(code (\d+)\):/;
const TAG = Symbol.for("loomatic.pi-alias");
const EVIDENCE = Symbol.for("loomatic.pi-evidence"); // a built-in provider instrumented for evidence only

/** A subscription lane's admitted route, as `lane start` exported it: its provider (an alias, or an OAuth provider
 * itself) and the built-in provider it runs on. */
export interface LaneRoute { provider: string; canonical: string; model: string; effort?: string; maxEffort: string }
/** The built-in providers a table may declare an OAuth subscription in this version. */
export const OAUTH_PROVIDERS = ["openai"];
/** Whether the route is an OAuth provider's own (not an alias). */
export const oauthRoute = (route: LaneRoute) => route.provider === route.canonical;

/** The lane's route: undefined outside an alias lane; an Error for one that cannot be read (a refusal). */
export function laneRoute(env: NodeJS.ProcessEnv = process.env): LaneRoute | Error | undefined {
	const raw = env[ROUTE_ENV];
	if (!raw) return undefined;
	try {
		const value = JSON.parse(raw);
		const effort = value.effort === undefined || value.effort === null ? undefined : String(value.effort);
		const known = (ALIAS_NAME.test(value.provider) && value.canonical === CANONICAL) ||
			(OAUTH_PROVIDERS.includes(value.provider) && value.canonical === value.provider);
		if (!known || typeof value.model !== "string" || !value.model || /[\s:/]/.test(value.model) ||
			(effort !== undefined && rank(effort) < 0) || rank(value.max_effort) < 0) {
			return new Error(`${ROUTE_ENV} names no valid subscription route`);
		}
		return { provider: value.provider, canonical: value.canonical, model: value.model, effort, maxEffort: value.max_effort };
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

/** Pi's agent dir: $PI_CODING_AGENT_DIR (a leading ~ expanded), else ~/.pi/agent. */
const agentDir = (env: NodeJS.ProcessEnv) =>
	env.PI_CODING_AGENT_DIR ? env.PI_CODING_AGENT_DIR.replace(/^~(?=$|\/)/, env.HOME || homedir()) : path.join(env.HOME || homedir(), ".pi/agent");

/** The type of provider's stored credential in Pi's auth.json (read only, never locked; nothing else of the file
 * kept): a symlink followed only to a regular file, a BOM stripped, retried a bounded time while its lock exists or it
 * does not parse (Pi rewriting it), as the lane engine's login check; undefined for no file or no entry; throws on a
 * file that is not a regular one or never parses. */
export async function storedType(provider: string, env: NodeJS.ProcessEnv = process.env,
	pause: (ms: number) => Promise<void> = sleep): Promise<string | undefined> {
	const file = path.join(agentDir(env), "auth.json");
	for (let attempt = 1; ; attempt++) {
		const last = attempt >= AUTH_TRIES;
		const locked = existsSync(`${file}.lock`);
		let regular: boolean;
		try {
			regular = statSync(file).isFile();
		} catch (error) {
			if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw new Error("auth.json cannot be read");
			let dangling = false;
			try {
				dangling = lstatSync(file).isSymbolicLink();
			} catch {}
			if (dangling) throw new Error("auth.json is not a regular file");
			if (locked && !last) {
				await pause(AUTH_PAUSE_MS);
				continue;
			}
			return undefined;
		}
		if (!regular) throw new Error("auth.json is not a regular file");
		let value: any;
		try {
			value = JSON.parse(readFileSync(file, "utf8").replace(/^\uFEFF/, ""));
		} catch {
			if (!last) {
				await pause(AUTH_PAUSE_MS);
				continue;
			}
			throw new Error("auth.json is not JSON");
		}
		if (locked && !last) {
			await pause(AUTH_PAUSE_MS);
			continue;
		}
		const type = value?.[provider]?.type;
		return typeof type === "string" ? type : undefined;
	}
}

/** The providers a models.json in Pi's agent dir declares (a collision refuses the alias); throws on a bad file. */
export function modelsJsonProviders(env: NodeJS.ProcessEnv = process.env): Set<string> {
	const file = path.join(agentDir(env), "models.json");
	if (!existsSync(file)) return new Set();
	const value = JSON.parse(readFileSync(file, "utf8").replace(/^\uFEFF/, ""));
	return new Set(Object.keys(value?.providers ?? {}));
}

/** The Pi runtime pieces the aliases use (injected in the tests). */
export interface Runtime {
	builtin: (id?: string) => any; // a fresh built-in Provider (openai-codex by default)
	builtinIds: () => string[]; // every built-in provider id
	clamp: (model: any, level: string) => string; // Pi's clampThinkingLevel
	errorStream: (model: any, message: string, signal?: AbortSignal) => any; // a stream that ends in that error
}

/** The pinned Pi's own pieces, loaded where Pi maps its modules for extensions. */
export async function piRuntime(): Promise<Runtime> {
	const all: any = await import("@earendil-works/pi-ai/providers/all");
	const ai: any = await import("@earendil-works/pi-ai");
	return {
		builtin: (id = CANONICAL) => all.builtinProviders().find((provider: any) => provider.id === id),
		builtinIds: () => [...new Set([...all.getBuiltinProviders(), ...all.builtinProviders().map((provider: any) => provider.id)])],
		clamp: ai.clampThinkingLevel,
		errorStream: (model, message, signal) => ai.lazyStream(model, async () => { throw new Error(message); }, undefined, signal),
	};
}

/** Typed evidence of one request attempt's failure: the provider's code and reset, read before Pi words them. */
export interface Evidence { code?: string; resetsAt?: number; status?: number }

/** A Pi lane's request bookkeeping: attempts in order, each bound to the providers that made it, the latest one's
 * evidence and its pending reads. A new turn (agent_start) is a new attempt number too, so no evidence of an earlier
 * turn reaches a later turn's failure, and a late note of an older attempt is dropped. */
export class Attempts {
	current = 0;
	evidence = new Map<number, Evidence>();
	providers = new Map<number, string[]>();
	pending = new Map<number, Promise<void>[]>();
	start(providers: string[] = []): number {
		this.current += 1;
		this.forget();
		this.providers.set(this.current, providers);
		return this.current;
	}
	/** A new turn: the earlier turn's evidence is gone; the attempt order goes on. */
	turn(): void {
		this.current += 1;
		this.forget();
	}
	private forget() {
		for (const map of [this.evidence, this.providers, this.pending]) {
			for (const key of [...map.keys()]) if (key !== this.current) map.delete(key);
		}
	}
	note(attempt: number, found: Evidence) {
		if (attempt !== this.current) return; // a late write of an older attempt
		this.evidence.set(attempt, { ...this.evidence.get(attempt), ...found });
	}
	/** An HTTP answer's evidence, in place of the attempt's earlier answers' (a retry's own failure). */
	replace(attempt: number, found: Evidence) {
		if (attempt === this.current) this.evidence.set(attempt, { ...found });
	}
	/** A 2xx answer: the attempt's earlier answers' evidence is gone (a later failure is that answer's own). */
	clear(attempt: number) {
		if (attempt === this.current) this.evidence.delete(attempt);
	}
	/** A read of attempt's evidence still running (each is bounded in bytes and time). */
	track(attempt: number, work: Promise<void>) {
		if (attempt !== this.current) return;
		this.pending.set(attempt, [...(this.pending.get(attempt) ?? []), work]);
	}
	latest(): Evidence | undefined { return this.evidence.get(this.current); }
	/** The current attempt's evidence once its reads end; none when a newer attempt or turn began meanwhile, or when the
	 * failed message is another provider's than the attempt's. */
	async settled(provider?: unknown): Promise<Evidence | undefined> {
		const attempt = this.current;
		await Promise.allSettled(this.pending.get(attempt) ?? []);
		if (attempt !== this.current) return undefined;
		if (typeof provider === "string" && !(this.providers.get(attempt) ?? []).includes(provider)) return undefined;
		return this.evidence.get(attempt);
	}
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

/** The evidence of a failed agy-acp turn, which has no HTTP answer here: agy's status and code, read from its error
 * text. Its quota error names none (the lane engine reads that text). */
export function agyEvidence(message: any): Evidence | undefined {
	const found = message?.provider === "agy-acp" ? AGY_ERROR.exec(String(message.errorMessage ?? "")) : null;
	return found ? { code: cleanCode(found[1]), status: Number(found[2]) } : undefined;
}

/** At most bytes of a response's body, read for at most ms (or until signal aborts). Its reader is cancelled and never
 * awaited: a clone's cancellation settles only once the original branch of the tee is consumed too, and the original
 * is the caller's. */
export async function readBounded(response: Response | undefined, bytes: number, ms: number, signal?: AbortSignal): Promise<string> {
	const reader = response?.body?.getReader();
	if (!reader) return "";
	const chunks: Uint8Array[] = [];
	let size = 0;
	let timer: ReturnType<typeof setTimeout> | undefined;
	let onAbort: (() => void) | undefined;
	const stop = new Promise<undefined>((resolve) => {
		timer = setTimeout(resolve, ms, undefined);
		(timer as any).unref?.();
		onAbort = () => resolve(undefined);
		signal?.addEventListener?.("abort", onAbort, { once: true });
	});
	try {
		while (size < bytes && !signal?.aborted) {
			const read = reader.read();
			read.catch(() => {});
			const next = await Promise.race([read, stop]);
			if (!next || next.done) break;
			chunks.push(next.value);
			size += next.value.byteLength;
		}
	} catch {
		// an unreadable body: what was read so far
	} finally {
		clearTimeout(timer);
		if (onAbort) signal?.removeEventListener?.("abort", onAbort);
		reader.cancel().catch(() => {}); // never awaited (see above); its rejection handled
	}
	return new TextDecoder().decode(Buffer.concat(chunks).subarray(0, bytes));
}

/** The per-request fetch: every answer is returned at once, untouched. A 2xx one calls onClear, and so does a fetch
 * that rejects with no HTTP answer (a network or transport error: the earlier answers' evidence is not its own); a non-2xx one's status is
 * given to onEvidence at once, then its clone is read in the background (bounded in bytes and time) and the fuller
 * evidence given again, unless a later answer came meanwhile (onEvidence replaces, never merges: a retry's failure is
 * its own). track gets each read, so a failure's writer can wait for it. */
export function evidenceFetch(inner: typeof fetch | undefined, onEvidence: (found: Evidence) => void,
	limits: { track?: (work: Promise<void>) => void; onClear?: () => void; bytes?: number; ms?: number } = {}): typeof fetch {
	const base = inner ?? globalThis.fetch;
	let answers = 0;
	return (async (input: any, init?: any) => {
		let response: Response;
		try {
			response = await base(input, init);
		} catch (error) {
			answers += 1; // an earlier answer's pending read is no longer the attempt's
			limits.onClear?.();
			throw error;
		}
		const mine = ++answers;
		if (response.ok) limits.onClear?.();
		if (!response.ok) {
			const found: Evidence = { status: response.status };
			onEvidence({ ...found });
			let clone: Response | undefined;
			try {
				clone = response.clone();
			} catch {
				// a body already used: the status alone
			}
			const work = readBounded(clone, limits.bytes ?? BODY_MAX, limits.ms ?? EVIDENCE_MS, init?.signal)
				.then((text) => {
					try {
						Object.assign(found, errorEvidence(JSON.parse(text)) ?? {});
					} catch {
						// no JSON (or cut at the byte bound): the status alone
					}
				})
				.catch(() => {})
				.finally(() => {
					if (mine === answers) onEvidence(found);
				});
			limits.track?.(work);
		}
		return response;
	}) as typeof fetch;
}

/** A request's options instrumented for typed evidence: its fetch (SSE non-2xx bodies) and its provider stream events
 * (WebSocket error frames), noted as a new attempt of providers. */
export function instrumented(request: any, attempts: Attempts, providers: string[]): any {
	const attempt = attempts.start(providers);
	const note = (found: Evidence) => attempts.note(attempt, found);
	const onEvent = request?.onProviderStreamEvent;
	return {
		...request,
		fetch: evidenceFetch(request?.fetch, (found) => attempts.replace(attempt, found), {
			track: (work) => attempts.track(attempt, work), onClear: () => attempts.clear(attempt),
		}),
		onProviderStreamEvent: async (event: any, inner: any) => {
			if (event?.type === "error" || event?.type === "response.failed") {
				const found = errorEvidence(event);
				if (found) note(found);
			}
			return onEvent?.(event, inner);
		},
	};
}

/** The built-in provider of a Pi lane instrumented for typed evidence only: the same id, name, auth, models and
 * transport, no identity check, no billing change (a built-in openai-codex throttle is then never read as quota). */
export function evidenceProvider(base: any, attempts: Attempts): any {
	const observed = (kind: "stream" | "streamSimple") => (model: any, context: any, request: any = {}) =>
		base[kind](model, context, instrumented(request, attempts, [base.id]));
	return { ...base, ...(base.stream ? { stream: observed("stream") } : {}), streamSimple: observed("streamSimple"), [EVIDENCE]: base.id };
}

/** What the wrapper refuses in a request, or undefined. */
export function requestProblem(alias: string, base: any, route: LaneRoute | undefined, model: any, reasoning: string | undefined,
	clamp: Runtime["clamp"], apiKey?: unknown): string | undefined {
	const builtin = base.getModels().find((item: any) => item.id === model?.id);
	if (model?.provider !== alias) return `the request names provider ${model?.provider}, not ${alias}`;
	if (!builtin) return `model ${model?.id} is no ${base.id} model`;
	if (typeof apiKey === "string" && /^sk-/.test(apiKey)) return "the request carries an API key, not the OAuth sign-in (metered)";
	if (route && model.id !== route.model) return `the request names model ${model.id}, not the lane's ${route.model}`;
	if (model.api !== builtin.api) return `the request's api ${model.api} is not ${base.id}'s ${builtin.api}`;
	if ((model.baseUrl ?? base.baseUrl) !== (builtin.baseUrl ?? base.baseUrl)) return `the request's base URL is not ${base.id}'s`;
	if (route) {
		const effective = clamp(model, reasoning ?? "off");
		const admitted = route.effort ?? route.maxEffort;
		if (rank(effective) > rank(admitted)) return `effort ${effective} is above the lane's admitted ${admitted}`;
	}
	return undefined;
}

/** The subscription provider: the built-in one (openai-codex for an alias, openai for its OAuth route) under the
 * route's provider name, OAuth only, every request guarded; the transport gets the built-in provider's own id. */
export function aliasProvider(alias: string, base: any, runtime: Runtime, options: {
	route?: LaneRoute; attempts: Attempts; refuse: (why: string) => void;
}): any {
	const models = base.getModels().map((model: any) => ({ ...model, provider: alias }));
	const guarded = (kind: "stream" | "streamSimple") => (model: any, context: any, request: any = {}) => {
		const reasoning = kind === "streamSimple" ? request?.reasoning : request?.reasoningEffort;
		const problem = requestProblem(alias, base, options.route, model, reasoning, runtime.clamp, request?.apiKey);
		if (problem) {
			options.refuse(problem);
			return runtime.errorStream(model, `${alias}: ${problem}; no request was sent (a configuration refusal)`, request?.signal);
		}
		return base[kind]({ ...model, provider: base.id }, context, instrumented(request, options.attempts, [alias, base.id]));
	};
	return {
		id: alias,
		name: alias === base.id ? `${base.name} (subscription sign-in only)` : `OpenAI Codex (${alias})`,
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

/** Whether provider is this extension's built-in provider instrumented for evidence only (a lane off a subscription route). */
export const isEvidenceProvider = (provider: any, id: string) => provider?.[EVIDENCE] === id;

/** Whether provider is this extension's alias provider. */
export const isAliasProvider = (provider: any, alias: string) => provider?.[TAG] === alias;

/** The session's identity check: undefined when its model and thinking level are the lane's route. */
export function sessionProblem(route: LaneRoute, model: any, level: string, provider: any, clamp: Runtime["clamp"]): string | undefined {
	if (model?.provider !== route.provider || model?.id !== route.model) {
		return `the session runs ${model?.provider}/${model?.id}, not the lane's ${route.provider}/${route.model}`;
	}
	if (!isAliasProvider(provider, route.provider)) return `provider ${route.provider} is not this extension's (another registration replaced it)`;
	const effective = clamp(model, level);
	if (route.effort !== undefined && (level !== route.effort || effective !== route.effort)) {
		return `the session's thinking level is ${level} (effective ${effective}), not the lane's ${route.effort}`;
	}
	if (route.effort === undefined && rank(effective) > rank(route.maxEffort)) {
		return `the session's thinking level ${effective} is above max_effort ${route.maxEffort}`;
	}
	return undefined;
}

/** The factory's checks of a subscription lane: undefined when the route can start. */
export function laneProblem(route: LaneRoute, aliases: Record<string, string>, base: any, clamp: Runtime["clamp"],
	argv: string[], stored?: string): string | undefined {
	if (!oauthRoute(route) && aliases[route.provider] !== CANONICAL) return `alias ${route.provider} is not declared in this machine's [billing.pi_aliases]`;
	if (oauthRoute(route) && stored !== "oauth") {
		const shown = stored === undefined ? "missing" : stored === "api_key" ? "of type api_key" : "of another type"; // never the file's own text
		return `provider ${route.provider}'s stored credential is ${shown}, not its OAuth sign-in (an API key is metered)`;
	}
	const model = base.getModels().find((item: any) => item.id === route.model);
	if (!model) return `model ${route.model} is not in ${base.id}'s catalog (exactly; Pi would otherwise make one up)`;
	if (route.effort !== undefined && clamp(model, route.effort) !== route.effort) {
		return `effort ${route.effort} is not one model ${route.model} takes (Pi would change it to ${clamp(model, route.effort)})`;
	}
	if (argv.some((arg) => arg === "--api-key" || arg.startsWith("--api-key="))) return "--api-key is refused on a subscription route (OAuth only)";
	return undefined;
}

export interface Options {
	env?: NodeJS.ProcessEnv; argv?: string[]; runtime?: Runtime; aliases?: () => Promise<Record<string, string>>;
	pause?: (ms: number) => Promise<void>; // auth.json's retry pause (tests)
}

export default async function (pi: any, options: Options = {}) {
	const env = options.env ?? process.env;
	const route = laneRoute(env);
	const attempts = new Attempts(); // the lane's one instrumented provider's
	let admitted: LaneRoute | undefined;
	const where = (lane: LaneRoute) => `${lane.provider}/${lane.model}`;
	// Every Pi lane's failure record (the Herdr backend sees no Pi error text): the turn's last error, with the typed
	// evidence of this turn's own last attempt (an alias's, an OAuth route's or the built-in openai-codex's) when the
	// failed message is that attempt's provider's; cleared, evidence included, at the next agent_start. A root session
	// writes none (laneOf, and the start record's kind and generation, pi-failure.ts).
	const lane = laneOf(env);
	if (lane) {
		pi.on("agent_start", async () => {
			attempts.turn();
			clearFailure(env);
		});
		pi.on("message_end", async (event: any) => {
			const message = event?.message;
			if (message?.role !== "assistant" || message?.stopReason !== "error") return;
			const attempt = attempts.current;
			const found = (await attempts.settled(message.provider)) ?? agyEvidence(message);
			if (attempt !== attempts.current) return; // a newer attempt or turn began: this failure is no longer the lane's
			writeFailure({ attempt, route: admitted ? where(admitted) : `${message.provider}/${message.model}`,
				class: evidenceClass(found) ?? "unclassified", code: found?.code, resetsAt: found?.resetsAt,
				message: String(message.errorMessage ?? "") }, env);
		});
	}
	const refuse = (why: string): never => {
		if (laneOf(env)) {
			writeFailure({ attempt: Number.MAX_SAFE_INTEGER, route: route instanceof Error || !route ? "pi" : where(route),
				class: "configuration", message: `subscription route refused: ${why}` }, env);
		}
		throw new Error(`pi-loomatic-core: subscription route refused: ${why} (a configuration refusal; no request was sent)`);
	};
	if (route instanceof Error) refuse(route.message);
	// An OAuth route's API key never reaches Pi's auth: dropped here, before any provider resolves its auth (and from
	// every process this Pi starts).
	if (route && oauthRoute(route)) {
		delete env.OPENAI_API_KEY;
		if (env !== process.env) delete process.env.OPENAI_API_KEY;
	}
	let aliases: Record<string, string> = {}; // a lane off a subscription route serves no alias
	if (route || !lane) {
		try {
			aliases = await (options.aliases ?? (() => readAliases(undefined, undefined, env)))();
		} catch (error) {
			if (route) refuse((error as Error).message);
			return; // a root session: no alias
		}
	}
	if (!route && !lane && Object.keys(aliases).length === 0) return;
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
	let oauthBase: any;
	if (route) {
		let stored: string | undefined;
		if (oauthRoute(route)) {
			oauthBase = runtime.builtin(route.canonical);
			if (!oauthBase) refuse(`Pi has no built-in ${route.canonical} provider`);
			if (declared.has(route.provider)) refuse(`models.json overrides provider ${route.provider}`);
			try {
				stored = await storedType(route.provider, env, options.pause);
			} catch {
				refuse("auth.json in Pi's agent dir cannot be read");
			}
		}
		const problem = laneProblem(route, aliases, oauthBase ?? base, runtime.clamp, options.argv ?? process.argv, stored);
		if (problem) refuse(problem);
		admitted = route;
	}
	const refused = (why: string) => {
		if (admitted) writeFailure({ attempt: attempts.current + 1, route: where(admitted), class: "configuration",
			message: `subscription request refused: ${why}` }, env);
	};
	if (admitted) {
		// A route-bound lane serves its admitted provider alone (PR #661 review I3): no other alias or subscription, and
		// its bookkeeping is that provider's. An OAuth route's is its OAuth-only, guarded clone (Pi serves an extension's
		// provider over its built-in one of the same id).
		pi.registerProvider(aliasProvider(admitted.provider, oauthBase ?? base, runtime, { route: admitted, attempts, refuse: refused }));
	} else if (lane) {
		// A lane off a subscription route: its built-in openai-codex instrumented for typed evidence only, unless
		// models.json redefines it (a rate limit there is a throttle, never quota).
		if (!declared.has(CANONICAL)) pi.registerProvider(evidenceProvider(base, attempts));
		return;
	} else {
		// A root session: every declared alias (its /login and its use), each with its own bookkeeping.
		for (const alias of Object.keys(aliases).sort()) {
			pi.registerProvider(aliasProvider(alias, runtime.builtin(), runtime, { attempts: new Attempts(), refuse: refused }));
		}
		return;
	}
	const own = admitted;
	pi.on("session_start", async (_event: any, ctx: any) => {
		const problem = sessionProblem(own, ctx.model, pi.getThinkingLevel(), ctx.modelRegistry?.getProvider?.(own.provider), runtime.clamp);
		if (!problem) return;
		writeFailure({ attempt: Number.MAX_SAFE_INTEGER, route: where(own), class: "configuration",
			message: `subscription route refused: ${problem}` }, env);
		ctx.shutdown();
	});
}
