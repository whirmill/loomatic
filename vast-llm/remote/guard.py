"""Runs on the Vast instance under supervisor: destroy exactly this instance at the deadline or when idle.

usage: python3 -I guard.py INSTANCE_ID            watch deadline and idleness, then destroy (fallback: stop)
       python3 -I guard.py INSTANCE_ID --status   check the API key reaches the API and reads this instance
The deadline (epoch seconds) and the idle limit (minutes, 0 = off) are re-read from /workspace/vast-llm/deadline
and /workspace/vast-llm/idle on every poll, so `vast-llm extend` / `vast-llm idle` change them without a restart.
Idle: the server answered /metrics at least once, and since then no request was running and the token counters
did not move for the idle limit (a server that went away after being ready counts as idle too). The idle clock
never runs during setup or loading. The key is the one Vast places in the container; it is never printed or logged.
Adapted from the October 2026 trial (destroy-at-deadline.py): stdlib only, deadline/idle files, status by ID.
"""
import datetime
import json
import os
import sys
import time
import urllib.error
import urllib.request
from pathlib import Path

# Overrides exist for the hermetic test (local fakes); on the instance the defaults apply.
API = os.environ.get("VAST_LLM_GUARD_API", "https://console.vast.ai/api")
WORK = Path(os.environ.get("VAST_LLM_WORKDIR", "/workspace/vast-llm"))
DEADLINE = Path(os.environ.get("VAST_LLM_GUARD_DEADLINE", WORK / "deadline"))
IDLE = Path(os.environ.get("VAST_LLM_GUARD_IDLE", WORK / "idle"))
METRICS = os.environ.get("VAST_LLM_GUARD_METRICS", "http://127.0.0.1:18081/metrics")
POLL = float(os.environ.get("VAST_LLM_GUARD_POLL", "30"))
# llama-server (--metrics) and vLLM counters/gauges that show work in progress.
COUNTERS = {"llamacpp:prompt_tokens_total", "llamacpp:tokens_predicted_total",
            "vllm:prompt_tokens_total", "vllm:generation_tokens_total"}
RUNNING = {"llamacpp:requests_processing", "vllm:num_requests_running"}


def key():
    for path in (Path("/root/.config/vastai/vast_api_key"), Path("/root/.vast_api_key")):
        if path.is_file():
            return path.read_text().strip()
    return os.environ.get("CONTAINER_API_KEY", "").strip()


def call(method, path, body=None):
    request = urllib.request.Request(API + path, method=method, data=None if body is None else json.dumps(body).encode(),
                                     headers={"Authorization": "Bearer " + key(), "Content-Type": "application/json"})
    try:
        with urllib.request.urlopen(request, timeout=20) as response:
            return response.status, json.load(response)
    except urllib.error.HTTPError as error:
        return error.code, {}
    except (urllib.error.URLError, TimeoutError, ValueError) as error:
        return 0, {"error_type": type(error).__name__}


def log(**fields):
    print(json.dumps({"utc": datetime.datetime.now(datetime.timezone.utc).isoformat(), **fields}), flush=True)


def number(path, default):
    try:
        return float(path.read_text().strip())
    except (OSError, ValueError):
        return default


def activity():
    """(token counters sum, requests running) from the server's /metrics, or None when it does not answer."""
    try:
        with urllib.request.urlopen(METRICS, timeout=5) as response:
            text = response.read().decode("utf-8", "replace")
    except (urllib.error.URLError, TimeoutError, OSError):
        return None
    counted = running = 0.0
    for line in text.splitlines():
        if not line or line.startswith("#"):
            continue
        name, _, value = line.rpartition(" ")
        name = name.split("{", 1)[0]
        try:
            amount = float(value)
        except ValueError:
            continue
        if name in COUNTERS:
            counted += amount
        elif name in RUNNING:
            running += amount
    return counted, running


def destroy(instance, reason):
    for _attempt in range(3):
        status, body = call("DELETE", f"/v0/instances/{instance}/", {})
        ok = status == 200 and body.get("success") is True
        log(action="destroy", reason=reason, instance=instance, http=status, success=ok)
        if ok:
            sys.exit(0)
        time.sleep(2)
    # Stop keeps the disk billing until destroyed: say so, never claim zero cost.
    status, _ = call("PUT", f"/v0/instances/{instance}/", {"state": "stopped"})
    log(action="fallback_stop", reason=reason, instance=instance, http=status, note="disk still bills until destroyed")
    sys.exit(1)


def watch(fire, check=None):
    """Poll until the deadline passes or the idle limit is reached, then call FIRE(reason), which must not return.
    CHECK, if given, is called on every poll and returns a reason to fire now (e.g. a scheduled eviction) or None.
    Also used by azure-llm's guard (azure-llm/remote/azure_guard.py), which deletes its resource group instead."""
    served = False          # the idle clock starts only once the server has answered /metrics
    last_seen = None        # last counters sum
    last_active = time.time()
    while True:
        # A missing or broken deadline never means "run forever".
        if time.time() >= number(DEADLINE, 0):
            fire("deadline")
        reason = check() if check else None
        if reason:
            fire(reason)
        idle_minutes = number(IDLE, 0)
        sample = activity()
        now = time.time()
        if sample is not None:
            counted, running = sample
            if not served or running > 0 or counted != last_seen:
                last_active = now
            served, last_seen = True, counted
        if served and idle_minutes > 0 and now - last_active >= idle_minutes * 60:
            log(action="idle", minutes=round((now - last_active) / 60, 1), server_answering=sample is not None)
            fire("idle")
        time.sleep(max(0.05, min(POLL, number(DEADLINE, 0) - time.time())))


def main():
    instance = int(sys.argv[1])
    if "--status" in sys.argv:
        # The container key is scoped to its own instance (live, November 2026): listing instances answers 401, reading
        # this one by ID works, as does the DELETE that destroy() sends.
        status, body = call("GET", f"/v0/instances/{instance}/")
        row = body.get("instances") if isinstance(body, dict) else None
        found = isinstance(row, dict) and row.get("id") == instance
        log(action="status", http=status, reads_this_instance=found)
        sys.exit(0 if status == 200 and found else 1)
    watch(lambda reason: destroy(instance, reason))


if __name__ == "__main__":
    main()
