/**
 * The `agy-acp` provider's turns (#648). Pi stays the front end; Antigravity runs the agent loop. Each Pi turn becomes
 * one `session/prompt` of an agy ACP session: agy runs its own tools (under the private dir's PreToolUse guards and
 * the permission answers below) and keeps its own history; Pi receives the turn's text, thinking and a one-line note
 * per agy step (display only: nothing runs twice, and no tool call ever reaches Pi). The agy session ID rides on the
 * assistant message's `responseId` (`agy-acp:<id>`), so a later turn, a restarted Pi or a resumed Pi session goes on
 * with `session/resume` in a new `agy acp` process; without one (the first turn, or a conversation begun on another
 * model) a new session starts with Pi's system prompt appended (`_meta.antigravity.systemPrompt.append`) and the
 * earlier transcript as text. Cancelling sends `session/cancel` and, when agy does not end the turn within the grace,
 * ends its process group; a turn with no update for the stall limit is cancelled the same way.
 */
import { AcpClient, AcpError, AUTH_REQUIRED, METHOD_NOT_FOUND, NOT_FOUND } from "./acp.ts";

export const PROVIDER = "agy-acp";
export const API = "agy-acp";
/** The responseId prefix that names an agy session. */
export const RESPONSE_PREFIX = "agy-acp:";
/** The ACP protocol version this client speaks. */
export const PROTOCOL_VERSION = 1;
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
	systemPrompt: (messages: readonly any[]) => string | undefined;
	env: NodeJS.ProcessEnv;
	cwd: () => string;
	/** The answer to a permission request the lane guard left to the normal flow. */
	permission: (request: PermissionRequest) => Promise<PermissionOutcome>;
	/** The private dir, prepared (throws when it cannot be). */
	prepare: () => string;
	/** How long a cancelled turn may take (CANCEL_GRACE_MS; a test's own). */
	cancelGraceMs?: number;
}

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

