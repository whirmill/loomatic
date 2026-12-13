"""Checked-hash bytecode for the installed Python trees (issue #95).

The runtime never writes a cache: the exec-time entry points (shims, pre-push, direnv) run `python -I -B`; the harness
hooks run the lane authority guard and Engram without -B, and they and the launchers set sys.dont_write_bytecode
before importing their modules. Without a cache every lane command compiles the guard and its package again. After a successful sync (the
configuration journal committed: a rolled-back run compiles nothing, so its rollback leaves no orphan __pycache__)
the bootstrap compiles every .py of the managed trees in the home with the recorded hooks' interpreter (HOOK_PYTHON),
in a subprocess so the cache tag and magic are that interpreter's, as checked-hash pyc (PEP 552): the import checks
the source hash, so the checkout's copied mtimes never matter and an edited source is never shadowed. A pyc is
written through a temporary file in its __pycache__ renamed over it, so a killed run leaves no truncated pyc.

The bootstrap owns these __pycache__ directories: anything in one but the current tag's pyc of a source still there
(other tags, removed sources, a temporary file of a killed write) is removed. A checked-hash header covers only the
source, never the marshalled body, so an existing pyc is never trusted or loaded: every source is compiled again on
every real install and its pyc rewritten when the fresh bytes differ. Every install re-records the interpreter, so
every install refreshes every managed tree present, not only the synced ones. Nothing is compiled through a link: a
managed tree reached through a linked segment from the home is skipped, and so is a directory whose __pycache__ is a
link or not a directory and cannot be removed (the compiler creates a missing __pycache__ itself). A compile failure,
or an unreadable __pycache__, is a warning: the source still runs, and the other directories are still compiled.
"""
from __future__ import annotations

import json
import subprocess
from pathlib import Path

from harness_config import HOOK_PYTHON

# The installed Python trees whose bytecode the bootstrap owns. ~/.local/lib/herdr is retired (the herdr component's
# former copies, retired by fingerprint): an edited copy left there is the user's, never compiled.
MANAGED_PYTHON_TREES = (".local/lib/mux", ".local/share/agent-memory")
COMPILE_TIMEOUT_S = 120

# Run by the recorded interpreter as `python -I -B -c COMPILER`, the trees as JSON on stdin; prints one JSON report.
COMPILER = r'''
import importlib.util, json, marshal, os, shutil, stat, sys, tempfile

TAG = sys.implementation.cache_tag
CHECKED_HASH = 0b11
if not TAG:
    sys.exit("this interpreter caches no bytecode (no sys.implementation.cache_tag)")


def fail(report, path, reason):
    report["failed"].append([path, reason])


def remove(path, report):
    try:
        if os.path.isdir(path) and not os.path.islink(path):
            shutil.rmtree(path)
        else:
            os.unlink(path)
        report["removed"] += 1
    except FileNotFoundError:
        pass
    except OSError as error:
        fail(report, path, f"could not remove: {error}")


def is_real_directory(path):
    try:
        return stat.S_ISDIR(os.lstat(path).st_mode)
    except OSError:
        return False


def pyc_bytes(source):
    """The checked-hash pyc of source, compiled now (py_compile's bytes): never derived from an existing pyc."""
    with open(source, "rb") as handle:
        data = handle.read()
    code = compile(data, source, "exec", dont_inherit=True)
    return (importlib.util.MAGIC_NUMBER + CHECKED_HASH.to_bytes(4, "little") + importlib.util.source_hash(data)
            + marshal.dumps(code)), os.stat(source).st_mode


def unchanged(pyc, fresh):
    """Whether pyc is a regular file holding exactly fresh. One descriptor, opened without following a link and
    without blocking (a FIFO or device swapped in), checked with fstat: a path swapped between checks never blocks
    nor redirects the read."""
    try:
        descriptor = os.open(pyc, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK | getattr(os, "O_NOCTTY", 0))
    except OSError:
        return False
    try:
        status = os.fstat(descriptor)
        if not stat.S_ISREG(status.st_mode) or status.st_size != len(fresh):
            return False
        data = b""
        while len(data) <= len(fresh):
            chunk = os.read(descriptor, len(fresh) + 1 - len(data))
            if not chunk:
                break
            data += chunk
        return data == fresh
    except OSError:
        return False
    finally:
        os.close(descriptor)


def write_atomic(pyc, data, mode):
    descriptor, temporary = tempfile.mkstemp(prefix=f".{os.path.basename(pyc)}.", dir=os.path.dirname(pyc))
    try:
        with os.fdopen(descriptor, "wb") as handle:
            handle.write(data)
        os.chmod(temporary, (mode & 0o666) | 0o600)
        os.replace(temporary, pyc)
    except BaseException:
        try:
            os.unlink(temporary)
        except OSError:
            pass
        raise


def tree(root, report):
    for directory, dirnames, filenames in os.walk(root):
        # Not a staging or rollback directory a killed sync left (.name.bootstrap-*).
        dirnames[:] = sorted(name for name in dirnames if name != "__pycache__" and not name.startswith("."))
        sources = {name[:-3] for name in filenames
                   if name.endswith(".py") and not os.path.islink(os.path.join(directory, name))
                   and os.path.isfile(os.path.join(directory, name))}
        cache = os.path.join(directory, "__pycache__")
        if os.path.lexists(cache) and not is_real_directory(cache):
            remove(cache, report)
            if os.path.lexists(cache):
                # Never compile into nor delete from what an unremovable link points at.
                fail(report, cache, "a link or not a directory that could not be removed; this directory is skipped")
                continue
        if os.path.lexists(cache):
            suffix = f".{TAG}.pyc"
            try:
                names = sorted(os.listdir(cache))
            except OSError as error:
                fail(report, cache, f"could not list: {error}; this directory is skipped")
                continue
            for name in names:
                path = os.path.join(cache, name)
                current = name.endswith(suffix) and name[:-len(suffix)] in sources
                if not current or os.path.islink(path) or not os.path.isfile(path):
                    remove(path, report)
            if not sources:
                try:
                    empty = not os.listdir(cache)
                except OSError:
                    empty = False
                if empty:
                    remove(cache, report)
        if not sources:
            continue
        if not os.path.lexists(cache):
            try:
                os.mkdir(cache)
            except FileExistsError:
                pass
            except OSError as error:
                fail(report, cache, f"could not create: {error}; this directory is skipped")
                continue
        if not is_real_directory(cache):
            fail(report, cache, "not a directory; this directory is skipped")
            continue
        for stem in sorted(sources):
            source = os.path.join(directory, stem + ".py")
            pyc = os.path.join(cache, f"{stem}.{TAG}.pyc")
            try:
                fresh, mode = pyc_bytes(source)
                if unchanged(pyc, fresh):
                    report["current"] += 1
                    continue
                write_atomic(pyc, fresh, mode)
                report["compiled"] += 1
            except Exception as error:
                lines = str(error).strip().splitlines()
                fail(report, source, lines[-1] if lines else type(error).__name__)
                if os.path.lexists(pyc):
                    remove(pyc, report)


report = {"tag": TAG, "compiled": 0, "current": 0, "removed": 0, "failed": []}
for root in json.load(sys.stdin):
    tree(root, report)
print(json.dumps(report))
'''


