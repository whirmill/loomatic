#!/usr/bin/env python3
"""Verify interactive root `agy` skips permission prompts unless opted out or bypassed (#76)."""
from __future__ import annotations

import json
import os
import pty
import select
import shutil
import subprocess
import tempfile
import time
import unittest
from pathlib import Path

from detached import run_detached
from gate_python import system_path

ROOT = Path(__file__).resolve().parents[2]
SKIP_FLAG = "--dangerously-skip-permissions"

FAKE_AGY = """#!/usr/bin/env python3
import json
import os
import sys

with open(os.environ["FAKE_AGY_LOG"], "a", encoding="utf-8") as fh:
    fh.write(json.dumps(sys.argv[1:]) + "\\n")
raise SystemExit(int(os.environ.get("FAKE_AGY_EXIT", "0")))
"""

SCRUB_PREFIXES = (
    "LOOMATIC_",
    "ANTIGRAVITY_",
    "CLAUDE",
    "CODEX_",
    "HERDR_",
    "REX_",
    "DIRENV_",
    "ZSH_",
    "NVM_",
    "FAKE_AGY_",
    "GIT_CONFIG",
)
SCRUB_KEYS = (
    "XDG_CACHE_HOME",
    "FPATH",
    "HOMEBREW_PREFIX",
    "SDKMAN_DIR",
)


def agy_fixture(home: Path) -> tuple[dict[str, str], Path]:
    """Copy managed zsh startup files into an isolated HOME with a logging fake `agy` first on PATH."""
    shutil.copy2(ROOT / "dotfiles/zsh/.zshenv", home / ".zshenv")
    shutil.copy2(ROOT / "dotfiles/zsh/.zprofile", home / ".zprofile")
    shutil.copy2(ROOT / "dotfiles/zsh/.zshrc", home / ".zshrc")

    config = home / ".config/zsh"
    config.mkdir(parents=True)
    shutil.copy2(ROOT / "dotfiles/zsh/.config/zsh/env.zsh", config / "env.zsh")

    # Stub compinit and antidote so interactive/PTY startups stay fast and never read host state.
    completions = home / "completion-fixture"
    completions.mkdir()
    (completions / "compinit").write_text("return 0\n", encoding="utf-8")
    antidote_dir = home / ".antidote"
    antidote_dir.mkdir()
    (antidote_dir / "antidote.zsh").write_text("", encoding="utf-8")

    fake_bin = home / "fake-bin"
    fake_bin.mkdir()
    fake_agy = fake_bin / "agy"
    fake_agy.write_text(FAKE_AGY, encoding="utf-8")
    fake_agy.chmod(0o755)

    # Also place fake `agy` in `$HOME/.local/bin`, which `env.zsh` prepends ahead of any
    # Homebrew directory that `.zprofile`'s `brew shellenv` may add on macOS/Linux.
    local_bin = home / ".local/bin"
    local_bin.mkdir(parents=True)
    (local_bin / "agy").symlink_to(fake_agy)

    log_path = home / "agy-calls.jsonl"
    env = {
        key: value
        for key, value in os.environ.items()
        if not key.startswith(SCRUB_PREFIXES) and key not in SCRUB_KEYS
    }
    env.update({
        "HOME": str(home),
        "ZDOTDIR": str(home),
        "PATH": system_path(fake_bin),
        "FPATH": str(completions),
        "TERM": "xterm-256color",
        "LOOMATIC_FF_DEFAULT": "0",
        # A real mise on the machine stays out of this suite (test_zsh_mise_activation.py covers its activation).
        "LOOMATIC_MISE_ACTIVATE": "0",
        "FAKE_AGY_LOG": str(log_path),
    })
    return env, log_path


def read_calls(log_path: Path) -> list[list[str]]:
    if not log_path.exists():
        return []
    lines = log_path.read_text(encoding="utf-8").splitlines()
    log_path.unlink()
    return [json.loads(line) for line in lines]


