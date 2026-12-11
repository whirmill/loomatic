# Custom Neovim Configuration

This is the repo-managed Neovim configuration synchronized to
`~/.config/nvim`. It targets Neovim 0.12+ on macOS and Linux and keeps runtime
state outside the repository.

See [`CHEATSHEET.md`](CHEATSHEET.md) for the complete command and keymap
reference. Open it inside Neovim with `:Cheatsheet` or `<leader>s?`.

## Architecture

`init.lua` performs the version check, bootstraps lazy.nvim, and delegates to
`lua/loomatic/`. The `loomatic` namespace separates core editor behavior,
language tooling, Treesitter, IDE layout, statusline, and plugin specs. Shared
language-server, formatter, and parser data lives in `loomatic.config`.

Useful commands:

- `:Ide`, `:IdeLazygit`, `:IdeCodex`, and `:IdeToggleMinimap` manage the
  optional IDE layout.
- `:checkhealth loomatic` validates Neovim, build tools, language tools, and
  curated Treesitter parsers.
- `:Lazy` manages plugins, while `:Mason` reports language-tool state.
- `:TSUpdate` refreshes installed parsers and queries.

The shell entry points `nvimide` and `nvim-ide` set the IDE flag before startup:
`vim.g.loomatic_ide`; entering the IDE is also available through `:Ide` or `<leader>ti`.

## Search And Navigation

FFF owns file and text search:

- `<leader>sf`: files
- `<leader>sg`: live grep
- `<leader>sG`: fuzzy grep
- `<leader>sw`: current word
- `<leader>sc`: available Ex commands
- `<leader>s:`: command history

Telescope remains available for help, keymaps, buffers, diagnostics, recent
files, and LSP symbol/location pickers. Other leader namespaces are `b` for
buffers, `g`/`h` for Git, `m` for marks, `t` for toggles and IDE tools, `w` for
windows, and `x` for diagnostics.

## Installation And Validation

From the repository root, refresh managed files without package installation:

```sh
python3 scripts/bootstrap.py install --yes --skip-dependency-install
```

For a complete isolated setup, including plugins, missing Mason tools, parsers,
health checks, and a headless smoke test, use:

```sh
python3 scripts/setup_nvim.py
```

The configuration requires `git`, `make`, `unzip`, `tar`, `curl`, a C compiler,
and tree-sitter CLI 0.26.1+. Language tools already available on the system
`PATH` take precedence; Mason uses `PATH = "append"` and installs only missing
configured tools.

## Maintenance

- Edit this snapshot, then use bootstrap to synchronize it.
- Do not add runtime data from `~/.local/share/nvim`, `~/.local/state/nvim`, or
  caches.
- Keep the Treesitter parser list, LSP list, formatter list, and Mason command
  mapping centralized in `lua/loomatic/config.lua`.
- After plugin updates, run `:TSUpdate` because parser/query versions are tied
  to the installed Treesitter plugin revision.
- Old Mason packages and XDG state are intentionally left untouched. Remove
  them manually only after validating the new configuration.
