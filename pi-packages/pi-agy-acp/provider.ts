/**
 * The `agy-acp` provider's turns (#648). Pi stays the front end; Antigravity runs the agent loop. Each Pi turn becomes
 * one `session/prompt` of an agy ACP session: agy runs its own tools (under the private dir's PreToolUse guards and
 * the permission answers below) and keeps its own history; Pi receives the turn's text, thinking and a text block
 * per agy step (steps.ts; display only: nothing runs twice, and no tool call ever reaches Pi). The agy session ID rides on the
 * assistant message's `responseId` (`agy-acp:<id>`), so a later turn, a restarted Pi or a resumed Pi session goes on
 * with `session/resume` in a new `agy acp` process; without one (the first turn, or a conversation begun on another
 * model) a new session starts with the prompt sections agy can use appended (PROMPT_SECTIONS, never Pi's own:
 * `_meta.antigravity.systemPrompt.append`) and the earlier transcript as text. Cancelling sends `session/cancel` and,
 * when agy does not end the turn within the grace, ends its process group; a turn with no update for the stall limit is
 * cancelled the same way.
 */
import { AcpClient, AcpError, AUTH_REQUIRED, METHOD_NOT_FOUND, NOT_FOUND } from "./acp.ts";
import { type DiffText, stepLabel, stepResult } from "./steps.ts";

export const PROVIDER = "agy-acp";
export const API = "agy-acp";
/** The responseId prefix that names an agy session. */
export const RESPONSE_PREFIX = "agy-acp:";
/** The responseId prefix of a turn that ended before its prompt reached agy: it names the session to resume, but agy
 * saw nothing of the transcript up to it (no history boundary). */
export const PENDING_PREFIX = "agy-acp-pending:";
/** The ACP protocol version this client speaks. */
export const PROTOCOL_VERSION = 1;
/** The sections of Pi's system prompt agy gets: the context files and skills, Loomatic's memory, the model and the
 * working directory (#648, owner decision 2027-01-01). Pi's own (preamble, tools, rules, docs) describe Pi's tools and
 * documentation, which agy does not have. */
export const PROMPT_SECTIONS: ReadonlySet<string> = new Set(["project_context", "skills", "engram_memory", "model", "cwd"]);
/** How long a cancelled turn may take to end before agy's process group is ended. */
export const CANCEL_GRACE_MS = 10_000;
/** The default stall limit: no update from agy for this long cancels the turn (PI_AGY_ACP_STALL_S overrides). */
export const STALL_DEFAULT_S = 1_800;

const zeroUsage = () => ({
	input: 0,
	output: 0,
	cacheRead: 0,
	cacheWrite: 0,
	totalTokens: 0,
	cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 },
});

export interface EventSink {
	push(event: any): void;
	end(result?: any): void;
}

export interface PermissionRequest {
	sessionId: string;
	toolCall?: { title?: string; kind?: string; toolCallId?: string; rawInput?: unknown };
	options: { optionId: string; name?: string; kind?: string }[];
}

/** A permission answer: an option chosen, or cancelled. */
export type PermissionOutcome = { outcome: "selected"; optionId: string } | { outcome: "cancelled" };

export interface ProviderDeps {
	createStream: () => EventSink;
	/** The named sections of Pi's current system prompt, in Pi's order. */
	promptSections: (messages: readonly any[]) => Readonly<Record<string, string | null>> | undefined;
	env: NodeJS.ProcessEnv;
	cwd: () => string;
	/** The answer to a permission request the lane guard left to the normal flow. */
	permission: (request: PermissionRequest) => Promise<PermissionOutcome>;
	/** The private dir, prepared (throws when it cannot be). */
	prepare: () => string;
	/** The diff of a file agy changed, in Pi's display form. */
	diff: DiffText;
	/** How long a cancelled turn may take (CANCEL_GRACE_MS; a test's own). */
	cancelGraceMs?: number;
	/** How long the process group has between SIGTERM and SIGKILL (KILL_GRACE_MS; a test's own). */
	killGraceMs?: number;
}