/** The agy session a transcript continues: the last agy-acp assistant message's, and where it is (-1: none). */
export function priorSession(messages: readonly any[]): { sessionId?: string; index: number } {
	for (let index = messages.length - 1; index >= 0; index--) {
		const message = messages[index];
		if (message?.role === "assistant" && message.provider === PROVIDER &&
			typeof message.responseId === "string" && message.responseId.startsWith(RESPONSE_PREFIX)) {
			const sessionId = message.responseId.slice(RESPONSE_PREFIX.length);
			if (sessionId) return { sessionId, index };
		}
	}
	return { index: -1 };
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

/** The earlier transcript (before the last user message) as text, for a session that starts mid-conversation. */
export function handoff(messages: readonly any[]): string {
	const lines: string[] = [];
	for (const message of messages) {
		if (message?.role === "user") lines.push(`User: ${textOf(message.content)}`);
		else if (message?.role === "assistant") {
			const text = textOf(message.content);
			if (text) lines.push(`Assistant: ${text}`);
		} else if (message?.role === "toolResult") lines.push(`(tool ${message.toolName ?? "result"}: ${textOf(message.content).slice(0, 2_000)})`);
	}
	return lines.length ? `Earlier in this conversation (another model, before you joined):\n\n${lines.join("\n\n")}` : "";
}

/** The prompt of a turn: the user messages after the agy session's last answer; for a new session (index -1), the
 * earlier transcript as text first, then the last user message. */
export function promptOf(messages: readonly any[], index: number, fresh: boolean): any[] {
	const rest = messages.slice(index + 1).filter((message) => message?.role !== "system");
	if (!fresh) return rest.filter((message) => message?.role === "user").flatMap(blocksOf);
	let last = rest.length - 1;
	while (last >= 0 && rest[last]?.role !== "user") last--;
	const before = handoff(last >= 0 ? rest.slice(0, last) : rest);
	return [...(before ? [{ type: "text", text: before }] : []), ...(last >= 0 ? blocksOf(rest[last]) : [])];
}

/** One agy step as a display line. */
function stepLine(update: any): string {
	const title = String(update.title ?? update.toolCallId ?? "step").replace(/\s+/g, " ").trim().slice(0, 200);
	return `${update.kind ? `${update.kind}: ` : ""}${title}`;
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
	private client?: AcpClient;
	private starting?: Promise<AcpClient>;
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

	private async start(): Promise<AcpClient> {
		this.dir = this.deps.prepare();
		const client = new AcpClient({
			command: this.command(),
			args: ["acp", "--stdio", "--gemini-dir", this.dir, "--include-default-customizations=false"],
			cwd: this.deps.cwd(),
			env: this.deps.env,
		});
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
			if (this.client === client) {
				this.client = undefined;
				this.sessions.clear();
			}
		});
		await client.request("initialize", {
			protocolVersion: PROTOCOL_VERSION,
			clientCapabilities: { fs: { readTextFile: false, writeTextFile: false }, terminal: false },
			clientInfo: { name: "pi-agy-acp", version: "0.1.0" },
		});
		this.client = client;
		return client;
	}

	/** The running client, started when there is none. */
	private async ready(): Promise<AcpClient> {
		if (this.client?.alive) return this.client;
		if (!this.starting) {
			this.starting = this.start().finally(() => {
				this.starting = undefined;
			});
		}
		return this.starting;
	}

	/** Ends agy's process group (session shutdown, process exit). */
	close(): void {
		this.client?.kill();
		this.client = undefined;
		this.sessions.clear();
	}

	/** The session meta: Pi's system prompt appended to agy's. */
	private meta(messages: readonly any[]): Record<string, unknown> | undefined {
		const append = this.deps.systemPrompt(messages)?.trim();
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
				if (!(error instanceof AcpError)) throw error;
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
		const client = await this.ready();
		const prior = priorSession(messages);
		const opened = await this.open(client, messages, prior.sessionId);
		const { sessionId } = opened;
		output.responseId = `${RESPONSE_PREFIX}${sessionId}`;
		await this.model(client, sessionId, model.id);
		const prompt = promptOf(messages, opened.fresh ? -1 : prior.index, opened.fresh);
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
		const line = (text: string) => {
			const block = current?.type === "text" ? output.content[current.index] : undefined;
			const lead = block && block.text && !block.text.endsWith("\n") ? "\n" : "";
			emit("text", `${lead}› ${text}\n`);
		};
		if (opened.note) line(opened.note);

		const steps = new Map<string, string>();
		this.updateHandlers.set(sessionId, (update) => {
			const chunk = update?.content;
			switch (update?.sessionUpdate) {
				case "agent_message_chunk":
					if (chunk?.type === "text") emit("text", String(chunk.text ?? ""));
					break;
				case "agent_thought_chunk":
					if (chunk?.type === "text") emit("thinking", String(chunk.text ?? ""));
					break;
				case "tool_call": {
					const shown = stepLine(update);
					if (update.toolCallId) steps.set(update.toolCallId, shown);
					line(shown);
					break;
				}
				case "tool_call_update":
					if (update.status === "failed") line(`failed: ${steps.get(update.toolCallId) ?? stepLine(update)}`);
					break;
			}
		});

		let finished = false;
		let stalled = false;
		let graceTimer: NodeJS.Timeout | undefined;
		const limit = stallMs(this.deps.env);
		let stallTimer: NodeJS.Timeout | undefined;
		const cancel = () => {
			if (finished || graceTimer) return;
			client.notify("session/cancel", { sessionId });
			graceTimer = setTimeout(() => {
				if (!finished) client.kill();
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
		}
		const mapped = stopOf(result?.stopReason);
		if (mapped.note && mapped.stop !== "error") line(mapped.note);
		close();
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
		} else if (mapped.stop === "error") {
			output.stopReason = "error";
			output.errorMessage = mapped.note;
			stream.push({ type: "error", reason: "error", error: output });
		} else {
			output.stopReason = mapped.stop;
			stream.push({ type: "done", reason: mapped.stop, message: output });
		}
		stream.end();
	}
}
