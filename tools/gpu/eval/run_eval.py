#!/usr/bin/env python3
"""Run the GPU kits' agentic quality eval against a Pi model ID (any provider: colab/, vast/, azure/ or another).

Invokes `pi -p --no-session --mode json` in a fresh temporary directory per
(task, repeat), parses Pi's JSONL event stream, scores each run automatically,
writes a structured JSON report, and prints a summary table.

Standard library only; never modifies ~/.pi and requires no secrets.
"""
from __future__ import annotations

import argparse
import json
import os
import re
import shutil
import signal
import statistics
import subprocess
import sys
import tempfile
import time
import uuid
from dataclasses import dataclass, field
from datetime import datetime, timezone
from pathlib import Path
from typing import Any

EVAL_DIR = Path(__file__).resolve().parent
if str(EVAL_DIR) not in sys.path:
    sys.path.insert(0, str(EVAL_DIR))

from tasks import TASKS, Task, select_tasks, task_metadata  # noqa: E402

SCHEMA = 1
DEFAULT_THINKING = "high"
DEFAULT_REPEATS = 3
DEFAULT_TIMEOUT_S = 300.0
THINKING_LEVELS = ("off", "minimal", "low", "medium", "high", "xhigh", "max")
AGENTIC_TOOLS = "read,bash,edit,write"
_RUN_MARKER_ENV = "GPU_EVAL_RUN"


@dataclass
class ToolCallRecord:
    id: str
    name: str
    is_error: bool | None = None
    duration_ms: float | None = None

    def to_dict(self) -> dict[str, Any]:
        return {
            "id": self.id,
            "name": self.name,
            "is_error": self.is_error,
            "duration_ms": self.duration_ms,
        }


@dataclass
class ParsedStream:
    final_text: str = ""
    all_text: str = ""
    tool_calls: list[ToolCallRecord] = field(default_factory=list)
    thinking_blocks: int = 0
    thinking_chars: int = 0
    turns: int = 0
    tokens: dict[str, int] | None = None
    errors: list[str] = field(default_factory=list)
    retried_errors: list[str] = field(default_factory=list)
    fatal_error: bool = False
    stop_reason: str | None = None
    event_count: int = 0
    parse_errors: int = 0


