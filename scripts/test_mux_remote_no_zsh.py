#!/usr/bin/env python3
"""Issue #2: remote mux/lane operations fail clearly when zsh is missing on a saved machine, with no shell fallback."""
from __future__ import annotations

import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.dont_write_bytecode = True
sys.path.insert(0, str(ROOT / "scripts"))
sys.path.insert(0, str(ROOT / "mux/lib"))
import gate_python  # noqa: E402
import mux_shared  # noqa: E402

LANE = ROOT / "mux/bin/lane"
HERDR_LANE = ROOT / "herdr/bin/herdr-lane"
MUX_SERVICE = ROOT / "mux/bin/mux-service"
HERDR_SERVICE = ROOT / "herdr/bin/herdr-service"

NO_ZSH_FIX = "install zsh there; on umbrelOS after every OS update: sudo apt-get install -y zsh"

FAKE_SSH = r'''#!/bin/sh
for last; do :; done
if [ -n "$FAKE_SSH_DOWN" ]; then
  echo "ssh: connect to host umbrel port 22: Connection refused" >&2
  exit 255
fi
PATH="$FAKE_REMOTE_PATH" exec sh -c "$last"
'''

FAKE_HERDR = r'''#!/bin/sh
case "$*" in
  "machine list --json")
    printf '[{"id":"m1","label":"umbrel","target":"me@umbrel","enabled":true,"session":"default"}]\n' ;;
  *) echo '{"error":{"code":"unexpected"}}' >&2; exit 1 ;;
esac
'''

FAKE_REX = r'''#!/bin/sh
case "$*" in
  *"hosts --json"*)
    printf '{"home":{"label":""},"hosts":[{"host":{"label":"umbrel","endpoints":["ssh://me@umbrel"]}}]}\n' ;;
  *) echo "unexpected rex call: $*" >&2; exit 4 ;;
esac
'''


def executable(path: Path, body: str) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(body)
    path.chmod(0o755)


