# Bootstrap reference

How `installer/sync.py` selects, installs and validates components; the
[README](../README.md) has the overview and the quick start.

## Commands

```sh
python3 installer/sync.py                      # interactive TUI in a terminal
python3 installer/sync.py install --yes        # non-interactive, platform defaults
python3 installer/sync.py install --yes --skip-dependency-install   # configuration only (the post-merge sync)
python3 installer/sync.py render-contracts [--write]                # check or regenerate the root contracts
```

Prerequisite: a Python 3.11+ as `python3` (`tomllib`). On macOS the system `/usr/bin/python3` is 3.9: install
Homebrew's (`brew install python`) and run the installer with `/opt/homebrew/bin/python3` until the first install
records its own interpreter (below); on an older Python `sync.py` stops with one line naming that fix.

`installer/sync.py` is the entry point (#174, stage 7e): standard library only, it puts its own
`installer/lib/loomatic_installer` (the engine) on `sys.path`, so it needs no uv and no virtual environment. The
manifest is `installer/manifest.toml`; `installer/checks/` holds the runtime probes. `sync.py verify` is
reserved for stage 7f. The one-release forwarding stubs `scripts/bootstrap.py` and `scripts/render_contracts.py`
retired in stage 8a: run `installer/sync.py` (and `installer/sync.py render-contracts`).

### Configuration-only sync

`install --yes --skip-dependency-install` is the configuration-only sync (#171, stage 8.1), the one `forge-task finish`
runs on every machine after a merge (`.agents/forge.toml` `[post_merge]`). Without `--components` it syncs the
machine's recorded selection: the pinned selection or the platform defaults, every installed opt-in component (those
of the dependencies kind too, which keep their skills although their packages are skipped) and the remembered
overlay with its selection, as a full sync of their files with backups of what it replaces. It runs no package
effect: no package list, no pinned CPython (a verified one already in `~/.local/share/loomatic/python` is
used, else the `~/.local/lib/loomatic/python3` link keeps its target while it runs Python 3.11+, else the
installer's own interpreter; never `uv python install`), no `npm ci` of the local Pi packages.
Each skipped effect is one `Configuration only:` line naming the explicit command (run from the checkout) that runs
it: `installer/sync.py install --yes`, `installer/sync.py install --yes --components pi`. antidote is checked on
every run, explicit or not ([antidote](#antidote)): one `antidote (~/.local/share/antidote)` line names the explicit
install when the link to mise's antidote is missing or wrong (on access-only, one `Manual step:` line names the
checkout command when `~/.antidote` is missing or is not checked out at its pinned commit). A dependencies-kind
component the home does not have yet is
neither marked, recorded nor enabled by it.

The install record (`~/.local/state/loomatic/installed.json`) is the machine's selection record: its installed
components and opt-ins, pinned selection, remembered overlay and [profile](#profiles). A record an earlier Loomatic wrote is
migrated in place by the first run: those fields are read as before, and the commit and the dependencies it held are
dropped (the dependencies once read: a component adopting them, `adopts_dependencies`, is recorded by name, and the
retired-tool notices name what to remove). Every install
syncs its whole selection: the partial sync of `--changed-since` and its commit retired in stage 8b (#171), so the
flag is no longer accepted. Package updates (a new pin, a new package-list entry) need an explicit install.

### Profiles

An install runs under a profile, `installer/profiles/<name>.toml` (stage 8f, #171), which the install record keeps:
later installs without `--profile`, the configuration-only sync among them, reapply it, and `--profile NAME` changes it.

- `full` (the default): every component; without `--components` the platform defaults below, with the machine's
  multiplexer backend ([one backend per machine](#one-multiplexer-backend-per-machine)), the pinned selection, the
  installed opt-ins and an overlay's selection; an explicit install runs the package steps.
- `access-only`: a home-only host reached over SSH, without root ([access-only](#access-only-a-no-root-linux-host)).
  `install --yes --profile access-only` syncs the `zsh` component and `bash-login` (a `~/.bash_profile` that reads
  `~/.profile`, then starts zsh, `~/.local/bin/zsh` first, for interactive login shells; a zsh that fails to start
  leaves bash) and nothing else: no package step, fetch or `sudo`, no harness, lane, mux tool or
  service, no write outside the home. `--components` may name only those two; `--dependencies`,
  `--pin-selection`, `--unpin-selection`, `--mux-backend` and an overlay are refused before anything is written. Its
  multiplexer backend is Rex only (`mux_backend = "rex"` in the profile: the owner's selection, not a built-in
  default; no Herdr TUI, no herdr-core). Each missing manual step (zsh, antidote, the Rex Linux server) is one `Manual
  step:` line naming its documented step. The install record lists what the profile syncs (`zsh`, `bash-login`): the
  components and dependencies of a former full install leave it. `forge-task finish` skips a machine whose install record names
  `access-only`, with that reason (`.agents/forge.toml` `[post_merge.skip]`): no fast-forward, post-merge sync or
  package command reaches it; update it by hand (`git pull`, then the same install).

Select components explicitly with `--packages`/`--components` (comma or space
separated, `none` to skip), or with the `LOOMATIC_PACKAGES` environment variable.
`--dependencies` (`LOOMATIC_DEPENDENCIES`) takes only [retired dependency
names](#retired-dependency-names) now: the dependency engine retired (#239), and
each name selects the components carrying it with a deprecation line (the other
knobs: `LOOMATIC_INSTALL_LOCK_TIMEOUT`, `LOOMATIC_PROBE_TIMEOUT`,
`LOOMATIC_REX_AGENT_SETUP`, `LOOMATIC_HERDR_AGENT_SETUP`, and the shell's
`LOOMATIC_FF_DEFAULT` and `LOOMATIC_ZSH_BASH_COMPAT`). Other
commands: `preview` (selection and declared destinations), `doctor` (manifest
and platform state) and `list` (the components); `deps install|doctor` and
`install --deps-only` retired with the dependency engine (#239). `install --home <dir>`
selects a different target home.

`install --mux-backend rex|herdr` writes this machine's multiplexer choice,
`backend` in `${XDG_CONFIG_HOME:-~/.config}/mux/config.toml` (the one `mux
backend set` writes: inside a Rex or Herdr session the session decides, so it
applies outside one; [backend choice](mux.md#backend-choice)), and selects that
backend's component ([one backend per machine](#one-multiplexer-backend-per-machine)).
It is explicit: without it nothing is written, `--yes`, CI and configuration-only
runs never ask, and the interactive selector asks (`m`) only while the
mux component is selected and nothing tells the machine its backend. On Linux,
Herdr is the local terminal UI and Rex a server you drive
from the Rex app or CLI. The write is backed up like an overlay
file; an overlay that installs the same file refuses it.

### One multiplexer backend per machine

Owner decision of 2026-12-16 (#239; [principle 8](principles.md#8-rex-and-herdr-are-peers)): each machine installs and
runs one multiplexer backend, the `rex` or the `herdr` component; the other is an opt-in component. The defaults name
neither: there is no built-in backend. An install without `--components` (and without a pinned selection, which is
what the machine has) adds the backend the machine is told, the first of:

1. `--mux-backend rex|herdr`;
2. the remembered overlay's `~/.config/mux/config.toml`;
3. `backend` in `~/.config/mux/config.toml` (`mux backend set`);
4. the install profile's `mux_backend` (`access-only`: `rex`), the owner's selection for its machines.

Told nothing, the interactive selector asks (`m` cycles not set, rex, herdr; a choice selects its component and
writes the choice), and `install --yes` installs no backend: the rest of the install goes on, and one line says how
to choose (`install --yes --mux-backend rex|herdr`). A backend the home already has (its marker
`~/.local/state/loomatic/<rex|herdr>.installed` or the install record) stays selected on every install without
`--components` (a pinned selection excepted: the pin says what the machine has), so a sync uninstalls nothing: the
development machines keep Herdr installed (and stopped) beside Rex for live smokes. `installer/sync.py verify` probes
only the backends the home has (the record's components, or its profile's `mux_backend`; with no record, the command
on `PATH`) and skips the other, never failing for it; a backend's probe skips its `~/.local/lib/mux` checks where the
record lists no `mux` component (`access-only`'s manual Rex).

Every pin is a package list's (`installer/mise.toml`, `installer/uv-tools.toml`): `mise outdated` and uv report
them; the `pins` command, which compared the manifest's own pins (Worktrunk's last) with upstream, retired with them
(#171, 8d).

```sh
LOOMATIC_PACKAGES="zsh nvim codex git ssh" python3 installer/sync.py install --yes   # headless host
python3 installer/sync.py doctor --components claude
```

### Preview a selection

```sh
python3 installer/sync.py preview
python3 installer/sync.py preview --components pi,claude --home /path/to/home --format json
```

`preview` uses the checkout's `installer/manifest.toml` and the current platform.
It accepts the same component selectors, retired dependency names and environment
overrides as `install`, and adds the components the selection implies. `--home`
(default: `$HOME`; required if unset) only supplies the base for displaying
`~/` paths. Neither that home nor its symlinks are inspected. Preview does not
read installed settings, auth, secrets or install records, run shell or other
commands, probe or download packages, render config, lock or write files.
These limits apply to the bootstrap code, not Python startup or user startup
hooks. Use `preview` without a leading `--` for compatibility with older argument
parsers (Python 3.11, early 3.12).

Text is the default; `--format json` reports the selection and per-component
metadata (with each component's package-list entries). Sync components show the declared roots for
this platform, including any directory deletion policy; other components show
only their manifest summaries and managed categories. Dynamic destinations stay
as templates (`"path": null` in JSON). The report is not an exhaustive action list,
a content diff, a preflight, or a guarantee that an install is safe. It does not
predict live merges, backups, runtime path overrides or installer decisions.

`install --dry-run` still runs the live install planning path. It skips normal
installation writes and the install lock, but planning can read installed
configuration, source `secrets.zsh` and execute probes. It is not an isolation
boundary; use `preview` for a metadata-only view.

### Install behavior

Conflicting pre-existing files are backed up into this run's backup directory,
`~/.local/state/loomatic/backups/<YYYYmmdd-HHMMSS>/`, laid out like the home: a
file the run rewrites is copied there and then replaced in one rename, so it is
never missing; a retired path, or one whose type changes, is moved. A synced
directory with `delete = true` copies each unmanaged path it removes (a removed
directory with its contents, a symlink as a link) into the backup at the same
home-relative path, then removes it in the root swap; the log says it moved to the
backup, a failed run keeps its backup directory (nothing is rolled back: what the
run replaced, removed or retired is there), and a dry run only logs. Excluded
paths are neither removed nor backed up. A
run that backs nothing up creates none, and after a successful run only the 10
most recent run directories are kept (the run names what it removed). Older
`~/.dotfiles-prestow-*` and `~/.dotfiles-backups` directories in the home root
are left alone: remove them by hand. Old
repo-backed symlinks inside managed targets are expanded into real files first,
so machine-local files never land in this checkout. Generated zsh caches
(`~/.zcompdump`) are cleared after sync. antidote rebuilds its static bundle
`~/.zsh_plugins.zsh` only when `~/.zsh_plugins.txt` is newer, and the sync copies
the list with its checkout's modification time: when the zsh component's sync
changes or creates `~/.zsh_plugins.txt`, it moves `~/.zsh_plugins.zsh` and
`~/.zsh_plugins.zsh.zwc` into the run's backup, and antidote rebuilds the bundle
from the new list at the next shell. An unchanged list leaves it (a list you edit
by hand is newer, so antidote rebuilds it itself), and `--dry-run` only logs the move.

One install runs per home at a time: a real run holds
`~/.local/state/loomatic/install.lock` (removed when it ends), and a second one
says it is waiting, waits up to 300 s (`LOOMATIC_INSTALL_LOCK_TIMEOUT`), then
fails; `--dry-run`, `doctor` and `list` take no lock. SIGTERM or SIGHUP during an
install removes its staging directories, releases the lock and exits with 128 +
the signal (143, 129). A failed or stopped install is not rolled back (the
configuration journal retired in stage 8b, #171): every file is written in one
rename, the components synced before it stay synced, what it replaced is in the
run's backup directory, and the next install syncs the rest; one line at the
end says so, naming that directory. A
`~/.bootstrap-config-journal-*` directory a killed install of an earlier
Loomatic left is no longer read: restore what you need from it by hand (its
`index.json` names each path and its copy), then remove it.
Probes (the distro-package check's `pacman -T`) read `/dev/null` and stop after 60 s
(`LOOMATIC_PROBE_TIMEOUT`); a probe that times out is logged by command and
counts as not present. `herdr plugin link` is bounded the same way and logged as
"Herdr server not reachable".
Installers (`mise install`, `uv tool install`, `npm ci`) are not bounded.

The installer never runs sudo or a Linux package manager's install (#171, 8d: the
package-manager and sudo steps retired with git and zsh, their last callers). An
explicit install checks the selected distro packages (git and zsh among the
defaults) and, when one is missing, completes the rest and ends with one line,
`PENDING (distro packages the installer never installs, it runs no sudo): sudo
pacman -S --needed ...`, naming the rerun (`cd <checkout> && python3
installer/sync.py install --yes`); it then exits 75 (pending, which `forge-task
finish` reports as a warning), and a component waiting on the package is not
recorded until then ([Package steps](#package-steps)). Homebrew needs no sudo
(and runs with `HOMEBREW_NO_ASK=1`).

### Pinned selection

A machine that should not carry the defaults (a server without harnesses, a box
that only needs zsh, git and the mux tools) pins its own selection:

```sh
python3 installer/sync.py install --yes --components zsh,git,mux,nvim --pin-selection
```

The run installs that list and records it as the machine's pinned selection
(`pinned_components` in `~/.local/state/loomatic/installed.json`). A pin starts
the record afresh: its components become what this run installed (less those
left pending, as for any install).
Later runs follow the pin instead of the platform defaults:

- `install --yes` (no `--components`) installs the pinned selection; a former
  default the home has (`nvim`, `ssh`) is not added, the pin says what it has.
  The overlay's selection (`[selection]`, `[machines.<label>.selection]`)
  still adds to it, and the components it installed are recorded, so they stay
  synced.
- `install --yes --skip-dependency-install` (the post-merge sync) syncs the pinned
  selection, the recorded opt-in components and the overlay's selection, never an
  unselected default, and runs no package step.
- `install --yes --components LIST` without `--pin-selection` is a partial
  install: it keeps the pin and the commit. Pinning again replaces the pin.
- `install --yes --unpin-selection` forgets the pin and installs the platform
  defaults (it can be combined with `--components`).

A pinned name the manifest no longer has (removed, retired or unknown) stops every install
before anything is written, as in `--components`, except one that pins a valid
list again or passes `--unpin-selection`. `--pin-selection` needs `--components`;
it and `--unpin-selection` exclude each other.

State lives in `~/.local/state/loomatic/` (install record, opt-in markers, backup
runs, install lock). The files that record what the bootstrap owns are the
ownership receipts `.loomatic-managed.json` (`~/.codex/skills/` and the GPU kits
under `~/.local/share/`) and a local Pi package's lock stamp
`node_modules/.loomatic-lock-sha256`; the managed headers say "loomatic" ("Managed
by loomatic bootstrap" in `~/.codex/config.toml`, "Managed Pi CLI shim by loomatic
bootstrap" in `~/.local/bin/pi` and `playwright-cli`), and an overwrite guard takes
only that header as the bootstrap's own.

The project was called dotfiles before it became Loomatic. Its earlier syncs moved
the state, receipts, stamps, headers, hook groups, Herdr plugin ids and lane
variables to their Loomatic names; the bootstrap no longer reads the former ones
([cleanup.md](cleanup.md) lists what may be left in a home). It still drops the managed hook
groups an earlier sync wrote under their former forms on the current interpreter link, so an upgrade never leaves a
second group; since stage 8c (#171) it no longer removes what the rename or a retired component left (the former
interpreter link, hook groups on it, retired files and settings): [cleanup.md](cleanup.md).

The bootstrap needs Python 3.11+ (`tomllib`; on an older one it stops with one line
naming the fix: macOS's `/usr/bin/python3` is 3.9, use Homebrew's). The hooks and
launchers run on one known CPython instead: the minor version pinned in
`.python-version` at the repository root (one `3.<minor>` line), the one CI's
`uv python install` reads too. Every explicit install makes sure it is in
`~/.local/share/loomatic/python` (the configuration-only sync installs nothing: it uses
a verified one already there, [above](#configuration-only-sync)): an interpreter of the
pinned minor already there is used as it is (no reinstall, no network), otherwise
`uv python install <pin> --install-dir ~/.local/share/loomatic/python --no-bin --no-config --no-cache`
installs it there, never in uv's own directory, `~/.local/bin` or the user's default
Python, after the package lists' steps (which bring uv). That uv is the package lists'
`~/.local/bin/uv` (a link into mise's installs, where the agent-shell component puts it
on Linux), else the first `uv` in an absolute `PATH` entry (Homebrew's on macOS), and
it runs without any inherited `UV_*` variable (`UV_CONFIG_FILE` or
`UV_PYTHON_DOWNLOADS_JSON_URL` would replace uv's bundled download checksums even with
`--no-config`). Nothing there is run or installed into while a path segment from the
home down to `~/.local/share/loomatic/python` is a link or not a directory, and an
interpreter there counts only while it resolves inside that directory (uv's own
minor-to-patch link does). The interpreter, run with `-I -B`, must print exactly the one
line asked for (a fresh nonce, `cpython`, its version): CPython, exactly the pinned
minor, at least 3.11, importing the standard-library modules Engram and the
notifier use, within 10 seconds. Then, before it syncs any component, the install points
`~/.local/lib/loomatic/python3` at it, atomically; its preflight refuses a file,
directory or symlinked directory in the way before anything is written. No uv, a failed
or timed-out download, an unreadable or linked directory, or no interpreter that passes
those checks is one warning, never a failed install: the link keeps its current target
while that passes the same checks (any minor from 3.11), was not just rejected and, when
it lies under `~/.local/share/loomatic/python`, resolves inside that directory with no
linked segment (it is not run otherwise; when it is the interpreter running the install,
those checks are answered in process, without running it again), else
(a first install, a dangling or broken link) it gets the interpreter running the install
(a virtual environment's base interpreter; the `python3` on `PATH` instead when it is
that same file, so Homebrew's `/opt/homebrew/bin/python3` follows brew upgrades).
`UV_PYTHON_DOWNLOADS=never` is honored the same way, with a plain line instead of the
warning. A dry run only says which it would do. The installed CPython is like a
dependency: a failed install restores the link, not that directory; a uv run that does
not end with a verified interpreter (a failure, a timeout, a signal) removes what it
created, never through a link: the directory and then each parent this run created
while it is still empty (never recursively, so other programs' files under
`~/.local/share` stay), or only the entries it added to one that was there; a newer
patch release comes only with a new pin or once the directory is removed. Moving the pin is a repository change: `.python-version` (CI
follows it) and a new install on each machine.
Nothing reads the link earlier syncs kept at the former path `~/.local/lib/dotfiles/python3` any more; no install
removes it (since stage 8c, #171) or the hook groups an earlier sync wrote on it: [cleanup.md](cleanup.md).
Every managed hook (Engram, the root notifier, the lane session hook) and the Pi extensions run on it, never
on the `python3` first on `PATH`, and fail closed with one line naming the fix when it
is missing or not an executable file (Antigravity's Engram hook answers with that line
as an injected message instead: memory never blocks a session). The Python launchers
the install copies into `~/.local/bin` (`lane`, `lane-heavy`, `mux*`, `herdr-*`,
`via-mac-egress`, `wt-hydrate`, `git-ff-default`, `discord-bot`, `rex-app-settings`) start on
it directly: their installed copy's first line is `#!<home>/.local/lib/loomatic/python3`
(the link, not its target, so a new pin needs no new launcher) where the repository copy
has `#!/usr/bin/env python3`, which keeps running from the checkout; a home whose link
path cannot be a `#!` line (whitespace or a control character, over 127 bytes) keeps the
env line, and `--home` is made absolute first, so no launcher gets a relative `#!` line. Shell
wrappers (`agent-memory`, `pi-memory`, the `rex` shim) are copied as they are and name
the link themselves. The comparison with the repository (a repeat install's backup
decision) reads an installed launcher with that first line as its source form. A launcher (or a Herdr plugin) started on a
Python older than 3.11 anyway runs again on the link once, or stops with one line.

None of them writes bytecode: the hook commands and the launchers set `sys.dont_write_bytecode` before importing
their modules, and the install compiles nothing (the checked-hash compile of the installed trees retired with the
lane authority guard, #167, whose every hook call it served).

If the link is missing or dangling (an interrupted first install, a Homebrew Python
removed after an upgrade), a root session is never blocked, and one command from the Loomatic checkout restores it:

```sh
python3 installer/sync.py install --yes --skip-dependency-install   # macOS: /opt/homebrew/bin/python3 ...
```

or, when an install cannot run, the link alone:
`mkdir -p ~/.local/lib/loomatic && ln -sfn <absolute path of a Python 3.11+> ~/.local/lib/loomatic/python3`.
Both are in the line the hooks print. Since stage 8a (#171) that line names `installer/sync.py` (before it, the
removed `scripts/bootstrap.py` stub): the first sync after it rewrites every managed hook command that embeds the line
(the Engram hooks of Claude Code and Codex among them), replacing the earlier form, never doubling it, so Codex may ask
once to trust its hooks again.

### Legacy cleanup

What an earlier sync or a retired component may have left in a home, and what the retirement code before stage 8c
(#171) would have removed, is in [cleanup.md](cleanup.md), each item with its removal command.

### Retired: Ghostty and the tmux profile

The `ghostty` and `tmux` components (and the Linux `ghostty-font` dependency) are gone;
Rex and Herdr are the terminals. A removed component never syncs again, and since stage 8c (#171) no install removes
what it left: the last managed `~/.tmux.conf`, Ghostty config and `ghostty.installed` marker are removed by hand
([cleanup.md](cleanup.md)). Ghostty.app, an installed CaskaydiaCove font and the `tmux`
binary are never uninstalled. `tmux` is no longer a dependency at all: the GPU kits
(`colab-llm`, `vast-llm`, `azure-llm`), its last users, run their Pi jobs with `mux-job`
([GPU kit jobs](pi-harness.md#gpu-kit-jobs)), and their former shared runner
`~/.pi/agent/packages/pi-gpu-common/tmux-job.ts` is removed by hand like the files above. A tmux
installed earlier (Homebrew, distribution package) stays: remove it yourself if nothing else needs it.
Each install writes the
install record without the component and dependency names the manifest no longer
has.

### Retired: delta, glow, Elixir, gh-dash, lnav and jless

The opt-in `delta` component (git-delta as the git and lazygit pager) is gone; git
falls back to its standard pager and lazygit to its own diff. As with Ghostty, what delta installed is removed by
hand ([cleanup.md](cleanup.md)): `~/.config/delta/gitconfig` and `~/.config/delta/lazygit.yml`, the
`delta.installed` marker and the pinned release directory `~/.local/share/delta/0.23.0` with its `~/.local/bin/delta`
link. A shell that inherits the overlay's `LG_CONFIG_FILE` from a process started before the sync drops it. A
Homebrew `git-delta` or a distro `delta` is never uninstalled.

The opt-in `glow` component (Markdown viewer) is gone too: read lane briefs, result
files and runbooks in Neovim (`nvim -R FILE`) or
`less`. Its last managed `glow.yml` (at `~/Library/Preferences/glow/` on macOS, `~/.config/glow/` on Linux), the
`glow.installed` marker and the pinned `~/.local/share/glow/3.1.0` with its `~/.local/bin/glow` link are removed by
hand ([cleanup.md](cleanup.md)). A Homebrew or distro `glow` stays,
and so do glow's own log directory (`~/Library/Caches/glow`, `~/.cache/glow`) and
an empty `~/.local/share/glow`: remove them by hand if you like.

Elixir is no longer a default dependency on any platform (`elixir` and
`lsp-elixir` are gone), and Neovim has no ElixirLS server, Elixir parser or
Elixir indent any more. The ElixirLS release Loomatic unpacked itself (`~/.local/share/elixir-ls/v0.31.1`, with its
`~/.local/bin/elixir-ls` link; installed where no Homebrew or `yay` copy was available) is removed by hand
([cleanup.md](cleanup.md)). A package manager's Elixir, Erlang or ElixirLS, and an ElixirLS that
Mason installed, are never uninstalled: the first install after this change
prints the removal command for each copy it finds, for example on macOS

```sh
brew uninstall elixir-ls elixir
brew uninstall erlang   # Homebrew refuses while another formula needs it
nvim --headless "+MasonUninstall elixir-ls" +qa   # only if Mason installed it
```

and on Linux `sudo apt-get remove elixir` (`sudo dnf remove elixir`,
`sudo pacman -Rs elixir`, `yay -Rs elixir-ls elixir`). ElixirLS's Mix cache
(`~/Library/Caches/mix/installs` on macOS, `~/.cache/mix/installs` on Linux) and
the installed Elixir tree-sitter parser are not Loomatic's either: remove them by
hand (`:TSUninstall elixir` in Neovim).

The opt-in `gh-dash` component (GitHub dashboard) is gone; use `gh pr list`,
`gh pr status` and `gh issue list`. Its last managed `~/.config/gh-dash/config.yml`, the former
`~/.local/bin/gh-dash-diff-pager`, the `gh-dash.installed` marker and the pinned `~/.local/share/gh-dash/4.27.0` with
its `~/.local/bin/gh-dash` link are removed by hand ([cleanup.md](cleanup.md)). gh-dash's
own state and cache, and a Homebrew `gh-dash` or `gh` extension, stay.

The opt-in `lnav-jless` component (lnav and jless) is gone: `mux-job log` and `tail -F`
follow the mux-job logs, and `jq` (in the harnesses' toolbelt, the `agent-shell` component) reads
JSON. The `lnav-jless.installed` marker and the pinned `~/.local/share/lnav/0.14.1` and `~/.local/share/jless/0.9.0`
with their `~/.local/bin/lnav` and `~/.local/bin/jless` links are removed by hand ([cleanup.md](cleanup.md)).
lnav's own configuration and state (`~/.config/lnav`, `~/.lnav`) and a Homebrew
or distro lnav or jless stay.

### Retired: chafa and yaml-tools

`chafa` (terminal image previews) is no longer a default dependency: nothing in Loomatic uses it (the former Yazi
component previewed images with its own previewer). `yaml-tools` is gone too: it installed yamllint and PyYAML into the
user's Python with `pip install --user --break-system-packages` (or the distribution's packages on Linux);
the default `yamllint` is now a standalone pinned uv tool, and no Loomatic script imports PyYAML. Neither is
ever uninstalled: an unmanaged `~/.local/bin/yamllint` (the pip script's link) moves to the bootstrap backup
when the pinned yamllint installs, and the first install after this change, while the install record still
names them, prints the removal command for each copy it finds, for example

```sh
brew uninstall chafa
python3 -m pip uninstall --break-system-packages yamllint PyYAML   # keep PyYAML if your scripts import yaml
sudo apt-get remove chafa yamllint python3-yaml                    # Linux (dnf, pacman and yay likewise)
```

### Retired: yazi

The opt-in `yazi` component and its pinned `yazi` dependency (file manager) are gone. What it installed is removed by
hand ([cleanup.md](cleanup.md)): the last managed `~/.config/yazi/yazi.toml`, the `yazi.installed` marker and the
pinned release directory `~/.local/share/yazi/26.9.1` with its `~/.local/bin/yazi` link; a Homebrew or distribution
`yazi`, yazi's own state and cache, and an empty `~/.config/yazi` or
`~/.local/share/yazi`, stay too: remove them by hand if you like. Each install writes the
install record without the `yazi` names. An overlay `[selection]` (or `--components`/`--dependencies`) still
naming `yazi` stops the install before anything is written, saying it was removed: drop it from the selection.

### Retired: lane ownership, `mux handoff` and the foreground advice

Lane ownership enforcement, `mux handoff` and the warn-only foreground advice are gone (#159). What they installed
(`~/.local/lib/mux/mux_lane/ownership.py`, `~/.local/lib/mux/mux_dispatch/handoff.py`,
`~/.local/lib/mux/foreground_advice.py`, `~/.pi/agent/packages/loomatic-core/foreground-advice.ts`) and the foreground
advice's hook group in `~/.claude/settings.json` and `~/.codex/hooks.json` are removed by hand since stage 8c (#171):
[cleanup.md](cleanup.md).

### Retired: the lane authority guard

The lane authority guard is gone (owner decision D1, #167): its text guard, exec-time shims, pre-push hook, hook
groups, Pi bridge and lane capabilities (`lane start --allow`, `lane allow`), and the bytecode compile of the
installed trees that served its hooks. Its package `~/.local/lib/mux/lane_auth/` is removed by hand
([cleanup.md](cleanup.md)), and the `mux_lane` sync drops the lane shims. For one release
`~/.local/lib/mux/lane_authority.py` stays as an always-allow stub: harness sessions and lanes started before the
sync still run the guard's hook (a framed hook refuses an answer without the guard's token) or its pre-push hook.
The guard's hook groups (Claude Code, Codex, Antigravity's `loomatic-lane-authority`) and
`~/.pi/agent/packages/loomatic-core/lane-authority.ts` are removed by hand since stage 8c (#171):
[cleanup.md](cleanup.md).

### Retired: `mux-layout` and `herdr-layout`

The pane arranger is gone (owner decision, #251): panes are arranged in the Rex and Herdr apps. The next sync drops its Herdr key bindings (`~/.config/herdr/config.toml`) and the Rex "Layout…" action
(`~/.config/rex/init.lua`); its commands `~/.local/bin/mux-layout` and `~/.local/bin/herdr-layout` and its modules
(`mux_layout_plan.py`, `mux_layout_presets.py`, `mux_rex/layout.py` and `mux_herdr/layout.py` under
`~/.local/lib/mux`) stay until removed by hand: [cleanup.md](cleanup.md).

### Retired: tfswitch

The opt-in `tfswitch` component (Terraform version switcher, mise `github:warrensbox/terraform-switcher` 1.21.0) is
gone (#255): Terraform comes from mise, per project ([Runtime policy](#runtime-policy)). tfswitch was a version manager
installed by a version manager, and its one global `terraform` link let a pane or lane switch the version under another.
What it installed is removed by hand ([cleanup.md](cleanup.md)): the `tfswitch.installed` marker, its mise install with
its `~/.local/bin/tfswitch` link, and the Terraform versions and `terraform` link tfswitch itself wrote; a Homebrew
`tfswitch` stays too. Each install writes the install record without the name. A `--components` list, a pinned
selection or an overlay `[selection]` `components` still naming `tfswitch` stops the install before anything is
written, saying it was removed; the former dependency name `tfswitch` in an overlay's `dependencies` (or
`--dependencies`) still loads, selects nothing and prints one deprecation line: drop it.

### Overlay: your machine-local files from a repository of your own

The machine-local files Loomatic reads but never writes (the contract profile,
the lane routing table, the `*.local` overrides) can live in a directory of your
own, typically a private Git repository kept outside this checkout, and be
installed by the bootstrap on every machine:

```sh
python3 installer/sync.py install --yes --overlay ~/src/my-overlay --overlay-machine box2
python3 installer/sync.py install --yes --overlay ~/src/my-overlay --dry-run   # the plan, nothing written
```

The overlay holds `loomatic-overlay.toml`, mapping each target to a file in the
overlay (paths relative to it):

```toml
format = 1

[files]                                    # every machine
"~/.config/loomatic/profile.toml" = "profile.toml"
"~/.gitconfig.local" = "gitconfig.local"
"~/.ssh/config.local" = "ssh/config.local"

[machines.box2.files]                      # only with --overlay-machine box2
"~/.config/mux/routing.toml" = "box2/routing.toml"
"~/.gitconfig.local" = "box2/gitconfig.local"   # wins over [files] for this target

[selection]                                # every machine: opt-in items to install with the defaults
components = ["posting", "discord", "kubernetes-azure", "toolkit"]   # toolkit: the people tools

[machines.box2.selection]                  # only with --overlay-machine box2; added to [selection]
components = ["lazydocker", "harlequin"]
```

The optional `[selection]` names the opt-in components you
want on your machines, so a new machine gets them from the overlay rather than
from a `--components` list typed by hand:

- **Adds, never removes.** An install without `--components`/`--packages` (or
  `LOOMATIC_PACKAGES`) installs the platform defaults plus `[selection]`
  `components` plus, with `--overlay-machine <label>`, that label's
  `[machines.<label>.selection]` `components`. An
  explicit list still wins, as without an overlay: `--components claude`
  installs claude only (`default` there means the platform defaults, without
  the selection). The interactive selector starts with the selection ticked.
- **Checked like the rest.** `[selection]` and every
  `[machines.<label>.selection]` (the other machines' too) may hold only
  `components` and `dependencies`, lists of names; a component name the manifest does not
  know stops the install before anything is written, listing the valid ones
  (`all`, `default` and `none` are not names here); a name Loomatic removed
  (such as `yazi`) stops it too, saying so and naming its "Retired" section
  above, so drop it from the selection. A component the manifest
  renamed (`renamed_from`) is accepted by its former name and installed under
  its current one. `dependencies` may name only a former dependency name or
  alias that moved to the package lists (`[retired.dependencies]` in
  `installer/manifest.toml`, such as `kubectl` or the former `kubernetes-azure`
  alias; the dependency engine retired, #239); any other name stops the install
  like an unknown component, and so does one in `--dependencies` (`Unknown
  selection item: NAME`). A retired name is accepted there and in
  `--dependencies` with one `Deprecated:` line on stderr each: it selects the
  component that carries it now (`kubernetes-azure`), or nothing when it became
  a manual step (`az-log-analytics`), unless `--components` or `--dependencies`
  chooses the run's selection; name the component in `components`
  instead. A label matching no `[machines.<label>]` table, whether it
  holds `files`, `selection` or both, is refused as for the files.
- **When a selection change lands.** The remembered overlay is reread on every
  install without `--components` and `--dependencies`: the configuration-only
  post-merge sync syncs a newly selected component's files (a dependencies-kind
  one waits for its packages), and the next explicit install
  (`python3 installer/sync.py install --yes`) installs the selected components' packages.
  Once installed it is in the install record, and later configuration-only
  syncs keep it current. Removing a name from the selection uninstalls nothing.

Allowed targets (any other is refused; `ALLOWED_TARGETS` in
`installer/lib/loomatic_installer/bootstrap_app/overlay.py` is the list):

| Target | New file mode | Checked as |
|---|---|---|
| `~/.config/loomatic/profile.toml` | 0644 | the contract profile (`contracts/profile.example.toml`) |
| `~/.config/mux/routing.toml` | 0644 | TOML; installed under `$XDG_CONFIG_HOME/mux/` when that is set (it must be inside the home) |
| `~/.config/mux/config.toml` | 0644 | TOML with `backend = "rex"` or `"herdr"`: the machine's multiplexer outside a Rex or Herdr session ([backend choice](mux.md#backend-choice)); under `$XDG_CONFIG_HOME/mux/` when set |
| `~/.codex/config.local.toml` | 0600 | TOML |
| `~/.config/loomatic/billing.local.toml` | 0644 | the billing overrides of Claude Code and Antigravity (`installer/lib/loomatic_installer/billing_config.py`): one table per harness, only their billing settings ([billing settings](orchestration-routing.md#billing-settings)) |
| `~/.ssh/config.local` | 0600 | text (a new `~/.ssh` is created 0700) |
| `~/.gitconfig.local` | 0644 | text |
| `~/.config/direnv/direnvrc` | 0644 | text; under `$XDG_CONFIG_HOME/direnv/` when set. Your direnv helper functions, for example one that exports a per-project tool config directory, called by a one-line `.envrc`: paths only, no secrets |
| `~/.config/direnv/direnv.toml` | 0644 | TOML; under `$XDG_CONFIG_HOME/direnv/` when set. direnv's `[global]` options. Avoid a `[whitelist]` prefix covering shared repository trees: any collaborator could then run code in your shell on `cd` |
| `~/.config/mise/config.toml` | 0644 | TOML; under `$XDG_CONFIG_HOME/mise/` when set. mise's global config: your default runtime versions and settings ([Runtime policy](#runtime-policy)); Loomatic ships none |

- **Never secrets.** `~/.config/zsh/secrets.zsh`, auth stores (`auth.json`,
  `~/.claude.json`, `~/.netrc`, `~/.git-credentials`), credentials directories
  (`~/.aws`, `~/.azure`, `~/.kube`, `~/.gnupg`, `~/.config/gh`...), SSH keys and identities,
  sessions, and any target or source whose name looks like a secret, token,
  credential, password or key are refused by name before any file is read; a
  source holding a private key is refused too. Errors name the file, never its
  content, and the install prints only paths. Keep secrets in
  `secrets.zsh` and `~/.ssh`, filled in by hand on each machine.
- **Checked before anything is written.** The manifest (every machine's
  section), each source (a regular file inside the overlay, reached through no
  symlink, at most 1 MiB, UTF-8) and its content (the profile schema, TOML) are
  checked first; any refusal stops the install with nothing changed. An overlay
  inside this repository is refused, and so is a machine label (passed or
  remembered) that matches none of the manifest's `[machines.<label>.files]`
  tables, rather than installing only `[files]` there; with no machine table at
  all, a label installs the common `[files]`.
- **Copied, backed up.** The files are copied (never linked) after the hooks'
  Python link and before the components sync, so the contracts render with the
  overlay's profile and the Codex config merges its `config.local.toml` in the
  same run. A target whose content changes is backed up into the
  run's backup directory first; an identical one is left untouched; a symlink at
  a target is replaced by a file, never followed; a replaced file keeps a
  stricter mode it had. The `*.local` templates are seeded only where the
  overlay wrote nothing.
- **Dependents follow.** When the overlay changes the profile, the installed
  harness components rendering a root contract (claude, codex, pi, antigravity:
  those whose contract is in the home) are synced in the same run even if not
  selected, a changed `config.local.toml` syncs codex and a changed `billing.local.toml` syncs claude and
  antigravity, so
  `python3 installer/sync.py render-contracts --installed` agrees afterwards.
- **Remembered.** A successful run stores the overlay's path (and the
  `--overlay-machine` label) in `~/.local/state/loomatic/installed.json`; every
  later install without `--overlay`, the configuration-only sync after a merge
  included, reapplies it (pull your overlay repository yourself first).
  `--overlay none` forgets it, leaving its installed files in place; a
  remembered overlay that moved stops the install until you pass the new path
  or `none`. Dry runs apply and record nothing.

Platform runbooks: [macOS](macos-bootstrap-runbook.md),
[Linux](linux-bootstrap-runbook.md).

## Components

`installer/manifest.toml` is the source of truth. Default on macOS and Linux, with the machine's backend, `rex` or
`herdr`, from its choice ([one backend per machine](#one-multiplexer-backend-per-machine); on Linux `rex` syncs no
files: it installs the pinned `rex` server binary and runs `rex skill setup`):

| Component | Source | Installs to |
|---|---|---|
| `zsh` | `dotfiles/zsh/` | `~/.zprofile`, `~/.zshenv`, `~/.zshrc`, `~/.zsh_plugins.txt` (the plugins antidote loads), `~/.p10k.zsh`, `~/.config/zsh`, on macOS only an empty `~/.hushlogin` (login(1) then prints no "Last login" line in new terminals; #275); zsh itself and antidote (mise's `http:antidote`, linked at `~/.local/share/antidote`) from the package lists ([Package sources](#package-sources)); on access-only antidote is a manual step ([antidote](#antidote)) |
| `rex` | `dotfiles/rex/`, `tools/helpers/bin/{rex,rex-app-settings}` | macOS: `~/.config/rex/init.lua`, `~/.config/rex/app-settings.toml` with `~/.local/bin/rex-app-settings`, the `~/.local/bin/rex` CLI shim and Rex.app from the `rex-app` cask; Linux: the pinned `rex` binary; both: `rex skill setup` (Rex's `rex` skill and SessionStart hook for Claude Code, Codex and Pi) ([Rex runbook](rex.md)) |
| `git` | `dotfiles/git/`, `tools/helpers/bin/agent-aware-ssh-sign`, `tools/mux/bin/git-ff-default` | `~/.gitconfig`, `~/.local/bin/agent-aware-ssh-sign`, `~/.local/bin/git-ff-default`; git itself from the package lists |
| `codex` | `dotfiles/codex/.codex/` | managed files in `~/.codex` |
| `pi` | `dotfiles/pi/`, `tools/helpers/bin/safe-run` | managed files in `~/.pi/agent`, `~/.config/rpiv-ask-user-question/config.json`, Pi helpers in `~/.local/bin` |
| `claude` | `dotfiles/claude/` | managed files in `~/.claude` |
| `antigravity` | `dotfiles/antigravity/` | managed files in `~/.gemini` ([Antigravity](antigravity.md)) |
| `herdr` | `dotfiles/herdr/.config/herdr/`, `tools/mux/bin/herdr-{service,job}`, `tools/helpers/bin/via-mac-egress`, `tools/mux/herdr-plugins/` | `~/.config/herdr/config.toml`, `~/.local/bin/herdr-service`, `~/.local/bin/herdr-job`, `~/.local/bin/via-mac-egress`, the `autoname` and `laneguard` plugins (`~/.local/share/herdr/plugins/`) |
| `mux` | `tools/mux/bin/`, `tools/mux/lib/` | `~/.local/bin/lane`, `lane-heavy`, `mux-service`, `mux-job`, `mux`, `~/.local/lib/mux` (with the Herdr library `herdr_shared.py` and `herdr_events.py`; [neutral commands](mux.md)) |
| `orchestration` | `skills/orchestration/` | shared skill for Pi/Codex (`~/.agents/skills`) and Claude, the Codex lane hooks in `~/.codex/hooks.json` (Antigravity gets its copy from the `antigravity` component) |
| `engram-memory` | `tools/engram/` (`bin/agent-memory`, `hooks/`, `lib/`), `skills/engram-memory/` | `agent-memory` CLI, hooks and skill for Codex and Claude |
| `worktrunk` | `dotfiles/worktrunk/`, `tools/helpers/bin/wt-hydrate` | `~/.config/worktrunk/config.toml`, Worktrunk hooks for Claude and Codex, `~/.local/bin/wt-hydrate`; `wt` 0.84.0 from `installer/mise.toml` (every harness component installs it too) |

Opt-in former defaults, kept where a home already has them: `install --yes` without `--components` also syncs a
component marked `former_default` when its marker exists or the install record names it, with no overlay change, and
the configuration-only sync keeps it current like every installed opt-in; a fresh home gets it only from the
overlay's `[selection]` or `--components`.

| Component | Source | Installs to |
|---|---|---|
| `nvim` | `dotfiles/nvim/` | `~/.config/nvim`; from the package lists ([Package sources](#package-sources)), `ripgrep fd uv`, Node 24.24.0 (its npm language servers run on it), the Neovim toolchain (Neovim, the tree-sitter CLI, the C compiler, `make unzip tar curl`), `lazygit`, the default language servers, StyLua and `ruff` ([Language servers](#language-servers)) |
| `ssh` | `dotfiles/ssh/` | `~/.ssh/config` |

Opt-in: `colab-llm` ([Colab runbook](colab-llm.md); formerly `colab-qwen`, whose directories its next sync moves: [the rename](colab-llm.md#6-updating-and-removing)), `vast-llm`
([Vast.ai runbook](vast-llm.md)), `azure-llm` ([Azure GPU runbook](azure-llm.md)) (the three GPU kits' Pi
packages run each launcher job with `mux-job`, from the default `mux` component: [GPU kit jobs](pi-harness.md#gpu-kit-jobs)),
`bash-login` (`dotfiles/bash/.bash_profile` to `~/.bash_profile`, the [access-only profile](#profiles)'s login wiring),
`kubernetes-azure` ([Kubernetes on Azure](#kubernetes-on-azure-opt-in)), `herdr-app` ([Herdr desktop app on macOS; herdr-core on Linux is a manual step](herdr.md#herdr-app-and-herdr-core)),
`discord` ([Discord bot CLI](discord.md)),
`browser-debug` ([Playwright CLI](browser-tools-and-process-lifecycle.md)), `semgrep` (Semgrep with local rules),
`posting` ([API client](posting.md)),
`lazydocker` and `harlequin` ([container and SQL TUIs](lazydocker-harlequin.md)),
`toolkit` (the people tools, [above](#install-behavior) and in the [package lists](#package-sources)), `lsp-extra`
(the opt-in language servers, [Language servers](#language-servers)), and the stack-specific tools `pandoc`, `act`, `psql`, `redis-cli`, `hadolint`, `ty`, `bash`, `1password-cli` and
`dive` ([Opt-in tools](#opt-in-tools)).
The configuration-only sync keeps an opt-in component current only where
it is installed: the install record names it, or its installed marker exists.
The marker is `~/.local/state/loomatic/<component>.installed`, written by the
install only (the manifest check enforces it), never a config path the tool or
another installer can create on its own (a tool may write a default config on
first launch). A component installed before this rule and missing from the install
record is no longer found: install it once with `--components <name>`.
A component that now carries what used to be a plain dependency names it in
`adopts_dependencies` (`browser-debug` adopts `playwright-cli`, `semgrep` adopts
`semgrep`): a home whose install record lists every one of them has the
component, so the configuration-only sync keeps it (and its skill) without a new
install; the manifest check allows only former dependency names
`[retired.dependencies]` maps to the opt-in component there.

Tool instructions come with their tool. An opt-in component may carry a whole
shared skill (`[optional.<skill>] component = "<name>"` in
`skills/selection.toml`): `discord`, `browser-debug` (component
`browser-debug`), `semgrep` (component `semgrep`) and `api-probes` (component
`posting`). Every harness sync (Claude, Codex, Pi, Antigravity) installs the
skill where the component is installed (selected in the run, its marker, its
record entry or an adopted dependency) and retires it elsewhere: an exact copy
goes to the bootstrap backup, an edited copy stays and is reported. Selecting
such a component alone (`--components browser-debug`) also syncs the installed
harnesses in the same run, so the skill arrives at once. A dependencies-kind
component (`browser-debug`, `semgrep`, `lazydocker`, `toolkit`, `kubernetes-azure`) is only
its packages: with `--skip-dependency-install` one the home does not have yet
is neither marked, recorded nor enabled (one it has stays, with its skill). No contract and no always-installed skill says "if
installed"; the contracts keep only tool-neutral rules (static analyzers with
local rules only).
To have opt-in items on every machine of yours without typing them, list them
in your overlay's [`[selection]`](#overlay-your-machine-local-files-from-a-repository-of-your-own).

There are no dependencies (#171, 8d; the dependency engine retired in #239): the default `git` and `zsh` components
bring git and zsh, the machine's backend component the Herdr TUI (`herdr`) or, on Linux, the pinned Rex server and CLI
binary (`rex`), so a Linux machine can be a Rex host, all from the [package lists](#package-sources). Loomatic installs what its defaults and the agents need, and nothing for people
alone; everything else is opt-in, through the overlay's
[`[selection]`](#overlay-your-machine-local-files-from-a-repository-of-your-own), `--components` or `--dependencies`:
- the `nvim` component brings, from the package lists, the editor's toolchain, `lazygit`, the default language
  servers, StyLua and `ruff` ([Language servers](#language-servers)); the `lsp-extra` component the opt-in ones;
- the `toolkit` component is the people tools (`bat glances watch direnv tree pv lazygit gitleaks`), from the
  [package lists](#package-sources); where it is installed, the shared skills have agents scan staged changes with
  gitleaks and read glances once in JSON (#264), and leave the interactive ones to people;
- `full` and `base`, the former aliases, are retired names now ([Retired dependency
  names](#retired-dependency-names)): naming `full` selects the `agent-shell`, `browser-debug`, `git`, `herdr`,
  `nvim`, `toolkit` and `zsh` components, which carry its former git, zsh, agent toolbelt, Playwright CLI, Herdr TUI,
  editor toolchain (`curl` included), `ruff` and people tools, and `base` the same but `browser-debug`; nvm, also in
  both, retired for mise's Node;
- stack-specific tools ([Opt-in tools](#opt-in-tools)).

A home installed before the minimal defaults keeps what it has: the install record lists the former default
components, so `nvim` and `ssh` stay synced (its former dependencies are read once, for the components adopting
them, and dropped); nothing is uninstalled. A new machine gets them only from its overlay (`[selection]`
`components = ["nvim", "ssh", "toolkit", "agent-shell", "browser-debug", "git", "herdr", "zsh"]` restores the former
default set, which the retired `dependencies = ["full"]` still selects with a deprecation line).
Harness components also pull their own CLIs (Worktrunk, Claude Code, Codex, agy and Pi, with the Node it runs on, from
`installer/mise.toml`, [package sources](#package-sources)) and imply the `agent-shell` component (the
manifest's `implies`: selecting a harness selects it too, and an install says so in one `Implied components` line), the
agent toolbelt every root contract names: the search tools (`ripgrep fd jq fzf gh`), the shell tools (`uv yq shellcheck
shfmt actionlint ast-grep glab`) and the implementation skill's focused checks (`timeout yamllint`), from the
[package lists](#package-sources). Validation refuses an `implies` cycle and an implied component that is not of the
`dependencies` kind (one that syncs files would otherwise join a configuration-only sync unasked). A configuration-only
sync (`--skip-dependency-install`) keeps an implied component the home already has (`Implied components: also
keeping`) and installs, marks and records none it lacks (`Configuration only: implied components not installed`);
their package-list entries are among the skipped ones. The contracts send
agents shell-first with bounded output (`rg -l/-c/-m`, `| head`), `fzf
--filter` for fuzzy names, no TUIs, ast-grep for structural search and rewrites;
fff (MCP search index) and RTK (output-rewriting hook) were evaluated and not
adopted. Package-list dependencies install in one transaction per package
manager. Notable install paths:

- Node 24.24.0 is `installer/mise.toml`'s `node` key (F7: nvm retired), selected by every component that runs an
  `npm:` key (`pi`, `nvim`, `lsp-extra`, `browser-debug`), installed before them by `mise install --locked` and linked
  from `~/.local/bin` with `npm` and `npx`. Its consumers run it by its resolved path (`<mise data>/installs/node/
  24.24.0/bin/node`), never through shell startup: the managed `~/.local/bin/pi` and `~/.local/bin/playwright-cli`
  shims, `pi install` of Pi's pinned extensions and the local Pi packages' `npm ci` (that Node's npm, its `bin`
  first on `PATH`). nvm is no longer installed or used; an existing `~/.nvm`, and the earlier `npm install -g
  --prefix ~/.local` copies of Pi and the Playwright CLI under `~/.local/lib/node_modules`, stay until you remove
  them. The install that no longer needs them names the `rm -rf` once: while `~/.local/bin/pi` or `playwright-cli`
  still run on them (the post-merge configuration-only sync installs no mise package), the notice names the explicit
  install that moves them (`installer/sync.py install --yes --components pi,browser-debug`) and no removal, and that
  install, deciding from the shims' former targets and the copies on disk, names it.
- On macOS `timeout` comes from Homebrew `coreutils`, which links it unprefixed
  and g-prefixes only the tools macOS already has; `gnubin` stays off `PATH`, so
  the BSD tools are not shadowed. Linux already ships it in `coreutils`.
- The `toolkit` component's tools come from the [package lists](#package-sources): `bat` 0.27.0, `direnv` 2.38.2,
  `lazygit` 0.68.0 (`nvim`'s too) and `gitleaks` 8.30.1 (secret scanning: `gitleaks git` over history, `gitleaks git
  --staged` or `gitleaks dir` before a commit) from `installer/mise.toml`, locked in `installer/mise.lock`, linked from
  `~/.local/bin`; `glances` 5.0.0, a standalone system monitor no Loomatic code depends on (agents read it once in JSON), from `installer/uv-tools.toml`
  (#249: it replaces `btop`, which no list names any more; an installed `btop` stays); `watch`, `tree` and `pv`
  unpinned, from `installer/Brewfile.optional` on macOS (`brew bundle --no-upgrade` keeps an installed version) and the
  distribution on Linux (`watch` is `procps-ng`; checked, a missing one named with its `sudo pacman -S` and exit 75).
  The bootstrap installs only the CLIs and adds no hook or CI job. A former archive install's `~/.local/bin` link moves to the run's
  backup; its `~/.local/share/<tool>/<version>` directory is left for manual removal.
- The `agent-shell` component's toolbelt comes from the [package lists](#package-sources) (rows 29, 30, 32-34, 39,
  65-70, 73 and 74), the same pins on macOS and Linux (#249): uv 0.13.9, yq 4.54.3, ast-grep 0.51.3, glab 1.131.0,
  shellcheck 0.11.0, shfmt 3.14.1, actionlint 1.7.12, ripgrep 16.0.0, fd 10.5.2, fzf 0.76.0, jq 1.8.2 and gh 2.107.0
  from `installer/mise.toml`, linked from `~/.local/bin`; `timeout` is `coreutils`, from `installer/Brewfile` on macOS
  and the distribution on Linux (checked, a missing one named with its `sudo pacman -S` and exit 75). ast-grep links
  without its `sg` alias, which collides with the Linux `sg` command (F10). `check_agent_shell_tools.py` probes the
  pins as floors, so a newer copy of your own first on `PATH` passes too. A Homebrew or distribution copy installed
  before #249 stays: see [Copies from Homebrew or the distribution](#copies-from-homebrew-or-the-distribution). The
  checksum-verified archive installs and the `gh` release fallback retired: mise replaces a former archive link of a
  toolbelt tool (moved to the run's backup).
- `ruff` comes with the `nvim` component from `installer/uv-tools.toml` (row 71): `uv tool install ruff==0.17.7` on
  Python 3.13 with `--exclude-newer`, in `~/.local/share/uv/tools/ruff` and linked from `~/.local/bin/ruff`. The
  bootstrap installs the CLI only and configures no project for it.
- `yamllint` 1.38.0 (the YAML linter the implementation skill's focused checks run) comes with the `agent-shell`
  component from `installer/uv-tools.toml` (row 73): an exact uv tool (`--exclude-newer 2026-01-14T00:00:00Z`), linked
  from `~/.local/bin/yamllint`; uv itself is mise's (#249), and runs before it in the same install. The opt-in `semgrep` component's Semgrep 1.186.0 likewise (row 83, `--exclude-newer 2026-11-19T00:00:00Z`).
- The `nvim` component's Neovim and tree-sitter CLI are mise pins (rows 23 and 24, #249): `aqua:neovim/neovim` 0.12.7
  and `aqua:tree-sitter/tree-sitter` 0.26.13, on the minor lines the Neovim config's health check and `setup_nvim.py`
  require (`0.12+`, `0.26.1+`) and its parser pins were checked with; a minor bump is a change of its own
  ([nvim-treesitter notes](nvim-treesitter-bootstrap-notes.md)). The tree-sitter release is a single binary, so
  `~/.local/bin` also gets its platform-named file (`tree-sitter-linux-x64`, `tree-sitter-macos-arm64`, ...) beside
  the `tree-sitter` link.
- On Linux, as on macOS, Claude Code, Codex, agy, Worktrunk and `herdr` always
  install their pinned, checksum-verified artifacts under `~/.local` (Pi its
  locked npm package, on mise's Node).

### Language servers

Neovim enables a server only while its executable is on `PATH` (Mason's `bin` counts), so each one below works as soon
as it is installed and costs nothing where it is not. They come from the package lists ([Package
sources](#package-sources), rows 47-61 and 63) on an explicit install only: the defaults with the `nvim` component, the
stack-specific ones with the opt-in `lsp-extra` component. mise installs its keys with `mise install --locked` and links
their executables into `~/.local/bin`; each `npm:` key is the exact package locked through aube (its whole dependency
graph in a sidecar under `installer/.mise/locks`), its `minimum_release_age` the former npm `--before` cutoff, and runs
on the `node` on `PATH`: mise's Node 24.24.0, which `nvim` and `lsp-extra` install first and link into `~/.local/bin`.

| Neovim server(s) | Source and pin | Selection |
|---|---|---|
| `basedpyright` (types, hover) | mise `npm:basedpyright` 1.39.9 | `nvim` |
| `ruff` (lint, format, imports) | uv `ruff==0.17.7` (`installer/uv-tools.toml`) | `nvim` |
| `lua_ls` | mise `aqua:LuaLS/lua-language-server` 3.19.4 | `nvim` |
| `marksman` | mise `aqua:artempyanykh/marksman` 2026-02-08 (its releases are named by date) | `nvim` |
| `ts_ls` | mise `npm:typescript` 7.0.2 and `npm:typescript-language-server` 5.3.0 | `nvim` |
| `html`, `cssls`, `eslint`, `jsonls` | mise `npm:vscode-langservers-extracted` 4.10.0 (one package for the four) | `nvim` |
| `bashls` (ShellCheck diagnostics) | mise `npm:bash-language-server` 5.8.1 | `nvim` |
| `dockerls` | mise `npm:dockerfile-language-server-nodejs` 0.15.0 | `nvim` |
| `docker_compose_language_service` | mise `npm:@microsoft/compose-language-service` 1.0.0 | `nvim` |
| `yamlls` | mise `npm:yaml-language-server` 2.0.0 | `nvim` |
| `taplo` | mise `github:tamasfe/taplo` 0.10.0 (four sha256 in `mise.toml`, F10) | `nvim` |
| (Lua formatter) | mise `github:JohnnyMorganz/StyLua` 2.6.0 | `nvim` |
| `rust_analyzer` | manual: `rustup component add rust-analyzer` (the toolchain's version; needs rustup) | your own step |
| `gopls` | mise `go:golang.org/x/tools/gopls` 0.25.0, built with your Go (needs Go) | `lsp-extra` |
| `terraformls` | mise `aqua:hashicorp/terraform-ls` 0.39.1 (releases.hashicorp.com) | `lsp-extra` |
| `postgres_lsp` | mise `github:supabase-community/postgres-language-server` 0.28.2 | `lsp-extra` |
| `tailwindcss` | mise `npm:@tailwindcss/language-server` 0.16.0 | `lsp-extra` |

The opt-in servers are never downloaded by Mason, which only fills in a missing default server or tool (and `lemminx`
and `prettierd`, which the bootstrap does not install). Install them on a machine that has their stacks, Go first for
gopls (or name `lsp-extra` under `components` in an overlay `[selection]`), and rust-analyzer by hand where you have
rustup:

```sh
python3 installer/sync.py install --yes --components lsp-extra
rustup component add rust-analyzer
```

The former dependency names (`lsp`, `lsp-extra`, `lsp-markdown`, `lsp-web`, `lsp-js-ts`, `lsp-lua`, `lsp-python`,
`lsp-bash`, `lsp-docker`, `lsp-compose`, `lsp-yaml`, `lsp-toml`, `stylua`, `lsp-go`, `lsp-terraform`, `lsp-sql`,
`lsp-tailwind`, `lsp-rust`) are retired: an overlay `[selection]` or `--dependencies` naming one selects the component
now carrying it (`nvim` or `lsp-extra`; `lsp-rust` nothing, it is a manual step) and logs one `Deprecated:` line per
name, until you move it under `components` (`[retired.dependencies]` in `installer/manifest.toml`).

`postgres_lsp` is the Postgres language server (PostgreSQL is the database the skills and Harlequin target): `sqlls`
(`sql-language-server` 1.7.1, its last release) does not install on Node 24, since its `sqlite3`
dependency has no prebuilt binary there and its bundled node-gyp fails to build one.

### Opt-in tools

Stack-specific tools are opt-in components, one per tool, outside every default: install one on the machines that
need it with `install --yes --components <names>`, or list them under `components` in your overlay's
[`[selection]`](#overlay-your-machine-local-files-from-a-repository-of-your-own) (per machine under
`[machines.<label>.selection]`), never in this manifest; an explicit install (`install --yes` with the overlay) keeps
them current there afterwards (the post-merge sync installs no package). They come from the
[package lists](#package-sources): the pinned ones from `installer/mise.toml` (`mise install --locked`, checked against
`installer/mise.lock`) or `installer/uv-tools.toml`, the unpinned ones from `installer/Brewfile.optional` on macOS and
the distribution (`installer/linux-packages.txt`, checked, never installed with `sudo`) on Linux.

| Component | Tool | macOS | Linux |
|---|---|---|---|
| `pandoc` | document converter; no LaTeX engine | mise `github:jgm/pandoc` 3.14 | same |
| `act` | GitHub Actions run locally in Docker (needs a running Docker) | mise `aqua:nektos/act` 0.2.99 | same |
| `psql` | PostgreSQL client for databases outside Docker | Homebrew `libpq` (keg-only, put on `PATH` by `env.zsh`) | distro `postgresql-libs` |
| `redis-cli` | Redis/Valkey client for servers outside Docker | Homebrew `redis` (not started) | distro `valkey` (`valkey-cli`, and its `redis-cli` link) |
| `hadolint` | Dockerfile linter | mise `aqua:hadolint/hadolint` 2.16.1 | same |
| `ty` | Astral's Python type checker | uv tool `ty==1.4.0` (`exclude-newer 2026-12-11T00:00:00Z`) | same |
| `bash` | bash 4+ on macOS (`/bin/bash` is 3.2) | Homebrew `bash` | nothing (the distribution's bash) |
| `1password-cli` | 1Password CLI `op` | mise `http:1password-cli` 2.43.0 ([1password-cli](#1password-cli)) | same |
| `dive` | Docker image layer explorer, beside `lazydocker` | mise `aqua:wagoodman/dive` 0.13.1 | same |

Loomatic never runs `op`: nothing probes it, signs in or reads a secret with it. The stack-specific language servers
are opt-in too, through the `lsp-extra` component ([Language servers](#language-servers)), and so are `k9s`, `stern`
and `argocd`, through the `kubernetes-azure` component. Everything above at once, for example:

```sh
python3 installer/sync.py install --yes --components \
  kubernetes-azure,lsp-extra,pandoc,act,psql,redis-cli,hadolint,ty,bash,1password-cli,dive
```

The same set as an overlay selection:

```toml
[selection]
components = ["kubernetes-azure", "lsp-extra", "pandoc", "act", "psql", "redis-cli", "hadolint", "ty", "bash",
              "1password-cli", "dive"]
```

### Retired dependency names

When a group's packages move to the package lists (#171, stage 8a), its former dependency names and aliases become
opt-in components. `installer/manifest.toml`'s `[retired.dependencies]` maps each former name to the components that
carry it now (an empty list: a documented manual step). `--dependencies` and an overlay's `[selection]` `dependencies`
still accept a retired name: it selects those components, and the install prints one deprecation line on stderr
naming the new spelling, for example:

```text
[bootstrap] Deprecated: overlay: [selection] dependencies: 'dive' is no longer a dependency: the package lists install it with the component dive (docs/bootstrap.md, "Package sources"), selected instead; name dive in [selection] components and drop 'dive'
```

No alias is left (the dependency engine, its aliases and default dependencies retired in #239): `full` and `base`
named only git and zsh at the end, which moved to the git and zsh components (#171,
8d), so both are retired names and select the `agent-shell`, `git`, `herdr`, `nvim`, `toolkit` and `zsh` components,
`full` also `browser-debug`:

```text
[bootstrap] Deprecated: --dependencies: 'full' is no longer a dependency: the package lists install it with the components agent-shell, browser-debug, git, herdr, nvim, toolkit, zsh (docs/bootstrap.md, "Package sources"), selected instead; name agent-shell, browser-debug, git, herdr, nvim, toolkit, zsh in --components and drop 'full'
```

Node's former names (#171, F7): `nvm` selects the `pi` component (its Node is mise's `node` now, which `pi`, `nvim`,
`lsp-extra` and `browser-debug` bring), `pi-coding-agent` the `pi` component, `playwright-cli` the `browser-debug`
component (which a home that recorded it keeps) and `curl` the `nvim` component. No component is Node alone, so
`nvm` keeps mapping to `pi`, its main former user: a selection naming `nvm` without `pi` (a pinned machine's
`--components zsh,git --dependencies nvm`) gets the whole Pi harness, as its deprecation line says; drop `nvm` there,
or name `nvim`, `lsp-extra` or `browser-debug` for Node without Pi. `full` and `base` bring Node through `nvim`.

Move the names from `dependencies` to `components` in your overlay when convenient; any other name (the former
selectors `all` and `default` included) still fails closed before anything is written: in an overlay with the valid
retired names listed, in `--dependencies` with `bootstrap error: Unknown selection item: NAME` (a name Loomatic removed,
such as `tmux`, names its "Retired" section instead), the error an unknown dependency always raised. `preview` shows
the components a retired name selects. `doctor` selects no component: for a retired name it checks nothing, and the
line names the install command instead, for example `...; doctor checks no component for a --dependencies name, so
nothing is selected for it; install it with installer/sync.py install --yes --components kubernetes-azure`. The command line wins over an overlay as everywhere else: with `--components` or
`--dependencies` (or their environment knobs) given, the components an overlay's retired names select are not added,
and their lines say so (`...; --dependencies (or LOOMATIC_DEPENDENCIES) chooses this run's dependencies, so this run
adds none of them for it; ...`). A name given twice is one name (one line), and `none` among `--dependencies` selects
nothing, a retired name's components included. A home whose install record lists every former dependency a
component adopts (`adopts_dependencies`) counts as having that component, so its selection carries over.

| Former name | Now selects |
|---|---|
| `toolkit`, `bat`, `btop` (glances in its place, #249), `watch`, `direnv`, `tree`, `pv`, `gitleaks`, `lazygit` | the `toolkit` component |
| `full`, `base` (the former aliases) | the `agent-shell`, `git`, `herdr`, `nvim`, `toolkit` and `zsh` components (`full` also `browser-debug`) |
| `agent-shell`, `agent-search`, `agent-checks` (the former aliases), `uv`, `yq`, `shellcheck`, `shfmt`, `actionlint`, `ast-grep`, `glab`, `ripgrep`, `fd`, `fzf`, `jq`, `gh`, `timeout`, `yamllint` | the `agent-shell` component (which every harness also implies) |
| `semgrep` | the `semgrep` component |
| `pandoc`, `act`, `psql`, `redis-cli`, `hadolint`, `ty`, `bash`, `1password-cli`, `dive` | the component of the same name |
| `tfswitch` | nothing: its component retired, Terraform comes from mise per project ([Retired: tfswitch](#retired-tfswitch)) |
| `kubernetes-azure`, `kubectl`, `helm`, `kubelogin`, `k9s`, `stern`, `argocd`, `azure-cli` | the `kubernetes-azure` component |
| `az-log-analytics` | nothing: a manual step ([az-log-analytics](#az-log-analytics)) |
| `lsp`, `lsp-markdown`, `lsp-web`, `lsp-js-ts`, `lsp-lua`, `lsp-python`, `lsp-bash`, `lsp-docker`, `lsp-compose`, `lsp-yaml`, `lsp-toml`, `stylua` | the `nvim` component |
| `nvim` (the former alias), `neovim`, `tree-sitter`, `c-compiler`, `make`, `unzip`, `tar`, `ruff` | the `nvim` component |
| `lsp-extra`, `lsp-go`, `lsp-terraform`, `lsp-sql`, `lsp-tailwind` | the `lsp-extra` component |
| `lsp-rust` | nothing: a manual step ([Language servers](#language-servers)) |
| `claude-code`, `codex-cli`, `antigravity-cli` | the `claude`, `codex` and `antigravity` components (default harnesses whose CLIs come from `installer/mise.toml`) |
| `herdr`, `rex`, `herdr-app` | the component of the same name (`rex`: its server binary on Linux only) |
| `rex-app` | the `rex` component (Rex.app's cask on macOS) |
| `git`, `zsh` | the component of the same name (a default: the Brewfile on macOS, the distro check on Linux) |
| `worktrunk` | the `worktrunk` component (a default; every harness component installs `wt` too) |
| `herdr-core` | nothing: a manual step on Linux ([Full profile, Arch-family Linux](#full-profile-arch-family-linux)) |

Each group's pull request adds its own former names to the table (one line per key, sorted).

### Kubernetes on Azure (opt-in)

`kubernetes-azure` syncs no files: it installs the AKS toolchain at exact pins, the same on macOS and Linux
(x64/ARM64), from the package lists ([package sources](#package-sources), rows 10-17) on an explicit install only:

- kubectl 1.37.4, helm 4.3.3, kubelogin 0.2.22 (`aqua:Azure/kubelogin`), k9s 0.60.0 (the cluster TUI), stern 1.35.0
  (multi-pod log tailing) and the Argo CD CLI `argocd` 3.6.6 are `installer/mise.toml` keys, installed with `mise
  install --locked`: their official release artifacts, checked against the sha256 `installer/mise.lock` records for
  macOS arm64/x64 and Linux x64/arm64 (the same digests the former archive installs verified), linked from
  `~/.local/bin`. mise itself comes from `installer/Brewfile` on macOS; on Linux a missing mise is reported with
  `sudo pacman -S --needed mise` and the run exits 75.
- azure-cli 2.94.1 is the `installer/uv-tools.toml` entry: `uv tool install --python 3.13 --exclude-newer
  2026-12-09T00:00:00Z --with pip==26.3 azure-cli==2.94.1`, linked from `~/.local/bin/az` (pip, because `az extension
  add` runs it in az's environment). `az upgrade` is not used.
- The log-analytics extension 1.0.0b3 (for `az monitor log-analytics query`) is a manual step: the
  [az-log-analytics](#az-log-analytics) wheel, checked against its sha256, then `az extension add --source`.

kubelogin is Azure/kubelogin (the AKS credential plugin; its `--login azurecli` uses az), never int128's OIDC plugin
of the same name, which is what a bare `kubelogin` names in mise's registry, Homebrew core and the AUR (F11, pinned by
`installer/tests/test_package_lists.py`). `~/.local/bin` must come before the system and Homebrew directories on
`PATH`: a Homebrew or distro copy of a tool stays installed and shadowed, and a different `~/.local/bin/<command>`
moves to the run's backup (a former
archive install's link included; its `~/.local/share/<tool>/<version>` directory stays, unused: remove it by hand). k9s,
stern and argocd write no config here: k9s skins and `~/.config/argocd` contexts stay user-owned, and `argocd login`
is yours to run. Nothing logs in or touches a kubeconfig: `az login`, `~/.azure` and `~/.kube` stay user-owned.
Moving a pin is a repository change: a mise key's in `installer/mise.toml`, then `mise lock` with the oldest mise in use
(never `--upgrade`); azure-cli's in `installer/uv-tools.toml`. An overlay or `--dependencies` that still names the
former dependencies (`kubectl`, `helm`, `kubelogin`, `k9s`, `stern`, `argocd`, `azure-cli`, `az-log-analytics`) or the
former `kubernetes-azure` alias selects this component instead, with a deprecation line.

```sh
python3 installer/sync.py install --yes --components kubernetes-azure
```

## AI harnesses

Pi, Claude Code, Codex and Antigravity run as **root sessions only**: coherent work is done
directly, and every delegated lane, same or different harness, is a separate root
CLI session through Rex or Herdr. Native subagents are disabled in all of them. Worktrunk
places separate writers in separate worktrees, with one naming and path convention
([Worktrunk policy](orchestration.md#worktrunk)); the coordinating root owns scope,
questions, verification and cleanup. Engram is the only memory; native Codex and
Claude memories are off.
The harnesses share one set of method skills from `skills/`.

Harness and herdr versions are exact pins, identical on macOS and Linux, always
from the pinned official artifacts (SHA-256 verified; Pi's npm package locked through aube in `installer/mise.lock`)
with self-updates off. Only the bootstrap-managed copy satisfies a pin:
Homebrew, distro or self-installed copies stay shadowed, even at the same version
([pinned harnesses](#pinned-harnesses)).

| Harness | Default model set in | Runbook |
|---|---|---|
| Pi 1.9.1 | `dotfiles/pi/.pi/agent/settings.json` | [Pi harness](pi-harness.md) |
| Claude Code 2.1.341 | `dotfiles/claude/.claude/settings.json` | [Claude Code](claude-code.md) |
| Codex 0.177.1 | `dotfiles/codex/.codex/config.toml` | [Codex](codex.md) |
| Antigravity CLI 1.5.28 | `dotfiles/antigravity/.gemini/antigravity-cli/settings.json` | [Antigravity](antigravity.md) |

The shipped model and effort values are the author's choices; set your own in those files.
Which models a harness offers depends on the account you sign in with.

Shared pieces: [Herdr preferences](herdr.md),
[root-only orchestration](orchestration.md),
[shared Engram memory](pi-engram-memory.md),
[browser tools and process lifecycle](browser-tools-and-process-lifecycle.md).
Bootstrap never logs in, buys usage, runs paid prompts or starts/restarts Rex or Herdr;
logins stay user-owned.

### Pinned harnesses

Pins exist so every machine runs the same versions. Claude Code 2.1.341, Codex
0.177.1, Pi 1.9.1, Antigravity CLI (agy) 1.5.28 and Worktrunk 0.84.0
are exact on macOS and Linux alike, always from the pinned official artifacts.
Claude Code, Codex, agy and Worktrunk come from `installer/mise.toml` ([package sources](#package-sources);
Worktrunk as `aqua:max-sixty/worktrunk`, with the `worktrunk` component and every harness): an explicit install
runs `mise install --locked`, each archive checked against `installer/mise.lock`'s sha256, and links their
executables from `~/.local/bin` (a different `~/.local/bin/<command>`, such as the former
`~/.local/share/worktrunk/0.84.0` link, moves to the run's backup; the former directory stays, yours to remove);
`check_claude_runtime.py`, `check_antigravity_runtime.py` and `check_worktrunk_runtime.py` check
the pinned version (agy's also that `~/.local/bin/agy` links into mise's install). Pi 1.9.1 is `installer/mise.toml`'s
`npm:@earendil-works/pi-coding-agent` key (its npm graph locked through aube, `minimum_release_age` 2026-12-11), on
mise's Node 24.24.0: `~/.local/bin/pi` is a managed shim that runs its `cli.js` on that Node's resolved path, the same
on every machine, never the `PATH`'s, a project's or nvm's Node, with `PI_SKIP_VERSION_CHECK=1`; a former managed shim
(on nvm's Node) is rewritten in place.
Any other copy is not trusted, even at the pinned version: an older, newer or
unmanaged one is reported and replaced, and a different `~/.local/bin/<command>`
moves into the run's backup directory under
`~/.local/state/loomatic/backups/`, never deleted in place. Package-manager and
self-installer copies (Homebrew casks and formulae such as
`pi-coding-agent` on macOS, distro or AUR packages on Linux, Codex's standalone
package, Claude Code's native-installer versions, the former `~/.local/share/claude-code`,
`codex` and `antigravity` archive installs) are not uninstalled; they stay
shadowed, so a package upgrade or an updater never decides what runs, and `bootstrap.py doctor` lists each pin with
the managed path and the shadowed copies under "Pinned versions". herdr 0.9.5 is no longer such a pin: it is the
`herdr` component's `installer/mise.toml` entry, linked from `~/.local/bin/herdr` ([Package sources](#package-sources)).

Self-updaters are off through each tool's own documented setting: Claude Code
`env.DISABLE_AUTOUPDATER` in `~/.claude/settings.json`, Codex
`check_for_update_on_startup = false` plus the app-server daemon's
`updater.autoUpdateEnabled = false`, agy `AGY_CLI_DISABLE_AUTO_UPDATE=true` from
the managed zsh env. The Codex app-server daemon's own package copy is
reselected at the pin with `codex app-server daemon update --from-cli --yes`
when a daemon exists ([Codex](codex.md)). herdr and Pi only announce updates, and
a Homebrew or distro package upgrade only changes the shadowed copies.
Moving a pin is a repository change followed by a bootstrap on every machine.

## Package sources

**Status: the installer's behavior (#171); antigen (row 38) retired for antidote by #256, from mise since #262.** The package lists and the steps that read
them exist; the first 8a pull requests moved rows 6, 7 and 9 (posting, lazydocker, harlequin), rows 10-17 (the
kubernetes-azure toolchain, az-log-analytics to a manual step), the language servers, rows 47-61 and 63 (row 51,
lsp-rust, became a manual step), and the optional toolkit, rows 8, 31, 35, 36, 43 to 46, 62, 72 and 75 to 82 (the
`toolkit` component and the opt-in tools; lazygit for `nvim` too), the Rex and Herdr binaries, rows 2, 3, 40
and 42 (the Herdr TUI with the `herdr` component, the Rex Linux server with the `rex` component, the Herdr app cask
with `herdr-app`; row 3, herdr-core on Linux, became a manual step), and the editor tooling, rows 22-28 and 71 (with
the `nvim` component; row 25 on macOS, the Xcode Command Line Tools, a manual step; row 22's `curl` dependency retired
with nvm, its last other reason), and the agent toolbelt, rows 29, 30, 32-34, 39, 65-70, 73 and 74 (the `agent-shell` component every
harness implies), with row 83 (semgrep). The harness CLIs, rows 1, 4 and 5
(codex-cli, claude-code, antigravity-cli), moved too, and so did Node with its consumers, rows 18, 19 and 37 (Pi with the
`pi` component, playwright-cli with `browser-debug`, both on mise's `node`, which replaced nvm, F7). Stage 8d (D7)
retired the installer code no dependency used any more: the `download-binary`, `package-list` and `npm-global` methods
and the pins report's PyPI lookup and cutoff column, then, when the last four rows moved (git and zsh, rows 20 and 21,
with the git and zsh components; the rex-app cask, row 41, with `rex`; Worktrunk, row 64, from mise's
`aqua:max-sixty/worktrunk` with the `worktrunk` component and every harness), the package-manager and `sudo` steps,
the `brew-cask` and `archive-release` methods, the version and pin probes and the `pins` report. Antigen (row 38), the
manifest's last dependency, became the manual step F5 names in stage 8f (antidote replaced it in #256, a manual step
too, until #262 put it on mise for the full profile), and the `download-file` method left with it:
no dependency has an installer any more, and the manifest refuses one. #249 then moved the command-line tools
Homebrew or the distribution still supplied to mise wherever a checksummed release exists (the agent toolbelt, the
editor's tools, the toolkit's bat, direnv and lazygit, pandoc, the 1Password CLI, and uv on macOS), so macOS and Linux
get the same pins without `sudo`, and replaced btop with glances. This section
is the inventory those pull requests cite: one row per managed dependency of the manifest (83), its source per platform and
profile, the rules behind each choice, and the manual prerequisites in bootstrap order. The pins, the default and
opt-in split and the platforms checked (macOS, and Arch-family Linux for the distro packages) are the author's
defaults; a fork changes them in the package lists.

### Source rules

Each row has exactly one source per platform:

1. **Pinned items** (an exact version in the manifest) come from **mise on macOS and Linux alike** (F1), so the
   exact pin and its checksum hold everywhere; a Brewfile cannot pin versions. Python tools come from
   **`installer/uv-tools.toml`**, pinned, with `exclude-newer`.
2. **Unpinned items** come from **`installer/Brewfile`** (default selection) or **`installer/Brewfile.optional`**
   (opt-in) on macOS, and from a **distro package** listed in **`installer/linux-packages.txt`** on Linux. The
   installer never runs `sudo`: it checks the list, prints the exact install command for what is missing and exits
   75.
3. **Command-line tools from mise wherever a checksummed release exists** (#249): an aqua, github or `http:` key
   whose lock entry has a sha256 for every platform, even when the item has no minimum (ripgrep, jq, pandoc). What
   stays a system package: mise itself; git, zsh, bash, curl, coreutils, tar, make, unzip, tree, procps-ng (watch),
   pv and the C compiler (`base-devel`), the system's own tools other packages and the installer's prerequisites
   build on; the database clients `libpq`/`postgresql-libs` and `redis`/`valkey` (the owner keeps them as they are);
   and the casks (Rex.app, the Herdr app). The installer itself needs only Python, git (the checkout) and, for its
   package steps, Homebrew or pacman and then mise, all before `mise install`; none of the moved tools runs earlier.
4. **A tool's own install command** (`az extension add`, `rustup component add`), a self-updating vendor build or
   an item with no verified source is a **documented manual prerequisite** (F3, F5, F8): the installer runs no
   tool's installer and downloads nothing itself.
5. **access-only** (a no-root Linux host without mise, the 8f profile) covers only zsh, antidote, the zsh
   configuration and the Rex Linux server (its one backend, #239); each binary there is a manual step, applied where
   absent.

Legend: `BF` = `installer/Brewfile`, `BFO` = `installer/Brewfile.optional`, `mise` = an `installer/mise.toml` key at
the version shown, `uv` = an `installer/uv-tools.toml` entry, `distro` = `installer/linux-packages.txt` (manual
`sudo` install, checked), `manual` = a step in [bootstrap order](#bootstrap-order), `n/a` = not on that platform,
`—` = outside that profile.

### Package steps

A component names the package-list entries it needs in `installer/manifest.toml`, per list: `packages = { brew =
[...], distro = [...], mise = [...], uv = [...] }` (lazydocker: `mise = ["aqua:jesseduffield/lazydocker"]`, with `brew
= ["mise"]` and `distro = ["mise"]` for mise itself). An explicit `installer/sync.py install`, before any configuration is written, runs for the selected components only,
in this order:

1. macOS: `brew bundle install --no-upgrade` with a temporary Brewfile of the selected lines of `installer/Brewfile`
   and `Brewfile.optional` (Homebrew missing stops the run, naming <https://brew.sh>). A cask line adopts an app
   already in `/Applications` (`brew bundle` installs casks with `--adopt`), and one whose conflicting cask Homebrew
   already has is left out with one line (`rex-app` while `$HOMEBREW_PREFIX/Caskroom/rex-app@snapshot` exists).
2. Linux: the distro-package check, `pacman -T` on the selected entries of `installer/linux-packages.txt` (a `mise`
   in `~/.local/bin` or on PATH satisfies the `mise` entry). The installer never runs `sudo`: what is missing ends the
   run with one `PENDING` line naming `sudo pacman -S --needed <packages>` and the rerun, and exit 75 (forge-task's
   pending), everything else synced. Without pacman the packages are named for your own package manager, with the
   same exit. A component whose package step waits on them (a missing distro entry of its own, or a mise entry
   while mise is missing) is neither marked nor recorded as installed unless the home already had it, and the
   rerun names it with `--components` (and the run's `--dependencies`) when it is not a default, since an install
   without `--components` would not select it.
3. `mise install --locked <keys>` with `installer/mise.toml` as mise's only configuration (`MISE_GLOBAL_CONFIG_FILE`,
   `mise.lock` beside it): `MISE_CONFIG_DIR` is an empty temporary directory (no `~/.config/mise/conf.d` or
   `settings.toml`), `MISE_SYSTEM_CONFIG_FILE` a missing file in it, `MISE_CEILING_PATHS` stops the config search
   at it, `MISE_CONFIG_FILE`, `MISE_ENV`, `MISE_OVERRIDE_CONFIG_FILENAMES`, `MISE_OVERRIDE_TOOL_VERSIONS_FILENAMES`
   and `MISE_SETTINGS` are dropped, and mise runs from an empty directory so no project configuration joins. Each
   key's executables (`mise bin-paths`) are then linked into `~/.local/bin`: a link to another version under mise's
   installs (`MISE_DATA_DIR/installs`, symlinked parents resolved) is replaced, any other file there moves to the
   run's backup; a `~/.local/bin` link left dangling into mise's installs (a `mise uninstall`, an executable a new
   version dropped) is removed, and no other link or file. With `--home` other than your own (compared resolved),
   mise's data, cache and state directories go under that home.
4. `uv tool install --python <python> --exclude-newer <cutoff> [--with <pin>...] <package>` for each selected entry of
   `installer/uv-tools.toml`, into `~/.local/share/uv/tools`, linked from `~/.local/bin`; without `--force`, so a
   `~/.local/bin` executable uv does not manage stops the run instead of being replaced.

After linking a tool that #249 moved off Homebrew or the distribution, the install names each copy of its
executables still on `PATH` outside the home ([Copies from Homebrew or the
distribution](#copies-from-homebrew-or-the-distribution)); it removes none.

The configuration-only sync (`--skip-dependency-install`, the post-merge) runs none of them and says so in one
`Configuration only: package lists skipped` line; a dry run logs the commands and checks nothing. The preflight
refuses a selection whose lists disagree with the manifest or `mise.lock` (an entry missing, an entry no component
names, a key without its backend or an exact version, an `os` value mise does not know (`darwin` for `macos`), a lock
entry without a sha256 for one of its platforms, an `npm:` key without a `minimum_release_age` timestamp or whose
lock entry lacks its aube sidecar (a `.mise/locks` directory beside `mise.lock` with `package.json` and
`aube-lock.yaml`, and its sha256 digest), a lock format that is not an integer from 1 to 4, a uv tool without an exact
pin, Python and cutoff; a `go:` key needs no download sha256: Go checks the module against its checksum database);
`installer/tests/test_package_lists.py` holds the moved rows to exactly this table.

### mise rules

- **`mise install --locked` only, never an unlocked install** (F10). It fails closed: a checksum mismatch stops the
  install (`Checksum mismatch … Expected … Actual`), and so does an edited npm sidecar (`digest mismatch`).
- **Committed files:** `installer/mise.toml`, `installer/mise.lock` and the npm sidecars
  `installer/.mise/locks/npm-<package>/<version>/{package.json,aube-lock.yaml}`. The lock covers `macos-arm64`,
  `macos-x64`, `linux-x64` and `linux-arm64`.
- **Lock with the oldest mise in use.** mise 2026.11.8 reads lockfile format 4 at most, and a newer mise writes
  format 5 for a new lock, which the older one refuses. A format-4 lock installs `--locked` on newer mise unchanged
  (it only warns). Never run `mise lock --upgrade`; a test keeps `lockfile_version <= 4` until every machine's mise
  reads 5.
- **npm tools** (F6) use mise's npm backend through its embedded installer (aube). The sidecars record each tool's
  whole dependency graph with an sha512 per tarball, and `--locked` replays it without resolving again. Each `npm:`
  key has a `minimum_release_age` equal to the manifest's former `npm install --before` date: it gates the whole
  transitive graph at lock time, exact pins included. This replaces `npm --before`.
- **`http:` keys** (F4: antigravity-cli, the Linux Rex server, since #249 the 1Password CLI and since #262 antidote,
  whose tag archive is the same file on every platform) carry a `url` and a `checksum = "sha256:…"` per platform, kept
  by hand at each pin bump (the manifest's sha256 today).
- **Exact versions:** dotted numbers, or the full date of a project that names its releases by date (marksman's
  `2026-02-08`); never a prefix, a range or `latest`.
- **taplo 0.10.0** (F10) has four per-platform `checksum` values in `mise.toml`: its release assets publish no
  digest. **ast-grep** has `filter_bins = ["ast-grep"]` (every platform), so its `sg` alias never shadows Linux's
  `/usr/bin/sg`.
- **Explicit backends, never a registry short name** that resolves to another upstream or to an unaudited first
  backend: `aqua:Azure/kubelogin`, never bare `kubelogin` (int128's OIDC plugin, as Homebrew core's `kubelogin` is;
  F11, pinned by a test); `aqua:max-sixty/worktrunk` (the registry's first backend is `packslip:`).
- **Provenance is checked at lock time only** (cosign or GitHub attestations, where the lock records one), so `mise
  lock` runs on a trusted machine and every lock diff is reviewed. Each download is checked against the lock's
  sha256 at install.
- **glab**'s aqua spec lists no versions: its exact pin is bumped by hand (`mise lock --bump` and `mise outdated`
  skip it). **gopls** builds with the host's Go and the Go checksum database; Go itself is the user's.
- Tests isolate every `MISE_*` directory, even for `mise --version`.

### Copies from Homebrew or the distribution

The tools #249 moved to mise may still be installed from Homebrew or the distribution on a machine set up before it.
The installer never removes them: after linking a moved tool into `~/.local/bin`, an explicit install logs each copy
of its executables on `PATH` outside the home, with the command that removes its package when it can tell (Homebrew's
formula from its `Cellar` path, the `1password-cli` cask from its `Caskroom`, pacman's owner from `pacman -Qqo`, a
read-only query); it runs none of them. The zsh configuration puts `~/.local/bin` just ahead of the first system or
Homebrew directory in every login and interactive shell, whether the inherited `PATH` lacks it or has it behind them
(a nested login shell after `brew shellenv`), so mise's copy wins while the entries the caller put in front (a lane's
guard shims, a virtualenv) stay there. A login shell also undoes macOS's `path_helper` (`/etc/zprofile`), which moves
the system directories ahead of an inherited `PATH`: `.zshenv` remembers the inherited order and `env.zsh` puts the
entries that preceded the first system directory back in front (none on a plain login, whose `PATH` starts with one).
`ssh host cmd` is the exception: it appends `~/.local/bin` after the system directories (see `.zshenv`).

Once an explicit install has linked them (`ls -l ~/.local/bin`), the former copies can go, each only if nothing else
of yours needs it (both package managers refuse to remove a package another one requires):

```sh
# macOS (Homebrew)
brew uninstall actionlint ast-grep bat btop direnv fd fzf gh glab jq lazygit lua-language-server marksman neovim \
  pandoc ripgrep shellcheck shfmt tree-sitter-cli uv yq
brew uninstall --cask 1password-cli
# Arch-family Linux (pacman); uv, yq, ast-grep and glab were mise's there already
sudo pacman -Rs actionlint bat btop direnv fd fzf github-cli jq lazygit lua-language-server marksman neovim \
  pandoc-cli ripgrep shellcheck shfmt tree-sitter-cli
```

Leave out any name your package manager says is not installed. Nothing in Loomatic runs btop any more; glances, the
`toolkit` component's uv tool, is a standalone monitor in its place.

### Inventory

The default or opt-in column is the full profile's selection; versions are the manifest's pins.

| # | Dependency | Selection | macOS (full) | Linux (full) | access-only | Verification and notes |
|---|---|---|---|---|---|---|
| 1 | codex-cli | default (codex) | mise `aqua:openai/codex` 0.177.1 | same | — | Lock sha256 |
| 2 | herdr-app | opt-in (herdr-app), macOS | BFO cask `herdr-app` | n/a | n/a | Unpinned; updates itself |
| 3 | herdr-core | opt-in (herdr-app), Linux | n/a | manual (F3) | — | Unpinned; Herdr's install, then `hc update` |
| 4 | claude-code | default (claude) | mise `aqua:anthropics/claude-code` 2.1.341 | same | — | Lock sha256; the GitHub release tarballs |
| 5 | antigravity-cli | default (antigravity) | mise `http:antigravity-cli` 1.5.28, `rename_exe = "agy"` | same | — | F4: url and sha256 per platform |
| 6 | posting | opt-in | uv `posting==2.11.1` | same | — | PyPI, `exclude-newer` |
| 7 | lazydocker | opt-in | mise `aqua:jesseduffield/lazydocker` 0.25.2 | same | — | Lock sha256 |
| 8 | dive | opt-in (dive) | mise `aqua:wagoodman/dive` 0.13.1 | same | — | aqua checksum |
| 9 | harlequin | opt-in | uv `harlequin==2.18.0`, with its extras | same | — | PyPI |
| 10 | kubectl | opt-in (kubernetes-azure) | mise `aqua:kubernetes/kubernetes/kubectl` 1.37.4 | same | — | aqua checksum |
| 11 | helm | opt-in (kubernetes-azure) | mise `aqua:helm/helm` 4.3.3 | same | — | aqua checksum |
| 12 | kubelogin | opt-in (kubernetes-azure) | mise `aqua:Azure/kubelogin` 0.2.22 | same | — | F11; `kubelogin --version` shows `git hash: v0.2.22/…` |
| 13 | k9s | opt-in (kubernetes-azure) | mise `aqua:derailed/k9s` 0.60.0 | same | — | Lock sha256 |
| 14 | stern | opt-in (kubernetes-azure) | mise `aqua:stern/stern` 1.35.0 | same | — | Lock sha256 |
| 15 | argocd | opt-in (kubernetes-azure) | mise `aqua:argoproj/argo-cd` 3.6.6 | same | — | Lock sha256 |
| 16 | azure-cli | opt-in (kubernetes-azure) | uv `azure-cli==2.94.1` | same | — | PyPI |
| 17 | az-log-analytics | opt-in (kubernetes-azure) | manual (F8) | manual (F8) | — | The wheel's sha256, then `az extension add --source` |
| 18 | pi-coding-agent | default (pi) | mise `npm:@earendil-works/pi-coding-agent` 1.9.1 | same | — | F6 sidecar; cutoff 2026-12-11; runs on mise `node` |
| 19 | playwright-cli | opt-in (browser-debug) | mise `npm:@playwright/cli` 0.1.25 | same | — | F6 sidecar; cutoff 2026-11-19 |
| 20 | git | default | BF `git` | distro `git` | manual | Needed for the checkout itself |
| 21 | zsh | default | BF `zsh` | distro `zsh` | manual (F2) | mise has no zsh; see [access-only](#access-only-a-no-root-linux-host) |
| 22 | curl | opt-in (nvim) | BFO `curl` | distro `curl` | — | macOS also ships `/usr/bin/curl` |
| 23 | neovim | opt-in (nvim) | mise `aqua:neovim/neovim` 0.12.7 | same | — | Lock sha256; the 0.12 line the config needs (#249) |
| 24 | tree-sitter | opt-in (nvim) | mise `aqua:tree-sitter/tree-sitter` 0.26.13 | same | — | aqua checksum; the 0.26 line the parser pins were checked with (#249) |
| 25 | c-compiler | opt-in (nvim) | manual (F8) | distro `base-devel` | — | Xcode Command Line Tools |
| 26 | make | opt-in (nvim) | BFO `make` | distro `make` | — | |
| 27 | unzip | opt-in (nvim) | BFO `unzip` | distro `unzip` | — | |
| 28 | tar | opt-in (nvim) | BFO `gnu-tar` | distro `tar` | — | |
| 29 | ripgrep | default (agent-shell) | mise `aqua:BurntSushi/ripgrep` 16.0.0 | same | — | Lock sha256 (#249) |
| 30 | fd | default (agent-shell) | mise `aqua:sharkdp/fd` 10.5.2 | same | — | aqua checksum (#249) |
| 31 | bat | opt-in (toolkit) | mise `aqua:sharkdp/bat` 0.27.0 | same | — | Lock sha256 (#249) |
| 32 | fzf | default (agent-shell) | mise `aqua:junegunn/fzf` 0.76.0 | same | — | Lock sha256 (#249) |
| 33 | jq | default (agent-shell) | mise `aqua:jqlang/jq` 1.8.2 | same | — | aqua checksum (#249) |
| 34 | timeout | default (agent-shell) | BF `coreutils` | distro `coreutils` | — | |
| 35 | watch | opt-in (toolkit) | BFO `watch` | distro `procps-ng` | — | |
| 36 | direnv | opt-in (toolkit) | mise `aqua:direnv/direnv` 2.38.2 | same | — | Lock sha256 (#249) |
| 37 | nvm | default (pi; nvim, lsp-extra, browser-debug) | mise `node` 24.24.0 (F7: nvm retired) | same | — | Lock sha256 (nodejs.org's SHASUMS256); consumers run it by its resolved path |
| 38 | antidote (antigen until #256) | default (zsh) | mise `http:antidote` 2.4.0 | same | manual (F5) | F4: the v2.4.0 tag's source archive, one url and sha256 on every platform (#262); access-only: the pinned commit, verified by git |
| 39 | gh | default (agent-shell) | mise `aqua:cli/cli` 2.107.0 | same | — | aqua checksum (#249); F9: the `gh-release` fallback retired |
| 40 | herdr | backend (herdr) | mise `github:herdrdev/herdr` 0.9.5 | same | — | GitHub attestations at lock; access-only is Rex only (#239) |
| 41 | rex-app | backend (rex), macOS | BF cask `rex-app` (adopt) | n/a | n/a | Unpinned; updates itself |
| 42 | rex | backend (rex), Linux | n/a | mise `http:rex` 1.0.1 | manual | F4: url and sha256 per platform |
| 43 | lazygit | opt-in (toolkit, nvim) | mise `aqua:jesseduffield/lazygit` 0.68.0 | same | — | Lock sha256 (#249) |
| 44 | btop → glances | opt-in (toolkit) | uv `glances==5.0.0` | same | — | PyPI, cutoff 2026-12-06; btop retired (#249), a standalone monitor nothing runs |
| 45 | tree | opt-in (toolkit) | BFO `tree` | distro `tree` | — | |
| 46 | pv | opt-in (toolkit) | BFO `pv` | distro `pv` | — | |
| 47 | lsp-markdown | opt-in (nvim) | mise `aqua:artempyanykh/marksman` 2026-02-08 | same | — | Lock sha256 (#249); releases named by date |
| 48 | lsp-web | opt-in (nvim) | mise `npm:vscode-langservers-extracted` 4.10.0 | same | — | F6 sidecar; cutoff 2024-05-09 |
| 49 | lsp-js-ts | opt-in (nvim) | mise `npm:typescript` 7.0.2 and `npm:typescript-language-server` 5.3.0 | same | — | F6 sidecars; cutoff 2026-07-09 |
| 50 | lsp-lua | opt-in (nvim) | mise `aqua:LuaLS/lua-language-server` 3.19.4 | same | — | Lock sha256 (#249) |
| 51 | lsp-rust | opt-in (lsp-extra) | manual (F8) | manual (F8) | — | Follows the user's rustup toolchain |
| 52 | lsp-python | opt-in (nvim) | mise `npm:basedpyright` 1.39.9 | same | — | F6 sidecar; cutoff 2026-06-28 |
| 53 | lsp-bash | opt-in (nvim) | mise `npm:bash-language-server` 5.8.1 | same | — | F6 sidecar; cutoff 2026-09-20 |
| 54 | lsp-docker | opt-in (nvim) | mise `npm:dockerfile-language-server-nodejs` 0.15.0 | same | — | F6 sidecar; cutoff 2025-10-16 |
| 55 | lsp-compose | opt-in (nvim) | mise `npm:@microsoft/compose-language-service` 1.0.0 | same | — | F6 sidecar; cutoff 2026-07-30 |
| 56 | lsp-yaml | opt-in (nvim) | mise `npm:yaml-language-server` 2.0.0 | same | — | F6 sidecar; cutoff 2026-10-17 |
| 57 | lsp-toml | opt-in (nvim) | mise `github:tamasfe/taplo` 0.10.0 | same | — | F10: four sha256 pinned in `mise.toml` |
| 58 | stylua | opt-in (nvim) | mise `github:JohnnyMorganz/StyLua` 2.6.0 | same | — | GitHub attestations at lock |
| 59 | lsp-tailwind | opt-in (lsp-extra) | mise `npm:@tailwindcss/language-server` 0.16.0 | same | — | F6 sidecar; cutoff 2026-07-18 |
| 60 | lsp-go | opt-in (lsp-extra) | mise `go:golang.org/x/tools/gopls` 0.25.0 | same | — | Go checksum database; the host's Go |
| 61 | lsp-terraform | opt-in (lsp-extra) | mise `aqua:hashicorp/terraform-ls` 0.39.1 | same | — | aqua checksum |
| 62 | tfswitch | retired (#255) | — | — | — | Terraform from mise per project ([Runtime policy](#runtime-policy)) |
| 63 | lsp-sql | opt-in (lsp-extra) | mise `github:supabase-community/postgres-language-server` 0.28.2 | same | — | Lock sha256 |
| 64 | worktrunk | default (every harness) | mise `aqua:max-sixty/worktrunk` 0.84.0 | same | — | aqua checksum; cosign or attestations at lock |
| 65 | uv | default (agent-shell) | mise `aqua:astral-sh/uv` 0.13.9 | same | — | GitHub attestations at lock; F12, macOS too since #249 |
| 66 | yq | default (agent-shell) | mise `aqua:mikefarah/yq` 4.54.3 | same | — | cosign at lock (the raw release binaries); Arch's `yq` is another implementation |
| 67 | shellcheck | default (agent-shell) | mise `aqua:koalaman/shellcheck` 0.11.0 | same | — | Lock sha256 (#249: aqua publishes none, mise's versions host does) |
| 68 | shfmt | default (agent-shell) | mise `aqua:mvdan/sh` 3.14.1 | same | — | Lock sha256 (#249) |
| 69 | actionlint | default (agent-shell) | mise `aqua:rhysd/actionlint` 1.7.12 | same | — | aqua checksum (#249) |
| 70 | ast-grep | default (agent-shell) | mise `github:ast-grep/ast-grep` 0.51.3, `filter_bins = ["ast-grep"]` | same | — | F10; Lock sha256 |
| 71 | ruff | opt-in (nvim) | uv `ruff==0.17.7` | same | — | PyPI |
| 72 | gitleaks | opt-in (toolkit) | mise `aqua:gitleaks/gitleaks` 8.30.1 | same | — | Lock sha256 |
| 73 | yamllint | default (agent-shell) | uv `yamllint==1.38.0` | same | — | PyPI |
| 74 | glab | default (agent-shell) | mise `aqua:gitlab.com/gitlab-org/cli` 1.131.0 | same | — | aqua checksum; bumped by hand |
| 75 | pandoc | opt-in (pandoc) | mise `github:jgm/pandoc` 3.14 | same | — | GitHub's asset digest at lock (#249) |
| 76 | act | opt-in (act) | mise `aqua:nektos/act` 0.2.99 | same | — | Lock sha256 |
| 77 | psql | opt-in (psql) | BFO `libpq` | distro `postgresql-libs` | — | |
| 78 | redis-cli | opt-in (redis-cli) | BFO `redis` | distro `valkey` | — | |
| 79 | hadolint | opt-in (hadolint) | mise `aqua:hadolint/hadolint` 2.16.1 | same | — | GitHub attestations at lock |
| 80 | ty | opt-in (ty) | uv `ty==1.4.0` | same | — | PyPI |
| 81 | bash | opt-in (bash), macOS | BFO `bash` | n/a | n/a | |
| 82 | 1password-cli | opt-in (1password-cli) | mise `http:1password-cli` 2.43.0 | same | — | F4-style url and sha256 per platform from cache.agilebits.com; `op.sig` checked at the move (#249) |
| 83 | semgrep | opt-in (semgrep) | uv `semgrep==1.186.0` | same | — | PyPI; cutoff 2026-11-19 |

"aqua checksum" is a sha256 `mise lock` took from the aqua registry's or the upstream's checksum source, "Lock
sha256" one it took from mise's versions host; "at lock" names a provenance the lock records. Every download is
checked against the lock's sha256 at install. "same" repeats the macOS source. The Brewfile also lists `mise` itself,
which is not a manifest row. `installer/mise.toml` has 56 keys: 55 on every platform (`node`, a mise core tool, the one
key without a backend prefix), plus one Linux-only key (`os = ["linux"]`: rex).

Rows by source (counted from the table):

| Source | macOS (full) | Linux (full) | access-only |
|---|---|---|---|
| Brewfile (`BF`) | 4 | — | — |
| `Brewfile.optional` (`BFO`) | 11 | — | — |
| mise | 54 | 55 | — |
| `uv-tools.toml` | 8 | 8 | — |
| distro (`linux-packages.txt`) | — | 13 | — |
| manual | 4 | 4 | 4 |
| n/a | 2 | 3 | 3 |
| outside the profile (`—`) | — | — | 76 |
| **Total** | **83** | **83** | **83** |

### Decisions

The owner's decisions on the inventory (#171), all as recommended by the cross-vendor review:

- **F1** Every pinned item comes from mise on both platforms; Brewfiles hold only unpinned items and `mise` (#249:
  uv too comes from mise on macOS).
- **F2** access-only zsh: the host's zsh when it has one, else `romkatv/zsh-bin` at a pinned commit with its sha256,
  installed in `~/.local` ([access-only](#access-only-a-no-root-linux-host)).
- **F3, F5, F8** Manual prerequisites: herdr-core (F3); antigen, with a sha256 check (F5; antidote at a pinned commit
  since #256, on access-only only since #262); az-log-analytics, lsp-rust,
  the macOS C compiler (F8; 1password-cli on Linux was one until #249 put it on mise).
- **F4** mise `http:` with a sha256 per platform for antigravity-cli, the Linux Rex server, the 1Password CLI and
  antidote.
- **F6** mise's npm backend through aube, with the `mise.lock` sidecars, a per-tool `minimum_release_age` and
  `mise install --locked`, in place of `npm install --before`.
- **F7** nvm is dropped; mise `node` replaces it.
- **F9** The apt and dnf fallbacks retire (the archive, `download-binary` and `gh-release` installers); their tools
  are `installer/mise.toml` keys since #249 ([apt and dnf hosts](#apt-and-dnf-hosts)).
- **F10** `mise install --locked` is mandatory; taplo has explicit checksums; ast-grep has `filter_bins`.
- **F11** `aqua:Azure/kubelogin`, pinned by a test.
- **F12** On Linux, uv comes from mise (`aqua:astral-sh/uv`); since #249 on macOS too.
- **#249** (2026-12-17) The command-line tools Homebrew or the distribution supplied move to mise wherever a
  checksummed release exists ([Source rules](#source-rules), rule 3); btop is replaced by glances, a uv tool nothing in
  Loomatic runs; the 1Password CLI comes from 1Password's own archives through an `http:` key; existing system copies
  stay and the install log names them.

### Bootstrap order

The manual prerequisites, in order, before the first explicit `python3 installer/sync.py install --yes`. The
configuration-only sync (`--skip-dependency-install`, the unattended `post_merge`) runs none of the package steps.
macOS commands check with `shasum -a 256 -c -`; on Linux use `sha256sum -c -`.

#### Full profile, macOS

1. Xcode Command Line Tools, the C compiler (row 25) and Homebrew's own prerequisite: `xcode-select --install`.
2. Homebrew, from its documented installer at <https://brew.sh>.
3. A Python 3.11 or later to run the installer (macOS's `/usr/bin/python3` is older): `brew install python`, then
   run the installer with `/opt/homebrew/bin/python3`.
4. The first explicit install runs, in order: `brew bundle` with `installer/Brewfile` (and `Brewfile.optional` for
   opt-ins), which brings `mise`; `mise install --locked`, with `node` before the `npm:` tools, which brings `uv` and
   antidote ([antidote](#antidote)); `uv tool install` from `installer/uv-tools.toml`; `uv python install` at the pin.
5. Opt-in manual steps, when wanted: `rustup component add rust-analyzer` (lsp-rust, row 51, with your own rustup;
   the installer no longer runs it), the [az-log-analytics](#az-log-analytics) step, and Go for gopls (before the
   `lsp-extra` component).

#### Full profile, Arch-family Linux

1. The distro packages, by hand with `sudo`: `sudo pacman -S --needed git python mise`, then the rest of
   `installer/linux-packages.txt`. The installer checks that list and prints the exact `sudo pacman -S` for what is
   missing. mise may also come from its documented installer; uv comes from mise (F12), not from the distro.
2. herdr-core (F3), only with the herdr-app component: Herdr's documented herdr-core install, checked against the
   sha256 that `https://releases.herdr.dev/core/latest.json` lists, then `hc update` to update it.
3. The first explicit install runs, in order: the distro-package check (a missing package exits 75 with the exact
   command); `mise install --locked`, which brings uv, `node` and antidote ([antidote](#antidote)); `uv tool install`;
   `uv python install`.
4. Opt-in manual steps as on macOS.

#### apt and dnf hosts

The archive, `download-binary` and `gh-release` fallbacks that covered missing or old apt and dnf packages retire
(F9), and no apt or dnf package list is shipped untested. Since #249 the tools those fallbacks covered (Neovim, the
tree-sitter CLI, gh, lazygit, marksman, lua-language-server) are `installer/mise.toml` keys, installed by `mise install
--locked` on any Linux with mise; what such a host still maps by hand to its own package names is the rest of
`installer/linux-packages.txt` (git, zsh, curl, make, unzip, tar, tree, pv, procps, a C compiler, the database
clients), which the installer names when pacman is missing.

#### access-only (a no-root Linux host)

The 8f profile: home-only, no `sudo`, no mise, no writes outside `$HOME`.

1. zsh (F2): the host's zsh if it has one, else zsh-bin in `~/.local`, from its installer at a pinned commit
   (v6.1.1), whose own sha256 check covers the tarball it downloads:

   ```sh
   d=$(mktemp -d) && curl -fsSL -o "$d/install" https://raw.githubusercontent.com/romkatv/zsh-bin/157e51dd4a036ab361992d22b0ee3d3c7c61dc7c/install && echo "fc052f5637a95887a4b58cc2bf8eb336a4e90e35e65256abec48ebd02b25e2a2  $d/install" | sha256sum -c - && sh "$d/install" -a sha256 -d "$HOME/.local" -e no
   ```

   zsh-bin ships zsh 5.8, which predates the fix for CVE-2021-45444 (prompt expansion under `PROMPT_SUBST`), and it
   cannot load dynamic modules. `~/.bash_profile` starts zsh for interactive shells only when it is present.
2. A Python 3.11 or later able to run `installer/sync.py` (the host's `python3`).
3. Where absent, the Rex Linux server (row 42), its one backend (no Herdr TUI, no herdr-core: #239), into
   `~/.local/bin` (x86_64 shown; on aarch64 use `rex-linux-arm64.tar.gz` with sha256
   `8668f9a895c444e18c6df83094e290cdb920c5ae7cbc92eb4d3e12fc10d05cea`):

   ```sh
   d=$(mktemp -d) && curl -fsSL -o "$d/rex.tar.gz" https://blob.superlogical.com/download/rex/stable/fd6318a2a8b1aeb29f554dc25d55aaaa8febbdb0/rex-linux-amd64.tar.gz && echo "5edbd023e837b88cc376b547ac0c8408091930ba61cb941e5b429da1e22a19ac  $d/rex.tar.gz" | sha256sum -c - && tar -xzf "$d/rex.tar.gz" -C "$d" rex && mkdir -p ~/.local/bin && install -m 755 "$d/rex" ~/.local/bin/rex
   ```

4. antidote (F5): see [antidote](#antidote).
5. `python3 installer/sync.py install --yes --profile access-only` from the host's checkout ([Profiles](#profiles)):
   it syncs the zsh configuration and `~/.bash_profile` (the previous one goes to the run's backup; keep machine-local
   login lines in `~/.profile`), records the profile, and names each manual step above still missing. Rerun it after
   a `git pull`; it is idempotent. `ssh -t HOST bash --noprofile` reaches a plain bash if zsh misbehaves.

#### antidote

antidote v2.4.0 (#256; it replaced antigen), the zsh plugin manager, from two sources by profile; `~/.zshrc` sources
`~/.local/share/antidote/antidote.zsh` when it is readable, else `~/.antidote/antidote.zsh`, and starts without plugins
when neither is there. It never runs mise to find antidote, so the startup cost is the one `source`.

**Full profile (macOS, Linux; #262).** antidote is `installer/mise.toml`'s `http:antidote`: it publishes no release
files, so the key names the v2.4.0 tag's source archive from GitHub
(`https://github.com/mattmc3/antidote/archive/refs/tags/v2.4.0.tar.gz`, the tag being commit
`db7fc72fe4def06248893584f43857c0858a7a3e`, the access-only pin), one url and sha256 on every platform in `mise.toml`
and `mise.lock` ([mise rules](#mise-rules)). The zsh component's explicit install runs `mise install --locked` with it
and links `~/.local/share/antidote` to mise's install (`mise where http:antidote`), only when that path is absolute,
has no `..` and resolves to exactly `<installs>/<tool>/2.4.0` under mise's installs holding `antidote.zsh` as a regular
file; otherwise the link is left as it is and the run says why. The new link is staged beside the old one and renamed
over it, so a starting shell never finds it missing: a link to another of mise's versions is replaced, anything else
there is backed up into the run's backup first. antidote has no executable, so nothing goes into `~/.local/bin`. Every install, explicit or configuration-only, checks that `~/.local/share/antidote` points to mise's
install of that version (that directory, nothing shallower or deeper) and otherwise prints the explicit install
(`installer/sync.py install --yes`), saying whether `~/.zshrc` falls back to the checkout meanwhile (and whether that
checkout is off the pin). To move the pin, change the key's version, url and sha256 in
`installer/mise.toml`, run `mise lock`, and move the access-only pin below with it (a test keeps them one release).

**access-only.** antidote is a manual prerequisite (F5), checked out at its commit into `~/.antidote`. The same
command installs it and moves an existing checkout to the pin; git verifies the checkout by the commit's hash:

```sh
git init -q ~/.antidote && git -C ~/.antidote fetch -q --depth 1 https://github.com/mattmc3/antidote.git db7fc72fe4def06248893584f43857c0858a7a3e && git -C ~/.antidote -c advice.detachedHead=false checkout -q --detach db7fc72fe4def06248893584f43857c0858a7a3e
```

The access-only profile fetches nothing: every install checks that `~/.antidote` holds `antidote.zsh` with its git HEAD
detached at that commit and otherwise prints this command. To move the pin, change `ANTIDOTE_VERSION` and
`ANTIDOTE_COMMIT` in `installer/lib/loomatic_installer/bootstrap_app/local.py` and this command together. On a full
machine a checkout made before #262 is only the fallback: once the link exists it can go
([cleanup](cleanup.md#antidote-checkout-zsh-component-full-profile)).

antidote needs git 2.29 or newer to clone its bundles. The plugins, in load order, are `dotfiles/zsh/.zsh_plugins.txt`
(synced to `~/.zsh_plugins.txt`): the oh-my-zsh
library and its git, pip, command-not-found and wd plugins, zsh-syntax-highlighting, zsh-completions and
Powerlevel10k, as antigen loaded them. `antidote load` in `~/.zshrc` bundles the list into the static
`~/.zsh_plugins.zsh` and sources it; the first interactive shell clones the plugins into antidote's home
(`~/Library/Caches/antidote` on macOS, `~/.cache/antidote` elsewhere). `~/.zshrc` sets `ZSH` and `ZSH_CACHE_DIR` for
oh-my-zsh as antigen did, and replays the `compdef` calls plugins make while they load after its one audited
`compinit` (antigen's cache dropped them). `antidote update --bundles` updates the plugins (a bare `antidote update`
also tries to update antidote itself, which fails on mise's install and on the pinned checkout alike); antidote itself
moves only with the pin.

#### az-log-analytics

The log-analytics 1.0.0b3 wheel, checked, then added from the file (needs azure-cli, row 16):

```sh
d=$(mktemp -d) && w="$d/log_analytics-1.0.0b3-py2.py3-none-any.whl" && curl -fsSL -o "$w" https://azcliprod.blob.core.windows.net/cli-extensions/log_analytics-1.0.0b3-py2.py3-none-any.whl && echo "d35a34b5d1a1e9823fd99e770f9f8653b8cb4783a5a961e25b3fd1e62436f7a9  $w" | shasum -a 256 -c - && az extension add --source "$w" --yes
```

#### 1password-cli

`op` comes from the `1password-cli` component's `http:1password-cli` key (#249): 1Password's own archives on
`cache.agilebits.com`, the host its documentation and the Homebrew cask download from, with a url and sha256 per
platform in `installer/mise.toml` and `installer/mise.lock` (1Password publishes no checksum file; each archive's `op`
was checked against its `op.sig` with 1Password's code-signing key `3FEF9748469ADBE15DA7CA80AC2D62742012EA22` when the
pin moved, and a pin bump repeats that check). On macOS the archive's `op` carries AgileBits' Developer ID signature
as shipped, and 1Password's desktop-app integration (biometric unlock) needs `op` in `/usr/local/bin` only for
1Password for Mac 8.10.12 or earlier, so the mise copy in `~/.local/bin` works with it. On Linux, 1Password's
documented install also puts `op` in the `onepassword-cli` group with setgid, which the app integration may need; that
is a `sudo` step Loomatic never runs:

```sh
op_real=$(readlink -f ~/.local/bin/op) && sudo groupadd -f onepassword-cli && sudo chgrp onepassword-cli "$op_real" && sudo chmod g+s "$op_real"
```

Repeat it after each pin bump (a new version is a new file). Loomatic never runs `op`.

## Runtime policy

One manager per language runtime on every machine (owner decision, #255); Loomatic's own tools do not depend on it
(they are the pinned `installer/mise.toml` keys, linked into `~/.local/bin`):

| Runtime | Manager | A project chooses its version in |
|---|---|---|
| Node (with npm, pnpm, yarn) | mise `node` | mise files |
| Java, with Maven, Gradle and Kotlin | mise `java`, `maven`, `gradle`, `kotlin` (or the project's `./mvnw`, `./gradlew`) | mise files |
| Ruby | mise `ruby` (precompiled builds) | mise files |
| Go | mise `go` | mise files (`go.mod`'s `toolchain` line is Go's own) |
| Terraform | mise `terraform` | mise files |
| Python | uv (`uv python`, a project's `.venv`) | `.python-version`, `requires-python` |
| Rust | rustup (`~/.cargo/bin`) | `rust-toolchain.toml` |

- **Explicit mise files only.** An organization's `mise.toml` sits above its repositories (for example
  `$SOURCES_ROOT/<org>/mise.toml`): mise reads every config file from the current directory up, so it covers each
  repository and Worktrunk worktree below it. A repository's committed `mise.toml` refines it, and `mise.local.toml`
  is the machine's own override (a Terraform version matching CI, for one). Git-ignore `mise.local.toml` globally,
  in git's global excludes file (`~/.config/git/ignore` by default, which Loomatic does not manage). A file with
  `[env]`, tasks or templates needs `mise trust` once (or `trusted_config_paths` in the global config); `[tools]`
  alone does not.
- **No idiomatic version files.** mise reads no `.nvmrc`, `.node-version`, `.java-version`, `.sdkmanrc`,
  `.ruby-version`, `.go-version` or `.terraform-version`: leave `idiomatic_version_file_enable_tools` unset (mise's
  default, none). A repository that has only such a file, or only Terraform's `required_version` constraint, gets
  its version from a `mise.local.toml` beside it. uv's and rustup's own files above are theirs, not mise's.
- **The global config comes from your overlay.** `~/.config/mise/config.toml` (default versions under `[tools]`,
  `[settings]`) is an [overlay](#overlay-your-machine-local-files-from-a-repository-of-your-own) target, never a
  file of this repository; `~/.config/mise/config.local.toml` stays machine-local.
  Keep secrets out of it (no `[env]` tokens: the file is 0644 and the overlay checks only its syntax and a private-key
  marker) and add no broad `trusted_config_paths` (a prefix over your source roots would run a cloned repository's own
  `mise.toml` env, hooks and tasks on `cd`, the same hazard as a broad direnv whitelist).
- The shell activates mise in every zsh but a plain `zsh -c` ([mise activation](#shell-editor-and-terminal-notes));
  SDKMAN, tfswitch, nvm, rvm, rbenv, pyenv, jenv, goenv, nodenv and asdf are not used: the managed `.zshrc` loads none
  of them and the prompt has no segment for them. What they left is in [cleanup.md](cleanup.md).

## Git and SSH

- `git`: a versioned base config includes `~/.gitconfig.local` last, which holds
  identity, signing and machine overrides. Commits are always made as you; inside
  Codex, Claude Code, Pi or Antigravity they are signed with that harness's own unattended key,
  in your shells with plain `ssh-keygen` unless `~/.gitconfig.local` opts into another
  signer such as 1Password ([GitHub keys](github-keys.md#1password-opt-in)).
- `ssh`: the versioned `~/.ssh/config` includes `~/.ssh/config.local` first, then
  portable defaults; OpenSSH keeps the first match. No SSH agent is forced: an agent such as 1Password's is an opt-in
  block in `~/.ssh/config.local`. All SSH to `github.com` can use one unattended
  authentication key ("herdr auth"). Private keys are never in the repository.

Details, setup and troubleshooting: [GitHub keys](github-keys.md).

## Validation

Validate on the machine where you make the change; this workstation gate is the
reference before a merge:

```sh
uv run pytest tools/forge -n auto            # one unit's tests, with its own configuration (tools/<unit>, installer,
                                             # tests/dotfiles, pi-packages/pi-gpu/test; mux's lane tests: tools/mux/tests/lane)
uv run pytest tools/forge/tests/test_forge_task.py     # the focused tests of an area (-k, ::Class::test as usual)
uv run pytest tests/repo -n auto             # the repository-level tests (bare `uv run pytest`: tests/repo, tests/testkit)
node --test pi-packages/pi-render/test/test_*.mjs      # a Pi package's hermetic Node tests (a clean environment)
uv run ruff check                            # lint (pyproject.toml [tool.ruff])
python3 installer/sync.py verify             # every installed-runtime probe of installer/checks
python3 installer/sync.py verify --changed   # only those the changes since origin/main call for
```

Each unit's tests run with the unit's own pytest configuration (its
`pyproject.toml`'s `[tool.pytest.ini_options]`; `tests/dotfiles`, `tests/pi-testkit`
and `pi-packages/pi-gpu/test` use the root one), on the workspace's environment:
the root `pyproject.toml` is the uv workspace root (not a package itself: its
`dev` group pins pytest, pytest-xdist and ruff exactly and installs the
installer's engine and the test kit, `tests/testkit`, from the workspace, locked
in `uv.lock`; `uv sync --locked` is enough). Every test file sits in its unit
(`tools/<unit>/tests`, `installer/tests`, `pi-packages/<name>/test`) or under
`tests/` (`tests/repo/test_test_files.py` checks it, and that pytest finds a test
in each): unittest `TestCase` classes and pytest functions alike. The root
`testpaths` are the repository-level suites, `tests/repo` and the test kit's own
tests: the root contracts, skills, Codex and third-party checks, the source-only
gate scripts (`tests/repo/check_*.py` and the test kit's `check_gate_python.py`,
plain scripts by design, run as `tests/repo/test_gate_scripts.py` cases), the
bootstrap dry run of the real manifest (`tests/repo/test_real_manifest.py`) and
the CI path closures (`tests/repo/test_ci_paths.py`). The installer's suites
install from a fixture repository (`installer/tests/fixture_tree.py`, #228: the
unit, the runtime code of the members it `uses` and the small stand-ins of
`installer/tests/fixtures/tree`), never from the checkout's dotfiles, skills,
contracts, tools or Pi packages, so a change to those runs pr-gate and not the
installer's unit. Every executable it copies keeps an interpreter line and its
mode (a stub of one is a `/bin/sh` script that exits 1; the rex shim's stand-in
runs `$REX_BIN_DIR/rex`, else exits 127), checked by
`installer/tests/test_fixture_tree.py` (#244). What they assert about the real trees is pr-gate's: the checks
of the real sources (`tests/repo/test_installer_sources.py`,
`tests/repo/test_python_hygiene.py`, `tests/repo/test_codex_rules_seed.py`) and
the suites whose assertions name the real baselines, rerun on the checkout
(`tests/repo/test_installer_real_trees.py`, `LOOMATIC_INSTALLER_TREES=checkout`,
the only value besides unset that `fixture_repo()` accepts). A guard about
secrets, privacy, machine-local data or neutrality always reads the real files
(the Posting and Harlequin configs' guards among them), never only the
fixture's copy.
The mux unit's own gate,
`tools/mux/tests/check_lane_types.py`, runs in its workflow with basedpyright.
The `test_*.mjs` (each Pi package's `test/`, `tests/pi-testkit`) run with
`node --test`, in a clean environment (a multiplexer pane's variables leak into
them). The suites never install dependencies, log in, start MCP servers or run
model inference. Run the focused tests of the area you changed; the runbooks
list them.

The test kit (`loomatic-testkit`, `tests/testkit`) ships the pytest plugin,
registered through its `pytest11` entry point so pytest loads it once in any run
of the workspace's environment: it gives every test, and every process a test
starts, the hermetic environment (`loomatic_testkit.environment.hermetic_env`)
and a temporary `HOME`: no bytecode written, no global Git config, no Rex agent
setup or terminal notice, no lane markers, no XDG base directories, no
caller `LANE_HEAVY_*` variable, and `LANE_HEAVY_DIR` inside the temporary
home, so no test touches the real heavy slots. The kit also ships, as top-level modules,
`gate_python`, `lane_markers` and `bytecode_snapshot` (their
users import them by name), and `loomatic_testkit/check_gate_python.py`.
`tools/mux/tests/conftest.py` keeps what only the mux suites need: one
`FAKE_REX_RUN` id per run and, when the session ends,
`fakes/check_fake_rex_orphans.py` failing the run if a fake-rex process of that id is
left. The Node twin is `tests/pi-testkit` (an npm workspace of the root
`package.json`, locked in `package-lock.json`): `pi_sdk.mjs`, which the Pi
runtime probes use to find the installed Pi SDK, and `lane_markers.mjs`.

A test that gives a process a PATH with the system directories builds it with
`system_path()` from the test kit's `gate_python.py`: a directory holding `python3` and
`python`, links to the gate's interpreter, comes before `/usr/bin`, so the
`#!/usr/bin/env python3` fakes, launchers and hooks the test starts run on the
gate's Python. On macOS `/usr/bin/python3` is the Command Line Tools' Python
3.9, which can crash at start on a busy gate machine and show a "Python quit
unexpectedly" dialog. `check_gate_python.py` (the test kit's, a `tests/repo`
case) fails on a test that spells `/usr/bin` itself; `# gate-python: <reason>`
on the literal's line exempts a string that is never a PATH.

A restructuring pull request (stage 7: sources move, installed homes must not
change) proves it with `python3 tests/repo/compare_staged_homes.py --base <base> [--head HEAD]`:
it exports each revision in turn with `git archive` and installs it from and
into the same temporary paths (`install --yes --skip-dependency-install`, the
test kit's hermetic environment), then compares the homes file by file (kind,
executable bit, content, link target; the install record and backups left out). Exit 0 equal, 1 different (each path
listed), 2 an install failed.

CI (`.github/workflows/`) runs on GitHub-hosted runners, on ready pull requests
into `main` (drafts run nothing; the pull request's head commit is checked out,
so the tree a job tested is the head SHA its run reports) and nightly:

- `pr-gate.yml` (`ubuntu-latest`, always; the check the main ruleset and
  `.agents/forge.toml`'s `required_checks` require): ruff, `uv lock --check`,
  `npm ci --dry-run`, `pytest tests/repo tests/testkit tests/pi-testkit` and
  `node --test` on `tests/pi-testkit`, on a shallow checkout (no test reads Git history since stage 8c).
- `unit-<name>.yml` (`ubuntu-latest`), one per unit: the mux shards
  (`tools/mux/tests/lane` split in two, `mux-lane-a` and `mux-lane-b`, by
  explicit file lists balanced on measured times, which `test_ci_paths.py` keeps
  covering every `tools/mux/tests/lane/test_*.py` exactly once: a new lane test
  file goes into one of them; `mux-tools`: `tools/mux/tests/tools`), engram, forge, gpu, discord,
  helpers, installer, dotfiles (`tests/dotfiles`) through `_python-unit.yml`,
  and the Pi packages pi-loomatic-core, pi-engram-memory, pi-render and pi-gpu
  through `_node-unit.yml` (`npm ci`, the package's manifest, `node --test` on its
  hermetic tests, pi-gpu's Python-driven tests). Each runs when a change reaches
  the unit's closure: its `on.pull_request.paths`, which
  `tests/repo/test_ci_paths.py` keeps equal to the closure the manifests declare
  (the unit's directory, the `reads` of its `[tool.loomatic]` table or package
  `"loomatic"` field, the members it depends on through its dev group and
  `uses`, the files its workflow installs from) and to its
  `[[expected_jobs]]` entry of `.agents/forge.toml`, which `forge-task finish`
  requires. The `reads` include the docs a unit's suites compare (mux's
  `docs/mux.md`, `docs/orchestration.md`, `docs/orchestration-coordination.md`),
  which `test_ci_paths.py` finds; a change to any other doc runs only
  `pr-gate`; a promotion pull request, which changes every unit, runs them all.
  Feature pull requests target
  `develop` and run no CI; each plan stage reaches `main` with one
  `develop -> main` promotion pull request
  ([the develop flow](orchestration.md#gating-pull-requests-the-develop-flow)).
  Every unit checks out a shallow tree: the history-backed cases retired in stage 8c (#171).
- `nightly.yml` (`macos-latest` and `ubuntu-latest`, nightly and on
  `workflow_dispatch`): every unit and the repository suites through the same
  reusable workflows, ruff (Ubuntu only), and `installer/sync.py verify` on a
  fixture home. Ubuntu runs one job per unit, as the pull requests do. macOS,
  whose hosted runners are scarce (stage 17, #240), runs six jobs: the three mux
  shards and verify, the small Python units in one job (one pytest invocation
  per unit with its own configuration; every unit runs, and the job fails if
  any did) and the Node packages in one job; a grouped job's timeout is the
  sum of its parts'.
- `nightly-rerun.yml` (after each scheduled or dispatched nightly run of this
  repository completes; `actions: write`, `checks: read`): when the run failed
  only because hosted runners never acquired some jobs (each ended without
  steps or a runner, with GitHub's "was not acquired by Runner" annotation),
  `.github/scripts/nightly_rerun.py` reruns its failed jobs once (`gh run
  rerun <id> --failed`) and logs the request as a notice naming the jobs;
  never a second time for the same run (it reads the run's current attempt
  first), and never when a failed job had started (a test failure).

With workers, pytest-xdist distributes with `--dist=worksteal`. The workflows
have read-only repository permissions (`nightly-rerun.yml` alone adds
`actions: write` to rerun and `checks: read` for the annotations), run no
secrets and no `pull_request_target`, and pin every action by commit SHA. They
install only what the suites need:

| Dependency | Why | How |
|---|---|---|
| CPython 3.14 (uv-managed, SQLite 3.5x) | the tests; Ubuntu's Python 3.12 and SQLite 3.45 behave differently where tests pin behaviour (argparse, mimetypes, pathlib, WAL checkpoints) | `astral-sh/setup-uv` (uv 0.13.9, the bootstrap pin), `uv python install --default` (`.python-version`) |
| pytest, pytest-xdist, ruff, the test kit | the runner and the lint | `uv sync --locked` (the `dev` group of `pyproject.toml`, `uv.lock`) |
| Node 24.24.0 | the `.mjs` tests and the Pi extensions the suites load (TypeScript type stripping) | `actions/setup-node`, the version Pi is pinned to; `npm ci` for the Pi packages |
| basedpyright 1.39.9 | `check_lane_types.py` and the mux provider contract suite's typing cases, which fail in CI without it (a workstation without it skips) | npm, the `npm:basedpyright` pin of `installer/mise.toml` and its `minimum_release_age` as `--before` (unit-mux's tools shard) |
| Git 2.43+ | Worktrunk and the git fixtures | Ubuntu 24.04's; macOS: Homebrew |
| zsh | the shell startup tests and the zsh-driven fakes (dotfiles, mux, installer, forge, gpu) | apt, with the `compaudit` permission fix; macOS: system zsh |
| bash 4+, coreutils `timeout` | the kits' flows on macOS (nightly) | Homebrew |
| gh | the tool-versions step reports it; the tests use fakes; `nightly-rerun.yml` reads the run and reruns it | preinstalled on both runner images |

`installer/sync.py verify` runs the installed-runtime probes of
`installer/checks` (Pi, Claude Code, Worktrunk, Antigravity, Herdr, Rex;
`installer/lib/loomatic_installer/verify.py`); a missing runtime is reported as
skipped, never as passing, and a failed probe is retried once. With
`--changed [REF]` (default origin/main) only the probes the paths changed since
REF call for run (`RUNTIME` in `verify.py` maps each to its paths, and a change to
the mux launchers, modules or orchestration skill (`tools/mux/bin/`,
`tools/mux/lib/`, `skills/orchestration/`) calls for both the Herdr and the Rex
probe; `installer/lib/loomatic_installer/harness_config.py` calls for every
harness's; an `installer/manifest.toml` change counts when its diff names the
tool as a whole word). On the default branch right after a merge or a pull
(HEAD at REF) the changes are those of HEAD's last commit, a merge's whole
branch, not none. The last line is `[verify] passed (...)`, naming the probes
that passed and those skipped (never passing), or `[verify] FAILED at <probe>`.
The probes need an installed workstation; CI runs the command only on a fixture
home without harnesses. The
[develop flow](orchestration.md#gating-pull-requests-the-develop-flow) gates a
promotion pull request with `verify --changed` on the workstation and CI green on
its head commit, and runs it again on the default branch after each promotion.

## Shell, editor and terminal notes

- `dotfiles/zsh/.config/zsh/env.zsh` is loaded by both `~/.zprofile` and `~/.zshrc`; a
  per-shell marker avoids double work in interactive login shells. Docker
  completions are wired there so login shells get the right `FPATH`.
- `dotfiles/zsh/.zshenv` appends `~/.local/bin` to PATH, when it is missing, for a shell
  that is neither interactive nor login (`ssh host cmd`, an app probing for
  `rex` or `herdr`), so the CLIs the bootstrap installs are found there; it only
  appends. Such a shell still loads no
  `env.zsh` or `secrets.zsh`: use `ssh host 'zsh -lc …'` when a command needs
  them.
- Agent tool shell: Claude Code and Codex (and `agy` on macOS) run tool commands
  in zsh. The managed startup (`dotfiles/zsh/.zshenv` for non-login shells,
  `dotfiles/zsh/.zprofile` for login shells) turns on `SH_WORD_SPLIT` and `NO_NOMATCH`
  only for non-interactive `-c` / `-lc` command shells carrying an agent or lane
  marker (`CLAUDECODE`, `CODEX_THREAD_ID`, `ANTIGRAVITY_AGENT`,
  `ANTIGRAVITY_CONVERSATION_ID` or `LOOMATIC_LANE`), so bash-style commands
  behave as the harness expects;
  `dotfiles/zsh/.zshrc` restores stock zsh options while it is sourced and turns them
  back on at the end. Interactive shells, zsh scripts, `mux-job` windows and a
  lane's post-exit pane shell keep default zsh semantics. Set
  `LOOMATIC_ZSH_BASH_COMPAT=0` to opt out. Pi, and `agy` on Linux, run bash; the root contract's shell-neutral
  rule covers every harness.
- antidote's plugins and Powerlevel10k load only with a real TTY. The first
  interactive shell on a new machine clones the plugins and is slower.
- compinit audits its completion directories and asks about any that are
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
  creates an absent directory, and a dry run only reports it. Plugins antidote
  clones later (the first interactive shell, `antidote update --bundles`) get the umask's
  mode until the next sync.
- direnv (opt-in, `toolkit` component) is hooked into your interactive TTY shells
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
- Agent and lane shells never load an `.envrc`: the hook is off when an agent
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
- mise activation (#171, F7; it replaced nvm's per-project Node, its `.nvmrc` auto-install and zsh-nvm), in every zsh
  but a plain `zsh -c` (which reads only `.zshenv`; `ssh host cmd` is one, and so is forge-task's `post_merge` in
  `zsh -f -c`, which needs none of it): `eval "$(mise activate zsh)"` when `mise` is on `PATH`, after the path
  priorities (interactive TTY shells after the plugins too), so the tools of your own mise configuration
  (`~/.config/mise` and the explicit mise files of the [runtime policy](#runtime-policy)) come first and follow
  `cd` and each prompt. Without mise (an `access-only` home) it does nothing; `LOOMATIC_MISE_ACTIVATE=0` turns it
  off. Rex's CLI (`$REX_BIN_DIR`) stays first. The bootstrap's own tools (mise's Node among them) are links and shims
  in `~/.local/bin` and need no activation. It exports `MISE_ACTIVATE_SHIMS=false` unless you exported a value: mise
  2026.11's activation otherwise puts its shims directory first, whose shims of the installer's tools shadow the
  managed `~/.local/bin` copies the runtime checks require and fail outright in a directory whose `mise.toml` is not
  trusted. In this repository's `installer/` directory mise warns that
  `installer/mise.toml` is not trusted: it is the installer's list, not a project configuration; `mise trust
  --ignore installer/mise.toml` silences it.
- Fresh default branch, in interactive TTY shells: starting in, or `cd`-ing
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
- `nvim` targets Neovim `0.12+` with `nvim-treesitter` `main`. Use
  `python3 installer/lib/loomatic_installer/setup_nvim.py` (isolated by default, `--live` after it passes);
  read the [Treesitter notes](nvim-treesitter-bootstrap-notes.md) before
  changing pins.
