# Cleanup of retired paths and settings

Until stage 8c (#171) the installer retired what earlier syncs had installed and no component installs any more: a
fingerprint list (`installer/legacy/retired-paths.json`) moved an exact former copy into the bootstrap backup, each
harness's `retired-settings.toml` removed a settings key or entry while it still held a formerly managed value, and
one-shot migrations rewrote what an earlier sync had written under a former name. That machinery is gone: an install
now never removes a file, settings entry or plugin link it no longer manages. Every sync since the one that introduced
each retirement ran it, so on a home synced regularly there is nothing left to do; a home last synced before then, or
an edited copy the retirement kept, may still hold what this page lists. Remove each item by hand, once nothing of
yours uses it.

Nothing here asks you to delete a whole settings file: each settings item names the one entry to remove. An edited
copy of a file below holds your changes: the retirement kept it for that reason, so read it before you remove it.

## Retired components

### Retired: Ghostty and the tmux profile

The `ghostty` and `tmux` components (and the Linux `ghostty-font` dependency) are gone; Rex and Herdr are the
terminals. A removed component never syncs again; its last managed `~/.tmux.conf`, Ghostty config and
`ghostty.installed` marker are removed by hand, and so is the GPU kits' former shared runner
`~/.pi/agent/packages/pi-gpu-common/tmux-job.ts`: the kits (`colab-llm`, `vast-llm`, `azure-llm`), tmux's last users,
run their Pi jobs with `loomux-job` ([GPU kit jobs](pi-harness.md#gpu-kit-jobs)). Ghostty.app, an installed CaskaydiaCove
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
  tree-sitter parser are not Loomatic's either: remove them by hand (`:TSUninstall elixir` in Neovim; one the archived
  fork installed goes with [its directory](nvim-treesitter-bootstrap-notes.md#homes-that-had-the-fork)).
- `gh-dash` (opt-in, GitHub dashboard): use `gh pr list`, `gh pr status` and `gh issue list`. Its config,
  `gh-dash-diff-pager`, marker and pinned release are removed by hand; gh-dash's own state and cache, and a Homebrew
  `gh-dash` or `gh` extension, stay.
- `lnav-jless` (opt-in, lnav and jless): `loomux-job log` and `tail -F` follow the loomux-job logs, and `jq` (the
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
`mux_lane` sync drops the lane shims. The always-allow stub `~/.local/lib/mux/lane_authority.py` that stayed for the
sessions started before that sync is no longer installed since the loomux switchover (#310): it goes with mux's Python
([loomux switchover](#loomux-switchover-310)).

### Retired: `mux-layout` and `herdr-layout`

The pane arranger is gone (#251): panes are arranged in the Rex and Herdr apps. The next sync drops its Herdr key
bindings (`~/.config/herdr/config.toml`) and the Rex "Layout…" action (`~/.config/rex/init.lua`); its commands
`~/.local/bin/mux-layout` and `~/.local/bin/herdr-layout` and its modules under `~/.local/lib/mux` stay until removed
by hand.

### Retired: tfswitch

The opt-in `tfswitch` component (Terraform version switcher) is gone (#255): Terraform comes from mise, per project
([Runtime policy](bootstrap.md#runtime-policy)). tfswitch was a version manager installed by a version manager, and its one global
`terraform` link let a pane or lane switch the version under another. Its marker, mise install with its
`~/.local/bin/tfswitch` link, and the Terraform versions and `terraform` link tfswitch wrote are removed by hand; a
Homebrew `tfswitch` stays too. Each install writes the install record without the name. A `--components` list, a pinned
selection or an overlay `[selection]` `components` still naming `tfswitch` stops the install before anything is
written, saying it was removed; the former dependency name `tfswitch` in an overlay's `dependencies` (or
`--dependencies`) still loads, selects nothing and prints one deprecation line: drop it.

### Retired: k9s

k9s left the `kubernetes-azure` component (#610): sofka and kdash are its cluster TUIs, kdash themed with sofka's
palette ([Kubernetes on Azure](bootstrap.md#kubernetes-on-azure-opt-in)). No sync uninstalls a tool the package lists
dropped: mise keeps the pinned k9s 0.60.0 and `~/.local/bin/k9s` keeps pointing into it until you remove them. The
link, removed only while it points into mise's k9s install (a `k9s` of the same name elsewhere, Homebrew's or yours,
stays), then mise's copy:

```sh
link="$HOME/.local/bin/k9s"
case $(readlink -- "$link") in */mise/installs/aqua-derailed-k9s/*) rm -- "$link";; esac
mise uninstall aqua:derailed/k9s@0.60.0
```

Removing mise's copy first works too: the next explicit install that runs mise removes the `~/.local/bin` link it left
dangling. k9s's own configuration, skins and state (`~/.config/k9s`, `~/Library/Application Support/k9s`,
`~/.local/share/k9s`, `~/.local/state/k9s`) were never Loomatic's: remove them yourself if nothing else needs them. The
former dependency name `k9s` in an overlay's `dependencies` (or `--dependencies`) still loads, selects nothing and
prints one deprecation line: drop it.

### Retired: typescript-language-server

TypeScript 7 ships its own language server (`tsc --lsp`) and no `tsserver.js`, which `typescript-language-server` needs,
so the `nvim` component dropped the wrapper (#663). As with k9s, no sync uninstalls it. The link, removed only while it
points into mise's install, then mise's copy:

```sh
link="$HOME/.local/bin/typescript-language-server"
case $(readlink -- "$link") in */mise/installs/npm-typescript-language-server/*) rm -- "$link";; esac
mise uninstall npm:typescript-language-server@5.3.0
```

A copy Mason installed goes with `:MasonUninstall typescript-language-server`.

The settings commands use this helper, which rewrites a JSON file in place through `jq` and keeps its mode; when `jq`
fails it leaves the file as it was and returns `jq`'s status:

```sh
jqi() { tmp=$(mktemp) || return; jq "$1" "$2" > "$tmp" && cat "$tmp" > "$2"; rc=$?; rm -f -- "$tmp"; return "$rc"; }
```

## Files and directories

Each command removes one former managed path. A path that is not there needs nothing.

### Terminal, pager and viewer components (zsh, git, nvim and mux components)

The Ghostty, tmux, delta, glow, gh-dash, yazi and lnav-jless components and the Elixir defaults are gone
(this page's "Retired components" section).

```sh
rm -- "$HOME/.tmux.conf"
rm -- "$HOME/.config/ghostty/config"
rm -- "$HOME/Library/Application Support/com.mitchellh.ghostty/config"   # macOS
rm -- "$HOME/.config/glow/glow.yml"
rm -- "$HOME/Library/Preferences/glow/glow.yml"                           # macOS
rm -- "$HOME/.config/delta/gitconfig" "$HOME/.config/delta/lazygit.yml"
rm -- "$HOME/.config/gh-dash/config.yml" "$HOME/.local/bin/gh-dash-diff-pager"
rm -- "$HOME/.config/yazi/yazi.toml"
```

The archived Tree-sitter fork's parsers and queries, only after `installer/sync setup-nvim --live` has installed
upstream's ([homes that had the fork](nvim-treesitter-bootstrap-notes.md#homes-that-had-the-fork)):

```sh
rm -r -- "$HOME/.local/share/nvim/nvim-treesitter"
```

The opt-in markers, under the current state directory and the one before the rename:

```sh
for name in ghostty glow delta gh-dash yazi lnav-jless; do
  rm -f -- "$HOME/.local/state/loomatic/$name.installed" "$HOME/.local/state/dotfiles/$name.installed"
done
```

The pinned release directories, each with its `~/.local/bin` link, removed only while it points into that directory,
absolute or relative (a link of the same name elsewhere, a package manager's or yours, stays):

```sh
for release in delta/0.23.0 glow/3.1.0 gh-dash/4.27.0 yazi/26.9.1 elixir-ls/v0.31.1 lnav/0.14.1 jless/0.9.0; do
  link="$HOME/.local/bin/${release%%/*}"
  case $(readlink -- "$link") in *"/.local/share/$release/"*|"../share/$release/"*) rm -- "$link";; esac
  rm -r -- "$HOME/.local/share/$release"
done
```

### Antigen (zsh component)

antidote replaced antigen as the zsh plugin manager (#256, [antidote](package-sources.md#antidote)): the managed `~/.zshrc`
no longer reads anything of antigen's. Once antidote loads your plugins (install it first), remove antigen's directory:
`antigen.zsh`, its bundle clones, its cache `init.zsh` with `init.zsh.zwc`, its `.zcompdump`, `debug.log` and
`revert-info`. A file of yours kept there goes with it, so look first.

```sh
rm -r -- "$HOME/.antigen"
brew uninstall antigen   # only if you installed it from Homebrew (an older ~/.zshrc read its copy)
```

Earlier syncs moved stale antigen caches into the run backups (`.antigen/init.zsh` beneath a backup directory); the
backup rotation removes them with their run.

### antidote checkout (zsh component, full profile)

On the full profile antidote comes from mise since #262 ([antidote](package-sources.md#antidote)): an explicit install links
`~/.local/share/antidote` to mise's install, and `~/.zshrc` sources it ahead of a `~/.antidote` checkout made by hand
for #256, which it keeps only as a fallback. Once the link exists and its last check named nothing
(`ls -l ~/.local/share/antidote` shows it pointing into mise's installs), remove the checkout. Keep it on an access-only
home, where it is the one source.

```sh
[ -r "$HOME/.local/share/antidote/antidote.zsh" ] && rm -rf -- "$HOME/.antidote"
```

### Runtime managers the runtime policy replaced (tfswitch component, zsh component)

The opt-in `tfswitch` component is gone and the managed `~/.zshrc` no longer loads SDKMAN (#255, docs/bootstrap.md,
"Runtime policy" and "Retired: tfswitch"): Terraform and Java come from mise, per project. Move a runtime's projects to
mise first (`mise.toml` or `mise.local.toml`, then `mise install`), and keep a renamed copy (`mv ~/.sdkman
~/.sdkman.bak`) until they work. The tfswitch marker, its mise install and its `~/.local/bin` link, removed only while
it points into that install (a `tfswitch` of the same name elsewhere, Homebrew's or yours, stays):

```sh
rm -f -- "$HOME/.local/state/loomatic/tfswitch.installed"
link="$HOME/.local/bin/tfswitch"
case $(readlink -- "$link") in */mise/installs/github-warrensbox-terraform-switcher/*) rm -- "$link";; esac
mise uninstall github:warrensbox/terraform-switcher@1.21.0
```

What tfswitch and SDKMAN wrote themselves, never Loomatic's (check that a link is tfswitch's before removing it):

```sh
ls -l /usr/local/bin/terraform "$HOME/bin/terraform"   # tfswitch's terraform link: into ~/.terraform.versions
rm -r -- "$HOME/.terraform.versions"                   # the Terraform versions tfswitch downloaded
rm -- "$HOME/.tfswitch.toml"                           # tfswitch's own settings, if you wrote one
rm -r -- "$HOME/.sdkman"                               # SDKMAN, its candidates and its init script
```

A Homebrew `tfswitch` (`brew uninstall tfswitch`) is never Loomatic's either. SDKMAN's installer also appends its init
lines to `~/.bashrc` (and `~/.bash_profile` or `~/.profile`): remove them there with `~/.sdkman`.

Last, after any move of a tool between managers (Homebrew or the distribution to mise, a runtime manager retired):
the files Loomatic does not write still name the old absolute path, and fail silently (a Git credential helper
`!/opt/homebrew/bin/gh` once gh is mise's, an editor's SDKMAN JDK, an app link into a removed `.app`). List them:

```sh
installer/sync check check_stale_paths
```

It reads the shell profiles, the Git and SSH configs, the harness settings and hooks, the LaunchAgents, mise's global
config and the VS Code, Cursor and Zed settings, and prints each missing path a line names (file and line, never the
line's text) and each dangling link in `~/.local/bin`, `/usr/local/bin`, `/opt/homebrew/bin` and
`/home/linuxbrew/.linuxbrew/bin` (an app's CLI link its removal left, such as VS Code's `code`; when your rights on its
directory do not let you remove it, the account that can is named, `sudo rm` for root, yours to run); it never removes anything and exits 1 while any is left. A path the file tests itself, or one
below a missing directory it tests (`[[ -x /opt/homebrew/bin/brew ]]`, `[ -d DIR ]`), is another platform's and
stays; comment lines and paths built from variables (`/opt/homebrew/opt/$pkg/bin`) are skipped. Point each at the tool's stable link
(`~/.local/bin/gh`, or a bare command name), never a mise versioned install, or remove it; credential helpers and
logins are yours to change.

### Orchestration (mux and herdr components)

The former Herdr library, guard shim and Herdr-named launchers, lane ownership, `mux handoff`, the foreground advice,
the Rex lane guard, the lane authority guard's package and the per-backend host listers, now in the providers (#74,
#141, #159, #167, #211). What the loomux switchover (#310) left is [its own section](#loomux-switchover-310).

`via-mac-egress` is now `via-egress` (#239), with `VIA_EGRESS_PORT` and `VIA_EGRESS_SERVICE`; the forwarding stub and
the former `VIA_MAC_EGRESS_PORT`/`VIA_MAC_EGRESS_SERVICE` names are retired (follow-up of #239) and no longer
installed or read. Move your scripts and settings to the new names, then remove the stub an earlier sync installed:

```sh
rm -- "$HOME/.local/bin/via-mac-egress"
```

```sh
rm -- "$HOME/.local/bin/herdr-lane" "$HOME/.local/bin/herdr-heavy"
rm -r -- "$HOME/.local/lib/herdr"        # herdr_shared.py, herdr_events.py, lane_authority.py and their __pycache__
rm -- "$HOME/.local/lib/mux/foreground_advice.py"
rm -- "$HOME/.local/lib/mux/mux_dispatch/handoff.py"
rm -- "$HOME/.local/lib/mux/mux_lane/ownership.py"
rm -- "$HOME/.local/lib/mux/mux_rex/lane_guard.py"
rm -- "$HOME/.local/lib/mux/mux_rex/hosts.py" "$HOME/.local/lib/mux/mux_herdr/hosts.py"
rm -r -- "$HOME/.local/lib/mux/lane_auth"   # the guard's package, file by file before, and its __pycache__
```

The retired pane arranger, `mux-layout` with its Herdr command `herdr-layout`, its planner, presets and the
providers' tab layouts (#251; panes are arranged in the Rex and Herdr apps). The herdr component's
`~/.config/herdr/config.toml` drops its key bindings at the next sync, the rex component's `init.lua` its "Layout…"
action:

```sh
rm -- "$HOME/.local/bin/mux-layout" "$HOME/.local/bin/herdr-layout"
rm -- "$HOME/.local/lib/mux/mux_layout_plan.py" "$HOME/.local/lib/mux/mux_layout_presets.py"
rm -- "$HOME/.local/lib/mux/mux_rex/layout.py" "$HOME/.local/lib/mux/mux_herdr/layout.py"
```

The lane engine's daily background prune and its release evidence (#234, 13d: `close` archives the lane's directory
and prunes old archives itself). Each lane directory a close left before then (no `.meta/lane.json` or
`.meta/forward.json` in it) is never archived nor pruned: check it, then remove it by hand or leave it.

```sh
rm -- "$HOME/.local/lib/mux/mux_lane/autoprune.py"
rm -r -- "${XDG_STATE_HOME:-$HOME/.local/state}/lane/.auto-prune"   # its lock, stamp and log
find "${XDG_STATE_HOME:-$HOME/.local/state}/lane" -maxdepth 1 -type f -name '*.released' -delete
```

### Harnesses (claude, codex, antigravity, pi, discord and ssh components)

```sh
rm -- "$HOME/.claude/themes/merino-dark.json"         # Claude Code's theme is its own dark one (#379's retired)
rm -- "$HOME/.codex/experimental.config.toml" "$HOME/.codex/mcp-census.json" "$HOME/.codex/mcp-census.md"
rm -r -- "$HOME/.gemini/config/skills/orchestration"   # agy reads orchestration from ~/.agents/skills
rm -- "$HOME/.local/bin/discord"                       # the bot CLI is ~/.local/bin/loomcord
rm -r -- "$HOME/.local/lib/discord"                    # the former Python CLI's package; loomcord is Go now
rm -- "$HOME/.ssh/config.macos"                        # move what you still need into ~/.ssh/config.local first
```

The discord component's CLI is a Go binary since the Go port's first switchover (#305): the first sync that builds it
(the explicit install, or the configuration-only sync once the pinned Go and its modules are there) puts it at
`~/.local/bin/loomcord` (#334). Until v0.3.0 it also put its former name `~/.local/bin/discord-bot`, a link to it, in
place of the former Python launcher (moved into that run's bootstrap backup); since v0.4.0 nothing is linked there and
a former launcher stays ([former command names](#former-command-names)).
The launcher's package, `~/.local/lib/discord/discord_cli` with its `__pycache__`, is no longer synced or removed: the
`rm -r` line above takes it (the whole `~/.local/lib/discord`, which held nothing else).

The helper commands are Go binaries since the helpers' switchover (#308): the first sync that builds them (the
explicit install, or the configuration-only sync once the pinned Go and its modules are there) puts `wt-hydrate`,
`via-egress` and (macOS) `rex-app-settings` in `~/.local/bin` in place of their former Python launchers, which move into
that run's bootstrap backup, and adds `focused-checks` and `browser-session` there. The implementation and
browser-debug skills no longer ship their scripts: a harness skill directory a sync wrote before may keep
`scripts/focused_checks.py`, `scripts/browser_session.py`, `scripts/owned-browser.json` and a `scripts/__pycache__`,
which nothing runs (browser-session writes its configuration to
`~/.local/state/loomatic/browser-session/owned-browser.json`). Remove them where they are left:

```sh
for skills in "$HOME/.claude/skills" "$HOME/.codex/skills" "$HOME/.pi/agent/skills" "$HOME/.gemini/config/skills"; do
  rm -f -- "$skills/implementation/scripts/focused_checks.py" "$skills/browser-debug/scripts/browser_session.py" \
    "$skills/browser-debug/scripts/owned-browser.json"
  rm -rf -- "$skills/implementation/scripts/__pycache__" "$skills/browser-debug/scripts/__pycache__"
  rmdir -- "$skills/implementation/scripts" "$skills/browser-debug/scripts" 2>/dev/null || true
done
```

`forge-task` is a Go binary since the forge switchover (#307): the git component builds `~/.local/bin/forge-task` on
the first sync that has the pinned Go and its modules (the explicit install, or the configuration-only sync once they
are there), and every saved machine's post-merge runs through it. The forge-pr-workflow skill no longer ships the
former Python command: a harness skill directory a sync wrote before may keep `scripts/forge_task.py`, its package
`scripts/forge/` and a `scripts/__pycache__`, which nothing runs. Remove them where they are left:

```sh
for skills in "$HOME/.claude/skills" "$HOME/.codex/skills" "$HOME/.pi/agent/skills" "$HOME/.gemini/config/skills"; do
  rm -f -- "$skills/forge-pr-workflow/scripts/forge_task.py"
  rm -rf -- "$skills/forge-pr-workflow/scripts/forge" "$skills/forge-pr-workflow/scripts/__pycache__"
  rmdir -- "$skills/forge-pr-workflow/scripts" 2>/dev/null || true
done
```

`agent-memory` is a Go binary since the engram switchover (#306): the engram-memory component builds
`~/.local/bin/agent-memory`, its `pi-memory` alias and `~/.local/bin/agent-memory-hook` on the first sync that has the
pinned Go and its modules, and its hook lines run that hook. The former Python CLI an earlier sync copied into
`~/.local/share/agent-memory` (`engram_memory.py`, the `engram_app` package, the Python `agent-memory-hook` and their
`__pycache__`) stays, and nothing runs it once the Go commands are built (until then only the former launchers do: the
hook lines run the Go hook since the #311 cutover, which names the explicit install while it is not built).
It holds no memory: the stores are under `~/.local/share/pi-engram-memory` (or `PI_ENGRAM_HOME`), never touched here.
Remove it once `loomem` (#334) or `agent-memory-hook` is installed:

```sh
if { [ -f "$HOME/.local/bin/loomem" ] && [ -x "$HOME/.local/bin/loomem" ]; } ||
  { [ -f "$HOME/.local/bin/agent-memory-hook" ] && [ -x "$HOME/.local/bin/agent-memory-hook" ]; }; then
  (cd "$HOME/.local/share/agent-memory" 2>/dev/null &&
    rm -f -- engram_memory.py agent-memory-hook &&
    rm -rf -- engram_app __pycache__) &&
    rmdir -- "$HOME/.local/share/agent-memory" 2>/dev/null || true
fi
```

The Codex skill catalog: the entries its receipt (`.dotfiles-managed.json`) lists (never a path outside it, nor the
receipt itself), then the receipt, then the directory once empty:

```sh
catalog="$HOME/.codex/skill-catalog"
jq -r '.managed_skill_dirs[]' "$catalog/.dotfiles-managed.json"   # review the list first
jq -r '.managed_skill_dirs[]' "$catalog/.dotfiles-managed.json" | while IFS= read -r name; do
  case $name in ''|.|..|*/*|.dotfiles-managed.json) continue;; esac
  rm -r -- "$catalog/$name"
done
rm -- "$catalog/.dotfiles-managed.json" && rmdir -- "$catalog"
```

### Pi packages (pi and GPU kit components)

The packages merged into `pi-loomatic-core` (#130) and the directories the move to `pi-packages/` left behind (#174):
`loomatic-core`, `engram-memory`, `pi-colab`, `pi-vast`, `pi-azure` and `pi-gpu-common` (the GPU kits' former runner,
`tmux-job.ts`), under `~/.pi/agent/packages/` (or `$PI_CODING_AGENT_DIR/packages/`). Pi loads only the packages its
`settings.json` lists: first remove or update any registration that still names one of them (next section), or the
kit loads twice once its new filter is active.

```sh
(cd "$HOME/.pi/agent/packages" &&
  rm -r -- herdr-lane-wait pi-rex-status loomatic-core engram-memory pi-colab pi-vast pi-azure pi-gpu-common)
```

The Colab kit's former marker, once the kit runs under its colab-llm name:

```sh
rm -- "$HOME/.local/state/loomatic/colab-qwen.installed"
```

`pi-engram-memory` is a thin extension over the shared Engram CLI (the `engram-memory` component's
`~/.local/bin/loomem`, `agent-memory` before #334): the copy of the CLI and the skill earlier syncs assembled into the package stay inert
(its `package.json` no longer lists `skills/`, and the extension runs the shared CLI):

```sh
(cd "$HOME/.pi/agent/packages/pi-engram-memory" && rm -r -- cli skills)
```

### The GPU kits' former Python helpers (GPU kit components)

The GPU kits run their Go commands since the gpu switchover (#309): each kit component builds them (`loomgpu` since
#334; before it `gpu-provider`, `gpu-helper`, `gpu-eval`, `gpu-bench` and the profiles command) into `~/.local/bin` on
the first sync that has the pinned Go and its modules, and that sync removes the Python helpers an earlier one installed in
`~/.local/share/<kit>/lib` (`gpu.py`, `gpu_common.py`, `serving.py`, `bench.py`, `hfsize.py` and the provider's
`*_profiles.py`) while they are what the kit's receipt says. A helper edited by hand stays, and so does the bytecode
cache (`lib/__pycache__`) a run of the former helpers left; nothing runs them once `loomgpu` (or the previous release's
`gpu-provider`) is installed (until then the kit stays as the Python era installed it). The remote scripts (`remote/*.py`) are the kit's own and stay.
Remove the caches, and list the edited helpers to compare or remove by hand:

```sh
if { [ -f "$HOME/.local/bin/loomgpu" ] && [ -x "$HOME/.local/bin/loomgpu" ]; } \
  || { [ -f "$HOME/.local/bin/gpu-provider" ] && [ -x "$HOME/.local/bin/gpu-provider" ]; }; then
  for kit in colab-llm vast-llm azure-llm; do
    lib="$HOME/.local/share/$kit/lib"
    [ -d "$lib" ] || continue
    rm -rf -- "$lib/__pycache__"
    for left in gpu.py gpu_common.py serving.py bench.py hfsize.py colab_profiles.py vast_profiles.py azure_profiles.py; do
      if [ -f "$lib/$left" ]; then echo "edited by hand, kept: $lib/$left"; fi
    done
  done
fi
```

### The hooks' former interpreter link

The link earlier syncs kept at the path before the rename (the former hooks ran on `~/.local/lib/loomatic/python3`,
itself retired: [Installer switchover](#installer-switchover-311)), removed only while it is a link to the same
interpreter as that one, so run this before removing that one (anything else there is not the installer's: read it, and
remove it yourself once nothing of yours uses it):

```sh
link="$HOME/.local/lib/dotfiles/python3"
[ -L "$link" ] && [ "$(readlink -- "$link")" = "$(readlink -- "$HOME/.local/lib/loomatic/python3")" ] &&
  rm -- "$link" && rmdir -- "$HOME/.local/lib/dotfiles"
```

### What the rename and earlier syncs left

No install ever removed these (they were the "Legacy cleanup" list of docs/bootstrap.md):

```sh
rm -r -- "$HOME/.local/state/dotfiles"   # an earlier sync's move left its install.lock, unknown files and duplicates
rm -r -- "$HOME/.config/dotfiles"        # the profile is ~/.config/loomatic/profile.toml; egress/ is unused
rm -r -- "$HOME/.cache/dotfiles"         # the former ff-default stamps
rm -- "$HOME/.codex/dotfiles-import.conf"
rm -r -- "$HOME/.local/share/pi-engram-pilot"
rm -r -- "$HOME/.tmux"                   # TPM and its plugins, never managed
```

- A `.dotfiles-managed.json` receipt or `.dotfiles-lock-sha256` stamp an interrupted earlier sync left beside its
  `.loomatic-*` successor: `rm -- <path>` for each that `find "$HOME" -name .dotfiles-managed.json -o -name
  .dotfiles-lock-sha256` lists outside a skill catalog (above).
- Harness trust entries for checkouts still named `.../dotfiles`: the `projects` entry of that path in
  `~/.claude.json` (Claude Code; edit it with Claude Code closed: `jqi 'del(.projects["<path>/dotfiles"])'
  "$HOME/.claude.json"`), and the `[projects."<path>/dotfiles"]` table of `~/.codex/config.toml` (Codex).
- The removed YOLO mode's leftovers: its hook entries (the next section's command removes them),
  `~/.local/lib/herdr/unattended.py` (with `~/.local/lib/herdr`, above), `~/.claude/skills/yolo`
  (`rm -r -- "$HOME/.claude/skills/yolo"`), Pi's `unattended.ts` extension and
  `~/.local/state/unattended/` (`rm -r -- "$HOME/.local/state/unattended"`).

## loomux switchover (#310)

The multiplexer layer became loomux, one Go binary ([renamed from mux](loomux.md#renamed-from-mux)). v0.2.0, its
compatibility release, still read and installed mux's former names; since the release after it, loomux reads only its
own names (`LOOMUX_*`, `~/.config/loomux/`, the `loomux-*` state directories) and the mux component no longer links
`mux` and `mux-job` (nor `mux-service` since v0.4.0: [former command names](#former-command-names)). No sync
removes what an earlier one left. On each machine, by hand:

- mux's Python library, `~/.local/lib/mux` (its modules, the lane authority guard's always-allow stub, the lane session
  hook, the notifier and their bytecode), once loomux is installed and `lane` links to it, so no hook or launcher still
  runs it. Wait until no lane, job or service started before that sync still runs (`lane status`, `loomux-job status`,
  `loomux-service list`): their runners and hooks are the Python ones. A file of yours in that directory stays.

```sh
lib="$HOME/.local/lib/mux"
if [ -f "$HOME/.local/bin/loomux" ] && [ -x "$HOME/.local/bin/loomux" ] &&
  [ "$(readlink "$HOME/.local/bin/lane" 2>/dev/null)" = loomux ] && [ -d "$lib" ]; then
  find "$lib" -type f \( -name '*.py' -o -name '*.pyc' \) -exec rm -f -- {} + &&
    find "$lib" -depth -type d -empty -exec rmdir -- {} \;
fi
```

- The former configuration, `~/.config/mux/` (`config.toml`, `notify.toml`, `routing.toml`): no longer read, so a
  setting only there is gone (no backend chosen, the root notifier off, no routing table). Move each file to
  `~/.config/loomux/` where that one does not exist yet (a loomux file that exists is the one loomux reads: the former
  one beside it is stale), then remove the directory once empty. An overlay of yours that still names
  `~/.config/mux/...` is refused: name the `~/.config/loomux/` path.

```sh
old="${XDG_CONFIG_HOME:-$HOME/.config}/mux" new="${XDG_CONFIG_HOME:-$HOME/.config}/loomux"
for name in config.toml notify.toml routing.toml; do
  if [ -f "$old/$name" ] && [ ! -L "$old/$name" ] && [ ! -e "$new/$name" ] && [ ! -L "$new/$name" ]; then
    mkdir -p -- "$new" && mv -- "$old/$name" "$new/$name"
  fi
done
rmdir -- "$old" 2>/dev/null || true
```

- The former state, under `${XDG_STATE_HOME:-~/.local/state}`: `mux-job/`, `mux-service/` and `mux-notify/` are no
  longer read, so a job or service recorded only there is no longer listed, waited on or stopped by `loomux-job` and
  `loomux-service`. Stop each one still running on v0.2.0 before upgrading (`loomux-job status`, `loomux-service
  list`); one found later is stopped by closing its pane. Then remove each former directory; `mux-ssh/` and
  `/tmp/mux-ssh-<uid>` (SSH master sockets, which expire on their own) can go at once.
- A former `MUX_<NAME>` variable in your shell configuration or scripts is no longer read (a `MUX_BACKEND` alone now
  chooses no backend): rename it `LOOMUX_<NAME>`.
- The links `~/.local/bin/mux`, `mux-job` and (since v0.4.0) `mux-service`, no longer installed and refused by the
  binary: [former command names](#former-command-names). The former Python
  launchers a Go-less sync kept in `~/.local/bin` if a sync with Go never replaced them:
  [installer switchover](#installer-switchover-311).

Removed in the release after v0.2.0: `shared.AdoptLegacyEnv` and the former paths of `shared.StateDirs` and
`ConfigFile` (`tools/loomux/internal/shared/rename.go`), the former names `mux`, `mux-job` and `--as=mux-notify` in
`cmd/loomux/main.go` (`mux-service` followed in v0.4.0), the remote call's former names (`internal/service`: it
runs `loomux-service` with `LOOMUX_*` only), the `mux` and `mux-job` links of `installer/manifest.toml`, the overlay's
former targets, and the consumers' former-name fallbacks (pi-loomatic-core, pi-gpu, forge-task, the Colab kit, the
runtime probes, the hook and Codex `notify` lines). Rex's Program Status sources `loomatic:mux-job` and
`loomatic:mux-service` stay: they are names Rex shows, not commands.

## Installer switchover (#311)

The installer became Go (`tools/installer`, built and run by `installer/sync`). A sync with it installs no Python
(the former explicit install's `uv python install` and the configuration sync's interpreter link are gone), and nothing
it installs needs one. On each machine, once every one of its syncs runs the Go installer:

- The managed CPython and its link, which no install updates any more: `~/.local/share/loomatic/python` and
  `~/.local/lib/loomatic/python3`. Nothing runs them since the cutover (the hook lines, Codex's `notify` and Pi's
  root notifier run loomux or nothing; the user's Python is mise's `python`, [bootstrap](bootstrap.md)):

  ```sh
  rm -- "$HOME/.local/lib/loomatic/python3" 2>/dev/null; rmdir -- "$HOME/.local/lib/loomatic" 2>/dev/null
  rm -r -- "$HOME/.local/share/loomatic/python"
  ```

- The Python era's files the cutover replaced or no longer runs, never deleted by an install: the former Python hooks
  and notifier (`~/.local/lib/mux/`, `~/.local/share/agent-memory/agent-memory-hook` and the former CLI beside it), the
  mux-era Python launchers a sync without the pinned Go left in `~/.local/bin` (`lane`, `lane-heavy`, `mux`, `mux-job`,
  `mux-service`, `herdr-job`, `herdr-service`, `git-ff-default` while they are files, not links to `loomux`), a Herdr
  plugin's former Python script (moved to a run's backup when the plugin syncs), and a GPU kit's Python-era helpers
  (`~/.local/share/<kit>/lib/*.py`) until its next sync with the pinned Go replaces the kit. Remove them once
  `~/.local/bin/loomux` and the components' Go commands exist:

  ```sh
  [ -x "$HOME/.local/bin/loomux" ] && rm -r -- "$HOME/.local/lib/mux"
  ```

- The installer's builds, `~/.cache/loomatic/installer/<source hash>/`: `installer/sync` keeps the current one and
  removes the others itself; the whole directory may go at any time (the next run builds again, offline).

`installer/sync.py`, the former entry point, is gone with the cutover (no forwarding stub), and nothing in the
repository runs it. `forge-task finish` reads `[post_merge]` from the default branch as it was before the merge: the
promotion that brings this change to main is finished with `--config-from-head`, so its post-merge runs the new
`installer/sync` command rather than main's former `"$py" installer/sync.py ...` (a machine where that ran anyway
reports a failed post-merge; `installer/sync install --yes --skip-dependency-install` there catches it up). A command
you saved yourself (`python3 installer/sync.py ...`) becomes `installer/sync ...`.

## Former command names

A renamed command kept its former names as links to its new binary for one compatibility release (N): a machine on
the previous release and one on it interoperated, and scripts, hooks and running sessions that called a former name
kept working. The manifest marked each such link `former_links` on its go sync root (#334). The release after it
(N+1) stops installing the link, and the binary refuses the name (exit 2, `unknown command name`); no sync ever
removes a link, so it stays in `~/.local/bin` until removed by hand, inert. Since v0.4.0 the manifest marks no former
link. Each name and the binary it ran:

- `~/.local/bin/mux` → `loomux` and `~/.local/bin/mux-job` → `loomux` (#310): no longer installed since the release
  after v0.2.0, and the binary refuses both names: remove them once no script, alias or note of yours runs them.
- `~/.local/bin/mux-service` → `loomux` (#310): no longer installed since v0.4.0, and the binary refuses it. A v0.2.0
  coordinator's `loomux-service --machine` ran `mux-service` on the machine it reached: every machine whose
  `loomux-service --machine` reaches this one must be on v0.3.0 at least (v0.3.0 runs `loomux-service` on a Rex host).
  Remove it once no script of yours runs it.
- `~/.local/bin/agent-memory` → `loomem` and `~/.local/bin/pi-memory` → `loomem` (#334, the memory CLI): no longer
  installed since v0.4.0, and `loomem` refuses both names; the Pi extension runs `loomem` only. Remove them once no
  script, alias or note of yours runs them (the skill, the contracts and the SessionStart recall name `loomem`).
- `~/.local/bin/agent-memory-hook` → `loomem` (#334, the hook): no longer installed since v0.4.0, and `loomem` refuses
  it, so a hook line still running it injects no recall: run a configuration sync (`installer/sync install --yes
  --skip-dependency-install`), which rewrites the Claude Code, Codex and Antigravity hook lines to `loomem hook
  <harness>`, until `installer/sync verify` reports `Engram hook lines: rewritten` on that machine; then remove it.
- `~/.local/bin/discord-bot` → `loomcord` (#334, the Discord bot CLI): no longer installed since v0.4.0, and `loomcord`
  refuses it: remove it once no script, alias or note of yours runs it (the discord skill and the runbook name
  `loomcord`).
- The GPU kits' former commands (#334), each linked only by the kits that built it before:
  `~/.local/bin/gpu-provider` → `loomgpu`, `~/.local/bin/gpu-helper` → `loomgpu`,
  `~/.local/bin/gpu-eval` → `loomgpu` (every kit);
  `~/.local/bin/gpu-bench` → `loomgpu` (vast-llm, azure-llm); `~/.local/bin/vast-profiles` → `loomgpu`,
  `~/.local/bin/azure-profiles` → `loomgpu` and `~/.local/bin/colab-profiles` → `loomgpu` (their kit): no longer
  installed since v0.4.0, and `loomgpu` refuses them. A launcher started before v0.2.0 (its sourced `flow.sh` runs
  `gpu-helper` by bare name), a kit whose files a modified file kept from syncing (the former launcher and
  `proxy.sh`; colab's ProxyCommand refuses SSH without `gpu-helper`) and a Pi still running a pi-gpu package older
  than v0.4.0 (it fell back to `gpu-provider` while `loomgpu` was missing) stop working with them: restart the
  launcher and Pi, and sync the kit (`installer/sync install --yes --components <kit>`). The launchers, `proxy.sh`
  and Pi's `/gpu` run `loomgpu` itself. Remove them once no script of yours runs them.
- `~/.local/bin/herdr-service` → `loomux` and `~/.local/bin/herdr-job` → `loomux` (#334, the Herdr backend's former
  commands; `loomux-service` and `loomux-job` run the Herdr entries in process): no longer installed since v0.4.0, and
  the binary refuses both names as a command (a runner's own `loomux --as=herdr-service` or `--as=herdr-job`, which
  every pane started since v0.2.0 runs, needs neither link). Since v0.4.0 the Herdr service entry is named
  `loomux-service` too (its `--help` usage line, the stop and restart hints of the runner's header, `list` and its
  notifications), and its `--machine` call runs `loomux-service` on the saved Herdr machine, with
  `LOOMUX_BACKEND=herdr`: every machine whose `loomux-service --machine` reaches this one must be on v0.4.0 (a v0.3.0
  coordinator runs `herdr-service` there, which this release refuses), and a v0.3.0 runner started before the upgrade
  keeps printing `herdr-service` in its hints until it is restarted. A service pane an older `herdr-service` started
  (before v0.1.0: its shell typed `{ herdr-service run ... } always { herdr-service exited ... }` and runs
  `herdr-service` by name) no longer records its exit or respawns: `loomux-service restart <name>` moves it to the
  current runner (the check below lists them). Remove the links once no such pane is open, no job an older release
  started still runs (`loomux-job status`) and no script of yours runs them.

The Herdr services whose pane an older `herdr-service` started (their record holds `pane_shell`) and that are not
stopped; restart each name it prints (`loomux-service restart <name>`):

```sh
dir="${XDG_STATE_HOME:-$HOME/.local/state}/herdr-service"
[ -d "$dir" ] && find "$dir" -maxdepth 1 -type f -name '*.json' -exec sh -c '
  for record do
    if jq -e ".pane_shell and (.stopped_at | not) and (.gone_at | not)" "$record" > /dev/null; then
      basename "$record" .json
    fi
  done
' sh {} +
```

Remove a former link once nothing of yours calls its name, and only while it is still a link to its binary:

```sh
# Each line: a former name and its binary; drop the lines whose condition above does not hold yet.
while read -r name binary; do
  link="$HOME/.local/bin/$name"
  if [ -L "$link" ] && [ "$(readlink "$link")" = "$binary" ]; then rm -- "$link"; fi
done <<'FORMER'
mux loomux
mux-job loomux
mux-service loomux
agent-memory loomem
pi-memory loomem
agent-memory-hook loomem
discord-bot loomcord
gpu-provider loomgpu
gpu-helper loomgpu
gpu-bench loomgpu
gpu-eval loomgpu
vast-profiles loomgpu
azure-profiles loomgpu
colab-profiles loomgpu
herdr-service loomux
herdr-job loomux
FORMER
```

## Settings entries and registrations

### Claude Code (`~/.claude/settings.json`) and Codex (`~/.codex/hooks.json`)

The effort pin an earlier sync wrote (`env.CLAUDE_CODE_EFFORT_LEVEL` = `"high"`; #160), removed only at that value:

```sh
jqi 'if .env.CLAUDE_CODE_EFFORT_LEVEL == "high" then del(.env.CLAUDE_CODE_EFFORT_LEVEL) else . end' \
  "$HOME/.claude/settings.json"
```

The hook entries of the retired scripts (the foreground advice, the lane authority guard and the removed YOLO mode's
`~/.local/lib/herdr/unattended.py`) and every hook command an earlier sync wrote on the former interpreter link
`~/.local/lib/dotfiles/python3`. The command drops those hook
entries, then any matcher group and event they leave empty; every other hook (a prompt or agent hook included), group
and event stays, and a file without a hooks object stays as it is. Then run a configuration sync
(`installer/sync install --yes --skip-dependency-install`), which writes the current form of each managed hook.

```sh
for file in "$HOME/.claude/settings.json" "$HOME/.codex/hooks.json"; do
  jqi 'def retired: type == "object" and (.command | type) == "string" and (.command | test(
         "/\\.local/lib/(mux/(foreground_advice|lane_authority)|herdr/unattended)\\.py|/\\.local/lib/dotfiles/python3"));
       def holds: type == "object" and (.hooks | type) == "array" and any(.hooks[]; retired);
       if (.hooks | type) == "object" then .hooks |= with_entries(
         if (.value | type) == "array" and any(.value[]; holds) then
           .value |= map(if holds then .hooks |= map(select(retired | not)) | select(.hooks | length > 0) else . end)
           | select(.value | length > 0)
         else . end)
       else . end' "$file"
done
```

### Antigravity

`~/.gemini/antigravity-cli/settings.json`: `enableTelemetry` at `false` (agy rejects the key; telemetry is an account
setting, #67):

```sh
jqi 'if .enableTelemetry == false then del(.enableTelemetry) else . end' "$HOME/.gemini/antigravity-cli/settings.json"
```

`~/.gemini/config/hooks.json`: the hook groups of the removed YOLO mode and of the lane authority guard, and the
managed groups under their names before the rename (their `loomatic-*` successors are installed):

```sh
jqi 'del(."dotfiles-yolo", ."dotfiles-engram", ."dotfiles-root-only", ."dotfiles-lane-authority",
         ."dotfiles-root-notify", ."dotfiles-lane-session", ."loomatic-lane-authority")' \
  "$HOME/.gemini/config/hooks.json"
```

### Pi (`~/.pi/agent/settings.json`)

The package entries exactly as the baseline last wrote them before each change (#130, #174). Another form of one of
them is yours and stays: review it yourself. Each command leaves a key the file does not hold as it is.

```sh
jqi 'if (.packages | type) == "array" then
       .packages -= ["./packages/herdr-lane-wait", "./packages/pi-rex-status",
                     "./packages/loomatic-core", "./packages/engram-memory",
                     "./packages/pi-colab", {"source": "./packages/pi-colab", "extensions": []},
                     "./packages/pi-vast", {"source": "./packages/pi-vast", "extensions": []},
                     "./packages/pi-azure", {"source": "./packages/pi-azure", "extensions": []}]
     else . end' "$HOME/.pi/agent/settings.json"
```

The baseline lists `./packages/pi-loomatic-core` and `./packages/pi-engram-memory` in their place, and the next sync
adds them. A GPU kit that was active (its plain `./packages/pi-<kit>` entry) loads now through the one `pi-gpu`
package: install its component again (`installer/sync install --yes --components colab-llm`, `vast-llm` or
`azure-llm`), which adds the package's one extension, `index.ts` (`/gpu <provider>`, #227), to the
`./packages/pi-gpu` entry's `extensions` filter; the same sync drops the per-kit `colab/index.ts`, `vast/index.ts` and
`azure/index.ts` of before #227 from that filter and removes their unmodified installed files, so nothing is left to
clean by hand.

The models the curated picker dropped: their `enabledModels` entry and their `modelThinkingLevels` entry, at any level:

```sh
jqi '["openai/gpt-6.1-sol", "openai/gpt-6-astra", "openai/gpt-5.6-terra", "anthropic/claude-opus-5",
      "anthropic/claude-sonnet-5", "anthropic/claude-sonnet-5-5", "anthropic/claude-fable-5", "openrouter/xiaomi/mimo-v2.6-flash",
      "openrouter/qwen/qwen3-coder-next", "openai/gpt-6-luna", "zai/glm-5.3", "zai/glm-5.3-flash",
      "zai/glm-5.3-highspeed"] as $models
     | if (.enabledModels | type) == "array" then .enabledModels -= $models else . end
     | if (.modelThinkingLevels | type) == "object"
       then .modelThinkingLevels |= with_entries(select(.key as $k | $models | index($k) | not)) else . end' \
  "$HOME/.pi/agent/settings.json"
```

### Herdr plugin links

The plugins under their ids before the rename (each event would run twice beside the `loomatic.*` ones):

```sh
herdr plugin unlink dotfiles.autoname
herdr plugin unlink dotfiles.laneguard
```

`herdr plugin list` shows what is linked; an id that is not there needs nothing.
