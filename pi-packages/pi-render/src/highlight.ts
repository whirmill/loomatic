/**
 * Syntax highlighting with Shiki's tokenizer primitives and its JavaScript regex engine (no WASM, no Shiki
 * themes). Grammars load one by one on first use. A synthetic theme encodes each TextMate scope group as a
 * placeholder colour that names a Pi theme token, so the colours on screen always come from the active Pi
 * theme.
 *
 * Rendering never waits for highlighting: `get()` answers from the cache, `request()` tokenizes in the
 * background in small time-boxed slices and calls back when a block is ready. Blocks beyond the caps stay
 * plain text, and so does everything when Shiki is not installed (bootstrap installs it from the lockfile).
 */

import { createHash } from "node:crypto";

/** Pi theme foreground tokens a code token may take; index 0 means "the caller's base colour". */
export const ROLES = [
  "",
  "syntaxComment",
  "syntaxKeyword",
  "syntaxFunction",
  "syntaxVariable",
  "syntaxString",
  "syntaxNumber",
  "syntaxType",
  "syntaxOperator",
  "syntaxPunctuation",
  "mdHeading",
  "mdLink",
  "mdLinkUrl",
  "mdCode",
  "toolDiffAdded",
  "toolDiffRemoved",
  "accent",
] as const;

export type Role = (typeof ROLES)[number];

export interface Token {
  text: string;
  /** Index into ROLES. */
  role: number;
}

/** Caps: beyond them a block (or its tail) is shown as plain text. */
export const LIMITS = {
  /** Lines tokenized per block; later lines stay plain. */
  maxLines: 2000,
  /** Characters in a block's first maxLines lines; beyond it the block is not tokenized at all. */
  maxChars: 400_000,
  /** Characters per line; Shiki leaves the rest of a longer line untokenized. */
  maxLineLength: 1000,
  /** Milliseconds one background slice may spend before yielding to the TUI. */
  sliceBudgetMs: 8,
  /** Milliseconds Shiki may spend on one line before leaving its rest plain. */
  lineTimeLimitMs: 500,
  /** Cached blocks, and their total characters. */
  cacheEntries: 200,
  cacheChars: 4_000_000,
  /** Blocks waiting to be tokenized; past it the oldest waiting block is dropped (it stays plain until redrawn). */
  queuedJobs: 64,
  /** Lines one synchronous Shiki call may take as the chunk adapts to the slice budget. */
  maxChunk: 64,
};

const role = (name: Role): number => ROLES.indexOf(name);
const colourOf = (index: number): string => `#0000${index.toString(16).padStart(2, "0")}`;

/** TextMate scope groups, general before specific (TextMate's own specificity decides between them). */
const SCOPES: Array<[Role, string[]]> = [
  ["syntaxPunctuation", ["punctuation", "meta.brace", "punctuation.separator", "punctuation.terminator"]],
  ["syntaxOperator", ["keyword.operator", "punctuation.accessor", "storage.type.function.arrow"]],
  ["syntaxVariable", [
    "variable", "variable.other", "variable.parameter", "support.variable", "meta.object-literal.key",
    "support.type.property-name", "entity.name.variable", "variable.other.property",
  ]],
  ["syntaxKeyword", [
    "keyword", "keyword.control", "keyword.other", "storage", "storage.type", "storage.modifier",
    "keyword.operator.new", "keyword.operator.expression", "keyword.operator.logical.python", "variable.language",
    "entity.name.tag", "constant.language.import-export-all", "keyword.operator.word",
  ]],
  ["syntaxString", [
    "string", "string.quoted", "string.template", "string.unquoted", "constant.other.symbol",
    "string.regexp", "punctuation.definition.string", "markup.inline.raw.string",
  ]],
  ["syntaxNumber", ["constant.numeric", "constant.language", "constant.character", "constant.other", "support.constant"]],
  ["syntaxFunction", [
    "entity.name.function", "support.function", "meta.function-call entity.name.function",
    "entity.other.attribute-name", "support.function.builtin", "entity.name.function.decorator",
  ]],
  ["syntaxType", [
    "entity.name.type", "entity.name.class", "entity.name.namespace", "support.type", "support.class",
    "entity.other.inherited-class", "storage.type.primitive", "storage.type.built-in", "entity.name.type.module",
    "support.type.primitive", "storage.type.numeric.go", "storage.type.string.go",
  ]],
  ["syntaxComment", ["comment", "punctuation.definition.comment", "string.quoted.docstring", "comment.line.number-sign"]],
  ["mdHeading", ["markup.heading", "entity.name.section", "punctuation.definition.heading"]],
  ["mdLink", ["markup.underline.link", "string.other.link", "meta.link"]],
  ["mdLinkUrl", ["markup.underline.link.markdown", "meta.link.inline.markdown markup.underline.link"]],
  ["mdCode", ["markup.inline.raw", "markup.fenced_code", "markup.raw"]],
  ["toolDiffAdded", ["markup.inserted", "meta.diff.header.to-file"]],
  ["toolDiffRemoved", ["markup.deleted", "meta.diff.header.from-file"]],
  ["accent", ["meta.diff.range", "meta.diff.header", "entity.name.section.diff"]],
];