/** How long agy's process group has between SIGTERM and SIGKILL when it is ended. */
export const KILL_GRACE_MS = 3_000;

/** Whether this session is a delegated lane (LOOMATIC_LANE or LOOMATIC_LANE_GENERATION, as the hooks' LaneMarked). */
export function laneMarked(env: NodeJS.ProcessEnv): boolean {
	return Boolean(env.LOOMATIC_LANE || env.LOOMATIC_LANE_GENERATION);
}

/** A lane's answer: the first allow option (allow_once before allow_always); none: cancelled. A lane runs with full
 * access, as `--kind agy` lanes do (`--dangerously-skip-permissions`): the PreToolUse guards have judged first. */
export function laneAllow(options: PermissionRequest["options"]): PermissionOutcome {
	const pick = options.find((option) => option.kind === "allow_once") ??
		options.find((option) => option.kind === "allow_always");
	return pick ? { outcome: "selected", optionId: pick.optionId } : { outcome: "cancelled" };
}

/** The first reject option; none: cancelled (a request nobody can answer is refused). */
export function reject(options: PermissionRequest["options"]): PermissionOutcome {
	const pick = options.find((option) => option.kind === "reject_once") ??
		options.find((option) => option.kind === "reject_always");
	return pick ? { outcome: "selected", optionId: pick.optionId } : { outcome: "cancelled" };
}

/** The stall limit in milliseconds (PI_AGY_ACP_STALL_S, a positive number of seconds; else the default). */
export function stallMs(env: NodeJS.ProcessEnv): number {
	const seconds = Number(env.PI_AGY_ACP_STALL_S);
	return (Number.isFinite(seconds) && seconds > 0 ? seconds : STALL_DEFAULT_S) * 1_000;
}

/** The text of a message's content. */
function textOf(content: unknown): string {
	if (typeof content === "string") return content;
	if (!Array.isArray(content)) return "";
	return content.filter((block) => block?.type === "text").map((block) => block.text).join("\n");
}

/** What is appended to agy's system prompt: the PROMPT_SECTIONS, verbatim and in Pi's order. Any other section, known
 * or not, is left out, and so is a prompt without sections (an extension's forced one). */
export function promptAppend(sections: Readonly<Record<string, string | null>> | undefined): string {
	return Object.entries(sections ?? {}).filter(([name, text]) => PROMPT_SECTIONS.has(name) && text)
		.map(([, text]) => text).join("\n\n").trim();
}

/** The agy session an agy-acp assistant message names, and whether its turn's prompt reached agy (delivered). */
function sessionOf(message: any): { sessionId: string; delivered: boolean } | undefined {
	if (message?.role !== "assistant" || message.provider !== PROVIDER || typeof message.responseId !== "string") return;
	for (const [prefix, delivered] of [[RESPONSE_PREFIX, true], [PENDING_PREFIX, false]] as const) {
		if (message.responseId.startsWith(prefix)) {
			const sessionId = message.responseId.slice(prefix.length);
			return sessionId ? { sessionId, delivered } : undefined;
		}
	}
}

/** Whether a message is an agy-acp turn that ended before its prompt reached agy (none of it is history). */
export function undelivered(message: any): boolean {
	return sessionOf(message)?.delivered === false;
}

/** The agy session a transcript continues (the last agy-acp assistant message's, its prompt delivered or not) and
 * where agy's history of it ends: the last message of that session whose prompt reached agy (-1: agy saw none of
 * this transcript, e.g. a session opened by a turn that failed before its prompt). */
export function priorSession(messages: readonly any[]): { sessionId?: string; index: number } {
	let sessionId: string | undefined;
	for (let index = messages.length - 1; index >= 0; index--) {
		const found = sessionOf(messages[index]);
		if (!found) continue;
		sessionId ??= found.sessionId;
		if (found.sessionId === sessionId && found.delivered) return { sessionId, index };
	}
	return { sessionId, index: -1 };
}

