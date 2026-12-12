#!/usr/bin/env python3
"""Black-box tests for shell redirection handling in foreground advice (issue #86)."""
from __future__ import annotations

import json
import re
import subprocess
import sys
from pathlib import Path
from typing import Any

import pytest

sys.dont_write_bytecode = True

REPO = Path(__file__).resolve().parents[1]
SCRIPT = REPO / "mux/lib/foreground_advice.py"


def run_advice(*args: str, stdin: str | None = None, cwd: Path | None = None) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        [sys.executable, "-I", str(SCRIPT), *args],
        input=stdin,
        text=True,
        capture_output=True,
        check=False,
        cwd=cwd,
    )


def bash_payload(command: str) -> str:
    tool_input: dict[str, Any] = {"command": command}
    return json.dumps({"tool_name": "Bash", "tool_input": tool_input, "cwd": "/tmp"})


def assert_silent_ok(result: subprocess.CompletedProcess[str]) -> None:
    assert result.returncode == 0, f"expected exit 0, got {result.returncode}; stderr={result.stderr!r}"
    assert result.stdout == "", f"expected no stdout, got {result.stdout!r}"


def assert_advised_text(text: str, category: str) -> None:
    assert "mux-job" in text, f"advice must mention 'mux-job': {text!r}"
    assert re.search(rf"\b{re.escape(category)}\b", text.lower()), (
        f"advice must name category {category!r}: {text!r}"
    )


def assert_check_advised(result: subprocess.CompletedProcess[str], category: str) -> str:
    assert result.returncode == 0, f"expected exit 0, got {result.returncode}; stderr={result.stderr!r}"
    lines = result.stdout.splitlines()
    assert len(lines) == 1 and lines[0].strip(), f"expected one non-empty line on stdout, got {result.stdout!r}"
    assert_advised_text(lines[0], category)
    return lines[0]


def assert_claude_advised(result: subprocess.CompletedProcess[str], category: str) -> str:
    assert result.returncode == 0, f"expected exit 0, got {result.returncode}; stderr={result.stderr!r}"
    lines = result.stdout.splitlines()
    assert len(lines) == 1, f"expected exactly one JSON line on stdout, got {result.stdout!r}"
    data = json.loads(lines[0])
    assert isinstance(data, dict), f"expected JSON object, got {data!r}"
    assert "decision" not in data, f"warn-only hook must never emit top-level decision: {data!r}"
    assert data.get("continue") is not False, f"warn-only hook must never emit continue=false: {data!r}"
    assert set(data.keys()) == {"hookSpecificOutput"}, f"unexpected top-level keys: {data!r}"
    hso = data["hookSpecificOutput"]
    assert isinstance(hso, dict), f"hookSpecificOutput must be an object: {data!r}"
    assert "permissionDecision" not in hso, f"warn-only hook must never emit permissionDecision: {data!r}"
    assert hso.get("hookEventName") == "PreToolUse", f"unexpected hookEventName: {data!r}"
    assert set(hso.keys()) == {"hookEventName", "additionalContext"}, f"unexpected hookSpecificOutput keys: {data!r}"
    context = hso.get("additionalContext")
    assert isinstance(context, str) and context.strip(), f"missing additionalContext: {data!r}"
    assert_advised_text(context, category)
    return context


def assert_codex_advised(result: subprocess.CompletedProcess[str], category: str) -> str:
    assert result.returncode == 0, f"expected exit 0, got {result.returncode}; stderr={result.stderr!r}"
    lines = result.stdout.splitlines()
    assert len(lines) == 1, f"expected exactly one JSON line on stdout, got {result.stdout!r}"
    data = json.loads(lines[0])
    assert isinstance(data, dict), f"expected JSON object, got {data!r}"
    for forbidden in ("decision", "continue", "systemMessage"):
        assert forbidden not in data, f"warn-only Codex hook must never emit {forbidden!r}: {data!r}"
    assert set(data.keys()) == {"hookSpecificOutput"}, f"unexpected top-level keys: {data!r}"
    hso = data["hookSpecificOutput"]
    assert isinstance(hso, dict), f"hookSpecificOutput must be an object: {data!r}"
    assert "permissionDecision" not in hso, f"warn-only Codex hook must never emit permissionDecision: {data!r}"
    assert hso.get("hookEventName") == "PreToolUse", f"unexpected hookEventName: {data!r}"
    assert set(hso.keys()) == {"hookEventName", "additionalContext"}, f"unexpected hookSpecificOutput keys: {data!r}"
    context = hso.get("additionalContext")
    assert isinstance(context, str) and context.strip(), f"missing additionalContext: {data!r}"
    assert_advised_text(context, category)
    assert "mux-job wait" in context, f"Codex advice must name 'mux-job wait': {context!r}"
    assert "codex queue" in context, f"Codex advice must name 'codex queue': {context!r}"
    assert "run_in_background" not in context, f"Codex advice must not name Claude's run_in_background: {context!r}"
    return context


