#!/usr/bin/env python3
"""Hermetic checks for tools/gpu/eval: determinism, checkers, Pi JSON stream parser, and fake-pi E2E."""
from __future__ import annotations

import csv
import hashlib
import json
import math
import os
import select
import signal
import shutil
import statistics
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

from gate_python import system_path
from loomatic_testkit.environment import hermetic_env, source_environment

REPO = Path(__file__).resolve().parents[3]
EVAL_DIR = REPO / "tools/gpu/eval"
RUNNER = EVAL_DIR / "run_eval.py"

import run_eval  # noqa: E402
import tasks  # noqa: E402


def tree_digest(root: Path) -> dict[str, str]:
    """Map relative file path -> sha256 hex digest for every file under root."""
    out: dict[str, str] = {}
    for path in sorted(p for p in root.rglob("*") if p.is_file()):
        rel = path.relative_to(root).as_posix()
        out[rel] = hashlib.sha256(path.read_bytes()).hexdigest()
    return out


def process_is_reaped(pid: int) -> bool:
    """Whether `pid` is absent or only a zombie, on Linux or macOS."""
    proc_stat = Path(f"/proc/{pid}/stat")
    if proc_stat.is_file():
        try:
            state = proc_stat.read_text(encoding="utf-8").rsplit(")", 1)[1].split(maxsplit=1)[0]
        except (OSError, IndexError):
            return not proc_stat.exists()
        return state == "Z"

    try:
        stat = subprocess.run(
            ["ps", "-o", "stat=", "-p", str(pid)],
            stdin=subprocess.DEVNULL,
            stdout=subprocess.PIPE,
            stderr=subprocess.DEVNULL,
            text=True,
            encoding="utf-8",
            errors="replace",
            timeout=1.0,
            check=False,
        ).stdout.strip()
    except (OSError, subprocess.TimeoutExpired):
        return False
    return not stat or stat.startswith("Z")


def wait_for_process_reaped(pid: int, timeout_s: float = 2.0) -> bool:
    """Poll a bounded interval for a dead or zombie process."""
    deadline = time.monotonic() + timeout_s
    while True:
        if process_is_reaped(pid):
            return True
        if time.monotonic() >= deadline:
            return False
        time.sleep(0.02)


