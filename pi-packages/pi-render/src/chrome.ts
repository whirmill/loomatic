/**
 * Claude Code style chrome around Pi's input: a `❯ ` prompt on the editor's first row and a two-line footer
 * (where you are and what is running; what the session cost and which model answers). Drawing only: the
 * numbers come from the session as Pi's built-in footer computes them, nothing is sent to the model.
 */

import { isAbsolute, relative, resolve, sep } from "node:path";

export interface WidthHelpers {
  visibleWidth(text: string): number;
  truncateToWidth(text: string, width: number, ellipsis?: string, pad?: boolean): string;
}

export interface ChromeTheme {
  fg(token: string, text: string): string;
  /** Pi's Theme (1.12.0) colours the input border by thinking level with this; absent on a plain theme. */
  getThinkingBorderColor?(level: string): (text: string) => string;
}

// ---- prompt ----------------------------------------------------------------------------------------------

export const PROMPT_GLYPH = "❯";
/** The prompt takes the first two cells of the left padding, so the editor keeps at least two. */
export const MIN_PADDING_X = 2;

export function clampPadding(padding: number): number {
  return Math.max(MIN_PADDING_X, Number.isFinite(padding) ? Math.floor(padding) : 0);
}

/**
 * Puts `❯ ` in the two leftmost padding cells of the editor's first content row (`lines[1]`, after the top
 * border) when the view is not scrolled. Visible width, the text's columns and any cursor marker stay where
 * the editor put them; the glyph's colour ends with a foreground reset only. Continuation rows keep their
 * spaces. `paddingX` is the editor's setting: the editor itself narrows it to (width - 1) / 2 on tiny panes.
 */
export function decoratePrompt(lines: string[], options: { width: number; paddingX: number; hiddenAbove: number; colour: (glyph: string) => string }): string[] {
  const effective = Math.min(options.paddingX, Math.max(0, Math.floor((options.width - 1) / 2)));
  if (options.hiddenAbove > 0 || effective < MIN_PADDING_X || lines.length < 3) return lines;
  const first = lines[1]!;
  if (!first.startsWith("  ")) return lines;
  const out = lines.slice();
  out[1] = `${options.colour(PROMPT_GLYPH)} ${first.slice(2)}`;
  return out;
}

/** Minimal shape of Pi's CustomEditor this module relies on (Pi 1.8.0). */
export interface EditorLike {
  render(width: number): string[];
  getPaddingX(): number;
  setPaddingX(padding: number): void;
}
type EditorClass = new (...args: any[]) => EditorLike;

/**
 * A CustomEditor subclass with the prompt. `Base` is Pi's CustomEditor (passed in so this file has no runtime
 * import of the agent); `colour` is read on every render so `/theme` applies at once.
 */
export function createPromptEditor<T extends EditorClass>(Base: T, colour: () => (glyph: string) => string): T {
  const Mixin = class PromptEditor extends (Base as any) {
    promptHiddenAbove = 0;
    constructor(...args: any[]) {
      const [tui, theme, keybindings, options] = args;
      super(tui, theme, keybindings, { ...(options ?? {}), paddingX: clampPadding(options?.paddingX ?? 0) });
    }
    setPaddingX(padding: number): void {
      super.setPaddingX(clampPadding(padding));
    }
    // Pi passes the scroll offset (rows hidden above) to this protected hook on every render.
    renderTopBorder(width: number, hiddenLineCount: number): string {
      this.promptHiddenAbove = hiddenLineCount;
      return super.renderTopBorder(width, hiddenLineCount);
    }
    render(width: number): string[] {
      this.promptHiddenAbove = 0;
      const lines: string[] = super.render(width);
      return decoratePrompt(lines, { width, paddingX: this.getPaddingX(), hiddenAbove: this.promptHiddenAbove, colour: colour() });
    }
  };
  return Mixin as unknown as T;
}

