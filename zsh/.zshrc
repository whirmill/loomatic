if (( ${+_loomatic_bash_compat} )); then unsetopt SH_WORD_SPLIT; setopt NOMATCH; fi

# Only load prompt integrations when zsh is attached to a real terminal.
typeset -gi ZSH_HAS_TTY=0
if [[ -o interactive && -t 0 && -t 1 && "${TERM:-}" != "dumb" ]]; then
  ZSH_HAS_TTY=1
fi

# direnv (a default dependency): an allowed .envrc loads on cd into its directory
# and unloads on leaving, in the user's interactive TTY shells only. Never in an
# agent's or a lane's shell (their markers: LOOMATIC_LANE, LOOMATIC_LANE_SHIMS),
# so no .envrc loads implicitly there.
# The first export runs before the instant prompt, the hook after the prompt
# setup, as Powerlevel10k documents, so a tab opened in such a directory prints
# direnv's lines before the prompt rather than during it.
typeset -gi ZSH_DIRENV_HOOK=0
if (( ZSH_HAS_TTY )) && (( ${+commands[direnv]} )) \
  && [[ -z "${LOOMATIC_LANE:-}${LOOMATIC_LANE_SHIMS:-}${CLAUDECODE:-}${CODEX_THREAD_ID:-}${ANTIGRAVITY_AGENT:-}${ANTIGRAVITY_CONVERSATION_ID:-}" ]]; then
  ZSH_DIRENV_HOOK=1
  emulate zsh -c "$(command direnv export zsh)"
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

# Root agy sessions skip permission prompts like lanes (mux_lane ACCESS) and Claude roots (managed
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

if (( ZSH_HAS_TTY )) && [[ -r "$HOME/.antigen/antigen.zsh" ]]; then
  source "$HOME/.antigen/antigen.zsh"
elif (( ZSH_HAS_TTY )) && [[ -r /opt/homebrew/share/antigen/antigen.zsh ]]; then
  source /opt/homebrew/share/antigen/antigen.zsh
elif (( ZSH_HAS_TTY )) && [[ -r /home/linuxbrew/.linuxbrew/share/antigen/antigen.zsh ]]; then
  source /home/linuxbrew/.linuxbrew/share/antigen/antigen.zsh
fi

if (( ZSH_HAS_TTY )) && typeset -f antigen >/dev/null 2>&1; then
  # Load the oh-my-zsh's library.
  antigen use oh-my-zsh
  # Bundles from the default repo (robbyrussell's oh-my-zsh).
  antigen bundle git
  antigen bundle pip
  antigen bundle command-not-found
  antigen bundle wd
  # Syntax highlighting bundle.
  antigen bundle zsh-users/zsh-syntax-highlighting
  # Autocompletion
  antigen bundle zsh-users/zsh-completions
  # Load the theme.
  antigen theme romkatv/powerlevel10k

  # nvm plugin
  antigen bundle lukechilds/zsh-nvm

  # Tell antigen that you're done.
  antigen apply
fi

# Plugins such as zsh-nvm can mutate PATH; reapply only path priorities.
if typeset -f zsh_env_reapply_paths >/dev/null 2>&1; then
  zsh_env_reapply_paths
fi

# nvm's default Node, then the per-project Node and corepack shim (env.zsh),
# after zsh-nvm (loaded with NVM_NO_USE, so it put no Node on PATH) and its
# chpwd hook; shells without a TTY already hooked it from env.zsh.
if (( ZSH_HAS_TTY )) && typeset -f zsh_project_node_hook >/dev/null 2>&1; then
  zsh_project_node_hook
fi

# Fresh default branch in the background (env.zsh), TTY shells only.
if (( ZSH_HAS_TTY )) && typeset -f zsh_ff_default_hook >/dev/null 2>&1; then
  zsh_ff_default_hook
fi

# [[ ! -f ~/.p10k.zsh ]] || source ~/.p10k.zsh

# SDKMAN, lazily: installed candidates (their current/bin on PATH, their
# <CANDIDATE>_HOME exported, as sdkman-init.sh does) cost no subshell here; the
# first `sdk` call sources sdkman-init.sh under stock zsh options and runs.
export SDKMAN_DIR="$HOME/.sdkman"
if [[ -d "$SDKMAN_DIR/candidates" ]]; then
  () {
    emulate -L zsh
    local bin name
    for bin in "$SDKMAN_DIR"/candidates/*/current/bin(N-/); do
      name="${${bin:h:h}:t}"
      if [[ "$name" != *[^[:alnum:]_]* ]]; then
        export "${(U)name}_HOME"="${bin:h}"
      fi
      (( ${path[(Ie)$bin]} )) || path=("$bin" $path)
    done
  }
fi
if [[ -s "$SDKMAN_DIR/bin/sdkman-init.sh" ]]; then
  sdk() {
    emulate -L zsh
    unfunction sdk
    source "$SDKMAN_DIR/bin/sdkman-init.sh" && sdk "$@"
  }
fi

# Initialize completions once, after plugins have had a chance to extend fpath,
# with the normal audit (never -C). Antigen's cache defers its own compinit to
# the first prompt (the `_antigen_compinit` precmd hook) and stubs `compdef`
# until then: run that one now instead of a second, so the hook is dropped and
# later compdef calls (Worktrunk below) register.
autoload -Uz compinit
if (( ${+functions[_antigen_compinit]} )); then
  _antigen_compinit
else
  compinit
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

# A delegated lane's exec-time guard shims (env.zsh) go first, after all of the above.
if typeset -f zsh_lane_shims_first >/dev/null 2>&1; then zsh_lane_shims_first; fi

if (( ${+_loomatic_bash_compat} )); then setopt SH_WORD_SPLIT NO_NOMATCH; fi