/** The ACP prompt of a Pi message: its text and images. */
function blocksOf(message: any): any[] {
	if (typeof message.content === "string") return message.content ? [{ type: "text", text: message.content }] : [];
	const blocks: any[] = [];
	for (const block of Array.isArray(message.content) ? message.content : []) {
		if (block?.type === "text" && block.text) blocks.push({ type: "text", text: block.text });
		if (block?.type === "image" && block.data) blocks.push({ type: "image", mimeType: block.mimeType, data: block.data });
	}
	return blocks;
}

/** History agy has not seen, as text in its order: user and assistant text, another model's tool calls and their
 * results (already run: shown, never run again). */
export function handoff(messages: readonly any[], resumed = false): string {
	const lines: string[] = [];
	for (const message of messages) {
		if (undelivered(message)) continue;
		if (message?.role === "user") lines.push(`User: ${textOf(message.content)}`);
		else if (message?.role === "assistant") {
			const text = textOf(message.content);
			if (text) lines.push(`Assistant: ${text}`);
			for (const block of Array.isArray(message.content) ? message.content : []) {
				if (block?.type === "toolCall") {
					lines.push(`(the assistant called tool ${block.name}: ${JSON.stringify(block.arguments ?? {}).slice(0, 2_000)})`);
				}
			}
		} else if (message?.role === "toolResult") lines.push(`(tool ${message.toolName ?? "result"} returned: ${textOf(message.content).slice(0, 2_000)})`);
	}
	if (!lines.length) return "";
	const head = resumed
		? "Meanwhile in this conversation (another model answered; its tool calls already ran, do not run them again):"
		: "Earlier in this conversation (another model, before you joined; its tool calls already ran):";
	return `${head}\n\n${lines.join("\n\n")}`;
}

/** The prompt of a turn: what follows the agy session's last answer (index; -1 for a new session). User messages
 * alone go as they are; when another model's answers or tool results are among them (a switch away and back, or a
 * session that starts mid-conversation), everything up to the last of those goes first as text, in order, then the
 * user messages after it. */
export function promptOf(messages: readonly any[], index: number, fresh: boolean): any[] {
	const rest = messages.slice(index + 1).filter((message) => message?.role !== "system" && !undelivered(message));
	let last = rest.length - 1;
	while (last >= 0 && rest[last]?.role === "user") last--;
	if (!fresh && last < 0) return rest.flatMap(blocksOf);
	let firstUser = last + 1;
	if (fresh && firstUser >= rest.length) firstUser = rest.length; // no user message after the history
	// A new session with only user messages: all but the last are history.
	if (fresh && last < 0) firstUser = Math.max(0, rest.length - 1);
	const before = handoff(rest.slice(0, firstUser), !fresh);
	return [...(before ? [{ type: "text", text: before }] : []), ...rest.slice(firstUser).flatMap(blocksOf)];
}

/** The ACP stop reason as Pi's. */
function stopOf(reason: unknown): { stop: "stop" | "length" | "error" | "aborted"; note?: string } {
	switch (reason) {
		case "end_turn":
			return { stop: "stop" };
		case "max_tokens":
			return { stop: "length" };
		case "max_turn_requests":
			return { stop: "stop", note: "agy ended the turn at its request limit (max_turn_requests)" };
		case "cancelled":
			return { stop: "aborted" };
		case "refusal":
			return { stop: "error", note: "agy refused the prompt (refusal)" };
	}
	return { stop: "stop", note: reason === undefined ? undefined : `agy ended the turn: ${String(reason)}` };
}

