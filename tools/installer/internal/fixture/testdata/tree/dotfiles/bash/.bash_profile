# shellcheck shell=bash
# ~/.bash_profile, managed by Loomatic (the bash-login component, which the access-only profile selects): a host
# without root cannot make zsh its login shell (chsh needs zsh in /etc/shells), so a login bash starts it.
# A login bash reads this file instead of ~/.profile, so it reads ~/.profile first; machine-local login lines go
# there (a sync replaces this file and keeps the previous one in its backup).
if [ -f "$HOME/.profile" ]; then
	# shellcheck source=/dev/null
	. "$HOME/.profile"
fi
# Interactive login shells only: `ssh HOST COMMAND` and servers started over SSH stay bash. The zsh-bin copy in
# ~/.local/bin first, else the zsh file on PATH (type -P: never a function or alias ~/.profile defined), each an
# executable regular file; one that fails to start leaves bash as it is. `ssh -t HOST bash --noprofile` skips this file.
case $- in
*i*)
	for loomatic_zsh in "$HOME/.local/bin/zsh" "$(type -P zsh)"; do
		if [ -n "$loomatic_zsh" ] && [ -f "$loomatic_zsh" ] && [ -x "$loomatic_zsh" ] && "$loomatic_zsh" -fc 'exit 0' >/dev/null 2>&1; then
			export SHELL="$loomatic_zsh"
			exec "$loomatic_zsh" -l
		fi
	done
	unset loomatic_zsh
	;;
esac
