/**
 * agy's steps as text (#704). Pi never gets a tool call from agy-acp: each step agy ran is one text block of the
 * assistant message, in this exact form, readable as it is (print mode, a saved session, no pi-render) and drawn as a
 * tool card by pi-render, whose src/agy-steps.ts parses it (change both together):
 *
 *     › <kind>: <title>
 *     ```text            (or ```diff, in Pi's own diff lines; the fence is longer than any backtick run inside)
 *     <output>           (bounded; `… +<n> lines` stands for what was cut: last, or first when the end was kept)
 *     ```
 *     › failed (exit code <n>): <kind>: <title>        (only a failed step; the exit code when agy gives one)
 *
 * A step with the first line alone has no result (still running, or the turn ended before it).
 */
import { isAbsolute, relative, sep } from "node:path";

/** ACP's tool kinds; any other is shown as `other`. */
export const STEP_KINDS = new Set(["read", "edit", "delete", "move", "search", "execute", "think", "fetch", "switch_mode", "other"]);

/** What a step keeps in the message, and so in the session file and in a handoff to another model. */
export const STEP_LIMITS = {
	title: 200,
	/** Lines of output, and of a diff. */
	lines: 20,
	diffLines: 60,
	lineChars: 300,
	/** Characters of a file's old and new text together that are still compared. */
	diffChars: 512 * 1024,
};

/** A line diff in Pi's own display form (`+12 text`, `-12 text`, ` 12 text`). */
export type DiffText = (before: string, after: string) => string;

const ESCAPES = /\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|[PX^_][^\x1b]*\x1b\\|[@-Z\\-_])/g;
const CONTROLS = /[\x00-\x08\x0b-\x1f\x7f-\x9f]/g;
const clean = (text: string) => text.replace(/\r\n?/g, "\n").replace(ESCAPES, "").replace(CONTROLS, "");
const inline = (text: string) => clean(text).replace(/\s+/g, " ").trim().slice(0, STEP_LIMITS.title).trimEnd();

/** agy's own frame around a command's output. */
const COMMAND_FRAME = /^Command exited with code -?\d+\.\n*(?:Command output:\n)?/;

/** The step's first line, without its mark: `<kind>: <title>`; a file step's title is its path, relative inside cwd. */
export function stepLabel(update: any, cwd: string): string {
	const kind = STEP_KINDS.has(update?.kind) ? update.kind : "other";
	let title = update?.title ?? update?.name ?? update?.toolCallId ?? "step";
	const file = update?.rawInput?.Path ?? update?.locations?.[0]?.path;
	if ((kind === "read" || kind === "edit" || kind === "delete") && typeof file === "string" && file) {
		const inside = isAbsolute(file) ? relative(cwd, file) : file;
		title = inside === ".." || inside.startsWith(`..${sep}`) || isAbsolute(inside) ? file : inside || ".";
	}
	return `${kind}: ${inline(String(title)) || "step"}`;
}

/** Text in a fence no line of it can close, cut to limit lines: its start, or its end (tail). */
function fenced(text: string, language: "text" | "diff", limit: number, tail = false): string {
	let lines = text.split("\n").map((line) => (line.length > STEP_LIMITS.lineChars ? `${line.slice(0, STEP_LIMITS.lineChars)}…` : line));
	const cut = lines.length - limit;
	if (cut > 0) lines = tail ? [`… +${cut} lines`, ...lines.slice(-limit)] : [...lines.slice(0, limit), `… +${cut} lines`];
	const body = lines.join("\n");
	const longest = Math.max(2, ...[...body.matchAll(/`+/g)].map((run) => run[0].length));
	const fence = "`".repeat(longest + 1);
	return `${fence}${language}\n${body}\n${fence}\n`;
}

/** The text agy answered a step with: its content, else its raw output. */
function outputOf(update: any): string {
	const parts = (Array.isArray(update.content) ? update.content : [])
		.filter((part: any) => part?.type === "content" && part.content?.type === "text").map((part: any) => String(part.content.text ?? ""));
	const raw = typeof update.rawOutput === "string" ? update.rawOutput : update.rawOutput?.output;
	return clean(parts.length ? parts.join("\n") : typeof raw === "string" ? raw : "");
}

/** The diff of every file the step changed, or undefined when agy sent none. */
function diffOf(update: any, diff: DiffText): string | undefined {
	const files = (Array.isArray(update.content) ? update.content : [])
		.filter((part: any) => part?.type === "diff" && typeof part.newText === "string");
	if (!files.length) return undefined;
	return files.map((file: any) => {
		const before = clean(String(file.oldText ?? ""));
		const after = clean(file.newText);
		const body = before.length + after.length > STEP_LIMITS.diffChars ? "(too large to compare)" : diff(before, after) || "(unchanged)";
		return files.length > 1 ? `${inline(String(file.path ?? "file"))}\n${body}` : body;
	}).join("\n");
}

/** What follows the first line once a step has ended (its output or diff, its failure); undefined while it runs. */
export function stepResult(label: string, update: any, diff: DiffText): string | undefined {
	if (update?.status !== "completed" && update?.status !== "failed") return undefined;
	const exit = update.rawOutput?.exit_code;
	// agy reports a command that ran and failed as completed, with its exit code.
	const nonzero = typeof exit === "number" && exit !== 0;
	const failed = update.status === "failed" || nonzero;
	const changes = failed ? undefined : diffOf(update, diff);
	let result: string;
	if (changes !== undefined) result = fenced(changes, "diff", STEP_LIMITS.diffLines);
	else {
		let output = outputOf(update);
		if (label.startsWith("execute: ")) output = output.replace(COMMAND_FRAME, "");
		output = output.replace(/^(?:[ \t]*\n)+/, "").trimEnd();
		// A file's contents stay out of the session, as a collapsed Read card shows none.
		if (label.startsWith("read: ") && !failed && output) {
			const shown = /^Showing lines (\d+)-(\d+) of \d+/.exec(output);
			const count = shown ? Number(shown[2]) - Number(shown[1]) + 1 : output.split("\n").length;
			output = `Read ${count} ${count === 1 ? "line" : "lines"}`;
		}
		result = failed && !output ? "" : fenced(output || "(No output)", "text", STEP_LIMITS.lines, failed);
	}
	return failed ? `${result}› failed${nonzero ? ` (exit code ${exit})` : ""}: ${label}\n` : result;
}
