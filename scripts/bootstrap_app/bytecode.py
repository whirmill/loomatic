"""Checked-hash bytecode for the installed Python trees (issue #95).

The runtime runs with -B (hooks, shims, launchers): it never writes a cache, so without one every lane command
compiles the guard and its package again. After a successful sync (the configuration journal committed: a rolled-back
run compiles nothing, so its rollback leaves no orphan __pycache__) the bootstrap compiles every .py of the managed
trees in the home with the recorded hooks' interpreter (HOOK_PYTHON), in a subprocess so the cache tag and magic
are that interpreter's, as checked-hash pyc (PEP 552): the import checks the source hash, so the checkout's copied
mtimes never matter and an edited source is never shadowed. py_compile writes through a temporary file renamed over
the pyc in the same directory (importlib._bootstrap_external._write_atomic), so a killed run leaves no truncated pyc.

The bootstrap owns these __pycache__ directories: anything in one but the current tag's pyc of a source still there
(other tags, removed sources, a temporary file of a killed write) is removed. Every install re-records the
interpreter, so every install refreshes every managed tree present, not only the synced ones (a valid pyc is left
as it is). A compile failure is a warning: the source still runs.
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
import importlib.util, json, marshal, os, py_compile, shutil, sys

TAG = sys.implementation.cache_tag
CHECKED_HASH = 0b11
if not TAG:
    sys.exit("this interpreter caches no bytecode (no sys.implementation.cache_tag)")


def valid(pyc, source):
    """pyc is this interpreter's checked-hash pyc of source, with a body that loads."""
    try:
        with open(pyc, "rb") as handle:
            data = handle.read()
        if data[:4] != importlib.util.MAGIC_NUMBER or int.from_bytes(data[4:8], "little") != CHECKED_HASH:
            return False
        with open(source, "rb") as handle:
            if data[8:16] != importlib.util.source_hash(handle.read()):
                return False
        return type(marshal.loads(data[16:])).__name__ == "code"
    except Exception:
        return False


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
        report["failed"].append([path, f"could not remove: {error}"])


def tree(root, report):
    for directory, dirnames, filenames in os.walk(root):
        # Not a staging or rollback directory a killed sync left (.name.bootstrap-*).
        dirnames[:] = sorted(name for name in dirnames if name != "__pycache__" and not name.startswith("."))
        sources = {name[:-3] for name in filenames
                   if name.endswith(".py") and not os.path.islink(os.path.join(directory, name))
                   and os.path.isfile(os.path.join(directory, name))}
        cache = os.path.join(directory, "__pycache__")
        if os.path.islink(cache) or (os.path.lexists(cache) and not os.path.isdir(cache)):
            remove(cache, report)
        elif os.path.isdir(cache):
            suffix = f".{TAG}.pyc"
            for name in sorted(os.listdir(cache)):
                path = os.path.join(cache, name)
                current = name.endswith(suffix) and name[:-len(suffix)] in sources
                if not current or os.path.islink(path) or not os.path.isfile(path):
                    remove(path, report)
            if not sources and not os.listdir(cache):
                remove(cache, report)
        for stem in sorted(sources):
            source = os.path.join(directory, stem + ".py")
            pyc = os.path.join(cache, f"{stem}.{TAG}.pyc")
            if valid(pyc, source):
                report["kept"] += 1
                continue
            try:
                py_compile.compile(source, cfile=pyc, doraise=True,
                                   invalidation_mode=py_compile.PycInvalidationMode.CHECKED_HASH)
                report["compiled"] += 1
            except (py_compile.PyCompileError, OSError, ValueError) as error:
                report["failed"].append([source, str(error).strip().splitlines()[-1] if str(error).strip() else
                                         type(error).__name__])
                if os.path.lexists(pyc):
                    remove(pyc, report)


report = {"tag": TAG, "compiled": 0, "kept": 0, "removed": 0, "failed": []}
for root in json.load(sys.stdin):
    tree(root, report)
print(json.dumps(report))
'''


class BytecodeMixin:
    def managed_python_trees(self) -> list[Path]:
        """The managed trees present in the home, never one that resolves outside it (a link into the checkout)."""
        home = self.home.resolve()
        trees: list[Path] = []
        for relative in MANAGED_PYTHON_TREES:
            tree = self.home / relative
            if tree.is_symlink() or not tree.is_dir():
                if tree.is_symlink():
                    self.runner.log(f"WARNING: ~/{relative} is a link; its bytecode is not compiled")
                continue
            resolved = tree.resolve()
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
                       f"{report['compiled']} compiled, {report['kept']} current, {report['removed']} stale removed")
        except (OSError, subprocess.SubprocessError, ValueError, KeyError, TypeError) as error:
            self.runner.log(f"WARNING: compiling the installed Python bytecode with ~/{HOOK_PYTHON} failed ({error}); "
                            "the installed modules run from source")
            return
        for path, reason in failed:
            self.runner.log(f"WARNING: could not compile {path} ({reason}); it runs from source")
        self.runner.log(summary)