export const SYNTHETIC_THEME = {
  name: "pi-render",
  type: "dark",
  fg: colourOf(0),
  bg: "#ffffff",
  settings: [
    { settings: { foreground: colourOf(0), background: "#ffffff" } },
    ...SCOPES.map(([name, scope]) => ({ scope, settings: { foreground: colourOf(role(name)) } })),
  ],
};

type Loader = () => Promise<{ default: unknown[] }>;

/** The grammars the brief lists, each imported on its own the first time a block needs it. */
export const GRAMMARS: Record<string, Loader> = {
  typescript: () => import("@shikijs/langs/typescript"),
  tsx: () => import("@shikijs/langs/tsx"),
  javascript: () => import("@shikijs/langs/javascript"),
  jsx: () => import("@shikijs/langs/jsx"),
  python: () => import("@shikijs/langs/python"),
  shellscript: () => import("@shikijs/langs/shellscript"),
  json: () => import("@shikijs/langs/json"),
  jsonc: () => import("@shikijs/langs/jsonc"),
  yaml: () => import("@shikijs/langs/yaml"),
  toml: () => import("@shikijs/langs/toml"),
  markdown: () => import("@shikijs/langs/markdown"),
  go: () => import("@shikijs/langs/go"),
  rust: () => import("@shikijs/langs/rust"),
  lua: () => import("@shikijs/langs/lua"),
  sql: () => import("@shikijs/langs/sql"),
  html: () => import("@shikijs/langs/html"),
  css: () => import("@shikijs/langs/css"),
  dockerfile: () => import("@shikijs/langs/dockerfile"),
  diff: () => import("@shikijs/langs/diff"),
};

const EXTENSIONS: Record<string, string> = {
  ts: "typescript", mts: "typescript", cts: "typescript", tsx: "tsx",
  js: "javascript", mjs: "javascript", cjs: "javascript", jsx: "jsx",
  py: "python", pyi: "python",
  sh: "shellscript", bash: "shellscript", zsh: "shellscript", ksh: "shellscript", env: "shellscript",
  json: "json", jsonc: "jsonc", json5: "jsonc", jsonl: "json",
  yaml: "yaml", yml: "yaml", toml: "toml",
  md: "markdown", markdown: "markdown", mdx: "markdown",
  go: "go", rs: "rust", lua: "lua", sql: "sql",
  html: "html", htm: "html", xhtml: "html", css: "css",
  diff: "diff", patch: "diff", dockerfile: "dockerfile",
};

const BASENAMES: Record<string, string> = {
  dockerfile: "dockerfile", containerfile: "dockerfile",
  ".bashrc": "shellscript", ".zshrc": "shellscript", ".zshenv": "shellscript", ".zprofile": "shellscript",
  ".profile": "shellscript", ".bash_profile": "shellscript", "pkgbuild": "shellscript",
  "cargo.lock": "toml", "poetry.lock": "toml", "uv.lock": "toml", "pipfile": "toml", ".envrc": "shellscript",
  "tsconfig.json": "jsonc", "jsconfig.json": "jsonc", ".eslintrc": "jsonc",
};

