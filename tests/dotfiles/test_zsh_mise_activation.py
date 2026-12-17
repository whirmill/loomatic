#!/usr/bin/env python3
"""mise activation in every kind of managed zsh (#171, F7: Node comes from mise; it replaced nvm's per-project Node and
its .nvmrc auto-install): a fake `mise` on PATH answers `mise activate zsh` with a hook that puts a tool directory first
on PATH, as mise does for the user's own configuration."""
from __future__ import annotations

import os
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

from detached import run_detached
from gate_python import SYSTEM_DIRS, python_dir, system_path
from test_zsh_startup import fixture, run_zsh


FAKE_MISE = r"""#!/bin/sh
printf '%s shims=%s\n' "$*" "${MISE_ACTIVATE_SHIMS-unset}" >> "$MISE_TEST_LOG"
if [ "$1" = activate ] && [ "$2" = zsh ]; then
  cat <<'EOS'
export FAKE_MISE_ACTIVE=1
_fake_mise_hook() { path=("$FAKE_MISE_TOOLS" "${(@)path:#$FAKE_MISE_TOOLS}"); export PATH; }
typeset -ga precmd_functions chpwd_functions
precmd_functions+=(_fake_mise_hook)
chpwd_functions+=(_fake_mise_hook)
_fake_mise_hook
EOS
fi
"""
PROBE = 'print -r -- "M|${FAKE_MISE_ACTIVE:-unset}|${commands[node]:-none}|${path[1]}"'
# Bash-compatible word splitting and globbing in an agent's command shell (test_zsh_agent_shell.py).
COMPAT_PROBE = 'v="a b"; set -- $v; echo $#; echo /nonexistent_*'


def mise_fixture(home: Path, *, with_mise: bool = True) -> dict[str, str]:
    """The managed zsh files in an isolated HOME; a fake mise (logging its calls) and the tool directory its hook
    activates, with a node in it."""
    env = fixture(home)
    for name in tuple(env):
        if name.startswith(("MISE_", "__MISE_", "REX_", "NVM_", "FAKE_MISE_")):
            env.pop(name)
    env.pop("LOOMATIC_MISE_ACTIVATE", None)
    tools = home / "mise-tools/bin"
    tools.mkdir(parents=True)
    node = tools / "node"
    node.write_text("#!/bin/sh\necho mise-node\n", encoding="utf-8")
    node.chmod(0o755)
    bin_dir = home / "fake-bin"
    bin_dir.mkdir()
    (home / "proj").mkdir()
    env.update(MISE_TEST_LOG=str(home / "mise-calls.log"), FAKE_MISE_TOOLS=str(tools))
    if with_mise:
        # In ~/.local/bin, which env.zsh puts first before it activates mise: ahead of a login shell's Homebrew prefix.
        mise = home / ".local/bin/mise"
        mise.write_text(FAKE_MISE, encoding="utf-8")
        mise.chmod(0o755)
        env["PATH"] = system_path()
        return env
    # The system directories may hold a real mise (a distro package): link everything else instead.
    for directory in (python_dir(), *(Path(item) for item in SYSTEM_DIRS)):
        for entry in sorted(directory.iterdir()) if directory.is_dir() else ():
            if entry.name != "mise" and not (bin_dir / entry.name).is_symlink():
                (bin_dir / entry.name).symlink_to(entry)
    env["PATH"] = str(bin_dir)
    return env


def mise_calls(home: Path) -> list[str]:
    log = home / "mise-calls.log"
    return log.read_text(encoding="utf-8").splitlines() if log.exists() else []


def run(args: list[str], env: dict[str, str]) -> subprocess.CompletedProcess[str]:
    zsh = shutil.which("zsh")
    assert zsh, "zsh is required"
    return run_detached([zsh, *args], env=env, cwd=env["HOME"], text=True, capture_output=True, check=False,
                        timeout=20)


def rows(output: str) -> list[list[str]]:
    return [line.split("|")[1:] for line in output.replace("\r", "").splitlines() if line.startswith("M|")]


