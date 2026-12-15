/**
 * Rows and their layout. A row is a prefix (bullet, elbow or gutter) and a body of styled segments; layout
 * wraps or truncates the body to the terminal width and turns segments into ANSI with the active Pi theme.
 * Every line it returns fits the width: pi-tui stops the TUI on a line wider than the terminal.
 *
 * Nothing here imports Pi: the theme comes with each render call and the width helpers are injected.
 */

/** The width helpers of @earendil-works/pi-tui this module needs; colour mixing is optional. */
export interface TuiHelpers {
  visibleWidth(text: string): number;
  truncateToWidth(text: string, width: number, ellipsis?: string, pad?: boolean): string;
  mixColors?(first: unknown, second: unknown, amount: number): unknown;
  backgroundAnsi?(color: unknown, mode: unknown): string;
}

/** The parts of Pi's Theme this module uses. */
export interface ThemeLike {
  fg(token: string, text: string): string;
  bold(text: string): string;
  getFgAnsi(token: string): string;
  getBgAnsi(token: string): string;
  getColorMode?(): unknown;
  readonly colors?: Readonly<Record<string, unknown>>;
}

/** The parts of pi-tui's Component contract Pi calls on a renderer's result. */
export interface Component {
  render(width: number): string[];
  invalidate(): void;
}

export interface Seg {
  text: string;
  /** Pi theme foreground token; the terminal's default colour when absent. */
  fg?: string;
  bold?: boolean;
  /** Word-level change mark inside a diff row. */
  emph?: boolean;
}

export interface Row {
  /** Prefix of the first line (bullet, elbow, gutter). */
  prefix?: Seg[];
  /** Prefix of continuation lines; blanks as wide as the prefix by default. */
  cont?: Seg[];
  body: Seg[];
  /** Pi theme background token filling the whole row (diff rows). */
  bg?: string;
  /** A background escape filling the whole row; wins over bg. */
  bgEscape?: string;
  /** Background escape for emphasised segments; underline when absent. */
  emphBg?: string;
  /** Truncate with an ellipsis instead of wrapping. */
  truncate?: boolean;
  /** Wrapped lines kept at most; the last one ends with an ellipsis. */
  maxLines?: number;
}

const ESCAPES = /\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|[PX^_][^\x1b]*\x1b\\|[@-Z\\-_])/g;
// C0 and C1 controls except tab and newline, plus DEL.
const CONTROLS = /[\x00-\x08\x0b-\x1f\x7f-\x9f]/g;

/** Tool text made safe to draw: no escapes or control characters, tabs as three spaces. */
export function sanitize(text: string): string {
  return text.replace(/\r\n?/g, "\n").replace(ESCAPES, "").replace(CONTROLS, "").replace(/\t/g, "   ");
}

/** sanitize() for a single-line field (a path, a pattern, an argument): line breaks become spaces. */
export function sanitizeInline(text: string): string {
  return sanitize(text).replace(/\n/g, " ");
}

/** Characters of one row's body laid out at most; the rest is cut with an ellipsis. */
export const MAX_ROW_CHARS = 4000;

// Any C0 or C1 control (newline and tab included) or DEL: such a segment goes through sanitizeInline.
const UNSAFE = /[\x00-\x1f\x7f-\x9f]/;

/**
 * Segments safe to lay out: one terminal row per returned line needs no newline in any segment, whatever a
 * renderer passed in (defence in depth: renderers sanitize their fields already), and a body is cut at
 * MAX_ROW_CHARS so one huge line (minified code, a long log line) cannot flood the screen or the wrapper.
 */
function safeSegs(segs: readonly Seg[], limit = Number.POSITIVE_INFINITY): Seg[] {
  const out: Seg[] = [];
  let chars = 0;
  for (const part of segs) {
    let text = UNSAFE.test(part.text) ? sanitizeInline(part.text) : part.text;
    if (chars + text.length > limit) {
      text = text.slice(0, Math.max(0, limit - chars));
      if (text) out.push({ ...part, text });
      out.push({ text: "…", fg: "muted" });
      return out;
    }
    chars += text.length;
    out.push(text === part.text ? part : { ...part, text });
  }
  return out;
}

export function seg(text: string, fg?: string, bold?: boolean): Seg {
  return bold ? { text, fg, bold } : fg ? { text, fg } : { text };
}

export function plainWidth(segs: readonly Seg[], tui: TuiHelpers): number {
  let width = 0;
  for (const part of segs) width += textWidth(part.text, tui);
  return width;
}

