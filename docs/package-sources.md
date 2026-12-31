# Package sources

The package lists (`installer/Brewfile`, `installer/Brewfile.optional`, `installer/linux-packages.txt`,
`installer/mise.toml` with `installer/mise.lock` and its npm sidecars, `installer/uv-tools.toml`) and the steps that
read them: one inventory row per managed package (89), its source per platform and profile, the rules behind each
choice, and the manual prerequisites in bootstrap order. No component has an installer of its own any more, and the
manifest refuses one; `tools/installer/internal/pkglists/table_test.go` holds the lists to this inventory. The pins, the default
and opt-in split and the platforms checked (macOS, and Arch-family Linux for the distro packages) are the author's
defaults; a fork changes them in the package lists. How each row moved to the lists is in the history of #171, #249,
#256 and #262.

## Source rules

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
   stays a system package: mise itself; git, zsh, bash, curl, coreutils, gawk, GNU sed, flock, tar, make, unzip, tree, procps-ng (watch),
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

## Package steps

A component names the package-list entries it needs in `installer/manifest.toml`, per list: `packages = { brew =
[...], distro = [...], mise = [...], uv = [...] }` (lazydocker: `mise = ["aqua:jesseduffield/lazydocker"]`, with `brew
= ["mise"]` and `distro = ["mise"]` for mise itself). An explicit `installer/sync install`, before any configuration is written, runs for the selected components only,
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
   version dropped) is removed, and no other link or file. lua-language-server (`ExecWrappers`) gets a managed
   script instead, `exec <mise's path> "$@"`: it finds `main.lua` beside the path it was started by, so through a
   symlink it exits; that script is replaced like a link, removed once its version is gone, and an edited one is
   yours (backed up, never pruned). With `--home` other than your own (compared resolved),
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
`tools/installer/internal/pkglists/table_test.go` holds the moved rows to exactly this table.

