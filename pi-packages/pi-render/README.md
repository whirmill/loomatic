# pi-render

Compact tool rows for Pi in the style of Claude Code, with syntax highlighting in the active Pi theme's
colours. It replaces the `pi-pigment` package.

```text
⏺ Read(src/foo.ts)
  ⎿  Read 120 lines (ctrl+o to expand)
⏺ Bash(npm test)
  ⎿  > test
     > node --test
     ✔ parses the config
     ✔ renders rows
     … +18 lines (ctrl+o to expand)
⏺ Update(src/foo.ts)
  ⎿  Updated src/foo.ts with 1 addition and 1 removal
     12   const a = 1;
     13 - const b = 2;
     13 + const b = 3;
```

- Every built-in tool: `read`, `bash` (including elapsed duration + `ctrl+b / ctrl+enter to background` hint when
  running under `loomatic-core`'s `background.ts`, and a compact `Running in the background` row once detached),
  `powershell`, `edit` (diff with line numbers, red and green rows,
  syntax colours and word-level marks), `write` (a diff against the file as it was when the call completed,
  else a preview of the new content), `grep`, `find` and `ls` (counts, expandable lists). Other tools and MCP
  tools (`mcp__server__tool` shows as `server - tool (MCP)`) get a generic row unless they draw themselves.
- The steps agy ran on an `agy-acp` model, which reach Pi as text and never as tool calls, get the same rows, always
  collapsed (`src/agy-steps.ts`, [agy's steps](../../docs/pi-agy-acp.md#agys-steps)).
- Pi's own expand toggle (`app.tools.expand`, ctrl+o by default) expands and collapses; there is no new key.
- Errors use the theme's `error` colour; paths are relative to the working directory.

## Prompt and footer

In the interactive TUI (`ctx.mode === "tui"`), `session_start` installs a `CustomEditor` subclass and a
footer (`src/chrome.ts`), as Claude Code draws them:

```text
────────────────────────────────────────────────────────────────────────────
❯ fix the footer
  and keep the second line
────────────────────────────────────────────────────────────────────────────
~/Sources/whirmill/loomatic (main) · 2 waits · esc to interrupt
↑1.2k ↓4.8k R92k $0.140 12.0%/1.0M         openrouter-alt/google/gemini-4-neon · high
```

- The prompt: a `❯ ` in the theme's `accent` colour fills the two left padding cells of the first input row;
  continuation rows keep their spaces, and a scrolled editor (rows hidden above) shows none. The editor keeps
  at least 2 cells of padding (`editorPaddingX` lower than 2 is raised to 2), so text columns, mouse mapping
  and the cursor position are unchanged. When another extension registered a `CustomEditor`-like factory first
  (such as `loomatic-core`'s Ctrl+Enter handler), `pi-render` wraps it (`wrapEditorWithPrompt`) so its input
  handling stays intact while still drawing the `❯ ` prompt; an opaque non-editor object is left untouched.
- Footer line 1: the working directory (home as `~`), the git branch, the session name, every extension
  status (`ctx.ui.setStatus`, sorted by key like Pi's footer: lane waits, Rex status) and `esc to interrupt`
  from `agent_start` until `agent_settled` (not `agent_end`: retries and queued messages run after it). On a
  narrow pane the path gives way first.
- Footer line 2: Pi's own footer numbers (all session entries: input `↑`, output `↓`, cache read `R`, cache
  write `W`, cost, `(sub)` for a subscription, context percent and window, coloured above 70% and 90%) on the
  left; `provider/model · thinking` on the right (the provider only when more than one is available and it
  fits; the thinking level only for reasoning models). Neither line is ever wider than the pane.
- Footer colours are Pi theme tokens only (`FOOTER_TOKENS` in `src/chrome.ts`), so any theme applies: cwd
  `accent`, `(branch)` `success`, session name `muted`, `esc to interrupt` `warning`, metrics `muted`,
  `provider/model` `text`; separators, padding and the ellipsis stay `dim`; a plain extension status is
  `muted`, one its extension styled keeps that styling. The thinking level uses the colour Pi gives the input border at that level
  (`theme.getThinkingBorderColor`, the `thinkingOff` … `thinkingMax` tokens), so footer and border agree.
- Pi's built-in footer also shows the cache hit rate (`CH`), `(auto)` compaction and a routed model; an
  extension cannot read the latter two, and `CH` is left out to keep the line short.

The real terminal cursor (which blinks) comes from `"showHardwareCursor": true` in the managed
`settings.json`, not from this package.

## Rendering only, no model context

`index.ts` calls `pi.registerToolRenderer`, `pi.registerMarkdownTransformer` (Pi applies it to what it draws, never to
the message, the session or the model context), and `pi.on` for exactly four notification events
(`session_start`, `agent_start`, `agent_settled`, `session_shutdown`) whose handlers return nothing: no
tools, prompt snippets or guidelines, system-prompt, context or tool hooks. Tool results reach the model
exactly as the tools return them. `test/test_pi_render.mjs` fails on any such API, or on any other event,
in the package source.

## Highlighting

[Shiki](https://shiki.style)'s tokenizer primitives (`@shikijs/primitive`) with its JavaScript regex engine
(no WASM). The grammars are TypeScript/TSX, JavaScript/JSX, Python, shell, JSON/JSONC, YAML, TOML, Markdown,
Go, Rust, Lua, SQL, HTML, CSS, Dockerfile and diff; each one is imported the first time a block needs it.
The language comes from the file extension or name, else the shebang. No Shiki theme is used: TextMate
scopes map to Pi's `syntax*`, `md*` and `toolDiff*` tokens, so the colours follow the Pi theme.

Highlighting never blocks drawing: a row first draws plain text, the block is tokenized in background
slices of about 8 ms, and the row redraws when it is ready. A grammar's first use in a session also
compiles its regular expressions inside one slice: measured on an M-series Mac, about 100 ms for
TypeScript and 1-90 ms for the others (HTML and CSS the slowest), once each. Caps: 2,000 lines and
400,000 characters per block, 1,000 characters per line; beyond them the text stays plain. At most 64
blocks wait for highlighting (the oldest waiting one is dropped and asks again when redrawn), and the
200 cached blocks are keyed by a sha256 of their text. Pi's HTML export (which cannot redraw) uses cached
highlighting but starts none.

Display caps: expanded output shows at most 2,000 lines, each row at most 4,000 characters; a collapsed
output line wraps to at most 3 rows. Single-line fields (paths, patterns, arguments, tool names) have line
breaks, escapes and control characters removed. Colours are looked up on every render, so `/theme` and the
terminal's reported colours apply at once.

## Dependencies

`package.json` pins `@shikijs/primitive`, `@shikijs/engine-javascript` and `@shikijs/langs` 4.6.0 exactly,
and `package-lock.json` locks their tree (12 packages, all MIT, about 14 MB installed, 11 MB of it
grammars). Pi does not install a local package's dependencies, so the bootstrap's pi component runs
`npm ci --omit=dev --omit=peer --ignore-scripts --before <components.pi.npm_before>` here with Pi's Node
whenever the lockfile or cutoff changes. Without `node_modules` (for example after
`--skip-dependency-install`) the rows still render, in plain text.

This package keeps its own `package-lock.json` for that installed `npm ci`; the repository's root
`package-lock.json` (the npm workspace of `pi-packages/*`) locks the same versions, which
`tests/repo/pi_render_lock_test.go` checks. To change a pin, in this order: edit `package.json`; regenerate
this package's lockfile here, outside the workspace, with `npm install --workspaces=false --package-lock-only
--ignore-scripts --no-audit --no-fund --before <cutoff>`; then the root lock, with the same command at the
repository root without `--workspaces=false`; and move `components.pi.npm_before` in `config/bootstrap.toml` to the
day after the newest pinned release.
