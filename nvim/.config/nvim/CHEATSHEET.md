# Neovim Cheatsheet

Cheatsheet for the `loomatic.nvim` configuration. `<leader>` is `Space`: for
example `<leader>sc` means `Space`, then `s`, then `c`.

## Legend

| Abbreviation | Mode |
| --- | --- |
| N | Normal |
| X | Visual |
| O | Operator-pending, for example after `d`, `c` or `y` |
| I | Insert |
| T | Terminal |

Press `Space` and wait a moment: WhichKey shows the available groups and
mappings. `<leader>sk` fuzzy-searches every mapping; `<leader>sc`
fuzzy-searches every Ex command. `<leader>s?` or `:Cheatsheet` opens this file.

## Quick access

| Keys | Mode | Action |
| --- | --- | --- |
| `<leader>sc` | N | Search and run an Ex command |
| `<leader>s?` | N | Open this cheatsheet |
| `<leader>sk` | N | Search a mapping |
| `<leader>sf` | N | Search a file |
| `<leader>sg` | N | Search text in the project |
| `<leader>e` | N | Open Oil at the Git root |
| `<leader>ti` | N | Open the IDE layout |
| `<leader>bf` | N/X | Format the buffer or the selection |

## General and terminal

| Keys | Mode | Action |
| --- | --- | --- |
| `<Esc>` | N | Clear search highlighting |
| `<Esc><Esc>` | T | Go from Terminal to Normal mode |
| `<C-h>` | N | Focus the window on the left |
| `<C-j>` | N | Focus the window below |
| `<C-k>` | N | Focus the window above |
| `<C-l>` | N | Focus the window on the right |

## Search

FFF handles file search and grep. Telescope handles the other pickers.

| Keys | Action |
| --- | --- |
| `<leader>sf` | Project files, with FFF |
| `<leader>sg` | Live grep, with FFF |
| `<leader>sG` | Fuzzy grep, with FFF |
| `<leader>sw` | Search the word under the cursor |
| `<leader>sc` | Available Ex commands |
| `<leader>s:` | Ex command history |
| `<leader>s?` | Open this cheatsheet |
| `<leader>sh` | Help tags |
| `<leader>sk` | Available mappings |
| `<leader>ss` | List of Telescope pickers |
| `<leader>sd` | Diagnostics |
| `<leader>sr` | Resume the last picker |
| `<leader>s.` | Recent files |
| `<leader>s/` | Grep in open buffers |
| `<leader>sn` | Neovim configuration files |
| `<leader>/` | Fuzzy search in the current buffer |
| `<leader><leader>` | Open buffers |

Inside Telescope: type to filter, `<C-n>`/`<C-p>` move between results,
`<CR>` opens, `<Esc>` closes and `<C-t>` sends the results to Trouble.

## Buffers

| Keys | Action |
| --- | --- |
| `<leader>bn` | Next buffer |
| `<leader>bp` | Previous buffer |
| `<leader>bd` | Close the buffer |
| `<leader>bf` | Format the buffer or selection |
| `<leader><leader>` | Pick a buffer with Telescope |

## Windows

| Keys | Action |
| --- | --- |
| `<leader>wh/wj/wk/wl` | Focus left/below/above/right |
| `<leader>ws` | Horizontal split below |
| `<leader>wv` | Vertical split to the right |
| `<leader>wc` | Close the window |
| `<leader>wo` | Keep only the current window |
| `<leader>w=` | Balance the windows |
| `<leader>wH` | Decrease the width by 5 columns |
| `<leader>wL` | Increase the width by 5 columns |
| `<leader>wJ` | Increase the height by 3 lines |
| `<leader>wK` | Decrease the height by 3 lines |

## Oil file explorer

Open Oil with `<leader>e`. These mappings apply inside the Oil window.

