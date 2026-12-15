/** Diff models: Pi's edit diff string, a bounded line diff for write, and cheap word-level ranges. */

export type DiffKind = "context" | "add" | "remove" | "gap";

export interface DiffLine {
  kind: DiffKind;
  /** Line number: the old file's for removals, the new file's otherwise (Pi's own diff: as Pi printed it). */
  num?: number;
  text: string;
  /** Changed character range inside text, for word-level emphasis. */
  emphasis?: [number, number];
}

/** Caps for the write diff; beyond them the renderer shows the new content instead. */
export const DIFF_LIMITS = {
  /** Lines per side after trimming the common head and tail. */
  maxLines: 5000,
  /** Edit distance (inserted plus deleted lines). */
  maxDistance: 1500,
  /** Lines of context around each change. */
  context: 3,
};

/** Parse the diff Pi's edit tool returns in details.diff ("+12 text", "-12 text", " 12 text", "    ..."). */
export function parsePiDiff(diff: string): DiffLine[] {
  const out: DiffLine[] = [];
  for (const raw of diff.split("\n")) {
    const match = /^([+\- ])(\s*\d*) (.*)$/.exec(raw);
    if (!match) {
      if (raw.trim()) out.push({ kind: "context", text: raw });
      continue;
    }
    const [, sign, number, text] = match;
    if (!number.trim() && text === "...") {
      out.push({ kind: "gap", text: "" });
      continue;
    }
    const num = number.trim() ? Number(number.trim()) : undefined;
    out.push({ kind: sign === "+" ? "add" : sign === "-" ? "remove" : "context", num, text });
  }
  return markWordChanges(out);
}

export interface DiffStats {
  additions: number;
  removals: number;
}

export function diffStats(lines: readonly DiffLine[]): DiffStats {
  let additions = 0;
  let removals = 0;
  for (const line of lines) {
    if (line.kind === "add") additions++;
    else if (line.kind === "remove") removals++;
  }
  return { additions, removals };
}

type Op = { kind: "equal" | "add" | "remove"; text: string };

/** Myers' O(ND) line diff of the middle part, or undefined beyond the caps. */
function myers(a: readonly string[], b: readonly string[], maxD: number): Op[] | undefined {
  const n = a.length;
  const m = b.length;
  const limit = Math.min(maxD, n + m);
  const off = limit + 1;
  const v = new Int32Array(2 * limit + 3);
  v[off + 1] = 0;
  const trace: Int32Array[] = [];
  for (let d = 0; d <= limit; d++) {
    trace.push(v.slice(off - d - 1, off + d + 2));
    for (let k = -d; k <= d; k += 2) {
      let x = k === -d || (k !== d && v[off + k - 1] < v[off + k + 1]) ? v[off + k + 1] : v[off + k - 1] + 1;
      let y = x - k;
      while (x < n && y < m && a[x] === b[y]) {
        x++;
        y++;
      }
      v[off + k] = x;
      if (x >= n && y >= m) return backtrack(a, b, trace, d);
    }
  }
  return undefined;
}

function backtrack(a: readonly string[], b: readonly string[], trace: Int32Array[], depth: number): Op[] {
  const ops: Op[] = [];
  let x = a.length;
  let y = b.length;
  for (let d = depth; d > 0; d--) {
    const snapshot = trace[d];
    const at = (k: number) => snapshot[k + d + 1];
    const k = x - y;
    const prevK = k === -d || (k !== d && at(k - 1) < at(k + 1)) ? k + 1 : k - 1;
    const prevX = at(prevK);
    const prevY = prevX - prevK;
    while (x > prevX && y > prevY) {
      ops.push({ kind: "equal", text: a[--x] });
      y--;
    }
    if (x === prevX) ops.push({ kind: "add", text: b[--y] });
    else ops.push({ kind: "remove", text: a[--x] });
  }
  while (x > 0 && y > 0) {
    ops.push({ kind: "equal", text: a[--x] });
    y--;
  }
  return ops.reverse();
}

function splitLines(text: string): string[] {
  const lines = text.replace(/\r\n?/g, "\n").split("\n");
  if (lines.length > 1 && lines[lines.length - 1] === "") lines.pop();
  return lines;
}

