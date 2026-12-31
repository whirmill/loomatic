#!/usr/bin/env bash
# Runs on the Vast instance. One key=value line per fact, for the launcher's progress and status.
W=${VAST_LLM_WORKDIR:-/workspace/vast-llm} # override only for tests
cd "$W" 2>/dev/null || {
  echo 'setup=absent'; exit 0
}
step() { # step NAME: done | failed | running | -   (setup.sh writes logs/NAME.pid)
  if [ -f "logs/$1.done" ]; then
    echo "done"
  elif [ -f "logs/$1.failed" ]; then
    echo failed
  elif [ -f "logs/$1.pid" ] && kill -0 "$(cat "logs/$1.pid")" 2>/dev/null; then
    echo running
  else echo -; fi
}
echo "build=$(step build)"
echo "download=$(step download)"
echo "model_bytes=$(du -sb model 2>/dev/null | cut -f1)"
echo "build_tail=$(tail -n 1 logs/build.log 2>/dev/null | tr -cd '[:print:]' | cut -c1-120)"
echo "download_tail=$(tail -n 1 logs/download.log 2>/dev/null | tr '\r' '\n' | tail -n 1 | tr -cd '[:print:]' | cut -c1-120)"
health=$(curl -s -o /dev/null -w '%{http_code}' --max-time 3 http://127.0.0.1:18081/health || true)
case "$health" in 200) echo server=ready ;; 503) echo server=loading ;; *) echo server=down ;; esac
echo "guard=$(supervisorctl -c "$W/supervisord.conf" status vast_llm_guard 2>/dev/null | awk '{print $2}')"
echo "deadline=$(cat deadline 2>/dev/null)"
