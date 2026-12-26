# Shell, editor and terminal notes

How the managed zsh, direnv, mise activation and Neovim behave once installed (the `zsh`, `git`, `toolkit` and `nvim`
components; [bootstrap reference](bootstrap.md) for installing them).

## zsh startup

`dotfiles/zsh/.config/zsh/env.zsh` is loaded by both `~/.zprofile` and `~/.zshrc`; a
per-shell marker avoids double work in interactive login shells. Docker
completions are wired there so login shells get the right `FPATH`.

`dotfiles/zsh/.zshenv` appends `~/.local/bin` to PATH, when it is missing, for a shell
that is neither interactive nor login (`ssh host cmd`, an app probing for
`rex` or `herdr`), so the CLIs the bootstrap installs are found there; it only
appends. Such a shell still loads no
`env.zsh` or `secrets.zsh`: use `ssh host 'zsh -lc …'` when a command needs
them.

## Agent tool shell

Claude Code and Codex (and `agy` on macOS) run tool commands
in zsh. The managed startup (`dotfiles/zsh/.zshenv` for non-login shells,
`dotfiles/zsh/.zprofile` for login shells) turns on `SH_WORD_SPLIT` and `NO_NOMATCH`
only for non-interactive `-c` / `-lc` command shells carrying an agent or lane
marker (`CLAUDECODE`, `CODEX_THREAD_ID`, `ANTIGRAVITY_AGENT`,
`ANTIGRAVITY_CONVERSATION_ID` or `LOOMATIC_LANE`), so bash-style commands
behave as the harness expects;
`dotfiles/zsh/.zshrc` restores stock zsh options while it is sourced and turns them
back on at the end. Interactive shells, zsh scripts, `loomux-job` windows and a
lane's post-exit pane shell keep default zsh semantics. Set
`LOOMATIC_ZSH_BASH_COMPAT=0` to opt out. Pi, and `agy` on Linux, run bash; the root contract's shell-neutral
rule covers every harness.

## antidote and compinit

antidote's plugins and Powerlevel10k load only with a real TTY. The first
interactive shell on a new machine clones the plugins and is slower.

compinit audits its completion directories and asks about any that are
group- or other-writable. Under a umask of 002 (Debian-style user private
groups) git clones `~/.antidote` and antidote's plugins that way, and mise
extracts its antidote so, so the
zsh component's sync, whether or not antidote is present, removes
group and other write from every real directory under `~/.antidote`, under
mise's antidote install that `~/.local/share/antidote` points to (the one
link it follows, only to that version's own directory under mise's installs inside the home, never the installs
or another tool's), under
antidote's home (`~/Library/Caches/antidote` on macOS, `~/.cache/antidote`
elsewhere), under the managed fpath entries in the home (`~/.docker/completions`)
and from their parent (`~/.docker`; compaudit checks it too). It never follows a symlink,
never touches anything outside the home or regular files' modes, never
creates an absent directory, and a dry run only reports it.