const SHEBANGS: Array<[RegExp, string]> = [
  [/\b(?:ba|z|k|da)?sh\b/, "shellscript"],
  [/\bpython[0-9.]*\b/, "python"],
  [/\b(?:node|deno|bun)\b/, "javascript"],
  [/\blua(?:jit)?\b/, "lua"],
];

/** The grammar for a file path (extension or well-known name), else its shebang line. */
export function languageFor(filePath: string | undefined, firstLine?: string): string | undefined {
  if (filePath) {
    const base = filePath.split(/[\\/]/).pop()?.toLowerCase() ?? "";
    if (BASENAMES[base]) return BASENAMES[base];
    if (base.startsWith("dockerfile.") || base.endsWith(".dockerfile")) return "dockerfile";
    const dot = base.lastIndexOf(".");
    if (dot > 0 || (dot === 0 && base.length > 1)) {
      const lang = EXTENSIONS[base.slice(dot + 1)];
      if (lang) return lang;
    }
  }
  if (firstLine?.startsWith("#!")) {
    for (const [pattern, lang] of SHEBANGS) if (pattern.test(firstLine)) return lang;
  }
  return undefined;
}

// Shiki's primitive API, loaded lazily; typed loosely because the package has no installed types here.
interface ShikiApi {
  createShikiPrimitive(options: unknown): Primitive;
  codeToTokensBase(primitive: Primitive, code: string, options: unknown): Array<Array<{ content: string; color?: string }>>;
  getLastGrammarState(primitive: Primitive, tokens: unknown): unknown;
  createJavaScriptRegexEngine(options: unknown): unknown;
}
interface Primitive {
  loadLanguageSync(...langs: unknown[]): void;
}

export type CoreLoader = () => Promise<ShikiApi>;

export const loadShiki: CoreLoader = async () => {
  const [primitive, engine] = await Promise.all([
    import("@shikijs/primitive"),
    import("@shikijs/engine-javascript"),
  ]);
  return { ...primitive, createJavaScriptRegexEngine: engine.createJavaScriptRegexEngine } as unknown as ShikiApi;
};

interface Job {
  /** sha256 of the language and the tokenized lines: a fixed-size cache key. */
  key: string;
  lang: string;
  lines: string[];
  done: Token[][];
  state: unknown;
  chunk: number;
  /** Row redraws: called only when the block got tokens. */
  listeners: Array<() => void>;
  /** highlight() promises: called however the job ends (tokens, failure, dropped from the queue). */
  settled: Array<() => void>;
}

export interface HighlighterOptions {
  loadCore?: CoreLoader;
  grammars?: Record<string, Loader>;
  /** Defer a slice; setImmediate by default. */
  defer?: (fn: () => void) => void;
}

export class Highlighter {
  private readonly loadCore: CoreLoader;
  private readonly grammars: Record<string, Loader>;
  private readonly defer: (fn: () => void) => void;
  private core: Promise<{ api: ShikiApi; primitive: Primitive } | undefined> | undefined;
  private readonly langs = new Map<string, Promise<boolean>>();
  /** LRU of finished blocks by key: tokens (null when the block failed and stays plain) and their characters. */
  private readonly cache = new Map<string, { tokens: Token[][] | null; chars: number }>();
  private cacheChars = 0;
  private readonly jobs = new Map<string, Job>();
  private readonly queue: Job[] = [];
  private running = false;
  /** Why Shiki is unavailable, once a load failed (plain text from then on). */
  unavailable: string | undefined;
  /** Longest single slice so far, for tests and diagnostics. */
  longestSliceMs = 0;

  constructor(options: HighlighterOptions = {}) {
    this.loadCore = options.loadCore ?? loadShiki;
    this.grammars = options.grammars ?? GRAMMARS;
    this.defer = options.defer ?? ((fn) => void setImmediate(fn));
  }