def parse_pi_json_stream(raw_stdout: str) -> ParsedStream:
    """Parse Pi `--mode json` JSONL output into structured run telemetry.

    Follows Pi's JSON Event Stream specification (`docs/json.md` and `docs/message-types.md`):
    - splits strictly on LF (`\\n`) with optional trailing CR stripped;
    - prefers authoritative `message_end` messages over incremental `message_update` deltas;
    - collects both `final_text` and `all_text` across assistant turns (so rubrics see earlier prose);
    - enriches tool calls with `tool_execution_start` / `tool_execution_end`;
    - sums token usage across assistant turns when reported;
    - tracks transient errors recovered by auto-retry in `retried_errors`, marking a run fatal only
      if errors remain unrecovered, retry fails, the agent settles aborted, or the final stop reason
      is error/aborted/length.
    """
    parsed = ParsedStream()
    tool_map: dict[str, ToolCallRecord] = {}
    tool_order: list[str] = []

    def ensure_tool(call_id: str, name: str) -> ToolCallRecord:
        if call_id not in tool_map:
            rec = ToolCallRecord(id=call_id, name=name)
            tool_map[call_id] = rec
            tool_order.append(call_id)
        else:
            rec = tool_map[call_id]
            if name and not rec.name:
                rec.name = name
        return rec

    # Fallback accumulators used only if `message_end` never arrives (e.g. mid-stream crash).
    stream_text_blocks: dict[int, str] = {}
    stream_thinking_blocks: dict[int, str] = {}
    stream_usage: dict[str, Any] | None = None
    saw_assistant_end = False
    assistant_end_count = 0
    assistant_texts: list[str] = []

    # Errors are treated as pending until end-of-stream or recovery by a later retry/turn.
    pending_errors: list[str] = []
    retried_errors: list[str] = []
    hard_fatal_errors: list[str] = []

    def resolve_pending_errors() -> None:
        if pending_errors:
            retried_errors.extend(pending_errors)
            pending_errors.clear()

    usage_totals = {
        "input": 0,
        "output": 0,
        "cache_read": 0,
        "cache_write": 0,
        "reasoning": 0,
        "total": 0,
    }
    saw_usage = False
    saw_reasoning_usage = False

    def add_usage(usage: Any) -> None:
        nonlocal saw_usage, saw_reasoning_usage
        if not isinstance(usage, dict):
            return
        keys = ("input", "output", "cacheRead", "cacheWrite", "totalTokens", "reasoning")
        if not any(isinstance(usage.get(k), (int, float)) for k in keys):
            return
        saw_usage = True
        usage_totals["input"] += int(usage.get("input") or 0)
        usage_totals["output"] += int(usage.get("output") or 0)
        usage_totals["cache_read"] += int(usage.get("cacheRead") or 0)
        usage_totals["cache_write"] += int(usage.get("cacheWrite") or 0)
        usage_totals["total"] += int(usage.get("totalTokens") or 0)
        if isinstance(usage.get("reasoning"), (int, float)):
            saw_reasoning_usage = True
            usage_totals["reasoning"] += int(usage["reasoning"])

    for raw_line in raw_stdout.split("\n"):
        line = raw_line.rstrip("\r")
        if not line.strip():
            continue
        try:
            event = json.loads(line)
        except json.JSONDecodeError as exc:
            parsed.parse_errors += 1
            parsed.errors.append(f"malformed JSON event: {exc.msg}")
            continue
        if not isinstance(event, dict):
            continue
        parsed.event_count += 1
        etype = event.get("type")

        if etype == "message_update":
            if isinstance(event.get("usage"), dict):
                stream_usage = event["usage"]
            ame = event.get("assistantMessageEvent")
            if isinstance(ame, dict):
                atype = ame.get("type")
                cidx = int(ame.get("contentIndex", 0)) if isinstance(ame.get("contentIndex"), int) else 0
                if atype == "text_delta" and isinstance(ame.get("delta"), str):
                    stream_text_blocks[cidx] = stream_text_blocks.get(cidx, "") + ame["delta"]
                elif atype == "text_end" and isinstance(ame.get("content"), str):
                    stream_text_blocks[cidx] = ame["content"]
                elif atype == "thinking_delta" and isinstance(ame.get("delta"), str):
                    stream_thinking_blocks[cidx] = stream_thinking_blocks.get(cidx, "") + ame["delta"]
                elif atype == "thinking_end" and isinstance(ame.get("content"), str):
                    stream_thinking_blocks[cidx] = ame["content"]
                elif atype == "toolcall_start":
                    cid = str(ame.get("id") or f"idx_{cidx}")
                    ensure_tool(cid, str(ame.get("toolName") or ""))
                elif atype == "toolcall_end" and isinstance(ame.get("toolCall"), dict):
                    tc = ame["toolCall"]
                    cid = str(tc.get("id") or f"idx_{cidx}")
                    ensure_tool(cid, str(tc.get("name") or ""))
                elif atype == "error":
                    reason = ame.get("reason") or "error"
                    err_obj = ame.get("error")
                    msg = err_obj.get("errorMessage") if isinstance(err_obj, dict) else str(err_obj or reason)
                    pending_errors.append(f"stream error ({reason}): {msg}")

        elif etype == "message_end":
            msg = event.get("message")
            if not isinstance(msg, dict) or msg.get("role") != "assistant":
                continue
            saw_assistant_end = True
            assistant_end_count += 1
            stream_text_blocks.clear()
            stream_thinking_blocks.clear()
            stream_usage = None

            add_usage(msg.get("usage"))

            text_parts: list[str] = []
            content = msg.get("content")
            if isinstance(content, list):
                for idx, block in enumerate(content):
                    if not isinstance(block, dict):
                        continue
                    btype = block.get("type")
                    if btype == "text" and isinstance(block.get("text"), str):
                        text_parts.append(block["text"])
                    elif btype == "thinking":
                        parsed.thinking_blocks += 1
                        thinking_text = block.get("thinking")
                        if isinstance(thinking_text, str):
                            parsed.thinking_chars += len(thinking_text)
                    elif btype == "toolCall":
                        cid = str(block.get("id") or f"call_{assistant_end_count}_{idx}")
                        ensure_tool(cid, str(block.get("name") or ""))
            elif isinstance(content, str):
                text_parts.append(content)

            stop_reason = msg.get("stopReason")
            joined = "\n".join(part for part in text_parts if part)
            if joined:
                parsed.final_text = joined
                if stop_reason != "error":
                    assistant_texts.append(joined)

            if isinstance(stop_reason, str):
                parsed.stop_reason = stop_reason
                if stop_reason in ("error", "aborted"):
                    err_text = msg.get("errorMessage") or f"assistant stopped with stopReason={stop_reason}"
                    pending_errors.append(str(err_text))
                elif stop_reason == "length":
                    pending_errors.append("response truncated (stopReason=length)")
                else:
                    resolve_pending_errors()

        elif etype == "tool_execution_start":
            cid = str(event.get("toolCallId") or f"exec_{len(tool_order)}")
            ensure_tool(cid, str(event.get("toolName") or ""))

        elif etype == "tool_execution_end":
            cid = str(event.get("toolCallId") or f"exec_{len(tool_order)}")
            rec = ensure_tool(cid, str(event.get("toolName") or ""))
            if isinstance(event.get("isError"), bool):
                rec.is_error = event["isError"]
            if isinstance(event.get("durationMs"), (int, float)):
                rec.duration_ms = round(float(event["durationMs"]), 2)

        elif etype == "turn_end":
            parsed.turns += 1

        elif etype == "auto_retry_end":
            if event.get("success") is True:
                resolve_pending_errors()
            elif event.get("success") is False:
                final_err = event.get("finalError") or "auto-retry exhausted"
                hard_fatal_errors.append(f"retry failed: {final_err}")

        elif etype == "agent_settled":
            if event.get("aborted") is True:
                hard_fatal_errors.append("agent settled as aborted")

    if not saw_assistant_end:
        if stream_text_blocks:
            fallback_text = "\n".join(
                stream_text_blocks[i] for i in sorted(stream_text_blocks) if stream_text_blocks[i]
            )
            parsed.final_text = fallback_text
            if fallback_text:
                assistant_texts.append(fallback_text)
        if stream_thinking_blocks:
            parsed.thinking_blocks = len(stream_thinking_blocks)
            parsed.thinking_chars = sum(len(v) for v in stream_thinking_blocks.values())
        if stream_usage is not None:
            add_usage(stream_usage)

    parsed.all_text = "\n\n".join(assistant_texts)
    parsed.retried_errors = list(dict.fromkeys(retried_errors))

    if pending_errors or hard_fatal_errors or parsed.stop_reason in ("error", "aborted", "length"):
        parsed.errors.extend(pending_errors)
        parsed.errors.extend(hard_fatal_errors)
        parsed.fatal_error = True
    parsed.errors = list(dict.fromkeys(parsed.errors))

    if parsed.turns == 0 and assistant_end_count > 0:
        parsed.turns = assistant_end_count

    parsed.tool_calls = [tool_map[cid] for cid in tool_order]

    if saw_usage:
        tokens_out = {
            "input": usage_totals["input"],
            "output": usage_totals["output"],
            "cache_read": usage_totals["cache_read"],
            "cache_write": usage_totals["cache_write"],
            "total": usage_totals["total"] or (
                usage_totals["input"] + usage_totals["output"] + usage_totals["cache_read"] + usage_totals["cache_write"]
            ),
        }
        if saw_reasoning_usage:
            tokens_out["reasoning"] = usage_totals["reasoning"]
        parsed.tokens = tokens_out

    return parsed