@unittest.skipUnless(shutil.which("zsh"), "zsh absent; mise activation check skipped")
class ZshMiseActivationTests(unittest.TestCase):
    def test_every_shell_kind_activates_mise_once(self) -> None:
        """A lane's `zsh -lc`, an interactive `zsh -ic` and a TTY shell each run `mise activate zsh` once: the tools
        of the user's mise configuration come first on PATH, ahead of ~/.local/bin. Without mise's shims directory
        (MISE_ACTIVATE_SHIMS=false, exported, so mise's prompt hook sees it too): its shims of the installer's tools
        would shadow the managed ~/.local/bin copies, and fail in a directory whose mise.toml is untrusted. A value
        the user exported is kept."""
        with tempfile.TemporaryDirectory(prefix="zsh-mise-") as raw:
            home = Path(raw).resolve()
            env = mise_fixture(home)
            tools = env["FAKE_MISE_TOOLS"]
            for mode in ("-lc", "-ic"):
                (home / "mise-calls.log").unlink(missing_ok=True)
                result = run([mode, PROBE], env)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(rows(result.stdout), [["1", f"{tools}/node", tools]], (mode, result.stdout))
                self.assertEqual(mise_calls(home), ["activate zsh shims=false"], mode)
            (home / "mise-calls.log").unlink(missing_ok=True)
            output = run_zsh(["-lic", PROBE], env, tty=True, cwd=home)
            self.assertEqual(rows(output), [["1", f"{tools}/node", tools]], output)
            self.assertEqual(mise_calls(home), ["activate zsh shims=false"], output)
            (home / "mise-calls.log").unlink(missing_ok=True)
            result = run(["-lc", PROBE], {**env, "MISE_ACTIVATE_SHIMS": "true"})
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(mise_calls(home), ["activate zsh shims=true"], result.stdout)

    def test_without_mise_or_opted_out_nothing_changes(self) -> None:
        """An access-only home (no mise on PATH) starts without an error and without activation; so does a shell with
        LOOMATIC_MISE_ACTIVATE=0, which never runs mise. Non-login shells: a login shell's .zprofile adds Homebrew's
        prefix, where a Mac's own mise would be."""
        with tempfile.TemporaryDirectory(prefix="zsh-mise-absent-") as raw:
            home = Path(raw).resolve()
            env = mise_fixture(home, with_mise=False)
            tools = env["FAKE_MISE_TOOLS"]
            result = run(["-ic", f'{PROBE}; print -r -- "W|${{commands[mise]:-none}}"'], env)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertNotIn("mise", result.stderr)
            self.assertIn("W|none", result.stdout)
            self.assertEqual(rows(result.stdout)[0][0], "unset", result.stdout)
            self.assertNotIn(tools, result.stdout)
            output = run_zsh(["-ic", PROBE], env, tty=True, cwd=home)
            self.assertEqual(rows(output)[0][0], "unset", output)
            self.assertNotIn(tools, output)
        with tempfile.TemporaryDirectory(prefix="zsh-mise-off-") as raw:
            home = Path(raw).resolve()
            env = {**mise_fixture(home), "LOOMATIC_MISE_ACTIVATE": "0"}
            tools = env["FAKE_MISE_TOOLS"]
            for mode in ("-lc", "-ic"):
                result = run([mode, PROBE], env)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(rows(result.stdout)[0][0], "unset", (mode, result.stdout))
                self.assertNotIn(tools, result.stdout, mode)
            output = run_zsh(["-lic", PROBE], env, tty=True, cwd=home)
            self.assertEqual(rows(output)[0][0], "unset", output)
            self.assertEqual(mise_calls(home), [])

    def test_rex_cli_stays_first_and_agent_options_survive_cd(self) -> None:
        """Rex's CLI ($REX_BIN_DIR) stays path[1] at startup and after cd, ahead of what mise's hook adds; an agent's
        command shell keeps its bash-compatible options after mise's hooks ran on cd; in a TTY shell the
        fresh-default-branch hook sits beside mise's chpwd hooks."""
        with tempfile.TemporaryDirectory(prefix="zsh-mise-rex-") as raw:
            home = Path(raw).resolve()
            env = mise_fixture(home)
            rex_bin = home / "rex-bin"
            rex_bin.mkdir()
            env.update(REX_BIN_DIR=str(rex_bin), PATH=f"{rex_bin}{os.pathsep}{env['PATH']}")
            tools = env["FAKE_MISE_TOOLS"]
            command = f'{PROBE}; cd "$HOME/proj"; {PROBE}; cd "$HOME"; {PROBE}'
            result = run(["-lc", command], env)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(rows(result.stdout), [["1", f"{tools}/node", str(rex_bin)]] * 3, result.stdout)
            output = run_zsh(["-lic", command + '; print -r -- "M|${chpwd_functions[(I)zsh_ff_default]}|'
                              '${chpwd_functions[(I)_fake_mise_hook]}|${chpwd_functions[(I)zsh_rex_bin_first]}"'],
                             env, tty=True, cwd=home)
            found = rows(output)
            self.assertEqual(found[:3], [["1", f"{tools}/node", str(rex_bin)]] * 3, output)
            self.assertTrue(all(int(index) for index in found[3]), output)

            marked = {**env, "CLAUDECODE": "1"}
            for path in ('"$HOME/proj"', '"$HOME/proj"; cd "$HOME"'):
                after = run(["-lc", f"cd {path}; {COMPAT_PROBE}"], marked)
                self.assertEqual(after.returncode, 0, after.stderr)
                self.assertEqual(after.stdout.splitlines(), ["2", "/nonexistent_*"], (path, after.stdout))


if __name__ == "__main__":
    unittest.main()
