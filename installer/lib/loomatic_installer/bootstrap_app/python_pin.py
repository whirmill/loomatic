"""The hooks' and launchers' CPython, pinned and installed with uv (issue #96).

The repository's one pin (harness_config.PYTHON_PIN_FILE, `3.<minor>`; CI's `uv python install` reads the same file)
names the CPython every managed hook, shim and launcher runs on. Every explicit install (never a dry run, which only says
what it would do, nor the configuration-only sync, which uses one already there) makes sure it is in
~/PINNED_PYTHON_DIR: an interpreter already there is used as it is (no reinstall, no network), else
`uv python install <pin> --install-dir ~/PINNED_PYTHON_DIR --no-bin --no-config --no-cache` puts it
there, never in uv's own directory, ~/.local/bin or the user's default Python (no --default). uv runs without any
inherited UV_* variable (UV_CONFIG_FILE and UV_PYTHON_DOWNLOADS_JSON_URL would replace uv's bundled download URLs and
checksums despite --no-config), and only the package lists' ~/.local/bin/uv or the first uv on PATH's absolute
entries. Nothing in the directory is run or installed into while any path segment from the home down to it is a link
or not a directory, and a candidate counts only while it resolves inside the directory (uv's own minor->patch link
does). The interpreter is verified before anything records it: run with -I -B, it prints exactly one expected line
(a fresh nonce, `cpython`, its version): it is CPython, exactly the pinned minor, at least MIN_PYTHON, and imports the
standard-library modules the hooks, Engram and the notifier use. Only then does the install point ~/HOOK_PYTHON at it
(install.py), before any component writes a hook or launcher that runs on it.

No uv, a failed or timed-out uv, an unreadable or linked directory, or no candidate that passes verification is one
WARNING, never a failed install: the link keeps its current target while that passes the same verification (any
minor >= MIN_PYTHON), was not just rejected and, when spelled under the directory, resolves inside it with no linked
segment, else (a first install, a dangling or broken link) it gets the bootstrap's own interpreter, as before the
pin. uv refusing downloads (UV_PYTHON_DOWNLOADS=never, the hermetic test suite's setting) is a decision, not a
failure: one plain line, the same fallback. The installed CPython is uv's
external effect, like a dependency: a rolled-back install restores the link, not the directory; a uv run that does not
end with a verified interpreter (a failure, a timeout, a signal) removes what it created, never through a link: the
directory when this run created it, then each ancestor this run created while it is still empty (never recursively:
another process's files under ~/.local/share stay), else only the entries it added.
"""
from __future__ import annotations

import importlib.util
import os
import re
import secrets
import shutil
import subprocess
import sys
from collections.abc import Collection
from pathlib import Path

from harness_config import HOOK_PYTHON, MIN_PYTHON, PINNED_PYTHON_DIR, PYTHON_PIN_FILE, bootstrap_python

from .core import CONFIGURATION_ONLY, EXPLICIT_INSTALL
from .packages import lies_under

UV_INSTALL_TIMEOUT_S = 600  # one CPython download (~30 MB) and its extraction
VERIFY_TIMEOUT_S = 10  # below the lane authority guard's own deadline: an interpreter this slow is no hook interpreter
# What the hooks and launchers import from the standard library beyond the builtins (the lane authority guard, Engram's
# sqlite3, the notifier's TLS): a build without one of them is no interpreter for them.
REQUIRED_MODULES = ("dataclasses", "json", "pathlib", "re", "shlex", "shutil", "signal", "sqlite3", "ssl",
                    "subprocess", "tomllib", "urllib.parse")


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


def unsafe_segment(path: Path, home: Path) -> Path | None:
    """The first segment of path below home (path included) that is a link or exists as something other than a
    directory; None when every segment is a real directory or missing."""
    current = home
    for part in path.relative_to(home).parts:
        current /= part
        if current.is_symlink() or (os.path.lexists(current) and not current.is_dir()):
            return current
    return None


