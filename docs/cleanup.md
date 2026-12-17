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

The settings commands use this helper, which rewrites a JSON file in place through `jq` and keeps its mode; when `jq`
fails it leaves the file as it was and returns `jq`'s status:

```sh
jqi() { tmp=$(mktemp) || return; jq "$1" "$2" > "$tmp" && cat "$tmp" > "$2"; rc=$?; rm -f -- "$tmp"; return "$rc"; }
```

## Files and directories

Each command removes one former managed path. A path that is not there needs nothing.

### Terminal, pager and viewer components (zsh, git, nvim and mux components)

The Ghostty, tmux, delta, glow, gh-dash, yazi and lnav-jless components and the Elixir defaults are gone
(docs/bootstrap.md, the "Retired" sections).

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

antidote replaced antigen as the zsh plugin manager (#256, [antidote](bootstrap.md#antidote)): the managed `~/.zshrc`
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

On the full profile antidote comes from mise since #262 ([antidote](bootstrap.md#antidote)): an explicit install links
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

### Orchestration (mux and herdr components)

The former Herdr library, guard shim and Herdr-named launchers, lane ownership, `mux handoff`, the foreground advice,
the Rex lane guard, the lane authority guard's package and the per-backend host listers, now in the providers (#74,
#141, #159, #167, #211). The always-allow stub
`~/.local/lib/mux/lane_authority.py` is still installed by the mux component: leave it.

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

### Harnesses (codex, antigravity, pi, discord and ssh components)

```sh
rm -- "$HOME/.codex/experimental.config.toml" "$HOME/.codex/mcp-census.json" "$HOME/.codex/mcp-census.md"
rm -r -- "$HOME/.gemini/config/skills/orchestration"   # agy reads orchestration from ~/.agents/skills
rm -- "$HOME/.local/bin/discord"                       # the bot CLI is ~/.local/bin/discord-bot
rm -- "$HOME/.ssh/config.macos"                        # move what you still need into ~/.ssh/config.local first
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

### The hooks' former interpreter link

The link earlier syncs kept at the path before the rename (the hooks run on `~/.local/lib/loomatic/python3`), removed
only while it is a link to the same interpreter as that one (anything else there is not the installer's: read it, and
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
(`installer/sync.py install --yes --skip-dependency-install`), which writes the current form of each managed hook.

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
package: install its component again (`installer/sync.py install --yes --components colab-llm`, `vast-llm` or
`azure-llm`), which adds the package's one extension, `index.ts` (`/gpu <provider>`, #227), to the
`./packages/pi-gpu` entry's `extensions` filter; the same sync drops the per-kit `colab/index.ts`, `vast/index.ts` and
`azure/index.ts` of before #227 from that filter and removes their unmodified installed files, so nothing is left to
clean by hand.

The models the curated picker dropped: their `enabledModels` entry and their `modelThinkingLevels` entry, at any level:

```sh
jqi '["openai/gpt-6.1-sol", "openai/gpt-6-astra", "openai/gpt-5.6-terra", "anthropic/claude-opus-5",
      "anthropic/claude-sonnet-5", "anthropic/claude-fable-5", "openrouter/xiaomi/mimo-v2.6-flash",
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
