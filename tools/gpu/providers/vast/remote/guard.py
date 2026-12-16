"""Runs on the Vast instance under supervisor: destroy exactly this instance at the deadline or when idle.

usage: python3 -I guard.py INSTANCE_ID            watch deadline and idleness, then destroy (fallback: stop)
       python3 -I guard.py INSTANCE_ID --status   check the API key reaches the API and reads this instance
Deadline and idleness are the shared watch's (watch.py, tools/gpu/remote, pushed next to this file): the deadline and
idle files are re-read on every poll, so `vast-llm extend` / `vast-llm idle` change them without a restart.
The key is the one Vast places in the container; it is never printed or logged.
Adapted from the October 2026 trial (destroy-at-deadline.py): stdlib only, deadline/idle files, status by ID.
"""
import json
import os
import sys
import time
import urllib.error
import urllib.request
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))  # -I leaves the script's directory out
from watch import log, watch  # noqa: E402,F401  (watch.py: pushed next to this file)

# Overrides exist for the hermetic test (local fakes); on the instance the defaults apply.
API = os.environ.get("VAST_LLM_GUARD_API", "https://console.vast.ai/api")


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
