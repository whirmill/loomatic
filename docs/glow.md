# glow: Markdown in a pane

The opt-in `glow` component installs [glow](https://github.com/charmbracelet/glow)
3.1.0 (Charm, MIT) and a managed config, so lane briefs and result files, plans and
runbooks can be read rendered in a terminal pane next to the agents.

## Why glow (and not frogmouth)

- One static Go binary per platform, with official release archives for macOS
  (arm64/x64) and Linux (x64/arm64) and a `checksums.txt`: it fits the repository's
  `archive-release` pin (exact version, SHA-256 per URL), the same on every machine,
  with no package manager or sudo.
- It works three ways from one command: plain rendered output for a quick look,
  a pager, and a TUI that reloads the open file when it changes on disk (a result
  file that a lane is still writing).
- frogmouth (Textual, Python) has a table of contents and link navigation, but it
  would be a `uv tool` pin with a Python dependency tree to freeze
  (`--exclude-newer`), it starts slower, and its last release (0.9.1) is from
  November 2023.

## Install

```sh
python3 scripts/bootstrap.py install --yes --components glow --dependencies none
```

`--components glow` brings its `glow` dependency; `--dependencies none` keeps the run
from installing the default toolchain too. Check it with
`python3 scripts/bootstrap.py doctor --components glow --dependencies glow`.

- Binary: `~/.local/share/glow/3.1.0/glow_3.1.0_<OS>_<arch>/glow`, linked from
  `~/.local/bin/glow`. A Homebrew or distro `glow` stays installed and shadowed;
  doctor lists it. The archive's completions and man page are not installed.
- Config: `glow/.config/glow/glow.yml`, synced as a real file to glow's native
  path: `~/Library/Preferences/glow/glow.yml` on macOS, `~/.config/glow/glow.yml`
  on Linux. A conflicting local config is backed up first. On Linux with
  `XDG_CONFIG_HOME` set elsewhere, glow reads `$XDG_CONFIG_HOME/glow/glow.yml`
  first; `GLOW_CONFIG_HOME` or `--config FILE` override both.
- Later `install --changed-since installed` runs keep it current: the install
  writes `~/.local/state/loomatic/glow.installed`, which marks it installed (the
  install record does too). Not the config: glow writes its own on first launch,
  so a glow from Homebrew never opts a machine in.
- Moving the pin is a repository change: the version, the four URLs and their
  SHA-256 from the release's `checksums.txt`
  (`python3 scripts/bootstrap.py pins` reports when it is behind).

The managed config sets the `dracula` style (as in Herdr and Rex), a word-wrap
that fits the pane up to 120 columns, mouse capture off (the terminal keeps text
selection) and remote images off. glow writes its log to `~/Library/Caches/glow` on
macOS (`~/.cache/glow` on Linux). It contacts the network only for an argument that is
an http(s) URL or a GitHub/GitLab repository (`github.com/owner/repo` renders its
README), so pass local paths as `./file.md` when in doubt.

## Open with

| Command | What it does |
|---|---|
| `glow FILE.md` | print it rendered (in a pipe: plain `notty` style) |
| `glow -p FILE.md` | rendered, through `$PAGER` (`less -r`) |
| `glow -t FILE.md` | TUI pager; reloads when the file changes |
| `glow -t DIR` (or `glow` in a repository) | TUI list of the Markdown files under DIR, git-ignored and hidden ones left out (`-a` shows them) |
| `glow -s auto FILE.md` | the dark/light style chosen from the terminal instead of Dracula |

Lane files (a lane's brief and result sit in its state directory,
`~/.local/state/herdr-lane/<lane>/`), in a new pane on the right that leaves the
focus where it is:

```sh
rex split --focus=false -- glow -t ~/.local/state/herdr-lane/<lane>/result-<stamp>.md   # Rex
herdr pane split --current --direction right --no-focus                                 # Herdr: prints the new pane
herdr pane run <pane-id> glow -t ~/.local/state/herdr-lane/<lane>/result-<stamp>.md
```

The pane reloads as the lane writes its result; `q` closes it. For the repository's docs:
`glow -t docs/` (filter with `/`, open with `enter`).

## Key bindings that matter

In the pager (`glow -t FILE`):

| Key | Action |
|---|---|
| `j` `k`, arrows | scroll a line |
| `d` `u` | half page down / up |
| `g` `G` | top / bottom |
| `r` | reload the file |
| `e` | open it in `$EDITOR` at the current line |
| `c` | copy the Markdown source (OSC 52 and the system clipboard) |
| `?` | help |
| `q`, `esc` | back to the file list, or quit |

In the file list (`glow -t DIR`): `/` filters, `j` `k` move, `enter` opens, `e` edits,
`tab` switches sections, `F` rescans the directory, `q` quits.

## Remove

Delete `~/.local/bin/glow`, `~/.local/share/glow`, the config above and
`~/.local/state/loomatic/glow.installed`, then drop
`"glow"` from `components` and `dependencies` in `~/.local/state/loomatic/installed.json`
so `--changed-since` stops reinstalling it.
