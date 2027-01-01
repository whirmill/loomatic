/**
 * Wake Pi with a custom message, guarded against a lost wake: a wake sent while Pi works sits in Pi's queue,
 * and Esc (or Alt+Up, which restores the queue to the editor) clears the queue, custom messages included,
 * without returning them anywhere. Each wake carries a token in `details.wake`; one not seen in the
 * conversation (message_end) when the agent settles (agent_settled, after which nothing queued runs) is sent
 * again, once per drop. A wake sent while Pi is idle starts its turn at once and is never queued.
 * Shared by index.ts (lane_wait, job_wait) and background.ts (Ctrl+B jobs); each extension gets its own guard.
 */
import type { ExtensionAPI, ExtensionContext } from "@earendil-works/pi-coding-agent";

export interface Wake {
	customType: string;
	content: string;
	deliverAs: "steer" | "followUp";
	details?: Record<string, unknown>;
}

export interface Waker {
	deliver(wake: Wake): void;
	/** The latest context, for isIdle(); every tool and handler that receives one passes it here. */
	use(ctx: ExtensionContext): void;
	/** Forget queued wakes (session shutdown). */
	clear(): void;
}

export function createWaker(pi: ExtensionAPI): Waker {
	const pending = new Map<string, Wake>();
	let context: ExtensionContext | undefined;
	let serial = 0;
	const deliver = (wake: Wake) => {
		const token = `${process.pid}.${Date.now()}.${++serial}`;
		// Idle: the wake starts a run at once (or right after the settle) and is never queued.
		if (!context || !context.isIdle()) pending.set(token, wake);
		pi.sendMessage({ customType: wake.customType, content: wake.content, display: true, details: { ...(wake.details ?? {}), wake: token } },
			{ triggerTurn: true, deliverAs: wake.deliverAs });
	};
	pi.on("message_end", (event, ctx) => {
		context = ctx;
		const message = event.message as { role?: string; details?: { wake?: unknown } };
		if (message?.role === "custom" && typeof message.details?.wake === "string") pending.delete(message.details.wake);
	});
	pi.on("agent_settled", (_event, ctx) => {
		context = ctx;
		// Nothing runs after a settle: a queued wake not yet in the conversation was cleared with the queue.
		const lost = [...pending.values()];
		pending.clear();
		for (const wake of lost) deliver(wake);
	});
	return { deliver, use: (ctx) => (context = ctx), clear: () => pending.clear() };
}
