#!/usr/bin/env bash
# Refuse SSH auto-creation when no local record exists (upstream proxy mode creates VMs).
set -euo pipefail
s=$1
[[ "$s" =~ ^[a-zA-Z0-9][a-zA-Z0-9_-]*$ ]] || exit 1
export PATH="$HOME/.local/bin${PATH:+:$PATH}"
command -v loomgpu >/dev/null 2>&1 ||
  {
    echo 'colab-llm: loomgpu is missing, so the local session record cannot be checked; refusing SSH' >&2; exit 1
  }
loomgpu helper session-known "$s" "$HOME/.config/colab-cli/sessions.json" 2>/dev/null ||
  {
    echo 'colab-llm: no local session record; refusing SSH auto-creation' >&2; exit 1
  }
# ssh -f detaches its master, but the already-started ProxyCommand can still
# inherit the launching job's terminal (its loomux-job window). Keep its byte bridge
# alive when that window closes after the job;
# normal SSH pipe EOF still closes the upstream websocket and the process.
trap '' HUP
exec "${COLAB_BIN:-colab}" ssh --proxy-mode -s "$s" -i "$HOME/.local/state/colab-llm/ssh/id_ed25519"
