# delta diffs in git and lazygit

The opt-in `delta` component makes [delta](https://github.com/dandavison/delta)
(git-delta) the pager of git and the diff renderer of lazygit: syntax-highlighted
diffs with line numbers and word-level changes, in the Dracula theme Herdr
and Rex already use.

delta, not difftastic: delta is a stdin filter, so a single tool covers git's
pager (`git diff`, `log -p`, `show`), `git add -p` (`--color-only` keeps the
line-for-line layout git needs) and lazygit's default renderer type. difftastic
is an external diff that takes over diff generation: it does not work with
`git add -p` and would need separate wiring for the pager.

## Install

```sh
python3 scripts/bootstrap.py install --yes --packages git,zsh,delta --dependencies none
python3 scripts/bootstrap.py doctor --components delta --dependencies delta
```

`--packages` selects exactly the components it names, not the platform
defaults on top (`--packages default,delta` adds those). `git` and `zsh` are
there so the managed `~/.gitconfig` with the include below and the zsh env that
points lazygit at the overlay are synced too; drop either where it is already
current. `--dependencies none` skips the platform default
dependencies; the component's own `delta` dependency is installed anyway (not
with `--skip-dependency-install`). The run adds `delta` to `components` and
`dependencies` in `~/.local/state/loomatic/installed.json`, so later
`install --yes --changed-since installed` runs (which `forge-task finish` runs
after each merge) keep it current. The component:

- installs exactly delta 0.23.0 from the upstream GitHub release (SHA-256
  verified) under `~/.local/share/delta/0.23.0`, linked from
  `~/.local/bin/delta`, on macOS arm64 and Linux x64/arm64. Upstream ships no
  Intel macOS build. A Homebrew `git-delta` stays installed but shadowed. Moving
  the pin is a repository change.
- syncs `~/.config/delta/gitconfig`, which the managed `~/.gitconfig` includes
  before `~/.gitconfig.local`. Git ignores a missing include, so machines
  without the component are unchanged.
- syncs `~/.config/delta/lazygit.yml`, a lazygit overlay holding only
  `git.diffRenderers` (needs lazygit 0.66 or newer). Bootstrap never reads or
  writes lazygit's own `config.yml`. The managed zsh env (`env.zsh`, the `zsh`
  component) points lazygit at both files through `LG_CONFIG_FILE`, which
  lazygit reads as a comma-separated list merged in order, later files winning
  key by key: `<lazygit's config.yml>,~/.config/delta/lazygit.yml`. So the
  overlay's `diffRenderers` replaces any `git.diffRenderers`, `git.pagers` or
  `git.paging` of yours, and every other key of yours applies. Details:
  - `config.yml` is the one lazygit 0.66.3 reads, found in pure zsh the way
    lazygit finds it, so no shell start runs lazygit: `$CONFIG_DIR/config.yml`
    when `CONFIG_DIR` is set; else the first existing
    `jesseduffield/lazygit/config.yml`, then `lazygit/config.yml`, under
    `XDG_CONFIG_HOME` (default `~/Library/Application Support` on macOS,
    `~/.config` on Linux) and then each `XDG_CONFIG_DIRS` entry (default
    `~/Library/Preferences`, `/Library/Application Support`,
    `/Library/Preferences` and `~/.config` on macOS, `/etc/xdg` on Linux). Only
    exported variables count, as for lazygit. `scripts/test_delta_bootstrap.py`
    compares the search with `lazygit --print-config-dir` wherever lazygit 0.66
    or newer is installed, so a lazygit that changes it fails the check;
  - when that file cannot be determined with certainty (a relative
    `CONFIG_DIR` or `HOME`, a `..` path component, a `config.yml` that is not a
    readable file, a platform other than macOS or Linux), or a comma in either
    path would split the list, nothing is set: lazygit reads its own
    `config.yml` alone and shows git's own diff, as without the component;
  - lazygit exits with an error when a listed file is missing, so `config.yml`
    is listed only when it exists when the shell starts. Created it later, or
    deleted it? Open a new shell (or `source ~/.config/zsh/env.zsh`). While it
    is not listed, lazygit's own config editing (`e` in the status panel)
    targets the overlay, which the next sync replaces: create `config.yml`
    first;
  - an `LG_CONFIG_FILE` you set wins and is left alone, an empty one too
    (`export LG_CONFIG_FILE=` turns the overlay off), whether it comes from
    your environment or from `~/.config/zsh/secrets.zsh` (or
    `~/.zshrc.local`): the env computes the list after sourcing that file, so
    the `LG_CONFIG_FILE`, `CONFIG_DIR`, `XDG_CONFIG_*` and `PATH` it exports
    count from the first shell. The env recognises its own value by
    `ZSH_DELTA_LG_CONFIG_FILE`, recomputes it in each shell and drops it once
    the overlay or lazygit is gone;
  - shells already open when the component is installed (or `config.yml`
    created) keep their environment: open a new shell;
  - lazygit started outside a managed zsh (another shell, a desktop launcher)
    does not get the variable and shows git's own diff, as without the
    component;
  - lazygit migrates an old `git.paging` or `git.pagers` in your `config.yml`
    into `git.diffRenderers` on its own, with or without the component.