/**
 * Wraps an editor factory registered by an earlier extension so its behavior (handleInput, keybindings, etc.)
 * is preserved while still drawing the `❯ ` prompt and embedding working status in the top border. An opaque
 * non-editor object without `render`/`getPaddingX`/`setPaddingX` is returned untouched.
 */
export function wrapEditorWithPrompt(
  factory: (tui: any, theme: any, keybindings: any) => any,
  colour: () => (glyph: string) => string,
): (tui: any, theme: any, keybindings: any) => any {
  return (tui, theme, keybindings) => {
    const editor = factory(tui, theme, keybindings);
    if (!editor || typeof editor.render !== "function" || typeof editor.getPaddingX !== "function" || typeof editor.setPaddingX !== "function") {
      return editor;
    }
    if ("embedWorkingStatus" in editor) editor.embedWorkingStatus = true;
    let hiddenAbove = 0;
    const origSetPaddingX = editor.setPaddingX.bind(editor);
    editor.setPaddingX = (padding: number) => origSetPaddingX(clampPadding(padding));
    origSetPaddingX(clampPadding(editor.getPaddingX()));
    if (typeof editor.renderTopBorder === "function") {
      const origTop = editor.renderTopBorder.bind(editor);
      editor.renderTopBorder = (width: number, hiddenLineCount: number) => {
        hiddenAbove = hiddenLineCount;
        return origTop(width, hiddenLineCount);
      };
    }
    const origRender = editor.render.bind(editor);
    editor.render = (width: number) => {
      hiddenAbove = 0;
      const lines: string[] = origRender(width);
      return decoratePrompt(lines, { width, paddingX: editor.getPaddingX(), hiddenAbove, colour: colour() });
    };
    return editor;
  };
}

// ---- footer data -----------------------------------------------------------------------------------------

/** Pi's built-in footer token format (dist/modes/interactive/components/footer.js, Pi 1.8.0). */
export function formatTokens(count: number): string {
  if (count < 1000) return count.toString();
  if (count < 10000) return `${(count / 1000).toFixed(1)}k`;
  if (count < 1000000) return `${Math.round(count / 1000)}k`;
  if (count < 10000000) return `${(count / 1000000).toFixed(1)}M`;
  return `${Math.round(count / 1000000)}M`;
}

/** The working directory with the home directory as `~`, as Pi's built-in footer shows it. */
export function formatCwd(cwd: string, home: string | undefined): string {
  if (!home) return cwd;
  const inside = relative(resolve(home), resolve(cwd));
  if (inside !== "" && (inside === ".." || inside.startsWith(`..${sep}`) || isAbsolute(inside))) return cwd;
  return inside === "" ? "~" : `~${sep}${inside}`;
}

export interface UsageTotals { input: number; output: number; cacheRead: number; cacheWrite: number; cost: number }

interface Usage { input?: number; output?: number; cacheRead?: number; cacheWrite?: number; cost?: { total?: number } }
type Entry = any;

/** Cumulative usage over every session entry, the same entries Pi's built-in footer adds up. */
export function sessionTotals(entries: readonly Entry[]): UsageTotals {
  const totals: UsageTotals = { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, cost: 0 };
  const add = (usage: Usage | undefined) => {
    if (!usage) return;
    totals.input += usage.input ?? 0;
    totals.output += usage.output ?? 0;
    totals.cacheRead += usage.cacheRead ?? 0;
    totals.cacheWrite += usage.cacheWrite ?? 0;
    totals.cost += usage.cost?.total ?? 0;
  };
  for (const entry of entries) {
    if (entry?.type === "usage") add(entry.usage);
    else if (entry?.type === "message" && entry.message?.role === "assistant") add(entry.message.usage);
    else if (entry?.type === "message" && entry.message?.role === "toolResult") add(entry.message.usage);
    else if (entry?.type === "branch_summary" || entry?.type === "compaction") add(entry.usage);
  }
  return totals;
}