const PRINTABLE_ASCII = /^[\x20-\x7e]*$/;
const graphemes = new Intl.Segmenter(undefined, { granularity: "grapheme" });

function textWidth(text: string, tui: TuiHelpers): number {
  return PRINTABLE_ASCII.test(text) ? text.length : tui.visibleWidth(text);
}

/**
 * Split text so its first part is at most `width` columns wide. Only the text near the cut is examined, so
 * wrapping a long line costs time linear in its length.
 */
function splitAt(text: string, width: number, tui: TuiHelpers): [string, string, number] {
  const room = Math.max(0, width);
  if (PRINTABLE_ASCII.test(text.slice(0, room))) {
    const head = text.slice(0, room);
    return [head, text.slice(head.length), head.length];
  }
  // A window of the text is enough unless it runs out before the width is filled (then the whole text: the
  // last grapheme of a cut window may itself be cut).
  const windowed = text.length > room * 8 + 64 ? text.slice(0, room * 8 + 64) : text;
  let used = 0;
  let index = 0;
  let full = false;
  for (const { segment } of graphemes.segment(windowed)) {
    const w = tui.visibleWidth(segment);
    if (used + w > width) {
      full = true;
      break;
    }
    used += w;
    index += segment.length;
  }
  if (!full && windowed !== text) return splitWhole(text, width, tui);
  return [text.slice(0, index), text.slice(index), used];
}

function splitWhole(text: string, width: number, tui: TuiHelpers): [string, string, number] {
  let used = 0;
  let index = 0;
  for (const { segment } of graphemes.segment(text)) {
    const w = tui.visibleWidth(segment);
    if (used + w > width) break;
    used += w;
    index += segment.length;
  }
  return [text.slice(0, index), text.slice(index), used];
}

/** Break segments into lines of at most `width` columns. */
function breakSegs(body: readonly Seg[], width: number, tui: TuiHelpers, maxLines: number): Seg[][] {
  const lines: Seg[][] = [[]];
  let used = 0;
  let continued = false; // the current line continues a wrapped one: it never starts with the spaces at the break
  for (const part of body) {
    let rest = part.text;
    while (rest.length) {
      const room = width - used;
      if (room <= 0) {
        if (lines.length >= maxLines) return lines;
        lines.push([]);
        used = 0;
        continued = true;
        continue;
      }
      if (continued && used === 0) {
        rest = rest.replace(/^ +/, "");
        if (!rest.length) break;
      }
      let [head, tail, w] = splitAt(rest, room, tui);
      // Break at the last space when the cut falls inside a word; the word starts the next line.
      let wrapped = false;
      if (tail && !/^\s/.test(tail)) {
        const space = head.lastIndexOf(" ");
        if (space > 0) {
          tail = head.slice(space + 1) + tail;
          head = head.slice(0, space + 1);
          w = textWidth(head, tui);
          wrapped = true;
        }
      }
      if (!head.length) {
        // A character wider than the room left: move to a new line (or drop it on an empty one).
        if (used === 0) {
          const [, after] = splitAt(rest, 2, tui);
          rest = after.length < rest.length ? after : rest.slice(1);
          continue;
        }
        used = width;
        continue;
      }
      lines[lines.length - 1].push({ ...part, text: head });
      used = wrapped ? width : used + w;
      if (used > 0) continued = false;
      rest = tail;
    }
  }
  return lines;
}

function truncateSegs(body: readonly Seg[], width: number, tui: TuiHelpers): { segs: Seg[]; cut: boolean } {
  const total = plainWidth(body, tui);
  if (total <= width) return { segs: [...body], cut: false };
  const room = Math.max(0, width - 1);
  const out: Seg[] = [];
  let used = 0;
  for (const part of body) {
    if (used >= room) break;
    const [head, , w] = splitAt(part.text, room - used, tui);
    if (head) out.push({ ...part, text: head });
    used += w;
    if (head.length < part.text.length) break;
  }
  return { segs: out, cut: true };
}

// No cache keyed on the theme: Pi passes one Proxy for the session and swaps the theme behind it (/theme, a
// watched theme file, the terminal's colours arriving), and Pi's getFgAnsi is already a map lookup.
function fgAnsi(theme: ThemeLike, token: string): string {
  try {
    return theme.getFgAnsi(token);
  } catch {
    // An unknown token (an older Pi) falls back to the default colour instead of failing the row.
    return "";
  }
}

