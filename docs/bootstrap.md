# Bootstrap reference

How `installer/sync.py` selects, installs and validates components; the
[README](../README.md) has the overview and the quick start.

## Commands

```sh
python3 installer/sync.py                      # interactive TUI in a terminal
python3 installer/sync.py install --yes        # non-interactive, platform defaults
python3 installer/sync.py install --yes --skip-dependency-install   # configuration only (the post-merge sync)
python3 installer/sync.py render-contracts [--write]                # check or regenerate the root contracts
python3 installer/sync.py verify [--changed [REF]]                  # the installed-runtime probes (Validation)
LOOMATIC_PACKAGES="zsh nvim codex git ssh" python3 installer/sync.py install --yes   # headless host
python3 installer/sync.py doctor --components claude                # manifest and platform state
```

Every flag is in `--help` (`installer/sync.py install --help`); `list` lists the components, `preview` describes a
selection ([below](#preview-a-selection)). `--components` (alias `--packages`, environment `LOOMATIC_PACKAGES`) takes
names, comma or space separated, `none` to skip; `--dependencies` (`LOOMATIC_DEPENDENCIES`) only [retired dependency
names](#retired-dependency-names). Other knobs: `LOOMATIC_INSTALL_LOCK_TIMEOUT`, `LOOMATIC_PROBE_TIMEOUT`,
`LOOMATIC_REX_AGENT_SETUP`, `LOOMATIC_HERDR_AGENT_SETUP`, and the shell's `LOOMATIC_FF_DEFAULT`,
`LOOMATIC_ZSH_BASH_COMPAT` and `LOOMATIC_MISE_ACTIVATE` ([shell-and-editor.md](shell-and-editor.md)). `deps`,
`install --deps-only`, `--changed-since` and `pins` are retired; `mise outdated` and uv report the pins.

Prerequisite: Python 3.11+ as `python3` (`tomllib`); an older one stops `sync.py` with one line naming the fix. macOS's
`/usr/bin/python3` is 3.9: `brew install python` and run `/opt/homebrew/bin/python3` until the first install records
[its own interpreter](#state-and-the-hooks-python). `sync.py` is standard library only and puts its engine,
`installer/lib/loomatic_installer`, on `sys.path` (no uv, no virtual environment).

### Configuration-only sync

`install --yes --skip-dependency-install` is the configuration-only sync `forge-task finish` runs on every machine after
a merge (`.agents/forge.toml` `[post_merge]`). Without `--components` it syncs the machine's recorded selection (the
pinned selection or the platform defaults, every installed opt-in, dependencies-kind ones keeping their skills, the
remembered overlay and its selection): all their files, with backups. It runs no package effect (no package list, no
`npm ci` of the local Pi packages, no CPython install: it uses a verified one already in
`~/.local/share/loomatic/python`, else the `~/.local/lib/loomatic/python3` link's target while that runs Python 3.11+,
else its own interpreter), and names each skipped one in a `Configuration only:` line with the explicit command
(`installer/sync.py install --yes`, `... --components pi`). antidote is checked on every run ([antidote](#antidote)).
A dependencies-kind component the home lacks is neither marked, recorded nor enabled. New pins and package-list entries
need an explicit install.

The install record, `~/.local/state/loomatic/installed.json`, is the machine's selection: installed components and
opt-ins, pinned selection, remembered overlay and [profile](#profiles). Every install syncs its whole selection. The
first run migrates a record an earlier Loomatic wrote in place, dropping its commit and dependencies (a component
adopting them, `adopts_dependencies`, is recorded by name).

### Profiles

An install runs under a profile, `installer/profiles/<name>.toml`, kept in the install record: later installs (the
configuration-only sync among them) reapply it, and `--profile NAME` changes it.

- `full` (the default): every component; without `--components` the platform defaults ([Components](#components)) with
  the machine's [multiplexer backend](#one-multiplexer-backend-per-machine), the pinned selection, the installed
  opt-ins and an overlay's selection; an explicit install runs the package steps.
- `access-only`: a home-only host reached over SSH, without root ([its steps](#access-only-a-no-root-linux-host)). It
  syncs the `zsh` component and `bash-login` (a `~/.bash_profile` that reads `~/.profile`, then starts zsh,
  `~/.local/bin/zsh` first, for interactive login shells; a zsh that fails to start leaves bash) and nothing else: no
  package step, fetch or `sudo`, no harness, lane, mux tool or service, no write outside the home. `--components` may
  name only those two; `--dependencies`, `--pin-selection`, `--unpin-selection`, `--mux-backend` and an overlay are
  refused before anything is written. Its backend is Rex only (the profile's `mux_backend = "rex"`, the owner's
  selection; no Herdr TUI or herdr-core). Each missing manual step (zsh, antidote, the Rex Linux server) is one `Manual
  step:` line. The record lists only what the profile syncs (a former full install's components leave it).
  `forge-task finish` skips the machine, with that reason (`[post_merge.skip]`): update it by hand (`git pull`, then
  the same install).

### One multiplexer backend per machine

Each machine installs and runs one multiplexer backend, the `rex` or the `herdr` component; the other is an opt-in
([principle 3](principles.md#3-root-sessions-only-rex-and-herdr-are-peers)), and there is no built-in default. An
install without `--components` or a pinned selection adds the backend the machine is told, the first of:

1. `--mux-backend rex|herdr`, which also writes `backend` to `${XDG_CONFIG_HOME:-~/.config}/mux/config.toml` (the file
   `mux backend set` writes, read outside a Rex or Herdr session: [backend choice](mux.md#backend-choice)), backed up
   like an overlay file; an overlay that installs the same file refuses it;
2. the remembered overlay's `~/.config/mux/config.toml`;
3. `backend` in `~/.config/mux/config.toml`;
4. the profile's `mux_backend` (`access-only`: `rex`).

Told nothing, the interactive selector asks (`m` cycles not set, rex, herdr while `mux` is selected), and `install
--yes`, CI and configuration-only runs never ask: they install no backend and print how to choose. A backend the home
has (its `~/.local/state/loomatic/<rex|herdr>.installed` marker or the install record) stays selected without
`--components` (a pin excepted), so a sync uninstalls nothing: the development machines keep Herdr, stopped, beside Rex
for live smokes. On Linux, Herdr is the local terminal UI and Rex a server you drive from the Rex app or CLI.
`installer/sync.py verify` probes only the backends the home has ([Validation](#validation)).

### Preview a selection

```sh
python3 installer/sync.py preview
python3 installer/sync.py preview --components pi,claude --home /path/to/home --format json
```

`preview` reads only the checkout's `installer/manifest.toml` and the current platform. It takes `install`'s
selectors, retired dependency names and environment overrides, adds the implied components, and shows each sync
component's declared roots for this platform (with any directory deletion policy), the others' manifest summaries and
managed categories; `--format json` adds per-component metadata with the package-list entries (dynamic destinations stay
templates, `"path": null`). `--home` (default `$HOME`; required if unset) only supplies the base of the displayed `~/`
paths. It never inspects that home or its symlinks, reads no installed settings, auth, secrets or install records, runs
no command, probe or download, renders no config, takes no lock and writes nothing (limits of the bootstrap code, not
of Python or user startup hooks). It is not an action list, a content diff, a preflight or a safety guarantee, and does
not predict merges, backups, runtime path overrides or installer decisions. Write `preview` without a leading `--`
(older argument parsers: Python 3.11, early 3.12). `install --dry-run` instead runs the live planning path without the
installation writes and the install lock, so it can read installed configuration, source `secrets.zsh` and execute
probes: it is not an isolation boundary.

### Install behavior

- **Backups.** A conflicting file goes into the run's backup directory,
  `~/.local/state/loomatic/backups/<YYYYmmdd-HHMMSS>/`, laid out like the home: a rewritten file is copied there, then
  replaced in one rename (never missing); a retired path, or one whose type changes, is moved. A synced directory with
  `delete = true` copies each unmanaged path it removes (a directory with its contents, a symlink as a link) there
  before the root swap; excluded paths are neither removed nor backed up. A run that backs nothing up creates no
  directory; after a successful run the 10 most recent are kept (the run names what it removed). Older
  `~/.dotfiles-prestow-*` and `~/.dotfiles-backups` directories are yours to remove. Repo-backed symlinks inside
  managed targets become real files first, so machine-local files never land in this checkout.
- **zsh caches.** `~/.zcompdump` is cleared after sync. When the zsh component changes or creates
  `~/.zsh_plugins.txt` (copied with the checkout's modification time; antidote rebuilds only from a newer list), it
  moves `~/.zsh_plugins.zsh` and its `.zwc` into the backup, and antidote rebuilds the bundle at the next shell.
- **One install per home.** A real run holds `~/.local/state/loomatic/install.lock`; a second one waits up to 300 s
  (`LOOMATIC_INSTALL_LOCK_TIMEOUT`), saying so, then fails. `--dry-run`, `doctor` and `list` take no lock. SIGTERM or
  SIGHUP removes the staging directories, releases the lock and exits 128 + the signal (143, 129).
- **No rollback.** A failed or stopped install keeps what it synced (each file is written in one rename); its last line
  names the backup directory holding what it replaced, removed or retired, and the next install syncs the rest. A
  `~/.bootstrap-config-journal-*` an earlier Loomatic left is no longer read: restore what you need by hand (its
  `index.json` names each path and its copy), then remove it.
- **Bounded probes.** Probes (`pacman -T`) and `herdr plugin link` read `/dev/null` and stop after 60 s
  (`LOOMATIC_PROBE_TIMEOUT`): a timed-out probe is logged and counts as not present, the plugin link as "Herdr server
  not reachable". Installers (`mise install`, `uv tool install`, `npm ci`) are not bounded.
- **No sudo.** The installer never runs sudo or a Linux package manager's install. A missing distro package (git and
  zsh among the defaults) ends an otherwise complete explicit install with one line, `PENDING (distro packages the
  installer never installs, it runs no sudo): sudo pacman -S --needed ...`, naming the rerun, and exit 75 (a warning
  for `forge-task finish`); a component waiting on it is not recorded until then ([Package steps](#package-steps)).
  Homebrew needs no sudo (`HOMEBREW_NO_ASK=1`).

### Pinned selection

A machine that should not carry the defaults (a server without harnesses, a box that only needs zsh, git and the mux
tools) pins its own selection:

```sh
python3 installer/sync.py install --yes --components zsh,git,mux,nvim --pin-selection
```

The run installs that list and records it as the machine's pinned selection (`pinned_components` in the install
record), which starts the record afresh: its components become what this run installed (less any left pending). Later
runs follow the pin instead of the platform defaults: `install --yes` without `--components` installs it (a former
default the home has, such as `nvim` or `ssh`, is not added) plus the overlay's selection, whose components are recorded
and stay synced; the configuration-only sync syncs the pin, the recorded opt-ins and the overlay's selection, never an
unselected default. `--components LIST` without `--pin-selection` is a partial install that keeps the pin; pinning again
replaces it; `--unpin-selection` forgets it and installs the platform defaults (it can be combined with `--components`).
`--pin-selection` needs `--components`, and it and `--unpin-selection` exclude each other. A pinned name the manifest
no longer has (removed, retired or unknown) stops every install before anything is written, except one that pins a
valid list again or passes `--unpin-selection`.

### State and the hooks' Python

State lives in `~/.local/state/loomatic/` (install record, opt-in markers, backup runs, install lock). The
bootstrap's ownership receipts are `.loomatic-managed.json` (`~/.codex/skills/`, the GPU kits under `~/.local/share/`)
and a local Pi package's `node_modules/.loomatic-lock-sha256`; an overwrite guard takes as its own only a file with the
managed header ("Managed by loomatic bootstrap" in `~/.codex/config.toml`, "Managed Pi CLI shim by loomatic bootstrap"
in `~/.local/bin/pi` and `playwright-cli`). Names from before the project became Loomatic are no longer read; an install
still drops managed hook groups an earlier sync wrote in their former forms on the current interpreter link, so an
upgrade never doubles one. Everything else a rename or a retired component left (the former link
`~/.local/lib/dotfiles/python3`, hook groups on it, retired files and settings) is in [cleanup.md](cleanup.md).

The hooks and launchers run on one CPython, the minor pinned in `.python-version` (one `3.<minor>` line; CI's `uv python
install` reads it too). Every explicit install makes sure it is in `~/.local/share/loomatic/python` (installing it with
`uv python install <pin> --install-dir ~/.local/share/loomatic/python --no-bin --no-config --no-cache` after the package
steps when it is not there, never into uv's own directory, `~/.local/bin` or your default Python), verifies it, and
points `~/.local/lib/loomatic/python3` at it before any component syncs. A failure is one warning, never a failed
install: the link keeps a current target that passes the same checks (any minor from 3.11), else gets the installing
interpreter (the `python3` on `PATH` when it is that same file, so Homebrew's follows brew upgrades). Which uv runs, the
checks and path-safety rules, `UV_PYTHON_DOWNLOADS=never` and the cleanup of a failed uv run are in
`installer/lib/loomatic_installer/bootstrap_app/python_pin.py`. A newer patch comes only with a new pin or once the
directory is removed; moving the pin is a repository change and a new install on each machine.

Every managed hook (Engram, the root notifier, the lane session hook) and the Pi extensions run on that link, never on
the `python3` first on `PATH`, and fail closed with one line naming the fix when it is missing (Antigravity's Engram hook
injects the line as a message instead: memory never blocks a session). The Python launchers the install copies into
`~/.local/bin` (`lane`, `lane-heavy`, `mux*`, `herdr-*`, `via-mac-egress`, `wt-hydrate`, `git-ff-default`,
`discord-bot`, `rex-app-settings`) start on it: their installed first line is `#!<home>/.local/lib/loomatic/python3` (the
link, so a new pin needs no new launcher), the repository copy's `#!/usr/bin/env python3`, which a home whose link path
cannot be a `#!` line (whitespace, a control character, over 127 bytes) keeps. Shell wrappers (`agent-memory`,
`pi-memory`, the `rex` shim) name the link themselves. A launcher or Herdr plugin started on a Python older than 3.11
reruns on the link once, or stops with one line. None writes bytecode, and the install compiles nothing.

If the link is missing or dangling (an interrupted first install, a Homebrew Python removed after an upgrade), no root
session is blocked, and the line the hooks print names both fixes: from the Loomatic checkout,

```sh
python3 installer/sync.py install --yes --skip-dependency-install   # macOS: /opt/homebrew/bin/python3 ...
```

or, when an install cannot run, the link alone:
`mkdir -p ~/.local/lib/loomatic && ln -sfn <absolute path of a Python 3.11+> ~/.local/lib/loomatic/python3`.

### Legacy cleanup

What an earlier sync or a retired component may have left in a home is in [cleanup.md](cleanup.md), each item with its
removal command. In the sections below, "removed by hand" means that page; no install removes it.

### Retired: Ghostty and the tmux profile

The `ghostty` and `tmux` components (and the Linux `ghostty-font` dependency) are gone; Rex and Herdr are the
terminals. A removed component never syncs again; its last managed `~/.tmux.conf`, Ghostty config and
`ghostty.installed` marker are removed by hand, and so is the GPU kits' former shared runner
`~/.pi/agent/packages/pi-gpu-common/tmux-job.ts`: the kits (`colab-llm`, `vast-llm`, `azure-llm`), tmux's last users,
run their Pi jobs with `mux-job` ([GPU kit jobs](pi-harness.md#gpu-kit-jobs)). Ghostty.app, an installed CaskaydiaCove
font and a `tmux` binary (Homebrew, distribution package) are never uninstalled: remove tmux yourself if nothing else
needs it. Each install writes the install record without the component and dependency names the manifest no longer has.

### Retired: delta, glow, Elixir, gh-dash, lnav and jless

- `delta` (opt-in, git-delta as the git and lazygit pager): git falls back to its standard pager and lazygit to its own
  diff. Its config, marker and pinned release are removed by hand; a shell that inherits the overlay's
  `LG_CONFIG_FILE` from a process started before the sync drops it. A Homebrew `git-delta` or a distro `delta` stays.
- `glow` (opt-in, Markdown viewer): read lane briefs, result files and runbooks in Neovim (`nvim -R FILE`) or `less`.
  Its config, marker and pinned release are removed by hand; a Homebrew or distro `glow`, glow's log directory
  (`~/Library/Caches/glow`, `~/.cache/glow`) and an empty `~/.local/share/glow` stay.
- Elixir is no longer a default dependency (`elixir` and `lsp-elixir` are gone), and Neovim has no ElixirLS server,
  Elixir parser or Elixir indent any more. The ElixirLS release Loomatic unpacked itself is removed by hand. A package
  manager's Elixir, Erlang or ElixirLS, and an ElixirLS that Mason installed, are never uninstalled: the first install
  after this change printed the removal command for each copy it found, for example on macOS

  ```sh
  brew uninstall elixir-ls elixir
  brew uninstall erlang   # Homebrew refuses while another formula needs it
  nvim --headless "+MasonUninstall elixir-ls" +qa   # only if Mason installed it
  ```

  and on Linux `sudo apt-get remove elixir` (`sudo dnf remove elixir`, `sudo pacman -Rs elixir`, `yay -Rs elixir-ls
  elixir`). ElixirLS's Mix cache (`~/Library/Caches/mix/installs`, `~/.cache/mix/installs`) and the installed Elixir
  tree-sitter parser are not Loomatic's either: remove them by hand (`:TSUninstall elixir` in Neovim).
- `gh-dash` (opt-in, GitHub dashboard): use `gh pr list`, `gh pr status` and `gh issue list`. Its config,
  `gh-dash-diff-pager`, marker and pinned release are removed by hand; gh-dash's own state and cache, and a Homebrew
  `gh-dash` or `gh` extension, stay.
- `lnav-jless` (opt-in, lnav and jless): `mux-job log` and `tail -F` follow the mux-job logs, and `jq` (the
  `agent-shell` toolbelt) reads JSON. Its marker and pinned releases are removed by hand; lnav's own configuration and
  state (`~/.config/lnav`, `~/.lnav`) and a Homebrew or distro lnav or jless stay.

### Retired: chafa and yaml-tools

`chafa` (terminal image previews) is no longer a default dependency: nothing in Loomatic uses it. `yaml-tools` is gone
too: it installed yamllint and PyYAML into the user's Python with `pip install --user --break-system-packages` (or the
distribution's packages on Linux); `yamllint` is now a pinned uv tool, and no Loomatic script imports PyYAML. Neither is
ever uninstalled: an unmanaged `~/.local/bin/yamllint` (the pip script's link) moves to the bootstrap backup when the
pinned yamllint installs, and the first install after this change, while the install record still names them, prints
the removal command for each copy it finds, for example

```sh
brew uninstall chafa
python3 -m pip uninstall --break-system-packages yamllint PyYAML   # keep PyYAML if your scripts import yaml
sudo apt-get remove chafa yamllint python3-yaml                    # Linux (dnf, pacman and yay likewise)
```

### Retired: yazi

The opt-in `yazi` component and its pinned `yazi` dependency (file manager) are gone. Its config, marker and pinned
release are removed by hand; a Homebrew or distribution `yazi`, yazi's own state and cache, and an empty
`~/.config/yazi` or `~/.local/share/yazi` stay. Each install writes the install record without the `yazi` names. An
overlay `[selection]` (or `--components`/`--dependencies`) still naming `yazi` stops the install before anything is
written, saying it was removed: drop it from the selection.

### Retired: lane ownership, `mux handoff` and the foreground advice

Lane ownership enforcement, `mux handoff` and the warn-only foreground advice are gone (#159). Their modules, the Pi
`foreground-advice.ts` and the foreground advice's hook group in `~/.claude/settings.json` and `~/.codex/hooks.json` are
removed by hand.

### Retired: the lane authority guard

The lane authority guard is gone (#167): its text guard, exec-time shims, pre-push hook, hook groups, Pi bridge, lane
capabilities (`lane start --allow`, `lane allow`) and the bytecode compile of the installed trees that served its
hooks. Its package `~/.local/lib/mux/lane_auth/`, its hook groups (Claude Code, Codex, Antigravity's
`loomatic-lane-authority`) and `~/.pi/agent/packages/loomatic-core/lane-authority.ts` are removed by hand, and the
`mux_lane` sync drops the lane shims. For one release `~/.local/lib/mux/lane_authority.py` stays as an always-allow
stub: harness sessions and lanes started before the sync still run the guard's hook (a framed hook refuses an answer
without the guard's token) or its pre-push hook.

### Retired: `mux-layout` and `herdr-layout`

The pane arranger is gone (#251): panes are arranged in the Rex and Herdr apps. The next sync drops its Herdr key
bindings (`~/.config/herdr/config.toml`) and the Rex "Layout…" action (`~/.config/rex/init.lua`); its commands
`~/.local/bin/mux-layout` and `~/.local/bin/herdr-layout` and its modules under `~/.local/lib/mux` stay until removed
by hand.

### Retired: tfswitch

The opt-in `tfswitch` component (Terraform version switcher) is gone (#255): Terraform comes from mise, per project
([Runtime policy](#runtime-policy)). tfswitch was a version manager installed by a version manager, and its one global
`terraform` link let a pane or lane switch the version under another. Its marker, mise install with its
`~/.local/bin/tfswitch` link, and the Terraform versions and `terraform` link tfswitch wrote are removed by hand; a
Homebrew `tfswitch` stays too. Each install writes the install record without the name. A `--components` list, a pinned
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

`installer/manifest.toml` is the source of truth: each component's sources, install targets, `consequences` and
package-list entries (`installer/sync.py list`; `preview --components NAME` shows the targets). The defaults on macOS
and Linux, with the machine's backend, `rex` or `herdr` ([one backend per machine](#one-multiplexer-backend-per-machine)):

| Component | What it brings |
|---|---|
| `zsh` | the zsh configuration ([shell notes](shell-and-editor.md)); zsh and antidote from the package lists ([antidote](#antidote); manual steps on access-only); on macOS an empty `~/.hushlogin`, so new terminals print no "Last login" line |
| `git` | `~/.gitconfig`, `agent-aware-ssh-sign`, `git-ff-default`; git from the package lists ([Git and SSH](#git-and-ssh)) |
| `claude`, `codex`, `pi`, `antigravity` | each harness's managed files and pinned CLI ([AI harnesses](#ai-harnesses)); `pi` also its helpers (`safe-run`) |
| `orchestration` | the shared orchestration skill and the Codex lane hooks (Antigravity's copy comes with `antigravity`) |
| `engram-memory` | the `agent-memory` CLI, hooks and skill for Codex and Claude ([Engram memory](pi-engram-memory.md)) |
| `worktrunk` | the Worktrunk config and hooks, `wt-hydrate` and `wt` (every harness component installs `wt` too) |
| `mux` | `lane`, `lane-heavy`, `mux-service`, `mux-job`, `mux` and `~/.local/lib/mux` ([neutral commands](mux.md)) |
| `rex` | macOS: the Rex config, `rex-app-settings`, the `rex` CLI shim and Rex.app (`rex-app` cask); Linux: only the pinned `rex` server binary, so a Linux machine can be a Rex host; both: `rex skill setup` ([Rex](rex.md)) |
| `herdr` | the Herdr config, `herdr-service`, `herdr-job`, `via-mac-egress`, the `autoname` and `laneguard` plugins and the pinned Herdr TUI ([Herdr](herdr.md)) |

Every harness component implies `agent-shell` (the manifest's `implies`; an install says so in one `Implied
components` line): the agent toolbelt every root contract names, packages only: the search tools (`ripgrep fd jq fzf
gh`), the shell tools (`uv yq shellcheck shfmt actionlint ast-grep glab`) and the implementation skill's focused checks
(`timeout yamllint`). Validation refuses an `implies` cycle and an implied component that is not of the `dependencies`
kind. A configuration-only sync keeps an implied component the home already has (`Implied components: also keeping`)
and installs none it lacks (`Configuration only: implied components not installed`).

Former defaults, kept where a home has them: `nvim` (`~/.config/nvim` and, from the package lists, `ripgrep fd uv`,
Node 24.24.0, the Neovim toolchain (Neovim, the tree-sitter CLI, the C compiler, `make unzip tar curl`), `lazygit`, the
default [language servers](#language-servers), StyLua and `ruff`) and `ssh` (`~/.ssh/config`). `install --yes` without
`--components` syncs a `former_default` component whose marker exists or which the install record names, and nothing is
uninstalled; a fresh home gets them only from the overlay's `[selection]` or `--components`
(`components = ["nvim", "ssh", "toolkit", "agent-shell", "browser-debug", "git", "herdr", "zsh"]` restores the former
default set).

Opt-in: `colab-llm` ([Colab](colab-llm.md)), `vast-llm` ([Vast.ai](vast-llm.md)) and `azure-llm` ([Azure
GPU](azure-llm.md)), whose Pi packages run their jobs with `mux-job` ([GPU kit jobs](pi-harness.md#gpu-kit-jobs));
`bash-login` (`~/.bash_profile`, the [access-only profile](#profiles)'s login wiring); `kubernetes-azure`
([below](#kubernetes-on-azure-opt-in)); `herdr-app` ([Herdr app; herdr-core on Linux is a manual
step](herdr.md#herdr-app-and-herdr-core)); `discord` ([Discord bot CLI](discord.md)); `browser-debug` ([Playwright
CLI](browser-tools-and-process-lifecycle.md)); `semgrep` (Semgrep with local rules); `posting` ([API
client](posting.md)); `lazydocker` and `harlequin` ([container and SQL TUIs](lazydocker-harlequin.md)); `toolkit`, the
people tools (`bat glances watch direnv tree pv lazygit gitleaks`; where it is installed, the shared skills have agents
scan staged changes with gitleaks and read glances once in JSON, and leave the interactive ones to people); `lsp-extra`
([language servers](#language-servers)); and the stack-specific [opt-in tools](#opt-in-tools). Loomatic installs what
its defaults and the agents need, nothing for people alone: list the opt-ins you want on every machine in your
overlay's [`[selection]`](#overlay-your-machine-local-files-from-a-repository-of-your-own).

- **Installed means recorded.** The configuration-only sync keeps an opt-in component current only where the install
  record names it or its marker `~/.local/state/loomatic/<component>.installed` exists, written by the install only
  (the manifest check enforces it), never a path the tool can create itself. A component installed before this rule and
  missing from the record is not found: install it once with `--components <name>`. A component that now carries a
  former plain dependency names it in `adopts_dependencies` (`browser-debug` adopts `playwright-cli`, `semgrep` adopts
  `semgrep`; the manifest check allows only names `[retired.dependencies]` maps to it): a record listing them all
  counts as having the component, skill included.
- **Tool instructions come with their tool.** An opt-in component may carry a shared skill (`[optional.<skill>]
  component = "<name>"` in `skills/selection.toml`: `discord`, `browser-debug`, `semgrep`, and `api-probes` with
  `posting`). Every harness sync installs the skill where the component is installed and retires it elsewhere (an exact
  copy to the backup; an edited copy stays and is reported); selecting the component alone also syncs the installed
  harnesses, so the skill arrives at once. No contract or always-installed skill says "if installed".
- **Dependencies-kind components** (`agent-shell`, `browser-debug`, `semgrep`, `lazydocker`, `toolkit`,
  `kubernetes-azure`) are only their packages: with `--skip-dependency-install`, one the home lacks is neither marked,
  recorded nor enabled (one it has stays, with its skill).
- **Evaluated, not adopted:** fff (an MCP search index) and RTK (an output-rewriting hook); the contracts send agents
  shell-first with bounded output.

Install notes the [inventory](#inventory) does not show:

- Node 24.24.0 is mise's `node`, which replaced nvm, selected by every component with an `npm:` key (`pi`, `nvim`,
  `lsp-extra`, `browser-debug`), installed first and linked from `~/.local/bin` with `npm` and `npx`. Its consumers (the
  `pi` and `playwright-cli` shims, `pi install`, the local Pi packages' `npm ci`) run it by its resolved path, never
  through shell startup. An old `~/.nvm` and `npm install -g --prefix ~/.local` copies of Pi and the Playwright CLI stay:
  the explicit install that moves the shims off them (`install --yes --components pi,browser-debug`) names their `rm -rf`.
- On macOS `timeout` is Homebrew `coreutils`, linked unprefixed (only the tools macOS has are g-prefixed; `gnubin` stays
  off `PATH`).
- `check_agent_shell_tools.py` probes the toolbelt's pins as floors: a newer copy of your own first on `PATH` passes.
  ruff, Semgrep and the toolkit come as CLIs only: no hook, CI job or project configuration.
- The tree-sitter CLI, a single binary, also leaves its platform-named file (`tree-sitter-linux-x64`, ...) in
  `~/.local/bin`. Neovim and tree-sitter stay on the minor lines the Neovim config and `setup_nvim.py` require (`0.12+`,
  `0.26.1+`); a minor bump is a change of its own ([nvim-treesitter notes](nvim-treesitter-bootstrap-notes.md)).
- glances replaced btop; an installed `btop` stays, like every Homebrew or distribution copy of a tool now from mise
  ([copies](#copies-from-homebrew-or-the-distribution)). A former archive install's `~/.local/share/<tool>/<version>`
  is yours to remove (its `~/.local/bin` link moves to the run's backup).

### Language servers

Neovim enables a server only while its executable is on `PATH` (Mason's `bin` counts), so each works as soon as it is
installed and costs nothing where it is not. They come from the package lists on an explicit install (pins: the
[inventory](#inventory), rows 47-61 and 63; each `npm:` key locked through aube and run on mise's Node):

- `nvim`: `basedpyright`, `ruff` (lint, format, imports; a uv tool), `lua_ls`, `marksman`, `ts_ls` (`typescript` and
  `typescript-language-server`), `html`, `cssls`, `eslint` and `jsonls` (one package, `vscode-langservers-extracted`),
  `bashls` (ShellCheck diagnostics), `dockerls`, `docker_compose_language_service`, `yamlls`, `taplo`, and StyLua;
- `lsp-extra` (opt-in): `gopls` (built with your Go), `terraformls`, `postgres_lsp` and `tailwindcss`;
- by hand: `rust_analyzer` (`rustup component add rust-analyzer`, the toolchain's version).

Mason never downloads the opt-in servers: it only fills in a missing default server or tool (and `lemminx` and
`prettierd`, which the bootstrap does not install). Install them where you have their stacks (Go first for gopls), or
name `lsp-extra` in an overlay `[selection]`:

```sh
python3 installer/sync.py install --yes --components lsp-extra
rustup component add rust-analyzer
```

`postgres_lsp` is the Postgres language server (PostgreSQL is the database the skills and Harlequin target): `sqlls`
(`sql-language-server` 1.7.1, its last release) does not install on Node 24, since its `sqlite3` dependency has no
prebuilt binary there and its bundled node-gyp fails to build one.

### Opt-in tools

Stack-specific tools are opt-in components, one per tool, outside every default: install them on the machines that need
them with `install --yes --components <names>`, or list them under `components` in your overlay's
[`[selection]`](#overlay-your-machine-local-files-from-a-repository-of-your-own) (per machine under
`[machines.<label>.selection]`), never in the manifest; an explicit install keeps them current (the post-merge sync
installs no package). Sources and pins: the [inventory](#inventory).

| Component | Tool |
|---|---|
| `pandoc` | document converter; no LaTeX engine |
| `act` | GitHub Actions run locally in Docker (needs a running Docker) |
| `psql` | PostgreSQL client for databases outside Docker (Homebrew `libpq` is keg-only: `env.zsh` puts it on `PATH`) |
| `redis-cli` | Redis/Valkey client for servers outside Docker (Homebrew `redis`, never started; distro `valkey`, with `valkey-cli` and its `redis-cli` link) |
| `hadolint` | Dockerfile linter |
| `ty` | Astral's Python type checker |
| `bash` | bash 4+ on macOS (`/bin/bash` is 3.2); nothing on Linux (the distribution's bash) |
| `1password-cli` | 1Password CLI `op` ([1password-cli](#1password-cli)); Loomatic never runs it: no probe, sign-in or secret read |
| `dive` | Docker image layer explorer, beside `lazydocker` |

`k9s`, `stern` and `argocd` come with `kubernetes-azure`, the stack-specific language servers with `lsp-extra`. All of
them at once, as an overlay selection (or the same list in `--components`):

```toml
[selection]
components = ["kubernetes-azure", "lsp-extra", "pandoc", "act", "psql", "redis-cli", "hadolint", "ty", "bash",
              "1password-cli", "dive"]
```

### Retired dependency names

The dependency engine is retired: former dependency names and aliases are components now. `[retired.dependencies]` in
`installer/manifest.toml` maps each former name to the components that carry it (an empty list: a documented manual
step, such as `az-log-analytics`, `lsp-rust` or `herdr-core`, or `tfswitch`, whose component
[retired](#retired-tfswitch)). `--dependencies` and an overlay's `[selection]` `dependencies` still accept such a name:
it selects those components, with one `Deprecated:` line on stderr naming the new spelling, unless `--components` or
`--dependencies` (or their environment knobs) choose the run's selection. Move the names to `components` when
convenient. `full` and `base` select `agent-shell`, `git`, `herdr`, `nvim`, `toolkit` and `zsh` (`full` also
`browser-debug`); `nvm` selects the whole `pi` harness, so name `nvim`, `lsp-extra` or `browser-debug` instead for Node
without Pi. Any other name (`all` and `default` included) fails closed before anything is written (`Unknown selection
item: NAME`; a name Loomatic removed, such as `tmux`, names its "Retired" section). `preview` shows what a retired name
selects; `doctor` checks nothing for it and names the install command. `none` among `--dependencies` selects nothing.

### Kubernetes on Azure (opt-in)

`kubernetes-azure` syncs no files: on an explicit install it brings the AKS toolchain at exact pins, the same on macOS
and Linux (x64/ARM64): kubectl, helm, kubelogin, k9s, stern and the Argo CD CLI from mise, and azure-cli from
`installer/uv-tools.toml` with pip (`az extension add` runs it; `az upgrade` is not used) (the [inventory](#inventory),
rows 10-17). kubelogin is `aqua:Azure/kubelogin`, the AKS credential plugin (its `--login azurecli` uses az), never
int128's OIDC plugin a bare `kubelogin` names. The log-analytics extension is a manual step
([az-log-analytics](#az-log-analytics)). Nothing logs in, writes a k9s or argocd config or touches a kubeconfig: `az
login`, `argocd login`, `~/.azure` and `~/.kube` stay yours.

```sh
python3 installer/sync.py install --yes --components kubernetes-azure
```

## AI harnesses

Pi, Claude Code, Codex and Antigravity run as root sessions only, native subagents disabled: every delegated lane is a
separate root CLI session through Rex or Herdr ([root-only orchestration](orchestration.md)). They share the method
skills of `skills/`; Engram is the only memory ([shared Engram memory](pi-engram-memory.md)), native memories are off.
Other shared pieces: [Herdr preferences](herdr.md), [browser tools and process
lifecycle](browser-tools-and-process-lifecycle.md).

| Harness | Default model set in | Runbook |
|---|---|---|
| Pi 1.9.1 | `dotfiles/pi/.pi/agent/settings.json` | [Pi harness](pi-harness.md) |
| Claude Code 2.1.341 | `dotfiles/claude/.claude/settings.json` | [Claude Code](claude-code.md) |
| Codex 0.177.1 | `dotfiles/codex/.codex/config.toml` | [Codex](codex.md) |
| Antigravity CLI 1.5.28 | `dotfiles/antigravity/.gemini/antigravity-cli/settings.json` | [Antigravity](antigravity.md) |

The shipped model and effort values are the author's choices; set your own in those files. Which models a harness
offers depends on the account you sign in with. The bootstrap never logs in, buys usage, runs paid prompts or
starts/restarts Rex or Herdr; logins stay user-owned.

### Pinned harnesses

Claude Code 2.1.341, Codex 0.177.1, Pi 1.9.1, Antigravity CLI (agy) 1.5.28 and Worktrunk 0.84.0 are exact pins, the
same on macOS and Linux, always from the pinned official artifacts with self-updates off, so every machine runs the same
versions. Claude Code, Codex, agy and Worktrunk (`aqua:max-sixty/worktrunk`, with the `worktrunk` component and every
harness) come from `installer/mise.toml`: an explicit install runs `mise install --locked`, each archive checked against
`installer/mise.lock`'s sha256, and links their executables from `~/.local/bin`; `check_claude_runtime.py`,
`check_antigravity_runtime.py` and `check_worktrunk_runtime.py` check the pinned version (agy's also that
`~/.local/bin/agy` links into mise's install). Pi is the `npm:@earendil-works/pi-coding-agent` key (its npm graph locked
through aube) on mise's Node 24.24.0: `~/.local/bin/pi` is a managed shim that runs its `cli.js` on that Node's resolved
path, never the `PATH`'s, a project's or nvm's Node, with `PI_SKIP_VERSION_CHECK=1`. herdr 0.9.5 is the `herdr`
component's mise key.

Only the bootstrap-managed copy satisfies a pin: any other, even at the pinned version (older, newer or unmanaged), is
reported and replaced, and a different `~/.local/bin/<command>` moves into the run's backup, never deleted in place.
Package-manager and self-installer copies (Homebrew casks and formulae such as `pi-coding-agent`, distro or AUR
packages, Codex's standalone package, Claude Code's native-installer versions, the former `~/.local/share/claude-code`,
`codex`, `antigravity` and `worktrunk` archive installs) are not uninstalled: they stay shadowed, so a package upgrade or
an updater never decides what runs.

Self-updaters are off through each tool's own documented setting: Claude Code `env.DISABLE_AUTOUPDATER` in
`~/.claude/settings.json`; Codex `check_for_update_on_startup = false` plus the app-server daemon's
`updater.autoUpdateEnabled = false` (an existing daemon's package copy is reselected at the pin with `codex app-server
daemon update --from-cli --yes`: [Codex](codex.md)); agy `AGY_CLI_DISABLE_AUTO_UPDATE=true` from the managed zsh env.
herdr and Pi only announce updates. Moving a pin is a repository change followed by a bootstrap on every machine.

## Package sources

The package lists (`installer/Brewfile`, `installer/Brewfile.optional`, `installer/linux-packages.txt`,
`installer/mise.toml` with `installer/mise.lock` and its npm sidecars, `installer/uv-tools.toml`) and the steps that
read them: one inventory row per managed package (83), its source per platform and profile, the rules behind each
choice, and the manual prerequisites in bootstrap order. No component has an installer of its own any more, and the
manifest refuses one; `installer/tests/test_package_lists.py` holds the lists to this inventory. The pins, the default
and opt-in split and the platforms checked (macOS, and Arch-family Linux for the distro packages) are the author's
defaults; a fork changes them in the package lists. How each row moved to the lists is in the history of #171, #249,
#256 and #262.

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
- The shell activates mise in every zsh but a plain `zsh -c` ([mise activation](shell-and-editor.md#mise-activation));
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

The commands are in [AGENTS.md](../AGENTS.md#commands) and [CONTRIBUTING](../CONTRIBUTING.md#running-the-gate): a unit's
tests (`uv run pytest tools/<unit>`, `installer`, `tests/dotfiles`; `-n auto` for the whole unit), the repository tests
(`uv run pytest tests/repo`; bare `uv run pytest` adds `tests/testkit`), a Pi package's `node --test`, `uv run ruff
check`, and `python3 installer/sync.py verify [--changed [REF]]`, the installed-runtime probes. Run the focused tests of
the area you changed; the runbooks list them. How pull requests are gated (feature pull requests into `develop` on the
workstation, a `develop -> main` promotion with CI green and `verify --changed`): [the develop
flow](orchestration.md#gating-pull-requests-the-develop-flow). The details live beside the code:

- Test layout and hermetic tests: AGENTS.md, "Coding style and tests"; the test kit's pytest plugin (the hermetic
  environment and temporary `HOME`), `tests/testkit/src/loomatic_testkit/plugin.py`; `system_path()` and
  `check_gate_python.py`, `tests/testkit/src/gate_python.py`; the mux suites' extras, `tools/mux/tests/conftest.py`.
- The installer's suites install from a fixture repository, never the checkout's trees:
  `installer/tests/fixture_tree.py`; pr-gate reruns the assertions about the real trees
  (`tests/repo/test_installer_real_trees.py`). A guard about secrets, privacy, machine-local data or neutrality always
  reads the real files.
- A restructuring that must leave installed homes unchanged proves it with `python3 tests/repo/compare_staged_homes.py
  --base <base> [--head HEAD]` (exit 0 equal, 1 different, 2 an install failed; usage in its docstring).
- CI: each workflow's header comment in `.github/workflows/` (`pr-gate.yml`, `unit-<name>.yml`, `_python-unit.yml` and
  `_node-unit.yml` with what each installs and why, `nightly.yml`, `nightly-rerun.yml`). `tests/repo/test_ci_paths.py`
  keeps each unit's paths equal to the closure its manifests declare (its `reads` include the docs its suites compare)
  and to `.agents/forge.toml`'s `[[expected_jobs]]`; a change to any other doc runs only `pr-gate`. The workflows have
  read-only permissions (`nightly-rerun.yml` adds `actions: write` and `checks: read`), use no secrets and no
  `pull_request_target`, and pin every action by commit SHA.
- `installer/sync.py verify`: the docstring of `installer/lib/loomatic_installer/verify.py` (the probes, `--changed`
  and its `RUNTIME` map, a missing runtime skipped and never passing, a failed probe retried once, the exit codes). It
  probes only the multiplexer backends the home has (the record's components or its profile's `mux_backend`; with no
  record, the command on `PATH`), and a backend's probe skips its `~/.local/lib/mux` checks where the record lists no
  `mux` component (`access-only`'s manual Rex).

## Shell, editor and terminal notes

Moved to [shell-and-editor.md](shell-and-editor.md): zsh startup, the agent tool shell, antidote and compinit, direnv,
mise activation, the fresh default branch and Neovim.
