#!/usr/bin/env python3
"""Forwarding stub, kept for one release (stage 8a removes it): the renderer is `installer/sync.py render-contracts`.
`python3 scripts/render_contracts.py ARGS` runs `installer/sync.py render-contracts ARGS` on this interpreter.
Imported as `render_contracts` (scripts/ ahead of the engine on sys.path, as pytest's prepend import mode puts a
test's directory), it is the engine's module of that name."""
import os
import sys

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))

if __name__ == "__main__":
    import runpy

    sys.dont_write_bytecode = True
    entry = os.path.join(ROOT, "installer", "sync.py")
    sys.argv = [entry, "render-contracts", *sys.argv[1:]]
    runpy.run_path(entry, run_name="__main__")
else:
    import importlib.util

    engine = os.path.join(ROOT, "installer", "lib", "loomatic_installer")
    if engine not in sys.path:
        sys.path.insert(0, engine)
    spec = importlib.util.spec_from_file_location(__name__, os.path.join(engine, "render_contracts.py"))
    module = importlib.util.module_from_spec(spec)
    sys.modules[__name__] = module  # the import statement that loaded this stub returns the engine's module
    spec.loader.exec_module(module)
