# shellcheck shell=bash
# Sourced by the instance scripts. The kit runs its own supervisord: an instance created in SSH mode skips the
# image's entrypoint, so the image's supervisord is not running (seen on the first real run, 2026-10-27).
# `vast-llm up` also passes an onstart command that restarts this supervisord after a container restart.
SV_W=${VAST_LLM_WORKDIR:-/workspace/vast-llm}
SV_CONF=$SV_W/supervisord.conf
sv() { supervisorctl -c "$SV_CONF" "$@"; }
sv_up() {
  mkdir -p "$SV_W/supervisor" "$SV_W/logs"
  cat >"$SV_CONF" <<EOF
[unix_http_server]
file=$SV_W/supervisor.sock
[supervisord]
logfile=$SV_W/logs/supervisord.log
pidfile=$SV_W/supervisord.pid
[rpcinterface:supervisor]
supervisor.rpcinterface_factory = supervisor.rpcinterface:make_main_rpcinterface
[supervisorctl]
serverurl=unix://$SV_W/supervisor.sock
[include]
files = $SV_W/supervisor/*.conf
EOF
  sv pid >/dev/null 2>&1 || supervisord -c "$SV_CONF"
  local _
  for _ in 1 2 3 4 5 6 7 8 9 10; do
    sv pid >/dev/null 2>&1 && return 0
    sleep 1
  done
  echo 'supervisord did not start' >&2; return 1
}
