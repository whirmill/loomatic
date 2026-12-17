# Ubuntu's /etc/zsh/zshrc runs its own compinit before ~/.zshrc unless this is set; ~/.zshrc runs the
# only one (one audited compinit per startup). Other systems ignore it.
skip_global_compinit=1

# A login shell's system profile may reorder the PATH it inherits (macOS's /etc/zprofile runs path_helper, which puts
# the system directories first), and this file runs before it: remember the inherited order (and Homebrew prefix,
# which `brew shellenv` resets) so env.zsh puts the entries the caller had ahead of the system directories (a lane's
# guard shims) back in front. Shell variables only: a child shell takes its own snapshot.
if [[ -o login ]]; then
  _loomatic_inherited_path=("${path[@]}")
  _loomatic_inherited_brew_prefix="${HOMEBREW_PREFIX:-}"
fi

[[ -r "$HOME/.cargo/env" ]] && . "$HOME/.cargo/env"

# Homebrew rustup ships correct per-tool proxies in its keg. Links left in
# ~/.cargo/bin may point at Homebrew's rustup wrapper script, which loses argv[0]
# so `cargo test` is parsed by rustup. Prefer the keg; keep ~/.cargo/bin after it
# for `cargo install` binaries.
for _rustup_prefix in ${HOMEBREW_PREFIX:-} /opt/homebrew /usr/local; do
  if [[ -d $_rustup_prefix/opt/rustup/bin ]]; then
    path=("$_rustup_prefix/opt/rustup/bin" "${(@)path:#$_rustup_prefix/opt/rustup/bin}")
    break
  fi
done
unset _rustup_prefix

# A remote command over SSH (`ssh host cmd`, a phone or desktop app probing for herdr or rex) runs `zsh -c` with
# sshd's system PATH and reads only this file, so the CLIs the bootstrap installs in ~/.local/bin would be missing.
# Only there (neither interactive nor login: env.zsh puts it just ahead of the system and Homebrew directories in
# those), and appended only when absent, so a shell that inherits it (a lane whose guard shims must stay first)
# keeps its order.
if [[ ! -o interactive && ! -o login ]] && (( ! ${path[(Ie)$HOME/.local/bin]} )); then
  path+=("$HOME/.local/bin")
fi

if [[ -n ${ZSH_EXECUTION_STRING:-} && ! -o interactive && ! -o login && ${LOOMATIC_ZSH_BASH_COMPAT:-1} != 0 &&
      -n "${CLAUDECODE:-}${CODEX_THREAD_ID:-}${ANTIGRAVITY_AGENT:-}${ANTIGRAVITY_CONVERSATION_ID:-}${LOOMATIC_LANE:-}" ]]; then
  setopt SH_WORD_SPLIT NO_NOMATCH
  typeset -g _loomatic_bash_compat=1
fi
