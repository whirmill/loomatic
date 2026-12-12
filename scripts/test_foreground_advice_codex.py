#!/usr/bin/env python3
"""Black-box tests for Codex and Pi foreground advice (issue #75) and heredoc handling."""
from __future__ import annotations

import contextlib
import inspect
import io
import json
import re
import shutil
import stat
import subprocess
import sys
import tomllib
from pathlib import Path
from typing import Any

import pytest

sys.dont_write_bytecode = True

import harness_config
import orchestration_config
from bootstrap import BootstrapApp
from gate_python import system_path

REPO = Path(__file__).resolve().parents[1]
SCRIPT = REPO / "mux/lib/foreground_advice.py"
MANIFEST_PATH = REPO / "config/bootstrap.toml"
MANIFEST = tomllib.loads(MANIFEST_PATH.read_text())

EXPECTED_CLAUDE_ADVICE = (
    "Foreground {category} command: its duration is unpredictable and a hang blocks the session. "
    "Run it as a mux-job (`mux-job run NAME -- COMMAND`, then `mux-job wait NAME --foreground` as a "
    "run_in_background command) or with run_in_background, unless it is a quick bounded read."
)

CATEGORY_FIXTURES = [
    ("docker build .", "docker"),
    ("ssh tuxedo uptime", "remote"),
    ("brew install jq", "install"),
    ("pytest", "tests"),
    ("curl https://example.com", "network"),
]


def run_advice(*args: str, stdin: str | None = None, cwd: Path | None = None) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        [sys.executable, "-I", str(SCRIPT), *args],
        input=stdin,
        text=True,
        capture_output=True,
        check=False,
        cwd=cwd,
    )


def bash_payload(command: str, *, run_in_background: bool | None = None, tool_name: str = "Bash") -> str:
    tool_input: dict[str, Any] = {"command": command}
    if run_in_background is not None:
        tool_input["run_in_background"] = run_in_background
    return json.dumps({"tool_name": tool_name, "tool_input": tool_input, "cwd": "/tmp"})


def pi_payload(command: str, *, cwd: str | None = None) -> str:
    payload: dict[str, Any] = {"command": command}
    if cwd is not None:
        payload["cwd"] = cwd
    return json.dumps(payload)


def assert_silent_ok(result: subprocess.CompletedProcess[str]) -> None:
    assert result.returncode == 0, f"expected exit 0, got {result.returncode}; stderr={result.stderr!r}"
    assert result.stdout == "", f"expected no stdout, got {result.stdout!r}"


def assert_category_named(text: str, category: str) -> None:
    assert "mux-job" in text, f"advice must mention 'mux-job': {text!r}"
    assert re.search(rf"\b{re.escape(category)}\b", text.lower()), (
        f"advice must name category {category!r}: {text!r}"
    )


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
    assert_category_named(context, category)
    assert "mux-job wait" in context, f"Codex advice must name 'mux-job wait': {context!r}"
    assert "codex queue" in context, f"Codex advice must name 'codex queue': {context!r}"
    assert "run_in_background" not in context, f"Codex advice must not name Claude's run_in_background: {context!r}"
    return context


def assert_pi_advised(result: subprocess.CompletedProcess[str], category: str) -> str:
    assert result.returncode == 0, f"expected exit 0, got {result.returncode}; stderr={result.stderr!r}"
    lines = result.stdout.splitlines()
    assert len(lines) == 1 and lines[0].strip(), f"expected one plain advice line on stdout, got {result.stdout!r}"
    line = lines[0]
    assert not line.lstrip().startswith("{"), f"Pi adapter must print plain text, not JSON: {line!r}"
    assert_category_named(line, category)
    assert "job_wait" in line, f"Pi advice must name 'job_wait': {line!r}"
    assert "run_in_background" not in line, f"Pi advice must not name Claude's run_in_background: {line!r}"
    assert "codex queue" not in line, f"Pi advice must not name Codex's codex queue: {line!r}"
    return line


def _find_advice_groups(pre_tool_use: list[dict[str, Any]]) -> list[dict[str, Any]]:
    return [
        group
        for group in pre_tool_use
        if any(
            isinstance(hook, dict) and "foreground_advice.py" in str(hook.get("command", ""))
            for hook in group.get("hooks", [])
        )
    ]


def _find_lane_guard_groups(pre_tool_use: list[dict[str, Any]]) -> list[dict[str, Any]]:
    return [
        group
        for group in pre_tool_use
        if any(
            isinstance(hook, dict) and "lane_authority.py" in str(hook.get("command", ""))
            for hook in group.get("hooks", [])
        )
    ]