export function bgAnsi(theme: ThemeLike, token: string): string {
  try {
    return theme.getBgAnsi(token);
  } catch {
    return "";
  }
}

function styleSegs(segs: readonly Seg[], theme: ThemeLike, rowBg: string, emphBg: string | undefined): string {
  let out = "";
  for (const part of segs) {
    if (!part.text) continue;
    let text = part.text;
    if (part.bold) text = `\x1b[1m${text}\x1b[22m`;
    if (part.fg) {
      const open = fgAnsi(theme, part.fg);
      if (open) text = `${open}${text}\x1b[22;39m`;
    }
    if (part.emph) text = emphBg ? `${emphBg}${text}${rowBg || "\x1b[49m"}` : `\x1b[4m${text}\x1b[24m`;
    out += text;
  }
  return out;
}

/** Lay one row out at `width` columns, `pad` of them blank on the left (Pi's outputPad). */
export function layoutRow(row: Row, width: number, pad: number, theme: ThemeLike, tui: TuiHelpers): string[] {
  row = { ...row, prefix: safeSegs(row.prefix ?? []), cont: row.cont && safeSegs(row.cont), body: safeSegs(row.body, MAX_ROW_CHARS) };
  const prefix = row.prefix ?? [];
  const prefixWidth = plainWidth(prefix, tui);
  const cont = row.cont ?? [{ text: " ".repeat(prefixWidth) }];
  const left = " ".repeat(Math.max(0, Math.min(pad, width - 1)));
  const inner = width - left.length;
  const rowBg = row.bgEscape ?? (row.bg ? bgAnsi(theme, row.bg) : "");
  const room = inner - Math.max(prefixWidth, plainWidth(cont, tui));
  if (room < 4) {
    // Too narrow for the prefix: drop it and cut the body.
    const { segs } = truncateSegs(row.body, Math.max(0, inner), tui);
    return [finish(left, styleSegs(segs, theme, rowBg, row.emphBg), plainWidth(segs, tui), inner, rowBg, width, tui)];
  }
  let bodies: Seg[][];
  if (row.truncate) {
    const { segs, cut } = truncateSegs(row.body, room, tui);
    bodies = [cut ? [...segs, { text: "…", fg: "muted" }] : segs];
  } else {
    const max = row.maxLines ?? Number.MAX_SAFE_INTEGER;
    bodies = breakSegs(row.body, room, tui, max);
    if (bodies.length >= max && plainWidth(bodies.flat(), tui) < plainWidth(row.body, tui)) {
      const last = truncateSegs(bodies[bodies.length - 1], room - 1, tui).segs;
      bodies[bodies.length - 1] = [...last, { text: "…", fg: "muted" }];
    }
  }
  return bodies.map((body, index) => {
    const head = index === 0 ? prefix : cont;
    const styled = styleSegs(head, theme, rowBg, row.emphBg) + styleSegs(body, theme, rowBg, row.emphBg);
    const used = plainWidth(head, tui) + plainWidth(body, tui);
    return finish(left, styled, used, inner, rowBg, width, tui);
  });
}

function finish(left: string, styled: string, used: number, inner: number, rowBg: string, width: number, tui: TuiHelpers): string {
  let line = rowBg ? `${left}${rowBg}${styled}${" ".repeat(Math.max(0, inner - used))}\x1b[49m` : `${left}${styled}`;
  // Belt and braces: never hand Pi a line wider than the terminal.
  if (tui.visibleWidth(line) > width) line = tui.truncateToWidth(line, width, "");
  return line;
}

/** A component that lays its rows out once per width. */
export class RowsView implements Component {
  private cache: { width: number; lines: string[] } | undefined;
  private readonly rows: readonly Row[];
  private readonly pad: number;
  private readonly theme: ThemeLike;
  private readonly tui: TuiHelpers;

  // No parameter properties: Node's type stripping (tests) rejects them.
  constructor(rows: readonly Row[], pad: number, theme: ThemeLike, tui: TuiHelpers) {
    this.rows = rows;
    this.pad = pad;
    this.theme = theme;
    this.tui = tui;
  }

  render(width: number): string[] {
    if (this.cache?.width === width) return this.cache.lines;
    const lines: string[] = [];
    if (width > 0) for (const row of this.rows) for (const line of layoutRow(row, width, this.pad, this.theme, this.tui)) lines.push(line);
    this.cache = { width, lines };
    return lines;
  }

  invalidate(): void {
    this.cache = undefined;
  }
}