## mise rules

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
- **`http:` keys** (F4: antigravity-cli, the Linux Rex server, since #249 the 1Password CLI, since #262 antidote,
  whose tag archive is the same file on every platform, and since #376 kdash) carry a `url` and a `checksum = "sha256:…"` per platform, kept
  by hand at each pin bump (the manifest's sha256 today).
- **Exact versions:** dotted numbers, or the full date of a project that names its releases by date (marksman's
  `2026-12-18`); never a prefix, a range or `latest`.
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
  skip it). **gopls** builds with the pinned go key (lsp-extra names it beside gopls, and mise installs it first;
  a component naming a `go:` key must name `go`, as one naming an `npm:` key names `node`) and the Go checksum database.
- **go** (core:go, go.dev's archives with their sha256, locked like node) is the installer's build toolchain for
  Loomatic's own Go commands ([Go commands](bootstrap.md#go-commands)): the agent toolbelt (`agent-shell`, which every
  harness implies) and `lsp-extra` name it, a selected component with a go sync root implies it on an explicit install,
  and it is not linked into `~/.local/bin` (the `go` on `PATH` stays yours). The Go modules `go.mod` and `go.sum`
  pin are no package list: an explicit install whose selection has the go key downloads them into the module cache
  (`go mod download`) in its package step, before any configuration is written, never the configuration-only sync. A
  go sync root implies mise too (the Brewfile's or `linux-packages.txt`'s, as a component naming a mise key declares
  it). Its pin
  is the Go of CI too: `actions/setup-go` in `.github/workflows/_go-unit.yml`, `pr-gate.yml` and `on-demand.yml`
  (whose fixture-home installs also link it as `installs/go/<version>`), `on-demand-rerun.yml`, `release.yml` (without a
  cache) and `_node-unit.yml` names the same version (`tests/repo/go_module_test.go`), and `go.mod`'s `go` directive is
  its language version. To move it, change the key, run `mise lock go` (format 4, never `--upgrade`) and update those
  six workflows and, for a new minor, `go.mod`.
- **A harness pin** (claude-code, codex, pi-coding-agent, antigravity-cli): once the new version is installed, run the four
  [live tests](live-tests/README.md) and put their outcome in the bump's pull request before it merges. The tests of this
  repository run on fakes: they cannot see a harness that stopped waking its session.
- Tests isolate every `MISE_*` directory, even for `mise --version`.

## Copies from Homebrew or the distribution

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

## Inventory

The default or opt-in column is the full profile's selection; versions are the manifest's pins.

| # | Dependency | Selection | macOS (full) | Linux (full) | access-only | Verification and notes |
|---|---|---|---|---|---|---|
| 1 | codex-cli | default (codex) | mise `aqua:openai/codex` 0.180.0 | same | — | Lock sha256 |
| 2 | herdr-app | opt-in (herdr-app), macOS | BFO cask `herdr-app` | n/a | n/a | Unpinned; updates itself |
| 3 | herdr-core | opt-in (herdr-app), Linux | n/a | manual (F3) | — | Unpinned; Herdr's install, then `hc update` |
| 4 | claude-code | default (claude) | mise `aqua:anthropics/claude-code` 2.1.358 | same | — | Lock sha256; the GitHub release tarballs |
| 5 | antigravity-cli | default (antigravity) | mise `http:antigravity-cli` 1.6.1, `rename_exe = "agy"` | same | — | F4: url and sha256 per platform |
| 6 | posting | opt-in | uv `posting==2.11.1` | same | — | PyPI, `exclude-newer` |
| 7 | lazydocker | opt-in | mise `aqua:jesseduffield/lazydocker` 0.25.2 | same | — | Lock sha256 |
| 8 | dive | opt-in (dive) | mise `aqua:wagoodman/dive` 0.13.1 | same | — | aqua checksum |
| 9 | harlequin | opt-in | uv `harlequin==2.18.0`, with its extras | same | — | PyPI |
| 10 | kubectl | opt-in (kubernetes-azure) | mise `aqua:kubernetes/kubernetes/kubectl` 1.38.0 | same | — | aqua checksum |
| 11 | helm | opt-in (kubernetes-azure) | mise `aqua:helm/helm` 4.3.3 | same | — | aqua checksum |
| 12 | kubelogin | opt-in (kubernetes-azure) | mise `aqua:Azure/kubelogin` 0.2.23 | same | — | F11; `kubelogin --version` shows `git hash: v0.2.23/…` |
| 13 | k9s | retired (#610) | — | — | — | Left kubernetes-azure: sofka and kdash are its cluster TUIs ([Retired: k9s](cleanup.md#retired-k9s)) |
| 14 | stern | opt-in (kubernetes-azure) | mise `aqua:stern/stern` 1.35.0 | same | — | Lock sha256 |
| 15 | argocd | opt-in (kubernetes-azure) | mise `aqua:argoproj/argo-cd` 3.6.7 | same | — | Lock sha256 |
| 16 | azure-cli | opt-in (kubernetes-azure) | uv `azure-cli==2.94.1` | same | — | PyPI |
| 17 | az-log-analytics | opt-in (kubernetes-azure) | manual (F8) | manual (F8) | — | The wheel's sha256, then `az extension add --source` |
| 18 | pi-coding-agent | default (pi) | mise `npm:@earendil-works/pi-coding-agent` 1.12.0 | same | — | F6 sidecar; cutoff 2026-12-26; runs on mise `node` |
| 19 | playwright-cli | opt-in (browser-debug) | mise `npm:@playwright/cli` 0.1.27 | same | — | F6 sidecar; cutoff 2026-12-18 |
| 20 | git | default | BF `git` | distro `git` | manual | Needed for the checkout itself |
| 21 | zsh | default | BF `zsh` | distro `zsh` | manual (F2) | mise has no zsh; see [access-only](#access-only-a-no-root-linux-host) |
| 22 | curl | opt-in (nvim) | BFO `curl` | distro `curl` | — | macOS also ships `/usr/bin/curl` |
| 23 | neovim | opt-in (nvim) | mise `aqua:neovim/neovim` 0.13.0 | same | — | Lock sha256; the 0.13 line the config was checked with (#249, #658) |
| 24 | tree-sitter | opt-in (nvim) | mise `aqua:tree-sitter/tree-sitter` 0.27.3 | same | — | aqua checksum; the 0.27 line the parser pins were checked with (#249, #658) |
| 25 | c-compiler | opt-in (nvim) | manual (F8) | distro `base-devel` | — | Xcode Command Line Tools |
| 26 | make | opt-in (nvim) | BFO `make` | distro `make` | — | |
| 27 | unzip | opt-in (nvim) | BFO `unzip` | distro `unzip` | — | |
| 28 | tar | opt-in (nvim) | BFO `gnu-tar` | distro `tar` | — | |
| 29 | ripgrep | default (agent-shell) | mise `aqua:BurntSushi/ripgrep` 16.0.0 | same | — | Lock sha256 (#249) |
| 30 | fd | default (agent-shell) | mise `aqua:sharkdp/fd` 10.5.2 | same | — | aqua checksum (#249) |
| 31 | bat | opt-in (toolkit) | mise `aqua:sharkdp/bat` 0.27.0 | same | — | Lock sha256 (#249) |
| 32 | fzf | default (agent-shell) | mise `aqua:junegunn/fzf` 0.77.0 | same | — | Lock sha256 (#249) |
| 33 | jq | default (agent-shell) | mise `aqua:jqlang/jq` 1.8.2 | same | — | aqua checksum (#249) |
| 34 | timeout | default (agent-shell) | BF `coreutils` | distro `coreutils` | — | |
| 35 | watch | opt-in (toolkit) | BFO `watch` | distro `procps-ng` | — | |
| 36 | direnv | opt-in (toolkit) | mise `aqua:direnv/direnv` 2.38.2 | same | — | Lock sha256 (#249) |
| 37 | nvm | default (pi; nvim, lsp-extra, browser-debug) | mise `node` 26.15.1 (F7: nvm retired) | same | — | Lock sha256 (nodejs.org's SHASUMS256); consumers run it by its resolved path |
| 38 | antidote (antigen until #256) | default (zsh) | mise `http:antidote` 2.4.0 | same | manual (F5) | F4: the v2.4.0 tag's source archive, one url and sha256 on every platform (#262); access-only: the pinned commit, verified by git |
| 39 | gh | default (agent-shell) | mise `aqua:cli/cli` 2.108.0 | same | — | aqua checksum (#249); F9: the `gh-release` fallback retired |
| 40 | herdr | backend (herdr) | mise `github:herdrdev/herdr` 0.9.5 | same | — | GitHub attestations at lock; access-only is Rex only (#239) |
| 41 | rex-app | backend (rex), macOS | BF cask `rex-app` (adopt) | n/a | n/a | Unpinned; updates itself |
| 42 | rex | backend (rex), Linux | n/a | mise `http:rex` 1.0.1 | manual | F4: url and sha256 per platform |
| 43 | lazygit | opt-in (toolkit, nvim) | mise `aqua:jesseduffield/lazygit` 0.69.0 | same | — | Lock sha256 (#249) |
| 44 | btop → glances | opt-in (toolkit) | uv `glances==5.0.1` | same | — | PyPI, cutoff 2026-12-25; btop retired (#249), a standalone monitor nothing runs |
| 45 | tree | opt-in (toolkit) | BFO `tree` | distro `tree` | — | |
| 46 | pv | opt-in (toolkit) | BFO `pv` | distro `pv` | — | |
| 47 | lsp-markdown | opt-in (nvim) | mise `aqua:artempyanykh/marksman` 2026-12-18 | same | — | Lock sha256 (#249); releases named by date |
| 48 | lsp-web | opt-in (nvim) | mise `npm:vscode-langservers-extracted` 4.10.0 | same | — | F6 sidecar; cutoff 2024-05-09 |
| 49 | lsp-js-ts | opt-in (nvim) | mise `npm:typescript` 7.1.2 | same | — | F6 sidecar; cutoff 2026-12-18; its own language server (`tsc --lsp`, #663) |
| 50 | lsp-lua | opt-in (nvim) | mise `aqua:LuaLS/lua-language-server` 3.19.4 | same | — | Lock sha256 (#249) |
| 51 | lsp-rust | opt-in (lsp-extra) | manual (F8) | manual (F8) | — | Follows the user's rustup toolchain |
| 52 | lsp-python | opt-in (nvim) | mise `npm:basedpyright` 1.40.3 | same | — | F6 sidecar; cutoff 2026-12-24 |
| 53 | lsp-bash | opt-in (nvim) | mise `npm:bash-language-server` 5.8.1 | same | — | F6 sidecar; cutoff 2026-09-20 |
| 54 | lsp-docker | opt-in (nvim) | mise `npm:dockerfile-language-server-nodejs` 0.15.0 | same | — | F6 sidecar; cutoff 2025-10-16 |
| 55 | lsp-compose | opt-in (nvim) | mise `npm:@microsoft/compose-language-service` 1.0.0 | same | — | F6 sidecar; cutoff 2026-07-30 |
| 56 | lsp-yaml | opt-in (nvim) | mise `npm:yaml-language-server` 2.0.0 | same | — | F6 sidecar; cutoff 2026-10-17 |
| 57 | lsp-toml | opt-in (nvim) | mise `github:tamasfe/taplo` 0.10.0 | same | — | F10: four sha256 pinned in `mise.toml` |
| 58 | stylua | opt-in (nvim) | mise `github:JohnnyMorganz/StyLua` 2.7.0 | same | — | GitHub attestations at lock |
| 59 | lsp-tailwind | opt-in (lsp-extra) | mise `npm:@tailwindcss/language-server` 0.16.0 | same | — | F6 sidecar; cutoff 2026-07-18 |
| 60 | lsp-go | opt-in (lsp-extra) | mise `go:golang.org/x/tools/gopls` 0.25.0 | same | — | Go checksum database; the pinned go key |
| 61 | lsp-terraform | opt-in (lsp-extra) | mise `aqua:hashicorp/terraform-ls` 0.39.1 | same | — | aqua checksum |
| 62 | tfswitch | retired (#255) | — | — | — | Terraform from mise per project ([Runtime policy](bootstrap.md#runtime-policy)) |
| 63 | lsp-sql | opt-in (lsp-extra) | mise `github:supabase-community/postgres-language-server` 0.28.2 | same | — | Lock sha256 |
| 64 | worktrunk | default (every harness) | mise `aqua:max-sixty/worktrunk` 0.85.1 | same | — | aqua checksum; cosign or attestations at lock |
| 65 | uv | default (agent-shell) | mise `aqua:astral-sh/uv` 0.14.0 | same | — | GitHub attestations at lock; F12, macOS too since #249 |
| 66 | yq | default (agent-shell) | mise `aqua:mikefarah/yq` 4.55.1 | same | — | cosign at lock (the raw release binaries); Arch's `yq` is another implementation |
| 67 | shellcheck | default (agent-shell) | mise `aqua:koalaman/shellcheck` 0.12.0 | same | — | Lock sha256 (#249: aqua publishes none, mise's versions host does) |
| 68 | shfmt | default (agent-shell) | mise `aqua:mvdan/sh` 3.15.0 | same | — | Lock sha256 (#249) |
| 69 | actionlint | default (agent-shell) | mise `aqua:rhysd/actionlint` 1.7.12 | same | — | aqua checksum (#249) |
| 70 | ast-grep | default (agent-shell) | mise `github:ast-grep/ast-grep` 0.51.4, `filter_bins = ["ast-grep"]` | same | — | F10; Lock sha256 |
| 71 | ruff | opt-in (nvim) | uv `ruff==0.17.8` | same | — | PyPI |
| 72 | gitleaks | opt-in (toolkit) | mise `aqua:gitleaks/gitleaks` 8.30.1 | same | — | Lock sha256 |
| 73 | yamllint | default (agent-shell) | uv `yamllint==1.38.0` | same | — | PyPI |
| 74 | glab | default (agent-shell) | mise `aqua:gitlab.com/gitlab-org/cli` 1.141.0 | same | — | aqua checksum; bumped by hand |
| 75 | pandoc | opt-in (pandoc) | mise `github:jgm/pandoc` 3.15 | same | — | GitHub's asset digest at lock (#249) |
| 76 | act | opt-in (act) | mise `aqua:nektos/act` 0.2.99 | same | — | Lock sha256 |
| 77 | psql | opt-in (psql) | BFO `libpq` | distro `postgresql-libs` | — | |
| 78 | redis-cli | opt-in (redis-cli) | BFO `redis` | distro `valkey` | — | |
| 79 | hadolint | opt-in (hadolint) | mise `aqua:hadolint/hadolint` 2.19.0 | same | — | GitHub attestations at lock |
| 80 | ty | opt-in (ty) | uv `ty==1.5.0` | same | — | PyPI |
| 81 | bash | opt-in (bash), macOS | BFO `bash` | n/a | n/a | |
| 82 | 1password-cli | opt-in (1password-cli) | mise `http:1password-cli` 2.44.0 | same | — | F4-style url and sha256 per platform from cache.agilebits.com; `op.sig` checked at the move (#249) |
| 83 | semgrep | opt-in (semgrep) | uv `semgrep==1.190.0` | same | — | PyPI; cutoff 2026-12-18 |
| 84 | python | default (agent-shell) | mise `python` 3.15.3 | same | — | Lock sha256 and GitHub attestations (python-build-standalone); the user's Python, unused by Loomatic (#311): every executable linked into `~/.local/bin`, so `python3` and `pip` there shadow Homebrew's and the system's |
| 85 | sofka | opt-in (kubernetes-azure) | mise `aqua:nklmilojevic/sofka` 0.44.1 | same | — | GitHub attestations at lock; a cluster TUI (Argo CD, Flux and Helm views, `--readonly`); its default palette is kdash's seeded theme ([Kubernetes on Azure](bootstrap.md#kubernetes-on-azure-opt-in)) |
| 86 | kdash | opt-in (kubernetes-azure) | mise `http:kdash` 2.1.2 | same | — | F4-style url and sha256 per platform from its GitHub release (the release's `.sha256` files): aqua's registry gives macOS arm64 the x86_64 asset, the github backend Linux arm64; a pane-style TUI with no read-only mode |
| 87 | gawk | default (agent-shell) | BF `gawk` | distro `gawk` | — | GNU awk (strtonum, gensub) as `gawk`; Homebrew drops its `awk` link on macOS (#638) |
| 88 | gsed | default (agent-shell) | BF `gnu-sed` | distro `sed` | — | GNU sed as `gsed` on macOS, the system `sed` on Linux (#638) |
| 89 | flock | default (agent-shell) | BF `flock` | distro `util-linux` | — | flock(1); macOS has none (#638) |

"aqua checksum" is a sha256 `mise lock` took from the aqua registry's or the upstream's checksum source, "Lock
sha256" one it took from mise's versions host; "at lock" names a provenance the lock records. Every download is
checked against the lock's sha256 at install. "same" repeats the macOS source. The Brewfile also lists `mise` itself,
which is not a manifest row. `installer/mise.toml` has 59 keys: 58 on every platform (`node`, `go` and `python`, mise core tools, the
keys without a backend prefix), plus one Linux-only key (`os = ["linux"]`: rex).

Rows by source (counted from the table):

| Source | macOS (full) | Linux (full) | access-only |
|---|---|---|---|
| Brewfile (`BF`) | 7 | — | — |
| `Brewfile.optional` (`BFO`) | 11 | — | — |
| mise | 56 | 57 | — |
| `uv-tools.toml` | 8 | 8 | — |
| distro (`linux-packages.txt`) | — | 16 | — |
| manual | 3 | 3 | 4 |
| n/a | 2 | 3 | 3 |
| retired (`—`: tfswitch, k9s) | 2 | 2 | 2 |
| outside the profile (`—`) | — | — | 80 |
| **Total** | **89** | **89** | **89** |

## Decisions

The owner's decisions on the inventory (#171), all as recommended by the cross-vendor review:

- **F1** Every pinned item comes from mise on both platforms; Brewfiles hold only unpinned items and `mise` (#249:
  uv too comes from mise on macOS).
- **F2** access-only zsh: the host's zsh when it has one, else `romkatv/zsh-bin` at a pinned commit with its sha256,
  installed in `~/.local` ([access-only](#access-only-a-no-root-linux-host)).
- **F3, F5, F8** Manual prerequisites: herdr-core (F3); antigen, with a sha256 check (F5; antidote at a pinned commit
  since #256, on access-only only since #262); az-log-analytics, lsp-rust,
  the macOS C compiler (F8; 1password-cli on Linux was one until #249 put it on mise).
- **F4** mise `http:` with a sha256 per platform for antigravity-cli, the Linux Rex server, the 1Password CLI,
  antidote and (#376) kdash.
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

## Bootstrap order

The manual prerequisites, in order, before the first explicit install (`installer/bootstrap --yes`: mise and the
pinned Go, then `installer/sync install --yes`). The configuration-only sync (`--skip-dependency-install`, the
unattended `post_merge`) runs none of the package steps.
macOS commands check with `shasum -a 256 -c -`; on Linux use `sha256sum -c -`.

### Full profile, macOS

1. Xcode Command Line Tools, the C compiler (row 25) and Homebrew's own prerequisite: `xcode-select --install`.
2. Homebrew, from its documented installer at <https://brew.sh>.
3. `installer/bootstrap --yes`: `brew install mise` when mise is missing, `mise install --locked go` (the Go
   `installer/mise.toml` pins, the installer's only toolchain: no Python), then the first explicit install.
4. The first explicit install runs, in order: `brew bundle` with `installer/Brewfile` (and `Brewfile.optional` for
   opt-ins); `mise install --locked`, with `node` before the `npm:` tools, which brings `uv` and
   antidote ([antidote](package-sources.md#antidote)); `uv tool install` from `installer/uv-tools.toml`.
5. Opt-in manual steps, when wanted: `rustup component add rust-analyzer` (lsp-rust, row 51, with your own rustup;
   the installer no longer runs it), the [az-log-analytics](package-sources.md#az-log-analytics) step, and Go for gopls (before the
   `lsp-extra` component).

### Full profile, Arch-family Linux

1. The distro packages, by hand with `sudo`: `sudo pacman -S --needed git mise`, then the rest of
   `installer/linux-packages.txt`. The installer checks that list and prints the exact `sudo pacman -S` for what is
   missing. mise may also come from its documented installer; uv comes from mise (F12), not from the distro.
2. herdr-core (F3), only with the herdr-app component: Herdr's documented herdr-core install, checked against the
   sha256 that `https://releases.herdr.dev/core/latest.json` lists, then `hc update` to update it.
3. `installer/bootstrap --yes` (mise from step 1; it installs the pinned Go), then the first explicit install, in
   order: the distro-package check (a missing package exits 75 with the exact command); `mise install --locked`,
   which brings uv, `node` and antidote ([antidote](package-sources.md#antidote)); `uv tool install`.
4. Opt-in manual steps as on macOS.

### apt and dnf hosts

The archive, `download-binary` and `gh-release` fallbacks that covered missing or old apt and dnf packages retire
(F9), and no apt or dnf package list is shipped untested. Since #249 the tools those fallbacks covered (Neovim, the
tree-sitter CLI, gh, lazygit, marksman, lua-language-server) are `installer/mise.toml` keys, installed by `mise install
--locked` on any Linux with mise; what such a host still maps by hand to its own package names is the rest of
`installer/linux-packages.txt` (git, zsh, curl, coreutils, gawk, sed, util-linux, make, unzip, tar, tree, pv, procps, a C
compiler, the database clients), which the installer names when pacman is missing.

### access-only (a no-root Linux host)

The 8f profile: home-only, no `sudo`, no mise, no writes outside `$HOME`.

1. zsh (F2): the host's zsh if it has one, else zsh-bin in `~/.local`, from its installer at a pinned commit
   (v6.1.1), whose own sha256 check covers the tarball it downloads:

   ```sh
   d=$(mktemp -d) && curl -fsSL -o "$d/install" https://raw.githubusercontent.com/romkatv/zsh-bin/157e51dd4a036ab361992d22b0ee3d3c7c61dc7c/install && echo "fc052f5637a95887a4b58cc2bf8eb336a4e90e35e65256abec48ebd02b25e2a2  $d/install" | sha256sum -c - && sh "$d/install" -a sha256 -d "$HOME/.local" -e no
   ```

   zsh-bin ships zsh 5.8, which predates the fix for CVE-2021-45444 (prompt expansion under `PROMPT_SUBST`), and it
   cannot load dynamic modules. `~/.bash_profile` starts zsh for interactive shells only when it is present.
2. Nothing for the installer itself: the access-only path of `installer/sync` (and `installer/bootstrap`) is pure
   POSIX shell, with no mise, Go, Python or download (#311).
3. Where absent, the Rex Linux server (row 42), its one backend (no Herdr TUI, no herdr-core: #239), into
   `~/.local/bin` (x86_64 shown; on aarch64 use `rex-linux-arm64.tar.gz` with sha256
   `8668f9a895c444e18c6df83094e290cdb920c5ae7cbc92eb4d3e12fc10d05cea`):

   ```sh
   d=$(mktemp -d) && curl -fsSL -o "$d/rex.tar.gz" https://blob.superlogical.com/download/rex/stable/fd6318a2a8b1aeb29f554dc25d55aaaa8febbdb0/rex-linux-amd64.tar.gz && echo "5edbd023e837b88cc376b547ac0c8408091930ba61cb941e5b429da1e22a19ac  $d/rex.tar.gz" | sha256sum -c - && tar -xzf "$d/rex.tar.gz" -C "$d" rex && mkdir -p ~/.local/bin && install -m 755 "$d/rex" ~/.local/bin/rex
   ```

4. antidote (F5): see [antidote](package-sources.md#antidote).
5. `installer/sync install --yes --profile access-only` (or `installer/bootstrap --yes --profile access-only`) from
   the host's checkout ([Profiles](bootstrap.md#profiles)):
   it syncs the zsh configuration and `~/.bash_profile` (the previous one goes to the run's backup; keep machine-local
   login lines in `~/.profile`), records the profile, and names each manual step above still missing. Rerun it after
   a `git pull`; it is idempotent. `ssh -t HOST bash --noprofile` reaches a plain bash if zsh misbehaves.

### antidote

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
(`installer/sync install --yes`), saying whether `~/.zshrc` falls back to the checkout meanwhile (and whether that
checkout is off the pin). To move the pin, change the key's version, url and sha256 in
`installer/mise.toml`, run `mise lock`, and move the access-only pin below with it (a test keeps them one release).

**access-only.** antidote is a manual prerequisite (F5), checked out at its commit into `~/.antidote`. The same
command installs it and moves an existing checkout to the pin; git verifies the checkout by the commit's hash:

```sh
git init -q ~/.antidote && git -C ~/.antidote fetch -q --depth 1 https://github.com/mattmc3/antidote.git db7fc72fe4def06248893584f43857c0858a7a3e && git -C ~/.antidote -c advice.detachedHead=false checkout -q --detach db7fc72fe4def06248893584f43857c0858a7a3e
```

The access-only profile fetches nothing: every install checks that `~/.antidote` holds `antidote.zsh` with its git HEAD
detached at that commit and otherwise prints this command. To move the pin, change `AntidoteVersion` and
`AntidoteCommit` in `tools/installer/internal/app/local.go`, `antidote_commit` in `installer/bootstrap` (the
access-only shell path) and this command together. On a full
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

### az-log-analytics

The log-analytics 1.0.0b3 wheel, checked, then added from the file (needs azure-cli, row 16):

```sh
d=$(mktemp -d) && w="$d/log_analytics-1.0.0b3-py2.py3-none-any.whl" && curl -fsSL -o "$w" https://azcliprod.blob.core.windows.net/cli-extensions/log_analytics-1.0.0b3-py2.py3-none-any.whl && echo "d35a34b5d1a1e9823fd99e770f9f8653b8cb4783a5a961e25b3fd1e62436f7a9  $w" | shasum -a 256 -c - && az extension add --source "$w" --yes
```

### 1password-cli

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