# --- 1. Codex adapter ---


@pytest.mark.parametrize(("command", "category"), CATEGORY_FIXTURES)
def test_codex_advised_payload_shape(command: str, category: str, tmp_path: Path) -> None:
    assert_codex_advised(run_advice("codex", stdin=bash_payload(command), cwd=tmp_path), category)


@pytest.mark.parametrize(("command", "category"), CATEGORY_FIXTURES)
def test_codex_ignores_run_in_background_field(command: str, category: str, tmp_path: Path) -> None:
    # Codex has no run_in_background field; even if present it must not suppress advice.
    result = run_advice("codex", stdin=bash_payload(command, run_in_background=True), cwd=tmp_path)
    assert_codex_advised(result, category)


@pytest.mark.parametrize(
    "stdin",
    [
        "",
        "not json at all",
        "{broken json",
        "[]",
        "null",
        "42",
        json.dumps({"tool_name": "apply_patch", "tool_input": {"command": "docker build ."}}),
        json.dumps({"tool_name": "mcp__x__y", "tool_input": {"command": "ssh tuxedo uptime"}}),
        json.dumps({"tool_name": "Read", "tool_input": {"command": "pytest"}}),
        json.dumps({"tool_name": "Bash"}),
        json.dumps({"tool_name": "Bash", "tool_input": {}}),
        json.dumps({"tool_name": "Bash", "tool_input": None}),
        json.dumps({"tool_name": "Bash", "tool_input": {"command": None}}),
        json.dumps({"tool_name": "Bash", "tool_input": {"command": 123}}),
        json.dumps({"tool_name": "Bash", "tool_input": {"command": {"cmd": "docker ps"}}}),
        json.dumps({"tool_name": "Bash", "tool_input": {"command": ""}}),
        json.dumps({"tool_name": "Bash", "tool_input": {"command": "   \t\n  "}}),
        bash_payload("git status"),
        bash_payload("echo docker"),
        bash_payload("pytest scripts/test_x.py"),
        bash_payload("mux-job run x -- docker build ."),
    ],
)
def test_codex_non_bash_malformed_or_safe_fails_open(stdin: str, tmp_path: Path) -> None:
    assert_silent_ok(run_advice("codex", stdin=stdin, cwd=tmp_path))


# --- 2. Category parity across claude, codex, pi, and check ---


@pytest.mark.parametrize(("command", "category"), CATEGORY_FIXTURES)
def test_category_parity_across_harnesses(command: str, category: str, tmp_path: Path) -> None:
    check_res = run_advice("check", command, cwd=tmp_path)
    claude_res = run_advice("claude", stdin=bash_payload(command), cwd=tmp_path)
    codex_res = run_advice("codex", stdin=bash_payload(command), cwd=tmp_path)
    pi_res = run_advice("pi", stdin=pi_payload(command), cwd=tmp_path)

    assert check_res.returncode == 0
    assert claude_res.returncode == 0
    check_line = check_res.stdout.rstrip("\n")
    claude_text = json.loads(claude_res.stdout)["hookSpecificOutput"]["additionalContext"]
    codex_text = assert_codex_advised(codex_res, category)
    pi_text = assert_pi_advised(pi_res, category)

    expected_prefix = f"Foreground {category} command: its duration is unpredictable and a hang blocks the session. "
    assert check_line == claude_text
    for label, text in (("claude", claude_text), ("codex", codex_text), ("pi", pi_text)):
        assert text.startswith(expected_prefix), f"{label} advice missing shared opening sentence: {text!r}"

    # Only the mechanism sentence differs across the three harnesses.
    assert claude_text != codex_text
    assert claude_text != pi_text
    assert codex_text != pi_text


# --- 3. Claude unchanged (byte-identical re-pin guard) ---


@pytest.mark.parametrize(("command", "category"), CATEGORY_FIXTURES)
def test_claude_and_check_outputs_are_byte_identical_to_baseline(
    command: str,
    category: str,
    tmp_path: Path,
) -> None:
    expected_text = EXPECTED_CLAUDE_ADVICE.format(category=category)
    expected_json = json.dumps(
        {"hookSpecificOutput": {"hookEventName": "PreToolUse", "additionalContext": expected_text}}
    )

    check_res = run_advice("check", command, cwd=tmp_path)
    assert check_res.returncode == 0
    assert check_res.stdout == expected_text + "\n"

    claude_res = run_advice("claude", stdin=bash_payload(command), cwd=tmp_path)
    assert claude_res.returncode == 0
    assert claude_res.stdout == expected_json + "\n"


