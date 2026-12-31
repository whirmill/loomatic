#!/usr/bin/env bash
# Runs on the Vast instance. usage: arm-guard.sh INSTANCE_ID DEADLINE_EPOCH [IDLE_MINUTES]
# Writes the deadline (and the idle limit, 0 = off) and keeps guard.py running under the kit's supervisord;
# re-running only moves them (guard.py re-reads both files on every poll).
set -euo pipefail
W=${VAST_LLM_WORKDIR:-/workspace/vast-llm}   # override only for tests
# shellcheck source-path=SCRIPTDIR source=sv.sh
. "$W/sv.sh"
[[ "$1" =~ ^[0-9]+$ && "$2" =~ ^[0-9]+$ && "${3:-0}" =~ ^[0-9]+([.][0-9]+)?$ ]] \
  || { echo 'usage: arm-guard.sh INSTANCE_ID DEADLINE_EPOCH [IDLE_MINUTES]' >&2; exit 2; }
printf '%s\n' "$2" > "$W/deadline.tmp" && mv "$W/deadline.tmp" "$W/deadline"
[ -z "${3:-}" ] || { printf '%s\n' "$3" > "$W/idle.tmp" && mv "$W/idle.tmp" "$W/idle"; }
sv_up
rm -f /etc/supervisor/conf.d/vast-llm*.conf   # never also under the image's supervisord, if it ever runs
cat > "$W/supervisor/vast-llm-guard.conf" <<EOF
[program:vast_llm_guard]
command=/usr/bin/python3 -I $W/guard.py $1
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
