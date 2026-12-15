#!/usr/bin/env python3
"""pi_sdk.mjs follows the Pi launcher's exec line however its paths are quoted; fake shims and SDK in a temporary directory."""
from __future__ import annotations

import json
import os
import shlex
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
NODE = shutil.which("node")
PACKAGE = "@earendil-works/pi-coding-agent"
SHIM_HEAD = "#!/usr/bin/env bash\n# Managed Pi CLI shim by loomatic bootstrap.\nexport PI_SKIP_VERSION_CHECK=1\n"
RESOLVE = (
    "const {resolvePiSdk, shellWords} = await import(process.argv[1]);"
    "if (process.argv[2]) { console.log(JSON.stringify(shellWords(process.argv[2]))); process.exit(0); }"
    "try { console.log(resolvePiSdk()); } catch (error) { console.error(error.message); process.exit(3); }"
)


def executable(path: Path, text: str) -> Path:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text)
    path.chmod(0o755)
    return path


@unittest.skipUnless(NODE, "node is not installed")
class PiSdkResolve(unittest.TestCase):
    def node(self, env: dict[str, str], *args: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run([NODE, "--input-type=module", "-e", RESOLVE, (ROOT / "tests/pi-testkit/pi_sdk.mjs").as_uri(), *args],
                              env=env, text=True, capture_output=True, timeout=30, check=False)

    def sdk(self, root: Path, version: str = "1.9.1") -> tuple[Path, Path]:
        package = root / "lib/node_modules" / PACKAGE
        (package / "dist/bundle").mkdir(parents=True)
        (package / "package.json").write_text(json.dumps({"name": PACKAGE, "version": version}))
        (package / "dist/index.js").write_text("// fixture\n")
        cli = executable(package / "dist/bundle/cli.js", "#!/usr/bin/env node\n// fixture\n")
        return package, cli

    def resolve(self, bin_dir: Path) -> subprocess.CompletedProcess[str]:
        # PATH holds only the fake launcher: no real pi, and no npm for the `npm root -g` fallback.
        env = {"PATH": str(bin_dir), "HOME": str(bin_dir.parent)}
        return self.node(env)

    def test_exec_line_quoting_forms(self) -> None:
        for name, root_name, render in (
            ("unquoted (shlex.quote on a plain path)", "plain", lambda node, cli: f"exec {node} {cli}"),
            ("shlex.quote on a path with spaces", "with space", lambda node, cli: f"exec {shlex.quote(node)} {shlex.quote(cli)}"),
            ("double-quoted (Homebrew wrapper)", "with space", lambda node, cli: f'PI_SKIP_VERSION_CHECK="1" exec "{node}" "{cli}"'),
            ("backslash-escaped space", "with space", lambda node, cli: "exec " + node.replace(" ", "\\ ") + " " + cli.replace(" ", "\\ ")),
        ):
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp) / root_name
                package, cli = self.sdk(root)
                node = executable(root / "node/bin/node", "#!/bin/sh\n")
                bin_dir = root / "bin"
                executable(bin_dir / "pi", SHIM_HEAD + render(str(node), str(cli)) + ' "$@"\n')
                result = self.resolve(bin_dir)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(Path(result.stdout.strip()).resolve(), package.resolve())

    def test_second_launcher_hop(self) -> None:
        # Homebrew-style: the wrapper execs a bin/pi symlink to the CLI inside the package.
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            package, cli = self.sdk(root / "libexec")
            launcher = root / "libexec/bin/pi"
            launcher.parent.mkdir(parents=True)
            launcher.symlink_to(cli)
            executable(root / "bin/pi", f'#!/bin/bash\nexec {launcher} "$@"\n')
            result = self.resolve(root / "bin")
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(Path(result.stdout.strip()).resolve(), package.resolve())

    def test_wrong_version_or_missing_cli_is_not_found(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            _, cli = self.sdk(root / "old", version="1.5.0")
            executable(root / "bin/pi", SHIM_HEAD + f'exec /x/node {cli} "$@"\n')
            result = self.resolve(root / "bin")
            self.assertEqual(result.returncode, 3)
            self.assertIn("Pi 1.9.1 SDK not found", result.stderr)
            executable(root / "bin/pi", SHIM_HEAD + 'exec /x/node /missing/cli.js "$@"\n')
            self.assertEqual(self.resolve(root / "bin").returncode, 3)

    def test_shell_words_match_shlex(self) -> None:
        for line in (
            'exec /a/node /b/cli.js "$@"',
            "exec '/a b/node' '/c d/cli.js' \"$@\"",
            'X="1" exec "/a b/node" "/c\\"d/cli.js" "$@"  # trailing comment',
            "exec /a\\ b/node '/it'\"'\"'s/cli.js'",
            "exec\t/tab/node\t/tab/cli.js",
        ):
            with self.subTest(line):
                result = self.node(dict(os.environ), line)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(json.loads(result.stdout), shlex.split(line, comments=True))


if __name__ == "__main__":
    sys.exit(unittest.main())