# --- 4. Pi adapter ---


@pytest.mark.parametrize(("command", "category"), CATEGORY_FIXTURES)
def test_pi_advised_payload(command: str, category: str, tmp_path: Path) -> None:
    assert_pi_advised(run_advice("pi", stdin=pi_payload(command), cwd=tmp_path), category)
    assert_pi_advised(run_advice("pi", stdin=pi_payload(command, cwd="/tmp"), cwd=tmp_path), category)


@pytest.mark.parametrize(
    "stdin",
    [
        "",
        "not json at all",
        "{broken json",
        "[]",
        "null",
        "42",
        "{}",
        json.dumps({"command": None}),
        json.dumps({"command": 123}),
        json.dumps({"command": ["docker", "ps"]}),
        json.dumps({"command": ""}),
        json.dumps({"command": "   \t\n  "}),
        pi_payload("git status"),
        pi_payload("echo docker"),
        pi_payload("pytest scripts/test_x.py"),
        pi_payload("mux-job run x -- docker build ."),
    ],
)
def test_pi_malformed_missing_or_safe_fails_open(stdin: str, tmp_path: Path) -> None:
    assert_silent_ok(run_advice("pi", stdin=stdin, cwd=tmp_path))


def test_pi_command_beyond_arg_max_via_stdin(tmp_path: Path) -> None:
    # 1.2 MiB exceeds macOS ARG_MAX (1 MiB) and Linux MAX_ARG_STRLEN (128 KiB).
    padding = "a" * 1_200_000
    advised_cmd = f"echo '{padding}' && docker ps"
    safe_cmd = f"echo '{padding}'"

    assert_pi_advised(run_advice("pi", stdin=pi_payload(advised_cmd), cwd=tmp_path), "docker")
    assert_silent_ok(run_advice("pi", stdin=pi_payload(safe_cmd), cwd=tmp_path))


# --- 5. Rendered Codex hook ---


def test_harness_config_foreground_advice_hooks_supports_codex(tmp_path: Path) -> None:
    home = tmp_path.resolve()
    sig = inspect.signature(harness_config.foreground_advice_hooks)
    assert len(sig.parameters) >= 2, (
        f"harness_config.foreground_advice_hooks must accept (home, harness): got {sig}"
    )

    codex_hooks = harness_config.foreground_advice_hooks(home, "codex")
    assert set(codex_hooks.keys()) == {"PreToolUse"}
    group = codex_hooks["PreToolUse"]
    assert group.get("matcher") == "^Bash$"
    hooks = group.get("hooks")
    assert isinstance(hooks, list) and len(hooks) == 1
    hook = hooks[0]
    assert hook.get("type") == "command"
    assert hook.get("timeout") == 5
    assert "onFailure" not in hook, f"Codex advice hook must fail open (no onFailure): {hook!r}"
    cmd = hook.get("command", "")
    assert "foreground_advice.py" in cmd
    assert "codex" in cmd
    assert "lane_authority.py" not in cmd

    # Default harness stays Claude.
    claude_hooks = harness_config.foreground_advice_hooks(home)
    assert "claude" in claude_hooks["PreToolUse"]["hooks"][0]["command"]