class BytecodeMixin:
    def managed_python_trees(self) -> list[Path]:
        """The managed trees present in the home, never one reached through a link from the home (as hook Python's
        and the harness targets' checks: harness_config.hook_python_problem, safe_target) nor one that resolves
        outside it or into the checkout. A tree that cannot be checked (an unreadable ancestor: Path.is_symlink
        raises EACCES on Python 3.11-3.12) is skipped with a warning, never an aborted install."""
        home = self.home.resolve()
        trees: list[Path] = []
        for relative in MANAGED_PYTHON_TREES:
            tree = self.home / relative
            try:
                current = self.home
                link = None
                for part in Path(relative).parts:
                    current /= part
                    if current.is_symlink():
                        link = current
                        break
                if link is not None:
                    self.runner.log(f"WARNING: ~/{relative} is reached through a link ({link}); "
                                    "its bytecode is not compiled")
                    continue
                if not tree.is_dir():
                    continue
                resolved = tree.resolve()
            except (OSError, RuntimeError) as error:
                self.runner.log(f"WARNING: ~/{relative} cannot be checked ({error}); its bytecode is not compiled")
                continue
            if not resolved.is_relative_to(home) or resolved.is_relative_to(self.repo_root.resolve()):
                self.runner.log(f"WARNING: ~/{relative} resolves outside the home or into the checkout; "
                                "its bytecode is not compiled")
                continue
            trees.append(tree)
        return trees

    def compile_python_trees(self) -> None:
        """Compile the managed trees to checked-hash bytecode with the recorded interpreter; warn, never fail."""
        if self.runner.dry_run:
            return
        trees = self.managed_python_trees()
        if not trees:
            return
        python = self.home / HOOK_PYTHON
        try:
            result = subprocess.run([str(python), "-I", "-B", "-c", COMPILER], input=json.dumps([str(t) for t in trees]),
                                    capture_output=True, text=True, timeout=COMPILE_TIMEOUT_S, check=False,
                                    cwd=self.home)
            if result.returncode != 0:
                lines = result.stderr.strip().splitlines()
                raise ValueError(f"exit {result.returncode}: {lines[-1] if lines else 'no output'}")
            report = json.loads(result.stdout)
            failed = [(str(path), str(reason)) for path, reason in report["failed"]]
            summary = (f"Compiled the installed Python trees to checked-hash bytecode ({report['tag']}): "
                       f"{report['compiled']} written, {report['current']} unchanged, {report['removed']} stale removed")
        except (OSError, subprocess.SubprocessError, ValueError, KeyError, TypeError) as error:
            self.runner.log(f"WARNING: compiling the installed Python bytecode with ~/{HOOK_PYTHON} failed ({error}); "
                            "the installed modules run from source")
            return
        for path, reason in failed:
            self.runner.log(f"WARNING: could not compile {path} ({reason}); it runs from source")
        self.runner.log(summary)