/** Unified diff lines with context and gaps, or undefined when the change is beyond the caps. */
export function lineDiff(oldText: string, newText: string, context = DIFF_LIMITS.context): DiffLine[] | undefined {
  const a = splitLines(oldText);
  const b = splitLines(newText);
  let head = 0;
  while (head < a.length && head < b.length && a[head] === b[head]) head++;
  let tail = 0;
  while (tail < a.length - head && tail < b.length - head && a[a.length - 1 - tail] === b[b.length - 1 - tail]) tail++;
  const midA = a.slice(head, a.length - tail);
  const midB = b.slice(head, b.length - tail);
  if (midA.length > DIFF_LIMITS.maxLines || midB.length > DIFF_LIMITS.maxLines) return undefined;
  const middle = myers(midA, midB, DIFF_LIMITS.maxDistance);
  if (!middle) return undefined;
  const ops: Op[] = [
    ...a.slice(0, head).map((text): Op => ({ kind: "equal", text })),
    ...middle,
    ...a.slice(a.length - tail).map((text): Op => ({ kind: "equal", text })),
  ];
  // Number every op, then keep changes and the context around them.
  const numbered: DiffLine[] = [];
  let oldNo = 1;
  let newNo = 1;
  for (const op of ops) {
    if (op.kind === "equal") numbered.push({ kind: "context", num: newNo++, text: op.text }), oldNo++;
    else if (op.kind === "add") numbered.push({ kind: "add", num: newNo++, text: op.text });
    else numbered.push({ kind: "remove", num: oldNo++, text: op.text });
  }
  const keep = new Uint8Array(numbered.length);
  numbered.forEach((line, index) => {
    if (line.kind === "context") return;
    for (let i = Math.max(0, index - context); i <= Math.min(numbered.length - 1, index + context); i++) keep[i] = 1;
  });
  const out: DiffLine[] = [];
  let skipped = false;
  numbered.forEach((line, index) => {
    if (keep[index]) {
      if (skipped && out.length) out.push({ kind: "gap", text: "" });
      skipped = false;
      out.push(line);
    } else skipped = true;
  });
  return markWordChanges(out);
}

const WORD = /[\p{L}\p{N}_$]/u;

/** The changed middle of a replaced line pair, widened to word edges, when it is a small part of the lines. */
export function wordRanges(before: string, after: string): { before: [number, number]; after: [number, number] } | undefined {
  if (before === after || !before.trim() || !after.trim()) return undefined;
  let prefix = 0;
  const shortest = Math.min(before.length, after.length);
  while (prefix < shortest && before[prefix] === after[prefix]) prefix++;
  let suffix = 0;
  while (suffix < shortest - prefix && before[before.length - 1 - suffix] === after[after.length - 1 - suffix]) suffix++;
  while (prefix > 0 && WORD.test(before[prefix - 1]) && WORD.test(after[prefix - 1] ?? "")) prefix--;
  while (suffix > 0 && WORD.test(before[before.length - suffix]) && WORD.test(after[after.length - suffix] ?? "")) suffix--;
  const changedBefore = before.length - prefix - suffix;
  const changedAfter = after.length - prefix - suffix;
  const longest = Math.max(before.length, after.length);
  // A line rewritten almost entirely reads better without word marks.
  if (Math.max(changedBefore, changedAfter) > longest * 0.7) return undefined;
  return { before: [prefix, before.length - suffix], after: [prefix, after.length - suffix] };
}

/** Pair each run of removals with the additions right after it and mark their changed words. */
export function markWordChanges(lines: DiffLine[]): DiffLine[] {
  let i = 0;
  while (i < lines.length) {
    if (lines[i].kind !== "remove") {
      i++;
      continue;
    }
    let removeEnd = i;
    while (removeEnd < lines.length && lines[removeEnd].kind === "remove") removeEnd++;
    let addEnd = removeEnd;
    while (addEnd < lines.length && lines[addEnd].kind === "add") addEnd++;
    const pairs = Math.min(removeEnd - i, addEnd - removeEnd);
    for (let p = 0; p < pairs; p++) {
      const removed = lines[i + p];
      const added = lines[removeEnd + p];
      const ranges = wordRanges(removed.text, added.text);
      if (ranges && ranges.before[0] < ranges.before[1]) removed.emphasis = ranges.before;
      if (ranges && ranges.after[0] < ranges.after[1]) added.emphasis = ranges.after;
    }
    i = Math.max(addEnd, i + 1);
  }
  return lines;
}
