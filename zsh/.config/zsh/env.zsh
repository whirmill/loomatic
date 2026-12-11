prepend_path() {
  emulate -L zsh
  local dir="$1"
  [[ -d "$dir" ]] || return
  case ":$PATH:" in
    *":$dir:"*) ;;
    *) export PATH="$dir:$PATH" ;;
  esac
}

append_path() {
  emulate -L zsh
  local dir="$1"
  [[ -d "$dir" ]] || return
  case ":$PATH:" in
    *":$dir:"*) ;;
    *) export PATH="$PATH:$dir" ;;
  esac
}

prepend_fpath() {
  emulate -L zsh
  local dir="$1"
  [[ -n "${ZSH_VERSION:-}" ]] || return
  [[ -d "$dir" ]] || return
  case ":${FPATH:-}:" in
    *":$dir:"*) ;;
    *)
      fpath=("$dir" "${fpath[@]}")
      export FPATH="${(j/:/)fpath}"
      ;;
  esac
}

find_up_file() {
  emulate -L zsh
  local name="$1"
  local dir="${2:-$PWD}"
  [[ -n "$name" ]] || return 1
  dir="${dir:A}"

  while :; do
    if [[ -f "$dir/$name" ]]; then
      printf '%s\n' "$dir/$name"
      return 0
    fi
    [[ "$dir" == "/" ]] && return 1
    dir="${dir:h}"
  done
}

# Per-project Node for every kind of zsh: Herdr panes, lanes' `zsh -lc`
# commands, `ssh -t` shells. The nearest .nvmrc, else the nearest package.json
# `engines.node`, picks an installed nvm Node; the project's `packageManager`
# (pnpm or yarn) then gets its corepack shim inside that Node. Interactive TTY
# shells leave .nvmrc to zsh-nvm (which also offers `nvm install`) and run this
# after it from .zshrc; the others run it here. Both re-run it on every `cd`.
# No auto-install: a version nvm does not have leaves PATH unchanged.

# engines.node -> an nvm version prefix: "24", "24.x", "v24.1.x", "=24.1.0",
# "^24.1.0" (major) and "~24.1.0" (major.minor). Compound ranges are skipped.
zsh_engines_node_to_nvm() {
  emulate -L zsh
  local range="${1//[[:space:]]/}" op=
  local -a parts kept
  [[ -n "$range" && "$range" != *[\|\<\>,]* ]] || return 1
  case "$range" in
    '^'*) op='^'; range="${range#\^}" ;;
    '~'*) op='~'; range="${range#\~}" ;;
    '='*) range="${range#=}" ;;
  esac
  range="${range#v}"
  parts=("${(@s:.:)range}")
  for range in "${parts[@]}"; do
    [[ "$range" == <-> ]] || break
    kept+=("$range")
  done
  (( ${#kept} )) || return 1
  case "$op" in
    '^') kept=("${kept[1]}") ;;
    '~') kept=("${(@)kept[1,2]}") ;;
  esac
  print -r -- "${(j:.:)kept}"
}

