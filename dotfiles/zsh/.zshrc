if (( ${+_loomatic_bash_compat} )); then unsetopt SH_WORD_SPLIT; setopt NOMATCH; fi

# Only load prompt integrations when zsh is attached to a real terminal.
typeset -gi ZSH_HAS_TTY=0
if [[ -o interactive && -t 0 && -t 1 && "${TERM:-}" != "dumb" ]]; then
  ZSH_HAS_TTY=1
fi

# direnv (a default dependency): an allowed .envrc loads on cd into its directory
# and unloads on leaving, in the user's interactive TTY shells only. Never in an
# agent's or a lane's shell (their markers: LOOMATIC_LANE),
# so no .envrc loads implicitly there.
# The first export runs before the instant prompt, the hook after the prompt
# setup, as Powerlevel10k documents, so a tab opened in such a directory prints
# direnv's lines before the prompt rather than during it.
typeset -gi ZSH_DIRENV_HOOK=0
if (( ZSH_HAS_TTY )) && (( ${+commands[direnv]} )) \
  && [[ -z "${LOOMATIC_LANE:-}${CLAUDECODE:-}${CODEX_THREAD_ID:-}${ANTIGRAVITY_AGENT:-}${ANTIGRAVITY_CONVERSATION_ID:-}" ]]; then
  ZSH_DIRENV_HOOK=1
  emulate zsh -c "$(command direnv export zsh)"
fi

# The instant prompt draws ~/.p10k.zsh's hex colours before that file loads zsh/nearcolor, so without truecolor load
# it here. Not for the xterm-256color that env.zsh, below, declares truecolor: the module would stay loaded.
if (( ZSH_HAS_TTY )) && [[ "${COLORTERM:-}" != (24bit|truecolor) && ( -n "${COLORTERM:-}" || "${TERM:-}" != xterm-256color ) ]]; then
  zmodload zsh/nearcolor 2>/dev/null
fi

# Enable Powerlevel10k instant prompt. Should stay close to the top of ~/.zshrc.
# Initialization code that may require console input (password prompts, [y/n]
# confirmations, etc.) must go above this block; everything else may go below.
if (( ZSH_HAS_TTY )) && [[ -r "${XDG_CACHE_HOME:-$HOME/.cache}/p10k-instant-prompt-${(%):-%n}.zsh" ]]; then
  source "${XDG_CACHE_HOME:-$HOME/.cache}/p10k-instant-prompt-${(%):-%n}.zsh"
fi

# A login shell already loaded this through .zprofile in this same process.
if [[ -z "${ZSH_ENV_SOURCED_THIS_SHELL:-}" && -r "$HOME/.config/zsh/env.zsh" ]]; then
  source "$HOME/.config/zsh/env.zsh"
fi

# Use powerline
USE_POWERLINE="true"

if ! command -v bat >/dev/null 2>&1 && command -v batcat >/dev/null 2>&1; then
  alias bat='batcat'
fi

# Root agy sessions skip permission prompts like lanes (lane's Access) and Claude roots (managed
# defaultMode bypassPermissions): agy has no setting for it, only --dangerously-skip-permissions, which still
# blocks agy's system command denylist. Interactive shells only; never inside a lane (it passes its own flags);
# LOOMATIC_AGY_PROMPTS=1 keeps the prompts; `command agy` bypasses this function.
if [[ -o interactive ]]; then
  agy() {
    if [[ -n "${LOOMATIC_LANE:-}" || "${LOOMATIC_AGY_PROMPTS:-}" == 1 ]] \
      || (( ${@[(Ie)--dangerously-skip-permissions]} )); then
      command agy "$@"
    else
      command agy --dangerously-skip-permissions "$@"
    fi
  }
fi

if ! command -v fd >/dev/null 2>&1 && command -v fdfind >/dev/null 2>&1; then
  alias fd='fdfind'
fi

nvimide() {
  nvim --cmd 'let g:loomatic_ide = 1' "$@"
}
alias nvim-ide=nvimide

# Plugins through antidote (docs/bootstrap.md, antidote), TTY shells only: ~/.zsh_plugins.txt lists them in load
# order, and `antidote load` sources its static bundle ~/.zsh_plugins.zsh, rebuilt when the list is newer. antidote is
# mise's install, linked at ~/.local/share/antidote by the installer (full profiles), else the pinned checkout
# ~/.antidote (access-only, or a machine not yet installed); never through mise at startup.
if (( ZSH_HAS_TTY )) && [[ -r "$HOME/.zsh_plugins.txt" ]]; then
  if [[ -r "$HOME/.local/share/antidote/antidote.zsh" ]]; then
    source "$HOME/.local/share/antidote/antidote.zsh"
  elif [[ -r "$HOME/.antidote/antidote.zsh" ]]; then
    source "$HOME/.antidote/antidote.zsh"
  fi
