"""dotfiles/bash/.bash_profile (the bash-login component, the access-only profile's, stage 8f, #171): a login bash
reads ~/.profile, then an interactive one becomes zsh (~/.local/bin/zsh first, else zsh on PATH) when that zsh starts;
non-interactive logins, a zsh that fails to start and a host without zsh stay bash.

Hermetic: a temporary home with the managed file and fake zsh binaries that record how they were started.
"""
from __future__ import annotations

import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

from detached import run_detached

ROOT = Path(__file__).resolve().parents[2]
BASH = shutil.which("bash") or "bash"
BASH_PROFILE = ROOT / "dotfiles/bash/.bash_profile"
# A zsh that passes the start probe (-fc 'exit 0') and otherwise records its arguments and SHELL.
FAKE_ZSH = """#!/bin/sh
if [ "$1" = -fc ]; then exit {probe}; fi
printf '%s %s SHELL=%s\\n' "{label}" "$*" "$SHELL" >> "$HOME/zsh-started"
"""


@unittest.skipUnless(shutil.which("bash"), "needs bash")
class BashLoginTests(unittest.TestCase):
    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory(prefix="bash-login-")
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name).resolve()
        self.home = self.root / "home"
        self.home.mkdir()
        self.assertTrue(BASH_PROFILE.is_file(), f"{BASH_PROFILE} is missing")
        shutil.copyfile(BASH_PROFILE, self.home / ".bash_profile")
        (self.home / ".profile").write_text('echo "profile read"\n')
        self.path_bin = self.root / "path-bin"
        self.path_bin.mkdir()

    def fake_zsh(self, directory: Path, label: str, probe: int = 0) -> Path:
        directory.mkdir(parents=True, exist_ok=True)
        zsh = directory / "zsh"
        zsh.write_text(FAKE_ZSH.format(label=label, probe=probe))
        zsh.chmod(0o755)
        return zsh

    def login(self, *flags: str) -> subprocess.CompletedProcess[str]:
        """The file as a login bash runs it, interactive with -i: sourced by a bash that reads no system or user
        startup file (a login bash would read /etc/profile first, whose PATH reaches the host's own zsh), on a PATH of
        the fakes alone (each fake is a /bin/sh script)."""
        env = {"HOME": str(self.home), "PATH": str(self.path_bin), "LANG": "C.UTF-8", "TERM": "dumb"}
        return run_detached([BASH, "--norc", "--noprofile", *flags, "-c", '. "$HOME/.bash_profile"; echo still bash'],
                            env=env, capture_output=True, text=True, timeout=30)

    def started(self) -> str:
        record = self.home / "zsh-started"
        return record.read_text() if record.exists() else ""

    def test_an_interactive_login_execs_the_home_zsh_first(self) -> None:
        local = self.fake_zsh(self.home / ".local/bin", "local")
        self.fake_zsh(self.path_bin, "path")
        done = self.login("-i")
        self.assertIn("profile read", done.stdout)
        self.assertNotIn("still bash", done.stdout)
        self.assertEqual(self.started(), f"local -l SHELL={local}\n")

    def test_zsh_on_path_when_the_home_has_none(self) -> None:
        on_path = self.fake_zsh(self.path_bin, "path")
        done = self.login("-i")
        self.assertNotIn("still bash", done.stdout)
        self.assertEqual(self.started(), f"path -l SHELL={on_path}\n")

    def test_a_non_interactive_login_stays_bash(self) -> None:
        self.fake_zsh(self.home / ".local/bin", "local")
        done = self.login()
        self.assertEqual(done.stdout, "profile read\nstill bash\n")
        self.assertEqual(self.started(), "")

    def test_a_zsh_that_fails_to_start_is_skipped(self) -> None:
        self.fake_zsh(self.home / ".local/bin", "broken", probe=1)
        on_path = self.fake_zsh(self.path_bin, "path")
        self.login("-i")
        self.assertEqual(self.started(), f"path -l SHELL={on_path}\n")
        on_path.write_text(FAKE_ZSH.format(label="path", probe=1))
        (self.home / "zsh-started").unlink()
        done = self.login("-i")
        self.assertIn("still bash", done.stdout)
        self.assertEqual(self.started(), "")

    def test_a_zsh_function_or_alias_from_the_profile_never_stands_for_the_zsh_on_path(self) -> None:
        # ~/.profile may define zsh as a function or alias (and ~/.local/bin/zsh may be a directory): only an executable
        # file is started, the one on PATH, by its absolute path.
        for definition in ("zsh() { echo zsh-function; }", "alias zsh='echo zsh-alias'"):
            with self.subTest(definition=definition):
                (self.home / ".profile").write_text(f'echo "profile read"\n{definition}\n')
                (self.home / ".local/bin/zsh").mkdir(parents=True, exist_ok=True)
                on_path = self.fake_zsh(self.path_bin, "path")
                done = self.login("-i")
                self.assertNotIn("still bash", done.stdout)
                self.assertNotIn("zsh-", done.stdout)
                self.assertEqual(self.started(), f"path -l SHELL={on_path}\n")
                (self.home / "zsh-started").unlink()

    def test_no_zsh_stays_bash(self) -> None:
        done = self.login("-i")
        self.assertIn("profile read", done.stdout)
        self.assertIn("still bash", done.stdout)
        self.assertEqual(self.started(), "")


if __name__ == "__main__":
    unittest.main()
