# shellcheck shell=bash
# The GPU kits' shared flow (the generic layer, tools/gpu/lib), sourced by every launcher: logging and formatting
# (colab-llm uses those), state, the billing guards (confirmation, deadline), then for the kits that rent a machine
# (vast-llm, azure-llm) the steps after it answers over SSH (push the instance scripts, wait for build + download,
# start and wait for the server, tunnel).
# The launcher defines first: KIT (its name, also the SSH host alias), KIT_ENV (its environment prefix, e.g.
# VAST_LLM), STATE, SSHCFG, W, POLL, PORT, RETRY_HINT, REMOTE_FILES (the instance scripts to push), and the functions
# ssh_, scp_, kit_manifest (the download manifest on stdout), runtime_label and lost_check PROBE (stop when
# the machine is gone).
kenv() {
  local name="${KIT_ENV}_$1"
  echo "${!name:-$2}"
} # kenv NAME DEFAULT: $<KIT_ENV>_NAME or DEFAULT
say() { if [ -n "${T0:-}" ]; then printf '[%s %d:%02d] %s\n' "$KIT" $(((SECONDS - T0) / 60)) $(((SECONDS - T0) % 60)) "$*"; else echo "[$KIT] $*"; fi; }
die() {
  say "$*" >&2; exit 1
}

