#!/usr/bin/env python3
"""The bootstrap's error type and its command runner: commands logged and run (dry-run aware), presence and version
probes bounded by a timeout. bootstrap.py (beside it) re-exports these names."""
from __future__ import annotations

import contextlib
import os
import signal
import subprocess
from collections.abc import Mapping
from dataclasses import dataclass
from pathlib import Path

from loomatic_paths import knob, knob_name


# Presence and version probes run with this bound (seconds; LOOMATIC_PROBE_TIMEOUT overrides it), so a tool that waits on a terminal, stdin or the network cannot hang
# a doctor or an install. Installers (package managers, mise, npm, uv, rustup) are not probes and run unbounded.
PROBE_TIMEOUT = 60.0
PROBE_TIMEOUT_KNOB = "PROBE_TIMEOUT"
PROBE_TIMEOUT_ENV = knob_name(PROBE_TIMEOUT_KNOB)
PROBE_TIMED_OUT = 124  # The return code a timed-out probe reports, as timeout(1) does.


class BootstrapError(RuntimeError):
    pass


def probe_timeout() -> float:
    found = knob(PROBE_TIMEOUT_KNOB)
    if found is None:
        return PROBE_TIMEOUT
    variable, raw = found
    try:
        return max(0.1, float(raw))
    except ValueError:
        raise BootstrapError(f"{variable} must be a number of seconds, not {raw!r}") from None


def shlex_quote(value: str) -> str:
    if not value:
        return "''"
    if all(ch.isalnum() or ch in "@%_-+=:,./" for ch in value):
        return value
    return "'" + value.replace("'", "'\"'\"'") + "'"


@dataclass
class RunResult:
    command: list[str]
    returncode: int


def unattended_env(command: list[str], env: Mapping[str, str] | None) -> Mapping[str, str] | None:
    """The environment for command: brew gets HOMEBREW_NO_ASK=1, since Homebrew 7 asks before installing
    by default and the bootstrap has already had its plan confirmed (an older Homebrew ignores it)."""
    if not command or Path(command[0]).name != "brew":
        return env
    return {**(os.environ if env is None else env), "HOMEBREW_NO_ASK": "1"}


class Runner:
    def __init__(self, *, dry_run: bool) -> None:
        self.dry_run = dry_run

    def log(self, message: str) -> None:
        print(f"[bootstrap] {message}")

    def run(
        self,
        command: list[str],
        *,
        cwd: Path | None = None,
        check: bool = True,
        capture_output: bool = False,
        dry_run: bool | None = None,
        probe: bool = False,
        env: Mapping[str, str] | None = None,
    ) -> subprocess.CompletedProcess[str] | RunResult:
        """Run command (in env when given, else the inherited environment). A probe (presence or version
        check) reads /dev/null, runs in its own session and is stopped after probe_timeout(); it then fails
        with PROBE_TIMED_OUT and a log line."""
        should_dry_run = self.dry_run if dry_run is None else dry_run
        self.log("$ " + " ".join(shlex_quote(part) for part in command))
        if should_dry_run:
            return RunResult(command=command, returncode=0)
        env = unattended_env(command, env)
        if probe:
            completed = self._probe(command, cwd=cwd, env=env)
            if check and completed.returncode != 0:
                raise BootstrapError(
                    f"Command failed ({completed.returncode}): {' '.join(shlex_quote(part) for part in command)}"
                )
            return completed

        completed = subprocess.run(
            command,
            cwd=str(cwd) if cwd else None,
            text=True,
            capture_output=capture_output,
            check=False,
            env=env,
        )
        if check and completed.returncode != 0:
            raise BootstrapError(
                f"Command failed ({completed.returncode}): {' '.join(shlex_quote(part) for part in command)}"
            )
        return completed

    def _probe(self, command: list[str], *, cwd: Path | None,
               env: Mapping[str, str] | None = None) -> subprocess.CompletedProcess[str]:
        timeout = probe_timeout()
        # Its own session: no controlling terminal to prompt on, and the whole group (a wrapper
        # script and what it started) is killed together.
        with subprocess.Popen(command, cwd=str(cwd) if cwd else None, env=env, stdin=subprocess.DEVNULL,
                              stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
                              start_new_session=True) as process:
            try:
                stdout, stderr = process.communicate(timeout=timeout)
            except BaseException as error:
                with contextlib.suppress(ProcessLookupError, PermissionError):
                    os.killpg(process.pid, signal.SIGKILL)
                process.wait()
                if not isinstance(error, subprocess.TimeoutExpired):
                    raise
                self.log(f"Probe timed out after {timeout:g}s and counts as not present: "
                         + " ".join(shlex_quote(part) for part in command))
                return subprocess.CompletedProcess(command, PROBE_TIMED_OUT, "", "")
        return subprocess.CompletedProcess(command, process.returncode, stdout, stderr)