Without delta on PATH (for example after `--skip-dependency-install`), git and
lazygit behave as they would without the component: git hands `$PAGER` (else
`less`) to `/bin/sh -c` as git does, so assignments (`LESS=-S less`), lists and
compound commands work; no pager when `PAGER` is empty or `cat`. `git add -p`
shows git's own colours, and lazygit shows git's own diff. Two edge cases
remain, as for any shell `core.pager`: with `PAGER` empty or `cat`, git still
counts a pager as running, so `color.pager = false` turns colour off where it
would otherwise stay on; and a `core.pager` set in `/etc/gitconfig` or
`~/.config/git/config` (read before `~/.gitconfig`) gives way to the include
(set it in `~/.gitconfig.local` instead). `GIT_PAGER`, `git -c core.pager=...`
and `--no-pager` work as usual.

## Use

- `git diff`, `git log -p`, `git show`: delta pages through `less`. `n` and `N`
  jump to the next and previous file (`--navigate`), `q` quits.
- `git add -p`: hunks keep git's layout, coloured by delta.
- lazygit: diffs render through delta at the panel's
  width, with the light or dark colours and theme matching the terminal
  (`--light`/`--dark` and the `theme-light`/`theme-dark` feature). `|` cycles to
  git's raw diff and back. delta's `n`/`N` navigation does not work inside
  lazygit.

## Overrides

- Per machine: set `core.pager` or `interactive.diffFilter` in
  `~/.gitconfig.local` (it wins over the include), or `GIT_PAGER` for one
  command.
- delta options (`side-by-side = true`, another `syntax-theme`): a `[delta]`
  section in `~/.gitconfig.local`. lazygit's delta reads the same git config. A
  `syntax-theme` there wins in git and lazygit alike.
- Theme: git's pager uses the `theme-dark` feature (Dracula, for the managed
  dark terminals) whatever the terminal. On a light terminal set
  `features = theme-light` in `~/.gitconfig.local`'s `[delta]`. A `features`
  list there replaces the managed one, so keep `theme-dark` or `theme-light` in
  it. lazygit passes its own `--features`, so only `syntax-theme` and the other
  options reach it from there.
- lazygit: `config.yml` is yours. To change the delta renderer, edit
  `delta/.config/delta/lazygit.yml` in the repository (a local edit of
  `~/.config/delta/lazygit.yml` is backed up and replaced at the next sync), use
  a per-repository `.git/lazygit.yml` (lazygit applies it after both files), or
  set your own `LG_CONFIG_FILE` (then the overlay is listed only if you list
  it).

## Remove

The component has no uninstall command. To remove it by hand:

1. Delete `~/.config/delta/gitconfig` (the managed `~/.gitconfig` keeps the
   include; git ignores it once the file is gone).
2. Delete `~/.config/delta/lazygit.yml`; the next shell drops the
   `LG_CONFIG_FILE` it set (unset it in an open one). lazygit's `config.yml`
   needs no change. Backups of replaced files are in
   `~/.local/state/loomatic/backups/<timestamp>/` (the last 10 runs).
3. Delete `~/.local/share/delta`, `~/.local/bin/delta` and the installed marker
   `~/.local/state/loomatic/delta.installed`.
4. Delete `"delta"` from both `components` and `dependencies` in
   `~/.local/state/loomatic/installed.json`. Otherwise the next
   `bootstrap.py install --yes --changed-since installed` (which `forge-task
   finish` runs after each merge) installs it again when its sources, its
   manifest tables or the installer change, and the machine report warns about
   the missing pin and files.
