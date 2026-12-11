#!/usr/bin/env python3
"""The bootstrap's error type, its command runner and the configuration journal that rolls back
managed paths when a later component fails. scripts/bootstrap.py re-exports every name here."""
from __future__ import annotations

import contextlib
import hashlib
import os
import shutil
import signal
import subprocess
import tempfile
from collections.abc import Iterable, Mapping
from dataclasses import dataclass
from pathlib import Path

from loomatic_paths import knob, knob_name


def file_fingerprint(path: Path) -> str | None:
    """SHA-256 of a regular file, None when absent; ValueError on a link (the path or an ancestor) or a non-file."""
    if not path.is_absolute():
        raise ValueError(f"Fingerprint path must be absolute: {path}")
    for parent in (path, *path.parents):
        if parent.is_symlink():
            raise ValueError(f"Refusing symlinked path: {parent}")
    if path.exists() and not path.is_file():
        raise ValueError(f"Expected regular file: {path}")
    return hashlib.sha256(path.read_bytes()).hexdigest() if path.exists() else None


# Presence and version probes run with this bound (seconds; LOOMATIC_PROBE_TIMEOUT overrides it), so a tool that waits on a terminal, stdin or the network cannot hang
# a doctor or an install. Installers (package managers, npm, uv, nvm, rustup) are not probes and run unbounded.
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


@dataclass(frozen=True)
class JournalEntry:
    path: Path
    backup: Path | None


class ConfigurationJournal:
    """Restore managed configuration paths if a later component fails.

    Dependency installers deliberately sit outside this journal: they are
    external side effects, not repository-managed configuration. Directory
    roots are journalled as complete trees so an
    excluded machine-local file is restored byte-for-byte along with its
    containing managed root.
    """

    def __init__(self, home: Path, paths: Iterable[Path], *, allowed_paths: Iterable[Path] = (), conditional_paths: Iterable[Path] = ()) -> None:
        self.home = home
        self.created_home = False
        unique_paths = sorted(set(paths), key=lambda path: (len(path.parts), path.as_posix()))
        allowed = set(allowed_paths)
        for path in unique_paths:
            if not path.is_relative_to(home) and path not in allowed:
                raise BootstrapError(f"Rollback path is outside --home: {path}")
        self.paths = unique_paths
        self.root: Path | None = None
        self.entries: list[JournalEntry] = []
        self.conditional_paths = set(conditional_paths)
        self.written: dict[Path, tuple[str | None, int | None]] = {}

    def note_write(self, path: Path, content: bytes, mode: int) -> None:
        if path in self.conditional_paths:
            self.written[path] = (hashlib.sha256(content).hexdigest(), mode)

    def note_delete(self, path: Path) -> None:
        """Record retirement as an owned absent path, including cross-component writes."""
        if path in self.conditional_paths:
            self.written[path] = (None, None)

    def begin(self) -> None:
        self.created_home = not self.home.exists()
        self.home.mkdir(parents=True, exist_ok=True)
        self.root = Path(tempfile.mkdtemp(prefix=".bootstrap-config-journal-", dir=self.home))
        try:
            for index, path in enumerate(self.paths):
                if not path.exists() and not path.is_symlink():
                    self.entries.append(JournalEntry(path, None))
                    continue
                backup = self.root / str(index)
                if path.is_dir() and not path.is_symlink():
                    shutil.copytree(path, backup, symlinks=True)
                else:
                    backup.parent.mkdir(parents=True, exist_ok=True)
                    shutil.copy2(path, backup, follow_symlinks=False)
                self.entries.append(JournalEntry(path, backup))
        except BaseException:
            # Nothing has changed yet: drop the partial snapshot, so a rollback restores nothing.
            self.entries = []
            self._cleanup()
            raise

    def commit(self) -> None:
        self._cleanup()

    def rollback(self) -> None:
        for entry in reversed(self.entries):
            path = entry.path
            if path in self.conditional_paths:
                expected = self.written.get(path)
                if expected is None:
                    continue  # Not written by this transaction: never restore over another writer.
                try:
                    current = ((file_fingerprint(path), path.stat().st_mode & 0o777)
                               if path.exists() or path.is_symlink() else (None, None))
                except (ValueError, OSError):
                    current = None
                if current != expected:
                    print(f"[bootstrap] Preserving concurrent change during rollback: {path}")
                    continue
            if path.exists() or path.is_symlink():
                if path.is_dir() and not path.is_symlink():
                    shutil.rmtree(path)
                else:
                    path.unlink()
            if entry.backup is None:
                continue
            path.parent.mkdir(parents=True, exist_ok=True)
            if entry.backup.is_dir() and not entry.backup.is_symlink():
                shutil.copytree(entry.backup, path, symlinks=True)
            else:
                shutil.copy2(entry.backup, path, follow_symlinks=False)
        self._cleanup()
        if self.created_home:
            try:
                self.home.rmdir()
            except OSError:
                pass

    def _cleanup(self) -> None:
        if self.root is not None:
            shutil.rmtree(self.root, ignore_errors=True)
            self.root = None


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