/** The statuses a Google API error names (google.rpc.Code), as agy prints them. */
const STATUS = "CANCELLED|UNKNOWN|INVALID_ARGUMENT|DEADLINE_EXCEEDED|NOT_FOUND|ALREADY_EXISTS|PERMISSION_DENIED|" +
	"UNAUTHENTICATED|RESOURCE_EXHAUSTED|FAILED_PRECONDITION|ABORTED|OUT_OF_RANGE|UNIMPLEMENTED|INTERNAL|UNAVAILABLE|DATA_LOSS";
/** agy's quota banner, whole: the wording lane reads its reset from (tools/loomux/internal/lane/quota.go). */
const QUOTA = "Individual quota reached\\. Please upgrade your subscription to increase your limits\\. " +
	"Resets in (?:\\d{1,4}h)?(?:\\d{1,4}m)?\\d{1,4}s\\.";
/** An error as agy acp sends it: a line of its own, a line end before and one after, and nothing else after it. */
const AGY_ERROR = new RegExp(`\\n\\u26a0\\ufe0f? ((?:${STATUS}) \\(code [45]\\d\\d\\): \\S.*|${QUOTA})\\n$`);

/** The error agy ended the turn with, from the text it sent last (since its last step or thought), or undefined: agy
 * reports a model request that failed after its own retries as such a line, then ends the turn with `end_turn` (#648:
 * the turn looked done and the lane settled without a failure). Only agy's exact forms count, its line ends included
 * (`\n\u26a0 ...\n`, as in every failed turn recorded): prose that starts like one is an answer. ACP gives no other sign of
 * the failure, so an answer that ends by quoting such a line with its line end is still taken for it. */
export function agyError(text: string): string | undefined {
	return AGY_ERROR.exec(text)?.[1];
}

/** ACP usage as Pi's (no cost: a subscription). */
function usageOf(usage: any) {
	const result = zeroUsage();
	if (!usage || typeof usage !== "object") return result;
	const number = (value: unknown) => (typeof value === "number" && Number.isFinite(value) ? value : 0);
	result.input = number(usage.inputTokens);
	result.output = number(usage.outputTokens);
	result.cacheRead = number(usage.cachedReadTokens);
	result.cacheWrite = number(usage.cachedWriteTokens);
	result.totalTokens = number(usage.totalTokens) || result.input + result.output + result.cacheRead + result.cacheWrite;
	return result;
}

/** The login advice for a session agy refused as unauthenticated (the login belongs to the user). */
export function loginAdvice(dir: string): string {
	return `agy is not signed in for pi-agy-acp's private dir: the login belongs to the user; sign in once with ` +
		`\`agy acp --gemini-dir '${dir}' --login\` in a terminal (docs/pi-agy-acp.md)`;
}

/** The provider: one `agy acp` process per Pi process, started on the first turn, its sessions remembered. */
export class AgyAcpProvider {
	/** The agy process, from its spawn on (an initializing one included), so a cancel or close always owns it. */
	private client?: AcpClient;
	/** Its initialization: the client once `initialize` answered. */
	private initialized?: Promise<AcpClient>;
	/** Every agy being ended (closed, cancelled or exited by itself) and its group's cleanup, until the group is gone:
	 * owned apart from the active client, which a new start may replace meanwhile. */
	private closing = new Map<AcpClient, Promise<void>>();
	private dir = "";
	/** Sessions this process has opened or resumed: their current model. */
	private sessions = new Map<string, string>();
	/** Per session: the handler of its updates during a turn. */
	private updateHandlers = new Map<string, (update: any) => void>();
	/** Per session: the activity callback during a turn (permission requests count as activity). */
	private activity = new Map<string, () => void>();

	private deps: ProviderDeps;

	constructor(deps: ProviderDeps) {
		this.deps = deps;
	}

	/** The agy command: PI_AGY_ACP_AGY, else agy on PATH. */
	private command(): string {
		return this.deps.env.PI_AGY_ACP_AGY || "agy";
	}

