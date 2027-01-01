/**
 * TUI rendering for background jobs:
 * - Compact, expandable (`Ctrl+O`) message renderers for `pi-bg` and `loomux-job` completion messages so the
 *   chat shows clean Claude Code-style rows instead of the raw LLM prompt box.
 * - Interactive `/jobs` overlay (`ctx.ui.custom(..., { overlay: true })`) with live elapsed durations, live
 *   log tail preview, pane focus (`f`) for `loomux-job`, stop (`k`), and close (`Esc`).
 */
import { isKeyRelease, matchesKey, truncateToWidth, visibleWidth } from "@earendil-works/pi-tui";

export interface ThemeLike {
	fg(token: string, text: string): string;
	bold?(text: string): string;
}

export interface MessageRenderOptions {
	expanded: boolean;
	outputPad?: number;
	keyText?(keybinding: string): string;
}

export interface JobMessageDetails {
	job?: string;
	summary?: string;
	command?: string;
	state?: string;
	exitCode?: number | null;
	error?: string;
	duration?: string;
	logPath?: string;
	tail?: string[];
}

export interface JobSnapshot {
	name: string;
	kind: "pi-bg" | "loomux-job";
	backend?: string;
	state: string;
	exitCode?: number | null;
	summary: string;
	command?: string;
	startedAt?: number;
	endedAt?: number;
	logPath?: string;
	focus?: string[];
	tail: () => string[];
}

export interface JobsOverlayOptions {
	list: () => JobSnapshot[];
	onStop: (job: JobSnapshot) => Promise<string>;
	onFocus: (job: JobSnapshot) => Promise<string | undefined>;
	initialName?: string;
	formatDuration: (ms: number) => string;
	tui: { requestRender(): void; terminal?: { rows?: number } };
	theme: ThemeLike;
	done: () => void;
	refreshMs?: number;
}

const COLLAPSED_LINES = 3;
const EXPANDED_LINES = 40;
const LIST_WINDOW = 6;
const TAIL_WINDOW = 10;

function stripControl(text: string): string {
	return text
		.replace(/\x1b\[[0-?]*[ -/]*[@-~]/g, "")
		.replace(/\x1b\][^\x07\x1b]*(\x07|\x1b\\)/g, "")
		.replace(/\x1b[P_^X][\s\S]*?(?:\x1b\\|\x07|$)/g, "")
		.replace(/\x1b./g, "")
		.replace(/\t/g, "   ")
		.replace(/[\x00-\x08\x0b\x0c\x0e-\x1f\x7f-\x9f]/g, "");
}

function cleanLine(text: string): string {
	return stripControl(text).replace(/\r?\n/g, " ").trim();
}

function extractContent(content: unknown): string {
	if (typeof content === "string") return content;
	if (!Array.isArray(content)) return "";
	return content
		.filter((part): part is { type: string; text?: string } => Boolean(part && typeof part === "object"))
		.filter((part) => part.type === "text" && typeof part.text === "string")
		.map((part) => part.text!)
		.join("\n");
}

function bold(theme: ThemeLike, text: string): string {
	return typeof theme.bold === "function" ? theme.bold(text) : text;
}

function fit(line: string, width: number, ellipsis = "…"): string {
	if (width <= 0) return "";
	return visibleWidth(line) > width ? truncateToWidth(line, width, ellipsis) : line;
}

interface ParsedMessage {
	title: string;
	arg: string;
	status: string;
	tone: "success" | "warning" | "error";
	command?: string;
	logPath?: string;
	tail: string[];
	verdict?: string;
}

