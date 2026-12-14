"""Mid-task checkpoints."""
from __future__ import annotations

import contextlib
import json
import math
import re
import time
from datetime import datetime
from pathlib import Path

import mux_shared

from . import ctx
from .backend import lane_backend, using
from .api import agent_name, lane_agent, mux_label, notify_failure, own_pane, own_pane_env, recorded_lane
from .config import CHECKPOINT_KINDS, CHECKPOINT_PATTERN, CHECKPOINT_PREFIX, LANE_NAME
from .errors import LaneError
from .remote import remote
from .state import rearm_command, state_path

SUMMARY = CHECKPOINT_KINDS[0]


def checkpoint_kind(value: object) -> str:
    """The kind a checkpoint line records: SUMMARY for none or one this copy does not know (config.CHECKPOINT_KINDS)."""
    return value if isinstance(value, str) and value in CHECKPOINT_KINDS else SUMMARY


def checkpoint_time(value: object) -> float | None:
    """A checkpoint line's `time` (record_checkpoint's local time with its offset) as a Unix epoch, None when
    absent or not a time."""
    if not isinstance(value, str) or not value.strip():
        return None
    try:
        stamp = datetime.strptime(value.strip(), "%Y-%m-%dT%H:%M:%S%z")
    except ValueError:
        try:
            stamp = datetime.fromisoformat(value.strip())
        except ValueError:
            return None
    with contextlib.suppress(OverflowError, OSError, ValueError):
        epoch = stamp.timestamp()
        return epoch if math.isfinite(epoch) else None
    return None


def logged_checkpoints(lane: str | None) -> list[tuple[str, str, float | None]]:
    """The lane's checkpoint log as (text, kind, time): a line without a kind (recorded before kinds), or one
    that is not JSON, is a summary; a time that is missing or unreadable is None."""
    logged: list[tuple[str, str, float | None]] = []
    if lane:
        with contextlib.suppress(OSError):
            for line in state_path(lane, ".checkpoints").read_text(errors="replace").splitlines():
                if not line.strip():
                    continue
                try:
                    entry = json.loads(line)
                except ValueError:
                    entry = None
                if isinstance(entry, dict) and "text" in entry:
                    logged.append((str(entry["text"]), checkpoint_kind(entry.get("kind")),
                                   checkpoint_time(entry.get("time"))))
                else:
                    logged.append((line.strip(), SUMMARY, None))
    return logged


def checkpoint_entries(spec: dict) -> tuple[list[tuple[str, str]], list[str]]:
    """(the lane's checkpoint log as (text, kind), the checkpoint file's matching lines), read on this machine."""
    logged = [(text, kind) for text, kind, _ in logged_checkpoints(spec.get("lane"))]
    return logged, checkpoint_file_lines(spec)


def checkpoint_file_lines(spec: dict) -> list[str]:
    """The --checkpoint-file's lines matching its pattern (no time: a file line has none)."""
    matched: list[str] = []
    if spec.get("file"):
        pattern = re.compile(spec.get("pattern") or CHECKPOINT_PATTERN)
        with contextlib.suppress(OSError):
            text = Path(spec["file"]).expanduser().read_text(encoding="utf-8-sig", errors="replace")
            matched = [line.strip() for line in text.splitlines() if pattern.search(line)]
    return matched


def checkpoint_counts(spec: dict) -> dict:
    """The baseline: how many checkpoints there are now; only later ones end a wait."""
    logged, matched = checkpoint_entries(spec)
    return {"log": len(logged), "lines": len(matched)}


def checkpoint_news(spec: dict) -> dict:
    """The counts now and the texts of the checkpoints recorded after the baseline in `spec`, with their
    kinds (`kinds`, one per text: a --checkpoint-file line is a summary) and the earliest lane-side time of
    those logged (`checkpoint_t`, a Unix epoch; None when none is known: a file line has no time)."""
    logged = logged_checkpoints(spec.get("lane"))
    matched = checkpoint_file_lines(spec)
    fresh = logged[int(spec.get("log") or 0):]
    lines = matched[int(spec.get("lines") or 0):]
    texts = [text for text, _, _ in fresh] + [CHECKPOINT_PREFIX.sub("", line) or line for line in lines]
    kinds = [kind for _, kind, _ in fresh] + [SUMMARY] * len(lines)
    times = [when for _, _, when in fresh if when is not None]
    return {"log": len(logged), "lines": len(matched), "texts": texts, "kinds": kinds,
            "checkpoint_t": min(times) if times else None}


def urgent_kinds(kinds: object) -> bool:
    """Whether these checkpoint kinds (a news's `kinds`; absent from an older lane engine's row) hold a
    question or an alert, which no watch batches."""
    return isinstance(kinds, list) and any(checkpoint_kind(kind) != SUMMARY for kind in kinds)


