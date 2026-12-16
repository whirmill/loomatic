"""Runs on the azure-llm VM under supervisor: delete this session's resource group (the VM, its disk, NIC, public IP,
NSG and network) at the deadline, when idle, or as soon as Azure schedules the spot VM's eviction.

usage: python3 -I azure_guard.py RESOURCE_GROUP_ID VM_NAME            watch, then delete the resource group
       python3 -I azure_guard.py RESOURCE_GROUP_ID VM_NAME --status   check the VM's identity can read its group
No secret lives on the VM: its system-assigned managed identity holds Contributor on the session's resource group
only, and every call takes a fresh, short-lived token from the instance metadata service (IMDS), never printed or
logged. Deadline and idleness are the shared watch's (watch.py: the same deadline and idle files, re-read on
every poll); eviction: the IMDS Scheduled Events announce a Preempt about 30 s before Azure deletes a spot VM.
"""
import json
import os
import re
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))  # -I leaves the script's directory out
import watch as guard  # noqa: E402  (the shared watch, tools/gpu/remote/watch.py, pushed next to this file)

# Overrides exist for the hermetic test (local fakes); on the VM the defaults apply.
IMDS = os.environ.get("AZURE_LLM_GUARD_IMDS", "http://169.254.169.254")
ARM = os.environ.get("AZURE_LLM_GUARD_ARM", "https://management.azure.com")
GROUP = re.compile(r"/subscriptions/[0-9a-fA-F-]{36}/resourceGroups/[-\w.()]{1,90}")
VM = re.compile(r"[a-zA-Z0-9-]{1,64}")


def request(url, method="GET", headers=None, timeout=20):
    try:
        with urllib.request.urlopen(urllib.request.Request(url, method=method, headers=headers or {}), timeout=timeout) as response:
            body = response.read()
            return response.status, json.loads(body) if body else {}
    except urllib.error.HTTPError as error:
        return error.code, {}
    except (urllib.error.URLError, TimeoutError, ValueError, OSError) as error:
        return 0, {"error_type": type(error).__name__}


def token():
    resource = urllib.parse.quote("https://management.azure.com/", safe="")
    status, body = request(f"{IMDS}/metadata/identity/oauth2/token?api-version=2018-02-01&resource={resource}",
                           headers={"Metadata": "true"}, timeout=10)
    return body.get("access_token", "") if status == 200 else ""


def arm(method, path):
    bearer = token()
    if not bearer:
        return 0, {"error_type": "no managed identity token"}
    return request(ARM + path, method=method, headers={"Authorization": "Bearer " + bearer}, timeout=30)


def delete_group(group, reason):
    for _ in range(3):
        status, _ = arm("DELETE", f"{group}?api-version=2021-04-01&forceDeletionTypes=Microsoft.Compute/virtualMachines")
        ok = status in (200, 202)
        guard.log(action="delete_group", reason=reason, group=group, http=status, success=ok)
        if ok:
            sys.exit(0)
        time.sleep(2)
    # An OS shutdown would not stop the billing (a stopped, still allocated VM bills): say so, never claim zero cost.
    guard.log(action="delete_failed", reason=reason, group=group,
              note="the VM still bills: azure-llm down, or the auto-shutdown backstop deallocates it after the deadline")
    sys.exit(1)


def eviction(vm):
    """'spot-eviction' when the Scheduled Events list a Preempt for this VM, else None."""
    status, body = request(f"{IMDS}/metadata/scheduledevents?api-version=2020-07-01", headers={"Metadata": "true"}, timeout=10)
    if status != 200:
        return None
    for event in body.get("Events") or []:
        if event.get("EventType") == "Preempt" and (not event.get("Resources") or vm in event["Resources"]):
            guard.log(action="eviction_scheduled", event=event.get("EventId"), not_before=event.get("NotBefore"))
            return "spot-eviction"
    return None


def main():
    if len(sys.argv) < 3 or not GROUP.fullmatch(sys.argv[1]) or not VM.fullmatch(sys.argv[2]):
        sys.exit("usage: azure_guard.py RESOURCE_GROUP_ID VM_NAME [--status]")
    group, vm = sys.argv[1], sys.argv[2]
    if "--status" in sys.argv:
        status, body = arm("GET", f"{group}?api-version=2021-04-01")
        found = isinstance(body, dict) and str(body.get("name", "")).lower() == group.rsplit("/", 1)[1].lower()
        guard.log(action="status", http=status, reads_this_group=found)
        sys.exit(0 if status == 200 and found else 1)
    guard.watch(lambda reason: delete_group(group, reason), check=lambda: eviction(vm))


if __name__ == "__main__":
    main()