# The kit's Go commands run by name from ~/.local/bin, where the bootstrap installs them, whatever the caller's PATH
# (cron, launchd, `ssh host ~/.local/bin/vast-llm down`): appended when absent, so a PATH that names them earlier keeps
# its order (an empty or unset PATH gets it alone, never an empty entry: the current directory). need_commands NAME...:
# every one resolves, else the launcher stops before it does anything; each launcher names, per subcommand, exactly
# the commands that subcommand runs, so a stop is never refused for one it does not use.
case ":${PATH:-}:" in *":$HOME/.local/bin:"*) ;; *) PATH="${PATH:+$PATH:}$HOME/.local/bin" ;; esac
export PATH
need_commands() {
  local name missing=()
  for name in "$@"; do command -v "$name" >/dev/null 2>&1 || missing+=("$name"); done
  [ ${#missing[@]} -eq 0 ] && return 0
  die "missing the kit's Go commands: ${missing[*]} (not on PATH nor in ~/.local/bin); nothing was done." \
    "Install them: installer/sync install --yes --components $KIT. A machine already rented keeps billing" \
    "until $KIT can stop it or you delete it in the provider's console."
}
gb() { awk -v b="${1:-0}" 'BEGIN { printf "%.1f", b / 1e9 }'; }
json() { loomgpu helper json "$1"; }                             # json 'EXPR printing a value' < input (loomgpu helper's table of expressions)
state_get() { sed -n "s/^$1=//p" "$STATE" 2>/dev/null || true; } # empty without a recorded instance
state_set() {
  mkdir -p "$STATE_DIR"
  chmod 700 "$STATE_DIR"
  {
    grep -v "^$1=" "$STATE" 2>/dev/null || true
    printf '%s=%s\n' "$1" "$2"
  } >"$STATE.tmp"
  mv "$STATE.tmp" "$STATE"
}

confirm() { # confirm PROMPT EXPECTED: the user types EXPECTED; never a default
  local answer
  [ -t 0 ] || die 'confirmation needs a terminal; pass --yes to confirm explicitly'
  printf '%s ' "$1"
  IFS= read -r answer
  [ "$answer" = "$2" ] || die 'not confirmed: nothing was changed'
}

# The deadline guard: a plain positive number of hours, at most MAX (the provider's cap: Vast 72, Azure 23).
hours_ok() { [[ "${1:-}" =~ ^[0-9]+([.][0-9]+)?$ ]] && awk -v h="$1" -v m="$2" 'BEGIN { exit !(h > 0 && h <= m) }'; }

idle_label() {
  local m
  m=$(state_get idle)
  if [ "${m:-0}" = 0 ]; then echo ' or never when idle'; else echo " or after $m min idle"; fi
}
remaining() {
  local d
  d=$(state_get deadline)
  echo $((${d:-0} - $(date +%s)))
}
quote_args() { [ $# -eq 0 ] || printf '%q ' "$@"; } # bare `printf '%q '` would yield '' (an empty argument)
at() { loomgpu helper at "$1"; }                    # HH:MM DD/MM of an epoch, local time
hm() {
  local s=$1
  [ "$s" -gt 0 ] || {
    echo 'passed'; return
  }
  printf '%dh%02dm' $((s / 3600)) $((s % 3600 / 60))
}

tunnel_down() { [ -f "$SSHCFG" ] && $(kenv SSH ssh) -F "$SSHCFG" -O exit "$KIT" 2>/dev/null || true; }
tunnel_up() {
  tunnel_down
  if lsof -nP -iTCP@127.0.0.1:"$PORT" -sTCP:LISTEN >/dev/null 2>&1; then
    die "port $PORT is already in use on this computer: free it or set ${KIT_ENV}_PORT"
  fi
  # The master outlives the launcher: its own stdio, never the launcher's (a job log it shares would get its
  # later messages, such as "channel 3: open failed", over the job's exit marker).
  local log="$STATE_DIR/tunnel.log"
  mkdir -p "$STATE_DIR"
  chmod 700 "$STATE_DIR"
  : >"$log"
  $(kenv SSH ssh) -F "$SSHCFG" -M -o ControlPersist=yes -o ExitOnForwardFailure=yes \
    -f -N -L "127.0.0.1:$PORT:127.0.0.1:18081" "$KIT" </dev/null >>"$log" 2>&1 ||
    die "tunnel: ssh failed: $(tail -n 3 "$log" | tr '\n' ' ')($KIT tunnel to retry)"
  say "tunnel: http://127.0.0.1:$PORT/v1 -> instance $(state_get id):18081"
}

probe() { ssh_ "bash $W/probe.sh" 2>/dev/null || true; }
# shellcheck disable=SC2034  # the launchers' bench reads it
SNAPSHOT_CMD='nvidia-smi --query-gpu=index,name,memory.used,memory.total,pcie.link.gen.current,pcie.link.gen.max,pcie.link.width.current,pcie.link.width.max --format=csv,noheader,nounits; echo "--- cpu.max"; cat /sys/fs/cgroup/cpu.max; echo "--- memory.max"; cat /sys/fs/cgroup/memory.max; echo "--- meminfo"; grep MemTotal /proc/meminfo'
probe_get() { sed -n "s/^$1=//p" <<<"$2"; }

push() { # push EXTRA_ARGS (already shell-quoted)
  local tmp
  tmp=$(mktemp -d)
  printf 'RUNTIME_KIND=%q\nRUNTIME_URL=%q\nRUNTIME_COMMIT=%q\nCUDA_ARCH=%q\nVLLM_VERSION=%q\nUV_VERSION=%q\nVLLM_WHEELS=%q\nVLLM_WHEEL_SHA256=%q\n' \
    "$RUNTIME_KIND" "$RUNTIME_URL" "$RUNTIME_COMMIT" "$CUDA_ARCH" "$VLLM_VERSION" "$UV_VERSION" "$VLLM_WHEELS" "$VLLM_WHEEL_SHA256" >"$tmp/setup.env"
  {
    printf 'RUNTIME_KIND=%q\nSERVED=%q\nSERVED_ALIASES=%q\nENTRY=%q\nCTX=%q\nCTX_PER_SLOT=%q\nSLOTS=%q\n' \
      "$RUNTIME_KIND" "$SERVED" "$SERVED_ALIASES" "$MODEL_ENTRY" "$CTX" "$CTX_PER_SLOT" "$SLOTS"
    printf 'SERVER_ARGS=%q\nSERVER_ENV=%q\nEXTRA_ARGS=%q\n' "$SERVER_ARGS" "$SERVER_ENV" "$1"
  } >"$tmp/serve.env"
  kit_manifest >"$tmp/manifest.json"
  ssh_ "mkdir -p $W/logs"
  scp_ "${REMOTE_FILES[@]}" "$tmp"/setup.env "$tmp"/serve.env "$tmp"/manifest.json "$KIT:$W/"
  rm -rf "$tmp"
}

wait_setup() {
  local limit=$(($(kenv SETUP_MIN 120) * 60)) start=$SECONDS p b d bytes last_b=0 last_t=$SECONDS shown=''
  # A host whose link to Hugging Face crawls (Texas, listed at 9228 Mb/s, gave 0.5 MB/s) would bill the whole
  # setup limit: stop when a window brings less than VAST_LLM_STALL_MB.
  local stall=$(($(kenv STALL_MIN 10) * 60)) stall_mb win_b=0 win_t=$SECONDS
  stall_mb=$(kenv STALL_MB 3000)
  while :; do
    p=$(probe)
    lost_check "$p"
    b=$(probe_get build "$p")
    d=$(probe_get download "$p")
    bytes=$(probe_get model_bytes "$p")
    [ "$b" != failed ] || die "build failed: $(probe_get build_tail "$p") ($KIT ssh tail -n 40 $W/logs/build.log)"
    [ "$d" != failed ] || die "download failed: $(probe_get download_tail "$p") ($KIT ssh tail -n 40 $W/logs/download.log)"
    [ "$b" != "done" ] || [[ "$shown" == *b* ]] || {
      say "build: $(runtime_label) ready"
      shown="${shown}b"
    }
    if [ "$d" = "done" ]; then
      [[ "$shown" == *d* ]] || {
        say "download: $(gb "$MODEL_BYTES") GB verified (size + SHA-256)"
        shown="${shown}d"
      }
    elif ((SECONDS - last_t >= 30)); then
      say "download: $(gb "${bytes:-0}") / $(gb "$MODEL_BYTES") GB ($(((${bytes:-0} - last_b) / 1000000 / (SECONDS - last_t))) MB/s); build: $b"
      last_b=${bytes:-0} last_t=$SECONDS
    fi
    if [ "$d" = running ] && ((SECONDS - win_t >= stall)); then
      ((${bytes:-0} - win_b >= stall_mb * 1000000)) ||
        die "download stalled: $(gb $((${bytes:-0} - win_b))) GB in the last $(kenv STALL_MIN 10) min, under the ${stall_mb} MB the offer's network should bring: $KIT down, then $RETRY_HINT"
      win_b=${bytes:-0} win_t=$SECONDS
    fi
    [ "$b" != "done" ] || [ "$d" != "done" ] || return 0
    ((SECONDS - start < limit)) || die "setup not finished after $(kenv SETUP_MIN 120) min (still billing): $KIT status"
    sleep "$POLL"
  done
}

server_failed() { # server_failed WHY: the error lines and the end of the server log, then stop
  ssh_ "grep -aE 'Error|Exception|error:' $W/logs/server.log | tail -n 12; echo ---; tail -n 12 $W/logs/server.log" 2>/dev/null || true
  die "the server $1 (log above): adjust the profile or pass flags after --, then $KIT prepare"
}

wait_server() {
  local limit=$(($(kenv LOAD_MIN 40) * 60)) start=$SECONDS p s last='' st pid last_pid='' restarts=0
  while :; do
    p=$(probe)
    lost_check "$p"
    s=$(probe_get server "$p")
    [ "$s" = "$last" ] || {
      say "server: $s"
      last=$s
    }
    [ "$s" != ready ] || return 0
    st=$(ssh_ "supervisorctl -c $W/supervisord.conf status vast_llm" 2>/dev/null || true)
    case "$st" in *FATAL*) server_failed 'failed to start' ;; *EXITED*) server_failed 'exited' ;; esac
    # A server that dies after supervisor's startsecs counts as started and is restarted forever, never FATAL
    # (vLLM failing its engine init on the first swiftabl run): a new pid while loading is a crash.
    pid=$(sed -n 's/.* pid \([0-9]*\),.*/\1/p' <<<"$st")
    if [ -n "$pid" ] && [ -n "$last_pid" ] && [ "$pid" != "$last_pid" ]; then restarts=$((restarts + 1)); fi
    [ -z "$pid" ] || last_pid=$pid
    ((restarts < 2)) || server_failed "crashed and was restarted $restarts times while loading"
    ((SECONDS - start < limit)) || die "server not ready after $(kenv LOAD_MIN 40) min: $KIT logs 60"
    sleep "$POLL"
  done
}

warm_up() { # one short request after boot, so the first real one does not pay the cold caches
  # GLM with experts in host RAM: the first short request took 11 s with a cold GPU expert cache, later ones 2-6 s.
  [ "$(kenv WARMUP 1)" != 0 ] || return 0
  local body out
  body=$(printf '{"model":"%s","messages":[{"role":"user","content":"Hi"}],"max_tokens":16}' "$SERVED")
  out=$(ssh_ "curl -s -o /dev/null -w '%{http_code} %{time_total}' --max-time 300 -H 'Content-Type: application/json' \
    -d '$body' http://127.0.0.1:18081/v1/chat/completions" 2>/dev/null || true)
  if [ "${out%% *}" = 200 ]; then
    say "warm-up: first request answered in $(awk -v t="${out#* }" 'BEGIN { printf "%.1f", t }') s"
  else say "warm-up: no answer (${out:-ssh failed}); the first request may be slower"; fi
}
