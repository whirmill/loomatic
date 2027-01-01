/**
 * Tool renderers in a compact Claude Code style: a "⏺ Title(args)" row, then "⎿" result rows. They only draw;
 * they never change what a tool returns or what the model sees.
 */

import { readFileSync, statSync } from "node:fs";
import { homedir } from "node:os";
import { isAbsolute, relative, resolve, sep } from "node:path";
import type { AgyStep } from "./agy-steps.ts";
import { diffStats, lineDiff, parsePiDiff, type DiffLine } from "./diff.ts";
import { Highlighter, languageFor, ROLES, type Token } from "./highlight.ts";
import { bgAnsi, RowsView, sanitize, sanitizeInline, seg, type Component, type Row, type Seg, type ThemeLike, type TuiHelpers } from "./view.ts";

/** The parts of Pi's ToolRenderContext the renderers read. */
export interface RenderContext {
  args: unknown;
  toolCallId?: string;
  invalidate(): void;
  state: Record<string, unknown>;
  cwd: string;
  executionStarted: boolean;
  argsComplete: boolean;
  isPartial: boolean;
  expanded: boolean;
  isError: boolean;
  outputPad?: number;
  keyText?(keybinding: string): string;
}

export interface ToolResult {
  content?: Array<{ type: string; text?: string; mimeType?: string }>;
  details?: unknown;
}

export interface ToolRenderers {
  renderShell: "self";
  renderCall(args: unknown, theme: ThemeLike, context: RenderContext): Component;
  renderResult(result: ToolResult, options: { expanded: boolean; isPartial: boolean }, theme: ThemeLike, context: RenderContext): Component;
}

export interface RendererOptions {
  tui: TuiHelpers;
  highlighter?: Highlighter;
  /** Previous content of a file for the write diff: a string, null when absent, undefined when unknown. */
  readPrevious?: (absolutePath: string) => string | null | undefined;
  home?: string;
}

/** Display caps (lines). */
export const VIEW_LIMITS = {
  /** Lines of output shown collapsed. */
  collapsed: 4,
  /** Lines of new content previewed collapsed (write). */
  preview: 10,
  /** Diff rows shown collapsed. */
  collapsedDiff: 40,
  /** Lines shown expanded; the rest is counted in a note. */
  expanded: 2000,
  /** Command lines shown expanded. */
  command: 50,
  /** Terminal rows one collapsed output line wraps to at most (a minified line cannot fill the screen). */
  collapsedWrap: 3,
  /** Characters of a generic tool's argument summary, and of each value in it. */
  argChars: 2000,
  argValueChars: 200,
  /** Bytes of previous content the write diff reads. */
  previousBytes: 512 * 1024,
};

interface DiffBackgrounds {
  add: string;
  remove: string;
  addWord: string | undefined;
  removeWord: string | undefined;
}

export const BUILT_IN_TOOLS = ["read", "bash", "powershell", "edit", "write", "grep", "find", "ls"] as const;

/** The card titles of agy's step kinds (ACP's); any other is a Tool. */
const AGY_TITLES: Record<string, string> = {
  read: "Read", edit: "Update", delete: "Delete", move: "Move", search: "Search", execute: "Bash", think: "Think",
  fetch: "Fetch", switch_mode: "Mode",
};

const ELBOW = "  ⎿  ";
const INDENT = "     ";
const READ_NOTICE = /\n\n\[((?:Showing lines \d+-\d+ of \d+|\d+ more lines in file\.)[^\n\]]*)\]\s*$/;
const LIST_NOTICE = /\n\n\[([^\n\]]*)\]\s*$/;
const SHELL_STATUS = /^Command (?:exited with code -?\d+|aborted|timed out\b.*|terminated without an exit code)\.?$/;

type Args = Record<string, unknown>;

function asArgs(value: unknown): Args {
  return value && typeof value === "object" && !Array.isArray(value) ? (value as Args) : {};
}

function str(value: unknown): string {
  return typeof value === "string" ? value : "";
}

function plural(count: number, one: string, many = `${one}s`): string {
  return `${count} ${count === 1 ? one : many}`;
}

function splitLines(text: string): string[] {
  const lines = text.split("\n");
  while (lines.length && !lines[lines.length - 1].trim()) lines.pop();
  return lines;
}

/** The content parts of a result, tolerating a malformed one (no result, content not an array, null parts). */
function partsOf(result: ToolResult | undefined): Array<{ type?: unknown; text?: unknown; mimeType?: unknown }> {
  const content = result && typeof result === "object" ? result.content : undefined;
  return Array.isArray(content) ? content.filter((part) => part !== null && typeof part === "object") : [];
}

function textOf(result: ToolResult | undefined): string {
  return sanitize(partsOf(result).filter((part) => part.type === "text").map((part) => str(part.text)).join("\n"));
}

function imagesOf(result: ToolResult | undefined): string[] {
  return partsOf(result).filter((part) => part.type === "image").map((part) => sanitizeInline(str(part.mimeType)) || "image");
}

