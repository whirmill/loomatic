/**
 * Tell Herdr when Pi waits on a person: any blocking dialog reads `blocked`, not `idle`.
 *
 * Herdr's Pi integration (~/.pi/agent/extensions/herdr-agent-state.ts, installed by
 * `herdr integration install pi`) reports Pi's state with full authority, so Herdr skips
 * screen detection for Pi, and it reports `blocked` only while some extension emits
 * `herdr:blocked` ({ active, label }) on Pi's event bus. The question tool
 * (@juicesharp/rpiv-ask-user-question 2.16.0+) emits its own `herdr:blocked` pair around a
 * questionnaire (beside `rpiv:ask-user:blocked`); other dialogs emit nothing. Pi itself fires
 * `ui_prompt_start` / `ui_prompt_end` around every blocking extension prompt (select,
 * confirm, input, editor, custom), so this bridge forwards those: one `active: true` per
 * open prompt and one `active: false` when it closes. A questionnaire therefore counts
 * twice while it is open, and both pairs close, so the integration's counter stays
 * balanced. Without the integration (or outside Herdr) nobody listens and the events are
 * harmless.
 */
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";

export const HERDR_BLOCKED = "herdr:blocked";

export default function (pi: ExtensionAPI) {
	let open = 0;
	pi.on("ui_prompt_start", (event) => {
		open += 1;
		pi.events.emit(HERDR_BLOCKED, { active: true, label: event.title?.trim() || `Pi ${event.kind} prompt` });
	});
	pi.on("ui_prompt_end", () => {
		if (open === 0) return; // an end without a start (loaded mid-prompt): never drive the counter below zero
		open -= 1;
		pi.events.emit(HERDR_BLOCKED, { active: false });
	});
}
