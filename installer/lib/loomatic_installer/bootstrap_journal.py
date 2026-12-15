#!/usr/bin/env python3
"""The bootstrap's error type, its command runner and the configuration journal that rolls back
managed paths when a later component fails. bootstrap.py (beside it) re-exports every name here."""
from __future__ import annotations

import contextlib
import hashlib
import json
import os
import shutil
import signal
import subprocess
import tempfile
from collections.abc import Callable, Iterable, Mapping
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


JOURNAL_PREFIX = ".bootstrap-config-journal-"
JOURNAL_INDEX = "index.json"


class ConfigurationJournal:
    """Restore managed configuration paths if a later component fails.

    Dependency installers deliberately sit outside this journal: they are
    external side effects, not repository-managed configuration. Directory
    roots are journalled as complete trees so an
    excluded machine-local file is restored byte-for-byte along with its
    containing managed root.

    The snapshot ends with an index (index.json: each path and its backup), so a run killed past the point a
    rollback can run (SIGKILL, a power loss) leaves a journal the next install finds and restores
    (recover_orphans) before it changes anything.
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
        self.root = Path(tempfile.mkdtemp(prefix=JOURNAL_PREFIX, dir=self.home))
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
            # Last, and in one rename: a journal with an index holds a complete snapshot, one without it was cut
            # short before anything changed.
            index = {"format": 1, "conditional": sorted(str(path) for path in self.conditional_paths),
                     "entries": [{"path": str(entry.path), "backup": entry.backup.name if entry.backup else None}
                                 for entry in self.entries]}
            staged = self.root / f"{JOURNAL_INDEX}.tmp"
            staged.write_text(json.dumps(index), encoding="utf-8")
            staged.replace(self.root / JOURNAL_INDEX)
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

    @staticmethod
    def recover_orphans(home: Path, *, log: Callable[[str], None], dry_run: bool = False) -> None:
        """Finish what a killed install could not: restore the home from each journal it left, then remove it.

        Called with the home's install lock held, so a journal found here belongs to no running install. A journal
        without an index was cut short while it was taken, before anything changed: it is only removed. A conditional
        path (a kit's Pi file outside the home, which another writer may share) is left as it is and named, since
        what the killed run wrote there is not known. A journal that cannot be read or restored stops the run with
        its path, untouched."""
        for root in sorted(home.glob(f"{JOURNAL_PREFIX}*")):
            if root.is_symlink() or not root.is_dir():
                continue
            index_path = root / JOURNAL_INDEX
            if not index_path.exists():
                if dry_run:
                    log(f"Would remove {root}, the incomplete journal of an interrupted install (it changed nothing)")
                    continue
                log(f"Removing {root}, the incomplete journal of an interrupted install (it changed nothing)")
                shutil.rmtree(root)
                continue
            try:
                index = json.loads(index_path.read_text(encoding="utf-8"))
                conditional = {Path(path) for path in index["conditional"]}
                entries = [JournalEntry(Path(item["path"]), root / item["backup"] if item["backup"] else None)
                           for item in index["entries"]]
            except (OSError, ValueError, KeyError, TypeError) as error:
                raise BootstrapError(f"An interrupted install left the configuration journal {root}, and its index "
                                     f"cannot be read ({error}); restore the paths it holds by hand or remove it, "
                                     "then rerun the install") from error
            for entry in entries:
                if (not entry.path.is_absolute() or (not entry.path.is_relative_to(home) and entry.path not in conditional)
                        or (entry.backup is not None and entry.backup.parent != root)):
                    raise BootstrapError(f"The configuration journal {root} names {entry.path}, outside {home}; "
                                         "nothing was restored: check and remove it by hand, then rerun the install")
            if dry_run:
                log(f"Would restore {len(entries)} configuration paths from {root}, the journal of an interrupted "
                    "install, and remove it")
                continue
            log(f"Restoring the configuration an interrupted install left half-synced, from its journal {root}")
            journal = ConfigurationJournal(home, [entry.path for entry in entries if entry.path.is_relative_to(home)],
                                           allowed_paths=conditional, conditional_paths=conditional)
            journal.root = root
            journal.entries = entries  # a conditional path, never noted as written here, is left alone by rollback
            try:
                journal.rollback()
            except OSError as error:
                raise BootstrapError(f"Restoring the configuration from the interrupted install's journal {root} "
                                     f"failed: {error}; it is kept, rerun the install to retry") from error
            for path in sorted(entry.path for entry in entries if entry.path in conditional):
                log(f"Left {path} as the interrupted install left it (another writer may share it): check it")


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