def candidates(install_dir: Path, pin: str) -> list[Path]:
    """The pinned minor's interpreters uv installed in install_dir (`cpython-<version>-<platform>/bin/python<pin>`):
    the minor-version directory first (uv keeps it on that minor's newest patch), then patch releases, newest first,
    each group by name. Free-threaded and debug builds (`+freethreaded`, `+debug`) are not candidates, nor is one that
    resolves outside install_dir (uv's own minor->patch link stays inside). [] when install_dir does not exist;
    OSError when it cannot be read. The caller refuses a linked install_dir or ancestor (unsafe_segment)."""
    if not install_dir.is_dir():
        return []
    root = install_dir.resolve(strict=True)
    pattern = re.compile(rf"cpython-{re.escape(pin)}(?:\.(\d+))?-.+")
    found: list[tuple[int, str, Path]] = []
    for entry in install_dir.iterdir():
        match = pattern.fullmatch(entry.name)
        if not match:
            continue
        python = entry / "bin" / f"python{pin}"
        try:
            inside = python.resolve(strict=True).is_relative_to(root)
        except (OSError, RuntimeError):  # missing, a link loop
            continue
        if inside and python.is_file() and os.access(python, os.X_OK):
            found.append((-1 if match.group(1) is None else int(match.group(1)), entry.name, python))
    found.sort(key=lambda item: (item[0] != -1, -item[0], item[1]))
    return [python for _, _, python in found]


def python_problem(python: Path | str, pin: str | None, *, cwd: Path) -> str | None:
    """Why `python` cannot be the hooks' interpreter (it does not run within VERIFY_TIMEOUT_S, its output is anything
    but the one expected line, it is not CPython, not the pinned minor when `pin` is given, older than MIN_PYTHON, or
    it lacks a REQUIRED_MODULES module); None when it can. Run isolated (-I) and without writing bytecode (-B)."""
    nonce = secrets.token_hex(8)
    code = (f"import sys\nimport {', '.join(REQUIRED_MODULES)}\n"
            f"print({nonce!r}, sys.implementation.name, '%d.%d' % tuple(sys.version_info[:2]))\n")
    try:
        result = subprocess.run([str(python), "-I", "-B", "-c", code], capture_output=True, text=True,
                                timeout=VERIFY_TIMEOUT_S, stdin=subprocess.DEVNULL, cwd=cwd, check=False)
    except subprocess.TimeoutExpired:
        return f"{python} did not answer within {VERIFY_TIMEOUT_S}s"
    except (OSError, ValueError) as error:
        return f"{python} does not run ({getattr(error, 'strerror', None) or error})"
    if result.returncode != 0:
        lines = result.stderr.strip().splitlines()
        return f"{python} exits {result.returncode} ({lines[-1] if lines else 'no output'})"
    match = re.fullmatch(rf"{nonce} (\S+) (\d+)\.(\d+)\n", result.stdout)
    if not match:
        return f"{python} did not answer as a Python interpreter (unexpected output)"
    if match.group(1) != "cpython":
        return f"{python} is {match.group(1)}, not CPython"
    version = (int(match.group(2)), int(match.group(3)))
    if pin is not None and f"{version[0]}.{version[1]}" != pin:
        return f"{python} is Python {version[0]}.{version[1]}, not the pinned {pin}"
    if version < MIN_PYTHON:
        return f"{python} is Python {version[0]}.{version[1]}, older than {MIN_PYTHON[0]}.{MIN_PYTHON[1]}"
    return None


def running_python_problem() -> str | None:
    """python_problem (no pin) for the interpreter running the bootstrap, answered in process without spawning it:
    its implementation and version are known here, and each REQUIRED_MODULES module must be found."""
    python = sys.executable
    if sys.implementation.name != "cpython":
        return f"{python} is {sys.implementation.name}, not CPython"
    version = tuple(sys.version_info[:2])
    if version < MIN_PYTHON:
        return f"{python} is Python {version[0]}.{version[1]}, older than {MIN_PYTHON[0]}.{MIN_PYTHON[1]}"
    for name in REQUIRED_MODULES:
        try:
            found = importlib.util.find_spec(name) is not None
        except (ImportError, ValueError):
            found = False
        if not found:
            return f"{python} lacks the {name} module"
    return None


