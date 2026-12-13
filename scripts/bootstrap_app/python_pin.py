"""The hooks' and launchers' CPython, pinned and installed with uv (issue #96).

The repository's one pin (harness_config.PYTHON_PIN_FILE, `3.<minor>`; CI's `uv python install` reads the same file)
names the CPython every managed hook, shim and launcher runs on. Every install (never a dry run, which only says what
it would do) makes sure it is in ~/PINNED_PYTHON_DIR: an interpreter already there is used as it is (no reinstall, no
network), else `uv python install <pin> --install-dir ~/PINNED_PYTHON_DIR --no-bin --no-config` puts it there, never
in uv's own directory, ~/.local/bin or the user's default Python (no --default). The interpreter is verified before
anything records it: it runs, is exactly the pinned minor, at least MIN_PYTHON, and imports the standard-library
modules the lane authority guard, Engram and the notifier use. Only then does the install point ~/HOOK_PYTHON at it,
inside the configuration journal (install.py), before the bytecode step compiles with it.

No uv, a failed or timed-out uv, or a candidate that fails verification is one WARNING, never a failed install: the
link keeps its current target while that is an executable file, else (a first install, a dangling or
broken link) it gets the bootstrap's own interpreter, as before the pin. uv refusing downloads
(UV_PYTHON_DOWNLOADS=never, the hermetic test suite's setting) is a decision, not a failure: one plain line, the same
fallback. The installed CPython is uv's external effect, like a dependency: a rolled-back install restores the link,
not the directory; a failed uv run that created the directory removes it again.
"""
from __future__ import annotations

import os
import re
import shutil
import subprocess
from pathlib import Path

from harness_config import HOOK_PYTHON, MIN_PYTHON, PINNED_PYTHON_DIR, PYTHON_PIN_FILE, bootstrap_python

UV_INSTALL_TIMEOUT_S = 600  # one CPython download (~30 MB) and its extraction
VERIFY_TIMEOUT_S = 30
# What the hooks and launchers import from the standard library beyond the builtins (the lane authority guard, Engram's
# sqlite3, the notifier's TLS): a build without one of them is no interpreter for them.
REQUIRED_MODULES = ("dataclasses", "json", "pathlib", "re", "shlex", "shutil", "signal", "sqlite3", "ssl",
                    "subprocess", "tomllib", "urllib.parse")
VERIFY = f"import sys\nimport {', '.join(REQUIRED_MODULES)}\nprint('%d.%d' % tuple(sys.version_info[:2]))\n"


def read_pin(repo: Path) -> str:
    """The repository's pin, `3.<minor>`; ValueError when the file is missing or holds anything else."""
    path = repo / PYTHON_PIN_FILE
    try:
        text = path.read_text(encoding="utf-8")
    except OSError as error:
        raise ValueError(f"cannot read {PYTHON_PIN_FILE}: {error}") from error
    pin = text.strip()
    if len(text.splitlines()) != 1 or not re.fullmatch(r"3\.\d+", pin):
        raise ValueError(f"{PYTHON_PIN_FILE} must hold one `3.<minor>` line, not {text!r}")
    return pin


def candidates(install_dir: Path, pin: str) -> list[Path]:
    """The pinned minor's interpreters uv installed in install_dir (`cpython-<version>-<platform>/bin/python<pin>`):
    the minor-version directory first (uv keeps it on that minor's newest patch), then patch releases, newest first.
    Free-threaded and debug builds (`+freethreaded`, `+debug`) are not candidates."""
    if install_dir.is_symlink() or not install_dir.is_dir():
        return []
    pattern = re.compile(rf"cpython-{re.escape(pin)}(?:\.(\d+))?-.+")
    found: list[tuple[int, Path]] = []
    for entry in install_dir.iterdir():
        match = pattern.fullmatch(entry.name)
        python = entry / "bin" / f"python{pin}"
        if match and python.is_file() and os.access(python, os.X_OK):
            found.append((-1 if match.group(1) is None else int(match.group(1)), python))
    found.sort(key=lambda item: (item[0] != -1, -item[0]))
    return [python for _, python in found]


def python_problem(python: Path | str, pin: str | None, *, cwd: Path) -> str | None:
    """Why `python` cannot be the hooks' interpreter (it does not run, it is not the pinned minor when `pin` is given,
    it is older than MIN_PYTHON, or it lacks a REQUIRED_MODULES module); None when it can."""
    try:
        result = subprocess.run([str(python), "-I", "-c", VERIFY], capture_output=True, text=True,
                                timeout=VERIFY_TIMEOUT_S, stdin=subprocess.DEVNULL, cwd=cwd, check=False)
    except subprocess.TimeoutExpired:
        return f"{python} did not answer within {VERIFY_TIMEOUT_S}s"
    except OSError as error:
        return f"{python} does not run ({error.strerror or error})"
    if result.returncode != 0:
        lines = result.stderr.strip().splitlines()
        return f"{python} exits {result.returncode} ({lines[-1] if lines else 'no output'})"
    lines = result.stdout.strip().splitlines()
    match = re.fullmatch(r"(\d+)\.(\d+)", lines[-1] if lines else "")
    if not match:
        return f"{python} answered no version"
    version = (int(match.group(1)), int(match.group(2)))
    if pin is not None and f"{version[0]}.{version[1]}" != pin:
        return f"{python} is Python {version[0]}.{version[1]}, not the pinned {pin}"
    if version < MIN_PYTHON:
        return f"{python} is Python {version[0]}.{version[1]}, older than {MIN_PYTHON[0]}.{MIN_PYTHON[1]}"
    return None