function detailsOf(result: ToolResult | undefined): Args {
  return asArgs(result && typeof result === "object" ? result.details : undefined);
}

/** JSON for a summary: never throws (cycles, BigInt), bounded. */
function json(value: unknown, limit: number): string {
  let text: string;
  try {
    text = JSON.stringify(value) ?? String(value);
  } catch {
    try {
      text = String(value);
    } catch {
      text = "…";
    }
  }
  return text.length > limit ? `${text.slice(0, limit)}…` : text;
}

/**
 * True for a context whose invalidate does nothing (Pi's HTML export passes `() => {}`): a redraw cannot happen,
 * so no background highlighting is started for it.
 */
function cannotRedraw(context: RenderContext): boolean {
  try {
    return /^(?:\(\s*\)\s*=>\s*\{\s*\}|function\s*\w*\s*\(\s*\)\s*\{\s*\})$/.test(Function.prototype.toString.call(context.invalidate));
  } catch {
    return false;
  }
}

/** A file's content before a write, for the diff: bounded, synchronous, never throws. */
export function readPreviousFile(absolutePath: string): string | null | undefined {
  try {
    const stat = statSync(absolutePath, { throwIfNoEntry: false });
    if (!stat) return null;
    if (!stat.isFile() || stat.size > VIEW_LIMITS.previousBytes) return undefined;
    const text = readFileSync(absolutePath, "utf8");
    return text.includes("\u0000") ? undefined : text;
  } catch {
    return undefined;
  }
}

