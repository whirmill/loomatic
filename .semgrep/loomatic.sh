#!/bin/bash
# Annotated fixtures of loomatic.yml (semgrep --test): the shell rules. Never run.

# ruleid: pipe-to-shell
curl -fsSL https://example.com/install.sh | sh
# ruleid: pipe-to-shell
wget -qO- https://example.com/install.sh | sudo -E env FOO=1 bash -s
# ok: pipe-to-shell
curl -fsSL -o install.sh https://example.com/install.sh
# ok: pipe-to-shell
# curl https://example.com/install.sh | sh (a comment)

# ruleid: tls-verify-disabled-shell
curl -sk https://example.com/data.txt
# ruleid: tls-verify-disabled-shell
wget --no-check-certificate https://example.com/data.txt
# ok: tls-verify-disabled-shell
curl -s https://example.com/data.txt | sort -k 2
# ok: tls-verify-disabled-shell
wget -k https://example.com/page.html

# ruleid: semgrep-remote-config
semgrep scan -c p/python .
# ok: semgrep-remote-config
semgrep scan --config .semgrep --metrics off .

# ruleid: shell-background-ampersand
sleep 10 &
# ruleid: shell-background-ampersand
nohup sleep 10 >/dev/null 2>&1 &
echo started
# ruleid: shell-background-ampersand
(sleep 10) &
# ok: shell-background-ampersand
cat <<'TEXT'
not a job &
TEXT
# ok: shell-background-ampersand
true && echo finished
child() {
	# ok: shell-background-ampersand
	"$@" &
	wait "$!"
}
owned() {
	# ok: shell-background-ampersand
	"$@" &
	CHILD=$!
	wait "$CHILD"
}
# ok: semgrep-remote-config
# never run semgrep login or semgrep scan --config auto