	/** Starts agy: tracked at once, initialized in the background. */
	private start(): Promise<AcpClient> {
		this.dir = this.deps.prepare();
		const client = new AcpClient({
			command: this.command(),
			args: ["acp", "--stdio", "--gemini-dir", this.dir, "--include-default-customizations=false"],
			cwd: this.deps.cwd(),
			env: this.deps.env,
		});
		this.client = client;
		client.onRequest = async (method, params) => {
			if (method === "session/request_permission") {
				this.activity.get(params?.sessionId)?.();
				const request: PermissionRequest = {
					sessionId: params?.sessionId,
					toolCall: params?.toolCall,
					options: Array.isArray(params?.options) ? params.options : [],
				};
				const outcome = laneMarked(this.deps.env) ? laneAllow(request.options) : await this.deps.permission(request);
				return { outcome };
			}
			throw new AcpError({ code: METHOD_NOT_FOUND, message: `Method not found: ${method}` });
		};
		client.onNotification((method, params) => {
			if (method !== "session/update") return;
			this.activity.get(params?.sessionId)?.();
			this.updateHandlers.get(params?.sessionId)?.(params?.update ?? {});
		});
		client.onExit(() => {
			// agy exited by itself: forget it, and end what it left in its group.
			void this.drop(client);
		});
		this.initialized = client.request("initialize", {
			protocolVersion: PROTOCOL_VERSION,
			clientCapabilities: { fs: { readTextFile: false, writeTextFile: false }, terminal: false },
			clientInfo: { name: "pi-agy-acp", version: "0.1.0" },
		}).then(() => client, async (error) => {
			await this.drop(client);
			if (error instanceof AcpError && error.code === AUTH_REQUIRED) throw new Error(`${error.message}: ${loginAdvice(this.dir)}`);
			throw error;
		});
		return this.initialized;
	}

	/** The running client, started when there is none. */
	private ready(): Promise<AcpClient> {
		if (this.client?.alive && this.initialized) return this.initialized;
		return this.start();
	}

	/** Forgets client (when it is the current one) and ends its process group: the cleanup, kept in closing until the
	 * group is gone (the same promise for every caller). */
	private drop(client: AcpClient): Promise<void> {
		if (this.client === client) {
			this.client = undefined;
			this.initialized = undefined;
			this.sessions.clear();
		}
		let cleanup = this.closing.get(client);
		if (!cleanup) {
			cleanup = client.kill(this.deps.killGraceMs ?? KILL_GRACE_MS).finally(() => this.closing.delete(client));
			this.closing.set(client, cleanup);
		}
		return cleanup;
	}

	/** Ends agy's process group (session shutdown), an initializing agy included, and waits for every group being
	 * ended (one that exited by itself included); resolved once all are gone. Repeated and concurrent calls alike. */
	async close(): Promise<void> {
		if (this.client) void this.drop(this.client);
		while (this.closing.size) await Promise.all([...this.closing.values()]);
	}

	/** Ends every group at once, the active one and those being ended (the process's exit, where nothing can be
	 * awaited). */
	closeNow(): void {
		const clients = [...(this.client ? [this.client] : []), ...this.closing.keys()];
		this.client = undefined;
		this.initialized = undefined;
		this.sessions.clear();
		for (const client of clients) client.killNow();
	}

	/** Runs a turn's setup (start, initialize, session/new or resume, model) under the turn's abort and stall limit: an
	 * abort, a stall or a failure ends and forgets agy (an initializing one included) before the turn ends. */
	private async setup<T>(work: Promise<T>, signal: AbortSignal | undefined, limit: number): Promise<T> {
		work.catch(() => {});
		let timer: NodeJS.Timeout | undefined;
		let onAbort: (() => void) | undefined;
		const stop = new Promise<never>((_, reject) => {
			timer = setTimeout(() => reject(new Error(`agy acp did not answer its setup (initialize, session, model) ` +
				`for ${limit / 1_000} s: agy was ended (PI_AGY_ACP_STALL_S sets the limit)`)), limit);
			onAbort = () => reject(new Error("cancelled while agy acp was starting the turn"));
			signal?.addEventListener("abort", onAbort, { once: true });
		});
		try {
			return await Promise.race([work, stop]);
		} catch (error) {
			await this.close();
			throw error;
		} finally {
			if (timer) clearTimeout(timer);
			if (onAbort) signal?.removeEventListener("abort", onAbort);
		}
	}

