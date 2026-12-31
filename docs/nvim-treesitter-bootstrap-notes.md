# Neovim Treesitter Bootstrap Notes

This note tracks the repo's current Treesitter assumptions after the Neovim
`0.12` transition.

## Current Support Matrix

- `nvim-treesitter` `master`: legacy branch, for Neovim `0.11` and older
- `nvim-treesitter` `main`: rewrite branch, requires Neovim `0.12+`
- This repo now targets Neovim `0.12+` and uses `nvim-treesitter` `main`
- Parser builds require tree-sitter CLI `0.26.1+`, a C compiler, and `make`
- Installed and checked: Neovim `0.13.0` and tree-sitter CLI `0.27.3` (#658). They build and load every curated parser at
  the plugin commits `lazy-lock.json` already had, so no parser pin moved
- The CLI's Linux binaries need glibc `2.39+` (Ubuntu 24.04; `0.26.13`'s did too)

The minimums stay at `0.12` and `0.26.1`: a configuration-only sync can bring the config to a machine before its next
explicit install brings the new Neovim. So the config uses a `0.13` name only where `0.12` has it too or with a fallback
(`vim.hl.hl_op`, else `vim.hl.on_yank`), and its autocommands keep the `buffer` key, which `0.13` renames to `buf` without
a warning and `0.12.0` requires.

## Why The Old Config Broke

The previous config used the legacy API:

```lua
require('nvim-treesitter.configs').setup(...)
```

That API does not match the rewrite branch, and the frozen `master` branch is
not supported on Neovim `0.12+`. One common failure mode was:

```text
Decoration provider "start" (ns=nvim.treesitter.highlighter):
... attempt to call method 'range' (a nil value)
```

In practice, that meant the machine had crossed a support boundary:

1. Neovim was upgraded to `0.12+`
2. the config still assumed `nvim-treesitter.configs`
3. local parser/plugin state no longer matched the runtime ABI and query model

## Repo Strategy

The current repo config does not try to preserve the old module system. It now
uses the rewrite branch and the new API. The plugin spec
(`dotfiles/nvim/.config/nvim/lua/loomatic/plugins/treesitter.lua`) pins the
`neovim-treesitter/nvim-treesitter` fork on its `main` branch, with
`neovim-treesitter/treesitter-parser-registry` as its parser registry:

- `require('nvim-treesitter').setup { ... }`
- `require('nvim-treesitter').install { ... }`
- `vim.treesitter.start()` for highlighting
- `require('nvim-treesitter').indentexpr()` for opt-in indentation

Parsers are installed into `stdpath('data')/nvim-treesitter` and that directory
is prepended to `runtimepath`, so parser/query precedence stays explicit and
does not depend on whatever happens to live under the default `site/` tree.

## What We Keep

For this repo, the migration keeps the behavior we were actually using:

- parser installation for the curated language set
- Treesitter highlighting on supported filetypes
- Treesitter indent for the same subset that previously opted in

Neovim `0.12` also ships incremental selection in core via `in` and `an`, so we
do not need the old `nvim-treesitter` module for that behavior.

Syntax-aware textobjects come from `nvim-treesitter/nvim-treesitter-textobjects`
on its `main` branch, configured in the same plugin spec: `af`/`if` (function),
`ac`/`ic` (class) and `aa`/`ia` (parameter) select, and `]m`/`[m`, `]M`/`[M`,
`]]`/`[[` and `][`/`[]` move between functions and classes.

## Recovery Checklist

When a machine still shows Treesitter errors, check these in order:

1. Confirm the Neovim version:

```sh
nvim --version | head -n 1
```

2. Confirm the versioned toolchain and repo-managed config:

```sh
./installer/sync install --yes --components nvim --dependencies none
./installer/sync doctor --components nvim
```

3. Refresh plugins, missing Mason tools, parsers, health, and smoke in an
   isolated XDG tree:

```sh
./installer/sync setup-nvim --xdg-root /tmp/loomatic-nvim-xdg
```

4. After the isolated run succeeds, update the live Neovim runtime state:

```sh
./installer/sync setup-nvim --live
```

5. Only after branch/API alignment is confirmed, investigate compiler or parser
   toolchain issues (`tree-sitter`, `cc`, headers, ABI mismatch).
