#!/usr/bin/env python3
"""Black-box tests for the warn-only foreground advice hook (issue #66)."""
from __future__ import annotations

import contextlib
import io
import json
import re
import subprocess
import sys
import tomllib
from pathlib import Path
from typing import Any

import pytest

sys.dont_write_bytecode = True

import claude_config
import harness_config
from bootstrap import BootstrapApp
from gate_python import system_path

REPO = Path(__file__).resolve().parents[1]
SCRIPT = REPO / "mux/lib/foreground_advice.py"
MANIFEST_PATH = REPO / "config/bootstrap.toml"
MANIFEST = tomllib.loads(MANIFEST_PATH.read_text())


def run_advice(*args: str, stdin: str | None = None, cwd: Path | None = None) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        [sys.executable, "-I", str(SCRIPT), *args],
        input=stdin,
        text=True,
        capture_output=True,
        check=False,
        cwd=cwd,
    )


def claude_payload(command: str, *, run_in_background: bool | None = None, tool_name: str = "Bash") -> str:
    tool_input: dict[str, Any] = {"command": command}
    if run_in_background is not None:
        tool_input["run_in_background"] = run_in_background
    return json.dumps({"tool_name": tool_name, "tool_input": tool_input, "cwd": "/tmp"})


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


def assert_silent_ok(result: subprocess.CompletedProcess[str]) -> None:
    assert result.returncode == 0, f"expected exit 0, got {result.returncode}; stderr={result.stderr!r}"
    assert result.stdout == "", f"expected no stdout, got {result.stdout!r}"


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
    context = hso.get("additionalContext")
    assert isinstance(context, str) and context.strip(), f"missing additionalContext: {data!r}"
    assert set(hso.keys()) == {"hookEventName", "additionalContext"}, f"unexpected hookSpecificOutput keys: {data!r}"
    assert_advised_text(context, category)
    return context


# --- CLI shape & fail-open behavior ---


def test_check_accepts_single_string_and_joined_words(tmp_path: Path) -> None:
    assert_check_advised(run_advice("check", "docker ps", cwd=tmp_path), "docker")
    assert_check_advised(run_advice("check", "docker", "ps", cwd=tmp_path), "docker")
    assert_silent_ok(run_advice("check", "echo docker", cwd=tmp_path))
    assert_silent_ok(run_advice("check", "echo", "docker", cwd=tmp_path))


@pytest.mark.parametrize(
    "args",
    [
        (),
        ("unknown",),
        ("unknown", "docker", "ps"),
        ("codex", "docker ps"),
        ("check",),
        ("check", ""),
        ("check", "   \t\n  "),
    ],
)
def test_unknown_missing_or_empty_args_fail_open(args: tuple[str, ...], tmp_path: Path) -> None:
    assert_silent_ok(run_advice(*args, cwd=tmp_path))


@pytest.mark.parametrize(
    ("command", "category"),
    [
        ("docker build .", "docker"),
        ("ssh tuxedo uptime", "remote"),
        ("brew install jq", "install"),
        ("pytest", "tests"),
        ("curl https://example.com", "network"),
    ],
)
def test_claude_advised_payload_shape(command: str, category: str, tmp_path: Path) -> None:
    assert_claude_advised(run_advice("claude", stdin=claude_payload(command), cwd=tmp_path), category)
    assert_claude_advised(
        run_advice("claude", stdin=claude_payload(command, run_in_background=False), cwd=tmp_path),
        category,
    )


@pytest.mark.parametrize(
    "command",
    [
        "docker build .",
        "ssh tuxedo uptime",
        "brew install jq",
        "pytest",
        "curl https://example.com",
    ],
)
def test_claude_skips_when_run_in_background_is_true(command: str, tmp_path: Path) -> None:
    assert_silent_ok(run_advice("claude", stdin=claude_payload(command, run_in_background=True), cwd=tmp_path))


@pytest.mark.parametrize(
    "stdin",
    [
        "",
        "not json at all",
        "{broken json",
        "[]",
        "null",
        "42",
        json.dumps({"tool_name": "Read", "tool_input": {"file_path": "/tmp/docker", "command": "docker build ."}}),
        json.dumps({"tool_name": "Edit", "tool_input": {"command": "ssh tuxedo uptime"}}),
        json.dumps({"tool_name": "Write", "tool_input": {"command": "pytest"}}),
        json.dumps({"tool_name": "Bash"}),
        json.dumps({"tool_name": "Bash", "tool_input": {}}),
        json.dumps({"tool_name": "Bash", "tool_input": None}),
        json.dumps({"tool_name": "Bash", "tool_input": {"command": None}}),
        json.dumps({"tool_name": "Bash", "tool_input": {"command": 123}}),
        json.dumps({"tool_name": "Bash", "tool_input": {"command": ""}}),
        json.dumps({"tool_name": "Bash", "tool_input": {"command": "   \t\n  "}}),
    ],
)
def test_claude_malformed_or_non_bash_payloads_fail_open(stdin: str, tmp_path: Path) -> None:
    assert_silent_ok(run_advice("claude", stdin=stdin, cwd=tmp_path))


