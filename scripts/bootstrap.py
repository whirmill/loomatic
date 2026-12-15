#!/usr/bin/env python3
"""Forwarding stub, kept for one release (stage 8a removes it once every machine synced): the installer's entry point
is installer/sync.py. `python3 scripts/bootstrap.py ARGS` runs `installer/sync.py ARGS` on this interpreter, so the
post-merge command of an older forge policy (`... scripts/bootstrap.py install --yes --changed-since installed`) and
every documented spelling keep working on this tree. Imported as `bootstrap` (scripts/ ahead of the engine on
sys.path, as pytest's prepend import mode puts a test's directory), it is the engine's module of that name."""
import sys

if __name__ == "__main__":
    sys.dont_write_bytecode = True

# One clear line on an old interpreter (macOS's /usr/bin/python3 is 3.9), as before the move.
if sys.version_info < (3, 11):
    sys.exit(f"bootstrap: needs Python 3.11+ (tomllib), not {sys.version.split()[0]} ({sys.executable}): "
             "run it with a newer python3 (macOS: brew install python, then /opt/homebrew/bin/python3)")

import os  # noqa: E402

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))

if __name__ == "__main__":
    import runpy

    entry = os.path.join(ROOT, "installer", "sync.py")
    sys.argv = [entry, *sys.argv[1:]]
    runpy.run_path(entry, run_name="__main__")
else:
    import importlib.util

    engine = os.path.join(ROOT, "installer", "lib", "loomatic_installer")
    if engine not in sys.path:
        sys.path.insert(0, engine)
    spec = importlib.util.spec_from_file_location(__name__, os.path.join(engine, "bootstrap.py"))
    module = importlib.util.module_from_spec(spec)
    sys.modules[__name__] = module  # the import statement that loaded this stub returns the engine's module
    spec.loader.exec_module(module)
