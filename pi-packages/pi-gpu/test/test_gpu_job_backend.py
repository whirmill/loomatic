#!/usr/bin/env python3
"""The GPU kits' runner (pi-packages/pi-gpu/gpu-job.ts) asks loomux for the backend (#310): `loomux backend --json`,
the former `mux` only where loomux is not installed, and a named error with neither. No Rex, Herdr or real loomux
call: the commands are fakes on a temporary PATH and home."""
from __future__ import annotations

import json
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

from gate_python import system_path

REPO = Path(__file__).resolve().parents[3]
GPU_JOB = REPO / "pi-packages/pi-gpu/gpu-job.ts"
# Prints muxBackend()'s answer, or its error's message after "error: ".
PRINT_BACKEND = r"""
import { pathToFileURL } from "node:url";
const { muxBackend } = await import(pathToFileURL(process.argv[2]).href);
try { process.stdout.write(await muxBackend()); }
catch (error) { process.stdout.write(`error: ${error.message}`); }
"""


class MuxBackendTests(unittest.TestCase):
    def setUp(self) -> None:
        self.node = shutil.which("node")
        if self.node is None:
            self.skipTest("node runs gpu-job.ts")
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.base = Path(self.tmp.name).resolve()
        self.home = self.base / "home"
        self.bin = self.base / "bin"
        self.bin.mkdir()
        # node by its real path, linked here: its own directory may hold a real loomux or mux (~/.local/bin).
        self.node_bin = self.base / "node-bin"
        self.node_bin.mkdir()
        (self.node_bin / "node").symlink_to(Path(self.node).resolve())
        (self.home / ".local/bin").mkdir(parents=True)
        self.calls = self.base / "calls"
        self.printer = self.base / "print-backend.mjs"
        self.printer.write_text(PRINT_BACKEND, encoding="utf-8")

    def command(self, name: str, backend: str) -> None:
        path = self.bin / name
        path.write_text(f'#!/bin/sh\necho "{name} $*" >> "{self.calls}"\n'
                        f"printf '%s\\n' '{json.dumps({'backend': backend})}'\n", encoding="utf-8")
        path.chmod(0o755)

    def backend(self) -> tuple[str, list[str]]:
        env = {"HOME": str(self.home), "PATH": system_path(self.bin, self.node_bin)}
        result = subprocess.run([str(self.node_bin / "node"), str(self.printer), str(GPU_JOB)], capture_output=True,
                                text=True, env=env, timeout=60, check=False)
        self.assertEqual(result.returncode, 0, result.stderr)
        calls = self.calls.read_text(encoding="utf-8").splitlines() if self.calls.exists() else []
        self.calls.unlink(missing_ok=True)
        return result.stdout, calls

    def test_loomux_answers_before_its_former_name(self) -> None:
        self.command("loomux", "herdr")
        self.command("mux", "rex")
        self.assertEqual(self.backend(), ("herdr", ["loomux backend --json"]))

    def test_the_former_mux_answers_only_where_loomux_is_not_installed(self) -> None:
        self.command("mux", "rex")
        self.assertEqual(self.backend(), ("rex", ["mux backend --json"]))

    def test_neither_installed_names_the_mux_component(self) -> None:
        output, calls = self.backend()
        self.assertEqual(calls, [])
        self.assertTrue(output.startswith("error: loomux is not installed: sync the Loomatic mux component"), output)


if __name__ == "__main__":
    unittest.main()
