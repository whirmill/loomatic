#!/usr/bin/env node
// Hermetic test of the pi-render package: rows for every built-in tool (collapsed, expanded, error, beyond
// the caps), diffs, width safety, background highlighting with a stub Shiki core (Shiki's token shape, no
// network, no node_modules), the `❯ ` prompt editor and two-line footer, and the zero-context guard. Real
// Shiki and Pi's real editor run in check_pi_render.mjs instead.
import assert from "node:assert/strict";
import { readdirSync, readFileSync, statSync } from "node:fs";
import { registerHooks } from "node:module";
import path from "node:path";
import { fileURLToPath } from "node:url";

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../..");
const pkg = path.join(root, "pi-packages/pi-render");

// index.ts imports @earendil-works/pi-tui, which Pi provides at run time; here it is a stub module.
const tuiStub = `export const visibleWidth = (s) => [...s.replace(/\\x1b\\[[0-9;]*m/g, "")].length;
export const truncateToWidth = (s, w) => s.slice(0, w);`;
// index.ts also imports Pi's CustomEditor; the stub draws like pi-tui 1.9.0's Editor (top border from the
// protected renderTopBorder hook, rows padded by paddingX, bottom border), enough for the prompt wiring.
const agentStub = `export class CustomEditor {
  constructor(tui, theme, keybindings, options = {}) { this.tui = tui; this.paddingX = options.paddingX ?? 0; this.rows = [""]; this.scrollOffset = 0; }
  getPaddingX() { return this.paddingX; }
  setPaddingX(padding) { this.paddingX = Math.max(0, Math.floor(padding)); }
  setText(text) { this.rows = text.split("\\n"); }
  renderTopBorder(width, hidden) { return hidden > 0 ? "↑".padEnd(width, "─") : "─".repeat(width); }
  render(width) {
    const pad = " ".repeat(Math.min(this.paddingX, Math.floor((width - 1) / 2)));
    const rows = this.rows.slice(this.scrollOffset);
    return [this.renderTopBorder(width, this.scrollOffset), ...rows.map((row) => (pad + row).padEnd(width)), "─".repeat(width)];
  }
}`;
registerHooks({
  resolve(specifier, context, next) {
    if (specifier === "@earendil-works/pi-tui") return { url: `data:text/javascript,${encodeURIComponent(tuiStub)}`, shortCircuit: true };
    if (specifier === "@earendil-works/pi-coding-agent") return { url: `data:text/javascript,${encodeURIComponent(agentStub)}`, shortCircuit: true };
    return next(specifier, context);
  },
});

const { Highlighter, ROLES, LIMITS, GRAMMARS, languageFor } = await import(`${pkg}/src/highlight.ts`);
const { createRenderers, VIEW_LIMITS } = await import(`${pkg}/src/renderers.ts`);
const { lineDiff, parsePiDiff, wordRanges } = await import(`${pkg}/src/diff.ts`);
const { sanitize, sanitizeInline, RowsView, MAX_ROW_CHARS } = await import(`${pkg}/src/view.ts`);
const chrome = await import(`${pkg}/src/chrome.ts`);

// ---- fakes ---------------------------------------------------------------------------------------------