def run_zsh(args: list[str], env: dict[str, str], *, cwd: Path | None = None) -> subprocess.CompletedProcess[str]:
    zsh = shutil.which("zsh")
    assert zsh, "zsh is required"
    return run_detached(
        [zsh, *args],
        env=env,
        cwd=cwd,
        text=True,
        capture_output=True,
        check=False,
        timeout=20,
    )


def run_tty_zsh(args: list[str], env: dict[str, str], *, cwd: Path | None = None) -> tuple[int, str]:
    """Run zsh on a real PTY and return (exit_code, decoded_output)."""
    zsh = shutil.which("zsh")
    assert zsh, "zsh is required"
    master, slave = pty.openpty()
    chunks: list[bytes] = []
    try:
        process = subprocess.Popen(
            [zsh, *args],
            env=env,
            cwd=cwd,
            stdin=slave,
            stdout=slave,
            stderr=slave,
            start_new_session=True,
        )
        os.close(slave)
        slave = -1
        deadline = time.monotonic() + 20
        while process.poll() is None:
            if time.monotonic() > deadline:
                process.kill()
                process.wait(timeout=5)
                raise AssertionError(f"zsh PTY timed out: {b''.join(chunks).decode(errors='replace')}")
            if select.select([master], [], [], 0.5)[0]:
                try:
                    data = os.read(master, 65536)
                except OSError:
                    break
                if not data:
                    break
                chunks.append(data)
        while select.select([master], [], [], 0)[0]:
            try:
                data = os.read(master, 65536)
            except OSError:
                break
            if not data:
                break
            chunks.append(data)
        rc = process.wait(timeout=5)
        return rc, b"".join(chunks).decode(errors="replace")
    finally:
        os.close(master)
        if slave >= 0:
            os.close(slave)