def build_pi_command(pi_bin: str, model: str, thinking: str, task: Task) -> list[str]:
    """Construct the isolated `pi` CLI invocation for one task run."""
    cmd = [
        pi_bin,
        "-p",
        "--no-session",
        "--mode",
        "json",
        "--model",
        model,
        "--thinking",
        thinking,
        "--no-extensions",
        "--no-skills",
        "--no-prompt-templates",
        "--no-themes",
        "--no-context-files",
        "--offline",
    ]
    if task.no_tools:
        cmd.append("--no-tools")
    else:
        cmd.extend(["--tools", AGENTIC_TOOLS])
    for rel_file in task.attach_files:
        cmd.append(f"@{rel_file}")
    cmd.append(task.prompt)
    return cmd


def _terminate_process_group(proc: subprocess.Popen[str], grace_s: float = 0.5) -> None:
    """Terminate a process group launched with `start_new_session=True` (SIGTERM then SIGKILL)."""
    pgid = proc.pid
    try:
        os.killpg(pgid, signal.SIGTERM)
    except (ProcessLookupError, PermissionError):
        return
    deadline = time.monotonic() + grace_s
    while time.monotonic() < deadline:
        proc.poll()
        try:
            os.killpg(pgid, 0)
        except ProcessLookupError:
            return
        except PermissionError:
            # On macOS, killpg(..., 0) raises EPERM when only a zombie remains in the group.
            if proc.poll() is not None:
                try:
                    os.killpg(pgid, 0)
                except (ProcessLookupError, PermissionError):
                    return
        time.sleep(0.02)
    try:
        os.killpg(pgid, signal.SIGKILL)
    except (ProcessLookupError, PermissionError):
        pass