# Prints "<file>:<nvm version spec>" for $PWD: .nvmrc first, then engines.node.
zsh_project_node_spec() {
  emulate -L zsh
  local file requested text
  local -a match mbegin mend
  if file="$(find_up_file .nvmrc 2>/dev/null)"; then
    IFS= read -r requested < "$file"
    requested="${requested#"${requested%%[![:space:]]*}"}"
    requested="${requested%"${requested##*[![:space:]]}"}"
    [[ -n "$requested" ]] && { print -r -- "$file:$requested"; return 0 }
  fi
  file="$(find_up_file package.json 2>/dev/null)" || return 1
  text="$(<"$file")" 2>/dev/null || return 1
  [[ "$text" =~ '"engines"[[:space:]]*:[[:space:]]*\{[^}]*"node"[[:space:]]*:[[:space:]]*"([^"]+)"' ]] || return 1
  requested="$(zsh_engines_node_to_nvm "${match[1]}")" || return 1
  print -r -- "$file:$requested"
}

# Puts the nvm Node for $1 ("<file>:<spec>") first on PATH, replacing any other
# nvm Node there, as `nvm use` would. Remembers the choice in the environment so
# child shells of the same project skip sourcing nvm.sh.
zsh_project_node_select() {
  emulate -L zsh
  local key="$1" requested="${1##*:}" resolved bin
  if [[ "${ZSH_PROJECT_NODE_KEY:-}" == "$key" && -n "${ZSH_PROJECT_NODE_BIN:-}" \
        && "${commands[node]:-}" == "$ZSH_PROJECT_NODE_BIN/node" ]]; then
    return 0
  fi
  if ! typeset -f nvm >/dev/null 2>&1; then
    source "${NVM_DIR}/nvm.sh" --no-use >/dev/null 2>&1 || return 0
  fi
  resolved="$(nvm version "$requested" 2>/dev/null)" || return 0
  bin="${NVM_DIR}/versions/node/${resolved}/bin"
  [[ "$resolved" == v* && -x "$bin/node" ]] || return 0
  path=("$bin" "${(@)path:#${NVM_DIR}/versions/node/*/bin}")
  export PATH NVM_BIN="$bin" NVM_INC="${bin:h}/include/node"
  export ZSH_PROJECT_NODE_KEY="$key" ZSH_PROJECT_NODE_BIN="$bin"
}

# Enables the corepack shim for the nearest package.json `packageManager`
# (pnpm or yarn) inside the active nvm Node, once per Node version. Other Nodes
# (system, Homebrew) are never written to.
zsh_project_package_manager() {
  emulate -L zsh
  local node="${commands[node]:-}" bin file text manager
  local -a match mbegin mend
  bin="${node:h}"
  [[ -n "$node" && "$bin" == "${NVM_DIR}"/versions/node/*/bin && -x "$bin/corepack" ]] || return 0
  file="$(find_up_file package.json 2>/dev/null)" || return 0
  text="$(<"$file")" 2>/dev/null || return 0
  [[ "$text" =~ '"packageManager"[[:space:]]*:[[:space:]]*"(pnpm|yarn)@' ]] || return 0
  manager="${match[1]}"
  [[ -e "$bin/$manager" ]] && return 0
  "$bin/corepack" enable --install-directory "$bin" "$manager" >/dev/null 2>&1 && rehash
}

zsh_project_node() {
  emulate -L zsh
  [[ -n "${ZSH_VERSION:-}" && -r "${NVM_DIR:-}/nvm.sh" ]] || return 0
  local spec
  if spec="$(zsh_project_node_spec)"; then
    # zsh-nvm's auto-use (TTY shells) already switched to the .nvmrc version.
    if [[ "${spec%:*}" != */.nvmrc || "${NVM_AUTO_USE:-}" != true ]] \
        || ! typeset -f _zsh_nvm_auto_use >/dev/null 2>&1; then
      zsh_project_node_select "$spec"
    fi
  fi
  zsh_project_package_manager
  return 0
}

zsh_project_node_hook() {
  emulate -L zsh
  typeset -ga chpwd_functions
  (( ${chpwd_functions[(Ie)zsh_project_node]} )) || chpwd_functions+=(zsh_project_node)
  zsh_project_node
}

# Fresh default branch (interactive TTY shells, hooked from .zshrc): starting in,
# or cd-ing into, a repository's primary checkout on its default branch runs
# `git-ff-default` there in the background (fetch, fast-forward only), at most
# once per repository every 10 minutes. The next prompt after it advanced shows
# one note, and so does the first failure of a kind (fetch failed, diverged,
# refused, default branch unknown) until it succeeds again; skips such as
# "in use" stay silent. Off with LOOMATIC_FF_DEFAULT=0 and in agent harness
# shells. Only local git reads run in the prompt path.
zsh_ff_default() {
  emulate -L zsh
  [[ "${LOOMATIC_FF_DEFAULT:-1}" != 0 && -o interactive ]] || return 0
  [[ -z "${CLAUDECODE:-}${CODEX_THREAD_ID:-}" ]] || return 0
  (( $+commands[git-ff-default] )) || return 0
  local -a info
  info=("${(@f)$(command git rev-parse --path-format=absolute --git-dir --git-common-dir \
    --show-toplevel --symbolic-full-name HEAD 2>/dev/null)}") || return 0
  # Primary checkout (git dir == common dir), on a branch.
  (( ${#info} == 4 )) && [[ "${info[1]}" == "${info[2]}" && "${info[4]}" == refs/heads/* ]] || return 0
  local top="${info[3]}" branch="${info[4]#refs/heads/}" default
  # The default branch is origin/HEAD; without one git-ff-default asks the remote.
  default="$(command git symbolic-ref -q --short refs/remotes/origin/HEAD 2>/dev/null)"
  [[ -z "$default" || "$default" == "origin/$branch" ]] || return 0
  local dir="${XDG_CACHE_HOME:-$HOME/.cache}/loomatic/ff-default"
  local stamp="$dir/${top//\//%}"
  local -a recent
  recent=($stamp(N.mm-10))
  (( ${#recent} )) && return 0
  command mkdir -p "$dir" 2>/dev/null || return 0
  : >| "$stamp" 2>/dev/null || return 0
  command rm -f -- "$dir"/*.out(N.mm+60) "$dir"/*.tmp(N.mm+60) 2>/dev/null
  local out="$dir/${top//\//%}.$$.$EPOCHSECONDS.out"
  typeset -gA _zsh_ff_default_pending
  _zsh_ff_default_pending[$out]="$top"
  # Disowned (&!): no job number or "done" line; no terminal to prompt on.
  ( command git-ff-default "$top" >| "$out.tmp" 2>/dev/null; command mv -f -- "$out.tmp" "$out" ) \
    </dev/null >/dev/null 2>&1 &!
  return 0
}

zsh_ff_default_note() {
  emulate -L zsh
  (( ${#_zsh_ff_default_pending} )) || return 0
  local out top line outcome kind fail shown
  for out top in "${(@kv)_zsh_ff_default_pending}"; do
    [[ -f "$out" ]] || continue
    unset "_zsh_ff_default_pending[$out]"
    fail="${out:h}/${top//\//%}.fail"  # the failure last shown for this checkout
    for line in "${(@f)$(<"$out")}"; do
      [[ "$line" == *": "* ]] || continue
      outcome="${line#*: }" kind=""
      case "$outcome" in
        (*" fast-forwarded "*|*" up to date "*) command rm -f -- "$fail" 2>/dev/null ;;
        ("skipped (fetch failed:"*) kind="fetch failed" ;;
        ("skipped ("*" has diverged from "*) kind=diverged ;;
        ("skipped (git refused the fast-forward:"*) kind=refused ;;
        ("skipped (default branch unknown"*) kind="default unknown" ;;
      esac
      if [[ -n "$kind" ]]; then
        shown=""
        [[ -r "$fail" ]] && shown="$(<"$fail")"
        [[ "$shown" == "$kind" ]] && continue  # told once already
        print -r -- "$kind" >| "$fail" 2>/dev/null
        outcome="fresh main $outcome"
      elif [[ "$outcome" != *" fast-forwarded "* ]]; then
        continue
      fi
      if [[ "$PWD" == "$top" || "$PWD" == "$top"/* ]]; then
        print -r -- "$outcome"
      else
        print -r -- "${line%%: *}: $outcome"
      fi
    done
    command rm -f -- "$out"
  done
  return 0
}

zsh_ff_default_hook() {
  emulate -L zsh
  zmodload -F zsh/datetime p:EPOCHSECONDS 2>/dev/null
  typeset -ga chpwd_functions precmd_functions
  (( ${chpwd_functions[(Ie)zsh_ff_default]} )) || chpwd_functions+=(zsh_ff_default)
  (( ${precmd_functions[(Ie)zsh_ff_default_note]} )) || precmd_functions+=(zsh_ff_default_note)
  zsh_ff_default
}

export EDITOR="vim"
# agy (Antigravity CLI) is pinned by the Loomatic bootstrap; its documented
# opt-out for the background self-updater (it has no settings.json key).
export AGY_CLI_DISABLE_AUTO_UPDATE=true
# Claude Code starts without the claude.ai connectors, the
# Artifact tool and Claude-drafted feedback, whichever account is
# signed in: chosen per launch, and a value exported before this keeps winning.
# `claude-full` starts one session with all three (`claude-full --continue`
# reopens the last conversation with them); it unsets the Artifact switch,
# since no value of it turns the tool back on. Chrome follows Claude Code's own
# setting. Herdr lanes set their own (herdr-lane start).
export ENABLE_CLAUDEAI_MCP_SERVERS="${ENABLE_CLAUDEAI_MCP_SERVERS:-false}"
export CLAUDE_CODE_DISABLE_ARTIFACT="${CLAUDE_CODE_DISABLE_ARTIFACT:-1}"
export CLAUDE_CODE_SEND_FEEDBACK="${CLAUDE_CODE_SEND_FEEDBACK:-0}"
# Pi copies to the clipboard of the terminal the user looks at through OSC 52
# only over SSH or with PI_CLIPBOARD_OSC52=1; a Rex or Herdr server on Linux
# runs in the desktop session (WAYLAND_DISPLAY, no SSH markers), so Pi would
# want wl-copy and the Linux desktop's clipboard instead of the client's.
if [[ "$OSTYPE" == linux* && -n "${REX_BLOCK:-}${HERDR_ENV:-}" ]]; then
  export PI_CLIPBOARD_OSC52="${PI_CLIPBOARD_OSC52:-1}"
fi
claude-full() {
  (
    unset CLAUDE_CODE_DISABLE_ARTIFACT CLAUDE_CODE_SEND_FEEDBACK
    ENABLE_CLAUDEAI_MCP_SERVERS=true command claude "$@"
  )
}
export NVM_DIR="${NVM_DIR:-$HOME/.nvm}"

if [[ -z "${LANG:-}" ]]; then
  if locale -a 2>/dev/null | grep -qi '^c\.utf-8$\|^c\.utf8$'; then
    export LANG="C.UTF-8"
  elif [[ "$(uname -s)" == "Darwin" ]]; then
    export LANG="en_US.UTF-8"
  fi
fi

if [[ -z "${LC_CTYPE:-}" && -n "${LANG:-}" ]]; then
  export LC_CTYPE="$LANG"
fi

if [[ "${TERM:-}" == "xterm-ghostty" ]] && ! infocmp xterm-ghostty >/dev/null 2>&1; then
  export TERM="xterm-256color"
fi

if [[ -z "${COLORTERM:-}" && "${TERM:-}" == "xterm-256color" ]]; then
  export COLORTERM="truecolor"
fi

export NVM_AUTO_USE="${NVM_AUTO_USE:-true}"
# Corepack's pnpm/yarn shims ask [Y/n] before their first download on a TTY,
# which stalls a lane running in a PTY; the version still comes from
# packageManager.
export COREPACK_ENABLE_DOWNLOAD_PROMPT="${COREPACK_ENABLE_DOWNLOAD_PROMPT:-0}"
# Interactive TTY shells hook in from .zshrc, after zsh-nvm.
if ! [[ -o interactive && -t 0 && -t 1 && "${TERM:-}" != "dumb" ]]; then
  zsh_project_node_hook
fi

# Keep an inherited KUBECONFIG (a direnv .envrc, a parent shell), else the default.
export KUBECONFIG="${KUBECONFIG:-${HOME}/.kube/config}"
export KUBE_CONFIG_PATH="$KUBECONFIG"
export COMPOSE_BAKE=true

if [[ -d "$HOME/Library/Android/sdk" ]]; then
  export ANDROID_HOME="$HOME/Library/Android/sdk"
elif [[ -d "$HOME/Android/Sdk" ]]; then
  export ANDROID_HOME="$HOME/Android/Sdk"
fi

if [[ "$(uname -s)" == "Darwin" ]]; then
  export PNPM_HOME="$HOME/Library/pnpm"
else
  export PNPM_HOME="$HOME/.local/share/pnpm"
fi

zsh_env_reapply_paths() {
  emulate -L zsh
  prepend_path "$HOME/.local/bin"
  prepend_path "$HOME/go/bin"

  if [[ -n "${ANDROID_HOME:-}" ]]; then
    prepend_path "${ANDROID_HOME}/platform-tools"
    prepend_path "${ANDROID_HOME}/tools"
  fi

  # Keep CLI completion directories in FPATH for login and interactive zsh.
  prepend_fpath "$HOME/.docker/completions"

  if [[ -d /opt/homebrew/opt/libpq/bin ]]; then
    prepend_path /opt/homebrew/opt/libpq/bin
  elif [[ -d /home/linuxbrew/.linuxbrew/opt/libpq/bin ]]; then
    prepend_path /home/linuxbrew/.linuxbrew/opt/libpq/bin
  fi

  if [[ -n "${PNPM_HOME:-}" ]]; then
    case ":$PATH:" in
      *":$PNPM_HOME:"*) ;;
      *) export PATH="$PNPM_HOME:$PATH" ;;
    esac
  fi
}

zsh_env_reapply_paths

# The opt-in delta component's lazygit overlay (docs/delta.md): lazygit reads
# its own config.yml, then ~/.config/delta/lazygit.yml (later files win), only
# while the overlay is installed and lazygit is on PATH. An LG_CONFIG_FILE set
# anywhere else (an empty one too, in secrets.zsh too) wins; the value this
# sets is recomputed in every shell (tracked in ZSH_DELTA_LG_CONFIG_FILE).
# lazygit refuses a listed file that is missing, so config.yml is listed only
# when it exists. Its path is found in pure zsh, as lazygit 0.66.3 finds it
# (no process at shell start). When that path is uncertain, or a comma in a
# path would split the list, nothing is set: lazygit then reads its config.yml
# alone, as without the component.

# REPLY: the absolute path $1 as lazygit's Go code sees it (adrg/xdg ExpandHome
# of ~ and $HOME when $2 is set, then filepath.Clean). Returns 1 for a relative
# path or a .. component (a lexical clean can differ from the filesystem's).
zsh_delta_lg_path() {
  emulate -L zsh
  local p="$1" s=/
  if [[ -n "${2:-}" && "$p" == '~'* ]]; then
    p="$HOME/${p:1}"
  elif [[ -n "${2:-}" && "$p" == '$HOME'* ]]; then
    p="$HOME/${p:5}"
  fi
  REPLY=
  [[ "$p" == /* && "$p/" != */../* ]] || return 1
  while :; do
    case "$p" in
      *//*) p="${p//$s$s/$s}" ;;
      */./*) p="${p//$s.$s/$s}" ;;
      /.) p=/ ;;
      ?*/.) p="${p%/.}" ;;
      ?*/) p="${p%/}" ;;
      *) break ;;
    esac
  done
  REPLY="$p"
}

# REPLY: the config.yml lazygit 0.66.3 reads without LG_CONFIG_FILE (its
# findConfigFile with github.com/adrg/xdg 0.5.3), empty when none exists.
# Returns 1 when that is uncertain: another platform, a relative HOME or
# CONFIG_DIR, a .. component, or a config.yml that is not a readable file.
# Like lazygit, it reads only exported variables.
zsh_delta_lazygit_user_config() {
  emulate -L zsh
  local name base found= config_home=
  local -a defaults dirs bases
  REPLY=
  zsh_delta_lg_path "$HOME" || return 1
  if [[ "${(t)CONFIG_DIR}" == *export* && -n "$CONFIG_DIR" ]]; then
    zsh_delta_lg_path "$CONFIG_DIR/config.yml" || return 1
    [[ -e "$REPLY" ]] && found="$REPLY"
  else
    case "$OSTYPE" in
      darwin*)
        config_home="$HOME/Library/Application Support"
        defaults=("$HOME/Library/Preferences" "/Library/Application Support" /Library/Preferences "$HOME/.config") ;;
      linux*)
        config_home="$HOME/.config"
        defaults=(/etc/xdg) ;;
      *) return 1 ;;
    esac
    # A relative or empty value falls back to the default, as in adrg/xdg; an
    # absolute one that zsh_delta_lg_path refuses has a .. component.
    if [[ "${(t)XDG_CONFIG_HOME}" == *export* ]]; then
      if zsh_delta_lg_path "$XDG_CONFIG_HOME" 1; then
        config_home="$REPLY"
      elif [[ "$XDG_CONFIG_HOME" == (/|'~'|'$HOME')* ]]; then
        return 1
      fi
    fi
    if [[ "${(t)XDG_CONFIG_DIRS}" == *export* ]]; then
      for base in "${(@s.:.)XDG_CONFIG_DIRS}"; do
        if zsh_delta_lg_path "$base" 1; then
          dirs+=("$REPLY")
        elif [[ "$base" == (/|'~'|'$HOME')* ]]; then
          return 1
        fi
      done
    fi
    (( $#dirs )) || dirs=("${defaults[@]}")
    bases=("$config_home" "${dirs[@]}")
    for name in jesseduffield/lazygit lazygit; do
      for base in "${bases[@]}"; do
        zsh_delta_lg_path "$base/$name/config.yml" || return 1
        if [[ -e "$REPLY" ]]; then
          found="$REPLY"
          break 2
        fi
      done
    done
  fi
  REPLY=
  [[ -z "$found" ]] && return 0
  [[ -f "$found" && -r "$found" ]] || return 1
  REPLY="$found"
}

zsh_delta_lazygit_config() {
  emulate -L zsh
  local overlay="$HOME/.config/delta/lazygit.yml" ours="${ZSH_DELTA_LG_CONFIG_FILE:-}" value= REPLY= dir= lazygit=
  if (( ${+LG_CONFIG_FILE} )) && [[ -z "$ours" || "$LG_CONFIG_FILE" != "$ours" ]]; then
    unset ZSH_DELTA_LG_CONFIG_FILE
    return 0
  fi
  if [[ -f "$overlay" && -r "$overlay" && "$overlay" != *,* ]]; then
    # lazygit on PATH, looked up directly: $commands would fill zsh's command
    # table from every PATH directory (about 3 ms per shell start).
    for dir in "${path[@]}"; do
      [[ -n "$dir" && -f "$dir/lazygit" && -x "$dir/lazygit" ]] && lazygit=1 && break
    done
  fi
  if [[ -n "$lazygit" ]] && zsh_delta_lazygit_user_config; then
    if [[ -z "$REPLY" ]]; then
      value="$overlay"
    elif [[ "$REPLY" != *,* ]]; then
      value="$REPLY,$overlay"
    fi
  fi
  if [[ -n "$value" ]]; then
    export LG_CONFIG_FILE="$value" ZSH_DELTA_LG_CONFIG_FILE="$value"
  elif [[ -n "$ours" ]]; then
    unset LG_CONFIG_FILE ZSH_DELTA_LG_CONFIG_FILE
  fi
}

# Per-process marker: .zshrc skips the duplicate login-shell startup source.
# Explicitly sourcing env.zsh still runs all initialization.
typeset -g ZSH_ENV_SOURCED_THIS_SHELL=1
typeset +x ZSH_ENV_SOURCED_THIS_SHELL

# Where this machine keeps its clones, as <owner>/<repo> (Worktrunk worktrees are
# siblings): ~/Sources unless ~/.config/zsh/secrets.zsh sets SOURCES_ROOT (e.g. on an
# external volume: /Volumes/<disk>/Sources). forge-task finish and remote lanes find checkouts there.
# secrets.zsh (or .zshrc.local) is sourced once per process tree; child shells
# inherit what it exports.
if [[ -z "${ZSH_ENV_SECRETS_LOADED:-}" ]]; then
  export ZSH_ENV_SECRETS_LOADED=1
  if [[ -r "$HOME/.config/zsh/secrets.zsh" ]]; then
    source "$HOME/.config/zsh/secrets.zsh"
  elif [[ -r "$HOME/.zshrc.local" ]]; then
    source "$HOME/.zshrc.local"
  fi
fi
export SOURCES_ROOT="${SOURCES_ROOT:-$HOME/Sources}"

# Inside a delegated lane only: the lane's exec-time guard shims
# for git, gh, kubectl and helm ($LOOMATIC_LANE_SHIMS, set only by lane start,
# so also with LOOMATIC_LANE removed) go first on PATH,
# after every other PATH change (secrets.zsh's too; the lazygit overlay below
# sets no PATH), once. Outside a lane nothing changes. .zshrc calls this again
# at its end.
zsh_lane_shims_first() {
  emulate -L zsh
  local shims=${LOOMATIC_LANE_SHIMS:-}
  # The lane's shim directory only (it holds lane-shim.sh, as lane-shim.sh, mux_shared and lane_markers check):
  # any other directory (LOOMATIC_LANE_SHIMS=/usr/bin) never comes first.
  [[ -n "$shims" && -f "$shims/lane-shim.sh" ]] || return 0
  # Under emulate -L zsh (no GLOB_SUBST) the unquoted name is matched literally, glob characters included.
  path=("$shims" "${(@)path:#$shims}")
}
zsh_lane_shims_first

# After secrets.zsh, so its LG_CONFIG_FILE, CONFIG_DIR, XDG_* and PATH count.
zsh_delta_lazygit_config