def test_codex_hooks_render_includes_foreground_advice_and_is_idempotent(tmp_path: Path) -> None:
    home = tmp_path.resolve()
    local_pre = {"matcher": "Edit", "hooks": [{"type": "command", "command": "local-codex-check"}]}
    local_session = {"hooks": [{"type": "command", "command": "local-codex-session"}]}
    hooks_path = home / ".codex/hooks.json"
    hooks_path.parent.mkdir(parents=True)
    hooks_path.write_text(
        json.dumps({"hooks": {"PreToolUse": [local_pre], "SessionStart": [local_session]}})
    )

    planned = orchestration_config.plan(REPO, home)
    hook_writes = [write for write in planned if write.path == hooks_path]
    assert len(hook_writes) == 1
    rendered = json.loads(hook_writes[0].content.decode())

    pre_tool_use = rendered["hooks"]["PreToolUse"]
    session_start = rendered["hooks"]["SessionStart"]
    assert local_pre in pre_tool_use
    assert local_session in session_start

    expected_guard = harness_config.lane_guard_hooks(home, "codex")["PreToolUse"]
    assert _find_lane_guard_groups(pre_tool_use) == [expected_guard]
    expected_session = harness_config.lane_session_hooks(home)["SessionStart"]
    assert expected_session in session_start

    advice_groups = _find_advice_groups(pre_tool_use)
    assert len(advice_groups) == 1, f"expected one foreground advice PreToolUse group, got {advice_groups!r}"
    advice_group = advice_groups[0]
    assert advice_group.get("matcher") == "^Bash$"
    hooks = advice_group.get("hooks")
    assert isinstance(hooks, list) and len(hooks) == 1
    hook = hooks[0]
    assert hook.get("type") == "command"
    assert hook.get("timeout") == 5
    assert "onFailure" not in hook, f"Codex advice hook must fail open (no onFailure): {hook!r}"
    command = hook.get("command")
    assert isinstance(command, str)
    assert "foreground_advice.py" in command
    assert "codex" in command
    assert "lane_authority.py" not in command

    # Apply twice through BootstrapApp and confirm idempotency (no duplicate advice group).
    for _ in range(2):
        app = BootstrapApp(repo_root=REPO, home=home, manifest=MANIFEST, dry_run=False)
        with contextlib.redirect_stdout(io.StringIO()):
            app.apply_install(
                components=["orchestration"],
                dependencies=[],
                skip_dependency_install=True,
                deps_only=False,
            )

    installed = json.loads(hooks_path.read_text())
    installed_pre = installed["hooks"]["PreToolUse"]
    installed_session = installed["hooks"]["SessionStart"]
    assert len(_find_advice_groups(installed_pre)) == 1
    assert _find_lane_guard_groups(installed_pre) == [expected_guard]
    assert local_pre in installed_pre
    assert expected_session in installed_session
    assert local_session in installed_session
    assert orchestration_config.plan(REPO, home) == []


# --- 6. Installed Codex hook command, end to end ---


def _write_executable(path: Path, body: str) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    if path.exists() or path.is_symlink():
        path.unlink()
    path.write_text(body)
    path.chmod(stat.S_IRWXU | stat.S_IRGRP | stat.S_IXGRP | stat.S_IROTH | stat.S_IXOTH)


def test_installed_codex_hook_command_runs_end_to_end(tmp_path: Path) -> None:
    home = tmp_path.resolve()
    app = BootstrapApp(repo_root=REPO, home=home, manifest=MANIFEST, dry_run=False)
    with contextlib.redirect_stdout(io.StringIO()):
        app.apply_install(
            components=["mux", "orchestration"],
            dependencies=[],
            skip_dependency_install=True,
            deps_only=False,
        )

    installed_script = home / ".local/lib/mux/foreground_advice.py"
    assert installed_script.is_file(), f"mux install did not sync {installed_script}"

    hooks_doc = json.loads((home / ".codex/hooks.json").read_text())
    advice_groups = _find_advice_groups(hooks_doc["hooks"]["PreToolUse"])
    assert len(advice_groups) == 1, f"expected one Codex advice group, got {advice_groups!r}"
    hook_command = advice_groups[0]["hooks"][0]["command"]

    base_env = {"PATH": system_path(), "HOME": str(home)}

    # (a) Advised payload -> valid Codex JSON line.
    advised = subprocess.run(
        ["/bin/sh", "-c", hook_command],
        input=bash_payload("docker ps"),
        text=True,
        capture_output=True,
        check=False,
        env=base_env,
    )
    assert_codex_advised(advised, "docker")

    # (b) Payload without prefilter words -> no python spawned.
    spy_log = tmp_path / "spy.log"
    fake_bin = tmp_path / "fake-bin"
    recorded_python = home / ".local/lib/loomatic/python3"
    spy_script = f"#!/bin/sh\necho \"$*\" >> '{spy_log}'\nexec '{sys.executable}' \"$@\"\n"
    _write_executable(recorded_python, spy_script)
    _write_executable(fake_bin / "python3", spy_script)
    spy_env = {"PATH": f"{fake_bin}:{system_path()}", "HOME": str(home)}

    quiet = subprocess.run(
        ["/bin/sh", "-c", hook_command],
        input=bash_payload("git status"),
        text=True,
        capture_output=True,
        check=False,
        env=spy_env,
    )
    assert_silent_ok(quiet)
    assert not spy_log.exists(), f"prefilter miss must not spawn python, log={spy_log.read_text() if spy_log.exists() else ''!r}"

    # Sanity check: an advised payload DOES hit the spy python.
    advised_via_spy = subprocess.run(
        ["/bin/sh", "-c", hook_command],
        input=bash_payload("docker ps"),
        text=True,
        capture_output=True,
        check=False,
        env=spy_env,
    )
    assert_codex_advised(advised_via_spy, "docker")
    assert spy_log.exists(), "spy python must observe an advised payload"
    spy_log.unlink()

    # (c) Missing script -> exit 0, silent, no python spawned.
    saved_script = tmp_path / "foreground_advice.py.bak"
    shutil.copy2(installed_script, saved_script)
    installed_script.unlink()
    missing = subprocess.run(
        ["/bin/sh", "-c", hook_command],
        input=bash_payload("docker ps"),
        text=True,
        capture_output=True,
        check=False,
        env=spy_env,
    )
    assert_silent_ok(missing)
    assert not spy_log.exists(), "missing script must return before spawning python"

    # (d) Broken python -> exit 0, silent (both recorded python and PATH fallback).
    shutil.copy2(saved_script, installed_script)
    broken_script = "#!/bin/sh\necho 'broken python' >&2\nexit 1\n"
    _write_executable(recorded_python, broken_script)
    broken_recorded = subprocess.run(
        ["/bin/sh", "-c", hook_command],
        input=bash_payload("docker ps"),
        text=True,
        capture_output=True,
        check=False,
        env=base_env,
    )
    assert_silent_ok(broken_recorded)

    recorded_python.unlink()
    _write_executable(fake_bin / "python3", broken_script)
    broken_fallback = subprocess.run(
        ["/bin/sh", "-c", hook_command],
        input=bash_payload("docker ps"),
        text=True,
        capture_output=True,
        check=False,
        env={"PATH": f"{fake_bin}:{system_path()}", "HOME": str(home)},
    )
    assert_silent_ok(broken_fallback)