def _find_run_stray_pids(run_marker: str, workdir: Path) -> set[int]:
    """Find same-user PIDs left behind by a run via its env marker or scratch workdir cwd."""
    my_pid = os.getpid()
    my_uid = os.getuid()
    marker_token = f"{_RUN_MARKER_ENV}={run_marker}"
    resolved_wd = str(workdir.resolve()) if workdir.exists() else None
    pids: set[int] = set()

    proc_root = Path("/proc")
    if proc_root.is_dir():
        marker_bytes = marker_token.encode("utf-8")
        try:
            entries = list(proc_root.iterdir())
        except OSError:
            entries = []
        for entry in entries:
            if not entry.name.isdigit():
                continue
            pid = int(entry.name)
            if pid <= 1 or pid == my_pid:
                continue
            try:
                if entry.stat().st_uid != my_uid:
                    continue
            except OSError:
                continue
            matched = False
            try:
                env_bytes = (entry / "environ").read_bytes()
                if marker_bytes in env_bytes.split(b"\x00"):
                    matched = True
            except OSError:
                pass
            if not matched and resolved_wd is not None:
                try:
                    cwd = os.readlink(entry / "cwd")
                    if cwd == resolved_wd or cwd.startswith(resolved_wd + os.sep):
                        matched = True
                except OSError:
                    pass
            if matched:
                pids.add(pid)
        return pids

    # macOS / BSD: combine `ps -Eww` (catches non-SIP processes even after chdir)
    # with `lsof -d cwd` (catches SIP platform binaries like /bin/sleep whose env is hidden).
    try:
        ps_out = subprocess.run(
            ["ps", "-Eww", "-u", str(my_uid), "-o", "pid=,command="],
            stdin=subprocess.DEVNULL,
            stdout=subprocess.PIPE,
            stderr=subprocess.DEVNULL,
            text=True,
            encoding="utf-8",
            errors="replace",
            timeout=5.0,
            check=False,
        ).stdout
    except (OSError, subprocess.TimeoutExpired):
        ps_out = ""
    for line in ps_out.splitlines():
        if marker_token not in line:
            continue
        parts = line.strip().split(None, 1)
        if parts and parts[0].isdigit():
            pid = int(parts[0])
            if pid > 1 and pid != my_pid:
                pids.add(pid)

    if resolved_wd is not None:
        try:
            lsof_out = subprocess.run(
                ["lsof", "-n", "-P", "-a", "-u", str(my_uid), "-d", "cwd", "-F", "pn"],
                stdin=subprocess.DEVNULL,
                stdout=subprocess.PIPE,
                stderr=subprocess.DEVNULL,
                text=True,
                encoding="utf-8",
                errors="replace",
                timeout=5.0,
                check=False,
            ).stdout
        except (OSError, subprocess.TimeoutExpired):
            lsof_out = ""
        cur_pid: int | None = None
        for line in lsof_out.splitlines():
            if line.startswith("p") and line[1:].isdigit():
                cur_pid = int(line[1:])
            elif line.startswith("n") and cur_pid is not None:
                path = line[1:]
                if path == resolved_wd or path.startswith(resolved_wd + os.sep):
                    if cur_pid > 1 and cur_pid != my_pid:
                        pids.add(cur_pid)

    return pids