	/** The session meta: the prompt sections agy can use, appended to its system prompt. */
	private meta(messages: readonly any[]): Record<string, unknown> | undefined {
		const append = promptAppend(this.deps.promptSections(messages));
		return append ? { antigravity: { systemPrompt: { append } } } : undefined;
	}

	/** Opens the session for this turn: resumes the prior one (fresh false), else a new one (fresh true). */
	private async open(client: AcpClient, messages: readonly any[], prior?: string): Promise<{ sessionId: string; fresh: boolean; note?: string }> {
		const cwd = this.deps.cwd();
		const meta = this.meta(messages);
		let note: string | undefined;
		if (prior) {
			if (this.sessions.has(prior)) return { sessionId: prior, fresh: false };
			try {
				const resumed = await client.request("session/resume", { sessionId: prior, cwd, mcpServers: [], ...(meta ? { _meta: meta } : {}) });
				this.sessions.set(prior, resumed?.models?.currentModelId ?? "");
				return { sessionId: prior, fresh: false };
			} catch (error) {
				if (error instanceof AcpError && error.code === AUTH_REQUIRED) throw new Error(`${error.message}: ${loginAdvice(this.dir)}`);
				// Only a session agy no longer has (or no resume at all) starts over; any other error fails the turn, and the
				// next turn tries the resume again.
				if (!(error instanceof AcpError) || (error.code !== NOT_FOUND && error.code !== METHOD_NOT_FOUND)) throw error;
				note = `agy could not resume session ${prior} (${error.message}); a new session starts with this conversation as text`;
			}
		}
		let created: any;
		try {
			created = await client.request("session/new", { cwd, mcpServers: [], ...(meta ? { _meta: meta } : {}) });
		} catch (error) {
			if (error instanceof AcpError && error.code === AUTH_REQUIRED) throw new Error(`${error.message}: ${loginAdvice(this.dir)}`);
			throw error;
		}
		const sessionId = created?.sessionId;
		if (typeof sessionId !== "string" || !sessionId) throw new Error("agy acp answered session/new without a sessionId");
		this.sessions.set(sessionId, created?.models?.currentModelId ?? "");
		return { sessionId, fresh: true, note };
	}

	/** Sets the session's model when it is not the requested one: session/set_model, else the model config option. */
	private async model(client: AcpClient, sessionId: string, modelId: string): Promise<void> {
		if (this.sessions.get(sessionId) === modelId) return;
		try {
			await client.request("session/set_model", { sessionId, modelId });
		} catch (error) {
			if (!(error instanceof AcpError) || error.code !== METHOD_NOT_FOUND) throw error;
			await client.request("session/set_config_option", { sessionId, configId: "model", value: modelId });
		}
		this.sessions.set(sessionId, modelId);
	}

	streamSimple(model: any, context: any, options: any = {}): EventSink {
		const stream = this.deps.createStream();
		const output: any = {
			role: "assistant",
			content: [],
			api: model.api ?? API,
			provider: model.provider ?? PROVIDER,
			model: model.id,
			usage: zeroUsage(),
			stopReason: "pending",
			timestamp: Date.now(),
		};
		this.turn(model, context, options, stream, output).catch((error: any) => {
			output.stopReason = options.signal?.aborted ? "aborted" : "error";
			output.errorMessage = String(error?.message ?? error);
			stream.push({ type: "error", reason: output.stopReason, error: output });
			stream.end();
		});
		return stream;
	}