# --- Category detection ---


@pytest.mark.parametrize(
    "command",
    [
        "docker ps",
        "docker build .",
        "docker --context tuxedo info",
        "docker compose up -d",
        "docker-compose up -d",
        "podman ps",
        "podman build .",
        "/usr/local/bin/docker ps",
        "/opt/homebrew/bin/podman images",
    ],
)
def test_category_docker(command: str, tmp_path: Path) -> None:
    assert_check_advised(run_advice("check", command, cwd=tmp_path), "docker")


@pytest.mark.parametrize(
    "command",
    [
        "ssh tuxedo uptime",
        "scp file.txt tuxedo:/tmp/",
        "rsync -av ./ tuxedo:/tmp/",
        "mosh tuxedo",
        "rex -S tuxedo list",
        "rex --server tuxedo whoami",
        "rex --server=tuxedo whoami",
        "rex whoami -S tuxedo",
        "/usr/bin/ssh tuxedo uptime",
    ],
)
def test_category_remote(command: str, tmp_path: Path) -> None:
    assert_check_advised(run_advice("check", command, cwd=tmp_path), "remote")


@pytest.mark.parametrize("command", ["rex whoami", "rex list"])
def test_plain_rex_without_server_is_not_advised(command: str, tmp_path: Path) -> None:
    assert_silent_ok(run_advice("check", command, cwd=tmp_path))


@pytest.mark.parametrize(
    "command",
    [
        "brew install jq",
        "brew upgrade",
        "brew reinstall git",
        "brew update",
        "/opt/homebrew/bin/brew install ripgrep",
        "npm install",
        "npm i lodash",
        "npm ci",
        "pnpm install",
        "pnpm i",
        "pnpm add zod",
        "yarn install",
        "yarn add react",
        "uv tool install ruff",
        "uv sync",
        "uv sync --locked",
        "pip install requests",
        "pip3 install requests",
        "python3 -m pip install requests",
        "python3 scripts/bootstrap.py install --yes",
        "python /abs/path/to/bootstrap.py install",
    ],
)
def test_category_install(command: str, tmp_path: Path) -> None:
    assert_check_advised(run_advice("check", command, cwd=tmp_path), "install")


@pytest.mark.parametrize(
    "command",
    [
        "brew list",
        "brew info jq",
        "npm --version",
        "uv tool list",
        "pip list",
        "python3 scripts/bootstrap.py status",
    ],
)
def test_non_install_subcommands_are_not_advised(command: str, tmp_path: Path) -> None:
    assert_silent_ok(run_advice("check", command, cwd=tmp_path))


@pytest.mark.parametrize(
    "command",
    [
        "pytest",
        "pytest -q",
        "pytest -k test_foo",
        "pytest scripts/",
        "pytest scripts",
        "pytest scripts/test_a.py scripts/test_b.py",
        "pytest -n auto scripts/test_x.py",
        "pytest -n 4 scripts/test_x.py",
        "pytest --numprocesses auto scripts/test_x.py",
        "pytest --numprocesses=2 scripts/test_x.py",
        "python -m pytest",
        "python3 -m pytest",
        "python3 -m pytest scripts/",
        "python3 -m pytest scripts/test_a.py scripts/test_b.py",
        "python3 -m pytest -n auto scripts/test_x.py",
        "uv run pytest",
        "uv run --locked pytest",
        "uv run --locked pytest scripts/test_a.py scripts/test_b.py",
        "uv run --locked pytest -n auto scripts/test_x.py",
        "python3 scripts/check_all.py",
        "python3 scripts/check_all.py --changed --runtime-only",
        "python /tmp/repo/scripts/check_all.py",
        "/usr/local/bin/pytest",
    ],
)
def test_category_tests(command: str, tmp_path: Path) -> None:
    assert_check_advised(run_advice("check", command, cwd=tmp_path), "tests")


@pytest.mark.parametrize(
    "command",
    [
        "pytest scripts/test_x.py",
        "pytest scripts/test_x.py::Class::test",
        "pytest -q scripts/test_x.py",
        "pytest scripts/test_x.py -q",
        "pytest -x --tb=line -k expr scripts/test_x.py",
        'pytest -q -k "foo or bar" scripts/test_x.py::test_one',
        "python -m pytest scripts/test_x.py",
        "python3 -m pytest -q --tb=line scripts/test_x.py::Class::test",
        "uv run pytest scripts/test_x.py",
        "uv run --locked pytest -q -x scripts/test_x.py::Class::test",
    ],
)
def test_single_file_pytest_without_parallelism_is_exempt(command: str, tmp_path: Path) -> None:
    assert_silent_ok(run_advice("check", command, cwd=tmp_path))