const ANSI = /\x1b\[[0-9;]*m/g;
const strip = (text) => text.replace(ANSI, "");
const WIDE = /[ᄀ-ᅟ⺀-꓏가-힣豈-﫿︰-﹏＀-｠￠-￦]/u;
const graphemes = new Intl.Segmenter(undefined, { granularity: "grapheme" });
function visibleWidth(text) {
  let width = 0;
  for (const { segment } of graphemes.segment(strip(text))) width += WIDE.test(segment) ? 2 : 1;
  return width;
}
const tui = {
  visibleWidth,
  truncateToWidth: (text, width) => strip(text).slice(0, width),
  mixColors: (a, b, amount) => ({ mix: [a, b, amount] }),
  // Rows mix lightly (22 green, 52 red), changed words strongly (122, 152).
  backgroundAnsi: (color) => `\x1b[48;5;${(color.mix[0] === "successBg" ? 22 : 52) + (color.mix[2] > 0.3 ? 100 : 0)}m`,
};

// Every theme token gets its own escape so a test can tell which token coloured a span.
const TOKENS = ["accent", "success", "error", "warning", "muted", "dim", "toolTitle", "toolOutput", "toolDiffAdded",
  "toolDiffRemoved", "toolDiffContext", ...ROLES.filter(Boolean), "text", "thinkingOff", "thinkingMinimal", "thinkingLow",
  "thinkingMedium", "thinkingHigh", "thinkingXhigh", "thinkingMax"];
const fgCode = (token) => `\x1b[38;5;${100 + TOKENS.indexOf(token)}m`;
const BG = { toolSuccessBg: "\x1b[48;5;2m", toolErrorBg: "\x1b[48;5;1m", toolPendingBg: "\x1b[48;5;4m" };
const theme = {
  fg: (token, text) => `${fgCode(token)}${text}\x1b[39m`,
  bold: (text) => `\x1b[1m${text}\x1b[22m`,
  getFgAnsi(token) {
    if (!TOKENS.includes(token)) throw new Error(`Unknown theme color: ${token}`);
    return fgCode(token);
  },
  getBgAnsi(token) {
    if (!BG[token]) throw new Error(`Unknown theme background: ${token}`);
    return BG[token];
  },
  getColorMode: () => "256color",
  colors: { toolSuccessBg: "successBg", toolErrorBg: "errorBg", toolDiffAdded: "added", toolDiffRemoved: "removed" },
};
const coloured = (line, token, text) => line.includes(`${fgCode(token)}${text}`);

// A stub of Shiki's primitive API: tokens of Shiki's shape ({content, color}), colours from the synthetic theme.
const colourOf = (role) => `#0000${ROLES.indexOf(role).toString(16).padStart(2, "0")}`;
const KEYWORDS = new Set(["const", "let", "function", "return", "def", "import", "export", "if", "echo"]);
function stubTokens(line) {
  const tokens = [];
  for (const [part] of line.matchAll(/\/\/.*|#.*|"[^"]*"|'[^']*'|\d+|\w+|\s+|[^\w\s]/g)) {
    let role = "";
    if (part.startsWith("//") || part.startsWith("#")) role = "syntaxComment";
    else if (/^["']/.test(part)) role = "syntaxString";
    else if (/^\d/.test(part)) role = "syntaxNumber";
    else if (KEYWORDS.has(part)) role = "syntaxKeyword";
    else if (/^[^\w\s]$/.test(part)) role = "syntaxPunctuation";
    tokens.push({ content: part, color: role ? colourOf(role) : "#000000" });
  }
  return tokens;
}
function stubCore({ lineCostMs = 0, calls = [] } = {}) {
  return async () => ({
    createJavaScriptRegexEngine: (options) => ({ options }),
    createShikiPrimitive: () => ({ loadLanguageSync() {} }),
    codeToTokensBase(_primitive, code, options) {
      calls.push(options);
      return code.split("\n").map((line) => {
        if (lineCostMs) {
          const until = performance.now() + lineCostMs;
          while (performance.now() < until);
        }
        return stubTokens(line);
      });
    },
    getLastGrammarState: (_primitive, tokens) => ({ lines: tokens.length }),
  });
}
const stubGrammars = Object.fromEntries(Object.keys(GRAMMARS).map((name) => [name, async () => ({ default: [] })]));
const settle = () => new Promise((resolve) => setTimeout(resolve, 0));
async function idle(highlighter) {
  for (let i = 0; i < 2000 && (highlighter.jobs.size || highlighter.queue.length); i++) await settle();
  await settle();
}

function setup(options = {}) {
  const highlighter = new Highlighter({ loadCore: stubCore(options.core), grammars: stubGrammars });
  const previous = options.previous ?? {};
  const renderers = createRenderers({
    tui, highlighter, home: "/home/u",
    readPrevious: (absolute) => (absolute in previous ? previous[absolute] : null),
  });
  return { highlighter, renderers, r: renderers.builtIns };
}

function context(overrides = {}) {
  let invalidations = 0;
  const ctx = {
    args: {}, toolCallId: "call-1", state: {}, cwd: "/repo", executionStarted: true, argsComplete: true,
    isPartial: false, expanded: false, isError: false, outputPad: 1, keyText: (id) => (id === "app.tools.expand" ? "ctrl+o" : ""),
    invalidate: () => { invalidations++; },
    get invalidations() { return invalidations; },
    ...overrides,
  };
  return ctx;
}

const WIDTHS = [12, 20, 40, 60, 100];
const allRendered = [];
function lines(component, width = 60) {
  for (const w of WIDTHS) {
    for (const line of component.render(w)) assert.ok(visibleWidth(line) <= w, `line wider than ${w}: ${JSON.stringify(strip(line))}`);
  }
  const out = component.render(width);
  allRendered.push(...out);
  return out;
}
const text = (component, width = 60) => lines(component, width).map((line) => strip(line).trimEnd()).join("\n");
const callRow = (renderer, args, ctx = context({ args })) => text(renderer.renderCall(args, theme, ctx));
const resultRows = (renderer, result, ctx, expanded = false, isPartial = false) =>
  renderer.renderResult(result, { expanded, isPartial }, theme, { ...ctx, expanded });
const textResult = (value) => ({ content: [{ type: "text", text: value }] });

// ---- read ----------------------------------------------------------------------------------------------
{
  const { r, highlighter } = setup();
  const args = { path: "/repo/src/a.ts", offset: 3, limit: 2 };
  assert.equal(callRow(r.read, args), " ⏺ Read(src/a.ts:3-4)");
  assert.equal(callRow(r.read, { path: "/home/u/notes/x.md" }), " ⏺ Read(~/notes/x.md)");
  assert.equal(callRow(r.read, { path: "/etc/hosts" }), " ⏺ Read(/etc/hosts)");
  const ctx = context({ args });
  const result = textResult("const a = 1;\nreturn \"s\";\n\n[Showing lines 3-4 of 9. Use offset=5 to continue.]");
  assert.equal(text(resultRows(r.read, result, ctx)),
    "   ⎿  Read 2 lines (ctrl+o to expand)\n      Showing lines 3-4 of 9. Use offset=5 to continue.");
  // Expanded: numbered from the offset, plain at first, highlighted once the background job ends.
  const first = text(resultRows(r.read, result, ctx, true));
  assert.equal(first, [
    "   ⎿  Read 2 lines",
    "      3  const a = 1;",
    "      4  return \"s\";",
    "      Showing lines 3-4 of 9. Use offset=5 to continue.",
  ].join("\n"));
  await idle(highlighter);
  assert.ok(ctx.invalidations >= 1, "the row must redraw when highlighting is ready");
  const highlighted = lines(resultRows(r.read, result, ctx, true));
  assert.ok(coloured(highlighted[1], "syntaxKeyword", "const"), highlighted[1]);
  assert.ok(coloured(highlighted[2], "syntaxString", "\"s\""), highlighted[2]);
  // Errors, images, truncation, partial.
  const error = lines(resultRows(r.read, textResult("File not found: /repo/nope"), { ...ctx, isError: true }));
  assert.equal(strip(error[0]).trimEnd(), "   ⎿  File not found: /repo/nope");
  assert.ok(coloured(error[0], "error", "File not found"));
  assert.equal(text(resultRows(r.read, { content: [{ type: "text", text: "Read image file [image/png]" }, { type: "image", mimeType: "image/png", data: "" }],
    details: { imageUnsupportedByModel: "m" } }, ctx)),
    "   ⎿  Read image (image/png)\n      m does not support images; it saw a placeholder\n      instead");
  assert.match(text(resultRows(r.read, { ...textResult("x"), details: { truncation: { truncated: true, truncatedBy: "lines", outputLines: 1, totalLines: 9 } } }, ctx)),
    /Truncated: showing 1 of 9 lines/);
  assert.equal(text(resultRows(r.read, textResult(""), ctx, false, true)), "   ⎿  Reading…");
}

// ---- bash and powershell -------------------------------------------------------------------------------
{
  const { r } = setup();
  const args = { command: "npm test\necho done", timeout: 30 };
  assert.equal(callRow(r.bash, args), " ⏺ Bash(npm test …) (timeout 30s)");
  assert.equal(callRow(r.powershell, { command: "Get-ChildItem" }), " ⏺ PowerShell(Get-ChildItem)");
  assert.equal(text(r.bash.renderCall(args, theme, context({ args, expanded: true }))), " ⏺ Bash(npm test) (timeout 30s)\n   echo done");
  const ctx = context({ args });
  const output = Array.from({ length: 10 }, (_, i) => `line ${i + 1}`).join("\n");
  assert.equal(text(resultRows(r.bash, textResult(output), ctx)), [
    "   ⎿  line 1", "      line 2", "      line 3", "      line 4", "      … +6 lines (ctrl+o to expand)",
  ].join("\n"));
  assert.equal(text(resultRows(r.bash, textResult(output), ctx, true)).split("\n").length, 10);
  // A failing command shows its tail and the status in the error colour.
  const failed = lines(resultRows(r.bash, textResult(`${output}\n\nCommand exited with code 2`), { ...ctx, isError: true }));
  assert.deepEqual(failed.map((line) => strip(line).trimEnd()), [
    "   ⎿  … +6 lines (ctrl+o to expand)", "      line 7", "      line 8", "      line 9", "      line 10",
    "      Command exited with code 2",
  ]);
  assert.ok(coloured(failed.at(-1), "error", "Command exited with code 2"));
  assert.ok(coloured(failed[1], "toolOutput", "line 7"));
  assert.equal(text(resultRows(r.bash, textResult(""), ctx)), "   ⎿  (No output)");
  assert.equal(text(resultRows(r.bash, textResult(""), ctx, false, true)), "   ⎿  Running…");
  // Backgroundable bash (from loomatic-core background.ts) shows elapsed duration and shortcut hint while running,
  // and a compact Claude Code-style row once detached (hiding the LLM instruction preamble unless expanded).
  assert.equal(
    text(resultRows(r.bash, { ...textResult(""), details: { backgroundable: true, elapsedMs: 200 } }, ctx, false, true)),
    "   ⎿  Running… (ctrl+b / ctrl+enter to background)",
  );
  assert.equal(
    text(resultRows(r.bash, { ...textResult("step 1\nstep 2"), details: { backgroundable: true, elapsedMs: 12_400 } }, ctx, false, true)),
    "   ⎿  step 1\n      step 2\n      Running… 12s · ctrl+b / ctrl+enter to background",
  );
  const detachedRes = {
    ...textResult("The user moved this command to the background (Ctrl+B) as job bg-1; it keeps running.\nLog: /repo/bg-1.log\nOutput so far:\nhello"),
    details: { backgroundJob: "bg-1", summary: "npm test", logPath: "/repo/bg-1.log", outputSoFar: ["hello"] },
  };
  assert.equal(
    text(resultRows(r.bash, detachedRes, ctx, false, false), 80),
    "   ⎿  Running in the background (bg-1 · /jobs) (ctrl+o to expand)",
  );
  assert.equal(
    text(resultRows(r.bash, detachedRes, ctx, true, false)),
    "   ⎿  Running in the background (bg-1 · /jobs)\n      Log: bg-1.log\n      hello",
  );
  assert.ok(coloured(lines(resultRows(r.bash, textResult("spawn failed"), { ...ctx, isError: true }))[0], "error", "spawn failed"));
  // The saved full output: Pi's footer is replaced by a warning row.
  const saved = text(resultRows(r.bash, {
    ...textResult("tail\n\n[Showing last 2000 lines. Full output: /tmp/pi-bash-1.log]"),
    details: { fullOutputPath: "/tmp/pi-bash-1.log", truncation: { truncated: true, truncatedBy: "lines", outputLines: 2000, totalLines: 9000 } },
  }, ctx));
  assert.equal(saved, "   ⎿  tail\n      Full output: /tmp/pi-bash-1.log\n      Truncated: showing 2000 of 9000 lines");
  // Beyond the expanded cap: 2,000 lines and a note, drawn quickly.
  const huge = Array.from({ length: 10_000 }, (_, i) => `row ${i}`).join("\n");
  const started = performance.now();
  const big = text(resultRows(r.bash, textResult(huge), ctx, true), 80).split("\n");
  assert.ok(performance.now() - started < 2000, "a large output must render quickly");
  assert.equal(big.length, VIEW_LIMITS.expanded + 1);
  assert.equal(big.at(-1), "      … 8000 more lines not shown");
  // Escapes and control characters in tool output never reach the terminal; tabs become spaces.
  const hostile = lines(resultRows(r.bash, textResult("\x1b[31mred\x1b[0m\tx\x07\x1b]0;title\x07y"), ctx));
  assert.equal(strip(hostile[0]).trimEnd(), "   ⎿  red   xy");
  assert.ok(!hostile[0].includes("\x1b]"), "OSC sequences must be removed");
}

// ---- edit ----------------------------------------------------------------------------------------------
{
  const { r, highlighter } = setup();
  const args = { path: "src/a.ts", edits: [] };
  assert.equal(callRow(r.edit, args), " ⏺ Update(src/a.ts)");
  const ctx = context({ args });
  const diff = [" 1 const a = 1;", "-2 const b = 2;", "+2 const b = 3;", "+3 return b;", "   ...", " 9 export a;"].join("\n");
  const result = { ...textResult("Successfully replaced text in src/a.ts."), details: { diff, firstChangedLine: 2 } };
  assert.equal(text(resultRows(r.edit, result, ctx)), [
    "   ⎿  Updated src/a.ts with 2 additions and 1 removal",
    "      1   const a = 1;",
    "      2 - const b = 2;",
    "      2 + const b = 3;",
    "      3 + return b;",
    "      ⋮",
    "      9   export a;",
  ].join("\n"));
  await idle(highlighter);
  const rows = lines(resultRows(r.edit, result, ctx));
  // Full-row backgrounds, syntax colours inside them, and the changed word on the mixed emphasis background.
  assert.ok(rows[2].includes(BG.toolErrorBg) && rows[3].includes(BG.toolSuccessBg), "diff rows need red and green backgrounds");
  assert.ok(coloured(rows[3], "syntaxKeyword", "const"), rows[3]);
  assert.ok(rows[3].includes(`\x1b[48;5;122m${fgCode("syntaxNumber")}3`), `word emphasis missing: ${JSON.stringify(rows[3])}`);
  assert.ok(rows[2].includes(`\x1b[48;5;152m${fgCode("syntaxNumber")}2`), `word emphasis missing: ${JSON.stringify(rows[2])}`);
  // A theme that leaves tool backgrounds at the terminal default still gets green and red rows (a light mix).
  const terminalTheme = { ...theme, getBgAnsi: () => "\x1b[49m" };
  const mixed = lines(r.edit.renderResult(result, { expanded: false, isPartial: false }, terminalTheme, ctx));
  assert.ok(mixed[3].startsWith(" \x1b[48;5;22m") && mixed[2].startsWith(" \x1b[48;5;52m"), JSON.stringify(mixed.slice(2, 4)));
  assert.equal(visibleWidth(rows[3]), 60, "a diff row's background fills the width");
  // Without colour mixing (an older pi-tui), changed words are underlined.
  const plain = createRenderers({ tui: { visibleWidth, truncateToWidth: tui.truncateToWidth }, highlighter, home: "/home/u" }).builtIns;
  assert.ok(lines(resultRows(plain.edit, result, ctx))[3].includes("\x1b[4m"), "underline fallback missing");
  // Large diffs collapse to 40 rows.
  const long = Array.from({ length: 60 }, (_, i) => `+${i + 1} line ${i}`).join("\n");
  const collapsed = text(resultRows(r.edit, { ...result, details: { diff: long } }, ctx)).split("\n");
  assert.equal(collapsed.length, 1 + VIEW_LIMITS.collapsedDiff + 1);
  assert.equal(collapsed.at(-1), "      … +20 lines (ctrl+o to expand)");
  assert.equal(text(resultRows(r.edit, { ...result, details: { diff: long } }, ctx, true)).split("\n").length, 61);
  const error = lines(resultRows(r.edit, textResult("Could not find the exact text in src/a.ts."), { ...ctx, isError: true }));
  assert.ok(coloured(error[0], "error", "Could not find"));
}

// ---- write ---------------------------------------------------------------------------------------------
{
  const previous = { "/repo/src/a.py": "def f():\n    return 1\n", "/repo/same.txt": "same\n" };
  const { r } = setup({ previous });
  const args = { path: "src/a.py", content: "def f():\n    return 2\n" };
  // The live call reads the file once the arguments are complete and before the tool runs.
  const live = context({ args, executionStarted: false, argsComplete: true });
  assert.equal(callRow(r.write, args, live), " ⏺ Write(src/a.py)");
  assert.equal(live.state.piRenderWrite.previous, previous["/repo/src/a.py"]);
  const after = { ...live, executionStarted: true };
  r.write.renderCall(args, theme, after);
  assert.equal(text(resultRows(r.write, textResult("Successfully wrote 22 bytes to src/a.py"), after)), [
    "   ⎿  Updated src/a.py with 1 addition and 1 removal",
    "      1   def f():",
    "      2 -     return 1",
    "      2 +     return 2",
  ].join("\n"));
  // A new file, or a resumed session (no snapshot): the new content as a preview.
  const content = Array.from({ length: 14 }, (_, i) => `const v${i} = ${i};`).join("\n");
  const fresh = context({ args: { path: "src/new.ts", content }, executionStarted: false });
  r.write.renderCall(fresh.args, theme, fresh);
  assert.equal(fresh.state.piRenderWrite.previous, null);
  const preview = text(resultRows(r.write, textResult("ok"), { ...fresh, executionStarted: true })).split("\n");
  assert.equal(preview[0], "   ⎿  Wrote 14 lines to src/new.ts");
  assert.equal(preview[1], "       1  const v0 = 0;");
  assert.equal(preview.length, 1 + VIEW_LIMITS.preview + 1);
  assert.equal(preview.at(-1), "      … +4 lines (ctrl+o to expand)");
  const resumed = context({ args: { path: "src/a.py", content: "x\n" } });
  assert.equal(text(resultRows(r.write, textResult("ok"), resumed)), "   ⎿  Wrote 1 line to src/a.py\n      1  x");
  assert.equal(resumed.state.piRenderWrite, undefined, "a resumed call must not read the file");
  const same = context({ args: { path: "same.txt", content: "same\n" }, executionStarted: false });
  r.write.renderCall(same.args, theme, same);
  assert.equal(text(resultRows(r.write, textResult("ok"), { ...same, executionStarted: true })), "   ⎿  Wrote same.txt (unchanged)");
}

// ---- grep, find, ls ------------------------------------------------------------------------------------
{
  const { r } = setup();
  const grepArgs = { pattern: "foo", path: "/repo/src", glob: "*.ts" };
  assert.equal(callRow(r.grep, grepArgs), " ⏺ Search(pattern: \"foo\", path: \"src\", glob: \"*.ts\")");
  const ctx = context({ args: grepArgs });
  const grep = textResult("a.ts:1: foo()\na.ts-2- bar\nb.ts:7: foo\n\n[100 matches limit reached. Use limit=200 for more, or refine pattern]");
  assert.equal(text(resultRows(r.grep, grep, ctx)),
    "   ⎿  Found 2 matches in 2 files (ctrl+o to expand)\n      100 matches limit reached. Use limit=200 for more, or\n      refine pattern");
  const expanded = lines(resultRows(r.grep, grep, ctx, true));
  assert.deepEqual(expanded.slice(1, 4).map((line) => strip(line).trimEnd()), ["      a.ts:1: foo()", "      a.ts-2- bar", "      b.ts:7: foo"]);
  assert.ok(coloured(expanded[1], "accent", "a.ts"));
  assert.equal(text(resultRows(r.grep, textResult("No matches found"), ctx)), "   ⎿  No matches found");
  assert.equal(callRow(r.find, { pattern: "**/*.md" }), " ⏺ Find(pattern: \"**/*.md\")");
  assert.equal(text(resultRows(r.find, textResult("a.md\nb/c.md"), ctx)), "   ⎿  Found 2 files (ctrl+o to expand)");
  assert.equal(text(resultRows(r.find, textResult("No files found matching pattern"), ctx)), "   ⎿  No files found matching pattern");
  assert.equal(callRow(r.ls, {}), " ⏺ List(.)");
  assert.equal(text(resultRows(r.ls, textResult("src/\nREADME.md"), ctx, true)), "   ⎿  Listed 2 paths\n      src/\n      README.md");
  assert.equal(text(resultRows(r.ls, textResult("(empty directory)"), ctx)), "   ⎿  (empty directory)");
}

// ---- generic, MCP and the resolver ---------------------------------------------------------------------
{
  const { renderers } = setup();
  const own = { renderCall: () => ({ render: () => ["own"], invalidate() {} }) };
  for (const name of ["read", "bash", "powershell", "edit", "write", "grep", "find", "ls"]) {
    assert.equal(renderers.resolve(name, () => own), renderers.builtIns[name], name);
  }
  assert.equal(renderers.resolve("custom", () => own), own, "a tool that draws itself keeps its renderer");
  const mcp = renderers.resolve("mcp__docs__search", () => ({ execute() {} }));
  assert.equal(mcp.renderShell, "self");
  // Pi's MCP extension has a generic renderer of its own; MCP rows are ours all the same.
  assert.equal(renderers.resolve("mcp__docs__search", () => own), mcp);
  assert.equal(renderers.resolve("mcp__docs__search", () => undefined), mcp);
  const ctx = context({ args: { query: "rex", limit: 3 } });
  assert.equal(callRow(mcp, ctx.args, ctx), " ⏺ docs - search (MCP)(query: \"rex\", limit: 3)");
  assert.equal(text(resultRows(mcp, textResult("one\ntwo\nthree\nfour\nfive"), ctx)),
    "   ⎿  one\n      two\n      three\n      four\n      … +1 line (ctrl+o to expand)");
  assert.ok(coloured(lines(resultRows(mcp, textResult("boom"), { ...ctx, isError: true }))[0], "error", "boom"));
  // Bullet: muted while pending, success when done, error on failure.
  const pending = lines(mcp.renderCall({}, theme, context({ isPartial: true })))[0];
  assert.ok(coloured(pending, "muted", "⏺"));
  assert.ok(coloured(lines(mcp.renderCall({}, theme, context()))[0], "success", "⏺"));
  assert.ok(coloured(lines(mcp.renderCall({}, theme, context({ isError: true })))[0], "error", "⏺"));
  // Wide characters and narrow terminals.
  const wide = lines(mcp.renderCall({ q: "日本語のテキスト".repeat(10) }, theme, context()), 30);
  assert.ok(wide.every((line) => visibleWidth(line) <= 30));
  assert.deepEqual(mcp.renderCall({}, theme, context()).render(0), []);
  // Unknown theme tokens (an older Pi) fall back to the default colour instead of failing the row.
  const oldTheme = { ...theme, getFgAnsi: (token) => { if (token.startsWith("syntax")) throw new Error("unknown"); return fgCode(token); } };
  assert.ok(mcp.renderCall({}, oldTheme, context()).render(40).length === 1);
}

// ---- diff model ----------------------------------------------------------------------------------------
{
  const d = lineDiff("a\nb\nc\nd\ne\nf\ng\nh\ni\nj\n", "a\nb\nc\nd\nE\nf\ng\nh\ni\nj\nk\n");
  assert.deepEqual(d.map((line) => `${line.kind[0]}${line.num}`), ["c2", "c3", "c4", "r5", "a5", "c6", "c7", "c8", "c9", "c10", "a11"]);
  assert.equal(lineDiff("x\n".repeat(6000), "y\n".repeat(6000)), undefined, "a diff beyond the caps falls back to the preview");
  assert.deepEqual(wordRanges("const b = 2;", "const b = 3;"), { before: [10, 11], after: [10, 11] });
  assert.equal(wordRanges("abc", "xyz"), undefined);
  const parsed = parsePiDiff(" 9 a\n-10 b\n+10 c\n    ...");
  assert.deepEqual(parsed.map((line) => [line.kind, line.num]), [["context", 9], ["remove", 10], ["add", 10], ["gap", undefined]]);
  assert.equal(sanitize("a\tb\r\n\x1b[1mc\x00"), "a   b\nc");
}

// ---- highlighter ---------------------------------------------------------------------------------------
{
  const cases = [["src/a.ts", "typescript"], ["x.tsx", "tsx"], ["x.mjs", "javascript"], ["x.jsx", "jsx"], ["x.py", "python"],
    ["x.sh", "shellscript"], [".zshrc", "shellscript"], ["x.json", "json"], ["tsconfig.json", "jsonc"], ["x.yml", "yaml"],
    ["x.toml", "toml"], ["Cargo.lock", "toml"], ["README.md", "markdown"], ["x.go", "go"], ["x.rs", "rust"], ["x.lua", "lua"],
    ["x.sql", "sql"], ["x.html", "html"], ["x.css", "css"], ["Dockerfile", "dockerfile"], ["Dockerfile.dev", "dockerfile"],
    ["x.patch", "diff"], ["x.unknown", undefined]];
  for (const [file, lang] of cases) assert.equal(languageFor(file), lang, file);
  assert.equal(languageFor("bin/tool", "#!/usr/bin/env python3"), "python");
  assert.equal(languageFor("bin/tool", "#!/bin/bash"), "shellscript");
  assert.equal(languageFor("bin/tool", "#!/usr/bin/env node"), "javascript");
  assert.equal(languageFor(undefined, "plain"), undefined);
  for (const lang of new Set(cases.map(([, lang]) => lang).filter(Boolean))) assert.ok(GRAMMARS[lang], `no grammar for ${lang}`);

  // Per language: the stub core receives the language and the JS engine is created forgiving, with no WASM.
  const calls = [];
  const engines = [];
  const core = stubCore({ calls });
  const h = new Highlighter({ grammars: stubGrammars, loadCore: async () => {
    const api = await core();
    return { ...api, createJavaScriptRegexEngine: (options) => { engines.push(options); return {}; } };
  } });
  for (const lang of Object.keys(GRAMMARS)) {
    const tokens = await h.highlight(["const x = 1; // c"], lang);
    assert.ok(tokens?.[0].some((token) => ROLES[token.role] === "syntaxKeyword"), lang);
  }
  assert.deepEqual(new Set(calls.map((call) => call.lang)), new Set(Object.keys(GRAMMARS)));
  assert.ok(calls.every((call) => call.theme === "pi-render" && call.tokenizeMaxLineLength === LIMITS.maxLineLength));
  assert.deepEqual(engines, [{ forgiving: true }]);

  // 5,000 lines: the render returns at once (plain), slices stay short, the first 2,000 lines get tokens.
  // At 0.1 ms a line, one unsliced pass over 2,000 lines would take 200 ms, so the bound below proves slicing
  // while leaving room for a loaded machine.
  const slow = setup({ core: { lineCostMs: 0.1 } });
  const content = Array.from({ length: 5000 }, (_, i) => `const v${i} = ${i}; // ${i}`).join("\n");
  const ctx = context({ args: { path: "/repo/big.ts" } });
  const started = performance.now();
  const first = lines(resultRows(slow.r.read, textResult(content), ctx, true), 80);
  const took = performance.now() - started;
  assert.ok(took < 1500, `the first render took ${took} ms`);
  assert.equal(first.length, 1 + VIEW_LIMITS.expanded + 1);
  assert.ok(!coloured(first[1], "syntaxKeyword", "const"), "the first render must not wait for highlighting");
  await idle(slow.highlighter);
  assert.ok(slow.highlighter.longestSliceMs < 100, `a slice took ${slow.highlighter.longestSliceMs} ms`);
  const ready = lines(resultRows(slow.r.read, textResult(content), ctx, true), 80);
  assert.ok(coloured(ready[1], "syntaxKeyword", "const") && coloured(ready[2000], "syntaxKeyword", "const"));
  const block = content.split("\n");
  const tokens = await slow.highlighter.highlight(block, "typescript");
  assert.equal(tokens.length, LIMITS.maxLines, "lines past the cap stay plain");
  // Beyond the character cap a block is never tokenized, and highlight() still settles.
  assert.equal(await slow.highlighter.highlight(Array.from({ length: 300 }, () => "x".repeat(LIMITS.maxChars / 200)), "typescript"), undefined);

  // Without Shiki (no node_modules) everything stays plain and nothing throws.
  const missing = new Highlighter({ grammars: stubGrammars, loadCore: () => import("@shikijs/primitive-not-installed") });
  assert.equal(await missing.highlight(["const a = 1;"], "typescript"), undefined);
  assert.match(missing.unavailable, /Cannot find package|not found/i);
  const noShiki = createRenderers({ tui, highlighter: missing, home: "/home/u" }).builtIns;
  assert.equal(text(resultRows(noShiki.read, textResult("const a = 1;"), context({ args: { path: "a.ts" } }), true)), "   ⎿  Read 1 line\n      1  const a = 1;");
}

// ---- review regressions --------------------------------------------------------------------------------

// Finding 1: Pi passes one theme Proxy for the whole session and swaps the theme behind it (/theme, a watched
// theme file, the terminal's colours): rows must follow the current theme, never one cached on the Proxy.
{
  const { r, highlighter } = setup();
  const other = {
    ...theme,
    getFgAnsi: (token) => `\x1b[38;2;1;2;${TOKENS.indexOf(token)}m`,
    getBgAnsi: (token) => ({ toolSuccessBg: "\x1b[48;5;10m", toolErrorBg: "\x1b[48;5;9m" })[token] ?? "\x1b[49m",
    colors: { ...theme.colors },
  };
  let backing = theme;
  const proxy = new Proxy({}, { get: (_target, prop) => backing[prop] });
  const args = { path: "src/a.ts" };
  const ctx = context({ args });
  const call = () => r.read.renderCall(args, proxy, ctx).render(60)[0];
  assert.ok(call().includes(fgCode("toolTitle")));
  const kept = r.read.renderCall(args, proxy, ctx);
  kept.render(60);
  backing = other;
  assert.ok(call().includes(other.getFgAnsi("toolTitle")), "the title must take the new theme's colour");
  kept.invalidate();
  assert.ok(kept.render(60)[0].includes(other.getFgAnsi("toolTitle")), "an invalidated row must take the new theme's colour");
  const diff = { ...textResult("ok"), details: { diff: "-1 const b = 2;\n+1 const b = 3;" } };
  backing = theme;
  const before = r.edit.renderResult(diff, { expanded: false, isPartial: false }, proxy, ctx).render(60);
  assert.ok(before[1].includes(BG.toolErrorBg) && before[2].includes(BG.toolSuccessBg));
  backing = other;
  const after = r.edit.renderResult(diff, { expanded: false, isPartial: false }, proxy, ctx).render(60);
  assert.ok(after[1].includes("\x1b[48;5;9m") && after[2].includes("\x1b[48;5;10m"), `diff backgrounds kept the old theme: ${JSON.stringify(after)}`);
  // The terminal's colours arriving later: same theme, new colors, default tool backgrounds (a mix follows them).
  const mixes = [];
  const follow = createRenderers({ tui: { ...tui, backgroundAnsi: (color) => { mixes.push(color.mix[0]); return "\x1b[48;5;3m"; } }, highlighter, home: "/home/u" }).builtIns;
  backing = { ...theme, getBgAnsi: () => "\x1b[49m", colors: { ...theme.colors, toolSuccessBg: "early" } };
  follow.edit.renderResult(diff, { expanded: false, isPartial: false }, proxy, ctx);
  backing = { ...backing, colors: { ...theme.colors, toolSuccessBg: "late" } };
  follow.edit.renderResult(diff, { expanded: false, isPartial: false }, proxy, ctx);
  assert.ok(mixes.includes("early") && mixes.includes("late"), JSON.stringify(mixes));
}

// Finding 2: single-line fields never carry a line break or a raw escape into a rendered line.
{
  const { r, renderers } = setup();
  assert.equal(sanitizeInline("a\r\nb\x1b[31mc\x1b[0m\td"), "a bc   d");
  assert.equal(callRow(r.grep, { pattern: "foo\nbar" }), " ⏺ Search(pattern: \"foo bar\")");
  assert.equal(callRow(r.grep, { pattern: "x", path: "a\nb", glob: "*\n.ts" }), " ⏺ Search(pattern: \"x\", path: \"a b\", glob: \"* .ts\")");
  assert.equal(callRow(r.read, { path: "dir/file\nname.ts" }), " ⏺ Read(dir/file name.ts)");
  assert.equal(callRow(r.edit, { path: "a\x1b[2J\nb.ts" }), " ⏺ Update(a b.ts)");
  const mcp = renderers.resolve("mcp__s\x1b[31m__t\nx", () => undefined);
  const hostile = lines(mcp.renderCall({ "\x1b[31mbad\x1b[0m": "ok", "k\ney": "v\nw" }, theme, context()), 100);
  assert.equal(hostile.length, 1);
  assert.equal(strip(hostile[0]).trimEnd(), " ⏺ s - t x (MCP)(bad: \"ok\", k ey: \"v\\nw\")");
  assert.equal(text(renderers.generic("custom").renderCall(["a\nb", "\x1b[1mc"], theme, context())), " ⏺ custom([\"a\\nb\",\"\\u001b[1mc\"])");
  assert.equal(text(renderers.generic("custom").renderCall("one\ntwo\x1b]0;t\x07", theme, context())), " ⏺ custom(\"one\\ntwo\\u001b]0;t\\u0007\")");
  const ctx = context({ args: { command: "x" } });
  assert.equal(text(resultRows(r.bash, { ...textResult("out"), details: { fullOutputError: "EACCES\n\x1b[31mred\x1b[0m" } }, ctx), 100),
    "   ⎿  out\n      Could not save the full output: EACCES red");
  assert.equal(text(resultRows(r.read, { content: [{ type: "image", mimeType: "image/png\n\x1b[2J" }], details: { imageUnsupportedByModel: "m\nx" } },
    context({ args: { path: "a.png" } })), 100), "   ⎿  Read image (image/png )\n      m x does not support images; it saw a placeholder instead");
  // Defence in depth in the layout: a row handed a line break or a control character still yields single lines.
  const view = new RowsView([{ prefix: [{ text: "> \n" }], body: [{ text: "a\nb\x1b[31mc\x07\td", fg: "toolOutput" }] }], 1, theme, tui);
  assert.deepEqual(view.render(40).map(strip), [" >  a bc   d"]);
  for (const width of WIDTHS) for (const line of view.render(width)) assert.ok(!line.includes("\n"));
}

// Finding 3: no oversized block is cached or hashed, cache keys are fixed-size, the job queue is bounded and the
// eviction loop always ends.
{
  const oversized = Array.from({ length: 300 }, () => "x".repeat(LIMITS.maxChars / 200));
  assert.equal(Highlighter.key(oversized, "typescript"), undefined);
  const key = Highlighter.key(["const a = 1;"], "typescript");
  assert.match(key, /^[0-9a-f]{64}$/);
  assert.notEqual(Highlighter.key(["const a = 1;"], "javascript"), key);
  assert.notEqual(Highlighter.key(["const a = 1;", ""], "typescript"), key);
  // Lines past maxLines are never tokenized, so they do not change the key either.
  const long = Array.from({ length: LIMITS.maxLines }, (_, i) => `l${i}`);
  assert.equal(Highlighter.key([...long, "a"], "typescript"), Highlighter.key([...long, "b"], "typescript"));
  const h = new Highlighter({ loadCore: stubCore(), grammars: stubGrammars });
  let called = 0;
  h.request(oversized, "typescript", () => called++);
  assert.equal(h.cache.size, 0, "an oversized block must not be cached");
  assert.equal(h.jobs.size + h.queue.length, 0);
  assert.equal(await h.highlight(oversized, "typescript"), undefined);
  await idle(h);
  assert.equal(called, 0);
  // Exact accounting: the entries' characters, also after an eviction by count.
  const savedEntries = LIMITS.cacheEntries;
  LIMITS.cacheEntries = 2;
  try {
    for (const block of [["aa"], ["bbbb"], ["cccccc"]]) await h.highlight(block, "typescript");
    assert.equal(h.cache.size, 2);
    assert.equal(h.cacheChars, 4 + 6);
    // A drifted counter on an emptied cache cannot spin the eviction loop.
    h.cache.clear();
    h.cacheChars = LIMITS.cacheChars * 10;
    h.remember("x", null, 0);
    assert.equal(h.cacheChars, 0);
  } finally {
    LIMITS.cacheEntries = savedEntries;
  }
  // A queue that never drains (slices never run) stays bounded; the oldest waiting blocks are dropped and their
  // highlight() promises settle as plain text.
  const stuck = new Highlighter({ loadCore: stubCore(), grammars: stubGrammars, defer: () => {} });
  stuck.request(["running"], "typescript", () => {});
  const dropped = stuck.highlight(["first waiting"], "typescript");
  const waiting = stuck.highlight(["second waiting"], "typescript");
  for (let i = 0; i < 200; i++) stuck.request([`block ${i}`], "typescript", () => {});
  assert.equal(stuck.queue.length, LIMITS.queuedJobs + 1);
  assert.equal(stuck.jobs.size, LIMITS.queuedJobs + 1);
  assert.equal(await dropped, undefined);
  assert.equal(await waiting, undefined);
  assert.ok(stuck.jobs.has(Highlighter.key(["block 199"], "typescript")), "the newest request must be kept");
}

// Finding 4: one huge line is cut per row and wrapped in linear time; collapsed output wraps to a few rows.
{
  const { r } = setup();
  const huge = `${"word ".repeat(40_000)}é end`;
  const ctx = context({ args: { command: "cat min.js" } });
  let started = performance.now();
  const collapsed = text(resultRows(r.bash, textResult(`${huge}\nsecond`), ctx), 80).split("\n");
  assert.equal(collapsed.length, VIEW_LIMITS.collapsedWrap + 1, collapsed.join("\n"));
  assert.ok(collapsed[VIEW_LIMITS.collapsedWrap - 1].endsWith("…"));
  assert.equal(collapsed.at(-1), "      second");
  const expanded = lines(resultRows(r.bash, textResult(huge), ctx, true), 80);
  const took = performance.now() - started;
  assert.ok(expanded.length <= Math.ceil(MAX_ROW_CHARS / 60) + 2, `${expanded.length} rows for one line`);
  assert.ok(strip(expanded.at(-1)).trimEnd().endsWith("…"));
  assert.ok(took < 1000, `a 200 KB line took ${took} ms`);
  // Wrapping cost grows linearly: a non-ASCII character at the end of a long ASCII line (cut at MAX_ROW_CHARS).
  const view = (n) => new RowsView([{ body: [{ text: `${"a".repeat(n)}日` }] }], 0, theme, tui);
  started = performance.now();
  for (let i = 0; i < 20; i++) view(MAX_ROW_CHARS - 2).render(12);
  assert.ok(performance.now() - started < 1000, "wrapping a long line must stay linear");
  assert.equal(view(30).render(12).map(strip).join("|"), "aaaaaaaaaaaa|aaaaaaaaaaaa|aaaaaa日");
  // A wrapped line never starts with the spaces at the break: a cut right on a space, or between segments.
  const words = (body) => new RowsView([{ body }], 0, theme, tui).render(5).map(strip);
  assert.deepEqual(words([{ text: "abcde fghij" }]), ["abcde", "fghij"]);
  assert.deepEqual(words([{ text: "abcde   fghij" }]), ["abcde", "fghij"]);
  assert.deepEqual(words([{ text: "abcde" }, { text: " fghij" }]), ["abcde", "fghij"]);
  assert.deepEqual(words([{ text: "ab cd ef gh" }]).map((line) => line.trimEnd()), ["ab cd", "ef gh"]);
  assert.ok(words([{ text: "  indented" }])[0].startsWith("  "), "a line's own indentation stays");
}

// Finding 5: malformed arguments and results never throw.
{
  const { r, renderers } = setup();
  const ctx = context({ args: { path: "a.ts" } });
  for (const renderer of [...Object.values(r), renderers.generic("custom")]) {
    for (const res of [undefined, null, {}, { content: "x" }, { content: [null, 1, { type: "text" }, { type: "image" }] }, { content: [], details: 5 }]) {
      for (const expanded of [false, true]) lines(renderer.renderResult(res, { expanded, isPartial: false }, theme, { ...ctx, expanded }));
      lines(renderer.renderResult(res, { expanded: false, isPartial: false }, theme, { ...ctx, isError: true }));
    }
  }
  assert.equal(text(resultRows(r.bash, { content: [null] }, ctx)), "   ⎿  (No output)");
  assert.equal(text(resultRows(renderers.generic("custom"), { content: [null, { type: "image" }] }, ctx)), "   ⎿  [1 image: image]");
  const cyclic = { name: "c" };
  cyclic.self = cyclic;
  assert.equal(text(renderers.generic("custom").renderCall({ cyclic, big: 10n }, theme, context()), 100), " ⏺ custom(cyclic: [object Object], big: 10)");
  const large = renderers.generic("custom").renderCall({ q: "x".repeat(1_000_000), more: Array.from({ length: 10_000 }, (_, i) => i) }, theme, context({ expanded: true }));
  assert.ok(lines(large, 100).length <= 20);
  const numbered = (offset) => text(resultRows(r.read, textResult("x\ny"), context({ args: { path: "a.txt", offset } }), true)).split("\n")[1];
  assert.equal(numbered(Infinity), "      1  x");
  assert.equal(numbered(1.5), "      1  x");
  assert.equal(numbered(7), "      7  x");
}

// Finding 6: no redraw for a block that stays plain, and no background work for a render that cannot redraw
// (Pi's HTML export passes a no-op invalidate); a block already highlighted is still used there.
{
  const failing = { ...stubGrammars, typescript: async () => { throw new Error("grammar failed"); } };
  const h = new Highlighter({ loadCore: stubCore(), grammars: failing });
  let redraws = 0;
  h.request(["const a = 1;"], "typescript", () => redraws++);
  await idle(h);
  assert.equal(redraws, 0, "a failed block must not redraw its row");
  assert.equal(await h.highlight(["const b = 1;"], "typescript"), undefined);
  const { r, highlighter } = setup();
  const args = { path: "a.ts" };
  const result = textResult("const a = 1;");
  const exported = { ...context({ args }), invalidate: () => { } };
  lines(resultRows(r.read, result, exported, true));
  assert.equal(highlighter.jobs.size + highlighter.queue.length, 0, "an export render must not start highlighting");
  const live = context({ args });
  lines(resultRows(r.read, result, live, true));
  await idle(highlighter);
  assert.equal(live.invalidations, 1);
  assert.ok(coloured(lines(resultRows(r.read, result, exported, true))[1], "syntaxKeyword", "const"));
}

// ---- prompt and footer ---------------------------------------------------------------------------------
{
  const { decoratePrompt, createPromptEditor, clampPadding, MIN_PADDING_X, footerLines, sessionTotals, formatTokens, formatCwd, orderedStatuses, createFooter } = chrome;
  const MARKER = "\x1b_pi:c\x07";
  // ANSI-aware truncation shaped like pi-tui's truncateToWidth (the stub module's is not).
  const ansiTruncate = (text, width, ellipsis = "...") => {
    if (visibleWidth(text) <= width) return text;
    const room = width - visibleWidth(ellipsis);
    if (room <= 0) return strip(ellipsis).slice(0, Math.max(0, width));
    let out = "", used = 0;
    for (const [part] of text.matchAll(/\x1b\[[0-9;]*m|[\s\S]/gu)) {
      if (part.startsWith("\x1b")) { out += part; continue; }
      if (used + visibleWidth(part) > room) break;
      out += part; used += visibleWidth(part);
    }
    return `${out}\x1b[0m${ellipsis}\x1b[0m`;
  };
  const accent = (glyph) => `${fgCode("accent")}${glyph}\x1b[39m`;
  const cells = (line) => visibleWidth(line.replace(MARKER, ""));
  const fill = (line, width) => line + " ".repeat(Math.max(0, width - cells(line)));
  const editorRows = (rows, width = 30, pad = 2) => ["─".repeat(width), ...rows.map((row) => fill(`${" ".repeat(pad)}${row}`, width)), "─".repeat(width)];
  const prompt = (lines, opts = {}) => decoratePrompt(lines, { width: 30, paddingX: 2, hiddenAbove: 0, colour: accent, ...opts });
  // Empty prompt with the cursor marker: the glyph takes the padding, the marker and width stay put.
  const empty = editorRows([`${MARKER} `]);
  const shown = prompt(empty);
  assert.equal(shown[1], `${accent("❯")} ${MARKER} ${" ".repeat(27)}`);
  assert.equal(cells(shown[1]), 30);
  assert.equal(shown[1].indexOf(MARKER), `${accent("❯")} `.length, "the cursor marker keeps its column");
  // Single and multi-line text: only the first row gets the glyph; continuation rows keep their spaces.
  const multi = prompt(editorRows(["first", "second", "third"]));
  assert.equal(strip(multi[1]).slice(0, 7), "❯ first");
  assert.equal(multi[2], editorRows(["first", "second", "third"])[2]);
  assert.ok(multi[3].startsWith("  third"));
  assert.ok(multi.every((line) => visibleWidth(line) === 30));
  assert.ok(multi[1].endsWith(editorRows(["first"])[1].slice(2)), "the text keeps its columns");
  // Scrolled: rows are hidden above, the first visible row is not the prompt's.
  assert.deepEqual(prompt(editorRows(["row 24", "row 25"]), { hiddenAbove: 24 }), editorRows(["row 24", "row 25"]));
  // Too little padding (a tiny pane narrows it) or an unexpected shape: unchanged.
  assert.deepEqual(prompt(editorRows(["x"], 4, 1), { width: 4 }), editorRows(["x"], 4, 1));
  assert.deepEqual(prompt(["─"], {}), ["─"]);
  assert.deepEqual(prompt(["─", "xy", "─"]), ["─", "xy", "─"]);
  assert.equal(MIN_PADDING_X, 2);
  assert.deepEqual([0, 1, 1.9, 2, 3, Number.NaN].map(clampPadding), [2, 2, 2, 2, 3, 2]);
  // The editor subclass: padding clamped at construction and on setPaddingX, scroll read from the top border.
  class FakeEditor {
    constructor(tui, theme, keybindings, options = {}) { this.paddingX = options.paddingX ?? 0; this.scrollOffset = 0; this.rows = [""]; }
    getPaddingX() { return this.paddingX; }
    setPaddingX(padding) { this.paddingX = padding; }
    renderTopBorder(width, hidden) { return hidden ? "↑".padEnd(width, "─") : "─".repeat(width); }
    render(width) { return [this.renderTopBorder(width, this.scrollOffset), ...this.rows.slice(this.scrollOffset).map((row) => `${" ".repeat(this.paddingX)}${row}`.padEnd(width)), "─".repeat(width)]; }
  }
  const Prompted = createPromptEditor(FakeEditor, () => accent);
  for (const paddingX of [undefined, 0, 1]) assert.equal(new Prompted({}, {}, {}, paddingX === undefined ? undefined : { paddingX }).getPaddingX(), 2);
  const ed = new Prompted({}, {}, {}, { paddingX: 3 });
  assert.equal(ed.getPaddingX(), 3);
  ed.setPaddingX(0);
  assert.equal(ed.getPaddingX(), 2, "editorPaddingX below 2 is raised to 2");
  ed.rows = ["a", "b"];
  assert.equal(strip(ed.render(20)[1]), "❯ a".padEnd(20));
  ed.scrollOffset = 1;
  assert.equal(ed.render(20)[1], "  b".padEnd(20), "no prompt while scrolled");
  ed.scrollOffset = 0;
  assert.equal(strip(ed.render(20)[1]).slice(0, 2), "❯ ", "the prompt returns at the top");

  // Footer: formats as Pi's built-in footer does.
  assert.deepEqual([0, 999, 1200, 9999, 10000, 92000, 999999, 1000000, 12_500_000].map(formatTokens), ["0", "999", "1.2k", "10.0k", "10k", "92k", "1000k", "1.0M", "13M"]);
  assert.equal(formatCwd("/home/u/src/x", "/home/u"), "~/src/x");
  assert.equal(formatCwd("/home/u", "/home/u"), "~");
  assert.equal(formatCwd("/home/user2/x", "/home/u"), "/home/user2/x");
  assert.equal(formatCwd("/opt/x", undefined), "/opt/x");
  assert.deepEqual(orderedStatuses(new Map([["zeta", "z\nlast"], ["loomatic-core", "2 waits"], ["blank", "  "]])), ["2 waits", "z last"]);
  const usage = (input, output, cacheRead, cacheWrite, cost) => ({ input, output, cacheRead, cacheWrite, cost: { total: cost } });
  const entries = [
    { type: "message", message: { role: "user", content: "hi" } },
    { type: "message", message: { role: "assistant", usage: usage(1000, 4000, 90000, 0, 0.1) } },
    { type: "message", message: { role: "toolResult", usage: usage(200, 800, 2000, 0, 0.03) } },
    { type: "message", message: { role: "toolResult" } },
    { type: "usage", usage: usage(0, 0, 0, 500, 0.01) },
    { type: "compaction", usage: usage(0, 0, 0, 0, 0) },
    { type: "branch_summary" },
  ];
  assert.deepEqual(sessionTotals(entries), { input: 1200, output: 4800, cacheRead: 92000, cacheWrite: 500, cost: 0.1 + 0.03 + 0.01 });
  assert.deepEqual(sessionTotals([]), { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, cost: 0 });
  const helpers = { visibleWidth, truncateToWidth: ansiTruncate };
  const model = { provider: "local-provider", id: "gemini-4-neon", reasoning: true, contextWindow: 1_000_000 };
  const base = { cwd: "~/Sources/whirmill/loomatic", branch: "main", statuses: ["2 waits"], working: true, subscription: false, thinking: "high", providerCount: 3, model,
    totals: { input: 1200, output: 4800, cacheRead: 92000, cacheWrite: 0, cost: 0.14 }, context: { percent: 12, contextWindow: 1_000_000 } };
  const two = footerLines(base, 80, theme, helpers);
  allRendered.push(...two);
  assert.equal(two.length, 2);
  assert.equal(strip(two[0]), "~/Sources/whirmill/loomatic (main) · 2 waits · esc to interrupt");
  assert.equal(strip(two[1]), `↑1.2k ↓4.8k R92k $0.140 12.0%/1.0M${" ".repeat(80 - 34 - 35)}local-provider/gemini-4-neon · high`);
  assert.equal(visibleWidth(two[1]), 80);
  // Idle, a cache write, a session name, and a single provider (no provider prefix).
  const idle = footerLines({ ...base, working: false, sessionName: "fix\nbug", totals: { ...base.totals, cacheWrite: 500 }, providerCount: 1 }, 80, theme, helpers);
  assert.equal(strip(idle[0]), "~/Sources/whirmill/loomatic (main) • fix bug · 2 waits");
  assert.ok(strip(idle[1]).startsWith("↑1.2k ↓4.8k R92k W500 $0.140 12.0%/1.0M"));
  assert.ok(strip(idle[1]).endsWith(" gemini-4-neon · high"));
  // Thinking off, a model without reasoning, no model, a subscription.
  assert.ok(strip(footerLines({ ...base, thinking: "off" }, 80, theme, helpers)[1]).endsWith("gemini-4-neon · thinking off"));
  assert.ok(strip(footerLines({ ...base, model: { ...model, reasoning: false } }, 80, theme, helpers)[1]).endsWith(" local-provider/gemini-4-neon"));
  assert.ok(strip(footerLines({ ...base, model: undefined, context: undefined }, 80, theme, helpers)[1]).endsWith(" no-model"));
  assert.ok(strip(footerLines({ ...base, subscription: true, totals: { ...base.totals, cost: 0 } }, 80, theme, helpers)[1]).includes(" $0.000 (sub) "));
  // An empty session: no token counts, context from the model's window, unknown after compaction.
  const fresh = { ...base, branch: null, statuses: [], working: false, totals: sessionTotals([]) };
  assert.equal(strip(footerLines({ ...fresh, context: undefined }, 80, theme, helpers)[1]).split(/ {2,}/)[0], "0.0%/1.0M");
  assert.equal(strip(footerLines({ ...fresh, context: { percent: null, contextWindow: 200000 } }, 80, theme, helpers)[1]).split(/ {2,}/)[0], "?/200k");
  assert.equal(strip(footerLines({ ...fresh, model: undefined, context: undefined }, 80, theme, helpers)[1]).trim(), "no-model");
  assert.equal(strip(footerLines(fresh, 80, theme, helpers)[0]), "~/Sources/whirmill/loomatic");
  // Context colour as in the built-in footer.
  assert.ok(coloured(footerLines({ ...base, context: { percent: 75, contextWindow: 1e6 } }, 80, theme, helpers)[1], "warning", "75.0%"));
  assert.ok(coloured(footerLines({ ...base, context: { percent: 95, contextWindow: 1e6 } }, 80, theme, helpers)[1], "error", "95.0%"));
  // Footer colours: one theme token per element, separators dim, statuses as their extension styled them.
  const { FOOTER_TOKENS, THINKING_TOKENS, thinkingColour } = chrome;
  assert.deepEqual(FOOTER_TOKENS, { cwd: "accent", branch: "success", sessionName: "muted", status: "muted", interrupt: "warning", metrics: "muted", model: "text", separator: "dim" });
  const named = footerLines({ ...base, sessionName: "fix bug", statuses: [`${fgCode("toolTitle")}2 waits\x1b[39m`, "rex ok"] }, 90, theme, helpers);
  assert.ok(named[0].startsWith(`${fgCode("accent")}~/Sources/whirmill/loomatic\x1b[39m ${fgCode("success")}(main)\x1b[39m`), JSON.stringify(named[0]));
  assert.ok(named[0].includes(` ${fgCode("dim")}•\x1b[39m ${fgCode("muted")}fix bug\x1b[39m`));
  assert.ok(named[0].endsWith(`${fgCode("dim")} · \x1b[39m${fgCode("toolTitle")}2 waits\x1b[39m${fgCode("dim")} · \x1b[39m${fgCode("muted")}rex ok\x1b[39m${fgCode("dim")} · \x1b[39m${fgCode("warning")}esc to interrupt\x1b[39m`), JSON.stringify(named[0]));
  assert.ok(two[1].startsWith(`${fgCode("muted")}↑1.2k ↓4.8k R92k $0.140\x1b[39m ${fgCode("muted")}12.0%/1.0M\x1b[39m`), JSON.stringify(two[1]));
  assert.ok(two[1].endsWith(`${fgCode("text")}local-provider/gemini-4-neon\x1b[39m${fgCode("dim")} · \x1b[39m${fgCode("thinkingHigh")}high\x1b[39m`), JSON.stringify(two[1]));
  // Thinking text takes the border's colour: Pi's Theme.getThinkingBorderColor (mirrored here as Pi 1.9.0
  // maps it), or the same tokens on a theme without that method. Unknown levels fall back to thinkingOff.
  const piBorder = { off: "thinkingOff", minimal: "thinkingMinimal", low: "thinkingLow", medium: "thinkingMedium", high: "thinkingHigh", xhigh: "thinkingXhigh", max: "thinkingMax" };
  const piTheme = { ...theme, getThinkingBorderColor(level) { const token = piBorder[level] ?? "thinkingOff"; return (text) => this.fg(token, text); } };
  assert.deepEqual(THINKING_TOKENS, piBorder);
  for (const [level, token] of [...Object.entries(piBorder), ["bogus", "thinkingOff"], ["", "thinkingOff"]]) {
    assert.equal(thinkingColour(piTheme, level)("x"), piTheme.getThinkingBorderColor(level || "off")("x"), level);
    assert.equal(thinkingColour(theme, level)("x"), theme.fg(token, "x"), level);
    if (!level || level === "bogus") continue;
    const label = level === "off" ? "thinking off" : level;
    for (const t of [theme, piTheme]) assert.ok(footerLines({ ...base, thinking: level }, 80, t, helpers)[1].endsWith(`${fgCode("dim")} · \x1b[39m${fgCode(token)}${label}\x1b[39m`), `${level}: ${JSON.stringify(footerLines({ ...base, thinking: level }, 80, t, helpers)[1])}`);
  }
  const asked = [];
  const marked = { ...theme, getThinkingBorderColor: (level) => { asked.push(level); return (text) => `\x1b[38;5;222m${text}\x1b[39m`; } };
  assert.ok(footerLines({ ...base, thinking: "xhigh" }, 80, marked, helpers)[1].endsWith("\x1b[38;5;222mxhigh\x1b[39m"), "the theme's own border mapping wins");
  assert.deepEqual(asked, ["xhigh"]);
  // The managed themes (dotfiles/pi/.pi/agent/themes: merino-dark, the default, and claude-dark-teal) define every token
  // the footer and the thinking border use, and their accent (Merino Dark's blue, the teal) stays apart from the success green
  // the branch and diffs use.
  for (const [name, accent] of [["merino-dark", "#58A6FF"], ["claude-dark-teal", "#2DD4BF"]]) {
    const managedTheme = JSON.parse(readFileSync(path.join(root, `dotfiles/pi/.pi/agent/themes/${name}.json`), "utf8"));
    for (const token of [...Object.values(FOOTER_TOKENS), ...Object.values(THINKING_TOKENS), "error", "warning", "accent"]) assert.ok(token in managedTheme.colors, `${name} ${token}`);
    const resolveVar = (value) => managedTheme.vars[value] ?? value;
    assert.equal(resolveVar(managedTheme.colors.accent), accent, name);
    assert.notEqual(resolveVar(managedTheme.colors.accent), resolveVar(managedTheme.colors.success), name);
    assert.notEqual(resolveVar(managedTheme.colors.accent), resolveVar(managedTheme.colors.toolDiffAdded), name);
  }
  // A right side cut short keeps each part's colour and the plain-text width.
  const cut = footerLines(base, 34 + 2 + 18, theme, helpers)[1];
  assert.equal(strip(cut), `↑1.2k ↓4.8k R92k $0.140 12.0%/1.0M  gemini-4-neon · hi`);
  assert.ok(cut.replaceAll("\x1b[0m", "").endsWith(`${fgCode("text")}gemini-4-neon\x1b[39m${fgCode("dim")} · \x1b[39m${fgCode("thinkingHigh")}hi\x1b[39m`), JSON.stringify(cut));
  // Narrow panes: neither line ever exceeds the width; the path gives way before the statuses.
  const long = { ...base, cwd: "~/Sources/whirmill/loomatic.feat-pi-cursor-prompt-footer/pi/.pi/agent", statuses: ["2 waits", "rex: ok"],
    totals: { input: 1_234_567, output: 45_678, cacheRead: 9_876_543, cacheWrite: 12_345, cost: 12.3456 }, context: { percent: 99.4, contextWindow: 1_000_000 } };
  for (const width of [0, 1, 10, 20, 40, 60, 80, 120]) {
    for (const data of [base, long, fresh, { ...long, working: false, sessionName: "a long session name" }]) {
      const out = footerLines(data, width, theme, helpers);
      allRendered.push(...out);
      for (const line of out) assert.ok(visibleWidth(line) <= width, `footer line of ${visibleWidth(line)} at width ${width}: ${JSON.stringify(strip(line))}`);
    }
  }
  const narrow = footerLines(long, 60, theme, helpers);
  assert.ok(strip(narrow[0]).endsWith(" · 2 waits · rex: ok · esc to interrupt"), strip(narrow[0]));
  assert.ok(strip(narrow[0]).startsWith("~/Sources") && strip(narrow[0]).includes("…"));
  assert.ok(strip(footerLines(base, 60, theme, helpers)[1]).endsWith(" gemini-4-neon · high"), "the provider goes first on a narrow pane");

  // The component: statuses, branch changes, totals cached per session, leaf and entry count.
  let branch = "main", branchListener, unsubscribed = 0, requests = 0, scans = 0;
  const sessionEntries = [...entries];
  const ctx = {
    cwd: "/ignored", model, modelRegistry: { isUsingOAuth: () => false },
    sessionManager: { getCwd: () => "/home/u/src/loomatic", getEntryCount: () => sessionEntries.length, getEntries: () => { scans++; return sessionEntries; }, getSessionId: () => "s1", getLeafId: () => `leaf${sessionEntries.length}`, getSessionName: () => undefined },
    getContextUsage: () => { contextCalls++; return { tokens: 120000, contextWindow: 1_000_000, percent: 12 }; },
  };
  let contextCalls = 0;
  const statuses = new Map([["loomatic-core", "2 waits"]]);
  let working = false;
  const component = createFooter({
    ctx, theme, helpers, home: "/home/u", isWorking: () => working, thinkingLevel: () => "high", requestRender: () => requests++,
    footerData: { getGitBranch: () => branch, getExtensionStatuses: () => statuses, getAvailableProviderCount: () => 2, onBranchChange: (cb) => { branchListener = cb; return () => unsubscribed++; } },
  });
  assert.deepEqual(component.render(80).map(strip).map((line) => line.trimEnd()), [
    "~/src/loomatic (main) · 2 waits",
    `↑1.2k ↓4.8k R92k W500 $0.140 12.0%/1.0M${" ".repeat(80 - 39 - 35)}local-provider/gemini-4-neon · high`,
  ]);
  branch = "feature"; branchListener();
  assert.equal(requests, 1, "a branch change redraws");
  statuses.set("rex-status", "rex ok"); working = true;
  assert.equal(strip(component.render(80)[0]), "~/src/loomatic (feature) · 2 waits · rex ok · esc to interrupt");
  assert.equal(scans, 1, "unchanged session reuses cached totals without copying entries");
  assert.equal(contextCalls, 1, "unchanged session reuses cached context usage");
  sessionEntries.push({ type: "message", message: { role: "assistant", usage: usage(800, 200, 0, 0, 0.02) } });
  assert.ok(strip(component.render(80)[1]).startsWith("↑2.0k ↓5.0k"));
  assert.equal(scans, 2, "entry count change rescans session");
  assert.equal(contextCalls, 2, "entry count change refreshes context usage");
  component.dispose();
  assert.equal(unsubscribed, 1);
  // A context that throws (a stale ctx or an unknown model) never breaks the footer.
  const broken = createFooter({ ctx: { ...ctx, model: undefined, getContextUsage: () => { throw new Error("stale"); } }, theme, helpers, isWorking: () => false, thinkingLevel: () => "off", requestRender() {},
    footerData: { getGitBranch: () => null, getExtensionStatuses: () => new Map(), getAvailableProviderCount: () => 0, onBranchChange: () => () => {} } });
  assert.deepEqual(broken.render(40).map(strip).map((line) => line.replace(/ {2,}/, " | ")), ["/home/u/src/loomatic", "↑2.0k ↓5.0k R92k W500 $0.160 | no-model"]);
}

// ---- agy's steps (#704) --------------------------------------------------------------------------------
{
  const { createAgyStepTransformer, parseAgyStep } = await import(`${pkg}/src/agy-steps.ts`);
  const { agyStep } = createRenderers({ tui, home: "/home/u" });
  const transform = createAgyStepTransformer({ draw: agyStep, theme: () => theme, cwd: () => "/work" });
  const run = (text, width = 80, isStreaming = false) => transform(text, { messageType: "assistant", isStreaming, availableWidth: width });
  // The rows of a card: each one code span, hard breaks between, a blank row last.
  const card = (text, width, streaming) => {
    const spans = run(text, width, streaming).split("  \n");
    assert.equal(spans.pop(), "`\u00a0`");
    return spans.map((span) => {
      const [, fence, row] = /^(`+) ?([^]*?) ?\1$/.exec(span);
      assert.ok(!row.includes(fence), "a row closes its own code span");
      assert.ok(visibleWidth(row) <= (width ?? 80), `too wide: ${strip(row)}`);
      allRendered.push(row);
      return row;
    });
  };
  const plain = (...args) => card(...args).map((row) => strip(row).trimEnd());

  // The texts pi-agy-acp writes (its test holds the same forms).
  assert.deepEqual(plain("› read: a.txt\n```text\nRead 3 lines\n```"), ["⏺ Read(a.txt)", "  ⎿  Read 3 lines"]);
  const edit = card("› edit: a.txt\n```diff\n 1 alpha\n-2 beta\n+2 delta\n```");
  assert.deepEqual(edit.map((row) => strip(row).trimEnd()),
    ["⏺ Update(a.txt)", "  ⎿  Updated a.txt with 1 addition and 1 removal", "     1   alpha", "     2 - beta", "     2 + delta"]);
  assert.ok(edit[3].includes("\x1b[48;5;1m") && edit[4].includes("\x1b[48;5;2m"), "diff rows keep their backgrounds");
  const failed = card("› execute: ls /x\n```text\nls: /x: No such file\n```\n› failed (exit code 1): execute: ls /x");
  assert.deepEqual(failed.map((row) => strip(row)), ["⏺ Bash(ls /x)", "  ⎿  ls: /x: No such file", "     Command exited with code 1"]);
  assert.ok(coloured(failed[0], "error", "⏺") && coloured(failed[2], "error", "Command exited"));
  assert.deepEqual(plain("› fetch: u\n› failed: fetch: u"), ["⏺ Fetch(u)", "  ⎿  Failed"]);
  assert.deepEqual(plain("› execute: sleep 9", 80, true), ["⏺ Bash(sleep 9)", "  ⎿  Running…"]);
  assert.deepEqual(plain("› execute: sleep 9"), ["⏺ Bash(sleep 9)", "  ⎿  (No result)"]);
  assert.ok(coloured(card("› search: x\n```text\nhit\n```")[0], "success", "⏺"));
  // What the text cut counts with what the card hides; a failed step shows its end.
  const ten = Array.from({ length: 10 }, (_, index) => `l${index + 1}`).join("\n");
  assert.deepEqual(plain(`› execute: x\n\`\`\`text\n${ten}\n… +30 lines\n\`\`\``).slice(1), ["  ⎿  l1", "     l2", "     l3", "     l4", "     … +36 lines"]);
  assert.deepEqual(plain(`› execute: x\n\`\`\`text\n… +30 lines\n${ten}\n\`\`\`\n› failed (exit code 2): execute: x`).slice(1),
    ["  ⎿  … +36 lines", "     l7", "     l8", "     l9", "     l10", "     Command exited with code 2"]);
  assert.equal(plain("› edit: a\n```diff\n+1 a\n… +9 lines\n```")[1], "  ⎿  Updated a", "no count from a cut diff");
  // Backticks in a row, and narrow panes.
  assert.equal(plain("› execute: echo `date`\n````text\n```\n````")[1], "  ⎿  ```");
  for (const width of [1, 7, 20]) card(`› execute: ${"long ".repeat(20)}\n\`\`\`text\n${"界".repeat(50)}\n\`\`\``, width);
  // A failed step's count is its first line (its end is kept): a last output line shaped like a count stays output.
  assert.deepEqual(plain(`› execute: x\n\`\`\`text\n… +30 lines\n${ten}\n… +2 lines\n\`\`\`\n› failed (exit code 2): execute: x`).slice(1),
    ["  ⎿  … +37 lines", "     l8", "     l9", "     l10", "     … +2 lines", "     Command exited with code 2"]);
  // Escapes in a spoofed step reach no row raw: only the renderer's own colours.
  for (const row of card("› execute: \x1b]52;c;aGk=\x07x\x1b[2J\n```text\n\x1bP+q\x1b\\y\x9b31m\x1b]8;;http://e\x07z\n```")) {
    assert.ok(!/\x1b(?!\[[0-9;]*m)|[\x80-\x9f]|[\x00-\x08\x0b-\x1a\x1c-\x1f]/.test(row), JSON.stringify(row));
  }
  // What pi-agy-acp writes is what this parses: its label and result, through this parser.
  {
    const steps = await import(`${path.join(root, "pi-packages/pi-agy-acp")}/steps.ts`);
    const diff = (before, after) => `-1 ${before}\n+1 ${after}`;
    const block = (update, result) => {
      const label = steps.stepLabel(update, "/work");
      return `› ${label}\n${steps.stepResult(label, result, diff) ?? ""}`;
    };
    const long = { kind: "execute", title: `${"a".repeat(199)} bar baz` };
    const failedLong = parseAgyStep(block(long, { status: "completed", rawOutput: { output: "boom", exit_code: 3 } }));
    assert.ok(failedLong?.failed && failedLong.exitCode === 3, "a long failed title round-trips");
    const many = Array.from({ length: 25 }, (_, index) => `o${index + 1}`).join("\n");
    const failedMany = parseAgyStep(block({ kind: "execute", title: "t" }, { status: "failed", rawOutput: { output: many } }));
    assert.equal(failedMany?.omitted, 5);
    assert.equal(failedMany?.body.split("\n").at(-1), "o25");
    const okMany = parseAgyStep(block({ kind: "execute", title: "t" }, { status: "completed", rawOutput: { output: many, exit_code: 0 } }));
    assert.equal(okMany?.omitted, 5);
    assert.equal(okMany?.body.split("\n")[0], "o1");
    const read = parseAgyStep(block({ kind: "read", title: "File", rawInput: { Path: "/work/a.txt" } }, { status: "completed", rawOutput: { output: "x\ny" } }));
    assert.deepEqual([read?.title, read?.body], ["a.txt", "Read 2 lines"]);
  }
  // Only a whole step is a card: prose, notes and the older one-block form stay text.
  for (const text of ["Done.", "› agy ended the turn: odd", "› execute: ls\nDone.", "see\n› execute: ls", "› execute: a\n› failed: execute: b",
    "› execute: a\n```text\nx\n```\nand\n```text\ny\n```"]) {
    assert.equal(parseAgyStep(text), undefined, text);
    assert.equal(run(text), text);
  }
}

// ---- zero model context --------------------------------------------------------------------------------
{
  // The only events pi-render may handle: notifications that redraw the editor and footer, nothing that sees
  // or changes the prompt, the context, tool calls or results.
  const UI_EVENTS = ["session_start", "agent_start", "agent_settled", "session_shutdown"];
  const FORBIDDEN = [
    [/\bregisterTool\s*\(/, "registerTool("], [/\bpromptSnippet\b/, "promptSnippet"], [/\bpromptGuidelines\b/, "promptGuidelines"],
    [/before_agent_start/, "before_agent_start"], [/\bsystemPrompt\b|system_prompt|setSystemPrompt/i, "a system-prompt API"],
    [{ test: (source) => [...source.matchAll(/\.\s*on\s*\(\s*(["'`]?)([\w-]*)\1/g)].some((m) => !m[1] || !UI_EVENTS.includes(m[2])) }, "an event handler"], [/\btool_result\b|\btool_call\b|\bcontext\s*:\s*\(/, "a tool or context hook"],
    [/\bsendMessage\b|\bsendUserMessage\b|\bappendEntry\b/, "a message API"], [/\bregisterCommand\b|\bregisterShortcut\b|\bregisterFlag\b/, "a command or key"],
  ];
  const scan = (source) => FORBIDDEN.filter(([pattern]) => pattern.test(source)).map(([, label]) => label);
  // The guard catches what it is meant to catch.
  assert.deepEqual(scan('pi.registerTool({ promptSnippet: "x" }); pi.on("tool_result", () => ({ content: [] }));'),
    ["registerTool(", "promptSnippet", "an event handler", "a tool or context hook"]);
  assert.deepEqual(scan('pi.on("before_agent_start", (e) => ({ systemPrompt: e.systemPrompt + "x" }))'),
    ["before_agent_start", "a system-prompt API", "an event handler"]);
  assert.deepEqual(scan('pi.on("agent_start", () => {}); pi.on("session_shutdown", () => {});'), []);
  assert.deepEqual(scan('pi.on(eventName, () => {})'), ["an event handler"]);
  assert.deepEqual(scan('pi.on("context", () => {}); pi.on("agent_start", () => {})'), ["an event handler"]);
  const files = [];
  const walk = (dir) => {
    for (const name of readdirSync(dir)) {
      if (name === "node_modules" || (dir === pkg && name === "test")) continue; // test/: this file, not the package
      const file = path.join(dir, name);
      if (statSync(file).isDirectory()) walk(file);
      else if (/\.(ts|mts|js|mjs|json)$/.test(name)) files.push(file);
    }
  };
  walk(pkg);
  assert.ok(files.some((file) => file.endsWith("index.ts")) && files.some((file) => file.endsWith("renderers.ts")));
  for (const file of files) {
    if (file.endsWith("package-lock.json")) continue;
    assert.deepEqual(scan(readFileSync(file, "utf8")), [], `${path.relative(pkg, file)} uses an API that reaches the model`);
  }
  const manifest = JSON.parse(readFileSync(path.join(pkg, "package.json"), "utf8"));
  assert.deepEqual(manifest.pi, { extensions: ["./index.ts"] }, "no skills, prompts or themes");
  // Loading the extension touches only registerToolRenderer, the display-only Markdown transformer and `on` for the UI events.
  const touched = [];
  const resolvers = [];
  const transformers = [];
  const handlers = new Map();
  const fakePi = new Proxy({}, { get(_target, key) {
    touched.push(String(key));
    if (key === "registerToolRenderer") return (resolver) => resolvers.push(resolver);
    if (key === "registerMarkdownTransformer") return (transformer) => transformers.push(transformer);
    if (key === "on") return (event, handler) => handlers.set(event, handler);
    if (key === "getThinkingLevel") return () => "high";
    return undefined;
  } });
  const { default: extension, UI_EVENTS: declared } = await import(`${pkg}/index.ts`);
  extension(fakePi);
  assert.deepEqual(declared, UI_EVENTS);
  assert.deepEqual(touched, ["registerToolRenderer", "registerMarkdownTransformer", "on", "on", "on", "on"]);
  assert.deepEqual([...handlers.keys()], UI_EVENTS);
  assert.equal(resolvers.length, 1);
  // Every handler is a notification: it returns nothing, so it can change no prompt, context or result.
  const uiCalls = [];
  const fakeCtx = (overrides = {}) => ({
    mode: "tui", hasUI: true, cwd: "/tmp/x", model: undefined, modelRegistry: { isUsingOAuth: () => false },
    sessionManager: { getCwd: () => "/tmp/x", getEntries: () => [], getSessionId: () => "s", getLeafId: () => null, getSessionName: () => undefined },
    getContextUsage: () => undefined,
    ui: {
      theme,
      getEditorComponent: () => undefined,
      setEditorComponent: (factory) => uiCalls.push(["editor", factory]),
      setFooter: (factory) => uiCalls.push(["footer", factory]),
    },
    ...overrides,
  });
  for (const mode of [{ hasUI: false, mode: "print" }, { hasUI: true, mode: "rpc" }]) {
    assert.equal(handlers.get("session_start")({ reason: "startup" }, fakeCtx(mode)), undefined);
    assert.equal(uiCalls.length, 0, `no editor or footer in ${mode.mode} mode`);
  }
  // A custom editor another extension set first is wrapped so its behavior stays intact while still getting the `❯ `
  // prompt (and an opaque non-editor object is returned untouched); the footer is still drawn.
  const opaque = { custom: true };
  handlers.get("session_start")({ reason: "startup" }, fakeCtx({ ui: { ...fakeCtx().ui, getEditorComponent: () => () => opaque } }));
  assert.deepEqual(uiCalls.map(([kind]) => kind), ["editor", "footer"]);
  assert.equal(uiCalls[0][1]({ requestRender() {} }, {}, {}), opaque);
  uiCalls.length = 0;
  const wrappedCalls = [];
  const earlierFactory = () => ({
    padding: 0,
    embedWorkingStatus: false,
    getPaddingX() { return this.padding; },
    setPaddingX(p) { this.padding = p; },
    handleInput(d) { wrappedCalls.push(d); },
    render(w) { return ["─".repeat(w), `${" ".repeat(this.padding)}hi`, "─".repeat(w)]; },
  });
  handlers.get("session_start")({ reason: "startup" }, fakeCtx({ ui: { ...fakeCtx().ui, getEditorComponent: () => earlierFactory } }));
  assert.deepEqual(uiCalls.map(([kind]) => kind), ["editor", "footer"]);
  const wrappedEditor = uiCalls[0][1]({ requestRender() {} }, {}, {});
  assert.equal(wrappedEditor.embedWorkingStatus, true);
  assert.equal(wrappedEditor.getPaddingX(), 2);
  assert.equal(strip(wrappedEditor.render(20)[1]).slice(0, 2), "❯ ");
  wrappedEditor.handleInput("x");
  assert.deepEqual(wrappedCalls, ["x"], "wrapped editor keeps its own handleInput");
  uiCalls.length = 0;
  assert.equal(handlers.get("session_start")({ reason: "startup" }, fakeCtx()), undefined);
  assert.deepEqual(uiCalls.map(([kind]) => kind), ["editor", "footer"]);
  const editor = uiCalls[0][1]({ requestRender() {} }, {}, {});
  assert.equal(editor.getPaddingX(), 2, "the editor starts with room for the prompt");
  assert.equal(strip(editor.render(20)[1]).slice(0, 2), "❯ ");
  assert.ok(editor.render(20)[1].includes(`${fgCode("accent")}❯\x1b[39m`), "the prompt uses the theme's accent");
  let renders = 0;
  const footer = uiCalls[1][1]({ requestRender: () => renders++ }, theme, {
    getGitBranch: () => "main", getExtensionStatuses: () => new Map(), getAvailableProviderCount: () => 1, onBranchChange: () => () => {},
  });
  const footerText = () => footer.render(80).map(strip);
  assert.ok(!footerText()[0].includes("esc to interrupt"));
  assert.equal(handlers.get("agent_start")({}, fakeCtx()), undefined);
  assert.equal(renders, 1, "agent_start redraws the footer");
  assert.ok(footerText()[0].endsWith(" · esc to interrupt"), footerText()[0]);
  // agent_end is not final (retries and queued messages follow); the hint stays until agent_settled.
  assert.ok(!handlers.has("agent_end"));
  assert.equal(handlers.get("agent_settled")({}, fakeCtx()), undefined);
  assert.equal(renders, 2);
  assert.ok(!footerText()[0].includes("esc to interrupt"));
  handlers.get("agent_start")({}, fakeCtx());
  assert.equal(handlers.get("session_shutdown")({ reason: "quit" }, fakeCtx()), undefined);
  assert.ok(!footerText()[0].includes("esc to interrupt"), "shutdown clears the working state");
  // agy's steps become cards once the session's theme is known, in the answer's text only.
  assert.equal(transformers.length, 1);
  const stepText = "› execute: ls\n```text\nout\n```";
  const surface = { messageType: "assistant", isStreaming: false, availableWidth: 40 };
  assert.equal(transformers[0](stepText, surface), stepText, "no theme after shutdown: the text itself");
  handlers.get("session_start")({ reason: "startup" }, fakeCtx());
  assert.ok(strip(transformers[0](stepText, surface)).startsWith("`⏺ Bash(ls)`"));
  for (const messageType of ["user", "assistant-thinking", "custom"]) assert.equal(transformers[0](stepText, { ...surface, messageType }), stepText);
  const bash = resolvers[0]("bash", () => undefined);
  assert.equal(bash.renderShell, "self");
  assert.ok(!("execute" in bash) && !("description" in bash) && !("promptSnippet" in bash));
}

for (const line of allRendered) {
  assert.ok(!/[\x00-\x1a\x1c-\x1f\x7f-\x9f]/.test(line), `control character or line break in ${JSON.stringify(line)}`);
  assert.ok(!strip(line).includes("\x1b"), `an escape other than SGR in ${JSON.stringify(line)}`);
}
console.log("pi-render rendering, highlighting and zero-context guard passed");
