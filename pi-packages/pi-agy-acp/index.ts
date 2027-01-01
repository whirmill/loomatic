/**
 * pi-agy-acp (#648, docs/pi-agy-acp.md): Pi drives Antigravity through its Agent Client Protocol server, `agy acp`,
 * as the provider `agy-acp`: `pi --model agy-acp/<agy model id>`. Loomatic's first-party ACP client (principle 3,
 * owner decision 2026-12-31): the unmodified agy runs its own agent loop, tools, login and permissions; no model is
 * proxied, no credential is read. It registers the models a start names (`--model agy-acp/<id>`) and those of
 * PI_AGY_ACP_MODELS (comma-separated agy model IDs; the effort is part of agy's ID, so the models take no Pi thinking
 * level), starts nothing until the first turn, cancels Pi's own compaction while an agy-acp model is active (agy
 * compacts its own conversation) and ends agy's process group when the session or Pi ends.
 */
import { createAssistantMessageEventStream, getCurrentSystemMessage } from "@earendil-works/pi-ai";
import { type ExtensionAPI, generateDiffString } from "@earendil-works/pi-coding-agent";
import { prepareGeminiDir } from "./gemini-dir.ts";
import { AgyAcpProvider, API, PROVIDER, type PermissionOutcome, type PermissionRequest, reject } from "./provider.ts";

/** The agy model IDs to register: a `--model agy-acp/<id>[:thinking]` argument's, a `--model <id>` given with
 * `--provider agy-acp`, then PI_AGY_ACP_MODELS'. A Pi session resumed without either (`pi --continue`, `--resume`,
 * `--session`) registers none, so Pi cannot restore its agy-acp model: pass `--model` or PI_AGY_ACP_MODELS. */
export function modelIds(argv: readonly string[], env: NodeJS.ProcessEnv): string[] {
	const ids: string[] = [];
	const valueOf = (flag: string): string[] => {
		const values: string[] = [];
		argv.forEach((word, index) => {
			if (word === flag && index + 1 < argv.length) values.push(argv[index + 1]);
			else if (word.startsWith(`${flag}=`)) values.push(word.slice(flag.length + 1));
		});
		return values;
	};
	const provider = valueOf("--provider").at(-1);
	const add = (value: string | undefined) => {
		if (!value) return;
		let id: string;
		if (value.startsWith(`${PROVIDER}/`)) id = value.slice(PROVIDER.length + 1);
		else if (provider === PROVIDER && !value.includes("/")) id = value;
		else return;
		const colon = id.lastIndexOf(":");
		if (colon > 0) id = id.slice(0, colon);
		if (id && !ids.includes(id)) ids.push(id);
	};
	for (const value of valueOf("--model")) add(value);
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
		promptSections: (messages) => getCurrentSystemMessage(messages as any)?.sections,
		env: process.env,
		cwd: () => process.cwd(),
		permission,
		prepare: () => prepareGeminiDir(process.env),
		diff: (before, after) => generateDiffString(before, after).diff,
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
		// agy's whole process group is gone (SIGKILL after the grace, even when agy itself exited first) before Pi goes on.
		await provider.close();
	});
	// The process's own exit awaits nothing: the group is ended at once.
	process.once("exit", () => provider.closeNow());
}