def _terminate_run_processes(run_marker: str, workdir: Path, grace_s: float = 0.5) -> None:
    """SIGTERM then SIGKILL any detached processes left behind by a single eval run."""
    my_pid = os.getpid()
    my_pgrp = os.getpgrp()

    def collect_targets() -> dict[int, int | None]:
        targets: dict[int, int | None] = {}
        for pid in _find_run_stray_pids(run_marker, workdir):
            if pid <= 1 or pid == my_pid:
                continue
            pgid: int | None = None
            try:
                pgid = os.getpgid(pid)
            except (ProcessLookupError, PermissionError):
                continue
            if pgid == my_pgrp:
                continue
            targets[pid] = pgid
        return targets

    def signal_targets(targets: dict[int, int | None], sig: int) -> None:
        pgids = {pg for pg in targets.values() if pg is not None and pg > 1 and pg != my_pgrp}
        for pid in targets:
            try:
                os.kill(pid, sig)
            except (ProcessLookupError, PermissionError):
                pass
        for pgid in pgids:
            try:
                os.killpg(pgid, sig)
            except (ProcessLookupError, PermissionError):
                pass

    targets = collect_targets()
    if not targets:
        return

    signal_targets(targets, signal.SIGTERM)
    deadline = time.monotonic() + grace_s
    while time.monotonic() < deadline:
        alive = False
        for pid in list(targets):
            try:
                os.kill(pid, 0)
                alive = True
            except ProcessLookupError:
                targets.pop(pid, None)
            except PermissionError:
                pass
        if not alive:
            return
        time.sleep(0.02)

    targets.update(collect_targets())
    if targets:
        signal_targets(targets, signal.SIGKILL)


def run_single(
    task: Task,
    repeat: int,
    *,
    pi_bin: str,
    model: str,
    thinking: str,
    timeout_s: float,
    scratch_root: Path,
) -> dict[str, Any]:
    """Run one `(task, repeat)` in a fresh scratch directory and return its scored record."""
    workdir = scratch_root / f"{task.id}-r{repeat}"
    workdir.mkdir(parents=True, exist_ok=True)
    task.setup(workdir)

    cmd = build_pi_command(pi_bin, model, thinking, task)
    run_marker = uuid.uuid4().hex
    proc_env = {**os.environ, _RUN_MARKER_ENV: run_marker}
    start = time.monotonic()
    exit_code: int | None = None
    timed_out = False
    raw_stdout = ""
    raw_stderr = ""
    launch_error: str | None = None

    proc: subprocess.Popen[str] | None = None
    try:
        proc = subprocess.Popen(
            cmd,
            cwd=workdir,
            env=proc_env,
            stdin=subprocess.DEVNULL,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            encoding="utf-8",
            errors="replace",
            start_new_session=True,
        )
        try:
            raw_stdout, raw_stderr = proc.communicate(timeout=timeout_s)
            exit_code = proc.returncode
        except subprocess.TimeoutExpired as exc:
            timed_out = True
            _terminate_process_group(proc)
            _terminate_run_processes(run_marker, workdir)
            try:
                raw_stdout, raw_stderr = proc.communicate(timeout=2.0)
            except subprocess.TimeoutExpired:
                if isinstance(exc.stdout, bytes):
                    raw_stdout = exc.stdout.decode("utf-8", "replace")
                elif isinstance(exc.stdout, str):
                    raw_stdout = exc.stdout
                if isinstance(exc.stderr, bytes):
                    raw_stderr = exc.stderr.decode("utf-8", "replace")
                elif isinstance(exc.stderr, str):
                    raw_stderr = exc.stderr
    except OSError as exc:
        launch_error = f"failed to launch {pi_bin!r}: {exc}"
    finally:
        if proc is not None:
            _terminate_process_group(proc)
            if proc.poll() is None:
                try:
                    proc.wait(timeout=1.0)
                except subprocess.TimeoutExpired:
                    pass
        _terminate_run_processes(run_marker, workdir)

    wall_s = round(time.monotonic() - start, 3)
    parsed = parse_pi_json_stream(raw_stdout)

    errors = list(parsed.errors)
    fatal = parsed.fatal_error
    if launch_error is not None:
        errors.append(launch_error)
        fatal = True
    if timed_out:
        errors.append(f"timeout after {timeout_s:g}s")
        fatal = True
    elif exit_code is not None and exit_code != 0:
        stderr_tail = " ".join(raw_stderr.strip().split())[-240:]
        err_msg = f"pi exited {exit_code}" + (f": {stderr_tail}" if stderr_tail else "")
        errors.append(err_msg)
        fatal = True

    error_summary = "; ".join(dict.fromkeys(errors)) if errors else None

    if fatal:
        passed = False
        reason = error_summary or "execution error"
    else:
        result = task.check(parsed.all_text, workdir)
        passed = result.passed
        reason = result.detail

    return {
        "task": task.id,
        "category": task.category,
        "repeat": repeat,
        "pass": passed,
        "reason": reason,
        "wall_s": wall_s,
        "exit_code": exit_code,
        "turns": parsed.turns,
        "tool_calls": [tc.to_dict() for tc in parsed.tool_calls],
        "tool_call_count": len(parsed.tool_calls),
        "thinking_blocks": parsed.thinking_blocks,
        "thinking_chars": parsed.thinking_chars,
        "tokens": parsed.tokens,
        "stop_reason": parsed.stop_reason,
        "final_text": parsed.final_text,
        "all_text": parsed.all_text,
        "error": error_summary,
        "retried_errors": parsed.retried_errors,
    }


