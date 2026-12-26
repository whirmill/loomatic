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

# The system and Homebrew directories (in $reply): the ones a Homebrew or distro copy of a tool sits in.
zsh_env_system_dirs() {
  emulate -L zsh
  reply=(/usr/local/bin /usr/local/sbin /usr/bin /usr/sbin /bin /sbin /opt/homebrew/bin /opt/homebrew/sbin
    /home/linuxbrew/.linuxbrew/bin /home/linuxbrew/.linuxbrew/sbin)
  local prefix
  for prefix in "${HOMEBREW_PREFIX:-}" "${_loomatic_inherited_brew_prefix:-}"; do
    [[ -n "$prefix" ]] && reply+=("$prefix/bin" "$prefix/sbin")
  done
}

# A login shell: puts the entries its inherited PATH had ahead of the first system or Homebrew directory (.zshenv's
# snapshot) back in front, in their order, after the system profile reordered them (macOS's path_helper puts the
# system directories first) or `brew shellenv` prepended its own. Once per shell; entries removed since stay out.
# A PATH starting with a system directory (a plain login on a fresh terminal) has none, so nothing moves.
zsh_env_restore_inherited_lead() {
  emulate -L zsh
  (( ${+_loomatic_inherited_path} )) || return 0
  local -a reply lead inherited=("${(@)_loomatic_inherited_path}")
  zsh_env_system_dirs
  unset _loomatic_inherited_path _loomatic_inherited_brew_prefix
  local entry
  for entry in "${inherited[@]}"; do
    (( ${reply[(Ie)$entry]} )) && break
    [[ -n "$entry" ]] && (( ${path[(Ie)$entry]} )) && (( ! ${lead[(Ie)$entry]} )) && lead+=("$entry")
  done
  (( ${#lead} )) || return 0
  path=("${lead[@]}" "${(@)path:|lead}")
  export PATH
}

# Puts dir just ahead of the first system or Homebrew directory on PATH, whether PATH lacks it or has it behind one
# (an inherited PATH that `brew shellenv` reordered), so the entries in front of them (a lane's guard shims, a
# virtualenv) keep their place; a PATH that starts with a system directory gets it first, and one without any, last.
# ~/.local/bin holds mise's links to the pinned tools (#249), which must win over a Homebrew or distro copy.
prefer_path() {
  emulate -L zsh
  local dir="$1"
  [[ -d "$dir" ]] || return
  local -a reply rest
  zsh_env_system_dirs
  local -i at=${path[(ie)$dir]} index
  for (( index = 1; index <= ${#path} && index < at; index++ )); do
    if (( ${reply[(Ie)${path[index]}]} )); then
      rest=("${(@)path[index,-1]}")
      if (( index == 1 )); then
        path=("$dir" "${(@)rest:#$dir}")
      else
        path=("${(@)path[1,index-1]}" "$dir" "${(@)rest:#$dir}")
      fi
      export PATH
      return
    fi
  done
  (( at > ${#path} )) || return 0
  path+=("$dir")
  export PATH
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

# mise activation for every kind of zsh: Herdr panes, lanes' `zsh -lc`
# commands, `ssh -t` shells (#171, F7: Node comes from mise).
# The user's own mise configuration (~/.config/mise, a project's mise.toml,
# .tool-versions or a version file mise reads) puts its tools first on PATH and
# follows `cd` and each prompt; the bootstrap's own pinned tools are links and
# shims in ~/.local/bin and need none of it. A no-op without mise on PATH (an
# access-only home) and with LOOMATIC_MISE_ACTIVATE=0. Interactive TTY shells
# run it from .zshrc, after the plugins; the others from the end of this file.
# Rex's CLI ($REX_BIN_DIR) stays in front of what mise adds. Without mise's
# shims directory (MISE_ACTIVATE_SHIMS=false unless you exported a value; its
# prompt hook reads it too): it holds shims of the installer's tools, which
# would shadow the managed ~/.local/bin copies and fail in a directory whose
# mise.toml is not trusted.
zsh_mise_activate() {
  emulate -L zsh
  (( ${+commands[mise]} )) && [[ "${LOOMATIC_MISE_ACTIVATE:-1}" != 0 ]] || return 0
  export MISE_ACTIVATE_SHIMS="${MISE_ACTIVATE_SHIMS-false}"
  eval "$(command mise activate zsh)"
  typeset -ga precmd_functions chpwd_functions
  (( ${precmd_functions[(Ie)zsh_rex_bin_first]} )) || precmd_functions+=(zsh_rex_bin_first)
  (( ${chpwd_functions[(Ie)zsh_rex_bin_first]} )) || chpwd_functions+=(zsh_rex_bin_first)
  zsh_rex_bin_first
  return 0
}

# Puts Rex's CLI ($REX_BIN_DIR, set by Rex terminals) back first on PATH after
# mise's hook prepended its tools; outside Rex nothing changes.
zsh_rex_bin_first() {
  emulate -L zsh
  [[ -n "${REX_BIN_DIR:-}" && "${path[1]:-}" != "$REX_BIN_DIR" ]] || return 0
  path=("$REX_BIN_DIR" "${(@)path:#$REX_BIN_DIR}")
  export PATH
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
# since no value of it turns the tool back on. It also turns on the charts mod
# (easel), which the settings baseline turns off: --settings outranks the user
# settings, but a --settings of your own (`claude-full --settings ...`) replaces
# this one, and easel stays off. Chrome follows Claude Code's own setting. Lanes
# set their own (lane start).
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
    ENABLE_CLAUDEAI_MCP_SERVERS=true command claude \
      --settings '{"enabledPlugins":{"cc-plugin-easel@builtin":true}}' "$@"
  )
}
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

# Corepack's pnpm/yarn shims ask [Y/n] before their first download on a TTY,
# which stalls a lane running in a PTY; the version still comes from
# packageManager.
export COREPACK_ENABLE_DOWNLOAD_PROMPT="${COREPACK_ENABLE_DOWNLOAD_PROMPT:-0}"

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
  zsh_env_restore_inherited_lead
  prefer_path "$HOME/.local/bin"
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

# After the path priorities, so the tools of the user's mise configuration come
# first; interactive TTY shells activate mise from .zshrc, after the plugins.
if ! [[ -o interactive && -t 0 && -t 1 && "${TERM:-}" != "dumb" ]]; then
  zsh_mise_activate
fi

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

# The retired delta component's lazygit overlay exported LG_CONFIG_FILE and
# recorded its value in ZSH_DELTA_LG_CONFIG_FILE. A shell that inherits them
# (from a process started before the sync) drops that value, never an
# LG_CONFIG_FILE set elsewhere (secrets.zsh's too: this runs after it).
if [[ -n "${ZSH_DELTA_LG_CONFIG_FILE:-}" ]]; then
  [[ "${LG_CONFIG_FILE-}" == "$ZSH_DELTA_LG_CONFIG_FILE" ]] && unset LG_CONFIG_FILE
  unset ZSH_DELTA_LG_CONFIG_FILE
fi
