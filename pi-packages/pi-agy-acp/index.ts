/**
 * pi-agy-acp (#648, docs/pi-agy-acp.md): Pi drives Antigravity through its Agent Client Protocol server, `agy acp`,
 * as the provider `agy-acp`: `pi --model agy-acp/<agy model id>`. Loomatic's first-party ACP client (principle 3,
 * owner decision 2026-12-31): the unmodified agy runs its own agent loop, tools, login and permissions; no model is
 * proxied, no credential is read. It registers the models a start names (`--model agy-acp/<id>`) and those of
 * PI_AGY_ACP_MODELS (comma-separated agy model IDs; the effort is part of agy's ID, so the models take no Pi thinking
 * level), starts nothing until the first turn, cancels Pi's own compaction while an agy-acp model is active (agy
 * compacts its own conversation) and ends agy's process group when the session or Pi ends.
 */
import { createAssistantMessageEventStream, getCurrentSystemPrompt } from "@earendil-works/pi-ai";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";
import { prepareGeminiDir } from "./gemini-dir.ts";
import { AgyAcpProvider, API, PROVIDER, type PermissionOutcome, type PermissionRequest, reject } from "./provider.ts";

/** The agy model IDs to register: a `--model agy-acp/<id>[:thinking]` argument's, then PI_AGY_ACP_MODELS'. */
export function modelIds(argv: readonly string[], env: NodeJS.ProcessEnv): string[] {
	const ids: string[] = [];
	const add = (value: string | undefined) => {
		if (!value?.startsWith(`${PROVIDER}/`)) return;
		let id = value.slice(PROVIDER.length + 1);
		const colon = id.lastIndexOf(":");
		if (colon > 0) id = id.slice(0, colon);
		if (id && !ids.includes(id)) ids.push(id);
	};
	argv.forEach((word, index) => {
		if (word === "--model") add(argv[index + 1]);
		else if (word.startsWith("--model=")) add(word.slice("--model=".length));
	});
	for (const id of (env.PI_AGY_ACP_MODELS ?? "").split(",")) {
		const trimmed = id.trim();
		if (trimmed && !ids.includes(trimmed)) ids.push(trimmed);
	}
	return ids;
}

/** A Pi model entry for an agy model ID: agy's context and limits are agy's own; no cost (a subscription). */
export function modelEntry(id: string) {
	return {
		id,
		name: `${id} (agy acp)`,
		reasoning: false,
		input: ["text", "image"],
		cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 },
		contextWindow: 1_000_000,
		maxTokens: 65_536,
	};
}

export default function (pi: ExtensionAPI) {
	let ui: any;
	const permission = async (request: PermissionRequest): Promise<PermissionOutcome> => {
		// Outside a lane, the user answers in Pi; with no UI (print or RPC mode), nobody can: refused.
		if (!ui?.select || request.options.length === 0) return reject(request.options);
		const title = `agy asks to run: ${request.toolCall?.title ?? request.toolCall?.kind ?? "a tool"}`;
		const names = request.options.map((option) => option.name || option.kind || option.optionId);
		const chosen = await ui.select(title, names);
		const index = names.indexOf(chosen);
		return index >= 0 ? { outcome: "selected", optionId: request.options[index].optionId } : { outcome: "cancelled" };
	};
	const provider = new AgyAcpProvider({
		createStream: createAssistantMessageEventStream,
		systemPrompt: (messages) => getCurrentSystemPrompt(messages as any),
		env: process.env,
		cwd: () => process.cwd(),
		permission,
		prepare: () => prepareGeminiDir(process.env),
	});
	pi.registerProvider(PROVIDER, {
		name: "Antigravity (agy acp)",
		baseUrl: "acp://agy",
		apiKey: "agy-acp-uses-agy-login",
		api: API,
		models: modelIds(process.argv, process.env).map(modelEntry),
		streamSimple: (model: any, context: any, options: any) => provider.streamSimple(model, context, options) as any,
	} as any);
	pi.on("session_start", async (_event, ctx) => {
		ui = ctx.hasUI ? ctx.ui : undefined;
	});
	pi.on("session_before_compact", async (_event, ctx) => {
		if (ctx.model?.provider === PROVIDER) return { cancel: true };
		return undefined;
	});
	pi.on("session_shutdown", async () => {
		ui = undefined;
		provider.close();
	});
	process.once("exit", () => provider.close());
}