def summarize_runs(tasks: list[Task], runs: list[dict[str, Any]]) -> dict[str, Any]:
    """Compute aggregate scores and median timings per task, per category, and overall."""
    by_task: dict[str, dict[str, Any]] = {}
    by_category_raw: dict[str, list[dict[str, Any]]] = {}

    for task in tasks:
        task_runs = [r for r in runs if r["task"] == task.id]
        passed = sum(1 for r in task_runs if r["pass"])
        total = len(task_runs)
        walls = [float(r["wall_s"]) for r in task_runs]
        tools = [int(r["tool_call_count"]) for r in task_runs]
        err_count = sum(1 for r in task_runs if r["error"])
        by_task[task.id] = {
            "category": task.category,
            "passed": passed,
            "total": total,
            "pass_rate": round(passed / total, 4) if total else 0.0,
            "median_wall_s": round(statistics.median(walls), 3) if walls else None,
            "median_tool_calls": round(float(statistics.median(tools)), 2) if tools else None,
            "errors": err_count,
            "expected": task.expected_doc,
        }
        by_category_raw.setdefault(task.category, []).extend(task_runs)

    by_category: dict[str, dict[str, Any]] = {}
    for cat, cat_runs in by_category_raw.items():
        passed = sum(1 for r in cat_runs if r["pass"])
        total = len(cat_runs)
        by_category[cat] = {
            "passed": passed,
            "total": total,
            "pass_rate": round(passed / total, 4) if total else 0.0,
        }

    total_runs = len(runs)
    passed_runs = sum(1 for r in runs if r["pass"])
    all_walls = [float(r["wall_s"]) for r in runs]
    all_tools = [int(r["tool_call_count"]) for r in runs]
    tasks_all_passed = sum(1 for info in by_task.values() if info["total"] > 0 and info["passed"] == info["total"])

    return {
        "total_runs": total_runs,
        "passed_runs": passed_runs,
        "pass_rate": round(passed_runs / total_runs, 4) if total_runs else 0.0,
        "tasks_all_passed": tasks_all_passed,
        "tasks_total": len(tasks),
        "median_wall_s": round(statistics.median(all_walls), 3) if all_walls else None,
        "median_tool_calls": round(float(statistics.median(all_tools)), 2) if all_tools else None,
        "error_runs": sum(1 for r in runs if r["error"]),
        "by_category": by_category,
        "by_task": by_task,
    }


