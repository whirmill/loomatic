"""The two Stage-15 live authentication adapters run only the owner-approved safe operations.

Both tests use a temporary home and fake PATH.  They must never exercise an account, a network, a token refresh or a
model prompt.  The files do not exist before the feature, so their explicit assertions make the base failure a test
assertion rather than an import/collection failure.
"""
from __future__ import annotations

import os
import subprocess
import sys
from pathlib import Path


ROOT = Path(__file__).resolve().parents[2]
CLAUDE_CHECK = ROOT / "installer/checks/check_claude_auth.py"
PI_CHECK = ROOT / "installer/checks/check_pi_credentials.py"


def executable(path: Path, source: str) -> None:
    path.write_text(source)
    path.chmod(0o755)


def test_claude_live_auth_adapter_uses_only_auth_status_json(tmp_path: Path) -> None:
    """VL-2 mutation hook: replacing status with login/refresh/prompt changes the fake's one recorded argv."""
    assert CLAUDE_CHECK.is_file(), "verify --live needs the dedicated Claude auth-status adapter"
    bin_dir = tmp_path / "bin"
    bin_dir.mkdir()
    calls = tmp_path / "calls"
    executable(bin_dir / "claude", """#!/bin/sh
printf '%s\\n' \"$*\" >> \"$CLAUDE_CALLS\"
if [ \"$*\" = \"auth status --json\" ]; then
  printf '%s\\n' '{\"loggedIn\": true}'
  exit 0
fi
printf '%s\\n' 'unexpected Claude operation' >&2
exit 91
""")
    env = {
        "HOME": str(tmp_path / "home"),
        "PATH": f"{bin_dir}{os.pathsep}{os.environ['PATH']}",
        "CLAUDE_CALLS": str(calls),
        "PYTHONDONTWRITEBYTECODE": "1",
    }

    result = subprocess.run([sys.executable, str(CLAUDE_CHECK)], env=env, text=True, capture_output=True, check=False)

    assert result.returncode == 0, result.stderr
    assert calls.read_text().splitlines() == ["auth status --json"]


def test_pi_live_credential_adapter_is_local_and_does_not_run_pi(tmp_path: Path) -> None:
    """VL-2: presence is local/offline; the fake Pi executable makes any inference, refresh or login fail loudly."""
    assert PI_CHECK.is_file(), "verify --live needs the local Pi credential-presence adapter"
    home = tmp_path / "home"
    auth = home / ".pi/agent/auth.json"
    auth.parent.mkdir(parents=True)
    auth.write_text('{"fixture-provider": {"token": "redacted"}}')
    bin_dir = tmp_path / "bin"
    bin_dir.mkdir()
    executable(bin_dir / "pi", "#!/bin/sh\nprintf '%s\\n' 'Pi CLI must not run' >&2\nexit 91\n")
    env = {
        "HOME": str(home),
        "PATH": f"{bin_dir}{os.pathsep}{os.environ['PATH']}",
        "PYTHONDONTWRITEBYTECODE": "1",
    }

    result = subprocess.run([sys.executable, str(PI_CHECK)], env=env, text=True, capture_output=True, check=False)

    assert result.returncode == 0, result.stderr
    assert "redacted" not in result.stdout + result.stderr
