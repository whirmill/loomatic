/**
 * Strip empty text blocks from `custom` and `user` messages before each LLM request,
 * dropping any `custom` or `user` message left with no content.
 *
 * `pi-worktrunk@0.13.2` appends a display-only `custom_message` (`customType: "pi-worktrunk"`,
 * `content: ""`) to the moved session when switching worktrees and does not register a `context`
 * hook to exclude it. Pi's `convertToLlm` turns `{ role: "custom", content: "" }` into a user
 * message `[{ type: "text", text: "" }]`, and `@earendil-works/pi-ai`'s `google-interactions`
 * adapter (`google-ai-ultra`) forwards it verbatim as `{ type: "user_input", content: [{ type: "text", text: "" }] }`,
 * which Google's Interactions API rejects with `400 Missing text in content of type text.` on
 * every subsequent turn (and on every fork derived from that session).
 *
 * The `context` hook runs non-destructively on Pi's per-request copy, so the TUI keeps rendering
 * the `↪ Session moved` transition card from the session transcript while no empty text block
 * reaches any provider.
 */
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";

type ContentBlock = { type?: string; text?: string; [key: string]: unknown };
type ContextMessage = { role?: string; content?: unknown; [key: string]: unknown };

function isEmptyTextBlock(block: unknown): boolean {
	if (typeof block !== "object" || block === null) return false;
	const candidate = block as ContentBlock;
	return candidate.type === "text" && (!candidate.text || candidate.text.length === 0);
}

/**
 * Return a sanitized copy of `messages` when any empty `custom`/`user` text block or
 * empty `custom`/`user` message is removed, or `undefined` when nothing needs changing.
 */
export function sanitizeContextMessages<T extends ContextMessage>(messages: readonly T[]): T[] | undefined {
	let changed = false;
	const result: T[] = [];
	for (const message of messages) {
		if (message.role !== "custom" && message.role !== "user") {
			result.push(message);
			continue;
		}
		const content = message.content;
		if (typeof content === "string") {
			if (content.length === 0) {
				changed = true;
				continue;
			}
			result.push(message);
			continue;
		}
		if (Array.isArray(content)) {
			const filtered = content.filter((block) => !isEmptyTextBlock(block));
			if (filtered.length === 0) {
				changed = true;
				continue;
			}
			if (filtered.length !== content.length) {
				changed = true;
				result.push({ ...message, content: filtered });
				continue;
			}
		}
		result.push(message);
	}
	return changed ? result : undefined;
}

export default function (pi: ExtensionAPI) {
	pi.on("context", (event) => {
		const messages = sanitizeContextMessages(event.messages as unknown as readonly ContextMessage[]);
		return messages ? { messages: messages as typeof event.messages } : undefined;
	});
}