@pytest.mark.parametrize(
    "command",
    [
        "curl https://example.com",
        "curl -fsSL https://example.com/install.sh",
        "curl -X POST https://api.example.com",
        "/usr/bin/curl https://example.com",
        "wget https://example.com/archive.tar.gz",
        "wget -qO- https://example.com",
        "/usr/bin/wget https://example.com/archive.tar.gz",
        "git clone https://github.com/example/repo.git",
        "git clone --depth 1 git@github.com:example/repo.git /tmp/repo",
    ],
)
def test_category_network(command: str, tmp_path: Path) -> None:
    assert_check_advised(run_advice("check", command, cwd=tmp_path), "network")


@pytest.mark.parametrize(
    "command",
    [
        "curl -m 5 https://example.com",
        "curl --max-time 10 https://example.com",
        "curl --max-time=10 https://example.com",
        "curl -fsSL -m 5 https://example.com",
        "wget -T 10 https://example.com/archive.tar.gz",
        "wget --timeout=10 https://example.com/archive.tar.gz",
        "wget --timeout 10 https://example.com/archive.tar.gz",
    ],
)
def test_curl_and_wget_with_timeout_are_exempt(command: str, tmp_path: Path) -> None:
    assert_silent_ok(run_advice("check", command, cwd=tmp_path))


# --- Shell parsing, wrappers, compound commands & exclusions ---


@pytest.mark.parametrize(
    ("command", "category"),
    [
        ("cd /x && docker ps", "docker"),
        ("ls; ssh h uptime", "remote"),
        ("test -f missing || git clone https://example.com/repo.git", "network"),
        ("echo a | ssh h cat", "remote"),
        ("echo hi\ndocker ps", "docker"),
        ("(cd /tmp && docker build .)", "docker"),
        ("{ echo hi; ssh box uptime; }", "remote"),
        ("ids=$(docker ps -q)", "docker"),
        ("echo $(ssh box hostname)", "remote"),
        ("bash -c 'docker ps'", "docker"),
        ('sh -c "ssh box uptime"', "remote"),
        ("zsh -c 'brew install ripgrep'", "install"),
        ("bash -lc 'pytest'", "tests"),
        ("DOCKER_HOST=unix:///tmp/d.sock docker ps", "docker"),
        ("FOO=1 BAR=2 pytest", "tests"),
        ("sudo docker ps", "docker"),
        ("env FOO=1 BAR=2 docker build .", "docker"),
        ("time pytest", "tests"),
        ("nice docker ps", "docker"),
        ("nohup ssh box uptime", "remote"),
        ("command docker ps", "docker"),
        ("timeout 30 curl https://example.com", "network"),
        ("timeout 10s docker ps", "docker"),
        ("FOO=1 sudo env BAR=2 timeout 30 docker ps", "docker"),
        # Several categories in one command: names at least the first one found.
        ("docker ps && ssh h uptime", "docker"),
        ("ssh h uptime; brew install jq", "remote"),
        ("curl https://example.com && pytest", "network"),
        ("npm install && docker build .", "install"),
    ],
)
def test_shell_compound_forms_and_wrappers(command: str, category: str, tmp_path: Path) -> None:
    assert_check_advised(run_advice("check", command, cwd=tmp_path), category)


@pytest.mark.parametrize(
    "command",
    [
        # Already wrapped in mux/lane orchestration commands.
        "mux-job run x -- docker build .",
        "mux-job run t -- ssh tuxedo uptime",
        "mux-service start web -- docker compose up",
        "herdr-service start web -- docker compose up",
        "lane send a 'run pytest'",
        "lane start --role test-author",
        "lane-heavy pytest",
        "lane-heavy npm install",
        # Words in argument or quoted-string positions, never command position.
        "echo docker",
        "rg -n ssh docs",
        'git commit -m "docker and ssh fix"',
        "grep pytest x",
        "cat ~/.ssh/config",
        "printf '%s' 'brew install x'",
        'echo "foo; docker ps"',
        "echo '$(docker ps)'",
        "rg -n 'check_all\\.py' scripts/",
        "bash -c 'echo docker'",
        "bash -c 'pytest scripts/test_x.py'",
        # Quick local reads.
        "git status",
        "git log --oneline -3",
        "gh pr view 1 --json state",
        "rg x",
        "ls",
        "uptime",
    ],
)
def test_never_advised_commands(command: str, tmp_path: Path) -> None:
    assert_silent_ok(run_advice("check", command, cwd=tmp_path))
    assert_silent_ok(run_advice("claude", stdin=claude_payload(command), cwd=tmp_path))


# --- Managed Claude Code settings & install manifest ---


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