What antidote clones later never needs that sync: `~/.zshrc` wraps `antidote` so its
writing commands (the first interactive shell's bundle, `antidote install`, `antidote
update`) run in a subshell with `umask go-w`, and makes antidote's home the same way.
The session keeps its own umask, a stricter one (077) stays stricter, and a start with
nothing to clone does no extra work. Clones made before this wrapper, or by an antidote
run outside the managed `~/.zshrc`, keep their modes until the next sync.

## Prompt

`dotfiles/zsh/.p10k.zsh` (`~/.p10k.zsh`) draws Powerlevel10k's segments as rounded chips a column apart, tinted as
the Tern terminal's "Tern" preset does (#543). It needs a Nerd Fonts 3 font (`nerdfont-v3` icons).

- Left: the OS icon, the directory (parents dim, anchors bold, shortened from 40 columns) and Git (green clean,
  yellow modified or untracked, red conflicted). Right: exit status, duration, the project's mise tools, jobs,
  environments and the time, which is dim text without a chip.
- The kubecontext, AWS, Azure, gcloud and Google credentials chips appear only while you type a command that uses
  them (the `*_SHOW_ON_COMMAND` lists). A script or `make` target that calls such a command does not trigger them:
  add its name to the list.
- The mise chips show the tool versions a project's mise configuration pins, a parent directory's included, never
  the global configuration's. They follow a `cd`, an edited configuration and an install at the next prompt; mise
  runs (about 20 ms) only then. They need mise 2026.11 or later and no `jq`.
- When the first line does not fit, its right side moves to a line of its own instead of being dropped, so the prompt
  is two or three lines high and may grow while you type. This reads three private Powerlevel10k names (the file's
  comment lists them); if an update renames them, the right side is dropped as Powerlevel10k does by itself.

The colours are fixed hex values for Rex's theme, Merino Dark ([rex.md](rex.md)). In another terminal theme the chips
stay legible, since each brings its own background, but keep Merino's tint. Without `COLORTERM=truecolor` (or `24bit`)
zsh maps them to the nearest of the 256 colours. To regenerate them for another theme or tone:

1. Change the background, text, dim and tone constants of `tests/dotfiles/zsh_prompt_chips_test.go`, which applies the
   rule in the file's header (block: the tone mixed 14% into the background; text: the tone, raised toward the text
   colour until 4.5:1).
2. Run `go test ./tests/dotfiles -run TestPromptChipColours`: each wrong chip is reported with the `_p10k_chip` pair to
   put in `.p10k.zsh`.
3. Change by hand the few colours that are no chip: the dim text, the directory's anchors and the prompt character.

## direnv

direnv (opt-in, `toolkit` component) is hooked into your interactive TTY shells
only: an `.envrc` you have `direnv allow`ed loads on `cd` into its directory
(or a subdirectory) and unloads on leaving, so a per-client tool identity
(for example a dedicated `AZURE_CONFIG_DIR` or `KUBECONFIG`) never changes the
global default. Loomatic ships only this generic hook. Keep per-client values
out of Loomatic: put reusable helper functions in `~/.config/direnv/direnvrc`
(an `--overlay` target, paths only, never secrets) and a one-line `.envrc`
calling one of them in the client's parent directory (for example
`$SOURCES_ROOT/<org>/.envrc`, which also covers that repository's Worktrunk
worktrees, since `wt-hydrate` never copies an `.envrc`). Changing `direnvrc`
needs no new `direnv allow`; each `.envrc` is allowed once per machine.

Agent and lane shells never load an `.envrc`: the hook is off when an agent
or lane marker (`CLAUDECODE`, `CODEX_THREAD_ID`, the Antigravity markers,
`LOOMATIC_LANE`) is set, and agent commands run no
prompt hooks. A lane's shell has its marker from the start: a Rex lane's
terminal and a Herdr lane's tab (or the project workspace created for it,
`--env`) are created with it, so no `.envrc` loads before the harness runs.
A lane gets a client identity from its brief as explicit variables on the
command (`AZURE_CONFIG_DIR=... az ...`); a coordinator may
use `direnv exec <dir> <command>`. The first export
runs before Powerlevel10k's instant prompt and the hook after the prompt
setup, as Powerlevel10k documents; at each prompt an `.envrc`'s `PATH_add`
entries go in front of everything for that directory. `env.zsh` keeps an
inherited `KUBECONFIG` and defaults it to `~/.kube/config` otherwise.

## mise activation

mise activation (#171, F7; it replaced nvm's per-project Node, its `.nvmrc` auto-install and zsh-nvm), in every zsh
but a plain `zsh -c` (which reads only `.zshenv`; `ssh host cmd` is one, and so is forge-task's `post_merge` in
`zsh -f -c`, which needs none of it): `eval "$(mise activate zsh)"` when `mise` is on `PATH`, after the path
priorities (interactive TTY shells after the plugins too), so the tools of your own mise configuration
(`~/.config/mise` and the explicit mise files of the [runtime policy](bootstrap.md#runtime-policy)) come first and follow
`cd` and each prompt. Without mise (an `access-only` home) it does nothing; `LOOMATIC_MISE_ACTIVATE=0` turns it
off. Rex's CLI (`$REX_BIN_DIR`) stays first. The bootstrap's own tools (mise's Node among them) are links and shims
in `~/.local/bin` and need no activation. It exports `MISE_ACTIVATE_SHIMS=false` unless you exported a value: mise
2026.11's activation otherwise puts its shims directory first, whose shims of the installer's tools shadow the
managed `~/.local/bin` copies the runtime checks require and fail outright in a directory whose `mise.toml` is not
trusted. In this repository's `installer/` directory mise warns that
`installer/mise.toml` is not trusted: it is the installer's list, not a project configuration; `mise trust
--ignore installer/mise.toml` silences it.

## Fresh default branch

Fresh default branch, in interactive TTY shells: starting in, or `cd`-ing
into, a repository's primary checkout (not a linked worktree) on its default
branch runs `git-ff-default` there in the background (fetch, then
`merge --ff-only`; never a stash, reset or branch switch), at most once per
repository every 10 minutes (stamps in `~/.cache/loomatic/ff-default`). Only
local git reads run before the prompt. The next prompt after it advanced
prints one note, such as `main fast-forwarded 3 commits (origin/main)`, and
a failure (fetch failed, diverged, refused, default branch unknown) prints
`fresh main skipped (…)` once, until it succeeds again; otherwise it is
silent. A checkout that another Herdr pane, lane, service or Rex block uses
is left alone (`skipped (in use by …)`, silent here). Off with `LOOMATIC_FF_DEFAULT=0`,
and in agent harness shells (`CLAUDECODE`, `CODEX_THREAD_ID`).
`git-ff-default [--force] [PATH...]` also runs by hand; `lane start` and
`forge-task finish` use it too.

## Neovim

`nvim` targets Neovim `0.12+` with `nvim-treesitter` `main`. Use
`installer/sync setup-nvim` (isolated by default, `--live` after it passes);
read the [Treesitter notes](nvim-treesitter-bootstrap-notes.md) before
changing pins.
