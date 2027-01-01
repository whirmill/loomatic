/**
 * Lane prompt for Pi (#690, docs/pi-harness.md): in a delegated lane, each request carries Pi's system prompt without
 * its `docs` section (the pointers to Pi's own documentation), which a lane does not need: 546 to 651 input tokens of a
 * session's first request. Every other section, the tool declarations and the conversation stay as Pi built them.
 *
 * A SYSTEM.md cannot do it: a custom prompt replaces the preamble and drops tools, rules and docs together. The
 * `context_with_system` hook works on Pi's per-request copy, so the session file still records the whole prompt and a
 * session resumed outside a lane sends it again. A root session (inLane false) is never touched.
 */
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";
import { inLane } from "./root-notify.ts";

/** Pi's name for the section (core/system-prompt.js, buildSystemPromptSections). */
export const DOCS_SECTION = "docs";

type PromptMessage = {
	role?: string;
	content?: unknown;
	sections?: Record<string, string | null>;
	toolsAdded?: unknown[];
	toolsRemoved?: unknown[];
	[key: string]: unknown;
};

/** Whether a system message still says something: text, a section or a tool change. */
function carriesAnything(message: PromptMessage): boolean {
	return Boolean((message.content as string | unknown[] | undefined)?.length || message.sections ||
		message.toolsAdded?.length || message.toolsRemoved?.length);
}

/**
 * A copy of `messages` without the docs section, undefined when no system message names it. Later system messages
 * patch sections by name (null removes one): their docs entry goes too, and with it a patch that held nothing else.
 * The leading message always stays: providers read the prompt and the tools there.
 */
export function withoutDocsSection<T extends PromptMessage>(messages: readonly T[]): T[] | undefined {
	let changed = false;
	const result: T[] = [];
	for (const [index, message] of messages.entries()) {
		if (message.role !== "system" || !message.sections || !Object.hasOwn(message.sections, DOCS_SECTION)) {
			result.push(message);
			continue;
		}
		changed = true;
		const { sections, ...rest } = message;
		const kept = Object.entries(sections).filter(([name]) => name !== DOCS_SECTION);
		const next = (kept.length > 0 ? { ...message, sections: Object.fromEntries(kept) } : rest) as T;
		if (index === 0 || carriesAnything(next)) result.push(next);
	}
	return changed ? result : undefined;
}

export default function (pi: ExtensionAPI) {
	pi.on("context_with_system", (event) => {
		if (!inLane(process.env)) return undefined;
		const messages = withoutDocsSection(event.messages as unknown as readonly PromptMessage[]);
		return messages ? { messages: messages as unknown as typeof event.messages } : undefined;
	});
}