def created_by(path: Path, home: Path) -> Path | None:
    """The topmost directory of path (itself included) that does not exist yet below home; None when it exists."""
    missing = [part for part in (*reversed(path.parents), path)
               if part.is_relative_to(home) and part != home and not os.path.lexists(part)]
    return missing[0] if missing else None


class PythonPinMixin:
    def uv_executable(self) -> str | None:
        """The bootstrap-managed ~/.local/bin/uv, else the uv on PATH; None without one."""
        managed = self.home / ".local/bin/uv"
        if managed.is_file() and os.access(managed, os.X_OK):
            return str(managed)
        return shutil.which("uv")

    def hooks_python_fallback(self) -> str:
        """The interpreter the link keeps without the pin: its current target while that is absolute and an
        executable file (what the hooks test, harness_config.hook_python_usable; an earlier install verified it), else
        the bootstrap's own (a first install, a dangling link)."""
        link = self.home / HOOK_PYTHON
        if link.is_symlink():
            current = os.readlink(link)
            if os.path.isabs(current) and os.path.isfile(current) and os.access(current, os.X_OK):
                return current
        return bootstrap_python()

    def hooks_python_target(self) -> str:
        """The interpreter this install records at ~/HOOK_PYTHON: the pinned CPython, installed with uv when it is
        not there yet and verified; else, after one WARNING (or one line when uv may not download), the fallback.
        A dry run installs and records nothing: it says which it would do and returns what the link would get."""
        install_dir = self.home / PINNED_PYTHON_DIR
        where = f"~/{PINNED_PYTHON_DIR}"
        try:
            pin = read_pin(self.repo_root)
        except ValueError as error:
            return self.pin_fallback(f"the repository has no usable Python pin ({error})")
        broken: str | None = None
        for python in candidates(install_dir, pin):
            broken = python_problem(python, pin, cwd=self.home)
            if broken is None:
                if self.runner.dry_run:
                    self.runner.log(f"[dry-run] CPython {pin} ({PYTHON_PIN_FILE}) is installed in {where}: {python}")
                return str(python)
        uv = self.uv_executable()
        command = [uv or "uv", "python", "install", pin, "--install-dir", str(install_dir), "--no-bin", "--no-config",
                   *(["--reinstall"] if broken else [])]
        if self.runner.dry_run:
            self.runner.log(f"[dry-run] Would install CPython {pin} ({PYTHON_PIN_FILE}) with uv into {where} for the "
                            f"hooks and launchers: {' '.join(command)}")
            return self.hooks_python_fallback()
        if os.environ.get("UV_PYTHON_DOWNLOADS", "").strip().lower() == "never":
            return self.pin_fallback(f"CPython {pin} is not in {where} and uv may not download it "
                                     "(UV_PYTHON_DOWNLOADS=never)", warn=False)
        if uv is None:
            return self.pin_fallback(f"no uv on PATH or in ~/.local/bin to install CPython {pin} into {where}")
        created = created_by(install_dir, self.home)
        self.runner.log(f"Installing CPython {pin} ({PYTHON_PIN_FILE}) with uv into {where} for the hooks and "
                        f"launchers")
        self.runner.log("$ " + " ".join(command))
        problem: str | None = None
        try:
            result = subprocess.run(command, capture_output=True, text=True, timeout=UV_INSTALL_TIMEOUT_S,
                                    stdin=subprocess.DEVNULL, cwd=self.home, check=False)
            if result.returncode != 0:
                lines = [line for line in result.stderr.strip().splitlines() if line.strip()]
                problem = f"uv exits {result.returncode}: {lines[-1].strip() if lines else 'no output'}"
        except subprocess.TimeoutExpired:
            problem = f"uv did not finish within {UV_INSTALL_TIMEOUT_S}s"
        except OSError as error:
            problem = f"uv does not run ({error.strerror or error})"
        if problem is None:
            found = candidates(install_dir, pin)
            problem = (python_problem(found[0], pin, cwd=self.home) if found
                       else f"uv installed no python{pin} under {where}")
            if problem is None:
                return str(found[0])
        elif created is not None and created.is_dir() and not created.is_symlink():
            shutil.rmtree(created, ignore_errors=True)  # only what this failed run created
        return self.pin_fallback(f"no verified CPython {pin} in {where} ({problem})")

    def pin_fallback(self, reason: str, *, warn: bool = True) -> str:
        """Log why the pin is not used (one WARNING, or one plain line) and return hooks_python_fallback()."""
        target = self.hooks_python_fallback()
        self.runner.log(f"{'WARNING: ' if warn else ''}{reason}; the hooks and launchers run on {target}")
        return target
