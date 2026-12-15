"""The memory CLI's modules as one namespace, for its tests."""
from __future__ import annotations

import contextlib
import importlib
import sys
from collections.abc import Iterator
from pathlib import Path
from typing import Any
from unittest.mock import patch

# tools/engram/lib: the bench (tools/engram/bench) imports this fixture outside pytest, so it finds the CLI itself.
CLI_DIR = Path(__file__).resolve().parents[1] / "lib"
NAMES = ("engram_memory", *(f"engram_app.{path.stem}" for path in sorted((CLI_DIR / "engram_app").glob("*.py"))
                            if path.stem != "__init__"))


class Memory:
    """Any name of any module; patched() replaces a name in every module that holds it."""

    def __init__(self) -> None:
        written, sys.dont_write_bytecode = sys.dont_write_bytecode, True  # no __pycache__ in the sources
        sys.path.insert(0, str(CLI_DIR))
        try:
            self.modules = [importlib.import_module(name) for name in NAMES]
        finally:
            sys.path.remove(str(CLI_DIR))
            sys.dont_write_bytecode = written

    def __getattr__(self, name: str) -> Any:
        for module in self.modules:
            if hasattr(module, name):
                return getattr(module, name)
        raise AttributeError(name)

    @contextlib.contextmanager
    def patched(self, name: str, *args: Any, **options: Any) -> Iterator[None]:
        holders = [module for module in self.modules if hasattr(module, name)]
        if not holders:
            raise AttributeError(name)
        with contextlib.ExitStack() as stack:
            for module in holders:
                stack.enter_context(patch.object(module, name, *args, **options))
            yield