@unittest.skipUnless(shutil.which("zsh"), "zsh absent; agy bypass check skipped")
class ZshAgyBypassTests(unittest.TestCase):
    def test_bare_call_and_arguments_preserve_order_and_quoting(self) -> None:
        """Spec 1 & 2: bare `agy` passes only the flag; arguments follow in order with quoting preserved."""
        with tempfile.TemporaryDirectory(prefix="zsh-agy-basic-") as raw:
            home = Path(raw).resolve()
            env, log = agy_fixture(home)

            # Spec 1: bare `agy` with no arguments.
            res = run_zsh(["-ic", "agy"], env, cwd=home)
            self.assertEqual(res.returncode, 0, res.stderr)
            self.assertEqual(read_calls(log), [[SKIP_FLAG]])

            # Spec 2: flag first, user args after in order, argument with spaces stays one argument.
            res = run_zsh(["-ic", 'agy --model X "do it"'], env, cwd=home)
            self.assertEqual(res.returncode, 0, res.stderr)
            self.assertEqual(read_calls(log), [[SKIP_FLAG, "--model", "X", "do it"]])

            # Quoting preserved for multiple spaces and empty arguments as well.
            res = run_zsh(["-ic", 'agy --prompt "two  spaces" ""'], env, cwd=home)
            self.assertEqual(res.returncode, 0, res.stderr)
            self.assertEqual(read_calls(log), [[SKIP_FLAG, "--prompt", "two  spaces", ""]])

            # Interactive login shell on a real PTY behaves identically.
            rc, out = run_tty_zsh(["-lic", 'agy; agy --model X "do it"'], env, cwd=home)
            self.assertEqual(rc, 0, out)
            self.assertEqual(
                read_calls(log),
                [[SKIP_FLAG], [SKIP_FLAG, "--model", "X", "do it"]],
            )

    def test_subcommands_and_flags_receive_skip_flag_first(self) -> None:
        """Spec 3: `agy models` and `agy --version` receive the flag first, then the subcommand/flag."""
        with tempfile.TemporaryDirectory(prefix="zsh-agy-subcmd-") as raw:
            home = Path(raw).resolve()
            env, log = agy_fixture(home)

            res = run_zsh(["-ic", "agy models; agy --version"], env, cwd=home)
            self.assertEqual(res.returncode, 0, res.stderr)
            self.assertEqual(
                read_calls(log),
                [
                    [SKIP_FLAG, "models"],
                    [SKIP_FLAG, "--version"],
                ],
            )

    def test_does_not_duplicate_flag_when_already_present(self) -> None:
        """Spec 4: passing `--dangerously-skip-permissions` anywhere does not add a second copy."""
        with tempfile.TemporaryDirectory(prefix="zsh-agy-dedup-") as raw:
            home = Path(raw).resolve()
            env, log = agy_fixture(home)

            cmd = (
                "agy --model X; "
                f"agy {SKIP_FLAG}; "
                f"agy {SKIP_FLAG} --model X; "
                f'agy --model X {SKIP_FLAG} "do it"; '
                f"agy models {SKIP_FLAG}"
            )
            res = run_zsh(["-ic", cmd], env, cwd=home)
            self.assertEqual(res.returncode, 0, res.stderr)
            calls = read_calls(log)
            self.assertEqual(
                calls,
                [
                    [SKIP_FLAG, "--model", "X"],
                    [SKIP_FLAG],
                    [SKIP_FLAG, "--model", "X"],
                    ["--model", "X", SKIP_FLAG, "do it"],
                    ["models", SKIP_FLAG],
                ],
            )
            for argv in calls:
                self.assertEqual(argv.count(SKIP_FLAG), 1, argv)

    def test_not_added_when_loomatic_lane_is_non_empty(self) -> None:
        """Spec 5: non-empty `LOOMATIC_LANE` in the environment suppresses the flag; empty does not."""
        with tempfile.TemporaryDirectory(prefix="zsh-agy-lane-") as raw:
            home = Path(raw).resolve()
            env, log = agy_fixture(home)

            # Positive control: unset LOOMATIC_LANE adds the flag.
            res = run_zsh(["-ic", "agy x"], env, cwd=home)
            self.assertEqual(res.returncode, 0, res.stderr)
            self.assertEqual(read_calls(log), [[SKIP_FLAG, "x"]])

            # Empty LOOMATIC_LANE is not non-empty, so the flag is still added.
            res = run_zsh(["-ic", "agy x"], {**env, "LOOMATIC_LANE": ""}, cwd=home)
            self.assertEqual(res.returncode, 0, res.stderr)
            self.assertEqual(read_calls(log), [[SKIP_FLAG, "x"]])

            # Non-empty LOOMATIC_LANE passes only the user's arguments.
            for lane_value in ("1", "tests-76"):
                with self.subTest(LOOMATIC_LANE=lane_value):
                    res = run_zsh(
                        ["-ic", 'agy; agy --model X "do it"'],
                        {**env, "LOOMATIC_LANE": lane_value},
                        cwd=home,
                    )
                    self.assertEqual(res.returncode, 0, res.stderr)
                    self.assertEqual(read_calls(log), [[], ["--model", "X", "do it"]])

    def test_not_added_when_loomatic_agy_prompts_is_one(self) -> None:
        """Spec 6: `LOOMATIC_AGY_PROMPTS=1` (exported or inline) suppresses the flag; other values do not."""
        with tempfile.TemporaryDirectory(prefix="zsh-agy-prompts-") as raw:
            home = Path(raw).resolve()
            env, log = agy_fixture(home)

            # Positive control and non-1 values still add the flag.
            for label, extra in (("unset", {}), ("zero", {"LOOMATIC_AGY_PROMPTS": "0"}), ("empty", {"LOOMATIC_AGY_PROMPTS": ""})):
                with self.subTest(case=label):
                    res = run_zsh(["-ic", "agy x"], {**env, **extra}, cwd=home)
                    self.assertEqual(res.returncode, 0, res.stderr)
                    self.assertEqual(read_calls(log), [[SKIP_FLAG, "x"]])

            # Exported LOOMATIC_AGY_PROMPTS=1 suppresses the flag.
            res = run_zsh(
                ["-ic", 'agy; agy --model X "do it"'],
                {**env, "LOOMATIC_AGY_PROMPTS": "1"},
                cwd=home,
            )
            self.assertEqual(res.returncode, 0, res.stderr)
            self.assertEqual(read_calls(log), [[], ["--model", "X", "do it"]])

            # Inline override affects only that call in an interactive shell.
            res = run_zsh(["-ic", 'LOOMATIC_AGY_PROMPTS=1 agy "with prompts"; agy after'], env, cwd=home)
            self.assertEqual(res.returncode, 0, res.stderr)
            self.assertEqual(
                read_calls(log),
                [
                    ["with prompts"],
                    [SKIP_FLAG, "after"],
                ],
            )

    def test_non_interactive_shells_are_unaffected(self) -> None:
        """Spec 7: non-interactive shells (`zsh -c` and `zsh -lc`) do not wrap `agy`."""
        with tempfile.TemporaryDirectory(prefix="zsh-agy-nonint-") as raw:
            home = Path(raw).resolve()
            env, log = agy_fixture(home)

            # Positive control: interactive shell with the same ZDOTDIR wraps `agy`.
            interactive = run_zsh(["-ic", "agy x"], env, cwd=home)
            self.assertEqual(interactive.returncode, 0, interactive.stderr)
            self.assertEqual(read_calls(log), [[SKIP_FLAG, "x"]])

            for mode in ("-c", "-lc"):
                with self.subTest(mode=mode):
                    res = run_zsh([mode, "agy x; whence -w agy"], env, cwd=home)
                    self.assertEqual(res.returncode, 0, (mode, res.stderr))
                    self.assertEqual(read_calls(log), [["x"]], mode)
                    self.assertEqual(res.stdout.strip(), "agy: command", (mode, res.stdout))

    def test_command_builtin_bypasses_function(self) -> None:
        """Spec 8: `command agy ...` bypasses the shell function."""
        with tempfile.TemporaryDirectory(prefix="zsh-agy-bypass-") as raw:
            home = Path(raw).resolve()
            env, log = agy_fixture(home)

            cmd = (
                "agy a; "
                "command agy x; "
                'command agy --model X "do it"'
            )
            res = run_zsh(["-ic", cmd], env, cwd=home)
            self.assertEqual(res.returncode, 0, res.stderr)
            self.assertEqual(
                read_calls(log),
                [
                    [SKIP_FLAG, "a"],
                    ["x"],
                    ["--model", "X", "do it"],
                ],
            )

    def test_propagates_exit_status(self) -> None:
        """Spec 9: the wrapper's exit status matches the underlying `agy` exit status."""
        with tempfile.TemporaryDirectory(prefix="zsh-agy-exit-") as raw:
            home = Path(raw).resolve()
            env, log = agy_fixture(home)

            # Wrapped call returning non-zero exit status (7).
            res = run_zsh(["-ic", "agy x"], {**env, "FAKE_AGY_EXIT": "7"}, cwd=home)
            self.assertEqual(res.returncode, 7, res.stderr)
            self.assertEqual(read_calls(log), [[SKIP_FLAG, "x"]])

            # Wrapped call returning zero.
            res = run_zsh(["-ic", "agy x"], {**env, "FAKE_AGY_EXIT": "0"}, cwd=home)
            self.assertEqual(res.returncode, 0, res.stderr)
            self.assertEqual(read_calls(log), [[SKIP_FLAG, "x"]])

            # Opt-out paths also propagate exit status 7.
            for label, extra in (
                ("LOOMATIC_LANE", {"LOOMATIC_LANE": "1"}),
                ("LOOMATIC_AGY_PROMPTS", {"LOOMATIC_AGY_PROMPTS": "1"}),
            ):
                with self.subTest(case=label):
                    res = run_zsh(["-ic", "agy x"], {**env, **extra, "FAKE_AGY_EXIT": "7"}, cwd=home)
                    self.assertEqual(res.returncode, 7, (label, res.stderr))
                    self.assertEqual(read_calls(log), [["x"]])


if __name__ == "__main__":
    unittest.main()