def test_claude_settings_render_includes_foreground_advice_and_is_idempotent(
    tmp_path: Path,
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    monkeypatch.setenv("CLAUDE_CONFIG_DIR", "")
    home = tmp_path.resolve()
    local_group = {"matcher": "Edit", "hooks": [{"type": "command", "command": "local-check"}]}
    settings_path = home / ".claude/settings.json"
    settings_path.parent.mkdir(parents=True)
    settings_path.write_text(json.dumps({"hooks": {"PreToolUse": [local_group]}}))

    planned = claude_config.plan(REPO, home)
    settings_writes = [write for write in planned if write.path == settings_path]
    assert len(settings_writes) == 1
    rendered = json.loads(settings_writes[0].content.decode())

    pre_tool_use = rendered["hooks"]["PreToolUse"]
    assert local_group in pre_tool_use

    expected_guard = harness_config.lane_guard_hooks(home, "claude")["PreToolUse"]
    guard_groups = _find_lane_guard_groups(pre_tool_use)
    assert guard_groups == [expected_guard], f"lane guard group changed: {guard_groups!r}"

    advice_groups = _find_advice_groups(pre_tool_use)
    assert len(advice_groups) == 1, f"expected one foreground advice PreToolUse group, got {advice_groups!r}"
    advice_group = advice_groups[0]
    assert advice_group.get("matcher") == "^Bash$"
    assert isinstance(advice_group.get("hooks"), list) and len(advice_group["hooks"]) == 1
    hook = advice_group["hooks"][0]
    assert hook.get("type") == "command"
    timeout = hook.get("timeout")
    assert isinstance(timeout, (int, float)) and not isinstance(timeout, bool) and 0 < timeout <= 10, (
        f"timeout must be at most 10, got {timeout!r}"
    )
    command = hook.get("command")
    assert isinstance(command, str)
    assert "foreground_advice.py" in command
    assert "claude" in command
    assert "lane_authority.py" not in command

    # Apply twice through BootstrapApp and confirm idempotency (no duplicate advice group).
    for _ in range(2):
        app = BootstrapApp(repo_root=REPO, home=home, manifest=MANIFEST, dry_run=False)
        with contextlib.redirect_stdout(io.StringIO()):
            app.apply_install(components=["claude"], dependencies=[], skip_dependency_install=True, deps_only=False)

    installed = claude_config.read_settings(settings_path)
    installed_pre = installed["hooks"]["PreToolUse"]
    assert len(_find_advice_groups(installed_pre)) == 1
    assert _find_lane_guard_groups(installed_pre) == [expected_guard]
    assert local_group in installed_pre
    assert claude_config.plan(REPO, home) == []


def test_bootstrap_manifest_mux_syncs_foreground_advice() -> None:
    manifest = tomllib.loads(MANIFEST_PATH.read_text())
    sync_roots = manifest["components"]["mux"]["sync_roots"]
    matches = [
        entry
        for entry in sync_roots
        if entry.get("source") == "mux/lib/foreground_advice.py"
        and entry.get("target") == "~/.local/lib/mux/foreground_advice.py"
        and entry.get("type") == "file"
    ]
    assert len(matches) == 1, (
        "config/bootstrap.toml [components.mux] must have a file sync_roots entry "
        "from mux/lib/foreground_advice.py to ~/.local/lib/mux/foreground_advice.py"
    )


def test_installed_claude_hook_command_runs_end_to_end(
    tmp_path: Path,
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    monkeypatch.setenv("CLAUDE_CONFIG_DIR", "")
    home = tmp_path.resolve()
    app = BootstrapApp(repo_root=REPO, home=home, manifest=MANIFEST, dry_run=False)
    with contextlib.redirect_stdout(io.StringIO()):
        app.apply_install(components=["mux", "claude"], dependencies=[], skip_dependency_install=True, deps_only=False)

    installed_script = home / ".local/lib/mux/foreground_advice.py"
    assert installed_script.is_file(), f"mux install did not sync {installed_script}"

    settings = claude_config.read_settings(home / ".claude/settings.json")
    advice_groups = _find_advice_groups(settings["hooks"]["PreToolUse"])
    assert len(advice_groups) == 1
    hook_command = advice_groups[0]["hooks"][0]["command"]
    env = {"PATH": system_path(), "HOME": str(home)}

    advised = subprocess.run(
        ["/bin/sh", "-c", hook_command],
        input=claude_payload("docker ps"),
        text=True,
        capture_output=True,
        check=False,
        env=env,
    )
    assert_claude_advised(advised, "docker")

    quiet = subprocess.run(
        ["/bin/sh", "-c", hook_command],
        input=claude_payload("git status"),
        text=True,
        capture_output=True,
        check=False,
        env=env,
    )
    assert_silent_ok(quiet)