| Keys | Action |
| --- | --- |
| `<CR>` | Open the file in the IDE's editor pane |
| `v` | Open in a vertical split |
| `s` | Open in a horizontal split |
| `t` | Open in a new tab |
| `<C-p>` | Preview |
| `<C-l>` | Refresh the view |
| `-` | Parent directory |
| `_` | Git project root |
| `g.` | Show or hide hidden files |
| `g?` | Oil help |
| `q` | Close Oil |

Ordinary Vim editing changes the filesystem: rename the text, delete or create
lines, then save with `:write` to apply.

## IDE and side tools

| Keys | Equivalent command | Action |
| --- | --- | --- |
| `<leader>ti` | `:Ide` | Oil, editor, bufferline and minimap layout |
| `<leader>tg` | `:IdeLazygit` | Open or focus lazygit |
| `<leader>tc` | `:IdeCodex` | Open or focus Codex |
| `<leader>tm` | `:IdeToggleMinimap` | Toggle the minimap |

From the shell, `nvimide [file]` and `nvim-ide [file]` start the IDE layout
directly.

## Git and Diffview

The hunk mappings are buffer-local and appear when Gitsigns is attached to a
Git file.

| Keys | Mode | Action |
| --- | --- | --- |
| `]c` / `[c` | N | Next / previous hunk |
| `<leader>hs` | N/X | Stage the hunk or the selection |
| `<leader>hr` | N/X | Reset the hunk or the selection |
| `<leader>hS` | N | Stage the whole buffer |
| `<leader>hu` | N | Undo staging the hunk |
| `<leader>hR` | N | Reset the whole buffer |
| `<leader>hp` | N | Preview the hunk |
| `<leader>hb` | N | Blame the line |
| `<leader>hd` | N | Diff against the index |
| `<leader>hD` | N | Diff against the last commit |
| `<leader>tb` | N | Toggle inline blame |
| `<leader>tD` | N | Preview deleted lines |
| `<leader>gd` | N | Open Diffview |
| `<leader>gD` | N | Close Diffview |
| `<leader>gh` | N | History of the current file |
| `<leader>gH` | N | Repository history |

## Diagnostics and lists

| Keys | Action |
| --- | --- |
| `<leader>xd` | Diagnostics at the cursor in a floating window |
| `<leader>xx` | All diagnostics in Trouble |
| `<leader>xX` | Current buffer's diagnostics in Trouble |
| `<leader>xs` | Document symbols |
| `<leader>xr` | LSP locations |
| `<leader>xq` | Quickfix in Trouble |
| `<leader>xl` | Location list in Trouble |
| `<leader>xQ` | Open the native quickfix |
| `<leader>xL` | Open the native location list |
| `<leader>xc` | Close the native quickfix and location list |

## LSP

These mappings are buffer-local and are created only when an LSP server
attaches to the buffer.

| Keys | Mode | Action |
| --- | --- | --- |
| `grn` | N | Rename the symbol |
| `gra` | N/X | Code action |
| `grr` | N | References with Telescope |
| `gri` | N | Implementations with Telescope |
| `grd` | N | Definitions with Telescope |
| `grD` | N | Declaration |
| `grt` | N | Type definition with Telescope |
| `gO` | N | Document symbols with Telescope |
| `gW` | N | Workspace symbols with Telescope |
| `<leader>th` | N | Toggle inlay hints, when supported |
| `K` | N | Neovim's native LSP hover |

## Completion and snippets

Blink uses these mappings in Insert mode while the completion menu is active.

| Keys | Action |
| --- | --- |
| `<C-Space>` | Show completion or documentation |
| `<C-n>` / `<Down>` | Next item |
| `<C-p>` / `<Up>` | Previous item |
| `<C-y>` | Accept the selected item |
| `<C-e>` | Cancel completion |
| `<C-b>` / `<C-f>` | Scroll the documentation |
| `<Tab>` / `<S-Tab>` | Jump forward / backward in the snippet |
| `<C-k>` | Show or hide signature help |

## Grapple marks

