"""The Stage-15 live-auth adapters use only safe, local operations and redact account data."""
from __future__ import annotations

import os
import subprocess
import sys
from pathlib import Path

import pytest


ROOT = Path(__file__).resolve().parents[2]
CLAUDE_CHECK = ROOT / "installer/checks/check_claude_auth.py"
PI_CHECK = ROOT / "installer/checks/check_pi_credentials.py"


def executable(path: Path, source: str) -> None:
    path.write_text(source)
    path.chmod(0o755)


def run_check(command: Path, env: dict[str, str]) -> subprocess.CompletedProcess[str]:
    return subprocess.run([sys.executable, str(command)], env=env, text=True, capture_output=True, check=False)


@pytest.mark.parametrize(("status", "exit_code", "expected"), (
    ('{"loggedIn": true, "email": "fixture@example.test", "orgName": "fixture-org", "token": "fixture-token"}', 0, 0),
    ('{"loggedIn": false, "email": "fixture@example.test", "orgId": "fixture-org-id"}', 0, 1),
    ("not JSON: fixture-token", 0, 1),
    ('{"loggedIn": true, "email": "fixture@example.test"}', 17, 1),
))
def test_claude_live_auth_adapter_uses_only_auth_status_json(
        tmp_path: Path, status: str, exit_code: int, expected: int) -> None:
    """VL-2: status's account fields, malformed output, and command failures never reach output."""
    assert CLAUDE_CHECK.is_file(), "verify --live needs the dedicated Claude auth-status adapter"
    bin_dir = tmp_path / "bin"
    bin_dir.mkdir()
    calls = tmp_path / "calls"
    executable(bin_dir / "claude", """#!/bin/sh
printf '%s\\n' "$*" >> "$CLAUDE_CALLS"
if [ "$*" = "auth status --json" ]; then
  printf '%s\\n' "$CLAUDE_STATUS"
  exit "$CLAUDE_EXIT"
fi
printf '%s\\n' 'unexpected Claude operation' >&2
exit 91
""")
    env = {
        "HOME": str(tmp_path / "home"),
        "PATH": f"{bin_dir}{os.pathsep}{os.environ['PATH']}",
        "CLAUDE_CALLS": str(calls),
        "CLAUDE_STATUS": status,
        "CLAUDE_EXIT": str(exit_code),
        "PYTHONDONTWRITEBYTECODE": "1",
    }

    result = run_check(CLAUDE_CHECK, env)

    assert result.returncode == expected
    assert calls.read_text().splitlines() == ["auth status --json"]
    output = result.stdout + result.stderr
    for secret in ("fixture@example.test", "fixture-org", "fixture-org-id", "fixture-token"):
        assert secret not in output


def pi_env(tmp_path: Path, home: Path) -> dict[str, str]:
    bin_dir = tmp_path / "bin"
    bin_dir.mkdir()
    executable(bin_dir / "pi", "#!/bin/sh\nprintf '%s\\n' 'Pi CLI must not run' >&2\nexit 91\n")
    return {
        "HOME": str(home),
        "PATH": f"{bin_dir}{os.pathsep}{os.environ['PATH']}",
        "PYTHONDONTWRITEBYTECODE": "1",
    }


def test_pi_live_credential_adapter_is_local_and_does_not_run_pi(tmp_path: Path) -> None:
    """VL-2: presence is local/offline; the fake Pi executable makes any inference, refresh or login fail loudly."""
    assert PI_CHECK.is_file(), "verify --live needs the local Pi credential-presence adapter"
    home = tmp_path / "home"
    auth = home / ".pi/agent/auth.json"
    auth.parent.mkdir(parents=True)
    auth.write_text('{"fixture-provider": {"token": "credential-secret"}}')

    result = run_check(PI_CHECK, pi_env(tmp_path, home))

    assert result.returncode == 0, result.stderr
    assert "fixture-provider" not in result.stdout + result.stderr
    assert "credential-secret" not in result.stdout + result.stderr


def test_pi_live_credential_adapter_uses_pi_coding_agent_dir_without_printing_it(tmp_path: Path) -> None:
    home = tmp_path / "home"
    agent = tmp_path / "private-agent-dir"
    agent.mkdir()
    (agent / "auth.json").write_text('{"private-provider": {"token": "private-token"}}')
    env = pi_env(tmp_path, home) | {"PI_CODING_AGENT_DIR": str(agent)}

    result = run_check(PI_CHECK, env)

    assert result.returncode == 0, result.stderr
    output = result.stdout + result.stderr
    for secret in ("private-agent-dir", "private-provider", "private-token"):
        assert secret not in output


@pytest.mark.parametrize("contents", (None, "", "not JSON: private-token"))
def test_pi_live_credential_adapter_redacts_missing_empty_and_corrupt_auth(
        tmp_path: Path, contents: str | None) -> None:
    home = tmp_path / "home"
    auth = home / ".pi/agent/auth.json"
    if contents is not None:
        auth.parent.mkdir(parents=True)
        auth.write_text(contents)

    result = run_check(PI_CHECK, pi_env(tmp_path, home))

    assert result.returncode == 1
    assert "private-token" not in result.stdout + result.stderr