  /**
   * The cache key of a block: a sha256 of the language and the lines that get tokenized (the first maxLines),
   * or undefined when those lines exceed maxChars (never tokenized, so never cached or hashed either).
   */
  static key(lines: readonly string[], lang: string): string | undefined {
    const count = Math.min(lines.length, LIMITS.maxLines);
    let chars = 0;
    for (let i = 0; i < count; i++) {
      chars += lines[i].length + 1;
      if (chars > LIMITS.maxChars) return undefined;
    }
    const hash = createHash("sha256").update(lang).update("\u0000");
    for (let i = 0; i < count; i++) hash.update(i ? `\n${lines[i]}` : lines[i]);
    return hash.digest("hex");
  }

  /** Tokens for a block when ready; undefined while pending, unknown or beyond the caps. */
  get(lines: readonly string[], lang: string | undefined): Token[][] | undefined {
    if (!lang) return undefined;
    const key = Highlighter.key(lines, lang);
    const hit = key === undefined ? undefined : this.cache.get(key);
    if (key === undefined || hit === undefined) return undefined;
    // Refresh the entry's place in the LRU order.
    this.cache.delete(key);
    this.cache.set(key, hit);
    return hit.tokens ?? undefined;
  }

  /** Start tokenizing a block in the background unless cached or running; onReady runs once it has tokens. */
  request(lines: readonly string[], lang: string | undefined, onReady: () => void): void {
    if (!lang || this.unavailable || !this.grammars[lang]) return;
    const key = Highlighter.key(lines, lang);
    // Beyond the character cap: plain text, and nothing kept for it.
    if (key === undefined || this.cache.has(key)) return;
    const running = this.jobs.get(key);
    if (running) {
      if (!running.listeners.includes(onReady)) running.listeners.push(onReady);
      return;
    }
    const job: Job = { key, lang, lines: lines.slice(0, LIMITS.maxLines), done: [], state: undefined, chunk: 1, listeners: [onReady], settled: [] };
    this.jobs.set(key, job);
    this.queue.push(job);
    // queue[0] is the running job; past the cap the oldest waiting one goes (its row redraws plain and asks again).
    while (this.queue.length > LIMITS.queuedJobs + 1) {
      const [dropped] = this.queue.splice(1, 1);
      this.jobs.delete(dropped.key);
      settle(dropped.settled);
    }
    this.pump();
  }

  /** request() as a promise: the tokens, or undefined when the block stays plain. */
  highlight(lines: readonly string[], lang: string | undefined): Promise<Token[][] | undefined> {
    return new Promise((resolve) => {
      const cached = this.get(lines, lang);
      if (cached || !lang || this.unavailable || !this.grammars[lang]) return resolve(cached);
      const key = Highlighter.key(lines, lang);
      if (key === undefined || this.cache.has(key)) return resolve(undefined);
      const done = () => resolve(this.get(lines, lang));
      this.request(lines, lang, done);
      const job = this.jobs.get(key);
      if (job) job.settled.push(done);
      else done();
    });
  }

  private remember(key: string, tokens: Token[][] | null, chars: number): void {
    const previous = this.cache.get(key);
    if (previous) this.cacheChars -= previous.chars;
    this.cache.delete(key);
    this.cache.set(key, { tokens, chars });
    this.cacheChars += chars;
    while (this.cache.size > 0 && (this.cache.size > LIMITS.cacheEntries || this.cacheChars > LIMITS.cacheChars)) {
      const oldest = this.cache.keys().next().value as string;
      this.cacheChars -= this.cache.get(oldest)?.chars ?? 0;
      this.cache.delete(oldest);
    }
    if (!this.cache.size) this.cacheChars = 0;
  }

  private loadCoreOnce(): Promise<{ api: ShikiApi; primitive: Primitive } | undefined> {
    this.core ??= this.loadCore().then((api) => {
      const engine = api.createJavaScriptRegexEngine({ forgiving: true });
      const primitive = api.createShikiPrimitive({ engine, themes: [SYNTHETIC_THEME], langs: [] });
      return { api, primitive };
    }).catch((error: unknown) => {
      this.unavailable = error instanceof Error ? error.message : String(error);
      return undefined;
    });
    return this.core;
  }