# --- Addendum: Heredoc body is data, not commands ---

HEREDOC_NOT_ADVISED = [
    pytest.param(
        "cat > /tmp/x.md <<'EOF'\n- run uv run --locked pytest -q scripts/\ndocker ps\nEOF",
        id="quoted-eof",
    ),
    pytest.param(
        "cat > /tmp/x.md <<EOF\n- run uv run --locked pytest -q scripts/\ndocker ps\nEOF",
        id="unquoted-eof",
    ),
    pytest.param(
        "cat > /tmp/x.md <<-EOF\n\t- run uv run --locked pytest -q scripts/\n\tdocker ps\n\tEOF",
        id="tab-stripped-eof",
    ),
    pytest.param(
        "python3 - <<'PY'\nimport subprocess\nssh = subprocess.run([\"echo\", \"ok\"])\nPY",
        id="python-heredoc-with-ssh",
    ),
]

HEREDOC_ADVISED = [
    pytest.param(
        "cat > /tmp/x.md <<'EOF'\nhello\nEOF\ndocker ps",
        "docker",
        id="command-after-quoted-eof",
    ),
    pytest.param(
        "cat > /tmp/x.md <<-EOF\n\thello\n\tEOF\ndocker ps",
        "docker",
        id="command-after-tab-stripped-eof",
    ),
    pytest.param(
        "ssh host bash <<EOF\necho hi\nEOF",
        "remote",
        id="advised-command-with-heredoc",
    ),
]


def _run_for_harness(harness: str, command: str, cwd: Path) -> subprocess.CompletedProcess[str]:
    if harness == "check":
        return run_advice("check", command, cwd=cwd)
    if harness in ("claude", "codex"):
        return run_advice(harness, stdin=bash_payload(command), cwd=cwd)
    if harness == "pi":
        return run_advice("pi", stdin=pi_payload(command), cwd=cwd)
    raise AssertionError(f"unknown harness: {harness}")


@pytest.mark.parametrize("harness", ["check", "claude", "codex", "pi"])
@pytest.mark.parametrize("command", HEREDOC_NOT_ADVISED)
def test_heredoc_body_is_not_advised(harness: str, command: str, tmp_path: Path) -> None:
    assert_silent_ok(_run_for_harness(harness, command, tmp_path))


@pytest.mark.parametrize("harness", ["check", "claude", "codex", "pi"])
@pytest.mark.parametrize(("command", "category"), HEREDOC_ADVISED)
def test_heredoc_outer_or_following_command_is_advised(
    harness: str,
    command: str,
    category: str,
    tmp_path: Path,
) -> None:
    result = _run_for_harness(harness, command, tmp_path)
    if harness == "check":
        assert result.returncode == 0
        lines = result.stdout.splitlines()
        assert len(lines) == 1
        assert_category_named(lines[0], category)
    elif harness == "claude":
        assert result.returncode == 0
        data = json.loads(result.stdout)
        assert_category_named(data["hookSpecificOutput"]["additionalContext"], category)
    elif harness == "codex":
        assert_codex_advised(result, category)
    elif harness == "pi":
        assert_pi_advised(result, category)
