"""What the last syncs did, and recall's warnings."""
from __future__ import annotations

import json
import re
import secrets
from datetime import datetime, timezone
from pathlib import Path
from typing import Any

from .base import atomic_json, digest, plain, read_json
from .config import PERSONAL_SYNC, SYNC_STALE_HOURS
from .store import store_info


def state_name(origin: str) -> str:
    """An origin's file name under sync-state/ and rekey-pending/: the origin key of its store
    (projects/<key>), collision-free; the personal store keeps `personal` (a key is 64 hex digits)."""
    return PERSONAL_SYNC if origin == PERSONAL_SYNC else digest(("origin:" + origin).encode())


def legacy_name(origin: str) -> str:
    """The name older versions used: every run outside [a-z0-9._-] folded into "_", so distinct origins
    (github.com/acme/foo_bar, github.com/acme_foo/bar) shared one file. Such a file is read only when
    the origin recorded in it is this one, and removed once the new name is written."""
    return re.sub(r"[^a-z0-9._-]+", "_", origin.lower())


def sync_state_path(root: Path, origin: str) -> Path:
    """This project's sync state: one file per origin, so one project's failure is never hidden by another's success."""
    return root / "sync-state" / (state_name(origin) + ".json")


def read_state_file(path: Path) -> dict[str, Any] | None:
    try:
        data = read_json(path)
    except FileNotFoundError:
        return None
    except ValueError:
        return {"time": "unreadable", "error": "unreadable sync state"}
    return data if isinstance(data, dict) else None


def read_sync_state(root: Path, origin: str | None) -> dict[str, Any] | None:
    if not origin:
        return None
    data = read_state_file(sync_state_path(root, origin))
    if data is None and origin != PERSONAL_SYNC:
        legacy = read_state_file(root / "sync-state" / (legacy_name(origin) + ".json"))
        data = legacy if legacy is not None and legacy.get("origin") == origin else None
    return data


# A sync inside a delegated lane (LOOMATIC_LANE) commits its chunks in the shared clone but never pushes: the
# lane's git guard refuses a push to the memory repository's main as a merge. The next sync outside a lane pushes
# the commits it left. Healthy, but not a full sync: it does not advance last_ok, so lane-only syncs grow stale.
PUSH_DEFERRED = "deferred (lane)"


def sync_ok(state: dict[str, Any]) -> bool:
    """Nothing failed: pulled, and pushed, nothing to push, or the push left to a sync outside a lane."""
    return not state.get("error") and state.get("pull") == "ok" and state.get("push") in ("ok", "nothing", PUSH_DEFERRED)


def sync_pushed(state: dict[str, Any]) -> bool:
    """A full sync: nothing failed and the remote holds everything this clone committed."""
    return sync_ok(state) and state.get("push") != PUSH_DEFERRED


def write_sync_state(root: Path, state: dict[str, Any]) -> None:
    """Record every outcome, failures included, carrying the last good sync's time forward.
    The personal store's state is `sync-state/personal.json` (a normalized origin always holds a '/')."""
    previous = read_sync_state(root, state["origin"]) or {}
    state["last_ok"] = state["time"] if sync_pushed(state) else previous.get("last_ok")
    path = sync_state_path(root, state["origin"])
    plain(path.parent)
    path.parent.mkdir(mode=0o700, exist_ok=True)
    atomic_json(path, state)
    if state["origin"] != PERSONAL_SYNC:
        legacy = path.parent / (legacy_name(state["origin"]) + ".json")
        if (read_state_file(legacy) or {}).get("origin") == state["origin"]:
            legacy.unlink(missing_ok=True)  # migrated to the collision-free name
    if state["origin"] != PERSONAL_SYNC:
        atomic_json(root / "sync-state.json", state)  # the machine's last project sync, whichever project (older readers)


# A rekey's copy not pushed yet: one file per target origin under rekey-pending/, written with the promotion
# under the root lock and removed only by a sync that succeeds after exporting the store under that lock with
# this very marker present (so after the promotion). An interrupted or failed sync, or an older sync finishing
# late, leaves it, whatever that sync writes to sync-state/: the rekey's rerun retries and recall warns.
def rekey_pending_path(root: Path, origin: str) -> Path:
    return root / "rekey-pending" / (state_name(origin) + ".json")