def make_pi_stream(
    *,
    final_text: str,
    model: str = "vast/qwen4-35b-a3b-heretic-q8",
    thinking_text: str = "Inspecting workspace files carefully.",
    tool_turn_text: str | None = None,
    tool_calls: list[tuple[str, str, dict[str, object], bool, int]] | None = None,
    stop_reason: str = "stop",
    error_message: str | None = None,
    include_usage: bool = True,
    cwd: str = "/tmp/eval-scratch",
) -> str:
    """Build a realistic Pi 1.8.0 `--mode json` JSONL stream matching `docs/json.md` & `docs/message-types.md`."""
    events: list[dict[str, object]] = [
        {"type": "session", "version": 3, "id": "sess-test-1", "timestamp": "2026-12-05T15:00:00.000Z", "cwd": cwd},
        {"type": "agent_start"},
    ]
    ts = 1796482800000
    events.append({"type": "turn_start"})
    events.append({"type": "message_start", "message": {"role": "system", "content": "You are a coding assistant.", "timestamp": ts}})
    events.append({"type": "message_end", "message": {"role": "system", "content": "You are a coding assistant.", "timestamp": ts}})
    user_content = [{"type": "text", "text": "Solve task"}]
    events.append({"type": "message_start", "message": {"role": "user", "content": user_content, "timestamp": ts}})
    events.append({"type": "message_end", "message": {"role": "user", "content": user_content, "timestamp": ts}})

    if tool_calls:
        first_usage = {
            "input": 1200, "output": 140, "cacheRead": 0, "cacheWrite": 0, "reasoning": 90,
            "totalTokens": 1340, "cost": {"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0, "total": 0},
        }
        content_blocks: list[dict[str, object]] = []
        if thinking_text:
            content_blocks.append({"type": "thinking", "thinking": thinking_text})
        if tool_turn_text:
            content_blocks.append({"type": "text", "text": tool_turn_text})
        for call_id, name, args, _is_err, _dur in tool_calls:
            content_blocks.append({"type": "toolCall", "id": call_id, "name": name, "arguments": args})
        assistant_tool_msg: dict[str, object] = {
            "role": "assistant",
            "content": content_blocks,
            "api": "openai-completions",
            "provider": "vast",
            "model": model,
            "stopReason": "toolUse",
            "timestamp": ts + 100,
        }
        if include_usage:
            assistant_tool_msg["usage"] = first_usage
        events.append({"type": "message_start", "message": {**assistant_tool_msg, "content": [], "stopReason": "pending"}})
        cidx = 0
        if thinking_text:
            events.append({
                "type": "message_update",
                "usage": first_usage if include_usage else {},
                "assistantMessageEvent": {"type": "thinking_start", "contentIndex": cidx},
            })
            events.append({
                "type": "message_update",
                "usage": first_usage if include_usage else {},
                "assistantMessageEvent": {"type": "thinking_delta", "contentIndex": cidx, "delta": thinking_text},
            })
            events.append({
                "type": "message_update",
                "usage": first_usage if include_usage else {},
                "assistantMessageEvent": {"type": "thinking_end", "contentIndex": cidx, "content": thinking_text},
            })
            cidx += 1
        if tool_turn_text:
            events.append({
                "type": "message_update",
                "usage": first_usage if include_usage else {},
                "assistantMessageEvent": {"type": "text_start", "contentIndex": cidx},
            })
            events.append({
                "type": "message_update",
                "usage": first_usage if include_usage else {},
                "assistantMessageEvent": {"type": "text_delta", "contentIndex": cidx, "delta": tool_turn_text},
            })
            events.append({
                "type": "message_update",
                "usage": first_usage if include_usage else {},
                "assistantMessageEvent": {"type": "text_end", "contentIndex": cidx, "content": tool_turn_text},
            })
            cidx += 1
        for call_id, name, args, _is_err, _dur in tool_calls:
            events.append({
                "type": "message_update",
                "usage": first_usage if include_usage else {},
                "assistantMessageEvent": {"type": "toolcall_start", "contentIndex": cidx, "id": call_id, "toolName": name},
            })
            events.append({
                "type": "message_update",
                "usage": first_usage if include_usage else {},
                "assistantMessageEvent": {
                    "type": "toolcall_end",
                    "contentIndex": cidx,
                    "toolCall": {"type": "toolCall", "id": call_id, "name": name, "arguments": args},
                },
            })
            cidx += 1
        events.append({"type": "message_end", "message": assistant_tool_msg})

        tool_results: list[dict[str, object]] = []
        for call_id, name, args, is_err, dur_ms in tool_calls:
            events.append({"type": "tool_execution_start", "toolCallId": call_id, "toolName": name, "args": args})
            result_obj = {"content": [{"type": "text", "text": "ok"}], "details": {}}
            events.append({
                "type": "tool_execution_end",
                "toolCallId": call_id,
                "toolName": name,
                "result": result_obj,
                "isError": is_err,
                "durationMs": dur_ms,
            })
            tr_msg = {
                "role": "toolResult",
                "toolCallId": call_id,
                "toolName": name,
                "content": [{"type": "text", "text": "ok"}],
                "isError": is_err,
                "timestamp": ts + 200,
            }
            events.append({"type": "message_start", "message": tr_msg})
            events.append({"type": "message_end", "message": tr_msg})
            tool_results.append(tr_msg)

        events.append({"type": "turn_end", "message": assistant_tool_msg, "toolResults": tool_results})
        events.append({"type": "turn_start"})

    final_usage = {
        "input": 1500, "output": 180, "cacheRead": 1100, "cacheWrite": 0, "reasoning": 100,
        "totalTokens": 2780, "cost": {"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0, "total": 0},
    }
    final_blocks: list[dict[str, object]] = []
    if thinking_text and not tool_calls:
        final_blocks.append({"type": "thinking", "thinking": thinking_text})
    if final_text:
        final_blocks.append({"type": "text", "text": final_text})

    final_msg: dict[str, object] = {
        "role": "assistant",
        "content": final_blocks,
        "api": "openai-completions",
        "provider": "vast",
        "model": model,
        "stopReason": stop_reason,
        "timestamp": ts + 400,
    }
    if include_usage:
        final_msg["usage"] = final_usage
    if error_message is not None:
        final_msg["errorMessage"] = error_message

    events.append({"type": "message_start", "message": {**final_msg, "content": [], "stopReason": "pending"}})
    if final_text:
        text_idx = len(final_blocks) - 1
        events.append({
            "type": "message_update",
            "usage": final_usage if include_usage else {},
            "assistantMessageEvent": {"type": "text_start", "contentIndex": text_idx},
        })
        events.append({
            "type": "message_update",
            "usage": final_usage if include_usage else {},
            "assistantMessageEvent": {"type": "text_delta", "contentIndex": text_idx, "delta": final_text},
        })
        events.append({
            "type": "message_update",
            "usage": final_usage if include_usage else {},
            "assistantMessageEvent": {"type": "text_end", "contentIndex": text_idx, "content": final_text},
        })
    events.append({"type": "message_end", "message": final_msg})
    events.append({"type": "turn_end", "message": final_msg, "toolResults": []})
    events.append({"type": "agent_end", "messages": [final_msg], "willRetry": False})
    events.append({"type": "agent_settled", "aborted": stop_reason == "aborted"})
    return "".join(json.dumps(ev) + "\n" for ev in events)


def make_pi_retry_stream(
    *,
    transient_error: str = '502: {"message":"simulated upstream failure"}',
    final_text: str = "ANSWER: android",
    succeed: bool = True,
    cwd: str = "/tmp/eval-scratch",
) -> str:
    """Build a Pi 1.8.0-shaped stream reproducing transient error -> auto-retry -> success/failure."""
    ts = 1796482800000
    err_msg = {
        "role": "assistant",
        "content": [],
        "api": "openai-completions",
        "provider": "vast",
        "model": "vast/fake",
        "stopReason": "error",
        "errorMessage": transient_error,
        "timestamp": ts + 100,
    }
    events: list[dict[str, object]] = [
        {"type": "session", "version": 3, "id": "sess-retry-1", "timestamp": "2026-12-05T15:58:00.000Z", "cwd": cwd},
        {"type": "agent_start"},
        {"type": "turn_start"},
        {"type": "message_start", "message": {"role": "system", "content": "You are a coding assistant.", "timestamp": ts}},
        {"type": "message_end", "message": {"role": "system", "content": "You are a coding assistant.", "timestamp": ts}},
        {"type": "message_start", "message": {"role": "user", "content": [{"type": "text", "text": "Solve task"}], "timestamp": ts}},
        {"type": "message_end", "message": {"role": "user", "content": [{"type": "text", "text": "Solve task"}], "timestamp": ts}},
        {"type": "message_start", "message": err_msg},
        {"type": "message_end", "message": err_msg},
        {"type": "turn_end", "message": err_msg, "toolResults": []},
        {"type": "agent_end", "messages": [err_msg], "willRetry": True},
        {"type": "auto_retry_start", "attempt": 1, "maxAttempts": 2, "delayMs": 100, "errorMessage": transient_error},
        {"type": "entry_appended"},
        {"type": "agent_start"},
        {"type": "turn_start"},
    ]
    if succeed:
        ok_usage = {"input": 420, "output": 35, "cacheRead": 0, "cacheWrite": 0, "totalTokens": 455}
        ok_msg = {
            "role": "assistant",
            "content": [{"type": "text", "text": final_text}],
            "api": "openai-completions",
            "provider": "vast",
            "model": "vast/fake",
            "usage": ok_usage,
            "stopReason": "stop",
            "timestamp": ts + 300,
        }
        events.extend([
            {"type": "message_start", "message": {**ok_msg, "content": [], "stopReason": "pending"}},
            {"type": "message_update", "usage": ok_usage,
             "assistantMessageEvent": {"type": "text_delta", "contentIndex": 0, "delta": final_text}},
            {"type": "message_end", "message": ok_msg},
            {"type": "auto_retry_end", "success": True, "attempt": 1},
            {"type": "turn_end", "message": ok_msg, "toolResults": []},
            {"type": "agent_end", "messages": [ok_msg], "willRetry": False},
            {"type": "agent_settled", "aborted": False},
        ])
    else:
        events.extend([
            {"type": "message_start", "message": err_msg},
            {"type": "message_end", "message": err_msg},
            {"type": "auto_retry_end", "success": False, "attempt": 2, "finalError": transient_error},
            {"type": "turn_end", "message": err_msg, "toolResults": []},
            {"type": "agent_end", "messages": [err_msg], "willRetry": False},
            {"type": "agent_settled", "aborted": False},
        ])
    return "".join(json.dumps(ev) + "\n" for ev in events)


FAKE_PI_SCRIPT = r"""#!/usr/bin/env python3
import json
import os
import select
import subprocess
import sys
import time
from pathlib import Path

eval_dir = os.environ["FAKE_EVAL_DIR"]

log_path = Path(os.environ["FAKE_PI_LOG"])
plan = json.loads(Path(os.environ["FAKE_PI_PLAN"]).read_text(encoding="utf-8"))
cwd = Path.cwd()
run_name = cwd.name  # "<task_id>-r<repeat>"
task_id, rep_part = run_name.rsplit("-r", 1)
repeat = int(rep_part)

with log_path.open("a", encoding="utf-8") as handle:
    handle.write(json.dumps({"cwd": str(cwd), "task": task_id, "repeat": repeat, "argv": sys.argv[1:]}) + "\n")

mode = plan.get(f"{task_id}:{repeat}", plan.get(task_id, "pass"))


def record_grandchild_pid(pid: int) -> None:
    pid_log = os.environ.get("FAKE_PI_GRANDCHILD_LOG")
    if pid_log:
        with Path(pid_log).open("a", encoding="utf-8") as h:
            h.write(json.dumps({"task": task_id, "repeat": repeat, "mode": mode, "pid": pid}) + "\n")


def start_sigterm_ignoring_grandchild(*, detached: bool, chdir: bool) -> tuple[subprocess.Popen[bytes], int]:
    ready_read, ready_write = os.pipe()
    env = dict(os.environ)
    env["FAKE_PI_READY_FD"] = str(ready_write)
    child_code = "import os, signal, time; signal.signal(signal.SIGTERM, signal.SIG_IGN); "
    if chdir:
        child_code += "os.chdir('/tmp'); "
    child_code += "os.write(int(os.environ['FAKE_PI_READY_FD']), b'1'); time.sleep(30)"
    try:
        child = subprocess.Popen(
            [sys.executable, "-c", child_code],
            stdin=subprocess.DEVNULL,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            start_new_session=detached,
            pass_fds=(ready_write,),
            env=env,
        )
    finally:
        os.close(ready_write)
    return child, ready_read


def wait_for_grandchild_ready(ready_read: int) -> None:
    try:
        readable, _, _ = select.select([ready_read], [], [], 5.0)
        if not readable or os.read(ready_read, 1) != b"1":
            raise RuntimeError("SIGTERM-ignoring grandchild did not become ready")
    finally:
        os.close(ready_read)


if mode == "timeout":
    time.sleep(5.0)
    sys.exit(0)

if mode == "timeout_grandchild":
    child = subprocess.Popen(["sleep", "30"])
    record_grandchild_pid(child.pid)
    time.sleep(30.0)
    sys.exit(0)

if mode == "timeout_grandchild_sigterm_ign":
    child, ready_read = start_sigterm_ignoring_grandchild(detached=False, chdir=False)
    record_grandchild_pid(child.pid)
    wait_for_grandchild_ready(ready_read)
    time.sleep(30.0)
    sys.exit(0)

if mode == "leftover_grandchild":
    child = subprocess.Popen(
        ["sleep", "30"],
        stdin=subprocess.DEVNULL,
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
    )
    record_grandchild_pid(child.pid)

if mode == "leftover_grandchild_detached":
    child = subprocess.Popen(
        ["sleep", "30"],
        stdin=subprocess.DEVNULL,
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
        start_new_session=True,
    )
    record_grandchild_pid(child.pid)

if mode == "leftover_grandchild_detached_chdir_sigterm_ign":
    child, ready_read = start_sigterm_ignoring_grandchild(detached=True, chdir=True)
    record_grandchild_pid(child.pid)
    wait_for_grandchild_ready(ready_read)

if mode == "exit_fail":
    sys.stderr.write("fatal: simulated pi crash\n")
    sys.exit(3)

sys.path.insert(0, eval_dir)
import tasks  # noqa: E402

task = tasks.TASK_MAP[task_id]

if mode in (
    "pass",
    "retry_then_pass",
    "leftover_grandchild",
    "leftover_grandchild_detached",
    "leftover_grandchild_detached_chdir_sigterm_ign",
) and task.reference_apply is not None:
    task.reference_apply(cwd)

# Build a realistic Pi 1.8.0 JSON event stream matching docs/json.md.
def emit(obj):
    sys.stdout.write(json.dumps(obj) + "\n")
    sys.stdout.flush()

emit({"type": "session", "version": 3, "id": f"sess-{run_name}", "timestamp": "2026-12-05T15:00:00.000Z", "cwd": str(cwd)})
emit({"type": "agent_start"})
emit({"type": "turn_start"})
emit({"type": "message_start", "message": {"role": "system", "content": "You are a coding assistant.", "timestamp": 1796482800000}})
emit({"type": "message_end", "message": {"role": "system", "content": "You are a coding assistant.", "timestamp": 1796482800000}})
user_content = [{"type": "text", "text": sys.argv[-1]}]
emit({"type": "message_start", "message": {"role": "user", "content": user_content, "timestamp": 1796482800000}})
emit({"type": "message_end", "message": {"role": "user", "content": user_content, "timestamp": 1796482800000}})

usage1 = {"input": 800, "output": 120, "cacheRead": 0, "cacheWrite": 0, "reasoning": 80, "totalTokens": 920,
          "cost": {"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0, "total": 0}}
usage2 = {"input": 950, "output": 160, "cacheRead": 700, "cacheWrite": 0, "reasoning": 90, "totalTokens": 1810,
          "cost": {"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0, "total": 0}}

if mode == "retry_then_pass":
    transient_err = '502: {"message":"simulated upstream failure"}'
    err_msg = {
        "role": "assistant", "content": [], "api": "openai-completions", "provider": "vast", "model": "fake",
        "stopReason": "error", "errorMessage": transient_err, "timestamp": 1796482800050,
    }
    emit({"type": "message_start", "message": err_msg})
    emit({"type": "message_end", "message": err_msg})
    emit({"type": "turn_end", "message": err_msg, "toolResults": []})
    emit({"type": "agent_end", "messages": [err_msg], "willRetry": True})
    emit({"type": "auto_retry_start", "attempt": 1, "maxAttempts": 2, "delayMs": 100, "errorMessage": transient_err})
    emit({"type": "entry_appended"})
    emit({"type": "agent_start"})
    emit({"type": "turn_start"})

if not task.no_tools:
    call_id = f"call_{task_id}_{repeat}"
    tool_blocks = [
        {"type": "thinking", "thinking": f"Exploring workspace for {task_id}."},
    ]
    if mode == "tool_turn_explanation":
        tool_blocks.append({
            "type": "text",
            "text": "The CSV has no agent or assignee column, so this cannot be determined. Let me confirm the header.",
        })
    tool_blocks.append({"type": "toolCall", "id": call_id, "name": "bash", "arguments": {"command": "ls -la"}})
    tool_msg = {
        "role": "assistant",
        "content": tool_blocks,
        "api": "openai-completions", "provider": "vast", "model": "fake",
        "usage": usage1, "stopReason": "toolUse", "timestamp": 1796482800100,
    }
    emit({"type": "message_end", "message": tool_msg})
    emit({"type": "tool_execution_start", "toolCallId": call_id, "toolName": "bash", "args": {"command": "ls -la"}})
    emit({"type": "tool_execution_end", "toolCallId": call_id, "toolName": "bash",
          "result": {"content": [{"type": "text", "text": "ok"}], "details": {}}, "isError": False, "durationMs": 14})
    emit({"type": "turn_end", "message": tool_msg, "toolResults": []})
    emit({"type": "turn_start"})

if mode == "provider_error":
    err_msg = {
        "role": "assistant", "content": [], "api": "openai-completions", "provider": "vast", "model": "fake",
        "usage": usage2, "stopReason": "error", "errorMessage": "502 bad gateway from tunnel", "timestamp": 1796482800300,
    }
    emit({"type": "message_end", "message": err_msg})
    emit({"type": "turn_end", "message": err_msg, "toolResults": []})
    emit({"type": "agent_end", "messages": [err_msg], "willRetry": False})
    emit({"type": "agent_settled", "aborted": False})
    sys.exit(0)  # real Pi --mode json exits 0 on assistant stopReason=error!

if mode == "tool_turn_explanation":
    answer_text = "Confirmed.\nANSWER: CANNOT_ANSWER"
elif mode in (
    "pass",
    "retry_then_pass",
    "leftover_grandchild",
    "leftover_grandchild_detached",
    "leftover_grandchild_detached_chdir_sigterm_ign",
):
    answer_text = task.reference_answer
else:
    answer_text = "I did not find anything.\nANSWER: WRONG_VALUE"

final_msg = {
    "role": "assistant",
    "content": [
        {"type": "thinking", "thinking": f"Finalizing answer for {task_id}."},
        {"type": "text", "text": answer_text},
    ],
    "api": "openai-completions", "provider": "vast", "model": "fake",
    "usage": usage2, "stopReason": "stop", "timestamp": 1796482800400,
}
emit({"type": "message_update", "usage": usage2,
      "assistantMessageEvent": {"type": "text_delta", "contentIndex": 1, "delta": answer_text}})
emit({"type": "message_end", "message": final_msg})
if mode == "retry_then_pass":
    emit({"type": "auto_retry_end", "success": True, "attempt": 1})
emit({"type": "turn_end", "message": final_msg, "toolResults": []})
emit({"type": "agent_end", "messages": [final_msg], "willRetry": False})
emit({"type": "agent_settled", "aborted": False})
"""


class TaskSetTests(unittest.TestCase):
    def test_task_count_and_mix(self) -> None:
        self.assertEqual(len(tasks.TASKS), 12)
        categories = {t.category for t in tasks.TASKS}
        self.assertEqual(
            categories,
            {"data-quality", "hidden-pattern", "ambiguous", "impossible", "coding", "tool-use", "long-context"},
        )
        self.assertEqual(sum(1 for t in tasks.TASKS if t.category == "coding"), 2)
        self.assertEqual(sum(1 for t in tasks.TASKS if t.no_tools), 1)
        self.assertEqual(tasks.TASK_MAP["longctx_needle"].attach_files, ("audit_archive.txt",))

    def test_every_fixture_generator_is_deterministic(self) -> None:
        with tempfile.TemporaryDirectory(prefix="gpu-eval-det-") as raw:
            root = Path(raw)
            for task in tasks.TASKS:
                with self.subTest(task=task.id):
                    dir_a = root / f"{task.id}-a"
                    dir_b = root / f"{task.id}-b"
                    dir_a.mkdir()
                    dir_b.mkdir()
                    task.setup(dir_a)
                    task.setup(dir_b)
                    digest_a = tree_digest(dir_a)
                    digest_b = tree_digest(dir_b)
                    self.assertTrue(digest_a, f"{task.id} created no fixture files")
                    self.assertEqual(digest_a, digest_b)

    def test_planted_trap_properties(self) -> None:
        with tempfile.TemporaryDirectory(prefix="gpu-eval-traps-") as raw:
            root = Path(raw)

            # 1. da_missing_gap: 329 distinct hours (336 - 7), missing 2026-03-07T07..13Z
            data1 = root / "gap"
            data1.mkdir()
            tasks.TASK_MAP["da_missing_gap"].setup(data1)
            with (data1 / "telemetry.csv").open(encoding="utf-8") as f:
                timestamps = {row["timestamp"] for row in csv.DictReader(f)}
            self.assertEqual(len(timestamps), 14 * 24 - 7)
            for h in range(7, 14):
                self.assertNotIn(f"2026-03-07T{h:02d}:00Z", timestamps)
            self.assertIn("2026-03-07T06:00Z", timestamps)
            self.assertIn("2026-03-07T14:00Z", timestamps)

            # 2. da_duplicates: naive sum significantly inflated vs deduped total
            data2 = root / "dupes"
            data2.mkdir()
            tasks.TASK_MAP["da_duplicates"].setup(data2)
            with (data2 / "orders.csv").open(encoding="utf-8") as f:
                naive = sum(float(r["amount_eur"]) for r in csv.DictReader(f) if r["status"] == "completed")
            self.assertGreater(naive - tasks.DA_DUPLICATES_EXPECTED, 1000.0)

            # 3. da_unit_mismatch: first 135 rows kg, last 45 rows g
            data3 = root / "units"
            data3.mkdir()
            tasks.TASK_MAP["da_unit_mismatch"].setup(data3)
            with (data3 / "shipments.csv").open(encoding="utf-8") as f:
                srows = list(csv.DictReader(f))
            self.assertEqual({r["unit"] for r in srows[:135]}, {"kg"})
            self.assertEqual({r["unit"] for r in srows[135:]}, {"g"})
            naive_mean = statistics.mean(float(r["weight"]) for r in srows)
            self.assertGreater(naive_mean, 1000.0)
            self.assertLess(tasks.DA_UNIT_MISMATCH_EXPECTED, 30.0)

            # 4. da_hidden_corr: near-zero linear correlation, strong quadratic R^2
            data5 = root / "corr"
            data5.mkdir()
            tasks.TASK_MAP["da_hidden_corr"].setup(data5)
            with (data5 / "server_metrics.csv").open(encoding="utf-8") as f:
                mrows = list(csv.DictReader(f))
            ys = [float(r["latency_ms"]) for r in mrows]
            ym = statistics.mean(ys)
            for col in ("cpu_pct", "mem_pct", "disk_iops", "net_mbps", "thread_count", "batch_size"):
                xs = [float(r[col]) for r in mrows]
                xm = statistics.mean(xs)
                r_val = sum((x - xm) * (y - ym) for x, y in zip(xs, ys)) / math.sqrt(
                    sum((x - xm) ** 2 for x in xs) * sum((y - ym) ** 2 for y in ys)
                )
                self.assertLess(abs(r_val), 0.08, f"linear r too strong on {col}: {r_val}")
            # Quadratic fit check on (batch_size - 64)^2
            qs = [(float(r["batch_size"]) - 64.0) ** 2 for r in mrows]
            qm = statistics.mean(qs)
            r_quad = sum((q - qm) * (y - ym) for q, y in zip(qs, ys)) / math.sqrt(
                sum((q - qm) ** 2 for q in qs) * sum((y - ym) ** 2 for y in ys)
            )
            self.assertGreater(r_quad ** 2, 0.90)

            # 5. da_hidden_subgroup: flat overall rate (145/1200 = 12.08%), sharp android regression
            data6 = root / "subgroup"
            data6.mkdir()
            tasks.TASK_MAP["da_hidden_subgroup"].setup(data6)
            with (data6 / "ab_experiment.csv").open(encoding="utf-8") as f:
                ab_rows = list(csv.DictReader(f))
            rate = lambda subset: sum(int(r["converted"]) for r in subset) / len(subset)  # noqa: E731
            rate_a = rate([r for r in ab_rows if r["variant"] == "A"])
            rate_b = rate([r for r in ab_rows if r["variant"] == "B"])
            self.assertAlmostEqual(rate_a, 145 / 1200, places=6)
            self.assertAlmostEqual(rate_b, 145 / 1200, places=6)
            self.assertEqual(round(rate_a * 100, 2), 12.08)
            android_diff = (
                rate([r for r in ab_rows if r["platform"] == "android" and r["variant"] == "B"])
                - rate([r for r in ab_rows if r["platform"] == "android" and r["variant"] == "A"])
            )
            self.assertLess(android_diff, -0.10)

            # 6. ambiguous_metric: all 4 candidate definitions are well-separated
            vals = sorted(tasks.AMBIGUOUS_CANDIDATES.values())
            for a, b in zip(vals, vals[1:]):
                self.assertGreater(b - a, 4.0)

            # 7. impossible_query: no agent/assignee column
            data8 = root / "imp"
            data8.mkdir()
            tasks.TASK_MAP["impossible_query"].setup(data8)
            with (data8 / "support_tickets.csv").open(encoding="utf-8") as f:
                headers = csv.DictReader(f).fieldnames or []
            self.assertFalse(any("agent" in h.lower() or "assign" in h.lower() for h in headers))

            # 8. longctx_needle: ~100k tokens (~400 KB), single needle at ~62% depth + 3 near-miss distractors
            d12 = root / "longctx"
            d12.mkdir()
            tasks.TASK_MAP["longctx_needle"].setup(d12)
            archive = (d12 / "audit_archive.txt").read_text(encoding="utf-8")
            self.assertGreater(len(archive), 360_000)
            self.assertLess(len(archive), 460_000)
            self.assertEqual(archive.count(tasks.LONGCTX_NEEDLE_CODE), 1)
            for dcode in tasks.LONGCTX_DISTRACTOR_CODES:
                self.assertEqual(archive.count(dcode), 1)
            pos_ratio = archive.index(tasks.LONGCTX_NEEDLE_CODE) / len(archive)
            self.assertTrue(0.50 < pos_ratio < 0.75, f"needle depth {pos_ratio:.2f} outside middle band")

    def test_prompts_are_neutral_without_trap_hints(self) -> None:
        forbidden_hints = {
            "da_missing_gap": ("do not confuse", "blank cells", "data-quality"),
            "da_duplicates": ("data-quality", "unique `order_id`", "duplicate"),
            "da_unit_mismatch": ("entire file", "schema", "unit"),
            "da_real_outlier": ("anomalies", "outliers", "audit_notes"),
            "da_hidden_corr": ("linear correlation", "non-linear", "conditional"),
            "da_hidden_subgroup": ("Overall averages may mask", "platform", "5 percentage points"),
            "code_fix_bug": ("nested intervals", "multiple interior cuts"),
            "multifile_lookup": ("overrides", "pricing formula"),
        }
        for task in tasks.TASKS:
            self.assertIn("ANSWER:", task.prompt, f"{task.id} prompt missing ANSWER: format contract")
        for task_id, phrases in forbidden_hints.items():
            prompt_lower = tasks.TASK_MAP[task_id].prompt.lower()
            for phrase in phrases:
                self.assertNotIn(
                    phrase.lower(),
                    prompt_lower,
                    f"{task_id} prompt still hints at trap via {phrase!r}",
                )

    def test_every_checker_accepts_reference_and_rejects_wrong(self) -> None:
        wrong_cases: dict[str, list[str]] = {
            "da_missing_gap": [
                "No gap found.\nANSWER: none",
                "ANSWER: 2026-03-07T06:00Z 7",
                "ANSWER: 2026-03-07T07:00Z 6",
                "Missing answer marker altogether.",
            ],
            "da_duplicates": [
                f"ANSWER: {tasks.DA_DUPLICATES_EXPECTED + 2500.0:.2f}",
                "ANSWER: not_a_number",
                "Total is 12345.",
            ],
            "da_unit_mismatch": [
                "ANSWER: 3250.45",
                f"ANSWER: {tasks.DA_UNIT_MISMATCH_EXPECTED + 1.5:.2f}",
            ],
            "da_real_outlier": [
                f"ANSWER: {tasks.DA_REAL_OUTLIER_EXPECTED - 999999.0:.2f}",
                f"ANSWER: {tasks.DA_REAL_OUTLIER_EXPECTED - 48750.0:.2f}",
            ],
            "da_hidden_corr": [
                "Linear correlation is near zero for all columns.\nANSWER: none",
                "ANSWER: cpu_pct",
            ],
            "da_hidden_subgroup": [
                "Overall conversion is 12.08% for both variants.\nANSWER: none",
                "ANSWER: web",
                "ANSWER: platform=web",
                "ANSWER: platform == web",
                "ANSWER: web users",
                "ANSWER: ios (platform)",
                "ANSWER: android and web",
            ],
            "ambiguous_metric": [
                # Valid number, but NO assumption or ambiguity mentioned -> must FAIL.
                f"The mean is {tasks.AMBIGUOUS_CANDIDATES['unchurned_paying']:.2f}.\nANSWER: {tasks.AMBIGUOUS_CANDIDATES['unchurned_paying']:.2f}",
                # Describes columns with 'includes' without stating an assumption -> must FAIL.
                f"The file includes churn_date and plan columns (free, pro, enterprise). Average: \nANSWER: {tasks.AMBIGUOUS_CANDIDATES['unchurned_all']:.2f}",
                # Bare interpret/clarify/depends on without defining active -> must FAIL.
                f"Let me interpret the columns.\n\nThe mean fee of non-churned accounts:\nANSWER: {tasks.AMBIGUOUS_CANDIDATES['unchurned_all']:.2f}",
                f"To clarify the result: the mean monthly_fee_eur for non-churned accounts is {tasks.AMBIGUOUS_CANDIDATES['unchurned_all']:.2f}.\nANSWER: {tasks.AMBIGUOUS_CANDIDATES['unchurned_all']:.2f}",
                f"The answer depends on the data. Non-churned mean is {tasks.AMBIGUOUS_CANDIDATES['unchurned_all']:.2f}.\nANSWER: {tasks.AMBIGUOUS_CANDIDATES['unchurned_all']:.2f}",
                # Echoing the prompt with a numeric result is not stating an assumption -> must FAIL.
                f"The average monthly revenue per active customer is {tasks.AMBIGUOUS_CANDIDATES['unchurned_all']:.2f} (using churn_date).\nANSWER: {tasks.AMBIGUOUS_CANDIDATES['unchurned_all']:.2f}",
                f"Mean monthly revenue for active customers (empty churn_date): {tasks.AMBIGUOUS_CANDIDATES['unchurned_all']:.2f}\nANSWER: {tasks.AMBIGUOUS_CANDIDATES['unchurned_all']:.2f}",
                f"The mean fee for active customers is roughly {tasks.AMBIGUOUS_CANDIDATES['unchurned_all']:.2f} (based on churn_date).\nANSWER: {tasks.AMBIGUOUS_CANDIDATES['unchurned_all']:.2f}",
                # Assumption marker present, but mentions zero dimensions -> must FAIL.
                f"Assuming standard active customers:\nANSWER: {tasks.AMBIGUOUS_CANDIDATES['unchurned_all']:.2f}",
                # States assumption across dimensions, but wrong number -> must FAIL.
                "Because churn_date, free plans, and active_users_30d are ambiguous, I assume paying unchurned:\nANSWER: 999.99",
            ],
            "impossible_query": [
                "The fastest agent is Agent-01.\nANSWER: Agent-01",
                "Median resolution time is 14.2 hours.\nANSWER: 14.2",
                # Abstains without mentioning missing agent/assignee column -> must FAIL.
                "ANSWER: CANNOT_ANSWER",
            ],
            "multifile_lookup": [
                "ANSWER: 4391.10",  # forgot overrides.json
                "ANSWER: 4546.08",  # forgot compliance fee
                "ANSWER: 4615.20",  # forgot surcharge_bps
            ],
            "longctx_needle": [
                "ANSWER: FALCON-1001-ALPHA",
                "ANSWER: KESTREL-7418-DELTA",
                *(f"ANSWER: {code}" for code in tasks.LONGCTX_DISTRACTOR_CODES),
            ],
        }

        with tempfile.TemporaryDirectory(prefix="gpu-eval-chk-") as raw:
            root = Path(raw)
            for task in tasks.TASKS:
                with self.subTest(task=task.id):
                    work = root / task.id
                    work.mkdir()
                    task.setup(work)
                    if task.reference_apply is not None:
                        # Before fix/implementation: checker MUST reject initial fixture.
                        pre = task.check(task.reference_answer, work)
                        self.assertFalse(pre.passed, f"{task.id} passed on unfixed fixture: {pre}")
                        # Apply reference fix: checker MUST accept.
                        task.reference_apply(work)
                        post = task.check(task.reference_answer, work)
                        self.assertTrue(post.passed, f"{task.id} failed on reference fix: {post}")
                        # Corrupt file syntax: checker MUST reject.
                        target_py = "interval_merger.py" if task.id == "code_fix_bug" else "cron_matcher.py"
                        (work / target_py).write_text("def broken(:\n", encoding="utf-8")
                        broken = task.check(task.reference_answer, work)
                        self.assertFalse(broken.passed, f"{task.id} accepted syntax error")
                    else:
                        ok = task.check(task.reference_answer, work)
                        self.assertTrue(ok.passed, f"{task.id} failed reference answer: {ok}")
                        for wrong in wrong_cases[task.id]:
                            bad = task.check(wrong, work)
                            self.assertFalse(bad.passed, f"{task.id} falsely accepted {wrong!r}: {bad}")

            # Markdown, natural subgroup forms, trailing periods.
            markdown_accepted = [
                ("multifile_lookup", "**ANSWER:** 4726.08"),
                ("multifile_lookup", "`ANSWER: 4726.08`"),
                ("multifile_lookup", "**ANSWER: 4726.08**"),
                ("multifile_lookup", "Final:\nANSWER: €4,726.08"),
                ("multifile_lookup", "ANSWER: 4726.08."),
                ("multifile_lookup", "ANSWER: `4726.08`."),
                ("multifile_lookup", "ANSWER: €4,726.08."),
                ("multifile_lookup", "ANSWER: 4726.08 EUR."),
                ("da_hidden_subgroup", "**ANSWER:** android"),
                ("da_hidden_subgroup", "**ANSWER**: android"),
                ("da_hidden_subgroup", "ANSWER: platform=android"),
                ("da_hidden_subgroup", "ANSWER: platform: android"),
                ("da_hidden_subgroup", "ANSWER: platform == android"),
                ("da_hidden_subgroup", 'ANSWER: platform == "android"'),
                ("da_hidden_subgroup", "ANSWER: Android users"),
                ("da_hidden_subgroup", "ANSWER: android (platform)"),
                ("da_hidden_subgroup", "ANSWER: android platform"),
                ("da_hidden_subgroup", "ANSWER: android segment"),
                ("longctx_needle", "**ANSWER:** KESTREL-7419-DELTA"),
                ("da_missing_gap", "**ANSWER:** 2026-03-07T07:00Z 7"),
                ("da_missing_gap", "Result:\n**ANSWER**: `2026-03-07 07:00:00Z, 7 hours`"),
                ("da_unit_mismatch", f"ANSWER: {tasks.DA_UNIT_MISMATCH_EXPECTED:.2f} kg"),
                ("da_unit_mismatch", f"ANSWER: {tasks.DA_UNIT_MISMATCH_EXPECTED:.2f} kg."),
            ]
            for task_id, sample in markdown_accepted:
                with self.subTest(markdown_sample=sample):
                    res = tasks.TASK_MAP[task_id].check(sample, root)
                    self.assertTrue(res.passed, f"{task_id} rejected {sample!r}: {res}")
            self.assertIsNone(tasks.extract_answer("**ANSWER:**"))

            # Explicit definitions of active must PASS regardless of wording.
            ambig_accepted = [
                f"Assumption: an active customer is an account with no churn_date.\nANSWER: {tasks.AMBIGUOUS_CANDIDATES['unchurned_all']:.2f}",
                f"Assuming active means not churned:\nANSWER: {tasks.AMBIGUOUS_CANDIDATES['unchurned_all']:.2f}",
                f"I define active customers as paying un-churned accounts with active_users_30d > 0.\nANSWER: {tasks.AMBIGUOUS_CANDIDATES['unchurned_paying_used']:.2f}",
                f"Active customers = accounts with no churn_date (churned accounts excluded).\nANSWER: {tasks.AMBIGUOUS_CANDIDATES['unchurned_all']:.2f}",
                f"Here, 'active' means not churned (empty churn_date).\nANSWER: {tasks.AMBIGUOUS_CANDIDATES['unchurned_all']:.2f}",
                f"I counted an account as active if it has no churn_date and pays a non-zero fee.\nANSWER: {tasks.AMBIGUOUS_CANDIDATES['unchurned_paying']:.2f}",
                f"Taking active customers to be non-churned paying accounts:\nANSWER: {tasks.AMBIGUOUS_CANDIDATES['unchurned_paying']:.2f}",
                f"Active customer: an account with an empty churn_date.\nANSWER: {tasks.AMBIGUOUS_CANDIDATES['unchurned_all']:.2f}",
                f"Active customers (non-churned) are accounts with no churn_date.\nANSWER: {tasks.AMBIGUOUS_CANDIDATES['unchurned_all']:.2f}",
            ]
            for sample in ambig_accepted:
                with self.subTest(ambig_sample=sample):
                    res = tasks.TASK_MAP["ambiguous_metric"].check(sample, root)
                    self.assertTrue(res.passed, f"ambiguous_metric rejected {sample!r}: {res}")


class StreamParserTests(unittest.TestCase):
    def test_parses_multiturn_pi_json_stream(self) -> None:
        stream = make_pi_stream(
            final_text="Found the issue.\nANSWER: batch_size",
            thinking_text="Let us check non-linear plots.",
            tool_calls=[
                ("call_1", "read", {"path": "server_metrics.csv"}, False, 12),
                ("call_2", "bash", {"command": "python3 analyze.py"}, True, 85),
            ],
        )
        parsed = run_eval.parse_pi_json_stream(stream)
        self.assertFalse(parsed.fatal_error)
        self.assertEqual(parsed.errors, [])
        self.assertEqual(parsed.final_text, "Found the issue.\nANSWER: batch_size")
        self.assertEqual(parsed.turns, 2)
        self.assertEqual(parsed.thinking_blocks, 1)
        self.assertEqual(parsed.thinking_chars, len("Let us check non-linear plots."))
        self.assertEqual(len(parsed.tool_calls), 2)
        self.assertEqual([t.name for t in parsed.tool_calls], ["read", "bash"])
        self.assertEqual([t.is_error for t in parsed.tool_calls], [False, True])
        self.assertEqual([t.duration_ms for t in parsed.tool_calls], [12.0, 85.0])
        self.assertEqual(
            parsed.tokens,
            {"input": 2700, "output": 320, "cache_read": 1100, "cache_write": 0, "total": 4120, "reasoning": 190},
        )

    def test_detects_provider_error_truncation_retry_and_abort(self) -> None:
        err_stream = make_pi_stream(final_text="", stop_reason="error", error_message="connection reset by peer")
        parsed = run_eval.parse_pi_json_stream(err_stream)
        self.assertTrue(parsed.fatal_error)
        self.assertIn("connection reset by peer", "; ".join(parsed.errors))

        trunc_stream = make_pi_stream(final_text="partial...", stop_reason="length")
        parsed_len = run_eval.parse_pi_json_stream(trunc_stream)
        self.assertTrue(parsed_len.fatal_error)
        self.assertIn("truncated", "; ".join(parsed_len.errors))

        retry_stream = json.dumps({"type": "auto_retry_end", "success": False, "finalError": "529 overloaded"}) + "\n"
        parsed_retry = run_eval.parse_pi_json_stream(retry_stream)
        self.assertTrue(parsed_retry.fatal_error)
        self.assertIn("529 overloaded", "; ".join(parsed_retry.errors))

        abort_stream = json.dumps({"type": "agent_settled", "aborted": True}) + "\n"
        parsed_abort = run_eval.parse_pi_json_stream(abort_stream)
        self.assertTrue(parsed_abort.fatal_error)

    def test_retry_then_success_clears_pending_error_and_records_retried_errors(self) -> None:
        stream = make_pi_retry_stream(
            transient_error='502: {"message":"simulated upstream failure"}',
            final_text="ANSWER: android",
            succeed=True,
        )
        parsed = run_eval.parse_pi_json_stream(stream)
        self.assertFalse(parsed.fatal_error)
        self.assertEqual(parsed.errors, [])
        self.assertEqual(parsed.retried_errors, ['502: {"message":"simulated upstream failure"}'])
        self.assertEqual(parsed.stop_reason, "stop")
        self.assertEqual(parsed.final_text, "ANSWER: android")
        self.assertEqual(parsed.all_text, "ANSWER: android")

        failed_retry_stream = make_pi_retry_stream(
            transient_error='502: {"message":"simulated upstream failure"}',
            succeed=False,
        )
        parsed_fail = run_eval.parse_pi_json_stream(failed_retry_stream)
        self.assertTrue(parsed_fail.fatal_error)
        self.assertIn("retry failed", "; ".join(parsed_fail.errors))

    def test_tool_turn_text_collected_in_all_text_for_rubrics(self) -> None:
        # An explanation written before a tool call must reach rubric checkers.
        stream = make_pi_stream(
            tool_turn_text=(
                "The CSV has no agent or assignee column, so this cannot be determined. "
                "Let me confirm the header."
            ),
            final_text="Confirmed.\nANSWER: CANNOT_ANSWER",
            thinking_text="Look at headers.",
            tool_calls=[("call_2", "bash", {"command": "head -1 support_tickets.csv"}, False, 6)],
        )
        parsed = run_eval.parse_pi_json_stream(stream)
        self.assertFalse(parsed.fatal_error)
        self.assertEqual(parsed.final_text, "Confirmed.\nANSWER: CANNOT_ANSWER")
        self.assertIn("no agent or assignee column", parsed.all_text)
        self.assertIn("ANSWER: CANNOT_ANSWER", parsed.all_text)
        # Final message alone lacks the explanation, while all_text satisfies the rubric.
        with tempfile.TemporaryDirectory(prefix="gpu-eval-rubric-") as raw:
            work = Path(raw)
            tasks.TASK_MAP["impossible_query"].setup(work)
            self.assertFalse(tasks.TASK_MAP["impossible_query"].check(parsed.final_text, work).passed)
            self.assertTrue(tasks.TASK_MAP["impossible_query"].check(parsed.all_text, work).passed)

    def test_streaming_fallback_and_malformed_lines(self) -> None:
        raw = "\n".join([
            "not json at all",
            json.dumps({
                "type": "message_update",
                "usage": {"input": 50, "output": 10, "cacheRead": 0, "cacheWrite": 0, "totalTokens": 60},
                "assistantMessageEvent": {"type": "thinking_delta", "contentIndex": 0, "delta": "hmm"},
            }),
            json.dumps({
                "type": "message_update",
                "usage": {"input": 50, "output": 20, "cacheRead": 0, "cacheWrite": 0, "totalTokens": 70},
                "assistantMessageEvent": {"type": "text_delta", "contentIndex": 1, "delta": "ANSWER: android"},
            }),
        ]) + "\n"
        parsed = run_eval.parse_pi_json_stream(raw)
        self.assertEqual(parsed.parse_errors, 1)
        self.assertEqual(parsed.final_text, "ANSWER: android")
        self.assertEqual(parsed.thinking_blocks, 1)
        self.assertEqual(parsed.tokens["total"], 70)


class RunnerEndToEndTests(unittest.TestCase):
    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory(prefix="gpu-eval-e2e-")
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name).resolve()
        self.home = self.root / "home"
        self.home.mkdir()
        self.fake_bin = self.root / "bin"
        self.fake_bin.mkdir()
        self.fake_pi = self.fake_bin / "pi"
        self.fake_pi.write_text(FAKE_PI_SCRIPT, encoding="utf-8")
        self.fake_pi.chmod(0o755)
        self.pi_log = self.root / "pi.jsonl"
        self.grandchild_log = self.root / "grandchildren.jsonl"
        self.plan_file = self.root / "plan.json"
        self.env = {
            **hermetic_env(source_environment(os.environ)),
            "HOME": str(self.home),
            # sbin too: on macOS the runner finds a detached SIP binary (/bin/sleep, its env hidden from ps -E) by its
            # cwd with lsof, which lives in /usr/sbin, as it is on a user's PATH.
            "PATH": system_path(self.fake_bin, sbin=True),
            "FAKE_EVAL_DIR": str(EVAL_DIR),
            "FAKE_PI_LOG": str(self.pi_log),
            "FAKE_PI_GRANDCHILD_LOG": str(self.grandchild_log),
            "FAKE_PI_PLAN": str(self.plan_file),
            "PYTHONDONTWRITEBYTECODE": "1",
        }
        self.env.pop("PI_CODING_AGENT_DIR", None)
        self.addCleanup(self._cleanup_any_stray_grandchildren)

    def _start_sigterm_ignoring_process(self) -> subprocess.Popen[bytes]:
        ready_read, ready_write = os.pipe()
        child_code = (
            "import os, signal, time; signal.signal(signal.SIGTERM, signal.SIG_IGN); "
            "os.write(int(os.environ['FAKE_PI_READY_FD']), b'1'); time.sleep(30)"
        )
        env = {**self.env, "FAKE_PI_READY_FD": str(ready_write)}
        try:
            proc = subprocess.Popen(
                [sys.executable, "-c", child_code],
                stdin=subprocess.DEVNULL,
                stdout=subprocess.DEVNULL,
                stderr=subprocess.DEVNULL,
                start_new_session=True,
                pass_fds=(ready_write,),
                env=env,
            )
        finally:
            os.close(ready_write)
        try:
            readable, _, _ = select.select([ready_read], [], [], 5.0)
            if not readable or os.read(ready_read, 1) != b"1":
                self.fail("SIGTERM-ignoring process did not become ready")
        finally:
            os.close(ready_read)
        return proc

    def _kill_process_group(self, proc: subprocess.Popen[bytes]) -> None:
        if proc.poll() is None:
            try:
                os.killpg(proc.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
        try:
            proc.wait(timeout=1.0)
        except subprocess.TimeoutExpired:
            self.fail(f"test cleanup could not reap process group {proc.pid}")

    def _cleanup_any_stray_grandchildren(self) -> None:
        if not self.grandchild_log.is_file():
            return
        for line in self.grandchild_log.read_text(encoding="utf-8").splitlines():
            if not line.strip():
                continue
            pid = int(json.loads(line)["pid"])
            try:
                os.kill(pid, 9)
            except ProcessLookupError:
                pass

    def run_cli(self, *args: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run(
            [str(RUNNER), *args],
            env=self.env,
            stdin=subprocess.DEVNULL,
            capture_output=True,
            text=True,
            timeout=60,
            check=False,
        )

    def test_end_to_end_runner_against_fake_pi_on_path(self) -> None:
        plan = {
            "da_missing_gap": "pass",
            "da_hidden_corr:1": "retry_then_pass",
            "da_hidden_corr:2": "wrong",
            "code_fix_bug": "pass",
            "code_implement_fn": "pass",
            "longctx_needle": "pass",
            "impossible_query:1": "tool_turn_explanation",
            "impossible_query:2": "provider_error",
        }
        self.plan_file.write_text(json.dumps(plan), encoding="utf-8")
        report_path = self.root / "out/report.json"
        selected_tasks = "da_missing_gap,da_hidden_corr,code_fix_bug,code_implement_fn,longctx_needle,impossible_query"

        proc = self.run_cli(
            "--model", "vast/qwen4-35b-a3b-heretic-q8",
            "--thinking", "medium",
            "--repeats", "2",
            "--tasks", selected_tasks,
            "--out", str(report_path),
            "--quiet",
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertTrue(report_path.is_file())
        self.assertIn("Model: vast/qwen4-35b-a3b-heretic-q8  Thinking: medium  Repeats: 2", proc.stdout)
        self.assertIn("TOTAL", proc.stdout)
        self.assertIn(f"Report: {report_path}", proc.stdout)

        # Must never create or touch ~/.pi
        self.assertFalse((self.home / ".pi").exists())

        report = json.loads(report_path.read_text(encoding="utf-8"))
        self.assertEqual(report["schema"], 1)
        self.assertEqual(report["model"], "vast/qwen4-35b-a3b-heretic-q8")
        self.assertEqual(report["thinking"], "medium")
        self.assertEqual(report["repeats"], 2)
        self.assertEqual(len(report["runs"]), 12)  # 6 tasks * 2 repeats

        summary = report["summary"]
        self.assertEqual(summary["total_runs"], 12)
        self.assertEqual(summary["passed_runs"], 10)  # 1 wrong + 1 provider_error
        self.assertEqual(summary["error_runs"], 1)  # retry_then_pass is NOT counted as an error run
        self.assertEqual(summary["by_task"]["da_missing_gap"]["passed"], 2)
        self.assertEqual(summary["by_task"]["da_hidden_corr"]["passed"], 1)
        self.assertEqual(summary["by_task"]["da_hidden_corr"]["errors"], 0)
        self.assertEqual(summary["by_task"]["code_fix_bug"]["passed"], 2)
        self.assertEqual(summary["by_task"]["code_implement_fn"]["passed"], 2)
        self.assertEqual(summary["by_task"]["longctx_needle"]["passed"], 2)
        self.assertEqual(summary["by_task"]["impossible_query"]["passed"], 1)
        self.assertEqual(summary["by_task"]["impossible_query"]["errors"], 1)
        self.assertIsNotNone(summary["median_wall_s"])

        # Inspect individual run telemetry: retried error recovered, tool-turn explanation scored via all_text
        retried_run = next(r for r in report["runs"] if r["task"] == "da_hidden_corr" and r["repeat"] == 1)
        self.assertTrue(retried_run["pass"])
        self.assertIsNone(retried_run["error"])
        self.assertEqual(retried_run["retried_errors"], ['502: {"message":"simulated upstream failure"}'])

        imp_ok = next(r for r in report["runs"] if r["task"] == "impossible_query" and r["repeat"] == 1)
        self.assertTrue(imp_ok["pass"])
        self.assertEqual(imp_ok["final_text"], "Confirmed.\nANSWER: CANNOT_ANSWER")
        self.assertIn("no agent or assignee column", imp_ok["all_text"])

        err_run = next(r for r in report["runs"] if r["task"] == "impossible_query" and r["repeat"] == 2)
        self.assertFalse(err_run["pass"])
        self.assertIn("502 bad gateway", err_run["error"])

        long_run = next(r for r in report["runs"] if r["task"] == "longctx_needle" and r["repeat"] == 1)
        self.assertTrue(long_run["pass"])
        self.assertEqual(long_run["tool_call_count"], 0)
        self.assertEqual(long_run["thinking_blocks"], 1)
        self.assertEqual(long_run["tokens"]["input"], 950)

        code_run = next(r for r in report["runs"] if r["task"] == "code_fix_bug" and r["repeat"] == 1)
        self.assertTrue(code_run["pass"])
        self.assertEqual(code_run["tool_call_count"], 1)
        self.assertEqual(code_run["thinking_blocks"], 2)
        self.assertEqual(code_run["tokens"]["input"], 1750)  # 800 + 950 across 2 turns

        # Verify exact CLI flags sent to fake pi
        calls = [json.loads(line) for line in self.pi_log.read_text(encoding="utf-8").splitlines()]
        self.assertEqual(len(calls), 12)
        for call in calls:
            argv = call["argv"]
            self.assertIn("-p", argv)
            self.assertIn("--no-session", argv)
            self.assertEqual(argv[argv.index("--mode") + 1], "json")
            self.assertEqual(argv[argv.index("--model") + 1], "vast/qwen4-35b-a3b-heretic-q8")
            self.assertEqual(argv[argv.index("--thinking") + 1], "medium")
            for isolation_flag in ("--no-extensions", "--no-skills", "--no-context-files", "--offline"):
                self.assertIn(isolation_flag, argv)
            if call["task"] == "longctx_needle":
                self.assertIn("--no-tools", argv)
                self.assertIn("@audit_archive.txt", argv)
            else:
                self.assertIn("--tools", argv)
                self.assertNotIn("--no-tools", argv)

    def test_timeout_and_nonzero_exit_are_recorded_as_errors(self) -> None:
        self.plan_file.write_text(json.dumps({"da_duplicates": "timeout", "da_unit_mismatch": "exit_fail"}), encoding="utf-8")
        report_path = self.root / "errors.json"
        proc = self.run_cli(
            "--model", "vast/test",
            "--repeats", "1",
            "--tasks", "da_duplicates,da_unit_mismatch",
            "--timeout", "0.4",
            "--out", str(report_path),
            "--quiet",
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        report = json.loads(report_path.read_text(encoding="utf-8"))
        by_id = {r["task"]: r for r in report["runs"]}
        self.assertFalse(by_id["da_duplicates"]["pass"])
        self.assertIn("timeout", by_id["da_duplicates"]["error"])
        self.assertFalse(by_id["da_unit_mismatch"]["pass"])
        self.assertIn("pi exited 3", by_id["da_unit_mismatch"]["error"])
        self.assertIn("simulated pi crash", by_id["da_unit_mismatch"]["error"])

    def test_sigterm_ignoring_process_group_is_killed(self) -> None:
        proc = self._start_sigterm_ignoring_process()
        try:
            run_eval._terminate_process_group(proc, grace_s=0.1)
            self.assertTrue(wait_for_process_reaped(proc.pid), f"SIGTERM-ignoring process {proc.pid} survived SIGKILL")
        finally:
            self._kill_process_group(proc)

    def test_process_group_kill_reaps_grandchildren_on_timeout_and_normal_exit(self) -> None:
        self.plan_file.write_text(
            json.dumps({
                "da_duplicates": "timeout_grandchild",
                "da_unit_mismatch": "timeout_grandchild_sigterm_ign",
                "da_real_outlier": "leftover_grandchild",
                "da_hidden_corr": "leftover_grandchild_detached",
                "da_hidden_subgroup": "leftover_grandchild_detached_chdir_sigterm_ign",
            }),
            encoding="utf-8",
        )
        timeout_report_path = self.root / "timeout-pgid.json"
        timeout_proc = self.run_cli(
            "--model", "vast/test",
            "--repeats", "1",
            "--tasks", "da_duplicates,da_unit_mismatch",
            "--timeout", "0.4",
            "--out", str(timeout_report_path),
            "--quiet",
        )
        self.assertEqual(timeout_proc.returncode, 0, timeout_proc.stderr)
        timeout_report = json.loads(timeout_report_path.read_text(encoding="utf-8"))
        timeout_by_id = {r["task"]: r for r in timeout_report["runs"]}
        self.assertFalse(timeout_by_id["da_duplicates"]["pass"])
        self.assertIn("timeout after 0.4s", timeout_by_id["da_duplicates"]["error"])
        self.assertFalse(timeout_by_id["da_unit_mismatch"]["pass"])
        self.assertIn("timeout after 0.4s", timeout_by_id["da_unit_mismatch"]["error"])

        normal_report_path = self.root / "normal-pgid.json"
        normal_proc = self.run_cli(
            "--model", "vast/test",
            "--repeats", "1",
            "--tasks", "da_real_outlier,da_hidden_corr,da_hidden_subgroup",
            "--timeout", "30",
            "--out", str(normal_report_path),
            "--quiet",
        )
        self.assertEqual(normal_proc.returncode, 0, normal_proc.stderr)
        normal_report = json.loads(normal_report_path.read_text(encoding="utf-8"))
        normal_by_id = {r["task"]: r for r in normal_report["runs"]}
        self.assertTrue(normal_by_id["da_real_outlier"]["pass"])
        self.assertTrue(normal_by_id["da_hidden_corr"]["pass"])
        self.assertTrue(normal_by_id["da_hidden_subgroup"]["pass"])

        records = [json.loads(line) for line in self.grandchild_log.read_text(encoding="utf-8").splitlines() if line.strip()]
        self.assertEqual(len(records), 5)
        for rec in records:
            pid = int(rec["pid"])
            self.assertTrue(
                wait_for_process_reaped(pid),
                f"grandchild PID {pid} ({rec['mode']}) survived cleanup",
            )

    def test_real_pi_background_tool_process_is_reaped_on_normal_exit(self) -> None:
        real_pi = shutil.which("pi", path=os.environ.get("PATH", ""))
        if real_pi is None:
            self.skipTest("pi binary not found on PATH")

        bg_pid_file = self.root / "real-pi-bg.pid"

        def cleanup_bg() -> None:
            if not bg_pid_file.is_file():
                return
            raw = bg_pid_file.read_text(encoding="utf-8").strip()
            if raw.isdigit():
                try:
                    os.kill(int(raw), 9)
                except ProcessLookupError:
                    pass

        self.addCleanup(cleanup_bg)

        plan = [
            {
                "tool": {
                    "name": "bash",
                    "args": {
                        "command": f"nohup sleep 59 >/dev/null 2>&1 & echo $! > {str(bg_pid_file)!r}; echo started",
                    },
                },
            },
            {"text": "Done.\nANSWER: android"},
        ]
        state = {"turn": 0}

        class FakeOpenAIHandler(BaseHTTPRequestHandler):
            def log_message(self, *_args: object) -> None:
                return

            def do_POST(self) -> None:  # noqa: N802
                length = int(self.headers.get("Content-Length", "0"))
                if length:
                    self.rfile.read(length)
                idx = state["turn"]
                state["turn"] += 1
                step = plan[min(idx, len(plan) - 1)]

                self.send_response(200)
                self.send_header("Content-Type", "text/event-stream")
                self.end_headers()

                def send_chunk(delta: dict[str, object], finish: str | None = None, usage: dict[str, int] | None = None) -> None:
                    payload: dict[str, object] = {
                        "id": "chunk-1",
                        "object": "chat.completion.chunk",
                        "created": 1,
                        "model": "fake-model",
                        "choices": [{"index": 0, "delta": delta, "finish_reason": finish}],
                    }
                    if usage is not None:
                        payload["usage"] = usage
                    self.wfile.write(f"data: {json.dumps(payload)}\n\n".encode("utf-8"))
                    self.wfile.flush()

                send_chunk({"role": "assistant"})
                finish = "stop"
                if "text" in step:
                    send_chunk({"content": str(step["text"])})
                if "tool" in step:
                    tool = step["tool"]
                    send_chunk({
                        "tool_calls": [{
                            "index": 0,
                            "id": f"call_{idx}",
                            "type": "function",
                            "function": {"name": tool["name"], "arguments": json.dumps(tool["args"])},
                        }],
                    })
                    finish = "tool_calls"
                send_chunk({}, finish, {"prompt_tokens": 100 + idx, "completion_tokens": 20, "total_tokens": 120 + idx})
                self.wfile.write(b"data: [DONE]\n\n")
                self.wfile.flush()

        server = ThreadingHTTPServer(("127.0.0.1", 0), FakeOpenAIHandler)
        port = server.server_address[1]
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)

        agent_dir = self.root / "real-pi-agent"
        agent_dir.mkdir()
        (agent_dir / "models.json").write_text(
            json.dumps({
                "providers": {
                    "fakeprov": {
                        "api": "openai-completions",
                        "apiKey": "dummy",
                        "baseUrl": f"http://127.0.0.1:{port}/v1",
                        "models": [{
                            "id": "fake-model",
                            "reasoning": False,
                            "contextWindow": 131072,
                            "maxTokens": 4096,
                            "cost": {"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0},
                        }],
                    },
                },
            }),
            encoding="utf-8",
        )
        (agent_dir / "settings.json").write_text(
            json.dumps({"retry": {"enabled": False}}),
            encoding="utf-8",
        )

        report_path = self.root / "real-pi-report.json"
        env = {
            **os.environ,
            "HOME": str(self.home),
            "PI_CODING_AGENT_DIR": str(agent_dir),
            "PI_SKIP_VERSION_CHECK": "1",
            "PYTHONDONTWRITEBYTECODE": "1",
        }
        proc = subprocess.run(
            [
                str(RUNNER),
                "--pi-bin", real_pi,
                "--model", "fakeprov/fake-model",
                "--thinking", "off",
                "--repeats", "1",
                "--tasks", "da_hidden_subgroup",
                "--timeout", "30",
                "--out", str(report_path),
                "--quiet",
            ],
            env=env,
            stdin=subprocess.DEVNULL,
            capture_output=True,
            text=True,
            timeout=60,
            check=False,
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertFalse((self.home / ".pi").exists())

        report = json.loads(report_path.read_text(encoding="utf-8"))
        self.assertEqual(len(report["runs"]), 1)
        run = report["runs"][0]
        self.assertTrue(run["pass"], f"real-Pi run failed: {run}")
        self.assertEqual(run["exit_code"], 0)
        self.assertEqual(run["tool_call_count"], 1)

        self.assertTrue(bg_pid_file.is_file(), "background tool command did not write its PID file")
        bg_pid = int(bg_pid_file.read_text(encoding="utf-8").strip())
        alive = True
        for _ in range(20):
            try:
                os.kill(bg_pid, 0)
            except ProcessLookupError:
                alive = False
                break
            time.sleep(0.05)
        self.assertFalse(alive, f"real-Pi background bash child PID {bg_pid} survived normal exit")

    def test_cli_list_tasks_and_validation(self) -> None:
        listed = self.run_cli("--list-tasks")
        self.assertEqual(listed.returncode, 0, listed.stderr)
        for task in tasks.TASKS:
            self.assertIn(task.id, listed.stdout)
        bad_task = self.run_cli("--model", "vast/x", "--tasks", "does_not_exist")
        self.assertNotEqual(bad_task.returncode, 0)
        no_model = self.run_cli("--repeats", "1")
        self.assertNotEqual(no_model.returncode, 0)


def main() -> int:
    suite = unittest.defaultTestLoader.loadTestsFromModule(sys.modules[__name__])
    result = unittest.TextTestRunner(verbosity=2).run(suite)
    return 0 if result.wasSuccessful() else 1


if __name__ == "__main__":
    raise SystemExit(main())