def _run_adapter(adapter: str, command: str, cwd: Path) -> subprocess.CompletedProcess[str]:
    if adapter == "check":
        return run_advice("check", command, cwd=cwd)
    if adapter in ("claude", "codex"):
        return run_advice(adapter, stdin=bash_payload(command), cwd=cwd)
    raise AssertionError(f"unknown adapter: {adapter}")


def _assert_adapter_advised(adapter: str, result: subprocess.CompletedProcess[str], category: str) -> None:
    if adapter == "check":
        assert_check_advised(result, category)
    elif adapter == "claude":
        assert_claude_advised(result, category)
    elif adapter == "codex":
        assert_codex_advised(result, category)
    else:
        raise AssertionError(f"unknown adapter: {adapter}")


# --- 1. Single-file pytest with redirections stays exempt (not advised) ---

SINGLE_FILE_PYTEST_REDIRECTIONS = [
    pytest.param("uv run --locked pytest -q scripts/test_x.py 2>&1 | tail -4", id="uv-run-2-to-1-pipe"),
    pytest.param("pytest scripts/test_x.py 2>/dev/null", id="stderr-to-devnull"),
    pytest.param("pytest scripts/test_x.py > out.log 2>&1", id="stdout-file-and-2-to-1"),
    pytest.param("python3 -m pytest -q scripts/test_x.py 1>out 2>>err", id="python-m-fd1-and-fd2-append"),
    pytest.param("pytest scripts/test_x.py &>log", id="combined-redirect"),
    pytest.param("pytest &>log scripts/test_x.py", id="combined-redirect-before-file"),
    pytest.param("pytest scripts/test_x.py >>log", id="append-redirect"),
    pytest.param("pytest scripts/test_x.py < /dev/null", id="stdin-redirect"),
    pytest.param("pytest 2>&1 scripts/test_x.py", id="redirect-before-file"),
    pytest.param("pytest scripts/test_x.py 2> /dev/null", id="stderr-space-target"),
    pytest.param("pytest scripts/test_x.py &>>log", id="combined-append-redirect"),
    pytest.param("pytest scripts/test_x.py >| out.log", id="noclobber-redirect"),
    pytest.param("pytest scripts/test_x.py <> /dev/null", id="read-write-redirect"),
    pytest.param("pytest 2>&- scripts/test_x.py", id="close-fd-before-file"),
    pytest.param('pytest scripts/test_x.py > "out log.txt"', id="quoted-target"),
    pytest.param("pytest scripts/test_x.py>out.log", id="non-digit-adjacent-to-redirect"),
    pytest.param("2>&1 pytest scripts/test_x.py", id="fd-redirect-before-command"),
    pytest.param("> out.log pytest scripts/test_x.py", id="file-redirect-before-command"),
    pytest.param("cd /tmp && pytest scripts/test_x.py 2>&1", id="compound-and-redirect"),
    pytest.param("(pytest scripts/test_x.py 2>/dev/null)", id="subshell-redirect"),
    pytest.param("bash -c 'pytest scripts/test_x.py 2>&1'", id="nested-bash-c-redirect"),
]


@pytest.mark.parametrize("command", SINGLE_FILE_PYTEST_REDIRECTIONS)
def test_single_file_pytest_with_redirections_is_not_advised(command: str, tmp_path: Path) -> None:
    assert_silent_ok(run_advice("check", command, cwd=tmp_path))


# --- 2. Advised commands with redirections keep their category; timeout exemptions hold ---

ADVISED_WITH_REDIRECTIONS = [
    pytest.param("pytest 2>&1 | tail", "tests", id="pytest-no-file-redirect-pipe"),
    pytest.param("pytest scripts/a.py scripts/b.py 2>&1", "tests", id="pytest-two-files-redirect"),
    pytest.param("docker ps 2>/dev/null", "docker", id="docker-stderr-redirect"),
    pytest.param("curl https://x 2>&1", "network", id="curl-no-timeout-redirect"),
    pytest.param("ssh h uptime > out", "remote", id="ssh-stdout-redirect"),
    pytest.param("pytest scripts/test_x.py 2 > out.log", "tests", id="spaced-digit-stays-positional-arg"),
    pytest.param("pytest -n 2 scripts/test_x.py 2>&1", "tests", id="pytest-parallel-with-redirect"),
    pytest.param("pytest scripts/a.py scripts/b.py>out.log", "tests", id="two-files-adjacent-redirect"),
    pytest.param("> out.log docker ps", "docker", id="file-redirect-before-docker"),
    pytest.param("2>/dev/null ssh h uptime", "remote", id="fd-redirect-before-ssh"),
    pytest.param("echo hi > out.log && docker ps 2>&1", "docker", id="compound-with-redirections"),
    pytest.param("bash -c 'docker ps 2>/dev/null'", "docker", id="nested-bash-c-docker-redirect"),
    pytest.param("echo hi & docker ps", "docker", id="background-ampersand-not-redirect"),
    pytest.param("echo hi |& docker ps", "docker", id="pipe-stderr-not-redirect"),
    pytest.param("cat <(docker ps)", "docker", id="process-substitution-still-advised"),
]