def pending_marker(root: Path, origin: str) -> tuple[Path, bytes] | None:
    """The marker file and its bytes: under the collision-free name, else an older version's folded name
    when that marker's `to` is this origin (an unreadable one counts, fail safe). A marker a concurrent sync
    removes between the lookup and the read is no marker."""
    for path, legacy in ((rekey_pending_path(root, origin), False),
                         (root / "rekey-pending" / (legacy_name(origin) + ".json"), True)):
        plain(path)
        try:
            data = path.read_bytes()
        except FileNotFoundError:
            continue
        if not legacy:
            return path, data
        try:
            marker = json.loads(data)
        except ValueError:
            return path, data  # unreadable: kept as pending; only a sync that saw these exact bytes drops it
        if not isinstance(marker, dict) or marker.get("to") in (None, origin):
            return path, data
    return None


def rekey_pending(root: Path, origin: str | None) -> bytes | None:
    """The marker's bytes, None when no rekey into this origin is waiting for its push."""
    found = pending_marker(root, origin) if origin else None
    return found[1] if found else None


def mark_rekey_pending(root: Path, origin: str, source: str) -> None:
    """Record the push a rekey into `origin` owes (the caller holds the root lock, as for the promotion).
    The token tells successive markers apart even across a backward clock step."""
    path = rekey_pending_path(root, origin)
    plain(path.parent)
    path.parent.mkdir(mode=0o700, exist_ok=True)
    atomic_json(path, {"from": source, "to": origin, "token": secrets.token_hex(16),
                       "rekeyed_at": datetime.now(timezone.utc).isoformat(timespec="microseconds")})
    legacy = path.parent / (legacy_name(origin) + ".json")
    plain(legacy)
    try:  # an older version's marker for this origin is replaced by this one
        old = json.loads(legacy.read_bytes())
    except (FileNotFoundError, ValueError):
        old = None
    if isinstance(old, dict) and old.get("to") == origin:
        legacy.unlink(missing_ok=True)


def clear_rekey_pending(root: Path, origin: str, seen: bytes) -> None:
    """Drop the marker a successful sync saw when it exported (the caller holds the root lock), unless a
    later rekey replaced it."""
    found = pending_marker(root, origin)
    if found and found[1] == seen:
        found[0].unlink(missing_ok=True)


def sync_warning(root: Path, repo: dict[str, Any]) -> str | None:
    """One line for the session start when this project's last sync failed or its last good one is stale."""
    if not (root / "sync.json").exists():
        return None
    origin = store_info(root, repo, "project")["origin"]
    if rekey_pending(root, origin) is not None:
        return ("Notes rekeyed into this project's memory on this machine are not pushed yet; other machines lack "
                "them until a sync succeeds here. Run `agent-memory sync` to push them and see any error.")
    state = read_sync_state(root, origin)
    if state is None:
        return None
    if not sync_ok(state):
        reason = state.get("error") or f"pull {state.get('pull')}, push {state.get('push')}"
        return (f"Engram memory sync for this project failed at {state.get('time')} ({reason}); memory from other "
                "machines may be missing. Run `agent-memory sync` to retry and see the error.")
    try:
        last = datetime.fromisoformat(str(state.get("last_ok") or state.get("time")))
        age = (datetime.now(timezone.utc) - last).total_seconds() / 3600
    except ValueError:
        return None
    if age > SYNC_STALE_HOURS:
        return (f"Engram memory sync for this project last succeeded {state.get('last_ok') or state.get('time')}, "
                f"over {SYNC_STALE_HOURS} h ago; a background sync starts with this session, `agent-memory sync` runs one now.")
    return None


def personal_sync_warning(root: Path) -> str | None:
    """One line when the personal store's last sync failed (it runs with every project sync)."""
    state = read_sync_state(root, PERSONAL_SYNC) if (root / "sync.json").exists() else None
    if state is None or sync_ok(state):
        return None
    reason = state.get("error") or f"pull {state.get('pull')}, push {state.get('push')}"
    return (f"Engram personal memory sync failed at {state.get('time')} ({reason}); personal notes from other "
            "machines may be missing. Run `agent-memory sync` to retry and see the error.")