def format_summary_table(report: dict[str, Any], out_path: Path) -> str:
    """Format a compact aligned summary table for terminal output."""
    summary = report["summary"]
    lines = [
        f"Model: {report['model']}  Thinking: {report['thinking']}  Repeats: {report['repeats']}",
        "",
        f"{'Task':<20} {'Category':<14} {'Score':>7} {'Rate':>6} {'Med s':>8} {'Tools':>6} {'Err':>4}",
        "-" * 71,
    ]
    for task_id, info in summary["by_task"].items():
        score = f"{info['passed']}/{info['total']}"
        rate = f"{info['pass_rate'] * 100:5.0f}%"
        med_s = f"{info['median_wall_s']:7.1f}s" if info["median_wall_s"] is not None else "       -"
        tools = f"{info['median_tool_calls']:6.1f}" if info["median_tool_calls"] is not None else "     -"
        lines.append(
            f"{task_id:<20} {info['category']:<14} {score:>7} {rate:>6} {med_s:>8} {tools:>6} {info['errors']:>4}"
        )
    lines.append("-" * 71)
    tot_score = f"{summary['passed_runs']}/{summary['total_runs']}"
    tot_rate = f"{summary['pass_rate'] * 100:5.0f}%"
    tot_med = f"{summary['median_wall_s']:7.1f}s" if summary["median_wall_s"] is not None else "       -"
    tot_tools = f"{summary['median_tool_calls']:6.1f}" if summary["median_tool_calls"] is not None else "     -"
    lines.append(
        f"{'TOTAL':<20} {'':<14} {tot_score:>7} {tot_rate:>6} {tot_med:>8} {tot_tools:>6} {summary['error_runs']:>4}"
    )
    lines.append("")
    cat_parts = [
        f"{cat} {info['passed']}/{info['total']}"
        for cat, info in summary["by_category"].items()
    ]
    lines.append("Categories: " + " | ".join(cat_parts))
    lines.append(f"Report: {out_path}")
    return "\n".join(lines)


def default_report_path(model: str) -> Path:
    slug = re.sub(r"[^A-Za-z0-9._-]+", "-", model).strip("-") or "model"
    stamp = datetime.now(timezone.utc).strftime("%Y%m%dT%H%M%SZ")
    return Path(tempfile.gettempdir()) / f"gpu-eval-{slug}-{stamp}.json"