  private loadLanguage(lang: string, primitive: Primitive): Promise<boolean> {
    let loading = this.langs.get(lang);
    if (!loading) {
      loading = this.grammars[lang]().then((module) => {
        primitive.loadLanguageSync(module.default);
        return true;
      }).catch(() => false);
      this.langs.set(lang, loading);
    }
    return loading;
  }

  private pump(): void {
    if (this.running) return;
    const job = this.queue[0];
    if (!job) return;
    this.running = true;
    void this.loadCoreOnce().then(async (core) => {
      const ok = core ? await this.loadLanguage(job.lang, core.primitive) : false;
      if (!core || !ok) {
        this.finish(job, null);
        return;
      }
      const step = () => {
        const started = performance.now();
        try {
          while (job.done.length < job.lines.length) {
            const chunkStarted = performance.now();
            const chunk = job.lines.slice(job.done.length, job.done.length + job.chunk);
            const tokens = core.api.codeToTokensBase(core.primitive, chunk.join("\n"), {
              lang: job.lang,
              theme: SYNTHETIC_THEME.name,
              grammarState: job.state,
              tokenizeMaxLineLength: LIMITS.maxLineLength,
              // A guard against runaway regexes only: a grammar's first lines also pay its one-off regex compile.
              tokenizeTimeLimit: LIMITS.lineTimeLimitMs,
            });
            job.state = core.api.getLastGrammarState(core.primitive, tokens);
            for (let i = 0; i < chunk.length; i++) job.done.push(convert(tokens[i], chunk[i]));
            // Aim each chunk at a quarter of the slice budget: grow quick chunks, shrink slow ones.
            const took = performance.now() - chunkStarted;
            const target = LIMITS.sliceBudgetMs / 4;
            if (took < target / 2) job.chunk = Math.min(LIMITS.maxChunk, job.chunk * 2);
            else if (took > target * 2) job.chunk = Math.max(2, Math.floor(job.chunk / 2));
            if (performance.now() - started >= LIMITS.sliceBudgetMs) break;
          }
        } catch {
          this.longestSliceMs = Math.max(this.longestSliceMs, performance.now() - started);
          this.finish(job, null);
          return;
        }
        this.longestSliceMs = Math.max(this.longestSliceMs, performance.now() - started);
        if (job.done.length < job.lines.length) this.defer(step);
        else this.finish(job, job.done);
      };
      this.defer(step);
    });
  }

  private finish(job: Job, tokens: Token[][] | null): void {
    let chars = 0;
    if (tokens) for (const line of job.lines) chars += line.length;
    this.remember(job.key, tokens, chars);
    this.jobs.delete(job.key);
    this.queue.shift();
    this.running = false;
    // A block that stays plain needs no redraw: its row already shows plain text.
    if (tokens) settle(job.listeners);
    settle(job.settled);
    this.pump();
  }
}

function settle(callbacks: ReadonlyArray<() => void>): void {
  for (const callback of callbacks) {
    try {
      callback();
    } catch {
      // A row that went away must not stop the queue.
    }
  }
}

function convert(line: Array<{ content: string; color?: string }> | undefined, source: string): Token[] {
  if (!line) return [{ text: source, role: 0 }];
  const out: Token[] = [];
  for (const token of line) {
    const index = token.color && /^#0000[0-9a-f]{2}$/i.test(token.color) ? parseInt(token.color.slice(5), 16) : 0;
    const roleIndex = index < ROLES.length ? index : 0;
    const last = out[out.length - 1];
    if (last && last.role === roleIndex) last.text += token.content;
    else out.push({ text: token.content, role: roleIndex });
  }
  // Shiki stops tokenizing past maxLineLength; keep the rest of the line as plain text.
  const covered = out.reduce((sum, token) => sum + token.text.length, 0);
  if (covered < source.length) out.push({ text: source.slice(covered), role: 0 });
  return out;
}
