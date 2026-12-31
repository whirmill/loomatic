#!/usr/bin/env bash
# Runs on the azure-llm VM. usage: arm-guard-azure.sh RESOURCE_GROUP_ID VM_NAME DEADLINE_EPOCH [IDLE_MINUTES]
# Like vast-llm's arm-guard.sh: writes the deadline (and the idle limit, 0 = off) and keeps azure_guard.py running
# under the kit's supervisord as the program probe.sh reports (vast_llm_guard); re-running only moves them.
set -euo pipefail
W=${VAST_LLM_WORKDIR:-/workspace/vast-llm}   # override only for tests
# shellcheck source=/dev/null
. "$W/sv.sh"
[[ "${1:-}" =~ ^/subscriptions/[0-9a-fA-F-]{36}/resourceGroups/[-A-Za-z0-9_.()]{1,90}$ && "${2:-}" =~ ^[a-zA-Z0-9-]{1,64}$
   && "${3:-}" =~ ^[0-9]+$ && "${4:-0}" =~ ^[0-9]+([.][0-9]+)?$ ]] \
  || { echo 'usage: arm-guard-azure.sh RESOURCE_GROUP_ID VM_NAME DEADLINE_EPOCH [IDLE_MINUTES]' >&2; exit 2; }
printf '%s\n' "$3" > "$W/deadline.tmp" && mv "$W/deadline.tmp" "$W/deadline"
[ -z "${4:-}" ] || { printf '%s\n' "$4" > "$W/idle.tmp" && mv "$W/idle.tmp" "$W/idle"; }
sv_up
# A 10 s poll: Azure announces a spot eviction about 30 s before it deletes the VM.
cat > "$W/supervisor/vast-llm-guard.conf" <<EOF
[program:vast_llm_guard]
command=/usr/bin/python3 -I $W/azure_guard.py $1 $2
environment=VAST_LLM_GUARD_POLL="10"
autostart=true
autorestart=unexpected
startsecs=0
stdout_logfile=$W/logs/guard.log
stderr_logfile=$W/logs/guard.log
EOF
sv reread >/dev/null
sv update >/dev/null
grep -q RUNNING <<< "$(sv status vast_llm_guard)" || sv start vast_llm_guard
sv status vast_llm_guard