@pytest.mark.parametrize(("command", "category"), ADVISED_WITH_REDIRECTIONS)
def test_advised_commands_with_redirections_keep_category(
    command: str,
    category: str,
    tmp_path: Path,
) -> None:
    assert_check_advised(run_advice("check", command, cwd=tmp_path), category)


TIMEOUT_EXEMPT_WITH_REDIRECTIONS = [
    pytest.param("curl -m 5 https://x 2>&1", id="curl-max-time-2-to-1"),
    pytest.param("curl --max-time 10 https://x > /dev/null 2>&1", id="curl-long-max-time-redirects"),
    pytest.param("wget -T 10 https://x 2>/dev/null", id="wget-timeout-redirect"),
]


@pytest.mark.parametrize("command", TIMEOUT_EXEMPT_WITH_REDIRECTIONS)
def test_timeout_exempt_network_commands_with_redirections_stay_not_advised(
    command: str,
    tmp_path: Path,
) -> None:
    assert_silent_ok(run_advice("check", command, cwd=tmp_path))


# --- 3. Redirection targets are never classified as commands ---

REDIRECTION_TARGETS_NOT_COMMANDS = [
    pytest.param("echo hi > docker", id="stdout-target-docker"),
    pytest.param("cat < ssh", id="stdin-target-ssh"),
    pytest.param("> docker", id="bare-stdout-target-docker"),
    pytest.param("< ssh", id="bare-stdin-target-ssh"),
    pytest.param("2> pytest", id="bare-fd-target-pytest"),
    pytest.param("> docker echo hi", id="leading-redirect-target-docker"),
    pytest.param("< ssh cat", id="leading-stdin-target-ssh"),
    pytest.param("2> docker echo hi", id="leading-fd-target-docker"),
    pytest.param("echo hi &> docker", id="combined-redirect-target-docker"),
    pytest.param("echo hi &>> ssh", id="combined-append-target-ssh"),
    pytest.param("echo hi > /usr/local/bin/docker", id="path-target-docker"),
    pytest.param("bash -c 'echo hi &> docker'", id="nested-bash-c-combined-target-docker"),
]


@pytest.mark.parametrize("command", REDIRECTION_TARGETS_NOT_COMMANDS)
def test_redirection_target_is_never_classified_as_command(command: str, tmp_path: Path) -> None:
    assert_silent_ok(run_advice("check", command, cwd=tmp_path))


# --- 4. Sample verified across check, claude, and codex adapters ---

ADAPTERS = ["check", "claude", "codex"]

ADAPTER_NOT_ADVISED_SAMPLE = [
    pytest.param("uv run --locked pytest -q scripts/test_x.py 2>&1 | tail -4", id="uv-pytest-2-to-1-pipe"),
    pytest.param("pytest scripts/test_x.py 2>/dev/null", id="pytest-stderr-devnull"),
    pytest.param("pytest scripts/test_x.py &>log", id="pytest-combined-redirect"),
    pytest.param("pytest 2>&1 scripts/test_x.py", id="pytest-redirect-before-file"),
    pytest.param("curl -m 5 https://x 2>&1", id="curl-timeout-redirect"),
    pytest.param("echo hi > docker", id="redirect-target-docker"),
    pytest.param("cat < ssh", id="redirect-target-ssh"),
    pytest.param("> docker echo hi", id="leading-redirect-target-docker"),
    pytest.param("echo hi &> docker", id="combined-redirect-target-docker"),
]

ADAPTER_ADVISED_SAMPLE = [
    pytest.param("pytest 2>&1 | tail", "tests", id="pytest-no-file-redirect"),
    pytest.param("pytest scripts/a.py scripts/b.py 2>&1", "tests", id="pytest-two-files-redirect"),
    pytest.param("docker ps 2>/dev/null", "docker", id="docker-stderr-redirect"),
    pytest.param("curl https://x 2>&1", "network", id="curl-redirect"),
    pytest.param("ssh h uptime > out", "remote", id="ssh-redirect"),
    pytest.param("> out.log docker ps", "docker", id="leading-redirect-before-docker"),
]


@pytest.mark.parametrize("adapter", ADAPTERS)
@pytest.mark.parametrize("command", ADAPTER_NOT_ADVISED_SAMPLE)
def test_not_advised_redirections_across_adapters(
    adapter: str,
    command: str,
    tmp_path: Path,
) -> None:
    assert_silent_ok(_run_adapter(adapter, command, tmp_path))


@pytest.mark.parametrize("adapter", ADAPTERS)
@pytest.mark.parametrize(("command", "category"), ADAPTER_ADVISED_SAMPLE)
def test_advised_redirections_across_adapters(
    adapter: str,
    command: str,
    category: str,
    tmp_path: Path,
) -> None:
    _assert_adapter_advised(adapter, _run_adapter(adapter, command, tmp_path), category)
