"""Runs on the GPU instance (Vast container or Azure VM) under supervisor, pushed next to the provider's guard: the
generic deadline and idle watch the guards share (tools/gpu/remote; vast-llm's guard.py destroys the instance,
azure-llm's azure_guard.py deletes the resource group).

The deadline (epoch seconds) and the idle limit (minutes, 0 = off) are re-read from /workspace/vast-llm/deadline
and /workspace/vast-llm/idle on every poll, so `extend` / `idle` change them without a restart.
Idle: the server answered /metrics at least once, and since then no request was running and the token counters
did not move for the idle limit (a server that went away after being ready counts as idle too). The idle clock
never runs during setup or loading. Standard library only; it holds no credential.
"""
import datetime
import json
import os
import time
import urllib.error
import urllib.request
from pathlib import Path

# Overrides exist for the hermetic test (local fakes); on the instance the defaults apply.
WORK = Path(os.environ.get("VAST_LLM_WORKDIR", "/workspace/vast-llm"))
DEADLINE = Path(os.environ.get("VAST_LLM_GUARD_DEADLINE", WORK / "deadline"))
IDLE = Path(os.environ.get("VAST_LLM_GUARD_IDLE", WORK / "idle"))
METRICS = os.environ.get("VAST_LLM_GUARD_METRICS", "http://127.0.0.1:18081/metrics")
POLL = float(os.environ.get("VAST_LLM_GUARD_POLL", "30"))
# llama-server (--metrics) and vLLM counters/gauges that show work in progress.
COUNTERS = {"llamacpp:prompt_tokens_total", "llamacpp:tokens_predicted_total",
            "vllm:prompt_tokens_total", "vllm:generation_tokens_total"}
RUNNING = {"llamacpp:requests_processing", "vllm:num_requests_running"}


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


def watch(fire, check=None):
    """Poll until the deadline passes or the idle limit is reached, then call FIRE(reason), which must not return.
    CHECK, if given, is called on every poll and returns a reason to fire now (e.g. a scheduled eviction) or None."""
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