export interface FooterData {
  cwd: string;
  branch?: string | null;
  sessionName?: string;
  /** Extension statuses (ctx.ui.setStatus), in display order. */
  statuses: string[];
  working: boolean;
  totals: UsageTotals;
  subscription: boolean;
  context?: { percent: number | null; contextWindow: number };
  model?: { provider: string; id: string; reasoning?: boolean; contextWindow?: number };
  thinking: string;
  providerCount: number;
}

const SEP = " · ";

/**
 * Footer colours, theme tokens only so every Pi theme applies. Separators, padding and the ellipsis stay `dim`;
 * the context percent keeps Pi's `warning`/`error` thresholds; a plain extension status is `muted`, one its
 * extension styled keeps that styling.
 */
export const FOOTER_TOKENS = {
  cwd: "accent",
  branch: "success",
  sessionName: "muted",
  status: "muted",
  interrupt: "warning",
  metrics: "muted",
  model: "text",
  separator: "dim",
} as const;

/** Pi's thinking-level border tokens (Theme.getThinkingBorderColor, Pi 1.12.0); unknown levels use `thinkingOff`. */
export const THINKING_TOKENS: Readonly<Record<string, string>> = {
  off: "thinkingOff",
  minimal: "thinkingMinimal",
  low: "thinkingLow",
  medium: "thinkingMedium",
  high: "thinkingHigh",
  xhigh: "thinkingXhigh",
  max: "thinkingMax",
};

/** The colour Pi gives the input border at this thinking level, so the footer's level text matches it. */
export function thinkingColour(theme: ChromeTheme, level: string): (text: string) => string {
  if (typeof theme.getThinkingBorderColor === "function") return theme.getThinkingBorderColor(level || "off");
  const token = Object.hasOwn(THINKING_TOKENS, level) ? THINKING_TOKENS[level]! : "thinkingOff";
  return (text) => theme.fg(token, text);
}

interface Painted { text: string; colour: (text: string) => string }

/** Coloured parts cut to `room` cells as if they were one plain string: whole parts, then a truncated one. */
function paintWithin(parts: readonly Painted[], room: number, w: WidthHelpers): string {
  let out = "";
  let left = room;
  for (const part of parts) {
    if (left <= 0) break;
    const width = w.visibleWidth(part.text);
    if (width <= left) {
      if (part.text) out += part.colour(part.text);
      left -= width;
      continue;
    }
    const cut = w.truncateToWidth(part.text, left, "");
    if (w.visibleWidth(cut) > 0) out += part.colour(cut);
    break;
  }
  return out;
}

/** Status text on one line, as the built-in footer cleans it. */
export function sanitizeStatus(text: string): string {
  return text.replace(/[\r\n\t]/g, " ").replace(/ +/g, " ").trim();
}

/** Statuses sorted by key like the built-in footer, empty ones dropped. */
export function orderedStatuses(statuses: ReadonlyMap<string, string>): string[] {
  return [...statuses.entries()].sort(([a], [b]) => a.localeCompare(b)).map(([, text]) => sanitizeStatus(text)).filter(Boolean);
}

/** Line 1: `~/dir (branch) · statuses · esc to interrupt`. The path gives way first on a narrow pane. */
export function locationLine(data: FooterData, width: number, theme: ChromeTheme, w: WidthHelpers): string {
  if (width <= 0) return "";
  let place = data.cwd;
  let shownPlace = theme.fg(FOOTER_TOKENS.cwd, data.cwd);
  if (data.branch) {
    place += ` (${data.branch})`;
    shownPlace += ` ${theme.fg(FOOTER_TOKENS.branch, `(${data.branch})`)}`;
  }
  const cleanName = data.sessionName ? sanitizeStatus(data.sessionName) : "";
  if (cleanName) {
    place += ` • ${cleanName}`;
    shownPlace += ` ${theme.fg(FOOTER_TOKENS.separator, "•")} ${theme.fg(FOOTER_TOKENS.sessionName, cleanName)}`;
  }
  const extras = data.statuses.map((status) => (status.includes("\x1b[") ? status : theme.fg(FOOTER_TOKENS.status, status)));
  if (data.working) extras.push(theme.fg(FOOTER_TOKENS.interrupt, "esc to interrupt"));
  const sep = theme.fg(FOOTER_TOKENS.separator, SEP);
  const tail = extras.length ? sep + extras.join(sep) : "";
  const ellipsis = theme.fg("dim", "…");
  const tailWidth = w.visibleWidth(tail);
  let line: string;
  if (w.visibleWidth(place) + tailWidth <= width) line = shownPlace + tail;
  else if (tail && width - tailWidth >= 12) line = w.truncateToWidth(shownPlace, width - tailWidth, ellipsis) + tail;
  else line = shownPlace + tail;
  return w.visibleWidth(line) > width ? w.truncateToWidth(line, width, ellipsis) : line;
}

