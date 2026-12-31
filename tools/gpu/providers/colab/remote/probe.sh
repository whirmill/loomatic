#!/usr/bin/env bash
# Runs on the Colab VM. Machine-readable progress for colab-llm's pollers: one call per poll, over the SSH master.
#   probe.sh setup VLLM_VERSION [MODEL_NAME]
#       install=done|running|failed  dl=done|running|failed|none  bytes=N (model dir so far)
#       I:<last install log line>    D:<last download log line>
#   probe.sh boot TAG SEEN
#       health=HTTP_CODE  alive=0|1  total=N (log lines)
#       M:<line> for each startup milestone in /content/logs/vllm-TAG.log after line SEEN
set -u
last() { [ -f "$1" ] && tail -c 600 "$1" | tr '\r' '\n' | grep -v '^\s*$' | tail -n 1 | cut -c1-160; }

case $1 in
  setup)
    v=$2
    name=${3:-}
    # setup.sh's background subshells keep its command line, so "setup.sh still running" = some step still busy
    busy=0
    pgrep -f "[/]content/setup.sh" >/dev/null && busy=1
    if [ "$(cat /content/logs/install.done 2>/dev/null)" = "$v" ]; then
      inst='done'
    elif [ $busy = 1 ]; then inst=running; else inst=failed; fi
    if [ -z "$name" ]; then
      dl=none
    elif [ -f "/content/logs/dl-$name.done" ]; then
      dl='done'
    elif [ $busy = 1 ]; then dl=running; else dl=failed; fi
    echo "install=$inst"
    echo "dl=$dl"
    echo "bytes=$([ -n "$name" ] && du -sb "/content/models/$name" 2>/dev/null | cut -f1)"
    echo "I:$(last /content/logs/install.log)"
    [ -n "$name" ] && echo "D:$(last "/content/logs/dl-$name.log")"
    ;;
  boot)
    tag=$2
    seen=$3
    log=/content/logs/vllm-$tag.log
    echo "health=$(curl -s -o /dev/null -w '%{http_code}' --max-time 3 127.0.0.1:8000/health)"
    alive=0
    pgrep -f "[v]llm serve" >/dev/null && alive=1
    echo "alive=$alive"
    total=$(wc -l <"$log" 2>/dev/null || echo 0)
    echo "total=$total"
    [ "$total" -gt "$seen" ] && sed -n "$((seen + 1)),${total}p" "$log" |
      grep -E 'Loading weights took|Model loading took|torch.compile takes|Graph capturing finished|GPU KV cache size|Maximum concurrency|Starting vLLM API server|Application startup complete|ERROR|Traceback|out of memory|OutOfMemory' |
      grep -vE 'Cannot use FA version' | # benign on Turing: vLLM falls back to Triton attention
      sed -E 's/^\([A-Za-z]+ pid=[0-9]+\) //; s/^INFO [0-9-]+ [0-9:]+ \[[^]]+\] //' | cut -c1-180 | sed 's/^/M:/'
    ;;
esac
exit 0
