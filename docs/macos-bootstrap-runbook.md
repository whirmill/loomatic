# macOS bootstrap runbook

macOS uses the same entry point as Linux. Homebrew covers general dependency
installation; the AI harnesses and herdr use the same pinned official artifacts
as Linux ([Pinned harnesses](#pinned-harnesses)).

## What the script does

1. Selects the Darwin defaults: `zsh`, `git`, `mux`, the AI harnesses (`codex`, `pi`, `claude`, `antigravity`)
   and their shared pieces (`orchestration`, `engram-memory`, `worktrunk`), with the machine's one multiplexer
   backend, `rex` or `herdr`, from its choice (`--mux-backend`; none when nothing chose one:
   [one backend per machine](bootstrap.md#one-multiplexer-backend-per-machine)). The
   former Ghostty config and tmux profile are retired
   ([Retired: Ghostty and the tmux profile](cleanup.md#retired-ghostty-and-the-tmux-profile)).
   `nvim` and `ssh` are opt-in (a home that already has them keeps them); the overlay's
   [`[selection]`](bootstrap.md#overlay-your-machine-local-files-from-a-repository-of-your-own) or
   `--components` adds them.
2. Installs through Homebrew (`brew bundle` with `installer/Brewfile`): `git` and `zsh` (the default git
   and zsh components) and, on a machine that chose Rex, Rex.app's cask (the rex component; an existing app is
   adopted), and what the harnesses bring (the `agent-shell` component's toolbelt: `coreutils`, `gawk`, `gnu-sed` (`gsed`) and `flock` with `brew bundle`,
   every other tool from `installer/mise.toml` (#249), and `yamllint`, an exact pin in `installer/uv-tools.toml`, never
   Homebrew). The Herdr TUI is no dependency: an explicit
   install puts it in from `installer/mise.toml` with the `herdr` component, on a machine that chose Herdr (one backend
   per machine: [bootstrap](bootstrap.md#one-multiplexer-backend-per-machine)). The `nvim` component adds, from the
   package lists (`installer/mise.toml`, and `brew bundle` with `installer/Brewfile.optional` for `make`, archive tools
   and `curl`), Neovim 0.12.7, the tree-sitter CLI 0.26.13, `make`, archive tools, `curl`, the language servers,
   `stylua`, `ruff` and `lazygit`; the `toolkit` component (`bat glances watch direnv tree pv gitleaks lazygit` from
   the package lists) and `full` (every former default) are opt-in. Claude Code, Codex, agy, herdr and Worktrunk come from their pinned
   official artifacts, not Homebrew; Pi and the Playwright CLI from `installer/mise.toml` (`npm:` keys on mise's
   Node 26.15.1, run by managed `~/.local/bin` shims), so nothing is written into brew-owned paths such as a
   `pi-coding-agent` formula's `/opt/homebrew/bin/pi`. Treesitter parser builds also need Apple Command
   Line Tools (`xcode-select --install`).
3. Installs Node 26.15.1 from `installer/mise.toml` with the components that run on it (`pi`, `nvim`, `lsp-extra`,
   `browser-debug`); nvm is no longer installed or used (F7), and an existing `~/.nvm` is left for you to remove.
4. Syncs managed files as real files, backing up conflicts into
   `~/.local/state/loomatic/backups/<YYYYmmdd-HHMMSS>/` (the 10 most recent
   runs are kept).
5. Keeps auth, sessions, logs, caches, shell secrets, SSH keys, Git identity,
   approvals and local overlays machine-local.

## Pinned harnesses

The AI harnesses, herdr and Worktrunk are exact pins from their official artifacts (Pi: its npm
package, locked in `installer/mise.lock`, on mise's Node), the same as on Linux; Homebrew copies (casks and formulae such as `herdr` and `pi-coding-agent`) stay installed and
shadowed. Versions, the managed paths and the self-updater settings:
[pinned harnesses](bootstrap.md#pinned-harnesses).

## Opt-in tools

Stack-specific tools (pandoc, act, psql, redis-cli, hadolint, ty, the 1Password CLI, dive, Homebrew bash 4+ and the
opt-in language servers) install only on request: the list, how each installs and the command are in
[Opt-in tools](bootstrap.md#opt-in-tools).

## Kubernetes on Azure (opt-in)

The `kubernetes-azure` component installs the AKS toolchain at the same pins as Linux, from the package lists
(kubectl, helm, kubelogin, sofka, kdash, stern and argocd with `mise install --locked`, mise from `installer/Brewfile`;
azure-cli from `installer/uv-tools.toml`) and seeds kdash's theme where `~/Library/Application Support/kdash/config.yaml`
is absent; Homebrew's `kubernetes-cli`, `helm`, `stern`, `argocd` and `azure-cli` (and Docker Desktop's kubectl) stay
installed and shadowed by the pinned copies in `~/.local/bin`, and a Homebrew `k9s` stays yours (k9s left the bundle:
[Retired: k9s](cleanup.md#retired-k9s)). The
log-analytics az extension is a manual step. Pins and commands:
[Kubernetes on Azure](bootstrap.md#kubernetes-on-azure-opt-in).

## Fresh machine

```sh
cd ~/Sources/loomatic
./installer/bootstrap                                # first: mise and the pinned Go, then the install (interactive)
./installer/bootstrap --yes                          # first, non-interactive
./installer/sync install --yes                       # afterwards: non-interactive
./installer/sync install --yes --skip-dependency-install   # files only
```

`installer/bootstrap` needs Homebrew ([bootstrap order](package-sources.md#bootstrap-order)): it runs `brew install
mise` when mise is missing and `mise install --locked go`, then the explicit install with its arguments. Without the
pinned Go, `installer/sync` changes nothing and names it.

Neovim only:

```sh
installer/sync install --yes --components nvim --dependencies none
installer/sync doctor --components nvim
installer/sync setup-nvim
```

`installer/sync setup-nvim` works in temporary HOME/XDG directories; pass `--live` only after
it succeeds there.

## After bootstrap

- Fill in `~/.config/zsh/secrets.zsh` (mode 0600), `~/.gitconfig.local` and
  `~/.ssh/config.local`; `~/.codex/config.local.toml` only for rare overrides.
- Set up commit signing and the GitHub auth key: [GitHub keys](github-keys.md).
- Log in to each harness yourself: [Pi](pi-harness.md),
  [Claude Code](claude-code.md), [Codex](codex.md),
  [Antigravity](antigravity.md) (`agy`). Run `loomem install` once for
  the Engram core.
- Herdr's agent integrations (native conversation restore) are installed by
  the `herdr` component for each harness already set up in the home; after a
  harness's first login, rerun the install to add its integration
  ([Herdr](herdr.md)).

## Validation

CI runs the hermetic gate on GitHub-hosted runners; run the workstation gate, with the
installed-runtime checks, on the machine you bootstrapped:

```sh
go test ./tests/repo/...                    # the source checks and the bootstrap dry run (Go env: AGENTS.md)
installer/sync verify --changed   # the installed-runtime probes a change calls for
```

`tests/repo` runs the source validators, hermetic tests and a bootstrap dry-run in a
temporary home. `installer/sync verify` runs the installed-runtime probes (Pi, Claude Code,
Worktrunk, Antigravity, Herdr, Rex; `--changed`: those the change calls for), which run offline against what this machine
has installed; the full list, to run one by hand, is in
[validation](bootstrap.md#validation).
Focused checks per area are listed in the harness runbooks.
