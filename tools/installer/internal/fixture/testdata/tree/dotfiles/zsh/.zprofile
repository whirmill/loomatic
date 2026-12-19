if [[ -x /opt/homebrew/bin/brew ]]; then
  eval "$(/opt/homebrew/bin/brew shellenv)"
elif [[ -x /home/linuxbrew/.linuxbrew/bin/brew ]]; then
  eval "$(/home/linuxbrew/.linuxbrew/bin/brew shellenv)"
fi

[[ -r "$HOME/.config/zsh/env.zsh" ]] && source "$HOME/.config/zsh/env.zsh"

if [[ -n ${ZSH_EXECUTION_STRING:-} && ! -o interactive && ${LOOMATIC_ZSH_BASH_COMPAT:-1} != 0 &&
      -n "${CLAUDECODE:-}${CODEX_THREAD_ID:-}${ANTIGRAVITY_AGENT:-}${ANTIGRAVITY_CONVERSATION_ID:-}${LOOMATIC_LANE:-}" ]]; then
  setopt SH_WORD_SPLIT NO_NOMATCH
  typeset -g _loomatic_bash_compat=1
fi
