#!/usr/bin/env bash
# Refuse SSH auto-creation when no local record exists (upstream proxy mode creates VMs).
set -euo pipefail
s=$1
[[ "$s" =~ ^[a-zA-Z0-9][a-zA-Z0-9_-]*$ ]] || exit 1
python3 -I -c 'import json, sys; sys.exit(0 if sys.argv[1] in json.load(open(sys.argv[2])) else 1)' \
  "$s" "$HOME/.config/colab-cli/sessions.json" 2>/dev/null \
  || { echo 'colab-llm: no local session record; refusing SSH auto-creation' >&2; exit 1; }
export PATH="$HOME/.local/bin:$PATH"
# ssh -f detaches its master, but the already-started ProxyCommand can still
# inherit the launching job's terminal (its mux-job window). Keep its byte bridge
# alive when that window closes after the job;
# normal SSH pipe EOF still closes the upstream websocket and the process.
trap '' HUP
exec "${COLAB_BIN:-colab}" ssh --proxy-mode -s "$s" -i "$HOME/.local/state/colab-qwen/ssh/id_ed25519"