fi
if (( ZSH_HAS_TTY )) && (( ${+functions[antidote]} )); then
  # The oh-my-zsh library and plugins read these (antigen's `use oh-my-zsh` set them the same way): the oh-my-zsh
  # clone in antidote's home and its cache directory. `antidote home` runs in this shell and sets REPLY.
  antidote home >/dev/null
  ZSH="$REPLY/github.com/ohmyzsh/ohmyzsh"
  ZSH_CACHE_DIR="$ZSH/cache/"
  # compinit's audit refuses group- or other-writable directories, which antidote would clone under a umask of 002:
  # its commands that write (`antidote load` rebuilds through `antidote bundle`; install, update) run in a subshell
  # without those bits, and so is its home made, which load would make in this shell. The session's umask stays, and
  # a start with nothing to clone forks nothing. ~/.zshrc sourced again wraps a freshly sourced antidote again, and
  # leaves one still wrapped as it is: copied onto _loomatic_antidote, the wrapper would call itself forever.
  [[ -d "$REPLY" ]] || (umask go-w; command mkdir -p -- "$REPLY")
  if [[ "${functions[antidote]}" != *_loomatic_antidote* ]] && functions -c antidote _loomatic_antidote; then
    antidote() {
      case "${1:-}" in
        load | home | init | path | list | help | -* | "") _loomatic_antidote "$@" ;;
        *) (umask go-w; _loomatic_antidote "$@") ;;
      esac
    }
  fi
  # Plugins call compdef before the one compinit below: queue each call, replayed after it.
  typeset -ga _loomatic_compdefs=()
  compdef() { _loomatic_compdefs+=("${(j: :)${(q)@}}"); }
  antidote load "$HOME/.zsh_plugins.txt"
fi

# Plugins can mutate PATH; reapply only path priorities.
if typeset -f zsh_env_reapply_paths >/dev/null 2>&1; then
  zsh_env_reapply_paths
fi

# mise activation (env.zsh), after the plugins and the path priorities; shells
# without a TTY already activated it from env.zsh.
if (( ZSH_HAS_TTY )) && typeset -f zsh_mise_activate >/dev/null 2>&1; then
  zsh_mise_activate
fi

# Fresh default branch in the background (env.zsh), TTY shells only.
if (( ZSH_HAS_TTY )) && typeset -f zsh_ff_default_hook >/dev/null 2>&1; then
  zsh_ff_default_hook
fi

# [[ ! -f ~/.p10k.zsh ]] || source ~/.p10k.zsh

# Initialize completions once, after plugins have had a chance to extend fpath,
# with the normal audit (never -C), then replay the compdef calls the plugins
# queued while they loaded (later compdef calls, Worktrunk below, register directly).
autoload -Uz compinit
if (( ${+_loomatic_compdefs} )); then
  unfunction compdef 2>/dev/null
fi
compinit
if (( ${+_loomatic_compdefs} )); then
  if (( ${+functions[compdef]} )); then
    for _loomatic_compdef in "${_loomatic_compdefs[@]}"; do
      eval "compdef $_loomatic_compdef"
    done
  fi
  unset _loomatic_compdef _loomatic_compdefs
fi

# To customize prompt, run `p10k configure` or edit ~/.p10k.zsh.
if (( ZSH_HAS_TTY )) && [[ -f ~/.p10k.zsh ]]; then
  source ~/.p10k.zsh
fi

# Worktrunk shell integration (lets `wt switch` change directory).
if command -v wt >/dev/null 2>&1; then eval "$(command wt config shell init zsh)"; fi

# direnv's prompt and cd hook (the early export is above the instant prompt).
if (( ZSH_DIRENV_HOOK )); then
  emulate zsh -c "$(command direnv hook zsh)"
fi

# Rex terminals put the CLI that matches their server ($REX_BIN_DIR) first on
# PATH before this file runs; put it back in front of anything prepended since
# (docs/rex.md). Outside Rex the variable is unset and nothing changes.
if [[ -n "${REX_BIN_DIR:-}" ]]; then
  path=("$REX_BIN_DIR" "${(@)path:#$REX_BIN_DIR}")
fi

if (( ${+_loomatic_bash_compat} )); then setopt SH_WORD_SPLIT NO_NOMATCH; fi