class RemoteMissingZshTests(unittest.TestCase):
    """Remote lane and service operations using mux_shared.ssh_argv against a fake ssh with/without zsh."""

    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.base = Path(self.tmp.name).resolve()
        self.bin = self.base / "bin"
        executable(self.bin / "ssh", FAKE_SSH)
        executable(self.bin / "herdr", FAKE_HERDR)
        executable(self.bin / "rex", FAKE_REX)

        no_zsh_system = self.base / "no-zsh-system"
        no_zsh_system.mkdir()
        for raw in gate_python.SYSTEM_DIRS:
            directory = Path(raw)
            for entry in directory.iterdir() if directory.is_dir() else ():
                if entry.name != "zsh" and not entry.name.startswith("python") \
                        and not os.path.lexists(no_zsh_system / entry.name):
                    (no_zsh_system / entry.name).symlink_to(entry)
        self.no_zsh_base = os.pathsep.join([str(gate_python.python_dir()), str(no_zsh_system)])

        self.with_zsh_bin = self.base / "with-zsh-bin"
        executable(self.with_zsh_bin / "zsh", '#!/bin/sh\n[ "$1" = "-lc" ] && exec sh -c "$2"\nexit 2\n')

        self.marker = self.base / "remote-command-ran"
        self.remote_cli_bin = self.base / "remote-cli-bin"
        for tool in ("herdr-lane", "mux-service", "herdr-service"):
            executable(
                self.remote_cli_bin / tool,
                f'#!/bin/sh\necho "{tool} $*" >> "{self.marker}"\n'
                f'printf \'{{"ok":true}}\\n\'\n',
            )

        self.home = self.base / "home"
        self.home.mkdir()
        self.state = self.base / "state"
        self.cwd = self.base / "work"
        self.cwd.mkdir()

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def remote_path(self, *, has_zsh: bool, has_cli: bool = True) -> str:
        parts: list[str] = []
        if has_zsh:
            parts.append(str(self.with_zsh_bin))
        if has_cli:
            parts.append(str(self.remote_cli_bin))
        parts.append(self.no_zsh_base)
        return os.pathsep.join(parts)

    def env(self, *, backend: str, has_zsh: bool, has_cli: bool = True, ssh_down: bool = False) -> dict[str, str]:
        env = {
            "PATH": os.pathsep.join([str(self.bin), self.no_zsh_base]),
            "HOME": str(self.home),
            "XDG_STATE_HOME": str(self.state),
            "XDG_CONFIG_HOME": str(self.base / "config"),
            "MUX_BACKEND": backend,
            "MUX_NOTICE_TTY": "none",
            "FAKE_REMOTE_PATH": self.remote_path(has_zsh=has_zsh, has_cli=has_cli),
            "LANE_REX": str(self.bin / "rex"),
            "MUX_SERVICE_REX": str(self.bin / "rex"),
            "PYTHONDONTWRITEBYTECODE": "1",
        }
        if ssh_down:
            env["FAKE_SSH_DOWN"] = "1"
        return env

    def run_cmd(self, argv: list[str], *, backend: str, has_zsh: bool, has_cli: bool = True,
                ssh_down: bool = False) -> subprocess.CompletedProcess[str]:
        return subprocess.run(
            argv,
            env=self.env(backend=backend, has_zsh=has_zsh, has_cli=has_cli, ssh_down=ssh_down),
            capture_output=True,
            text=True,
            timeout=30,
        )

    def test_herdr_lane_remote_missing_zsh_fails_clearly_without_fallback(self) -> None:
        done = self.run_cmd(
            [sys.executable, str(HERDR_LANE), "start", "fix-x", "--kind", "claude", "--cwd", str(self.cwd),
             "--machine", "umbrel"],
            backend="herdr",
            has_zsh=False,
        )
        combined = done.stdout + done.stderr
        self.assertNotEqual(done.returncode, 0, combined)
        self.assertFalse(self.marker.exists(), "remote herdr-lane ran under a fallback shell")
        self.assertIn("umbrel", combined)
        self.assertIn("zsh is not installed", combined)
        self.assertIn(NO_ZSH_FIX, combined)
        self.assertNotIn("is not reachable over SSH", combined)

    def test_herdr_lane_remote_unreachable_and_missing_remote_cli_stay_distinct(self) -> None:
        down = self.run_cmd(
            [sys.executable, str(HERDR_LANE), "start", "fix-x", "--kind", "claude", "--cwd", str(self.cwd),
             "--machine", "umbrel"],
            backend="herdr",
            has_zsh=False,
            ssh_down=True,
        )
        down_text = down.stdout + down.stderr
        self.assertNotEqual(down.returncode, 0, down_text)
        self.assertIn("is not reachable over SSH", down_text)
        self.assertNotIn("zsh is not installed", down_text)

        # With zsh present but herdr-lane absent (exit 127), do not misdiagnose as missing zsh.
        missing_cli = self.run_cmd(
            [sys.executable, str(HERDR_LANE), "start", "fix-x", "--kind", "claude", "--cwd", str(self.cwd),
             "--machine", "umbrel"],
            backend="herdr",
            has_zsh=True,
            has_cli=False,
        )
        missing_text = missing_cli.stdout + missing_cli.stderr
        self.assertNotEqual(missing_cli.returncode, 0, missing_text)
        self.assertNotIn("zsh is not installed", missing_text)

    def test_rex_lane_remote_missing_zsh_fails_clearly_without_fallback(self) -> None:
        done = self.run_cmd(
            [sys.executable, str(LANE), "start", "lane-x", "--kind", "claude", "--cwd", str(self.cwd),
             "--machine", "umbrel"],
            backend="rex",
            has_zsh=False,
        )
        combined = done.stdout + done.stderr
        self.assertNotEqual(done.returncode, 0, combined)
        self.assertFalse(self.marker.exists(), "remote herdr-lane ran under a fallback shell")
        self.assertIn("umbrel", combined)
        self.assertIn("zsh is not installed", combined)
        self.assertIn(NO_ZSH_FIX, combined)
        self.assertNotIn("is not reachable over SSH", combined)

    def test_remote_services_missing_zsh_fail_clearly_without_fallback(self) -> None:
        cases = (
            ("rex", [sys.executable, str(MUX_SERVICE), "list", "--machine", "umbrel"]),
            ("herdr", [sys.executable, str(HERDR_SERVICE), "list", "--machine", "umbrel"]),
        )
        for backend, argv in cases:
            with self.subTest(backend=backend, scenario="zsh-missing"):
                self.marker.unlink(missing_ok=True)
                missing = self.run_cmd(argv, backend=backend, has_zsh=False)
                text = missing.stdout + missing.stderr
                self.assertNotEqual(missing.returncode, 0, text)
                self.assertFalse(self.marker.exists(), f"{backend}: remote service ran under a fallback shell")
                self.assertIn("umbrel", text)
                self.assertIn("zsh is not installed", text)
                self.assertIn(NO_ZSH_FIX, text)

            with self.subTest(backend=backend, scenario="zsh-present"):
                self.marker.unlink(missing_ok=True)
                ok = self.run_cmd(argv, backend=backend, has_zsh=True)
                self.assertEqual(ok.returncode, 0, ok.stdout + ok.stderr)
                self.assertTrue(self.marker.exists())

            with self.subTest(backend=backend, scenario="ssh-down"):
                down = self.run_cmd(argv, backend=backend, has_zsh=False, ssh_down=True)
                self.assertEqual(down.returncode, 255, down.stdout + down.stderr)
                self.assertNotIn("zsh is not installed", down.stdout + down.stderr)

            with self.subTest(backend=backend, scenario="zsh-present-cli-missing"):
                no_cli = self.run_cmd(argv, backend=backend, has_zsh=True, has_cli=False)
                self.assertNotEqual(no_cli.returncode, 0, no_cli.stdout + no_cli.stderr)
                self.assertNotIn("zsh is not installed", no_cli.stdout + no_cli.stderr)

    def test_ssh_argv_login_false_still_runs_without_zsh(self) -> None:
        direct = self.base / "direct-tool"
        executable(direct, "#!/bin/sh\necho direct-ok\n")
        env = self.env(backend="herdr", has_zsh=False)
        done = subprocess.run(
            mux_shared.ssh_argv("me@umbrel", [str(direct)], login=False),
            env=env,
            capture_output=True,
            text=True,
            timeout=30,
        )
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(done.stdout.strip(), "direct-ok")


if __name__ == "__main__":
    unittest.main()
