/**
 * agy's steps as tool cards (#704). On an `agy-acp` model agy runs its own tools, so Pi has no tool call to draw: each
 * step is one text block of the answer, in the form pi-packages/pi-agy-acp/steps.ts writes (change both together).
 * Pi hands each block to this Markdown transformer before drawing it; a block that is exactly one step becomes the
 * rows of a card, one code span per row (as Pi draws its Mermaid diagrams), and any other text stays as it is.
 */

import type { ThemeLike, Component } from "./view.ts";

export interface AgyStep {
  kind: string;
  title: string;
  /** The output or diff; undefined while the step has no result. */
  body?: string;
  /** The body is a diff in Pi's own form. */
  diff: boolean;
  /** Lines cut from the body. */
  omitted: number;
  failed: boolean;
  exitCode?: number;
}

/** Pi's MarkdownTransformer (1.12). */
export type MarkdownTransformer = (markdown: string, context: { messageType: string; isStreaming: boolean; availableWidth: number }) => string;

const STEP = new RegExp(
  "^› (read|edit|delete|move|search|execute|think|fetch|switch_mode|other): ([^\\n]+)" +
  "(?:\\n(`{3,})(text|diff)\\n([\\s\\S]*)\\n\\3)?" +
  "(?:\\n› (failed)(?: \\(exit code (-?\\d+)\\))?: \\1: \\2)?$");
const OMITTED = /^… \+(\d+) lines$/;

/** The step a text block is, or undefined for any other text. */
export function parseAgyStep(text: string): AgyStep | undefined {
  if (!text.startsWith("› ")) return undefined;
  const match = STEP.exec(text.trim());
  if (!match) return undefined;
  const [, kind, title, fence, language, content, failed, exitCode] = match;
  let body: string | undefined = content;
  let omitted = 0;
  if (body !== undefined) {
    // Two fences in one block are agy's own prose, not a step.
    if (body.split("\n").some((line) => line.startsWith(fence))) return undefined;
    const lines = body.split("\n");
    // pi-agy-acp puts the count where it cut: first for a failed step's output (its end is kept), last otherwise.
    const index = failed && language !== "diff" ? 0 : lines.length - 1;
    const cut = OMITTED.exec(lines[index]);
    if (cut) {
      omitted = Number(cut[1]);
      lines.splice(index, 1);
    }
    body = lines.join("\n");
  }
  return { kind, title, body, diff: language === "diff", omitted, failed: Boolean(failed), exitCode: exitCode === undefined ? undefined : Number(exitCode) };
}

/** A drawn row as an inline code span, which Markdown keeps as it is; its own colours, not the code colour. */
function codeSpan(row: string): string {
  const content = row ? `\x1b[39m${row}` : "\u00a0";
  const longest = Math.max(0, ...[...content.matchAll(/`+/g)].map((run) => run[0].length));
  const fence = "`".repeat(longest + 1);
  const pad = content.startsWith("`") || content.endsWith("`") ? " " : "";
  return `${fence}${pad}${content}${pad}${fence}`;
}

export function createAgyStepTransformer(options: {
  draw(step: AgyStep, where: { cwd: string; streaming: boolean }, theme: ThemeLike): Component;
  /** The live theme; undefined before the interactive session starts (the text is then shown as it is). */
  theme(): ThemeLike | undefined;
  cwd(): string;
}): MarkdownTransformer {
  return (markdown, context) => {
    if (context.messageType !== "assistant") return markdown;
    const step = parseAgyStep(markdown);
    const theme = step && options.theme();
    if (!step || !theme) return markdown;
    const rows = options.draw(step, { cwd: options.cwd(), streaming: context.isStreaming }, theme).render(context.availableWidth);
    // A blank row after the card: Pi puts none between two text blocks.
    return [...rows, ""].map(codeSpan).join("  \n");
  };
}