/** Line 2: tokens, cost and context on the left; `provider/model · thinking` on the right. */
export function metricsLine(data: FooterData, width: number, theme: ChromeTheme, w: WidthHelpers): string {
  if (width <= 0) return "";
  const { totals } = data;
  const stats: string[] = [];
  if (totals.input) stats.push(`↑${formatTokens(totals.input)}`);
  if (totals.output) stats.push(`↓${formatTokens(totals.output)}`);
  if (totals.cacheRead) stats.push(`R${formatTokens(totals.cacheRead)}`);
  if (totals.cacheWrite) stats.push(`W${formatTokens(totals.cacheWrite)}`);
  if (totals.cost || data.subscription) stats.push(`$${totals.cost.toFixed(3)}${data.subscription ? " (sub)" : ""}`);
  let left = stats.length ? theme.fg(FOOTER_TOKENS.metrics, stats.join(" ")) : "";
  const window = data.context?.contextWindow || data.model?.contextWindow || 0;
  if (window > 0) {
    const percent = data.context ? data.context.percent : 0;
    const text = `${percent === null ? "?" : `${percent.toFixed(1)}%`}/${formatTokens(window)}`;
    const value = percent ?? 0;
    const shown = value > 90 ? theme.fg("error", text) : value > 70 ? theme.fg("warning", text) : theme.fg(FOOTER_TOKENS.metrics, text);
    left = left ? `${left} ${shown}` : shown;
  }
  if (w.visibleWidth(left) > width) return w.truncateToWidth(left, width, theme.fg("dim", "…"));
  const leftWidth = w.visibleWidth(left);
  const model = data.model;
  const name = model?.id ?? "no-model";
  const modelColour = (text: string) => theme.fg(FOOTER_TOKENS.model, text);
  const thinking: Painted[] = model?.reasoning && data.thinking
    ? [{ text: SEP, colour: (text) => theme.fg(FOOTER_TOKENS.separator, text) },
      { text: data.thinking === "off" ? "thinking off" : data.thinking, colour: thinkingColour(theme, data.thinking) }]
    : [];
  const options: Painted[][] = (model && data.providerCount > 1 ? [`${model.provider}/${name}`, name] : [name])
    .map((text) => [{ text, colour: modelColour }, ...thinking]);
  const candidates = options.map((parts) => parts.map((part) => part.text).join(""));
  const gap = left ? 2 : 0;
  let chosen = candidates.findIndex((text) => leftWidth + gap + w.visibleWidth(text) <= width);
  let right: string;
  if (chosen >= 0) right = candidates[chosen]!;
  else {
    chosen = candidates.length - 1;
    const room = width - leftWidth - gap;
    right = room > 0 ? w.truncateToWidth(candidates[chosen]!, room, "") : "";
  }
  if (!right) return left;
  const rightWidth = w.visibleWidth(right);
  const pad = " ".repeat(Math.max(gap, width - leftWidth - rightWidth));
  const line = left + pad + paintWithin(options[chosen]!, rightWidth, w);
  return w.visibleWidth(line) > width ? w.truncateToWidth(line, width, "") : line;
}

