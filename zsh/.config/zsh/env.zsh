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
# shells run this from .zshrc, after zsh-nvm, and first put nvm's default Node
# on PATH; the others run it here. Both re-run it on every `cd`, and leaving a
# project takes its Node off PATH again (TTY shells: back to nvm's default).
# Versions and aliases resolve in zsh (zsh_nvm_resolve_bin), so neither
# startup nor `cd` runs nvm.sh's `nvm use`; a spec this cannot resolve asks
# `nvm version`. A .nvmrc version nvm does not have is installed (`nvm install`,
# nvm.sh sourced on demand) in the user's interactive TTY shells only, never in
# an agent's or a lane's shell, nor for engines.node; LOOMATIC_NVM_AUTO_INSTALL=0
# turns that off. Anywhere else, or when the install fails (once per spec and
# shell), PATH stays unchanged. With NVM_AUTO_USE=true in the environment
# zsh-nvm handles .nvmrc in TTY shells instead (it also offers `nvm install`).

# Sets REPLY to the first line of file $1 that is not empty once `#` comments,
# CRs and surrounding whitespace are gone, as nvm reads alias files and .nvmrc.
zsh_nvm_read_spec() {
  emulate -L zsh
  local line
  REPLY=
  [[ -f "$1" && -r "$1" ]] || return 1
  while IFS= read -r line || [[ -n "$line" ]]; do
    line="${${line%%\#*}//$'\r'/}"
    line="${line#"${line%%[![:space:]]*}"}"
    line="${line%"${line##*[![:space:]]}"}"
    [[ -n "$line" ]] && { REPLY="$line"; return 0 }
  done < "$1"
  return 1
}

# Resolves an nvm version spec ($1, default `default`) as `nvm version` does,
# without nvm.sh or a subshell, and sets REPLY to that installed Node's bin
# directory. Follows aliases in $NVM_DIR/alias (chains, `lts/*`, `lts/-N`;
# a cycle, a path leaving alias/ or an uppercase LTS name fails, as in nvm),
# `node`/`stable` (the newest v1+), and full or partial versions (`24`, `24.2`
# match whole numbers; the newest installed one with an executable node wins).
# Returns 2 for `system`, 1 for anything else it cannot resolve (iojs and
# nvm's legacy layout are out of scope: callers may ask nvm.sh).
zsh_nvm_resolve_bin() {
  emulate -L zsh
  local nvm_dir="${${NVM_DIR:-$HOME/.nvm}%/}" spec="${1:-default}" dir part
  local -a seen want got best lts
  local -i n
  while :; do
    case "$spec" in
      (system) REPLY=; return 2 ;;
      (/*|..|../*|*/..|*/../*) REPLY=; return 1 ;;
      (lts/-<1->)
        lts=("$nvm_dir"/alias/lts/*(N:t))
        n="${spec#lts/-}"
        (( n < ${#lts} )) && [[ "${lts[-n-1]}" != '*' ]] || { REPLY=; return 1 }
        spec="lts/${lts[-n-1]}"
        ;;
    esac
    [[ "$spec" == lts/* && "$spec" == *[[:upper:]]* ]] && { REPLY=; return 1 }
    [[ -f "$nvm_dir/alias/$spec" ]] || break
    (( ${seen[(Ie)$spec]} )) && { REPLY=; return 1 }
    seen+=("$spec")
    zsh_nvm_read_spec "$nvm_dir/alias/$spec" || return 1
    spec="$REPLY"
  done
  REPLY=
  if [[ "$spec" != (node|stable) ]]; then
    want=("${(@s:.:)${spec#v}}")
    (( ${#want} <= 3 )) || return 1
    for part in "${want[@]}"; do
      [[ "$part" == <-> ]] || return 1
    done
  fi
  for dir in "$nvm_dir"/versions/node/v*(N-/); do
    got=("${(@s:.:)${${dir:t}#v}}")
    (( ${#got} == 3 )) && [[ "${got[1]}" == <-> && "${got[2]}" == <-> && "${got[3]}" == <-> ]] || continue
    if (( ${#want} )); then
      (( got[1] == want[1] && (${#want} < 2 || got[2] == want[2]) && (${#want} < 3 || got[3] == want[3]) )) || continue
    else
      (( got[1] >= 1 )) || continue
    fi
    [[ -x "$dir/bin/node" ]] || continue
    if (( ${#best} )); then
      (( got[1] > best[1] || (got[1] == best[1] && (got[2] > best[2] || (got[2] == best[2] && got[3] > best[3]))) )) \
        || continue
    fi
    best=("${got[@]}")
    REPLY="$dir/bin"
  done
  [[ -n "$REPLY" ]]
}

# Puts nvm Node bin directory $1 first on PATH in place of any other nvm Node
# and exports NVM_BIN/NVM_INC, as `nvm use` does; with no $1 it takes nvm's Node
# off PATH and unsets them, as `nvm deactivate` does. Rex's CLI and a lane's
# guard shims stay in front of it.
zsh_nvm_apply_bin() {
  emulate -L zsh
  local nvm_dir="${${NVM_DIR:-$HOME/.nvm}%/}" bin="${1:-}"
  path=(${bin:+"$bin"} "${(@)path:#${nvm_dir}(|/)/versions/node/*/bin}")
  if [[ -n "$bin" ]]; then
    export NVM_BIN="$bin" NVM_INC="${bin:h}/include/node"
  else
    unset NVM_BIN NVM_INC
  fi
  [[ -n "${REX_BIN_DIR:-}" ]] && path=("$REX_BIN_DIR" "${(@)path:#$REX_BIN_DIR}")
  (( ${+functions[zsh_lane_shims_first]} )) && zsh_lane_shims_first
  export PATH
  rehash
}

# TTY shells: nvm's default Node on PATH (NVM_NO_USE spares zsh-nvm's slow
# `nvm use default`), unless an nvm Node is already active: inherited from the
# parent shell or chosen with `nvm use`. `system` or an unresolvable default
# leave PATH unchanged.
zsh_nvm_default_node() {
  emulate -L zsh
  local nvm_dir="${${NVM_DIR:-$HOME/.nvm}%/}"
  [[ "${commands[node]:-}" == ${nvm_dir}(|/)/versions/node/*/bin/node ]] && return 0
  zsh_nvm_resolve_bin default && zsh_nvm_apply_bin "$REPLY"
  return 0
}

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
  if file="$(find_up_file .nvmrc 2>/dev/null)" && zsh_nvm_read_spec "$file"; then
    print -r -- "$file:$REPLY"
    return 0
  fi
  file="$(find_up_file package.json 2>/dev/null)" || return 1
  text="$(<"$file")" 2>/dev/null || return 1
  [[ "$text" =~ '"engines"[[:space:]]*:[[:space:]]*\{[^}]*"node"[[:space:]]*:[[:space:]]*"([^"]+)"' ]] || return 1
  requested="$(zsh_engines_node_to_nvm "${match[1]}")" || return 1
  print -r -- "$file:$requested"
}

# Sets REPLY to the bin directory of the installed nvm Node for spec $1: in zsh
# first, else (sourcing nvm.sh without `nvm use` if needed) by `nvm version`.
# Returns 2 for `system`, 1 when nvm has no such Node (or nvm.sh cannot load).
zsh_nvm_find_bin() {
  emulate -L zsh
  local resolved nvm_dir="${${NVM_DIR:-$HOME/.nvm}%/}"
  zsh_nvm_resolve_bin "$1" && return 0
  (( $? == 2 )) && return 2
  if ! typeset -f nvm >/dev/null 2>&1; then
    source "${NVM_DIR}/nvm.sh" --no-use >/dev/null 2>&1 || return 1
  fi
  REPLY=
  resolved="$(nvm version "$1" 2>/dev/null)" || return 1
  [[ "$resolved" == v* && -x "${nvm_dir}/versions/node/${resolved}/bin/node" ]] || return 1
  REPLY="${nvm_dir}/versions/node/${resolved}/bin"
}

# Whether this shell may `nvm install` a missing .nvmrc version: the user's
# interactive TTY shells (ZSH_HAS_TTY, from .zshrc) only, never an agent's
# (CLAUDECODE, CODEX_THREAD_ID, ANTIGRAVITY_*) or a lane's (LOOMATIC_LANE,
# LOOMATIC_LANE_SHIMS); LOOMATIC_NVM_AUTO_INSTALL=0 turns it off.
zsh_nvm_auto_install_allowed() {
  emulate -L zsh
  local name
  (( ${ZSH_HAS_TTY:-0} )) && [[ -o interactive && "${LOOMATIC_NVM_AUTO_INSTALL:-1}" != 0 ]] || return 1
  [[ -z "${LOOMATIC_LANE:-}${LOOMATIC_LANE_SHIMS:-}${CLAUDECODE:-}${CODEX_THREAD_ID:-}" ]] || return 1
  for name in ${(k)parameters[(I)ANTIGRAVITY_*]}; do
    [[ -n "${(P)name}" ]] && return 1
  done
  return 0
}

# Installs nvm spec $1 with `nvm install` (its messages shown), at most once per
# spec in this shell: a failed (or offline) install is not retried on the next
# prompt or `cd`. Whatever `nvm install` changes in PATH, NVM_BIN, NVM_INC or
# MANPATH is put back; the caller selects the new Node itself.
zsh_nvm_auto_install() {
  emulate -L zsh
  typeset -ga _zsh_nvm_install_tried
  (( ${_zsh_nvm_install_tried[(Ie)$1]} )) && return 1
  _zsh_nvm_install_tried+=("$1")
  if ! typeset -f nvm >/dev/null 2>&1; then
    source "${NVM_DIR}/nvm.sh" --no-use >/dev/null 2>&1 || return 1
  fi
  local saved_path="$PATH" name value
  local -i rc
  local -a saved
  for name in NVM_BIN NVM_INC MANPATH; do
    (( ${+parameters[$name]} )) && saved+=("$name" "${(P)name}")
  done
  nvm install "$1"
  rc=$?
  export PATH="$saved_path"
  unset NVM_BIN NVM_INC MANPATH
  for name value in "${saved[@]}"; do
    export "$name=$value"
  done
  rehash
  return rc
}

# Puts the nvm Node for $1 ("<file>:<spec>") first on PATH, replacing any other
# nvm Node there, as `nvm use` would. Resolves in zsh first; only a spec that
# fails there sources nvm.sh for `nvm version`; a .nvmrc version nvm lacks is
# installed where zsh_nvm_auto_install_allowed. Remembers the choice in the
# environment so child shells of the same project skip resolving it again.
zsh_project_node_select() {
  emulate -L zsh
  local key="$1" requested="${1##*:}" bin
  if [[ "${ZSH_PROJECT_NODE_KEY:-}" == "$key" && -n "${ZSH_PROJECT_NODE_BIN:-}" \
        && "${commands[node]:-}" == "$ZSH_PROJECT_NODE_BIN/node" ]]; then
    return 0
  fi
  if zsh_nvm_find_bin "$requested"; then
    bin="$REPLY"
  else
    (( $? == 2 )) && return 0  # `system`: nothing to select
    [[ "${key%:*}" == */.nvmrc ]] && zsh_nvm_auto_install_allowed || return 0
    zsh_nvm_auto_install "$requested" && zsh_nvm_find_bin "$requested" || return 0
    bin="$REPLY"
  fi
  zsh_nvm_apply_bin "$bin"
  export ZSH_PROJECT_NODE_KEY="$key" ZSH_PROJECT_NODE_BIN="$bin"
}

# Leaving a project: if its Node is still the one on PATH (not one picked since
# with `nvm use`), takes it off; TTY shells go back to nvm's default, read
# afresh (or none for `system`), the others to no nvm Node, as they started.
zsh_project_node_leave() {
  emulate -L zsh
  if [[ -n "${ZSH_PROJECT_NODE_BIN:-}" && "${commands[node]:-}" == "$ZSH_PROJECT_NODE_BIN/node" ]]; then
    if (( ${ZSH_HAS_TTY:-0} )) && zsh_nvm_resolve_bin default; then
      zsh_nvm_apply_bin "$REPLY"
    else
      zsh_nvm_apply_bin
    fi
  fi
  unset ZSH_PROJECT_NODE_KEY ZSH_PROJECT_NODE_BIN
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
    # With NVM_AUTO_USE=true zsh-nvm's auto-use (TTY shells) already switched to the .nvmrc version.
    if [[ "${spec%:*}" != */.nvmrc || "${NVM_AUTO_USE:-}" != true ]] \
        || ! typeset -f _zsh_nvm_auto_use >/dev/null 2>&1; then
      zsh_project_node_select "$spec"
    fi
  else
    zsh_project_node_leave
  fi
  zsh_project_package_manager
  return 0
}

zsh_project_node_hook() {
  emulate -L zsh
  typeset -ga chpwd_functions
  (( ${chpwd_functions[(Ie)zsh_project_node]} )) || chpwd_functions+=(zsh_project_node)
  # TTY shells (ZSH_HAS_TTY, from .zshrc) start on nvm's default Node; a project's replaces it.
  if (( ${ZSH_HAS_TTY:-0} )) && [[ -r "${NVM_DIR:-}/nvm.sh" ]]; then
    zsh_nvm_default_node
  fi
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

# zsh-nvm (TTY shells) loads nvm.sh without its `nvm use default` and without
# .nvmrc auto-use, which cost about 1-2 s per shell: zsh_project_node_hook puts
# the default and the project's Node on PATH instead. A value set before this
# keeps winning: NVM_NO_USE=false or NVM_AUTO_USE=true restore zsh-nvm's own.
export NVM_NO_USE="${NVM_NO_USE:-true}"
export NVM_AUTO_USE="${NVM_AUTO_USE:-false}"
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
# after every other PATH change (secrets.zsh's too), once. Outside a lane
# nothing changes. .zshrc calls this again at its end.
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

# The retired delta component's lazygit overlay exported LG_CONFIG_FILE and
# recorded its value in ZSH_DELTA_LG_CONFIG_FILE. A shell that inherits them
# (from a process started before the sync) drops that value, never an
# LG_CONFIG_FILE set elsewhere (secrets.zsh's too: this runs after it).
if [[ -n "${ZSH_DELTA_LG_CONFIG_FILE:-}" ]]; then
  [[ "${LG_CONFIG_FILE-}" == "$ZSH_DELTA_LG_CONFIG_FILE" ]] && unset LG_CONFIG_FILE
  unset ZSH_DELTA_LG_CONFIG_FILE
fi