def is_running_python(python: str) -> bool:
    """Whether python resolves to the same file as the interpreter running the bootstrap."""
    running = {os.path.realpath(path) for path in (sys.executable, bootstrap_python()) if path}
    return os.path.realpath(python) in running


def created_by(path: Path, home: Path) -> Path | None:
    """The topmost directory of path (itself included) that does not exist yet below home; None when it exists."""
    missing = [part for part in (*reversed(path.parents), path)
               if part.is_relative_to(home) and part != home and not os.path.lexists(part)]
    return missing[0] if missing else None


def remove_path(path: Path) -> None:
    """Remove path (a directory tree, or a file or link itself), ignoring errors: best-effort cleanup."""
    try:
        if path.is_dir() and not path.is_symlink():
            shutil.rmtree(path, ignore_errors=True)
        else:
            path.unlink(missing_ok=True)
    except OSError:
        pass


def uv_environment() -> dict[str, str]:
    """The environment uv runs in: this one without any UV_* variable (UV_CONFIG_FILE, UV_PYTHON_DOWNLOADS_JSON_URL,
    UV_INSECURE_HOST, mirrors and install dirs would each override what the command line pins)."""
    return {key: value for key, value in os.environ.items() if not key.startswith("UV_")}


class PythonPinMixin:
    def uv_executable(self) -> str | None:
        """The bootstrap-managed ~/.local/bin/uv (the package lists' link into mise's installs, where the agent-shell
        component installs uv on Linux), else the first uv on PATH's absolute entries (an empty or relative entry is
        the working directory: skipped); None without one. An unmanaged ~/.local/bin/uv is only used when PATH names
        it."""
        managed = self.home / ".local/bin/uv"
        installs = self.mise_installs(dict(os.environ) if self.is_own_home() else {})
        if (managed.is_symlink() and lies_under(managed, installs) and managed.is_file()
                and os.access(managed, os.X_OK)):
            return str(managed)
        for entry in os.environ.get("PATH", "").split(os.pathsep):
            if not entry or not os.path.isabs(entry):
                continue
            candidate = os.path.join(entry, "uv")
            if os.path.isfile(candidate) and os.access(candidate, os.X_OK):
                return candidate
        return None

    def hooks_python_fallback(self, rejected: Collection[str] = ()) -> str:
        """The interpreter the link keeps without the pin: its current target while that is absolute, was not just
        rejected, is not reached through an unsafe pin directory (pin_path_refused) and passes python_problem (any
        minor >= MIN_PYTHON; checked in process, without a subprocess, when it resolves to the interpreter running
        the bootstrap), else the bootstrap's own (a first install, a dangling or broken link)."""
        link = self.home / HOOK_PYTHON
        if link.is_symlink():
            current = os.readlink(link)
            refused = {*rejected, *(os.path.realpath(path) for path in rejected)}
            if (os.path.isabs(current) and current not in refused and os.path.realpath(current) not in refused
                    and not self.pin_path_refused(Path(current))
                    and os.path.isfile(current) and os.access(current, os.X_OK)
                    and (running_python_problem() if is_running_python(current)
                         else python_problem(current, None, cwd=self.home)) is None):
                return current
        return bootstrap_python()

    def pin_path_refused(self, target: Path) -> bool:
        """Whether target, spelled under ~/PINNED_PYTHON_DIR, may not be kept or run: a segment from the home down to
        the directory is a link or not a directory, or target does not resolve inside it (an escaping candidate
        link, a `..` leaving it or a linked segment, a missing target, a link loop). Spelled under means any prefix
        of the spelling, each normalized on its own, is inside the directory under the home as spelled or as
        resolved (another spelling of a linked home): a `..` collapsed over the whole path would hide a directory
        the kernel walks through. A leading `//` is read as `/`. The decision is on the resolved target, never on a
        lexical form. A target spelled elsewhere is not refused here."""
        text = str(target)
        if text.startswith("//"):  # POSIX leaves `//` implementation-defined; Linux and macOS read it as `/`
            text = "/" + text.lstrip("/")
        spelled = Path(text)
        prefixes: list[Path] = []
        current = spelled.anchor
        for part in spelled.parts[1 if spelled.anchor else 0:]:
            current = os.path.normpath(os.path.join(current, part))
            prefixes.append(Path(current))
        homes = [self.home]
        try:
            resolved_home = self.home.resolve()
        except (OSError, RuntimeError):
            return True
        if resolved_home != self.home:
            homes.append(resolved_home)
        touched = [home for home in homes
                   if any(prefix.is_relative_to(home / PINNED_PYTHON_DIR) for prefix in prefixes)]
        if not touched:
            return False
        try:
            if any(unsafe_segment(home / PINNED_PYTHON_DIR, home) is not None for home in touched):
                return True
            # As the kernel follows the spelling: every `..` applies after the link before it.
            resolved = spelled.resolve(strict=True)
            return not all(resolved.is_relative_to((home / PINNED_PYTHON_DIR).resolve(strict=True))
                           for home in touched)
        except (OSError, RuntimeError):
            return True

    def hooks_python_target(self) -> str:
        """The interpreter this install records at ~/HOOK_PYTHON: the pinned CPython, installed with uv when it is
        not there yet and verified; else, after one WARNING (or one line when uv may not download), the fallback.
        A configuration-only run (skip_dependency_install) never runs uv: a verified pinned CPython already there,
        else the fallback (the link's current target while it runs Python MIN_PYTHON+), with one line naming the
        explicit install. A dry run installs and records nothing: it says which it would do and returns what the
        link would get."""
        install_dir = self.home / PINNED_PYTHON_DIR
        where = f"~/{PINNED_PYTHON_DIR}"
        try:
            pin = read_pin(self.repo_root)
        except ValueError as error:
            return self.pin_fallback(f"the repository has no usable Python pin ({error})")
        unsafe = unsafe_segment(install_dir, self.home)
        if unsafe is not None:
            return self.pin_fallback(f"{unsafe} is a link or not a directory, so {where} is neither used nor "
                                     "installed into")
        try:
            found = candidates(install_dir, pin)
        except OSError as error:
            return self.pin_fallback(f"cannot read {where} ({error.strerror or error})")
        rejected: list[str] = []
        for python in found:
            if python_problem(python, pin, cwd=self.home) is None:
                if self.runner.dry_run:
                    self.runner.log(f"[dry-run] CPython {pin} ({PYTHON_PIN_FILE}) is installed in {where}: {python}")
                return str(python)
            rejected.append(str(python))
        if getattr(self, "skip_dependency_install", False):
            profile = getattr(self, "profile", None)
            how = (f"the {profile.name} profile installs none" if profile is not None and not profile.package_steps
                   else f"an explicit install puts it there: {EXPLICIT_INSTALL}")
            return self.pin_fallback(f"{'[dry-run] ' if self.runner.dry_run else ''}{CONFIGURATION_ONLY} CPython {pin} "
                                     f"({PYTHON_PIN_FILE}) is not in {where} and is not installed; {how}", warn=False,
                                     rejected=rejected)
        uv = self.uv_executable()
        command = [uv or "uv", "python", "install", pin, "--install-dir", str(install_dir), "--no-bin", "--no-config",
                   "--no-cache", *(["--reinstall"] if rejected else [])]
        if self.runner.dry_run:
            self.runner.log(f"[dry-run] Would install CPython {pin} ({PYTHON_PIN_FILE}) with uv into {where} for the "
                            f"hooks and launchers: {' '.join(command)}")
            return self.hooks_python_fallback(rejected)
        if os.environ.get("UV_PYTHON_DOWNLOADS", "").strip().lower() == "never":
            return self.pin_fallback(f"CPython {pin} is not in {where} and uv may not download it "
                                     "(UV_PYTHON_DOWNLOADS=never)", warn=False, rejected=rejected)
        if uv is None:
            return self.pin_fallback(f"no uv in ~/.local/bin (bootstrap-managed) or on PATH to install CPython {pin} "
                                     f"into {where}", rejected=rejected)
        created = created_by(install_dir, self.home)
        try:
            before = set() if created is not None else set(os.listdir(install_dir))
        except OSError as error:
            return self.pin_fallback(f"cannot read {where} ({error.strerror or error})", rejected=rejected)
        self.runner.log(f"Installing CPython {pin} ({PYTHON_PIN_FILE}) with uv into {where} for the hooks and "
                        f"launchers")
        self.runner.log("$ " + " ".join(command))
        problem: str | None = None
        verified: str | None = None
        try:
            try:
                result = subprocess.run(command, capture_output=True, text=True, timeout=UV_INSTALL_TIMEOUT_S,
                                        stdin=subprocess.DEVNULL, cwd=self.home, env=uv_environment(), check=False)
                if result.returncode != 0:
                    lines = [line for line in result.stderr.strip().splitlines() if line.strip()]
                    problem = f"uv exits {result.returncode}: {lines[-1].strip() if lines else 'no output'}"
            except subprocess.TimeoutExpired:
                problem = f"uv did not finish within {UV_INSTALL_TIMEOUT_S}s"
            except OSError as error:
                problem = f"uv does not run ({error.strerror or error})"
            if problem is None:
                unsafe = unsafe_segment(install_dir, self.home)
                if unsafe is not None:
                    problem = f"{unsafe} is a link or not a directory"
                else:
                    try:
                        found = candidates(install_dir, pin)
                    except OSError as error:
                        found, problem = [], f"cannot read {where} ({error.strerror or error})"
                    for python in found:
                        problem = python_problem(python, pin, cwd=self.home)
                        if problem is None:
                            verified = str(python)
                            break
                        rejected.append(str(python))
                    if not found and problem is None:
                        problem = f"uv installed no python{pin} under {where}"
        finally:
            if verified is None:
                self.remove_pin_leftovers(install_dir, created, before)
        if verified is not None:
            return verified
        return self.pin_fallback(f"no verified CPython {pin} in {where} ({problem})", rejected=rejected)

    def remove_pin_leftovers(self, install_dir: Path, created: Path | None, before: set[str]) -> None:
        """Undo a uv run that did not end with a verified interpreter, never through a link (nothing at all while a
        segment from the home down to install_dir is one): when this run created install_dir, remove it, then each
        ancestor up to the topmost one this run created while it is still empty (rmdir: another process's files keep
        it, and nothing above install_dir is ever removed recursively); else only the entries it added to
        install_dir."""
        if unsafe_segment(install_dir, self.home) is not None:
            return
        if created is not None:
            remove_path(install_dir)
            current = install_dir.parent
            while current != self.home and current.is_relative_to(created):
                if unsafe_segment(current, self.home) is not None:
                    return
                try:
                    current.rmdir()
                except FileNotFoundError:
                    pass
                except OSError:  # not empty (another process wrote there) or not removable: keep it and above
                    return
                current = current.parent
            return
        try:
            added = set(os.listdir(install_dir)) - before
        except OSError:
            return
        for name in added:
            remove_path(install_dir / name)

    def pin_fallback(self, reason: str, *, warn: bool = True, rejected: Collection[str] = ()) -> str:
        """Log why the pin is not used (one WARNING, or one plain line) and return hooks_python_fallback()."""
        target = self.hooks_python_fallback(rejected)
        self.runner.log(f"{'WARNING: ' if warn else ''}{reason}; the hooks and launchers run on {target}")
        return target