def new_checkpoints(lane: str, spec: dict) -> dict | None:
    """Checkpoints recorded after the baseline in `spec`, with the new counts and the lane's state now."""
    news = checkpoint_news(spec)
    if not news["texts"]:
        return None
    _, state, _ = lane_agent(lane)
    return {**news, "state": state or "unknown"}


def checkpoint_text(texts: list) -> str:
    return " | ".join(" ".join(str(text).split())[:500] for text in texts)[:1500] or "(empty)"


def checkpoint_spec(lane: str, options: dict | None, marker: dict, fresh: bool = False) -> tuple[dict | None, str]:
    """What this wait watches for checkpoints, with its baseline: (spec, note), spec None when off.

    The baseline comes from the send marker when it watched the same things, else it is counted
    now, on the lane's machine.
    """
    if options is None:
        return None, ""
    name = lane if LANE_NAME.fullmatch(lane) else None
    if not name:  # a pane ID: its agent name, which `start` set to the lane name
        with contextlib.suppress(LaneError, KeyError, TypeError):
            name = agent_name(lane)
    spec = {"lane": name, "file": options.get("file"), "pattern": options.get("pattern") or CHECKPOINT_PATTERN}
    if not spec["lane"] and not spec["file"]:
        return None, ""
    old = marker.get("checkpoints")
    if not fresh and isinstance(old, dict) and all(old.get(key) == spec[key] for key in ("lane", "file", "pattern")):
        return old, ""
    if ctx.MACHINE:
        counts = remote("checkpoints", "--marker", json.dumps(spec), timeout=60)
    else:
        counts = checkpoint_counts(spec)
    spec.update(log=int(counts.get("log") or 0), lines=int(counts.get("lines") or 0))
    return spec, ""


def checkpoint_message(lane: str, until_file: Path | None, found: dict, note: str) -> str:
    """A checkpoint ended the wait: its text, the lane's state and the re-arm command."""
    ctx.CHECKPOINTED = True
    text = checkpoint_text(found.get("texts") or [])
    return (f"{mux_label()} lane {lane}: CHECKPOINT {text} (still {found.get('state') or 'unknown'}); "
            f"re-arm: {rearm_command(lane, until_file)}.{note} The lane keeps working: act on the checkpoint, "
            "then re-arm.")


def checkpoint(text: str, kind: str = SUMMARY) -> int:
    """`lane checkpoint`, run by a lane in its own pane on whatever machine it runs on (on the
    multiplexer its start or mirror record names, when LOOMATIC_LANE names a lane recorded here). A remote
    lane's checkpoint goes to <lane>.checkpoints on its own machine, where the coordinator's remote watch and
    the `remote checkpoints` op read it. `kind` (summary, question, alert) is recorded with it."""
    named = mux_shared.lane_var()  # "" outside a named lane: the launcher's multiplexer
    with using(lane_backend(named) if named else None):
        return record_checkpoint(text, kind)


def record_checkpoint(text: str, kind: str = SUMMARY) -> int:
    try:
        pane = own_pane()["pane_id"]
    except LaneError:
        variable = "HERDR_PANE_ID" if mux_label() == "Herdr" else "REX_BLOCK"
        raise LaneError(f"not run from a {mux_label()} pane this machine's {mux_label()} knows ({variable}="
                        f"{own_pane_env() or '(unset)'}): only a lane records checkpoints, "
                        "in its own pane") from None
    name = None
    with contextlib.suppress(LaneError, KeyError, TypeError):
        name = agent_name(pane, local=True)
    if not (name and LANE_NAME.fullmatch(name)):
        name = recorded_lane(pane)
    if not name:
        raise LaneError(f"pane {pane} is not a lane: its agent has no lane name ({ctx.TOOL} start names a "
                        "lane's agent after the lane) and no lane record here (start or mirror record) names "
                        "it. A coordinator or an ordinary pane has no wait to wake.")
    path = state_path(name, ".checkpoints")
    path.parent.mkdir(parents=True, exist_ok=True)
    with path.open("a") as handle:
        handle.write(json.dumps({"time": time.strftime("%Y-%m-%dT%H:%M:%S%z"), "pane": pane, "kind": kind,
                                 "text": text}) + "\n")
    label = "checkpoint" if kind == SUMMARY else f"checkpoint ({kind})"
    failed = notify_failure(f"Lane {name}: {label}", text[:500], sound=False)
    print(f"{label} recorded for lane {name} in {path}"
          + ("" if failed is None else f" (the {mux_label()} notification failed: {failed})")
          + "; a wait armed on the lane wakes its coordinator. Keep working.")
    return 0