export function footerLines(data: FooterData, width: number, theme: ChromeTheme, w: WidthHelpers): string[] {
  return [locationLine(data, width, theme, w), metricsLine(data, width, theme, w)];
}

// ---- wiring ----------------------------------------------------------------------------------------------

/** What the footer reads from Pi's extension context (Pi 1.8.0 ExtensionContext). */
export interface FooterContext {
  cwd: string;
  model: any;
  sessionManager: {
    getCwd(): string;
    getEntries(): readonly Entry[];
    getSessionId(): string;
    getEntryCount?(): number;
    getLeafId(): string | null;
    getSessionName(): string | undefined;
  };
  modelRegistry?: { isUsingOAuth?(model: any): boolean };
  getContextUsage(): { percent: number | null; contextWindow: number } | undefined;
}

export interface FooterProvider {
  getGitBranch(): string | null;
  getExtensionStatuses(): ReadonlyMap<string, string>;
  getAvailableProviderCount(): number;
  onBranchChange(callback: () => void): () => void;
}

export interface FooterComponent { render(width: number): string[]; invalidate(): void; dispose(): void }

/**
 * The footer component for ctx.ui.setFooter. Usage totals and context usage scan the session only when its
 * id, leaf, entry count or active model changes; everything else is read on each render.
 */
export function createFooter(options: {
  ctx: FooterContext;
  theme: ChromeTheme;
  footerData: FooterProvider;
  helpers: WidthHelpers;
  requestRender: () => void;
  isWorking: () => boolean;
  thinkingLevel: () => string;
  onDispose?: () => void;
  home?: string;
}): FooterComponent {
  const { ctx, footerData } = options;
  const unsubscribe = footerData.onBranchChange(() => options.requestRender());
  let cache: { key: string; totals: UsageTotals; context: FooterData["context"] } | undefined;
  const sessionStats = (model: FooterContext["model"]): { totals: UsageTotals; context: FooterData["context"] } => {
    const sm = ctx.sessionManager;
    const fastCount = typeof sm.getEntryCount === "function" ? sm.getEntryCount() : undefined;
    const entries = fastCount === undefined ? sm.getEntries() : undefined;
    const count = fastCount ?? entries!.length;
    const key = `${sm.getSessionId()}\0${sm.getLeafId()}\0${count}\0${model?.provider ?? ""}\0${model?.id ?? ""}\0${model?.contextWindow ?? ""}`;
    if (cache?.key === key) return cache;
    const totals = sessionTotals(entries ?? sm.getEntries());
    let context: FooterData["context"];
    try {
      context = ctx.getContextUsage();
    } catch {
      context = undefined;
    }
    cache = { key, totals, context };
    return cache;
  };
  return {
    render(width: number): string[] {
      const model = ctx.model;
      let subscription = false;
      try {
        subscription = model ? model.provider === "kimi-coding" || Boolean(ctx.modelRegistry?.isUsingOAuth?.(model)) : false;
      } catch {
        subscription = false;
      }
      let thinking = "";
      try {
        thinking = options.thinkingLevel();
      } catch {
        thinking = "";
      }
      const { totals, context } = sessionStats(model);
      const data: FooterData = {
        cwd: formatCwd(ctx.sessionManager.getCwd?.() ?? ctx.cwd, options.home),
        branch: footerData.getGitBranch(),
        sessionName: ctx.sessionManager.getSessionName?.(),
        statuses: orderedStatuses(footerData.getExtensionStatuses()),
        working: options.isWorking(),
        totals,
        subscription,
        context,
        model: model ? { provider: model.provider, id: model.id, reasoning: model.reasoning, contextWindow: model.contextWindow } : undefined,
        thinking,
        providerCount: footerData.getAvailableProviderCount(),
      };
      return footerLines(data, width, options.theme, options.helpers);
    },
    invalidate() {
      cache = undefined;
    },
    dispose() {
      unsubscribe();
      options.onDispose?.();
    },
  };
}