def run_eval(
    *,
    model: str,
    thinking: str = DEFAULT_THINKING,
    repeats: int = DEFAULT_REPEATS,
    tasks: list[Task] | None = None,
    timeout_s: float = DEFAULT_TIMEOUT_S,
    pi_bin: str = "pi",
    out_path: Path | None = None,
    quiet: bool = False,
) -> tuple[dict[str, Any], Path]:
    """Execute the full evaluation suite and write the JSON report."""
    selected = list(TASKS) if tasks is None else tasks
    if repeats < 1:
        raise ValueError(f"repeats must be >= 1, got {repeats}")
    if timeout_s <= 0:
        raise ValueError(f"timeout must be > 0, got {timeout_s}")

    started_at = datetime.now(timezone.utc).isoformat(timespec="seconds")
    runs: list[dict[str, Any]] = []

    with tempfile.TemporaryDirectory(prefix="gpu-eval-work-") as raw_root:
        scratch_root = Path(raw_root)
        for task in selected:
            for repeat in range(1, repeats + 1):
                if not quiet:
                    print(f"[gpu-eval] {task.id} (run {repeat}/{repeats})...", file=sys.stderr, flush=True)
                record = run_single(
                    task,
                    repeat,
                    pi_bin=pi_bin,
                    model=model,
                    thinking=thinking,
                    timeout_s=timeout_s,
                    scratch_root=scratch_root,
                )
                runs.append(record)
                if not quiet:
                    status = "PASS" if record["pass"] else "FAIL"
                    print(
                        f"[gpu-eval] {task.id} #{repeat}: {status} ({record['wall_s']:.1f}s, "
                        f"tools={record['tool_call_count']}): {record['reason']}",
                        file=sys.stderr,
                        flush=True,
                    )

    finished_at = datetime.now(timezone.utc).isoformat(timespec="seconds")
    summary = summarize_runs(selected, runs)
    report: dict[str, Any] = {
        "schema": SCHEMA,
        "started_at": started_at,
        "finished_at": finished_at,
        "model": model,
        "thinking": thinking,
        "repeats": repeats,
        "timeout_s": timeout_s,
        "summary": summary,
        "runs": runs,
    }

    target = out_path if out_path is not None else default_report_path(model)
    target.parent.mkdir(parents=True, exist_ok=True)
    target.write_text(json.dumps(report, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
    return report, target


def parse_positive_int(value: str) -> int:
    try:
        parsed = int(value)
    except ValueError as exc:
        raise argparse.ArgumentTypeError(f"expected positive integer, got {value!r}") from exc
    if parsed < 1:
        raise argparse.ArgumentTypeError(f"expected >= 1, got {value!r}")
    return parsed


def parse_positive_float(value: str) -> float:
    try:
        parsed = float(value)
    except ValueError as exc:
        raise argparse.ArgumentTypeError(f"expected positive number, got {value!r}") from exc
    if parsed <= 0:
        raise argparse.ArgumentTypeError(f"expected > 0, got {value!r}")
    return parsed


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        description="Run the GPU kits' agentic quality eval against a Pi model ID (any provider).",
    )
    parser.add_argument("--model", help="Pi model ID (e.g. vast/qwen4-35b-a3b-heretic-q8, azure/..., colab/...)")
    parser.add_argument(
        "--thinking",
        default=DEFAULT_THINKING,
        choices=THINKING_LEVELS,
        help=f"Pi thinking level (default: {DEFAULT_THINKING})",
    )
    parser.add_argument(
        "--repeats",
        type=parse_positive_int,
        default=DEFAULT_REPEATS,
        help=f"Runs per task (default: {DEFAULT_REPEATS})",
    )
    parser.add_argument(
        "--tasks",
        action="append",
        help="Task IDs to run (comma-separated or repeatable; default: all)",
    )
    parser.add_argument(
        "--out",
        type=Path,
        help="Path to write the JSON report (default: temporary file in TMPDIR)",
    )
    parser.add_argument(
        "--timeout",
        type=parse_positive_float,
        default=DEFAULT_TIMEOUT_S,
        help=f"Per-run timeout in seconds (default: {DEFAULT_TIMEOUT_S:g})",
    )
    parser.add_argument(
        "--pi-bin",
        default="pi",
        help="Pi executable name or path (default: pi on PATH)",
    )
    parser.add_argument(
        "--quiet",
        action="store_true",
        help="Suppress per-run progress lines on stderr",
    )
    parser.add_argument(
        "--list-tasks",
        action="store_true",
        help="List all eval tasks with categories and expected answers, then exit",
    )
    return parser


def main(argv: list[str] | None = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)

    if args.list_tasks:
        for item in task_metadata():
            mode = "no-tools" if item["no_tools"] else "agentic"
            print(f"{item['id']:<20} [{item['category']:<14}] ({mode})  expected: {item['expected']}")
            print(f"  {item['description']}")
        return 0

    if not args.model:
        parser.error("--model is required unless --list-tasks is passed")

    try:
        selected = select_tasks(args.tasks)
    except ValueError as exc:
        parser.error(str(exc))

    if shutil.which(args.pi_bin) is None and not (os.path.sep in args.pi_bin and Path(args.pi_bin).is_file()):
        print(f"[gpu-eval] error: Pi executable {args.pi_bin!r} not found on PATH", file=sys.stderr)
        return 2

    report, out_path = run_eval(
        model=args.model,
        thinking=args.thinking,
        repeats=args.repeats,
        tasks=selected,
        timeout_s=args.timeout,
        pi_bin=args.pi_bin,
        out_path=args.out,
        quiet=args.quiet,
    )
    print(format_summary_table(report, out_path))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