| Keys | Action |
| --- | --- |
| `<leader>ma` | Add or remove the file from the marks |
| `<leader>mm` | Marks menu |
| `<leader>mn` | Next mark |
| `<leader>mp` | Previous mark |
| `<leader>m1` … `<leader>m4` | Jump straight to mark 1 … 4 |

## Treesitter textobjects

Available in buffers where Treesitter textobjects is loaded.

| Keys | Mode | Action |
| --- | --- | --- |
| `af` / `if` | X/O | Around / inside a function |
| `ac` / `ic` | X/O | Around / inside a class |
| `aa` / `ia` | X/O | Around / inside an argument |
| `]m` / `[m` | N/X/O | Start of the next / previous function |
| `]M` / `[M` | N/X/O | End of the next / previous function |
| `]]` / `[[` | N/X/O | Start of the next / previous class |
| `][` / `[]` | N/X/O | End of the next / previous class |

Operator-pending examples: `daf` deletes a whole function, `yia` copies the
content of the current argument.

## Mini.ai and Mini.surround

Mini.ai extends the `a` and `i` textobjects: brackets, quotes, tags, function
calls and arguments. The Treesitter textobjects listed above take precedence
in buffers where they are available.

| Keys | Action |
| --- | --- |
| `an{object}` / `in{object}` | Next textobject, around / inside |
| `al{object}` / `il{object}` | Previous textobject, around / inside |
| `g[{object}` / `g]{object}` | Jump to the left / right edge |
| `sa{motion}{char}` | Add a surrounding |
| `sa` in Visual | Surround the selection |
| `sd{char}` | Delete the surrounding |
| `sr{old}{new}` | Replace the surrounding |
| `sf{char}` / `sF{char}` | Find the surrounding to the right / left |
| `sh{char}` | Highlight the surrounding |

## Visual Multi

Visual Multi uses `\` as its own prefix; it is separate from the `Space` leader.

| Keys | Mode | Action |
| --- | --- | --- |
| `<C-n>` | N/X | Select the current word or subselection |
| `<C-Down>` / `<C-Up>` | N | Add a cursor below / above |
| `\A` | N/X | Select all occurrences |
| `\/` | N/X | Start a selection by regex |
| `\\` | N | Add a cursor at the current position |
| `\gS` | N | Restore the last Visual Multi session |
| `n` / `N` | VM | Next / previous occurrence |
| `]` / `[` | VM | Next / previous region |
| `q` / `Q` | VM | Skip / remove the current region |
| `<Tab>` / `<S-Tab>` | VM Insert | Next / previous cursor |
| `<Esc>` | VM | Leave Visual Multi |
| `\a` | VM | Align the regions |
| `\x` | VM | Run an Ex command on every region |
| `\z` | VM | Run a Normal command on every region |
| `\@` | VM | Run a macro on every region |
| `\<Space>` | VM | Toggle the Visual Multi mappings |

For the full list of internal mappings: `:help vm-mappings-all`.

## Ex commands and maintenance

| Command | Action |
| --- | --- |
| `:Cheatsheet` | Open this reference from the active configuration |
| `:Ide` | Open the IDE layout |
| `:IdeLazygit` | Open lazygit in the IDE |
| `:IdeCodex` | Open Codex in the IDE |
| `:IdeToggleMinimap` | Toggle the minimap |
| `:Oil [path]` | Open Oil |
| `:Telescope [picker]` | Open Telescope; for example `:Telescope commands` |
| `:Trouble` | Trouble commands |
| `:Grapple` | Grapple commands |
| `:DiffviewOpen` / `:DiffviewClose` | Open / close Diffview |
| `:DiffviewFileHistory [path]` | Git history |
| `:ConformInfo` | Formatter status |
| `:Lazy` | Plugin manager |
| `:Mason` | Language tool manager |
| `:TSInstall {parser}` | Install a Treesitter parser |
| `:TSUpdate [parser]` | Update parsers and queries |
| `:TSStatus` | Treesitter parser status |
| `:checkhealth loomatic` | Configuration health check |