function parseJobMessage(customType: string, rawContent: string, details?: JobMessageDetails): ParsedMessage {
	if (details && typeof details.job === "string") {
		const state = details.state ?? (details.exitCode === 0 ? "done" : "failed");
		const tone: "success" | "warning" | "error" = state === "done" ? "success" : state === "stopped" ? "warning" : "error";
		const statusCore = state === "stopped"
			? "stopped"
			: details.exitCode != null
				? `exit ${details.exitCode}`
				: cleanLine(details.error ?? state);
		const status = details.duration ? `${statusCore} · ${cleanLine(details.duration)}` : statusCore;
		const summary = cleanLine(details.summary ?? "");
		const arg = summary ? `${cleanLine(details.job)} · ${summary}` : cleanLine(details.job);
		const tail = Array.isArray(details.tail) ? details.tail.map((line) => stripControl(String(line))) : [];
		const verdict = state === "done" ? "RESULT: done"
			: state === "stopped" ? "RESULT: BLOCKED stopped"
			: `RESULT: BLOCKED ${details.exitCode == null ? (cleanLine(details.error ?? "") || "no exit code") : `exit ${details.exitCode}`}`;
		return {
			title: "Background",
			arg,
			status,
			tone,
			command: details.command ? cleanLine(details.command) : undefined,
			logPath: details.logPath ? cleanLine(details.logPath) : undefined,
			tail,
			verdict,
		};
	}

	const lines = stripControl(rawContent).split("\n");
	while (lines.length && !lines.at(-1)!.trim()) lines.pop();
	const verdictIdx = lines.findLastIndex((line) => /^RESULT:\s*/.test(line.trim()));
	const verdict = verdictIdx >= 0 ? lines[verdictIdx]!.trim() : undefined;
	const body = verdictIdx >= 0 ? lines.slice(0, verdictIdx) : lines.slice();
	const head = cleanLine(body[0] ?? customType);
	const tone: "success" | "warning" | "error" = verdict === "RESULT: done"
		? "success"
		: verdict === "RESULT: BLOCKED stopped"
			? "warning"
			: verdict
				? "error"
				: /\bfailed\b|\berror\b/i.test(head)
					? "error"
					: "success";

	let command: string | undefined;
	let logPath: string | undefined;
	const tail: string[] = [];
	let inTail = false;
	for (let i = 1; i < body.length; i++) {
		const line = body[i]!;
		const trimmed = line.trim();
		if (!inTail && trimmed.startsWith("Command:")) {
			command = cleanLine(trimmed.slice("Command:".length));
			continue;
		}
		if (!inTail && /^log:/i.test(trimmed)) {
			logPath = cleanLine(trimmed.slice(4));
			continue;
		}
		if (!inTail && /^started .+;\s*cwd /i.test(trimmed)) {
			if (!command) command = cleanLine(trimmed);
			continue;
		}
		if (!inTail && (/^(?:Last lines|Output):$/.test(trimmed) || /^last \d+ lines of output:$/i.test(trimmed))) {
			inTail = true;
			continue;
		}
		if (!inTail && (trimmed === "(no output)" || trimmed === "no output")) continue;
		if (inTail) tail.push(line.startsWith("  ") ? line.slice(2) : line);
		else if (trimmed) tail.push(line);
	}

	const bgMatch = /^Background job (\S+) \((.+?)\) (ended: .+|was stopped by the user .+)\.$/.exec(head);
	if (bgMatch) {
		const [, name, summary, rest] = bgMatch;
		const status = rest!.startsWith("was stopped") ? rest!.replace("was stopped by the user ", "stopped ") : rest!.replace(/^ended:\s*/, "");
		return { title: "Background", arg: `${name} · ${summary}`, status, tone, command, logPath, tail, verdict };
	}

	// Real loomux-job result header (`tools/loomux/internal/job/runner.go`):
	// `loomux-job <name>: exit <code> after <dur> (<summary>)[; <why>]`
	const muxMatch = /^loomux-job (\S+): (exit -?\d+ after [^(]+?) \((.+?)\)(; .+)?$/.exec(head);
	if (muxMatch) {
		const [, name, statusCore, summary, why] = muxMatch;
		const status = `${statusCore!.trim()}${why ?? ""}`;
		return { title: "Job", arg: `${name} · ${summary}`, status, tone, command, logPath, tail, verdict };
	}

	return {
		title: customType === "loomux-job" ? "Job" : "Background",
		arg: head,
		status: verdict ? verdict.replace(/^RESULT:\s*/, "") : "",
		tone,
		command,
		logPath,
		tail,
		verdict,
	};
}

/** Compact, expandable (`Ctrl+O`) renderer for `pi-bg` and `loomux-job` completion custom messages. */
export function createJobMessageRenderer() {
	return (
		message: { customType?: string; content?: unknown; details?: unknown },
		options: MessageRenderOptions,
		theme: ThemeLike,
	) => {
		const pad = " ".repeat(Math.max(0, options.outputPad ?? 1));
		const parsed = parseJobMessage(
			message.customType ?? "pi-bg",
			extractContent(message.content),
			message.details && typeof message.details === "object" ? (message.details as JobMessageDetails) : undefined,
		);
		let expandKey = "";
		try {
			expandKey = options.keyText?.("app.tools.expand") ?? "";
		} catch {}
		const expandSuffix = expandKey ? ` (${expandKey} to expand)` : "";

		return {
			render(width: number): string[] {
				if (width <= 0) return [];
				const rows: string[] = [];
				const bullet = theme.fg(parsed.tone, "⏺ ");
				const title = theme.fg("toolTitle", bold(theme, parsed.title));
				const suffix = parsed.status ? theme.fg("muted", ` (${parsed.status})`) : "";
				rows.push(fit(`${pad}${bullet}${title}(${parsed.arg})${suffix}`, width));

				const elbow = `${pad}${theme.fg("muted", "  ⎿  ")}`;
				const indent = `${pad}     `;
				let firstRow = true;
				const push = (text: string) => {
					rows.push(fit(`${firstRow ? elbow : indent}${text}`, width));
					firstRow = false;
				};

				if (options.expanded) {
					if (parsed.command) push(theme.fg("muted", `Command: ${parsed.command}`));
					if (parsed.logPath) push(theme.fg("muted", `Log: ${parsed.logPath}`));
					const shown = parsed.tail.slice(-EXPANDED_LINES);
					if (parsed.tail.length > shown.length) {
						push(theme.fg("muted", `… ${parsed.tail.length - shown.length} earlier lines not shown`));
					}
					if (shown.length) {
						for (const line of shown) push(theme.fg("toolOutput", line));
					} else {
						push(theme.fg("muted", "(no output)"));
					}
					if (parsed.verdict) push(theme.fg(parsed.tone, parsed.verdict));
				} else {
					const hasMeta = Boolean(parsed.command || parsed.logPath);
					const hidden = Math.max(0, parsed.tail.length - COLLAPSED_LINES);
					const shown = parsed.tail.slice(-COLLAPSED_LINES);
					if (hidden > 0) push(theme.fg("muted", `… +${hidden} ${hidden === 1 ? "line" : "lines"}${expandSuffix}`));
					if (shown.length) {
						for (const line of shown) push(theme.fg("toolOutput", line));
						if (hidden === 0 && hasMeta && expandSuffix) push(theme.fg("muted", expandSuffix.trim()));
					} else {
						push(theme.fg("muted", `(no output)${hasMeta ? expandSuffix : ""}`));
					}
				}
				return rows;
			},
			invalidate() {},
		};
	};
}

/** Interactive `/jobs` overlay component with live durations, live log tail, focus (`f`) and stop (`k`). */
export function createJobsOverlay(opts: JobsOverlayOptions) {
	let items: JobSnapshot[] = [];
	let selectedName: string | undefined = opts.initialName;
	let statusText = "";
	let statusTone: "muted" | "error" | "success" = "muted";
	let busy = false;
	let disposed = false;

	const reload = () => {
		items = opts.list();
		if (!items.length) {
			selectedName = undefined;
			return;
		}
		if (!selectedName || !items.some((item) => item.name === selectedName)) {
			selectedName = items[0]!.name;
		}
	};
	reload();

	const selectedIndex = () => Math.max(0, items.findIndex((item) => item.name === selectedName));
	const selected = (): JobSnapshot | undefined => items[selectedIndex()];

	const intervalMs = opts.refreshMs ?? 1000;
	let timer: NodeJS.Timeout | undefined;
	if (intervalMs > 0) {
		timer = setInterval(() => {
			if (disposed) return;
			reload();
			opts.tui.requestRender();
		}, intervalMs);
		timer.unref?.();
	}

	const glyphFor = (job: JobSnapshot): string => {
		if (job.state === "running") return opts.theme.fg("accent", "●");
		if (job.state === "done") return opts.theme.fg("success", "✓");
		if (job.state === "stopped") return opts.theme.fg("warning", "■");
		return opts.theme.fg("error", "✗");
	};

	const durationFor = (job: JobSnapshot, now: number): string => {
		if (job.startedAt === undefined) return "";
		return opts.formatDuration(Math.max(0, (job.endedAt ?? now) - job.startedAt));
	};

	const close = () => {
		if (disposed) return;
		dispose();
		opts.done();
	};

	const dispose = () => {
		disposed = true;
		if (timer) {
			clearInterval(timer);
			timer = undefined;
		}
	};

	return {
		handleInput(data: string) {
			if (disposed || isKeyRelease(data)) return;
			if (matchesKey(data, "escape") || matchesKey(data, "ctrl+c") || data === "q" || data === "Q") {
				close();
				return;
			}
			if (matchesKey(data, "up")) {
				if (items.length) {
					const idx = (selectedIndex() - 1 + items.length) % items.length;
					selectedName = items[idx]!.name;
					statusText = "";
					opts.tui.requestRender();
				}
				return;
			}
			if (matchesKey(data, "down")) {
				if (items.length) {
					const idx = (selectedIndex() + 1) % items.length;
					selectedName = items[idx]!.name;
					statusText = "";
					opts.tui.requestRender();
				}
				return;
			}
			if (data === "r" || data === "R") {
				reload();
				statusText = "Refreshed";
				statusTone = "muted";
				opts.tui.requestRender();
				return;
			}
			const current = selected();
			if (!current || busy) return;
			if (data === "k" || data === "K") {
				if (current.state !== "running") {
					statusText = `${current.name} is not running`;
					statusTone = "muted";
					opts.tui.requestRender();
					return;
				}
				busy = true;
				statusText = `Stopping ${current.name}…`;
				statusTone = "muted";
				opts.tui.requestRender();
				void opts.onStop(current).then((msg) => {
					if (disposed) return;
					statusText = msg;
					statusTone = /failed/i.test(msg) ? "error" : "success";
					reload();
				}, (err) => {
					if (disposed) return;
					statusText = err instanceof Error ? err.message : String(err);
					statusTone = "error";
				}).finally(() => {
					busy = false;
					if (!disposed) opts.tui.requestRender();
				});
				return;
			}
			if ((data === "f" || data === "F" || matchesKey(data, "enter")) && current.focus) {
				busy = true;
				statusText = `Focusing ${current.name}…`;
				statusTone = "muted";
				opts.tui.requestRender();
				void opts.onFocus(current).then((err) => {
					if (disposed) return;
					if (err) {
						statusText = err;
						statusTone = "error";
						opts.tui.requestRender();
					} else {
						close();
					}
				}, (err) => {
					if (disposed) return;
					statusText = err instanceof Error ? err.message : String(err);
					statusTone = "error";
					opts.tui.requestRender();
				}).finally(() => {
					busy = false;
				});
			}
		},
		render(width: number): string[] {
			if (width < 10) return [];
			reload();
			const now = Date.now();
			const inner = Math.max(1, width - 4);
			const border = (text: string) => opts.theme.fg("muted", text);
			const row = (content: string) => {
				const clipped = fit(content, inner);
				const pad = " ".repeat(Math.max(0, inner - visibleWidth(clipped)));
				return `${border("│")} ${clipped}${pad} ${border("│")}`;
			};
			const divider = border(`├${"─".repeat(width - 2)}┤`);
			const top = border(`╭${"─".repeat(width - 2)}╮`);
			const bottom = border(`╰${"─".repeat(width - 2)}╯`);

			const runningCount = items.filter((job) => job.state === "running").length;
			const title = `${opts.theme.fg("accent", bold(opts.theme, "Background jobs"))} ${opts.theme.fg("muted", `(${runningCount} running · ${items.length} total)`)}`;
			const lines: string[] = [top, row(title), divider];

			// Size list and tail windows to the overlay height budget (~80% of terminal rows) so the status line,
			// key hints and bottom border stay visible even on short (e.g. 24-row) panes.
			const maxRows = opts.tui.terminal?.rows ? Math.max(11, Math.floor(opts.tui.terminal.rows * 0.8)) : 28;
			const footerRows = 3 + (statusText ? 1 : 0); // divider + [status] + hints + bottom
			const current = selected();
			const detailOverhead = current ? (2 + (current.logPath ? 1 : 0)) : 0; // divider + detailHead + [logPath]
			const bodyBudget = Math.max(2, maxRows - lines.length - footerRows - detailOverhead);
			const listLimit = Math.max(1, Math.min(LIST_WINDOW, items.length, current ? Math.max(1, Math.min(LIST_WINDOW, bodyBudget - 2)) : bodyBudget));

			if (!items.length) {
				lines.push(row(opts.theme.fg("muted", "No background jobs.")));
			} else {
				const idx = selectedIndex();
				const start = Math.max(0, Math.min(idx - Math.floor(listLimit / 2), items.length - listLimit));
				const visible = items.slice(start, start + listLimit);
				for (const job of visible) {
					const active = job.name === selectedName;
					const cursor = active ? opts.theme.fg("accent", "❯") : " ";
					const stateLabel = job.exitCode != null && job.state !== "running" ? `${job.state} (${job.exitCode})` : job.state;
					const age = durationFor(job, now);
					const source = job.kind === "loomux-job" ? `loomux-job, ${job.backend ?? "mux"}` : "pi-bg";
					const meta = [stateLabel, age, source].filter(Boolean).join(" · ");
					const namePart = active ? opts.theme.fg("accent", bold(opts.theme, job.name)) : job.name;
					lines.push(row(`${cursor} ${glyphFor(job)} ${namePart} ${opts.theme.fg("muted", `[${meta}]`)} ${cleanLine(job.summary)}`));
				}
				const extraScrollRow = items.length > listLimit && (lines.length + 1 + detailOverhead + 1 + footerRows <= maxRows);
				if (extraScrollRow) {
					lines.push(row(opts.theme.fg("muted", `Showing ${start + 1}-${start + visible.length} of ${items.length}`)));
				}
				if (current) {
					lines.push(divider);
					const detailHead = current.command
						? `${opts.theme.fg("toolTitle", bold(opts.theme, current.name))} ${opts.theme.fg("muted", cleanLine(current.command))}`
						: `${opts.theme.fg("toolTitle", bold(opts.theme, current.name))} ${opts.theme.fg("muted", cleanLine(current.summary))}`;
					lines.push(row(detailHead));
					if (current.logPath) lines.push(row(opts.theme.fg("dim", `Log: ${cleanLine(current.logPath)}`)));
					const tailLimit = Math.max(1, Math.min(TAIL_WINDOW, maxRows - lines.length - footerRows));
					const tail = current.tail().slice(-tailLimit);
					if (tail.length) {
						for (const line of tail) lines.push(row(opts.theme.fg("toolOutput", stripControl(line))));
					} else {
						lines.push(row(opts.theme.fg("muted", "(no output yet)")));
					}
				}
			}

			lines.push(divider);
			if (statusText) lines.push(row(opts.theme.fg(statusTone, cleanLine(statusText))));
			const hints = [
				items.length > 1 ? "↑/↓ select" : "",
				current?.focus ? "f focus" : "",
				current?.state === "running" ? "k stop" : "",
				"r refresh",
				"Esc close",
			].filter(Boolean).join(" · ");
			lines.push(row(opts.theme.fg("muted", hints)));
			lines.push(bottom);
			return lines;
		},
		invalidate() {},
		dispose,
	};
}
