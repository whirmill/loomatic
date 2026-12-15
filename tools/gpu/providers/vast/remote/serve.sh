#!/usr/bin/env bash
# Runs on the Vast instance. (Re)starts the server (llama-server or vllm serve) under supervisor with the profile
# pushed in serve.env (RUNTIME_KIND SERVED SERVED_ALIASES ENTRY CTX CTX_PER_SLOT SLOTS SERVER_ARGS SERVER_ENV EXTRA_ARGS).
# The server binds 127.0.0.1: the SSH tunnel is the only way in.
set -euo pipefail
W=${VAST_LLM_WORKDIR:-/workspace/vast-llm}   # override only for tests, like VAST_LLM_CPU_MAX
cd "$W"
# shellcheck source-path=SCRIPTDIR source=sv.sh
. ./sv.sh
# shellcheck source=/dev/null
. ./serve.env
[ -f logs/build.done ] && [ -f logs/download.done ] || { echo 'serve: build or download not finished' >&2; exit 1; }
gpus=$(nvidia-smi --query-gpu=index --format=csv,noheader | paste -sd, -)
count=$(nvidia-smi --query-gpu=index --format=csv,noheader | wc -l | tr -d ' ')
qw=$(printf %q "$W")
# SERVER_ARGS and EXTRA_ARGS arrive shell-quoted by the launcher; they are written verbatim into this script.
if [ "$RUNTIME_KIND" = vllm ]; then
  # Slots are concurrent sequences sharing vLLM's KV pool; every sequence may use the full window. vLLM answers
  # to every served name (the profile's Pi aliases, validated names) and rejects any other request model.
  server="./vllm/bin/vllm serve $qw/model --served-model-name $SERVED${SERVED_ALIASES:+ $SERVED_ALIASES} --host 127.0.0.1 --port 18081 \\
  --max-model-len $CTX_PER_SLOT --max-num-seqs $SLOTS --tensor-parallel-size $count $SERVER_ARGS $EXTRA_ARGS"
else
  # Threads: llama.cpp counts the host's cores, but the container gets a CPU quota (32 of 128 cores on a PRO 6000
  # offer) and spinning threads beyond it are throttled.
  threads=''
  if read -r quota period < "${VAST_LLM_CPU_MAX:-/sys/fs/cgroup/cpu.max}" 2>/dev/null && [ "$quota" != max ]; then
    threads="-t $(( quota / period > 1 ? quota / period : 1 )) "
  fi
  # Prompt cache: reuse shifted chunks and keep up to 32 GiB of earlier prompts in host RAM (default 8 GiB),
  # so a resumed long session is not prefilled again; profile and extra flags come later and win.
  server="./runtime/build/bin/llama-server -m model/$ENTRY --alias $SERVED --host 127.0.0.1 --port 18081 \\
  -ngl 999 -c $CTX -np $SLOTS --slots --metrics --cache-reuse 256 --cache-ram 32768 $threads$SERVER_ARGS $EXTRA_ARGS"
fi
environment=""
for pair in ${SERVER_ENV:-}; do environment+="export $(printf %q "$pair")"$'\n'; done   # validated NAME=value pairs
cat > run-server.sh <<EOF
#!/usr/bin/env bash
cd $qw
export CUDA_VISIBLE_DEVICES=$gpus
${environment}exec $server
EOF
chmod +x run-server.sh
sv_up
cat > supervisor/vast-llm.conf <<EOF
[program:vast_llm]
command=$W/run-server.sh
directory=$W
autostart=true
autorestart=unexpected
startsecs=10
startretries=2
stopasgroup=true
killasgroup=true
stdout_logfile=$W/logs/server.log
stderr_logfile=$W/logs/server.log
stdout_logfile_maxbytes=50MB
EOF
sv reread >/dev/null
sv update >/dev/null
sv restart vast_llm >/dev/null || sv start vast_llm
sv status vast_llm
