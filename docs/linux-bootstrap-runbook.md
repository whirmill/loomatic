# Linux bootstrap runbook

[`installer/sync`](../installer/sync) (with [`installer/bootstrap`](../installer/bootstrap) first) is the reproducible path for a
fresh Linux machine. Linux is the secondary tier: Linux-only issues are fixed when
they are observed. CI's pull request workflows run on Linux (`pr-gate` and the
unit workflows), and the `on-demand` one, when dispatched, on macOS, Linux or both. Run the workstation gate on the Linux machine itself after a
change made there.

## What the script does

1. Runs no package manager and no sudo: it checks the distro packages of the selection, the defaults' `git` and `zsh`
   (the git and zsh components) and what the harnesses bring: the `agent-shell` component's toolbelt from the package
   lists (uv, yq, ast-grep, glab, shellcheck, shfmt, actionlint, ripgrep, fd, fzf, jq and gh from
   `installer/mise.toml`, #249; the distro packages `coreutils`, `gawk`, `sed` and `util-linux` (flock), checked, with its `sudo pacman -S` named when
   missing; yamllint from `installer/uv-tools.toml`) and Worktrunk (`wt`, from `installer/mise.toml`).
   The Herdr TUI and the pinned `rex` server binary ([Rex server](#rex-server-linux-only)) come from
   `installer/mise.toml` too, with the `herdr` or `rex` component: the machine's one backend
   ([one backend per machine](bootstrap.md#one-multiplexer-backend-per-machine)). The opt-in `nvim` component adds, from the package
   lists (an explicit install checks the distro packages and names any missing one with its `sudo pacman -S`),
   Neovim 0.12.7 and the tree-sitter CLI 0.26.13 from `installer/mise.toml`, a C compiler (`base-devel`), `make`,
   archive tools, language servers, `stylua`, `ruff` and `lazygit`; the `toolkit` component (`bat glances watch direnv
   tree pv gitleaks lazygit`, from the package lists) and `full` (every former default) are opt-in too.
2. Installs antidote with the zsh component from `installer/mise.toml` (`http:antidote`) and links
   `~/.local/share/antidote` to it ([antidote](package-sources.md#antidote)); every later sync names the explicit install
   while that link is missing. Node (26.15.1) comes from `installer/mise.toml` with the
   components that run on it (`pi`, `nvim`, `lsp-extra`, `browser-debug`); nvm is no longer installed or used
   (F7), and an existing `~/.nvm` is left for you to remove.
3. Syncs the default components as real files: `zsh`, `git`, `mux`, the machine's backend (`herdr`, or `rex`), the AI harnesses
   (`codex`, `pi`, `claude`, `antigravity`) and their shared pieces (`orchestration`,
   `engram-memory`, `worktrunk`); `rex` syncs no file on Linux and runs
   `rex skill setup` once the `rex` binary is there; `nvim` and `ssh` are opt-in (kept where a home already
   has them). Old repo-backed directory symlinks inside managed targets are
   expanded first; generated zsh caches such as `~/.zcompdump` are cleared.
   The former Ghostty config and tmux profile are retired
   ([Retired: Ghostty and the tmux profile](cleanup.md#retired-ghostty-and-the-tmux-profile)).
4. Seeds `~/.gitconfig.local` from an old unmanaged `~/.gitconfig` when needed,
   and creates `~/.config/zsh/secrets.zsh`, `~/.gitconfig.local` and
   `~/.ssh/config.local` from examples when missing.

Fallbacks when packages are missing or too old:

- Neovim and the tree-sitter CLI need no fallback (F9): they are `installer/mise.toml` keys since #249, linked into
  `~/.local/bin` (an earlier install's archive link there moves to the run's backup; its `~/.local/share/neovim` or
  `~/.local/share/tree-sitter` directory stays for you to remove).
- herdr, Claude Code (glibc), Codex (musl `codex-package`), agy and Worktrunk are
  not fallbacks: they always come from their pinned official x86_64/ARM64
  artifacts, and Pi from its locked npm package on mise's Node, as on macOS
  ([Pinned harnesses](#pinned-harnesses)). Other architectures and libcs are not
  covered.
- `gh`: `aqua:cli/cli` from `installer/mise.toml` (#249), linked into `~/.local/bin/gh`.
- `lazygit`: `aqua:jesseduffield/lazygit` from `installer/mise.toml` (#249), linked into `~/.local/bin/lazygit`.
- npm packages (Pi, the Playwright CLI, the npm language servers) are never installed with `npm install -g` any more:
  they are `npm:` keys of `installer/mise.toml`, locked through aube, and a system npm's prefix does not matter. A
  former `~/.local/lib/node_modules/@earendil-works/pi-coding-agent` or `@playwright/cli` (the earlier
  `npm install -g --prefix ~/.local` copies) and `~/.nvm` stay until you remove them; the first install after the
  change names them.
- Old npm copies of a harness under nvm (`~/.nvm/versions/node/*/bin/codex`) shadow the managed one only while
  something still puts that Node first on PATH (the managed zsh no longer does): remove them with that Node's npm, for
  example `~/.nvm/versions/node/<v>/bin/npm uninstall -g --prefix ~/.nvm/versions/node/<v> @openai/codex`, or remove
  `~/.nvm`.

## Pinned harnesses

The AI harnesses and Worktrunk are exact pins from their official x86_64/ARM64 artifacts
(Pi: its npm package, locked in `installer/mise.lock`, on mise's Node), the same as on macOS; distro or AUR packages stay installed and shadowed. Versions, the managed paths
and the self-updater settings: [pinned harnesses](bootstrap.md#pinned-harnesses).

## Rex server (Linux only)

Linux pins `rex` 1.0.1, the same version as the macOS Rex.app pin, so the machine can be a
Rex host for lanes (`lane start --machine HOST`, [loomux](loomux.md)): the `rex` component's
`http:rex` key of `installer/mise.toml` (Linux only), the official glibc tarball of that
release, addressed by its commit, with its url and SHA-256 per platform there and in
`mise.lock`; an explicit install runs `mise install --locked` and links it from
`~/.local/bin/rex` (the configuration-only sync installs nothing). macOS has no installer for it: there `~/.local/bin/rex` is the
`rex` component's shim (a darwin-only sync root), so the two never write the same
path. The `rex` component is the backend component of a Linux machine that chooses Rex (`install --mux-backend rex`
or `loomux backend set rex`; [one backend per machine](bootstrap.md#one-multiplexer-backend-per-machine)): it syncs no
file there but its marker, and after the binary is installed runs `rex skill setup` for Claude Code, Codex and
Pi, as on macOS ([Rex](rex.md)). The bootstrap never writes, enables or restarts the systemd units: set up the
server once from the machine that runs Rex.app with `rex server install --label HOST ssh://USER@HOST`
(no sudo; it writes `~/.config/systemd/user/rex.service` and `rex.socket`, whose
`ExecStart` is `~/.local/bin/rex`, and turns lingering on). The copy it installs
in `~/.local/bin` is replaced by the pinned link (and kept in the backup). A
running server keeps its version until it restarts; `systemctl --user restart
rex.service` ends its sessions, so it stays the user's call. Moving the pin: the version, the
release commit's two URLs and both SHA-256 from `https://blob.superlogical.com/api/releases/rex/stable` in
`installer/mise.toml`, then `mise lock` for `http:rex` ([mise rules](package-sources.md#mise-rules)).

## sshd ClientAlive on a Linux machine

A Linux machine's SSH server typically uses `/etc/ssh/sshd_config`, which includes
`/etc/ssh/sshd_config.d/*.conf`. To drop idle SSH sessions after the client
stops responding, the owner can install this drop-in with sudo:

```sh
sudo tee /etc/ssh/sshd_config.d/50-clientalive.conf >/dev/null <<'EOF'
ClientAliveInterval 60
ClientAliveCountMax 3
EOF
sudo sshd -t
sudo systemctl reload sshd
sudo sshd -T | grep -i clientalive
```

The verification should show `clientaliveinterval 60` and
`clientalivecountmax 3`. To roll back, remove the drop-in, validate and reload
the same unit:

```sh
sudo rm /etc/ssh/sshd_config.d/50-clientalive.conf
sudo sshd -t
sudo systemctl reload sshd
```

## Opt-in tools

Stack-specific tools (pandoc, act, psql, redis-cli, hadolint, ty, the 1Password CLI, dive and the
opt-in language servers) install only on request: the list, how each installs and the command are in
[Opt-in tools](bootstrap.md#opt-in-tools).

## Kubernetes on Azure (opt-in)

The `kubernetes-azure` component installs the AKS toolchain at the same pins as macOS, from the package lists
(kubectl, helm, kubelogin, sofka, kdash, stern and argocd with `mise install --locked`; azure-cli from
`installer/uv-tools.toml`) and seeds kdash's theme where `~/.config/kdash/config.yaml` is absent; the installer runs no sudo: a missing distro `mise` is reported with its `sudo pacman -S`
command (exit 75). Distro packages stay installed and shadowed; the log-analytics az extension is a manual step.
Pins and commands: [Kubernetes on Azure](bootstrap.md#kubernetes-on-azure-opt-in).

## Fresh machine

```sh
cd ~/Sources/loomatic
./installer/bootstrap        # mise (the distribution's package) and the pinned Go, then the install
```

`installer/bootstrap` runs no `sudo`: install mise from the distribution first (it names the package when missing),
then it runs `mise install --locked go` and the explicit install with its arguments; afterwards use `installer/sync`.
The `access-only` profile needs neither ([access-only](package-sources.md#access-only-a-no-root-linux-host)).

On a headless host, skip GUI-oriented components:

```sh
LOOMATIC_PACKAGES="zsh nvim codex git ssh" installer/sync install --yes
```

With the toolchain already installed, sync the configuration only (no package step):

```sh
installer/sync install --yes --skip-dependency-install
```

The installer never runs sudo or a package manager's install: an explicit install
checks the selected distro packages (`installer/linux-packages.txt`, git and zsh
among the defaults), syncs everything else and, when one is missing, exits 75 with
a `PENDING` line naming the exact `sudo pacman -S --needed ...` and the rerun
([Install behavior](bootstrap.md#install-behavior)).

## Running lanes on this machine from another one

To run delegated lanes on this machine from a coordinator elsewhere, save it on
the coordinator's machine (a user step): as a Rex host with `rex server install
--label <label> ssh://<user>@<host>` ([Rex server](#rex-server-linux-only)), as a
Herdr machine with `herdr machine add <user>@<host> --label <label>` (it
authenticates and prepares this machine's Herdr server), or both. Keep
passwordless SSH from there, mask the suspend targets on a laptop
(`sudo systemctl mask sleep.target suspend.target hibernate.target
hybrid-sleep.target suspend-then-hibernate.target`) and set this machine's
heavy-command slots (`LANE_HEAVY_MAX`) in
`~/.config/zsh/secrets.zsh` if the default does not fit.
See [Lanes on other machines](orchestration.md#9-lanes-on-other-machines).

## Neovim only

```sh
installer/sync install --yes --components nvim --dependencies none
installer/sync doctor --components nvim
installer/sync setup-nvim
```

`installer/sync setup-nvim` runs Lazy sync, missing Mason tools, Treesitter parsers, health
and two startup smokes in a temporary HOME/XDG tree. Use `--xdg-root <dir>` to
keep the evidence and `--live` only after the isolated run passes. See the [Treesitter notes](nvim-treesitter-bootstrap-notes.md).

## Harnesses

Logins stay user-owned (`claude auth login`, `codex login`, Pi's `/login` for
its default provider plus any provider keys in `~/.config/zsh/secrets.zsh`,
`agy` for Antigravity). Runbooks: [Pi](pi-harness.md),
[Claude Code](claude-code.md), [Codex](codex.md), [Antigravity](antigravity.md). For commit signing, your shells
use plain `ssh-keygen` unless `~/.gitconfig.local` opts into 1Password (the signer
then finds `/opt/1Password/op-ssh-sign` on Linux); harness and GitHub keys are per
machine (see [GitHub keys](github-keys.md#more-than-one-machine)).

A headless Linux machine (SSH sessions, a Rex or Herdr server started over
SSH) needs its own Antigravity sign-in, stored outside the desktop keyring:
see [Linux: sign in for headless use](antigravity.md#linux-sign-in-for-headless-use).

## After bootstrap

1. Fill in `~/.config/zsh/secrets.zsh` (mode 0600), `~/.gitconfig.local` and
   `~/.ssh/config.local`.
2. Set up signing and GitHub keys: [GitHub keys](github-keys.md).
3. Make `zsh` the login shell and open a new one:

   ```sh
   chsh -s "$(command -v zsh)"
   exec zsh
   ```

   The first interactive shell clones antidote's plugins (git 2.29 or newer) and is slower.
4. Run `loomem install` once for the Engram core.

## Validation

```sh
go test ./tests/repo/...                                          # the source checks and the bootstrap dry run (Go env: AGENTS.md)
go test ./tools/installer/internal/syncmain -run Symlink        # a focused area of the installer (Go env: AGENTS.md)
installer/sync verify --changed                        # the installed-runtime probes a change calls for
```

`tests/repo` validates sources and dry-runs bootstrap with a temporary home; it
installs nothing and uses no logins, MCP servers or inference. The runtime
probes run offline against what this machine has installed
([validation](bootstrap.md#validation)).

## Backups

Conflicting files move into one directory per run,
`~/.local/state/loomatic/backups/<YYYYmmdd-HHMMSS>/`, laid out like the home;
the 10 most recent runs are kept. Retention, and the older backup directories
to remove by hand, are described in
[install behavior](bootstrap.md#install-behavior).

## Bootstrap TODO

- Optional Rust toolchain through the official `rustup` flow.