	private async turn(model: any, context: any, options: any, stream: EventSink, output: any): Promise<void> {
		const signal: AbortSignal | undefined = options.signal;
		if (options.disableContinuation) {
			throw new Error("agy-acp keeps its conversation in agy: a replay without continuation (cache warming) is not sent");
		}
		if (signal?.aborted) throw new Error("aborted before agy acp was asked");
		const messages: readonly any[] = context?.messages ?? [];
		const prior = priorSession(messages);
		// Until the prompt reaches agy the turn names its session as pending: the next turn resumes it, and still sends
		// everything agy has not received (this turn's messages included).
		if (prior.sessionId) output.responseId = `${PENDING_PREFIX}${prior.sessionId}`;
		const limit = stallMs(this.deps.env);
		const { client, opened } = await this.setup((async () => {
			const client = await this.ready();
			const opened = await this.open(client, messages, prior.sessionId);
			output.responseId = `${PENDING_PREFIX}${opened.sessionId}`;
			await this.model(client, opened.sessionId, model.id);
			return { client, opened };
		})(), signal, limit);
		const { sessionId } = opened;
		const prompt = promptOf(messages, opened.fresh ? -1 : prior.index, opened.fresh || prior.index < 0);
		if (prompt.length === 0) throw new Error("agy-acp: nothing to send (no user message after agy's last answer)");
		if (signal?.aborted) throw new Error("aborted before the prompt was sent");

		stream.push({ type: "start", partial: output });
		let current: { type: "text" | "thinking"; index: number } | undefined;
		const close = () => {
			if (!current) return;
			const block = output.content[current.index];
			stream.push(current.type === "text"
				? { type: "text_end", contentIndex: current.index, content: block.text, partial: output }
				: { type: "thinking_end", contentIndex: current.index, content: block.thinking, partial: output });
			current = undefined;
		};
		const emit = (type: "text" | "thinking", delta: string) => {
			if (!delta) return;
			if (current?.type !== type) {
				close();
				output.content.push(type === "text" ? { type: "text", text: "" } : { type: "thinking", thinking: "" });
				current = { type, index: output.content.length - 1 };
				stream.push({ type: `${type}_start`, contentIndex: current.index, partial: output });
			}
			const block = output.content[current.index];
			if (type === "text") block.text += delta;
			else block.thinking += delta;
			stream.push({ type: `${type}_delta`, contentIndex: current.index, delta, partial: output });
		};
		/** Ends the line agy's text is on, when it is on one. */
		const endLine = () => {
			const block = current?.type === "text" ? output.content[current.index] : undefined;
			if (block?.text && !block.text.endsWith("\n")) emit("text", "\n");
		};
		const line = (text: string) => {
			endLine();
			emit("text", `› ${text}\n`);
		};
		if (opened.note) line(opened.note);

		// Each agy step is a text block of its own (steps.ts), where agy began it; its result is added there when it ends,
		// whatever came meanwhile.
		interface Step { index: number; label: string; ended: boolean }
		const steps = new Map<string, Step>();
		const addTo = (shown: Step, delta: string) => {
			output.content[shown.index].text += delta;
			stream.push({ type: "text_delta", contentIndex: shown.index, delta, partial: output });
		};
		const endStep = (shown: Step) => {
			if (shown.ended) return;
			shown.ended = true;
			stream.push({ type: "text_end", contentIndex: shown.index, content: output.content[shown.index].text, partial: output });
		};
		const step = (update: any) => {
			const id = String(update.toolCallId ?? `step-${steps.size}`);
			let shown = steps.get(id);
			if (!shown) {
				// An update of a step agy never announced counts only once it says how the step ended.
				if (update.sessionUpdate === "tool_call_update" && update.status !== "completed" && update.status !== "failed") return;
				endLine();
				close();
				output.content.push({ type: "text", text: "" });
				shown = { index: output.content.length - 1, label: stepLabel(update, this.deps.cwd()), ended: false };
				steps.set(id, shown);
				stream.push({ type: "text_start", contentIndex: shown.index, partial: output });
				addTo(shown, `› ${shown.label}\n`);
			}
			if (shown.ended) return;
			const result = stepResult(shown.label, update, this.deps.diff);
			if (result === undefined) return;
			addTo(shown, result);
			endStep(shown);
		};
		let lastText = ""; // agy's message text since its last step or thought
		this.updateHandlers.set(sessionId, (update) => {
			const chunk = update?.content;
			switch (update?.sessionUpdate) {
				case "agent_message_chunk":
					if (chunk?.type === "text") {
						lastText += String(chunk.text ?? "");
						emit("text", String(chunk.text ?? ""));
					}
					break;
				case "agent_thought_chunk":
					lastText = "";
					if (chunk?.type === "text") emit("thinking", String(chunk.text ?? ""));
					break;
				case "tool_call":
					lastText = "";
					step(update);
					break;
				case "tool_call_update":
					step(update);
					break;
			}
		});

		let finished = false;
		let stalled = false;
		let graceTimer: NodeJS.Timeout | undefined;
		let stallTimer: NodeJS.Timeout | undefined;
		let ending: Promise<void> | undefined;
		const cancel = () => {
			if (finished || graceTimer) return;
			client.notify("session/cancel", { sessionId });
			graceTimer = setTimeout(() => {
				if (!finished) ending = this.drop(client);
			}, this.deps.cancelGraceMs ?? CANCEL_GRACE_MS);
		};
		const touch = () => {
			if (stallTimer) clearTimeout(stallTimer);
			stallTimer = setTimeout(() => {
				stalled = true;
				cancel();
			}, limit);
		};
		this.activity.set(sessionId, touch);
		touch();
		const onAbort = () => cancel();
		signal?.addEventListener("abort", onAbort, { once: true });
		let result: any;
		try {
			// From here agy holds this turn's prompt: its answer (an error or a cancel included) is a history boundary.
			output.responseId = `${RESPONSE_PREFIX}${sessionId}`;
			result = await client.request("session/prompt", { sessionId, prompt });
		} catch (error) {
			if (signal?.aborted || stalled) result = { stopReason: "cancelled", failed: error };
			else throw error;
		} finally {
			finished = true;
			if (stallTimer) clearTimeout(stallTimer);
			if (graceTimer) clearTimeout(graceTimer);
			signal?.removeEventListener("abort", onAbort);
			this.updateHandlers.delete(sessionId);
			this.activity.delete(sessionId);
			// An ended agy's group is gone before the turn reports its end (no command of it outlives the turn): one this
			// turn ended, or one whose agy exited by itself during the turn.
			if (ending) await ending;
			if (!client.alive) await this.drop(client);
		}
		const mapped = stopOf(result?.stopReason);
		const failed = mapped.stop === "stop" || mapped.stop === "length" ? agyError(lastText) : undefined;
		if (mapped.note && mapped.stop !== "error") line(mapped.note);
		close();
		for (const shown of steps.values()) endStep(shown);
		output.usage = usageOf(result?.usage);
		if (stalled) {
			output.stopReason = "error";
			output.errorMessage = `agy acp sent no update for ${limit / 1_000} s: the turn was cancelled ` +
				"(PI_AGY_ACP_STALL_S sets the limit)";
			stream.push({ type: "error", reason: "error", error: output });
		} else if (mapped.stop === "aborted" || signal?.aborted) {
			output.stopReason = "aborted";
			output.errorMessage = "cancelled";
			stream.push({ type: "error", reason: "aborted", error: output });
		} else if (mapped.stop === "error" || failed) {
			output.stopReason = "error";
			output.errorMessage = failed ?? mapped.note;
			stream.push({ type: "error", reason: "error", error: output });
		} else {
			output.stopReason = mapped.stop;
			stream.push({ type: "done", reason: mapped.stop, message: output });
		}
		stream.end();
	}
}