export function createRenderers(options: RendererOptions) {
  const { tui } = options;
  const highlighter = options.highlighter ?? new Highlighter();
  const readPrevious = options.readPrevious ?? readPreviousFile;
  const home = options.home ?? homedir();

  // ---- shared pieces -------------------------------------------------------------------------------

  function absolutePath(raw: string, cwd: string): string {
    if (raw === "~") return home;
    if (raw.startsWith("~/")) return home + raw.slice(1);
    return resolve(cwd || ".", raw);
  }

  /** A path relative to cwd when inside it, else absolute with the home directory as "~". */
  function displayPath(raw: string, cwd: string): string {
    if (!raw) return "…";
    const absolute = absolutePath(sanitizeInline(raw), cwd);
    const rel = relative(cwd || ".", absolute);
    if (rel === "") return ".";
    if (!rel.startsWith("..") && !isAbsolute(rel)) return rel;
    if (home && (absolute === home || absolute.startsWith(home + sep))) return `~${absolute.slice(home.length)}`;
    return absolute;
  }

  function expandHint(context: RenderContext, hidden: number): Seg {
    return seg(`… +${plural(hidden, "line")}${keyHint(context, "expand")}`, "muted");
  }

  function keyHint(context: RenderContext, verb: string): string {
    let key = "";
    try {
      key = context.keyText?.("app.tools.expand") ?? "";
    } catch {
      key = "";
    }
    return key ? ` (${key} to ${verb})` : "";
  }

  function bullet(context: RenderContext): string {
    if (context.isError) return "error";
    return context.isPartial ? "muted" : "success";
  }

  function header(title: string, args: Seg[], context: RenderContext, suffix: Seg[] = []): Row {
    return {
      prefix: [seg("⏺ ", bullet(context))],
      body: [seg(title, "toolTitle", true), seg("("), ...args, seg(")"), ...suffix],
      truncate: !context.expanded,
      maxLines: 20,
    };
  }

  const first = (body: Seg[], extra: Partial<Row> = {}): Row => ({ prefix: [seg(ELBOW, "muted")], cont: [seg(INDENT)], body, ...extra });
  const indented = (body: Seg[], extra: Partial<Row> = {}): Row => ({ prefix: [seg(INDENT)], body, ...extra });
  /** The first result row gets the elbow, the others the indent. */
  const result = (rows: Row[], index: number, body: Seg[], extra: Partial<Row> = {}) =>
    rows.push(index === 0 ? first(body, extra) : indented(body, extra));

  function view(rows: Row[], theme: ThemeLike, context: RenderContext): Component {
    return new RowsView(rows, context.outputPad ?? 1, theme, tui);
  }

  /** Tokens for a block when highlighted; starts the background job and redraws the row when it ends. */
  function tokens(lines: readonly string[], lang: string | undefined, context: RenderContext): Token[][] | undefined {
    if (!lang || !lines.length) return undefined;
    const ready = highlighter.get(lines, lang);
    if (ready || cannotRedraw(context)) return ready;
    const state = context.state as { piRenderReady?: () => void };
    state.piRenderReady ??= () => context.invalidate();
    highlighter.request(lines, lang, state.piRenderReady);
    return undefined;
  }

  /** Segments of one line: syntax roles from tokens (base colour elsewhere), split at the emphasis range. */
  function codeSegs(text: string, lineTokens: Token[] | undefined, base: string | undefined, emphasis?: [number, number]): Seg[] {
    let parts: Token[] = [{ text, role: 0 }];
    if (lineTokens && lineTokens.map((token) => token.text).join("") === text) parts = lineTokens;
    const out: Seg[] = [];
    let offset = 0;
    for (const part of parts) {
      const fg = part.role ? ROLES[part.role] : base;
      const start = offset;
      const end = offset + part.text.length;
      offset = end;
      if (!emphasis || emphasis[1] <= start || emphasis[0] >= end) {
        out.push(fg ? { text: part.text, fg } : { text: part.text });
        continue;
      }
      const a = Math.max(start, emphasis[0]) - start;
      const b = Math.min(end, emphasis[1]) - start;
      if (a > 0) out.push({ text: part.text.slice(0, a), fg });
      out.push({ text: part.text.slice(a, b), fg, emph: true });
      if (b < part.text.length) out.push({ text: part.text.slice(b), fg });
    }
    return out;
  }

  /** Numbered code rows, highlighted when ready. */
  function codeRows(rows: Row[], lines: string[], startLine: number, lang: string | undefined, context: RenderContext): void {
    const lineTokens = tokens(lines, lang, context);
    const width = String(startLine + lines.length - 1).length;
    lines.forEach((line, index) => {
      const gutter = [seg(INDENT), seg(`${String(startLine + index).padStart(width)}  `, "dim")];
      rows.push({ prefix: gutter, cont: [seg(INDENT + " ".repeat(width + 2))], body: codeSegs(line, lineTokens?.[index], "toolOutput") });
    });
  }

  /**
   * Diff backgrounds: the row's (the theme's tool background, or a light mix of the terminal background and
   * the diff colour when the theme leaves tool backgrounds at the terminal default) and the changed word's (a
   * stronger mix). Without colour mixing, rows take the theme token and words an underline. Computed on every
   * render, never cached on the theme: Pi's theme is one Proxy whose backing theme and terminal colours change
   * (/theme, a watched theme file, OSC 10/11 replies), and Pi re-renders every tool row when they do.
   */
  function diffBackgrounds(theme: ThemeLike): DiffBackgrounds {
    const mix = (bg: string, fg: string, amount: number): string => {
      try {
        const colors = theme.colors;
        if (!colors || !tui.mixColors || !tui.backgroundAnsi || !theme.getColorMode) return "";
        return tui.backgroundAnsi(tui.mixColors(colors[bg], colors[fg], amount), theme.getColorMode());
      } catch {
        return "";
      }
    };
    const row = (bg: string, fg: string): string => {
      const own = bgAnsi(theme, bg);
      return own && own !== "\x1b[49m" ? own : mix(bg, fg, 0.2) || own;
    };
    return {
      add: row("toolSuccessBg", "toolDiffAdded"),
      remove: row("toolErrorBg", "toolDiffRemoved"),
      addWord: mix("toolSuccessBg", "toolDiffAdded", 0.45) || undefined,
      removeWord: mix("toolErrorBg", "toolDiffRemoved", 0.45) || undefined,
    };
  }

  /** Diff rows: line numbers, red and green row backgrounds, syntax colours inside, word marks. */
  function diffRows(rows: Row[], lines: DiffLine[], lang: string | undefined, limit: number, context: RenderContext, theme: ThemeLike): void {
    const shown = lines.slice(0, limit);
    const newSide: string[] = [];
    const oldSide: string[] = [];
    const where: Array<[side: "new" | "old", index: number] | undefined> = shown.map((line) => {
      if (line.kind === "add" || line.kind === "context") return ["new", newSide.push(line.text) - 1];
      if (line.kind === "remove") return ["old", oldSide.push(line.text) - 1];
      return undefined;
    });
    const newTokens = tokens(newSide, lang, context);
    const oldTokens = tokens(oldSide, lang, context);
    const width = Math.max(1, ...shown.map((line) => String(line.num ?? "").length));
    const backgrounds = diffBackgrounds(theme);
    shown.forEach((line, index) => {
      if (line.kind === "gap") {
        rows.push(indented([seg(`${" ".repeat(Math.max(0, width - 1))}⋮`, "dim")]));
        return;
      }
      const position = where[index];
      const lineTokens = position ? (position[0] === "new" ? newTokens : oldTokens)?.[position[1]] : undefined;
      const number = String(line.num ?? "").padStart(width);
      const sign = line.kind === "add" ? "+" : line.kind === "remove" ? "-" : " ";
      const signColour = line.kind === "add" ? "toolDiffAdded" : line.kind === "remove" ? "toolDiffRemoved" : "dim";
      const gutter = [seg(INDENT), seg(`${number} `, line.kind === "context" ? "dim" : signColour), seg(`${sign} `, signColour)];
      const base = line.kind === "context" ? "toolDiffContext" : "toolOutput";
      const add = line.kind === "add";
      rows.push({
        prefix: gutter,
        cont: [seg(INDENT + " ".repeat(width + 3))],
        body: codeSegs(line.text, lineTokens, base, line.emphasis),
        bgEscape: line.kind === "context" ? undefined : add ? backgrounds.add : backgrounds.remove,
        emphBg: line.kind === "context" ? undefined : add ? backgrounds.addWord : backgrounds.removeWord,
      });
    });
    if (lines.length > shown.length) rows.push(indented([expandHint(context, lines.length - shown.length)]));
  }

  /** Plain output lines: head (or tail) when collapsed, everything up to the cap when expanded. */
  function outputRows(rows: Row[], lines: string[], context: RenderContext, colour: string, keep: "head" | "tail", start = rows.length): void {
    const limit = context.expanded ? VIEW_LIMITS.expanded : VIEW_LIMITS.collapsed;
    let shown = lines;
    let hidden = 0;
    if (lines.length > limit) {
      shown = keep === "tail" && !context.expanded ? lines.slice(-limit) : lines.slice(0, limit);
      hidden = lines.length - limit;
    }
    const hint = hidden
      ? context.expanded
        ? seg(`… ${plural(hidden, "more line")} not shown`, "muted")
        : expandHint(context, hidden)
      : undefined;
    if (hint && keep === "tail" && !context.expanded) result(rows, rows.length - start, [hint]);
    const wrap = context.expanded ? {} : { maxLines: VIEW_LIMITS.collapsedWrap };
    for (const line of shown) result(rows, rows.length - start, [seg(line, colour)], wrap);
    if (hint && !(keep === "tail" && !context.expanded)) result(rows, rows.length - start, [hint]);
  }

  function errorRows(text: string, context: RenderContext): Row[] {
    const rows: Row[] = [];
    const lines = splitLines(text.trim() ? text : "Error");
    outputRows(rows, lines, context, "error", "head");
    return rows;
  }

  function warningRows(rows: Row[], warnings: string[]): void {
    for (const warning of warnings) result(rows, rows.length, [seg(warning, "warning")]);
  }

  function truncationWarning(details: Record<string, unknown> | undefined): string | undefined {
    const truncation = details?.truncation as Record<string, unknown> | undefined;
    if (!truncation?.truncated) return undefined;
    if (truncation.firstLineExceedsLimit) return "First line exceeds the size limit";
    if (truncation.truncatedBy === "lines") return `Truncated: showing ${truncation.outputLines} of ${truncation.totalLines} lines`;
    return `Truncated: ${truncation.outputLines} lines shown (size limit)`;
  }

  // ---- read ----------------------------------------------------------------------------------------

  function readRange(args: Args): string {
    const number = (value: unknown) => (typeof value === "number" ? value : typeof value === "string" && value.trim() ? Number(value) : undefined);
    const offset = number(args.offset);
    const limit = number(args.limit);
    if (offset === undefined && limit === undefined) return "";
    const start = offset ?? 1;
    if (!Number.isFinite(start)) return "";
    if (limit === undefined || !Number.isFinite(limit)) return `:${start}`;
    return `:${start}-${start + limit - 1}`;
  }

  const read: ToolRenderers = {
    renderShell: "self",
    renderCall(rawArgs, theme, context) {
      const args = asArgs(rawArgs);
      const path = str(args.path ?? args.file_path);
      return view([header("Read", [seg(displayPath(path, context.cwd) + readRange(args))], context)], theme, context);
    },
    renderResult(res, options, theme, context) {
      context = { ...context, expanded: options.expanded };
      if (context.isError) return view(errorRows(textOf(res), context), theme, context);
      if (options.isPartial) return view([first([seg("Reading…", "muted")])], theme, context);
      const args = asArgs(context.args);
      const details = detailsOf(res);
      const rows: Row[] = [];
      const images = imagesOf(res);
      if (images.length) {
        rows.push(first([seg(`Read image (${images.join(", ")})`)]));
        const unsupported = sanitizeInline(str(details.imageUnsupportedByModel));
        if (unsupported) warningRows(rows, [`${unsupported} does not support images; it saw a placeholder instead`]);
        return view(rows, theme, context);
      }
      let text = textOf(res);
      let note = "";
      const notice = READ_NOTICE.exec(text);
      if (notice) {
        note = notice[1];
        text = text.slice(0, notice.index);
      }
      const lines = splitLines(text);
      const summary = [seg(`Read ${plural(lines.length, "line")}`)];
      if (!context.expanded && lines.length) summary.push(seg(keyHint(context, "expand"), "muted"));
      rows.push(first(summary));
      if (context.expanded && lines.length) {
        const shown = lines.slice(0, VIEW_LIMITS.expanded);
        const path = str(args.path ?? args.file_path);
        const start = Number.isSafeInteger(args.offset) && (args.offset as number) > 0 ? (args.offset as number) : 1;
        codeRows(rows, shown, start, languageFor(path, start === 1 ? shown[0] : undefined), context);
        if (lines.length > shown.length) rows.push(indented([seg(`… ${plural(lines.length - shown.length, "more line")} not shown`, "muted")]));
      }
      if (note) rows.push(indented([seg(note, "dim")]));
      const warning = truncationWarning(details);
      if (warning) warningRows(rows, [warning]);
      return view(rows, theme, context);
    },
  };

  // ---- bash and powershell -------------------------------------------------------------------------

  function formatElapsed(ms: number): string {
    const seconds = Math.floor(ms / 1000);
    if (seconds < 60) return `${seconds}s`;
    const minutes = Math.floor(seconds / 60);
    return minutes < 60 ? `${minutes}m ${seconds % 60}s` : `${Math.floor(minutes / 60)}h ${minutes % 60}m`;
  }

  function shell(title: string): ToolRenderers {
    return {
      renderShell: "self",
      renderCall(rawArgs, theme, context) {
        const args = asArgs(rawArgs);
        const command = splitLines(sanitize(str(args.command)));
        const timeout = typeof args.timeout === "number" && Number.isFinite(args.timeout) ? [seg(` (timeout ${args.timeout}s)`, "muted")] : [];
        const firstLine = command[0] ?? "…";
        const more = command.length > 1 && !context.expanded ? [seg(" …", "muted")] : [];
        const rows = [header(title, [seg(firstLine), ...more], context, timeout)];
        if (context.expanded && command.length > 1) {
          const rest = command.slice(1, VIEW_LIMITS.command);
          const lineTokens = tokens(command.slice(0, VIEW_LIMITS.command), title === "Bash" ? "shellscript" : undefined, context);
          rest.forEach((line, index) => rows.push({ prefix: [seg("  ")], body: codeSegs(line, lineTokens?.[index + 1], undefined) }));
          if (command.length > VIEW_LIMITS.command) rows.push({ prefix: [seg("  ")], body: [seg(`… ${plural(command.length - VIEW_LIMITS.command, "more line")}`, "muted")] });
        }
        return view(rows, theme, context);
      },
      renderResult(res, options, theme, context) {
        context = { ...context, expanded: options.expanded };
        const details = detailsOf(res);
        // A bash call detached to the background by loomatic-core's background.ts: draw a compact Claude Code-style
        // row instead of the raw LLM instruction text, keeping log path and captured output expandable with Ctrl+O.
        const bgJob = sanitizeInline(str(details.backgroundJob));
        if (bgJob && !options.isPartial && !context.isError) {
          const logPath = str(details.logPath);
          const outputSoFar = Array.isArray(details.outputSoFar)
            ? details.outputSoFar.map((line) => sanitize(str(line)))
            : [];
          const hasExtra = Boolean(logPath || outputSoFar.length);
          const summary: Seg[] = [seg(`Running in the background (${bgJob} · /jobs)`, "muted")];
          if (!context.expanded && hasExtra) summary.push(seg(keyHint(context, "expand"), "muted"));
          const rows: Row[] = [first(summary)];
          if (context.expanded) {
            if (logPath) rows.push(indented([seg(`Log: ${displayPath(logPath, context.cwd)}`, "dim")]));
            if (outputSoFar.length) outputRows(rows, outputSoFar, context, "toolOutput", "head", 0);
          }
          return view(rows, theme, context);
        }
        let text = textOf(res);
        // The status line Pi appends ("Command exited with code 2"), drawn on its own in the error colour.
        let status = "";
        const lastBreak = text.lastIndexOf("\n");
        const lastLine = text.slice(lastBreak + 1).trim();
        if (SHELL_STATUS.test(lastLine)) {
          status = lastLine;
          text = lastBreak >= 0 ? text.slice(0, lastBreak) : "";
        }
        // The footer naming the saved full output, shown as a warning instead.
        const footerMarker = str(details.fullOutputPath) || str(details.fullOutputError);
        const footer = LIST_NOTICE.exec(text.trimEnd());
        if (footerMarker && footer && footer[1].includes(footerMarker)) text = text.trimEnd().slice(0, footer.index);
        const lines = splitLines(text);
        while (lines.length && !lines[0].trim()) lines.shift();
        const rows: Row[] = [];
        const failed = context.isError && !status;
        const bgHint = options.isPartial && title === "Bash" && details.backgroundable === true
          ? (typeof details.elapsedMs === "number" && Number.isFinite(details.elapsedMs) && details.elapsedMs >= 1000
              ? `Running… ${formatElapsed(details.elapsedMs)} · ctrl+b / ctrl+enter to background`
              : "Running… (ctrl+b / ctrl+enter to background)")
          : undefined;
        if (!lines.length && !status) rows.push(first([seg(bgHint ?? (options.isPartial ? "Running…" : "(No output)"), "muted")]));
        else {
          outputRows(rows, lines, context, failed ? "error" : "toolOutput", context.isError || options.isPartial ? "tail" : "head");
          if (bgHint) rows.push(indented([seg(bgHint, "muted")]));
        }
        if (status) result(rows, rows.length, [seg(status, "error")]);
        const warnings: string[] = [];
        if (details.fullOutputPath) warnings.push(`Full output: ${displayPath(str(details.fullOutputPath), context.cwd)}`);
        else if (details.fullOutputError) warnings.push(`Could not save the full output: ${sanitizeInline(str(details.fullOutputError))}`);
        const warning = truncationWarning(details);
        if (warning) warnings.push(warning);
        warningRows(rows, warnings);
        return view(rows, theme, context);
      },
    };
  }

  // ---- edit ----------------------------------------------------------------------------------------

  function changeSummary(verb: string, path: string, stats: { additions: number; removals: number }): Seg[] {
    const parts = [seg(`${verb} `), seg(path, undefined, true)];
    const counts: string[] = [];
    if (stats.additions) counts.push(plural(stats.additions, "addition"));
    if (stats.removals) counts.push(plural(stats.removals, "removal"));
    if (counts.length) parts.push(seg(` with ${counts.join(" and ")}`));
    return parts;
  }

  const edit: ToolRenderers = {
    renderShell: "self",
    renderCall(rawArgs, theme, context) {
      const args = asArgs(rawArgs);
      return view([header("Update", [seg(displayPath(str(args.path ?? args.file_path), context.cwd))], context)], theme, context);
    },
    renderResult(res, options, theme, context) {
      context = { ...context, expanded: options.expanded };
      if (context.isError) return view(errorRows(textOf(res), context), theme, context);
      if (options.isPartial) return view([first([seg("Updating…", "muted")])], theme, context);
      const args = asArgs(context.args);
      const rawPath = str(args.path ?? args.file_path);
      const diff = str(detailsOf(res).diff);
      if (!diff) return view([first([seg(splitLines(textOf(res))[0] ?? "Updated", "toolOutput")])], theme, context);
      const lines = parsePiDiff(sanitize(diff));
      const rows: Row[] = [first(changeSummary("Updated", displayPath(rawPath, context.cwd), diffStats(lines)))];
      diffRows(rows, lines, languageFor(rawPath), context.expanded ? VIEW_LIMITS.expanded : VIEW_LIMITS.collapsedDiff, context, theme);
      return view(rows, theme, context);
    },
  };

  // ---- write ---------------------------------------------------------------------------------------

  interface Snapshot {
    path: string;
    previous: string | null | undefined;
  }

  const write: ToolRenderers = {
    renderShell: "self",
    renderCall(rawArgs, theme, context) {
      const args = asArgs(rawArgs);
      const rawPath = str(args.path ?? args.file_path);
      // The file before the write, read once while the call is complete but not yet running. Only a live call
      // passes through that state; resumed sessions and exports show the new content instead of a diff.
      const state = context.state as { piRenderWrite?: Snapshot };
      if (rawPath && context.argsComplete && !context.executionStarted && state.piRenderWrite?.path !== rawPath) {
        state.piRenderWrite = { path: rawPath, previous: readPrevious(absolutePath(rawPath, context.cwd)) };
      }
      return view([header("Write", [seg(displayPath(rawPath, context.cwd))], context)], theme, context);
    },
    renderResult(res, options, theme, context) {
      context = { ...context, expanded: options.expanded };
      if (context.isError) return view(errorRows(textOf(res), context), theme, context);
      if (options.isPartial) return view([first([seg("Writing…", "muted")])], theme, context);
      const args = asArgs(context.args);
      const rawPath = str(args.path ?? args.file_path);
      const path = displayPath(rawPath, context.cwd);
      const content = sanitize(str(args.content));
      const lines = splitLines(content);
      const lang = languageFor(rawPath, lines[0]);
      const snapshot = (context.state as { piRenderWrite?: Snapshot }).piRenderWrite;
      const previous = snapshot?.path === rawPath ? snapshot.previous : undefined;
      const rows: Row[] = [];
      if (typeof previous === "string") {
        const before = sanitize(previous);
        if (before === content) {
          rows.push(first([seg("Wrote "), seg(path, undefined, true), seg(" (unchanged)", "muted")]));
          return view(rows, theme, context);
        }
        const diff = lineDiff(before, content);
        if (diff) {
          rows.push(first(changeSummary("Updated", path, diffStats(diff))));
          diffRows(rows, diff, lang, context.expanded ? VIEW_LIMITS.expanded : VIEW_LIMITS.collapsedDiff, context, theme);
          return view(rows, theme, context);
        }
      }
      rows.push(first([seg(`Wrote ${plural(lines.length, "line")} to `), seg(path, undefined, true)]));
      const limit = context.expanded ? VIEW_LIMITS.expanded : VIEW_LIMITS.preview;
      codeRows(rows, lines.slice(0, limit), 1, lang, context);
      if (lines.length > limit) {
        rows.push(indented([context.expanded ? seg(`… ${plural(lines.length - limit, "more line")} not shown`, "muted") : expandHint(context, lines.length - limit)]));
      }
      return view(rows, theme, context);
    },
  };

  // ---- grep, find, ls ------------------------------------------------------------------------------

  function quoted(label: string, value: string): Seg[] {
    return [seg(`${label}: `), seg(`"${sanitizeInline(value)}"`, "accent")];
  }

  /** Text without the trailing "[...]" notice, and the notice. */
  function splitNotice(text: string): [string, string] {
    const notice = LIST_NOTICE.exec(text);
    return notice ? [text.slice(0, notice.index), notice[1]] : [text, ""];
  }

  function listResult(
    res: ToolResult,
    options: { expanded: boolean; isPartial: boolean },
    theme: ThemeLike,
    context: RenderContext,
    empty: RegExp,
    summarize: (lines: string[]) => string,
    style: (line: string) => Seg[],
  ): Component {
    context = { ...context, expanded: options.expanded };
    if (context.isError) return view(errorRows(textOf(res), context), theme, context);
    if (options.isPartial) return view([first([seg("Searching…", "muted")])], theme, context);
    const [text, notice] = splitNotice(textOf(res));
    const lines = splitLines(text);
    const rows: Row[] = [];
    if (!lines.length || (lines.length === 1 && empty.test(lines[0]))) {
      rows.push(first([seg(lines[0] ?? "No results", "muted")]));
      return view(rows, theme, context);
    }
    const summary = [seg(summarize(lines))];
    if (!context.expanded) summary.push(seg(keyHint(context, "expand"), "muted"));
    rows.push(first(summary));
    if (context.expanded) {
      const shown = lines.slice(0, VIEW_LIMITS.expanded);
      for (const line of shown) rows.push(indented(style(line)));
      if (lines.length > shown.length) rows.push(indented([seg(`… ${plural(lines.length - shown.length, "more line")} not shown`, "muted")]));
    }
    if (notice) warningRows(rows, [notice]);
    return view(rows, theme, context);
  }

  const GREP_LINE = /^(.*?)([:-])(\d+)\2 (.*)$/;

  const grep: ToolRenderers = {
    renderShell: "self",
    renderCall(rawArgs, theme, context) {
      const args = asArgs(rawArgs);
      const parts = quoted("pattern", str(args.pattern));
      if (str(args.path)) parts.push(seg(", "), ...quoted("path", displayPath(str(args.path), context.cwd)));
      if (str(args.glob)) parts.push(seg(", "), ...quoted("glob", str(args.glob)));
      return view([header("Search", parts, context)], theme, context);
    },
    renderResult(res, options, theme, context) {
      return listResult(res, options, theme, context, /^No matches found$/, (lines) => {
        const files = new Set<string>();
        let matches = 0;
        for (const line of lines) {
          const match = GREP_LINE.exec(line);
          if (match?.[2] === ":") {
            matches++;
            files.add(match[1]);
          }
        }
        return `Found ${plural(matches, "match", "matches")} in ${plural(files.size, "file")}`;
      }, (line) => {
        const match = GREP_LINE.exec(line);
        if (!match) return [seg(line, "toolOutput")];
        const context = match[2] === "-";
        return [seg(match[1], context ? "dim" : "accent"), seg(`${match[2]}${match[3]}${match[2]} `, "dim"), seg(match[4], context ? "dim" : "toolOutput")];
      });
    },
  };

  const find: ToolRenderers = {
    renderShell: "self",
    renderCall(rawArgs, theme, context) {
      const args = asArgs(rawArgs);
      const parts = quoted("pattern", str(args.pattern));
      if (str(args.path)) parts.push(seg(", "), ...quoted("path", displayPath(str(args.path), context.cwd)));
      return view([header("Find", parts, context)], theme, context);
    },
    renderResult(res, options, theme, context) {
      return listResult(res, options, theme, context, /^No files found/, (lines) => `Found ${plural(lines.length, "file")}`, (line) => [seg(line, "toolOutput")]);
    },
  };

  const ls: ToolRenderers = {
    renderShell: "self",
    renderCall(rawArgs, theme, context) {
      const args = asArgs(rawArgs);
      return view([header("List", [seg(displayPath(str(args.path) || ".", context.cwd))], context)], theme, context);
    },
    renderResult(res, options, theme, context) {
      return listResult(res, options, theme, context, /^\(empty directory\)$/, (lines) => `Listed ${plural(lines.length, "path")}`, (line) =>
        [seg(line, line.endsWith("/") ? "accent" : "toolOutput")]);
    },
  };

  // ---- everything else -----------------------------------------------------------------------------

  function genericTitle(name: string): string {
    const clean = sanitizeInline(name);
    const mcp = /^mcp__(.+?)__(.+)$/.exec(clean);
    return mcp ? `${mcp[1]} - ${mcp[2]} (MCP)` : clean;
  }

  /** "key: value, …" for the header: sanitized, one line, bounded; never throws on odd arguments. */
  function argSummary(args: unknown): string {
    if (args === undefined || args === null) return "";
    if (typeof args !== "object" || Array.isArray(args)) return sanitizeInline(json(args, VIEW_LIMITS.argChars));
    let out = "";
    let entries: Array<[string, unknown]>;
    try {
      entries = Object.entries(args);
    } catch {
      return "…";
    }
    for (const [key, value] of entries) {
      const part = `${sanitizeInline(key)}: ${sanitizeInline(json(value, VIEW_LIMITS.argValueChars))}`;
      out += out ? `, ${part}` : part;
      if (out.length > VIEW_LIMITS.argChars) return `${out.slice(0, VIEW_LIMITS.argChars)}…`;
    }
    return out;
  }

  function generic(name: string): ToolRenderers {
    return {
      renderShell: "self",
      renderCall(rawArgs, theme, context) {
        return view([header(genericTitle(name), [seg(argSummary(rawArgs))], context)], theme, context);
      },
      renderResult(res, options, theme, context) {
        context = { ...context, expanded: options.expanded };
        if (context.isError) return view(errorRows(textOf(res), context), theme, context);
        const rows: Row[] = [];
        const lines = splitLines(textOf(res));
        const images = imagesOf(res);
        if (!lines.length && !images.length) rows.push(first([seg(options.isPartial ? "Running…" : "(No output)", "muted")]));
        else outputRows(rows, lines, context, "toolOutput", "head");
        if (images.length) result(rows, rows.length, [seg(`[${plural(images.length, "image")}: ${images.join(", ")}]`, "muted")]);
        return view(rows, theme, context);
      },
    };
  }

  // ---- agy's steps (pi-agy-acp) ----------------------------------------------------------------------

  /** A step agy ran, drawn like the tool rows above. It is text Pi shows, no tool: nothing can expand or redraw it. */
  function agyStep(step: AgyStep, where: { cwd: string; streaming: boolean }, theme: ThemeLike): Component {
    const running = step.body === undefined && !step.failed;
    const context: RenderContext = {
      args: {}, invalidate: () => {}, state: {}, cwd: where.cwd, executionStarted: true, argsComplete: true,
      isPartial: running, expanded: false, isError: step.failed, outputPad: 0,
    };
    const isFile = step.kind === "read" || step.kind === "edit" || step.kind === "delete";
    const shownTitle = isFile ? displayPath(step.title, where.cwd) : sanitizeInline(step.title);
    const rows: Row[] = [header(AGY_TITLES[step.kind] ?? "Tool", [seg(shownTitle)], context)];
    const more = (hidden: number) => expandHint(context, hidden);
    const start = rows.length;
    if (running) rows.push(first([seg(where.streaming ? "Running…" : "(No result)", "muted")]));
    else if (step.diff) {
      const lines = parsePiDiff(sanitize(step.body ?? ""));
      const stats = step.omitted ? { additions: 0, removals: 0 } : diffStats(lines); // a cut diff has no true counts
      rows.push(first(changeSummary("Updated", shownTitle, stats)));
      diffRows(rows, lines.slice(0, VIEW_LIMITS.collapsedDiff), languageFor(step.title), VIEW_LIMITS.collapsedDiff, context, theme);
      const hidden = Math.max(0, lines.length - VIEW_LIMITS.collapsedDiff) + step.omitted;
      if (hidden) rows.push(indented([more(hidden)]));
    } else if (step.body !== undefined) {
      const lines = splitLines(sanitize(step.body));
      const limit = VIEW_LIMITS.collapsed;
      const hidden = Math.max(0, lines.length - limit) + step.omitted;
      const colour = step.failed && step.exitCode === undefined ? "error" : "toolOutput";
      if (hidden && step.failed) result(rows, rows.length - start, [more(hidden)]);
      for (const line of step.failed ? lines.slice(-limit) : lines.slice(0, limit)) {
        result(rows, rows.length - start, [seg(line, colour)], { maxLines: VIEW_LIMITS.collapsedWrap });
      }
      if (hidden && !step.failed) result(rows, rows.length - start, [more(hidden)]);
    }
    if (step.failed && step.body === undefined && step.exitCode === undefined) rows.push(first([seg("Failed", "error")]));
    if (step.exitCode !== undefined) result(rows, rows.length - start, [seg(`Command exited with code ${step.exitCode}`, "error")]);
    return view(rows, theme, context);
  }

  const builtIns: Record<string, ToolRenderers> = {
    read,
    bash: shell("Bash"),
    powershell: shell("PowerShell"),
    edit,
    write,
    grep,
    find,
    ls,
  };
  const generics = new Map<string, ToolRenderers>();

  return {
    builtIns,
    generic,
    agyStep,
    highlighter,
    /**
     * A ToolRendererResolver: ours for built-in and MCP tools (Pi's MCP extension draws those with a generic
     * row of its own), the tool's own renderer when it draws itself, else the generic row.
     */
    resolve(name: string, next: () => { renderCall?: unknown; renderResult?: unknown } | undefined): unknown {
      const own = builtIns[name];
      if (own) return own;
      const base = name.startsWith("mcp__") ? undefined : next();
      if (base && (base.renderCall || base.renderResult)) return base;
      let renderer = generics.get(name);
      if (!renderer) generics.set(name, (renderer = generic(name)));
      return renderer;
    },
  };
}
