#!/usr/bin/env python3
"""Tests for pinning the Loomatic hooks' and launchers' CPython with uv (issue #96).

Contract pinned here (hermetic: temporary homes, fake `uv` on PATH, no network; the bootstrap installs from a
fixture repository of each test's own, build_fixture_repo, apart from the one check of the checkout's manifest):
- `.python-version` at the repository root holds one `3.<minor>` pin satisfying `pyproject.toml`
  `requires-python` and `harness_config.MIN_PYTHON`, and every workflow in `.github/workflows` reads that pin
  instead of hardcoding a Python version in `uv python install` or `uv sync`.
- `installer/sync.py install` installs the pin with `uv` into `~/.local/share/loomatic/python` (`--no-bin`,
  never `--default`, never touching uv's global dir or `~/.local/bin`), verifies the interpreter (runs,
  `sys.version_info[:2]` equals the pin and `>= MIN_PYTHON`), and points `~/.local/lib/loomatic/python3`
  (`HOOK_PYTHON`) into `~/.local/share/loomatic/python`.
- Failure modes (no `uv` on PATH, `uv` exits non-zero, candidate fails verification) emit a warning, exit 0,
  and keep a valid pre-seeded `HOOK_PYTHON` target unchanged (or fall back to the bootstrap's own interpreter
  on first install / when a previous link was dangling), never leaving a dangling link.
- Rerunning with the pin already installed is idempotent (no reinstall call, `HOOK_PYTHON` unchanged).
- Installed Python launchers in `~/.local/bin` get `#!<home>/.local/lib/loomatic/python3` (the link path, not
  its target), while repository copies keep `#!/usr/bin/env python3` and still run from the checkout, shell
  launchers keep their own `#!` line, and an installed launcher's `--help` runs directly via its shebang on the
  pinned Python without consulting `python3` on PATH. Every launcher the checkout's manifest installs into
  `~/.local/bin` (enumerated from the manifest) does so, and its shell launchers that run Python name the link.
- `--dry-run` changes nothing in a fresh or seeded home.
- Hardening (PR #102 review findings): `uv` runs with `UV_*` stripped while keeping `--no-config`,
  `--install-dir`, `--no-bin` (and `UV_PYTHON_DOWNLOADS=never` still skips `uv`); fallback verifies an existing
  `HOOK_PYTHON` target and refuses (without executing) targets reached through a symlinked install dir/ancestor
  or an escaping candidate symlink; symlinked install dirs/ancestors and escaping candidate symlinks are rejected
  while uv's internal minor->patch link is allowed; failed pin installs (uv non-zero, timeout, or verification
  failure) remove only `~/.local/share/loomatic/python` and empty ancestors created by that run, preserving
  sibling files under `~/.local/share/`, pre-existing ancestors, and anything outside `$HOME` even if an ancestor
  is swapped for a symlink during `uv`; post-install checks all candidates; unreadable install dirs warn and fall
  back; relative `--home` never writes relative shebangs and VT/FF in home keeps the env line; unmanaged
  `~/.local/bin/uv` is not preferred over PATH; verification rejects spoofed/noisy stdout and runs with `-I -B`.
"""
from __future__ import annotations

import atexit
import functools
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import tomllib
import unittest
from pathlib import Path
from typing import Any

sys.dont_write_bytecode = True
REPO = Path(__file__).resolve().parents[2]

import bootstrap  # noqa: E402
import gate_python  # noqa: E402
import skill_selection  # noqa: E402
from bootstrap import CUSTOM_KINDS, BootstrapApp, load_manifest  # noqa: E402
from harness_config import HOOK_PYTHON, MIN_PYTHON  # noqa: E402

PIN_FILE = REPO / ".python-version"
WORKFLOWS = REPO / ".github/workflows"
PYPROJECT = REPO / "pyproject.toml"
LOOMATIC_PYTHON_DIR = ".local/share/loomatic/python"
# Fallback only while `.python-version` does not exist yet on the pre-implementation base.
DEFAULT_PIN_FALLBACK = "3.14"
# The bootstrap command, wherever the installer lives in the checkout.
INSTALLER_ENTRY = Path(bootstrap.__file__).resolve()
LOCAL_BIN = "~/.local/bin/"

# The fixture tree each test installs from (build_fixture_repo): one component whose launchers go into
# ~/.local/bin, as the manifest's launcher components install theirs. The Python one prints its usage line and the
# interpreter it runs on; the shell ones stand for the shell launchers, which keep their own `#!` line.
FIXTURE_COMPONENT = "fixture-launchers"
FIXTURE_SOURCE_DIR = "bin"
FIXTURE_PYTHON_LAUNCHER = "fixture-launcher"
FIXTURE_LAUNCHERS: dict[str, str] = {
    FIXTURE_PYTHON_LAUNCHER: (
        "#!/usr/bin/env python3\n"
        '"""A Python launcher of the fixture tree."""\n'
        "import sys\n"
        "\n"
        'if sys.argv[1:] == ["--help"]:\n'
        f'    print("usage: {FIXTURE_PYTHON_LAUNCHER} [--help]")\n'
        '    print(f"python {sys.version_info[0]}.{sys.version_info[1]}")\n'
    ),
    "fixture-bash": "#!/bin/bash\necho fixture-bash\n",
    "fixture-sh": "#!/bin/sh\necho fixture-sh\n",
}


def fixture_manifest() -> str:
    """The fixture repository's manifest: FIXTURE_COMPONENT installs every FIXTURE_LAUNCHERS file into ~/.local/bin."""
    targets = json.dumps([f"{LOCAL_BIN}{name}" for name in FIXTURE_LAUNCHERS])
    text = (f"[components.{FIXTURE_COMPONENT}]\nkind = \"sync\"\nlabel = \"Fixture launchers\"\n"
            f"description = \"The launchers of the pin tests' fixture tree.\"\n"
            f"targets = {targets}\nbackup_targets = {targets}\n")
    for name in FIXTURE_LAUNCHERS:
        text += (f"\n[[components.{FIXTURE_COMPONENT}.sync_roots]]\nsource = \"{FIXTURE_SOURCE_DIR}/{name}\"\n"
                 f"target = \"{LOCAL_BIN}{name}\"\ntype = \"file\"\nbackup = true\n")
    return text


def build_fixture_repo(repo: Path) -> Path:
    """A repository of the test's own at `repo`, and its bootstrap command: the checkout's installer (its entry
    point copied, so the bootstrap takes `repo` for its repository root, every other entry of its directory
    linked), the checkout's pin file, an empty skill selection, fixture_manifest() and the FIXTURE_LAUNCHERS."""
    installer = repo / INSTALLER_ENTRY.parent.relative_to(REPO)
    installer.mkdir(parents=True)
    for entry in INSTALLER_ENTRY.parent.iterdir():
        if entry == INSTALLER_ENTRY:
            shutil.copy2(entry, installer / entry.name)
        elif entry.name != "__pycache__":
            (installer / entry.name).symlink_to(entry)
    if PIN_FILE.is_file():
        shutil.copy2(PIN_FILE, repo / PIN_FILE.name)
    for relative, text in ((skill_selection.SELECTION, "[skills]\n"), (skill_selection.MANIFEST, fixture_manifest())):
        (repo / relative).parent.mkdir(parents=True, exist_ok=True)
        (repo / relative).write_text(text, encoding="utf-8")
    for name, text in FIXTURE_LAUNCHERS.items():
        source = repo / FIXTURE_SOURCE_DIR / name
        source.parent.mkdir(parents=True, exist_ok=True)
        source.write_text(text, encoding="utf-8")
        source.chmod(0o755)
    return installer / INSTALLER_ENTRY.name


def repository_launcher(name: str, body: list[str]) -> Path | None:
    """The checkout's file (tracked, or untracked and not ignored) named `name` whose lines after the first are
    `body`: where a custom kind's installed launcher came from."""
    listed = subprocess.run(["git", "-C", str(REPO), "ls-files", "-z", "--cached", "--others", "--exclude-standard"],
                            capture_output=True, check=True).stdout.decode()
    for relative in filter(None, listed.split("\0")):
        path = REPO / relative
        if path.name == name and path.is_file() and not path.is_symlink():
            if path.read_text(encoding="utf-8", errors="replace").splitlines()[1:] == body:
                return path
    return None

# Standalone wrapper executed as a fake CPython when spoofing a version (wrong-version tests, or hosts without
# a real binary of the pinned minor). Runs on the real test interpreter while presenting `MAJOR.MINOR.0`.
FAKE_PYTHON_WRAPPER_TEMPLATE = """#!{real_python}
import os
import runpy
import sys


class _FakeVersionInfo(tuple):
    @property
    def major(self):
        return self[0]

    @property
    def minor(self):
        return self[1]

    @property
    def micro(self):
        return self[2]

    @property
    def releaselevel(self):
        return self[3]

    @property
    def serial(self):
        return self[4]


_MAJ, _MIN = {major}, {minor}
_VI = _FakeVersionInfo((_MAJ, _MIN, 0, "final", 0))
_VER = f"{{_MAJ}}.{{_MIN}}.0 (fake, Jan 1 2026) [Clang 15.0.0]"


def _apply_fake(isolated: bool) -> None:
    sys.version_info = _VI
    sys.version = _VER
    if isolated:
        here = os.path.dirname(os.path.abspath(__file__))
        sys.path = [p for p in sys.path if p not in ("", here)]


def main() -> None:
    args = sys.argv[1:]
    i = 0
    isolated = False
    while i < len(args):
        arg = args[i]
        if arg in ("-V", "--version"):
            print(f"Python {{_MAJ}}.{{_MIN}}.0")
            sys.exit(0)
        if arg == "-c":
            code = args[i + 1] if i + 1 < len(args) else ""
            sys.argv = ["-c", *args[i + 2:]]
            _apply_fake(isolated)
            exec(compile(code, "<string>", "exec"), {{"__name__": "__main__"}})
            sys.exit(0)
        if arg.startswith("-c") and len(arg) > 2:
            code = arg[2:]
            sys.argv = ["-c", *args[i + 1:]]
            _apply_fake(isolated)
            exec(compile(code, "<string>", "exec"), {{"__name__": "__main__"}})
            sys.exit(0)
        if arg == "-m" and i + 1 < len(args):
            mod = args[i + 1]
            sys.argv = [mod, *args[i + 2:]]
            _apply_fake(isolated)
            runpy.run_module(mod, run_name="__main__")
            sys.exit(0)
        if arg == "-I":
            isolated = True
            i += 1
            continue
        if arg in ("-B", "-E", "-s", "-S", "-u", "-O", "-OO", "-q", "-P"):
            i += 1
            continue
        if arg in ("-X", "-W") and i + 1 < len(args):
            i += 2
            continue
        if arg.startswith("-") and len(arg) > 2 and set(arg[1:]) <= set("IBEsSuOqP"):
            if "I" in arg[1:]:
                isolated = True
            i += 1
            continue
        if arg == "--":
            i += 1
            break
        if arg.startswith("-"):
            i += 1
            continue
        break
    if i < len(args):
        script = args[i]
        sys.argv = args[i:]
        _apply_fake(isolated)
        runpy.run_path(script, run_name="__main__")


if __name__ == "__main__":
    main()
"""

# Fake `uv` CLI controlled by FAKE_UV_* environment variables. Records every invocation to FAKE_UV_LOG (JSONL)
# and supports `python install`, `python find`, `python list` and `--version`.
FAKE_UV_SCRIPT = """#!/usr/bin/env python3
from __future__ import annotations

import json
import os
import shutil
import subprocess
import sys
import tempfile
import time
from pathlib import Path

WRAPPER_TEMPLATE = {wrapper_template!r}
VALUE_FLAGS = frozenset({{
    "-i", "--install-dir", "--cache-dir", "--color", "--directory", "--project",
    "--config-file", "--mirror", "--pypy-mirror", "--graalpy-mirror",
    "--pyodide-mirror", "--python-downloads-json-url", "--output-format", "--script",
}})


def log_call(argv: list[str]) -> None:
    log_path = os.environ.get("FAKE_UV_LOG")
    if not log_path:
        return
    record = {{
        "argv": argv,
        "env": {{k: v for k, v in os.environ.items() if k.startswith("UV_")}},
        "cwd": os.getcwd(),
    }}
    with open(log_path, "a", encoding="utf-8") as handle:
        handle.write(json.dumps(record) + "\\n")


def split_global_flags(argv: list[str]) -> tuple[dict[str, str], set[str], list[str]]:
    values: dict[str, str] = {{}}
    flags: set[str] = set()
    i = 0
    while i < len(argv):
        arg = argv[i]
        if not arg.startswith("-"):
            return values, flags, argv[i:]
        if arg.startswith("--") and "=" in arg:
            key, val = arg.split("=", 1)
            values[key] = val
            flags.add(key)
            i += 1
            continue
        if arg in VALUE_FLAGS and i + 1 < len(argv):
            values[arg] = argv[i + 1]
            flags.add(arg)
            i += 2
            continue
        flags.add(arg)
        i += 1
    return values, flags, []


def parse_subcommand_args(rest: list[str]) -> tuple[dict[str, str], set[str], list[str]]:
    values: dict[str, str] = {{}}
    flags: set[str] = set()
    positionals: list[str] = []
    i = 0
    while i < len(rest):
        arg = rest[i]
        if arg == "--":
            positionals.extend(rest[i + 1:])
            break
        if arg.startswith("-i") and len(arg) > 2:
            values["-i"] = arg[2:]
            flags.add("-i")
            i += 1
            continue
        if arg.startswith("--") and "=" in arg:
            key, val = arg.split("=", 1)
            values[key] = val
            flags.add(key)
            i += 1
            continue
        if arg in VALUE_FLAGS and i + 1 < len(rest):
            values[arg] = rest[i + 1]
            flags.add(arg)
            i += 2
            continue
        if arg.startswith("-"):
            flags.add(arg)
            i += 1
            continue
        positionals.append(arg)
        i += 1
    return values, flags, positionals


def resolve_install_dir(values: dict[str, str]) -> Path | None:
    raw = values.get("--install-dir") or values.get("-i") or os.environ.get("UV_PYTHON_INSTALL_DIR")
    return Path(raw) if raw else None


def find_installed(install_dir: Path, request: str | None) -> Path | None:
    if not install_dir.is_dir():
        return None
    patterns = (
        [f"cpython-{{request}}-*/bin/python{{request}}", f"cpython-{{request}}.*/bin/python{{request}}",
         f"cpython-{{request}}*/bin/python3"]
        if request else ["cpython-*/bin/python3.*", "cpython-*/bin/python3"]
    )
    for pattern in patterns:
        matches = sorted(install_dir.glob(pattern))
        for candidate in matches:
            if os.path.lexists(candidate) and candidate.is_file() and os.access(candidate, os.X_OK):
                return candidate
    return None


def _probe_interpreter(target: Path) -> bool:
    code = "import sys, sqlite3, ssl, tomllib"
    # Verify both direct invocation and invocation through an external symlink (as HOOK_PYTHON invokes it).
    with tempfile.TemporaryDirectory(prefix="py-pin-probe-") as probe_dir:
        link = Path(probe_dir) / "python3"
        link.symlink_to(target)
        for cmd in (target, link):
            probe = subprocess.run(
                [str(cmd), "-I", "-B", "-c", code],
                capture_output=True, text=True, timeout=15,
            )
            if probe.returncode != 0:
                return False
    return True


def _install_real_binary(target: Path, real_binary: Path) -> bool:
    # Copy a real CPython binary inside install_dir (no escaping symlink) and link its prefix's library/framework
    # support entries so it resolves stdlib and libpython both directly and through an external HOOK_PYTHON symlink.
    prefix = target.parent.parent
    created_links: list[Path] = []
    try:
        shutil.copy2(real_binary, target)
        src_prefixes: list[Path] = []
        lib_names: list[str] = ["lib", "lib64"]
        info = subprocess.run(
            [
                str(real_binary), "-I", "-B", "-c",
                "import json, sys; print(json.dumps([sys.base_prefix, sys.base_exec_prefix, sys.platlibdir]))",
            ],
            capture_output=True, text=True, timeout=15,
        )
        if info.returncode == 0:
            try:
                base_prefix, base_exec_prefix, platlibdir = json.loads(info.stdout)
                for raw in (base_prefix, base_exec_prefix):
                    p = Path(raw)
                    if p.is_dir() and p not in src_prefixes:
                        src_prefixes.append(p)
                if platlibdir and platlibdir not in lib_names:
                    lib_names.append(platlibdir)
            except (ValueError, TypeError):
                pass
        bin_prefix = real_binary.parent.parent
        if bin_prefix.is_dir() and bin_prefix not in src_prefixes:
            src_prefixes.append(bin_prefix)

        for name in (*lib_names, "Python", "Resources"):
            dst = prefix / name
            if os.path.lexists(dst):
                continue
            for src_prefix in src_prefixes:
                src = src_prefix / name
                if src.exists():
                    dst.symlink_to(src)
                    created_links.append(dst)
                    break

        if _probe_interpreter(target):
            return True
    except (OSError, subprocess.SubprocessError):
        pass
    target.unlink(missing_ok=True)
    for link in created_links:
        link.unlink(missing_ok=True)
    return False


def make_interpreter(target: Path, pin: str, *, mode_override: str | None = None) -> None:
    target.parent.mkdir(parents=True, exist_ok=True)
    if os.path.lexists(target):
        target.unlink()
    mode = mode_override or os.environ.get("FAKE_UV_MODE", "real")
    if mode == "broken":
        target.write_text("#!/bin/sh\\necho 'broken fake python' >&2\\nexit 1\\n", encoding="utf-8")
        target.chmod(0o755)
    elif mode == "echo-only":
        target.write_text(f"#!/bin/sh\\necho {{pin}}\\n", encoding="utf-8")
        target.chmod(0o755)
    elif mode == "noisy":
        major, minor = (int(part) for part in pin.split(".")[:2])
        body = WRAPPER_TEMPLATE.format(real_python=os.environ["FAKE_UV_HOST_PYTHON"], major=major, minor=minor)
        body = body.replace("def main() -> None:\\n", 'def main() -> None:\\n    print("startup banner")\\n', 1)
        target.write_text(body, encoding="utf-8")
        target.chmod(0o755)
    elif mode == "wrong-version":
        version = os.environ.get("FAKE_UV_REPORT_VERSION", "3.12")
        major, minor = (int(part) for part in version.split(".")[:2])
        target.write_text(
            WRAPPER_TEMPLATE.format(real_python=os.environ["FAKE_UV_HOST_PYTHON"], major=major, minor=minor),
            encoding="utf-8",
        )
        target.chmod(0o755)
    else:
        real_binary = os.environ.get("FAKE_UV_REAL_PYTHON", "")
        installed = (
            bool(real_binary)
            and os.path.isfile(real_binary)
            and os.access(real_binary, os.X_OK)
            and _install_real_binary(target, Path(real_binary))
        )
        if not installed:
            major, minor = (int(part) for part in pin.split(".")[:2])
            target.write_text(
                WRAPPER_TEMPLATE.format(real_python=os.environ["FAKE_UV_HOST_PYTHON"], major=major, minor=minor),
                encoding="utf-8",
            )
            target.chmod(0o755)
    for alias in ("python3", "python"):
        link = target.parent / alias
        if os.path.lexists(link):
            link.unlink()
        link.symlink_to(target.name)


def main() -> int:
    argv = sys.argv[1:]
    log_call(argv)
    if argv in (["--version"], ["-V"]):
        print("uv 0.13.9 (fake)")
        return 0
    g_values, g_flags, tail = split_global_flags(argv)
    if len(tail) >= 2 and tail[0] == "python":
        action = tail[1]
        s_values, s_flags, positionals = parse_subcommand_args(tail[2:])
        values = {{**g_values, **s_values}}
        flags = g_flags | s_flags
        if action == "install":
            install_dir = resolve_install_dir(values)
            if install_dir is None:
                install_dir = Path(os.environ["FAKE_UV_GLOBAL_DIR"])
            touch_file = os.environ.get("FAKE_UV_TOUCH_FILE", "")
            if touch_file:
                touch_path = Path(touch_file)
                touch_path.parent.mkdir(parents=True, exist_ok=True)
                touch_path.write_text("other-app-data\\n", encoding="utf-8")
            if os.environ.get("FAKE_UV_PARTIAL_DIR") == "1":
                partial = install_dir / "partial-download" / "tmp.part"
                partial.parent.mkdir(parents=True, exist_ok=True)
                partial.write_text("partial\\n", encoding="utf-8")
            swap_path_raw = os.environ.get("FAKE_UV_SWAP_PATH", "")
            swap_target_raw = os.environ.get("FAKE_UV_SWAP_TARGET", "")
            if swap_path_raw and swap_target_raw:
                swap_path = Path(swap_path_raw)
                if os.path.lexists(swap_path):
                    if swap_path.is_dir() and not swap_path.is_symlink():
                        shutil.rmtree(swap_path)
                    else:
                        swap_path.unlink()
                swap_path.parent.mkdir(parents=True, exist_ok=True)
                swap_path.symlink_to(swap_target_raw)
            sleep_raw = os.environ.get("FAKE_UV_SLEEP_S", "")
            if sleep_raw:
                time.sleep(float(sleep_raw))
            if os.environ.get("FAKE_UV_INSTALL_FAIL") == "1":
                print("error: fake uv python install failed", file=sys.stderr)
                return 1
            pin = (positionals[0] if positionals else os.environ.get("UV_PYTHON")
                   or os.environ.get("FAKE_UV_DEFAULT_PIN", "3.14"))
            pin = pin.removeprefix("cpython-")
            mode = os.environ.get("FAKE_UV_MODE", "real")
            if mode == "noop":
                return 0
            try:
                if mode == "broken-and-good":
                    broken_target = install_dir / f"cpython-{{pin}}-aaa-broken" / "bin" / f"python{{pin}}"
                    good_target = install_dir / f"cpython-{{pin}}.9-good" / "bin" / f"python{{pin}}"
                    make_interpreter(broken_target, pin, mode_override="broken")
                    make_interpreter(good_target, pin, mode_override="real")
                    target = good_target
                else:
                    target = install_dir / f"cpython-{{pin}}-test" / "bin" / f"python{{pin}}"
                    make_interpreter(target, pin)
            except OSError as error:
                print(f"error: {{error}}", file=sys.stderr)
                return 1
            if "--default" in flags or "--no-bin" not in flags:
                bin_dir = Path(os.environ["HOME"]) / ".local/bin"
                bin_dir.mkdir(parents=True, exist_ok=True)
                (bin_dir / f"python{{pin}}").write_text("#!/bin/sh\\nexit 0\\n", encoding="utf-8")
            print(f"Installed Python {{pin}} to {{target}}")
            return 0
        if action == "find":
            install_dir = resolve_install_dir(values)
            if install_dir is None:
                install_dir = Path(os.environ["FAKE_UV_GLOBAL_DIR"])
            request = positionals[0].removeprefix("cpython-") if positionals else None
            found = find_installed(install_dir, request)
            if found is None:
                print(f"error: No interpreter found for {{request or 'default'}}", file=sys.stderr)
                return 2
            if "--show-version" in flags:
                print(f"{{found.name.removeprefix('python')}}.0")
            else:
                print(str(found))
            return 0
        if action == "list":
            install_dir = resolve_install_dir(values)
            if install_dir is None:
                install_dir = Path(os.environ["FAKE_UV_GLOBAL_DIR"])
            entries = []
            if install_dir.is_dir():
                for candidate in sorted(install_dir.glob("cpython-*/bin/python3.*")):
                    version = candidate.name.removeprefix("python")
                    parts = [int(p) for p in version.split(".")[:2]]
                    entries.append({{
                        "key": candidate.parent.parent.name,
                        "version": f"{{version}}.0",
                        "version_parts": {{"major": parts[0], "minor": parts[1], "patch": 0}},
                        "path": str(candidate),
                        "symlink": None,
                        "implementation": "cpython",
                    }})
            if values.get("--output-format") == "json":
                print(json.dumps(entries))
            else:
                for entry in entries:
                    print(f"{{entry['key']}}    {{entry['path']}}")
            return 0
    print(f"fake uv: unsupported arguments: {{argv!r}}", file=sys.stderr)
    return 2


if __name__ == "__main__":
    sys.exit(main())
"""


def parse_minor_pin(text: str) -> tuple[int, int]:
    """Parse a `.python-version` body holding one `3.<minor>` line."""
    lines = text.splitlines()
    if len(lines) != 1 or not re.fullmatch(r"3\.\d+", lines[0].strip()):
        raise AssertionError(f".python-version must hold a single `3.<minor>` line, got {text!r}")
    major, minor = lines[0].strip().split(".")
    return int(major), int(minor)


def read_pin_or_fallback() -> str:
    """Return the repository pin from `.python-version`, or DEFAULT_PIN_FALLBACK before the file exists."""
    if PIN_FILE.is_file():
        major, minor = parse_minor_pin(PIN_FILE.read_text(encoding="utf-8"))
        return f"{major}.{minor}"
    return DEFAULT_PIN_FALLBACK


def _parse_version_tuple(raw: str) -> tuple[int, ...]:
    return tuple(int(part) for part in raw.split("."))


def satisfies_requires_python(version: tuple[int, int], specifier: str) -> bool:
    """Evaluate a comma-separated PEP 440 `requires-python` specifier against a `(major, minor)` version."""
    v = (version[0], version[1], 0)
    clauses = [clause.strip() for clause in specifier.split(",") if clause.strip()]
    if not clauses:
        return False
    for clause in clauses:
        match = re.fullmatch(r"(==|!=|<=|>=|~=|===|<|>)\s*(\d+(?:\.\d+)*)(\.\*)?", clause)
        if not match:
            raise AssertionError(f"Unsupported requires-python clause: {clause!r}")
        op, raw_target, wildcard = match.groups()
        target = _parse_version_tuple(raw_target)
        padded = (*target, 0, 0)[:3]
        if wildcard:
            prefix_match = v[:len(target)] == target
            if op == "==" and not prefix_match:
                return False
            if op == "!=" and prefix_match:
                return False
            continue
        if op == ">=" and not (v >= padded):
            return False
        if op == "<=" and not (v <= padded):
            return False
        if op == ">" and not (v > padded):
            return False
        if op == "<" and not (v < padded):
            return False
        if op in ("==", "===") and not (v[:len(target)] == target):
            return False
        if op == "!=" and (v[:len(target)] == target):
            return False
        if op == "~=":
            upper = (target[0] + 1, 0, 0) if len(target) < 2 else (*target[:-1], target[-1] + 1, 0)[:3]
            if not (padded <= v < upper):
                return False
    return True


def _is_real_binary(path: Path) -> bool:
    """True when `path` resolves to an executable binary rather than a `#!` script (needed for macOS shebangs)."""
    try:
        resolved = path.resolve(strict=True)
        if not resolved.is_file() or not os.access(resolved, os.X_OK):
            return False
        with resolved.open("rb") as handle:
            return handle.read(2) != b"#!"
    except OSError:
        return False


@functools.lru_cache(maxsize=8)
def find_real_python_binary(pin: str) -> Path | None:
    """Locate a real CPython binary on this host matching `pin` (`3.<minor>`), or None if absent."""
    candidates: list[str] = []
    for raw in (sys.executable, getattr(sys, "_base_executable", None)):
        if raw:
            candidates.append(raw)
    found = shutil.which(f"python{pin}")
    if found:
        candidates.append(found)
    for prefix in ("/opt/homebrew/bin", "/usr/local/bin"):
        candidates.append(f"{prefix}/python{pin}")
    uv_py_root = Path(os.environ.get("XDG_DATA_HOME") or (Path.home() / ".local/share")) / "uv/python"
    if uv_py_root.is_dir():
        for pattern in (f"cpython-{pin}-*/bin/python{pin}", f"cpython-{pin}.*/bin/python{pin}"):
            candidates.extend(str(p) for p in sorted(uv_py_root.glob(pattern)))
    seen: set[str] = set()
    for raw in candidates:
        candidate = Path(raw)
        if not candidate.exists():
            continue
        try:
            real = str(candidate.resolve(strict=True))
        except OSError:
            continue
        if real in seen:
            continue
        seen.add(real)
        if not _is_real_binary(Path(real)):
            continue
        probe = subprocess.run(
            [real, "-I", "-c", "import sys; print(f'{sys.version_info[0]}.{sys.version_info[1]}')"],
            capture_output=True, text=True, timeout=15,
        )
        if probe.returncode == 0 and probe.stdout.strip() == pin:
            return Path(real)
    return None


_no_uv_dir_cache: dict[str, str] = {}


def _dir_without_uv(directory: str) -> str:
    """Return a cached temporary directory mirroring `directory` with symlinks to every entry except `uv`."""
    key = os.path.realpath(directory)
    cached = _no_uv_dir_cache.get(key)
    if cached is not None and os.path.isdir(cached):
        return cached
    made = Path(tempfile.mkdtemp(prefix="py-pin-no-uv-"))
    atexit.register(shutil.rmtree, made, True)
    src = Path(key)
    for entry in src.iterdir():
        if entry.name == "uv":
            continue
        try:
            (made / entry.name).symlink_to(entry)
        except OSError:
            continue
    result = str(made)
    _no_uv_dir_cache[key] = result
    return result


def _path_without_uv(*front: str | os.PathLike[str]) -> str:
    """`gate_python.system_path(*front)` with any entry containing `uv` replaced by a mirrored dir omitting `uv`."""
    raw = gate_python.system_path(*front)
    if shutil.which("uv", path=raw) is None:
        return raw
    entries: list[str] = []
    seen_real: set[str] = set()
    for entry in raw.split(os.pathsep):
        if not entry:
            continue
        if os.path.lexists(os.path.join(entry, "uv")):
            real = os.path.realpath(entry)
            if real in seen_real:
                continue
            seen_real.add(real)
            entries.append(_dir_without_uv(entry))
        else:
            entries.append(entry)
    return os.pathsep.join(entries)


def _uv_subcommand(argv: list[str]) -> list[str]:
    """Return `argv` starting at the subcommand, skipping any leading global `uv` flags."""
    value_flags = {"--cache-dir", "--color", "--directory", "--project", "--config-file"}
    i = 0
    while i < len(argv):
        arg = argv[i]
        if not arg.startswith("-"):
            return argv[i:]
        if arg in value_flags and i + 1 < len(argv):
            i += 2
        else:
            i += 1
    return []


def _extract_install_dir(call: dict[str, Any]) -> Path | None:
    argv: list[str] = call["argv"]
    for index, arg in enumerate(argv):
        if arg in ("-i", "--install-dir") and index + 1 < len(argv):
            return Path(argv[index + 1]).resolve(strict=False)
        if arg.startswith("-i") and len(arg) > 2:
            return Path(arg[2:]).resolve(strict=False)
        if arg.startswith("--install-dir="):
            return Path(arg.split("=", 1)[1]).resolve(strict=False)
    env_dir = call.get("env", {}).get("UV_PYTHON_INSTALL_DIR")
    return Path(env_dir).resolve(strict=False) if env_dir else None


class PinContractTests(unittest.TestCase):
    """Repository-level pin contract: `.python-version`, `pyproject.toml`, `MIN_PYTHON`, and CI."""

    def test_python_version_file_matches_pyproject_and_min_python(self) -> None:
        self.assertTrue(PIN_FILE.is_file() and not PIN_FILE.is_symlink(),
                        f"Missing regular pin file: {PIN_FILE}")
        pin = parse_minor_pin(PIN_FILE.read_text(encoding="utf-8"))
        self.assertGreaterEqual(pin, MIN_PYTHON,
                                f".python-version {pin} is older than harness_config.MIN_PYTHON {MIN_PYTHON}")
        pyproject = tomllib.loads(PYPROJECT.read_text(encoding="utf-8"))
        requires = pyproject["project"]["requires-python"]
        self.assertTrue(
            satisfies_requires_python(pin, requires),
            f".python-version {pin[0]}.{pin[1]} does not satisfy pyproject.toml requires-python={requires!r}",
        )

    def test_ci_workflows_read_python_version_pin_instead_of_hardcoding(self) -> None:
        # Whichever workflows exist: each `uv python install` and `uv sync` step reads the pin.
        workflows = sorted(path for pattern in ("*.yml", "*.yaml") for path in WORKFLOWS.glob(pattern))
        self.assertTrue(workflows, f"Expected at least one workflow in {WORKFLOWS}")
        install_lines: list[tuple[str, int, str]] = []
        sync_lines: list[tuple[str, int, str]] = []
        for workflow in workflows:
            for lineno, raw in enumerate(workflow.read_text(encoding="utf-8").splitlines(), start=1):
                stripped = raw.strip()
                if stripped.startswith("#"):
                    continue
                code = stripped.split("#", 1)[0]
                if re.search(r"\buv\s+python\s+install\b", code):
                    install_lines.append((workflow.name, lineno, code))
                if re.search(r"\buv\s+sync\b", code):
                    sync_lines.append((workflow.name, lineno, code))
        self.assertTrue(install_lines, f"Expected at least one `uv python install` step in {WORKFLOWS}")
        for name, lineno, code in install_lines:
            self.assertIsNone(
                re.search(r"\b3\.\d+(?:\.\d+)?\b", code),
                f"{name}:{lineno} still hardcodes a Python version in `uv python install`: {code!r}",
            )
        for name, lineno, code in sync_lines:
            self.assertIsNone(
                re.search(r"(?:--python|-p)(?:=|\s+)3\.\d+(?:\.\d+)?\b", code),
                f"{name}:{lineno} still hardcodes a Python version in `uv sync`: {code!r}",
            )


class BootstrapPinBase(unittest.TestCase):
    """Hermetic temporary-home harness with a controllable fake `uv`."""

    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory(prefix="py-pin-")
        self.addCleanup(self.tmp.cleanup)
        self.base = Path(self.tmp.name).resolve()
        self.home = self.base / "home"
        self.home.mkdir()
        self.fake_bin = self.base / "fake-bin"
        self.fake_bin.mkdir()
        self.empty_bin = self.base / "empty-bin"
        self.empty_bin.mkdir()
        self.uv_log = self.base / "uv-calls.jsonl"
        self.uv_global_dir = self.base / "uv-global"
        self.pin = read_pin_or_fallback()
        self.loomatic_python = self.home / LOOMATIC_PYTHON_DIR
        self.repo = self.base / "repo"
        self.bootstrap = build_fixture_repo(self.repo)
        self._install_fake_uv()

    def _install_fake_uv(self) -> Path:
        uv_path = self.fake_bin / "uv"
        uv_path.write_text(
            FAKE_UV_SCRIPT.format(wrapper_template=FAKE_PYTHON_WRAPPER_TEMPLATE),
            encoding="utf-8",
        )
        uv_path.chmod(0o755)
        return uv_path

    def make_preseeded_python(self, name: str = "preseeded-python") -> Path:
        """A distinct valid executable symlink pointing at the test host's real interpreter."""
        target = self.base / name
        target.symlink_to(Path(sys.executable).resolve())
        link = self.home / HOOK_PYTHON
        link.parent.mkdir(parents=True, exist_ok=True)
        link.unlink(missing_ok=True)
        link.symlink_to(target)
        return target

    def clear_uv_log(self) -> None:
        self.uv_log.unlink(missing_ok=True)

    def read_uv_calls(self) -> list[dict[str, Any]]:
        if not self.uv_log.exists():
            return []
        return [json.loads(line) for line in self.uv_log.read_text(encoding="utf-8").splitlines() if line.strip()]

    def install_env(
        self,
        *,
        home: Path | None = None,
        with_uv: bool = True,
        uv_mode: str = "real",
        uv_install_fail: bool = False,
        report_version: str | None = None,
        extra: dict[str, str] | None = None,
    ) -> dict[str, str]:
        env = {
            key: value
            for key, value in os.environ.items()
            if not key.startswith(("XDG_", "LOOMATIC_", "UV_", "GIT_CONFIG_", "HERDR_", "REX_"))
            and key not in ("CODEX_HOME", "CLAUDE_CONFIG_DIR", "PI_CODING_AGENT_DIR", "PI_ENGRAM_HOME",
                            "MUX_BACKEND", "CI", "GITHUB_ACTIONS")
        }
        path = gate_python.system_path(self.fake_bin) if with_uv else _path_without_uv(self.empty_bin)
        if not with_uv:
            self.assertIsNone(shutil.which("uv", path=path),
                              f"Test host unexpectedly still exposes `uv` on filtered PATH: {shutil.which('uv', path=path)}")
        real_pinned = find_real_python_binary(self.pin)
        env.update({
            "HOME": str(home or self.home),
            "PATH": path,
            "PYTHONDONTWRITEBYTECODE": "1",
            "LOOMATIC_REX_AGENT_SETUP": "0",
            "LOOMATIC_HERDR_AGENT_SETUP": "0",
            "FAKE_UV_LOG": str(self.uv_log),
            "FAKE_UV_GLOBAL_DIR": str(self.uv_global_dir),
            "FAKE_UV_MODE": uv_mode,
            "FAKE_UV_INSTALL_FAIL": "1" if uv_install_fail else "0",
            "FAKE_UV_DEFAULT_PIN": self.pin,
            "FAKE_UV_HOST_PYTHON": str(Path(sys.executable).resolve()),
            "FAKE_UV_REAL_PYTHON": str(real_pinned) if real_pinned is not None else "",
        })
        if report_version is not None:
            env["FAKE_UV_REPORT_VERSION"] = report_version
        if extra:
            env.update(extra)
        return env

    def run_bootstrap_install(
        self,
        *,
        home: Path | None = None,
        home_arg: str | None = None,
        cwd: Path | None = None,
        components: str = FIXTURE_COMPONENT,
        dry_run: bool = False,
        with_uv: bool = True,
        uv_mode: str = "real",
        uv_install_fail: bool = False,
        report_version: str | None = None,
        extra_env: dict[str, str] | None = None,
        checkout: bool = False,
        configuration_only: bool = False,
    ) -> subprocess.CompletedProcess[str]:
        """The bootstrap's install of `components` from the fixture repository, or with `checkout` from the
        checkout itself (its manifest and sources). The fixture manifest has no dependency, so its install is an
        explicit one, which installs the pinned CPython, unless `configuration_only`; a checkout install is
        configuration only (--skip-dependency-install: its dependencies are not installed, nor is the pinned
        CPython)."""
        target_home = home or self.home
        cmd = [
            sys.executable,
            str(INSTALLER_ENTRY if checkout else self.bootstrap),
            "install",
            "--yes",
            *(["--skip-dependency-install"] if checkout or configuration_only else []),
            "--home",
            home_arg if home_arg is not None else str(target_home),
            "--components",
            components,
        ]
        if dry_run:
            cmd.append("--dry-run")
        env = self.install_env(
            home=target_home,
            with_uv=with_uv,
            uv_mode=uv_mode,
            uv_install_fail=uv_install_fail,
            report_version=report_version,
            extra=extra_env,
        )
        return subprocess.run(cmd, capture_output=True, text=True, env=env, timeout=180,
                              cwd=cwd or (REPO if checkout else self.repo))

    def assert_warning_logged(self, result: subprocess.CompletedProcess[str], context: str) -> None:
        combined = f"{result.stdout}\n{result.stderr}"
        self.assertRegex(combined, re.compile(r"\bwarning\b", re.IGNORECASE),
                         f"Expected a WARNING for {context}; output was:\n{combined}")

    def assert_hook_python_not_dangling(self, home: Path | None = None) -> Path:
        link = (home or self.home) / HOOK_PYTHON
        self.assertTrue(link.is_symlink(), f"Expected symlink at {link}")
        self.assertTrue(link.is_file() and os.access(link, os.X_OK),
                        f"HOOK_PYTHON at {link} (-> {os.readlink(link)}) is dangling or not executable")
        return link


class SuccessfulPinTests(BootstrapPinBase):
    """Happy path and rerun idempotency."""

    def test_bootstrap_pins_python_with_uv_into_loomatic_dir(self) -> None:
        result = self.run_bootstrap_install(components=FIXTURE_COMPONENT)
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout[-2000:])

        calls = self.read_uv_calls()
        install_calls = [c for c in calls if _uv_subcommand(c["argv"])[:2] == ["python", "install"]]
        self.assertTrue(install_calls, f"Expected bootstrap to call `uv python install`; calls were: {calls!r}")

        for call in calls:
            self.assertNotIn("--default", call["argv"],
                             f"Bootstrap must never pass `--default` to uv: {call!r}")

        install = install_calls[0]
        install_args = install["argv"]
        self.assertIn("--no-bin", install_args,
                      f"Bootstrap must pass `--no-bin` to `uv python install`: {install!r}")
        pin_passed = (
            self.pin in install_args
            or f"cpython-{self.pin}" in install_args
            or install["env"].get("UV_PYTHON") in (self.pin, f"cpython-{self.pin}")
        )
        self.assertTrue(pin_passed,
                        f"Bootstrap must pass the pin {self.pin!r} to `uv python install`: {install!r}")
        self.assertEqual(
            _extract_install_dir(install),
            self.loomatic_python.resolve(strict=False),
            f"Bootstrap must install into {self.loomatic_python}, got {install!r}",
        )

        # Never touches uv's global install dir or drops python* executables into ~/.local/bin.
        self.assertFalse(self.uv_global_dir.exists(), "Bootstrap wrote to uv's global Python directory")
        self.assertFalse((self.home / ".local/share/uv").exists(), "Bootstrap created ~/.local/share/uv")
        bin_dir = self.home / ".local/bin"
        if bin_dir.is_dir():
            stray = [p.name for p in bin_dir.iterdir() if p.name.startswith("python")]
            self.assertEqual(stray, [], f"Bootstrap dropped Python binaries into ~/.local/bin: {stray}")

        link = self.assert_hook_python_not_dangling()
        raw_target = Path(os.readlink(link))
        self.assertTrue(raw_target.is_absolute(), f"HOOK_PYTHON target must be absolute: {raw_target}")
        self.assertTrue(
            raw_target.is_relative_to(self.loomatic_python),
            f"HOOK_PYTHON ({raw_target}) must point inside {self.loomatic_python}",
        )

        probe = subprocess.run(
            [str(link), "-I", "-c", "import sys; print(f'{sys.version_info[0]}.{sys.version_info[1]}')"],
            capture_output=True, text=True, timeout=30,
        )
        self.assertEqual((probe.returncode, probe.stdout.strip()), (0, self.pin), probe.stderr)

    def test_rerun_with_pin_already_installed_is_idempotent(self) -> None:
        first = self.run_bootstrap_install(components=FIXTURE_COMPONENT)
        self.assertEqual(first.returncode, 0, first.stderr + first.stdout[-2000:])
        link = self.assert_hook_python_not_dangling()
        first_target = os.readlink(link)
        self.assertTrue(
            Path(first_target).is_relative_to(self.loomatic_python),
            f"First install did not point HOOK_PYTHON ({first_target}) into {self.loomatic_python}",
        )

        # Clear the log and make `uv python install` fail: a rerun with the pin already installed must need
        # no reinstall and must keep HOOK_PYTHON unchanged without warnings.
        self.clear_uv_log()
        second = self.run_bootstrap_install(components=FIXTURE_COMPONENT, uv_install_fail=True)
        self.assertEqual(second.returncode, 0, second.stderr + second.stdout[-2000:])
        reinstall_calls = [c for c in self.read_uv_calls() if _uv_subcommand(c["argv"])[:2] == ["python", "install"]]
        self.assertEqual(reinstall_calls, [],
                         f"Rerun needlessly called `uv python install` again: {reinstall_calls!r}")
        self.assertEqual(os.readlink(link), first_target, "Rerun changed HOOK_PYTHON target")
        self.assertNotRegex(f"{second.stdout}\n{second.stderr}", re.compile(r"\bwarning\b", re.IGNORECASE),
                            f"Idempotent rerun should not warn:\n{second.stdout}\n{second.stderr}")


class ConfigurationOnlyPinTests(BootstrapPinBase):
    """A configuration-only install (--skip-dependency-install, #171 8.1) never runs `uv python install`: it uses a
    verified pinned CPython already there, else keeps the link's working target, naming the explicit install."""

    def python_installs(self) -> list[dict[str, Any]]:
        return [call for call in self.read_uv_calls() if _uv_subcommand(call["argv"])[:2] == ["python", "install"]]

    def test_configuration_only_install_keeps_the_link_and_never_installs_the_pin(self) -> None:
        preseeded = self.make_preseeded_python()
        result = self.run_bootstrap_install(components=FIXTURE_COMPONENT, configuration_only=True)
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout[-2000:])
        self.assertEqual(self.python_installs(), [], "a configuration-only install ran `uv python install`")
        self.assertFalse(self.loomatic_python.exists(), f"{self.loomatic_python} was created")
        link = self.assert_hook_python_not_dangling()
        self.assertEqual(os.readlink(link), str(preseeded))
        named = [line for line in result.stdout.splitlines()
                 if line.startswith(f"[bootstrap] Configuration only: CPython {self.pin} ")]
        self.assertEqual(len(named), 1, result.stdout[-2000:])
        self.assertIn("an explicit install puts it there: installer/sync.py install --yes", named[0])
        self.assertNotRegex(result.stdout + result.stderr, re.compile(r"\bwarning\b", re.IGNORECASE))

    def test_configuration_only_install_uses_a_verified_pin_already_installed(self) -> None:
        first = self.run_bootstrap_install(components=FIXTURE_COMPONENT)
        self.assertEqual(first.returncode, 0, first.stderr + first.stdout[-2000:])
        link = self.assert_hook_python_not_dangling()
        pinned = os.readlink(link)
        self.assertTrue(Path(pinned).is_relative_to(self.loomatic_python), pinned)
        link.unlink()
        link.symlink_to(sys.executable)
        self.clear_uv_log()
        again = self.run_bootstrap_install(components=FIXTURE_COMPONENT, configuration_only=True)
        self.assertEqual(again.returncode, 0, again.stderr + again.stdout[-2000:])
        self.assertEqual(self.python_installs(), [])
        self.assertEqual(os.readlink(link), pinned, "the verified pinned CPython was not used")
        self.assertNotIn("Configuration only: CPython", again.stdout)


class FailureModeTests(BootstrapPinBase):
    """Failure modes warn, exit 0, preserve a valid previous link or fall back to bootstrap's own, never dangle."""

    def test_missing_uv_warns_and_preserves_preseeded_hook_python(self) -> None:
        preseeded = self.make_preseeded_python()
        result = self.run_bootstrap_install(components=FIXTURE_COMPONENT, with_uv=False)
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout[-2000:])
        self.assert_warning_logged(result, "missing uv with pre-seeded HOOK_PYTHON")
        link = self.assert_hook_python_not_dangling()
        self.assertEqual(os.readlink(link), str(preseeded),
                         "Missing uv must preserve an existing valid HOOK_PYTHON link")

    def test_missing_uv_on_first_install_warns_and_falls_back_to_bootstrap_python(self) -> None:
        result = self.run_bootstrap_install(components=FIXTURE_COMPONENT, with_uv=False)
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout[-2000:])
        self.assert_warning_logged(result, "missing uv on first install")
        link = self.assert_hook_python_not_dangling()
        self.assertTrue(os.path.samefile(link, sys.executable),
                        f"First install without uv must fall back to bootstrap Python, got {os.readlink(link)}")

    def test_missing_uv_replaces_dangling_hook_python_never_leaves_dangling(self) -> None:
        link = self.home / HOOK_PYTHON
        link.parent.mkdir(parents=True, exist_ok=True)
        link.symlink_to(self.base / "deleted-python")
        result = self.run_bootstrap_install(components=FIXTURE_COMPONENT, with_uv=False)
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout[-2000:])
        self.assert_warning_logged(result, "missing uv with dangling HOOK_PYTHON")
        fixed = self.assert_hook_python_not_dangling()
        self.assertTrue(os.path.samefile(fixed, sys.executable),
                        f"Dangling HOOK_PYTHON must fall back to bootstrap Python, got {os.readlink(fixed)}")

    def test_uv_install_failure_warns_and_keeps_previous_or_fallback(self) -> None:
        # Case A: pre-seeded valid link is kept unchanged.
        preseeded = self.make_preseeded_python()
        result = self.run_bootstrap_install(components=FIXTURE_COMPONENT, uv_install_fail=True)
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout[-2000:])
        self.assertTrue(self.read_uv_calls(), "Expected bootstrap to invoke `uv` before falling back")
        self.assert_warning_logged(result, "uv install failure with pre-seeded HOOK_PYTHON")
        link = self.assert_hook_python_not_dangling()
        self.assertEqual(os.readlink(link), str(preseeded),
                         "Failed `uv python install` must preserve pre-seeded HOOK_PYTHON")

        # Case B: first install falls back to bootstrap's own interpreter.
        link.unlink()
        self.clear_uv_log()
        first = self.run_bootstrap_install(components=FIXTURE_COMPONENT, uv_install_fail=True)
        self.assertEqual(first.returncode, 0, first.stderr + first.stdout[-2000:])
        self.assertTrue(self.read_uv_calls(), "Expected bootstrap to invoke `uv` on first install")
        self.assert_warning_logged(first, "uv install failure on first install")
        fallback = self.assert_hook_python_not_dangling()
        self.assertTrue(os.path.samefile(fallback, sys.executable),
                        f"Failed first install must fall back to bootstrap Python, got {os.readlink(fallback)}")

    def test_verification_rejects_wrong_minor_below_min_and_broken_interpreter(self) -> None:
        wrong_minor = "3.13" if self.pin == "3.12" else "3.12"

        # Case A: interpreter reports a wrong minor (>= MIN_PYTHON, != pin) -> rejected, pre-seeded kept.
        preseeded = self.make_preseeded_python()
        res_wrong = self.run_bootstrap_install(
            components=FIXTURE_COMPONENT, uv_mode="wrong-version", report_version=wrong_minor,
        )
        self.assertEqual(res_wrong.returncode, 0, res_wrong.stderr + res_wrong.stdout[-2000:])
        self.assertTrue(self.read_uv_calls(), "Expected bootstrap to invoke `uv`")
        self.assert_warning_logged(res_wrong, f"wrong minor version ({wrong_minor} != {self.pin})")
        link = self.assert_hook_python_not_dangling()
        self.assertEqual(os.readlink(link), str(preseeded),
                         "Wrong-minor candidate must not replace pre-seeded HOOK_PYTHON")
        self.assertFalse(Path(os.readlink(link)).is_relative_to(self.loomatic_python))

        # Case B: interpreter is below MIN_PYTHON (3.9) on first install -> rejected, falls back to bootstrap.
        link.unlink()
        shutil.rmtree(self.loomatic_python, ignore_errors=True)
        self.clear_uv_log()
        res_old = self.run_bootstrap_install(
            components=FIXTURE_COMPONENT, uv_mode="wrong-version", report_version="3.9",
        )
        self.assertEqual(res_old.returncode, 0, res_old.stderr + res_old.stdout[-2000:])
        self.assertTrue(self.read_uv_calls(), "Expected bootstrap to invoke `uv`")
        self.assert_warning_logged(res_old, "candidate below MIN_PYTHON (3.9)")
        fallback = self.assert_hook_python_not_dangling()
        self.assertFalse(Path(os.readlink(fallback)).is_relative_to(self.loomatic_python))
        self.assertTrue(os.path.samefile(fallback, sys.executable))

        # Case C: interpreter fails to run (exits non-zero) -> rejected, pre-seeded kept.
        shutil.rmtree(self.loomatic_python, ignore_errors=True)
        preseeded = self.make_preseeded_python("preseeded-python-broken")
        self.clear_uv_log()
        res_broken = self.run_bootstrap_install(components=FIXTURE_COMPONENT, uv_mode="broken")
        self.assertEqual(res_broken.returncode, 0, res_broken.stderr + res_broken.stdout[-2000:])
        self.assertTrue(self.read_uv_calls(), "Expected bootstrap to invoke `uv`")
        self.assert_warning_logged(res_broken, "broken candidate interpreter")
        kept = self.assert_hook_python_not_dangling()
        self.assertEqual(os.readlink(kept), str(preseeded),
                         "Broken candidate must not replace pre-seeded HOOK_PYTHON")


class LauncherShebangTests(BootstrapPinBase):
    """Installed Python launchers pin `#!<home>/.local/lib/loomatic/python3`; repo copies keep env python3."""

    def test_installed_python_launchers_use_hook_python_link_shebang_and_repo_unchanged(self) -> None:
        result = self.run_bootstrap_install()
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout[-2000:])

        link = self.assert_hook_python_not_dangling()
        expected_shebang = f"#!{link}"
        link_target_shebang = f"#!{os.readlink(link)}"

        for bin_name, source_text in FIXTURE_LAUNCHERS.items():
            repo_rel = f"{FIXTURE_SOURCE_DIR}/{bin_name}"
            repo_text = (self.repo / repo_rel).read_text(encoding="utf-8")
            self.assertEqual(repo_text, source_text, f"The install changed the repository copy {repo_rel}")
            repo_lines = repo_text.splitlines()

            installed = self.home / ".local/bin" / bin_name
            self.assertTrue(installed.is_file() and not installed.is_symlink(),
                            f"Expected installed regular file at {installed}")
            self.assertTrue(os.access(installed, os.X_OK), f"Installed launcher {installed} is not executable")
            installed_lines = installed.read_text(encoding="utf-8").splitlines()
            if repo_lines[0] != "#!/usr/bin/env python3":
                # Non-Python shell launchers keep their shell shebangs (and every other byte).
                self.assertEqual(installed.read_bytes(), (self.repo / repo_rel).read_bytes(),
                                 f"Installed shell launcher {bin_name} differs from repository copy {repo_rel}")
                continue
            self.assertEqual(
                installed_lines[0],
                expected_shebang,
                f"Installed {bin_name} shebang must be the HOOK_PYTHON link {expected_shebang!r}, "
                f"got {installed_lines[0]!r}",
            )
            self.assertNotEqual(installed_lines[0], link_target_shebang,
                                f"Installed {bin_name} must point at HOOK_PYTHON link, not its resolved target")
            self.assertEqual(installed_lines[1:], repo_lines[1:],
                             f"Installed {bin_name} body differs from repository copy {repo_rel}")

        # Repository copy still runs directly from the checkout.
        repo_run = subprocess.run(
            [str(self.repo / FIXTURE_SOURCE_DIR / FIXTURE_PYTHON_LAUNCHER), "--help"],
            capture_output=True, text=True, timeout=30,
            env=self.install_env(with_uv=False),
        )
        self.assertEqual(repo_run.returncode, 0, repo_run.stderr)
        self.assertIn(f"usage: {FIXTURE_PYTHON_LAUNCHER}", repo_run.stdout)

    def test_installed_launcher_help_runs_directly_on_pinned_python_without_path_python3(self) -> None:
        if find_real_python_binary(self.pin) is None:
            self.skipTest(f"no real Python {self.pin} binary on this host to execute `#!` shebang directly")

        install = self.run_bootstrap_install()
        self.assertEqual(install.returncode, 0, install.stderr + install.stdout[-2000:])
        link = self.assert_hook_python_not_dangling()
        self.assertTrue(
            Path(os.readlink(link)).is_relative_to(self.loomatic_python),
            f"HOOK_PYTHON ({os.readlink(link)}) must point inside {self.loomatic_python}",
        )

        # Place a failing decoy `python3` first on PATH: direct execution of the installed launcher must use its
        # `#!<home>/.local/lib/loomatic/python3` shebang and never invoke PATH's `python3`.
        decoy_bin = self.base / "decoy-bin"
        decoy_bin.mkdir()
        decoy = decoy_bin / "python3"
        decoy.write_text("#!/bin/sh\necho 'decoy python3 must not run' >&2\nexit 99\n", encoding="utf-8")
        decoy.chmod(0o755)

        run_env = self.install_env(with_uv=False)
        run_env["PATH"] = gate_python.system_path(decoy_bin)
        launcher_run = subprocess.run(
            [str(self.home / ".local/bin" / FIXTURE_PYTHON_LAUNCHER), "--help"],
            capture_output=True, text=True, timeout=30, env=run_env, cwd=self.base,
        )
        self.assertEqual(launcher_run.returncode, 0,
                         f"installed {FIXTURE_PYTHON_LAUNCHER} --help failed: {launcher_run.stderr}")
        self.assertIn(f"usage: {FIXTURE_PYTHON_LAUNCHER}", launcher_run.stdout)
        self.assertIn(f"python {self.pin}", launcher_run.stdout)
        self.assertEqual(launcher_run.stderr, "")


class ManifestLauncherTests(BootstrapPinBase):
    """The checkout's own tree, read from its manifest: every launcher it installs into ~/.local/bin runs on the
    hooks' Python."""

    def manifest_launchers(self) -> tuple[list[str], dict[str, Path | None]]:
        """The components installing a launcher into ~/.local/bin on this platform, and each launcher's name with
        its repository source (None for a custom kind's, whose source the manifest does not name)."""
        manifest = load_manifest(REPO / skill_selection.MANIFEST)
        app = BootstrapApp(repo_root=REPO, home=self.home, manifest=manifest, dry_run=True)
        components: list[str] = []
        launchers: dict[str, Path | None] = {}
        for name, config in manifest["components"].items():
            if config.get("kind") == "sync":
                roots = [root for root in app.sync_roots_for_platform(config)
                         if root["target"].startswith(LOCAL_BIN)]
                for root in roots:
                    self.assertEqual(root.get("type"), "file", f"{name}: a launcher root that is no file: {root}")
                    launchers[root["target"][len(LOCAL_BIN):]] = REPO / root["source"]
            elif config.get("kind") in CUSTOM_KINDS:
                roots = [target for target in config.get("targets", []) if target.startswith(LOCAL_BIN)]
                launchers.update((target[len(LOCAL_BIN):], None) for target in roots)
            else:
                continue  # dependencies: downloaded releases, not repository launchers
            if roots:
                components.append(name)
        return components, launchers

    def test_every_launcher_the_manifest_installs_into_local_bin_runs_on_hook_python(self) -> None:
        components, launchers = self.manifest_launchers()
        result = self.run_bootstrap_install(checkout=True, components=",".join(components))
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout[-2000:])

        link = self.assert_hook_python_not_dangling()
        expected_shebang = f"#!{link}"
        link_target_shebang = f"#!{os.readlink(link)}"
        # With a real binary of the pin behind the link, each installed Python launcher is also run directly, with a
        # failing decoy `python3` first on PATH (as LauncherShebangTests does for the fixture's).
        decoy_env: dict[str, str] | None = None
        if find_real_python_binary(self.pin) is not None:
            decoy_bin = self.base / "decoy-bin"
            decoy_bin.mkdir()
            (decoy_bin / "python3").write_text("#!/bin/sh\necho 'decoy python3 must not run' >&2\nexit 99\n",
                                               encoding="utf-8")
            (decoy_bin / "python3").chmod(0o755)
            decoy_env = {**self.install_env(with_uv=False), "PATH": gate_python.system_path(decoy_bin)}
        python_launchers: list[str] = []
        for bin_name, source in sorted(launchers.items()):
            with self.subTest(launcher=bin_name):
                installed = self.home / ".local/bin" / bin_name
                self.assertTrue(installed.is_file() and not installed.is_symlink(),
                                f"Expected installed regular file at {installed}")
                self.assertTrue(os.access(installed, os.X_OK), f"Installed launcher {installed} is not executable")
                installed_lines = installed.read_text(encoding="utf-8").splitlines()
                if "python" not in installed_lines[0]:
                    # A shell launcher keeps its shebang and every other byte of its repository copy, and when it
                    # runs Python, it names the hooks' Python (never bare `python3` alone).
                    if source is not None:
                        self.assertEqual(installed.read_bytes(), source.read_bytes(),
                                         f"Installed shell launcher {bin_name} differs from {source}")
                    code = "\n".join(line for line in installed_lines[1:] if not line.lstrip().startswith("#"))
                    if "python" in code:
                        self.assertIn(HOOK_PYTHON, code, f"Installed {bin_name} must run on HOOK_PYTHON")
                    continue
                python_launchers.append(bin_name)
                self.assertEqual(
                    installed_lines[0],
                    expected_shebang,
                    f"Installed {bin_name} shebang must be the HOOK_PYTHON link {expected_shebang!r}, "
                    f"got {installed_lines[0]!r}",
                )
                self.assertNotEqual(installed_lines[0], link_target_shebang,
                                    f"Installed {bin_name} must point at HOOK_PYTHON link, not its resolved target")
                repo_path = source or repository_launcher(bin_name, installed_lines[1:])
                self.assertIsNotNone(repo_path, f"No repository copy of installed {bin_name} with the same body")
                assert repo_path is not None
                repo_lines = repo_path.read_text(encoding="utf-8").splitlines()
                self.assertEqual(repo_lines[0], "#!/usr/bin/env python3",
                                 f"Repository copy {repo_path} must keep `#!/usr/bin/env python3`")
                self.assertEqual(installed_lines[1:], repo_lines[1:],
                                 f"Installed {bin_name} body differs from repository copy {repo_path}")
                # The repository copy still runs directly from the checkout.
                repo_run = subprocess.run([str(repo_path), "--help"], capture_output=True, text=True, timeout=30,
                                          env=self.install_env(with_uv=False), cwd=self.base)
                self.assertEqual(repo_run.returncode, 0, repo_run.stderr)
                if decoy_env is not None:
                    # The installed copy runs directly on the pinned Python, never on PATH's `python3`.
                    installed_run = subprocess.run([str(installed), "--help"], capture_output=True, text=True,
                                                   timeout=30, env=decoy_env, cwd=self.base)
                    self.assertEqual(installed_run.returncode, 0,
                                     f"installed {bin_name} --help failed: {installed_run.stderr}")
                    self.assertNotIn("decoy python3 must not run", installed_run.stderr)
        self.assertTrue(python_launchers, f"No Python launcher among {sorted(launchers)}")


class DryRunTests(BootstrapPinBase):
    """`--dry-run` plans the pin without calling `uv python install` or mutating the home."""

    def test_dry_run_changes_nothing_in_fresh_or_seeded_home(self) -> None:
        # Fresh empty home: nothing created, no `uv python install`, planned pin logged.
        fresh = self.run_bootstrap_install(components=FIXTURE_COMPONENT, dry_run=True)
        self.assertEqual(fresh.returncode, 0, fresh.stderr + fresh.stdout[-2000:])
        self.assertEqual(list(self.home.iterdir()), [],
                         f"Dry run mutated empty home: {list(self.home.iterdir())!r}")
        self.assertEqual(
            [c for c in self.read_uv_calls() if _uv_subcommand(c["argv"])[:2] == ["python", "install"]],
            [],
            f"Dry run must not run `uv python install`: {self.read_uv_calls()!r}",
        )
        fresh_out = f"{fresh.stdout}\n{fresh.stderr}"
        self.assertTrue(
            LOOMATIC_PYTHON_DIR in fresh_out or (re.search(r"\buv\b", fresh_out) is not None and self.pin in fresh_out),
            f"Dry run should report the planned pinned Python install:\n{fresh_out}",
        )

        # Seeded home: pre-seeded HOOK_PYTHON and existing launcher bytes stay untouched.
        preseeded = self.make_preseeded_python()
        launcher = self.home / ".local/bin" / FIXTURE_PYTHON_LAUNCHER
        launcher.parent.mkdir(parents=True, exist_ok=True)
        sentinel = b"#!/usr/bin/env python3\n# sentinel unchanged by dry-run\n"
        launcher.write_bytes(sentinel)
        launcher.chmod(0o755)
        self.clear_uv_log()

        seeded = self.run_bootstrap_install(components=FIXTURE_COMPONENT, dry_run=True)
        self.assertEqual(seeded.returncode, 0, seeded.stderr + seeded.stdout[-2000:])
        self.assertEqual(
            [c for c in self.read_uv_calls() if _uv_subcommand(c["argv"])[:2] == ["python", "install"]],
            [],
            f"Dry run on seeded home must not run `uv python install`: {self.read_uv_calls()!r}",
        )
        self.assertFalse(self.loomatic_python.exists(), "Dry run created ~/.local/share/loomatic/python")
        self.assertEqual(os.readlink(self.home / HOOK_PYTHON), str(preseeded),
                         "Dry run changed HOOK_PYTHON")
        self.assertEqual(launcher.read_bytes(), sentinel, f"Dry run changed ~/.local/bin/{FIXTURE_PYTHON_LAUNCHER}")
        seeded_out = f"{seeded.stdout}\n{seeded.stderr}"
        self.assertTrue(
            LOOMATIC_PYTHON_DIR in seeded_out
            or (re.search(r"\buv\b", seeded_out) is not None and self.pin in seeded_out),
            f"Dry run on seeded home should report the planned pinned Python install:\n{seeded_out}",
        )


def _python_flags_before_c(argv: list[str]) -> tuple[bool, set[str]]:
    """Return (saw_c_flag, single_letter_flags_before_c) from a Python invocation's argv."""
    flags: set[str] = set()
    i = 0
    while i < len(argv):
        arg = argv[i]
        if arg == "-c":
            return True, flags
        if arg.startswith("-c") and len(arg) > 2:
            return True, flags
        if arg in ("-X", "-W") and i + 1 < len(argv):
            i += 2
            continue
        if arg == "--" or not arg.startswith("-"):
            break
        if not arg.startswith("--"):
            for ch in arg[1:]:
                if ch == "c":
                    return True, flags
                flags.add(ch)
        i += 1
    return False, flags


class PinHardeningTests(BootstrapPinBase):
    """Hardening regressions from PR #102 security and code reviews (issue #96)."""

    def _write_fake_python(
        self,
        path: Path,
        *,
        version: str | None = None,
        preamble: str = "",
    ) -> Path:
        major, minor = (int(part) for part in (version or self.pin).split(".")[:2])
        body = FAKE_PYTHON_WRAPPER_TEMPLATE.format(
            real_python=str(Path(sys.executable).resolve()),
            major=major,
            minor=minor,
        )
        if preamble:
            body = body.replace("def main() -> None:\n", f"def main() -> None:\n{preamble}", 1)
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(body, encoding="utf-8")
        path.chmod(0o755)
        return path

    def test_uv_subprocess_strips_uv_env_and_honors_downloads_never(self) -> None:
        poisoned = {
            "UV_CONFIG_FILE": str(self.base / "poison-uv.toml"),
            "UV_PYTHON_DOWNLOADS_JSON_URL": "file:///nonexistent/downloads.json",
            "UV_INSECURE_HOST": "example.invalid",
            "UV_PYTHON_INSTALL_MIRROR": "https://mirror.invalid/python",
            "UV_PYTHON_INSTALL_DIR": str(self.base / "wrong-install-dir"),
            "UV_OFFLINE": "1",
        }
        with self.subTest("strips-uv-env"):
            result = self.run_bootstrap_install(components=FIXTURE_COMPONENT, extra_env=poisoned)
            self.assertEqual(result.returncode, 0, result.stderr + result.stdout[-2000:])

            install_calls = [c for c in self.read_uv_calls() if _uv_subcommand(c["argv"])[:2] == ["python", "install"]]
            self.assertTrue(install_calls, f"Expected `uv python install` call; calls were: {self.read_uv_calls()!r}")
            install = install_calls[0]
            self.assertEqual(
                install["env"],
                {},
                f"uv subprocess must not inherit UV_* environment variables, got {install['env']!r}",
            )
            argv = install["argv"]
            self.assertIn("--no-config", argv, f"Expected `--no-config` on uv command line: {argv!r}")
            self.assertIn("--no-bin", argv, f"Expected `--no-bin` on uv command line: {argv!r}")
            self.assertTrue(
                any(arg == "--install-dir" or arg.startswith("--install-dir=") for arg in argv),
                f"Expected `--install-dir` on uv command line: {argv!r}",
            )
            self.assertEqual(
                _extract_install_dir(install),
                self.loomatic_python.resolve(strict=False),
                f"Expected `--install-dir` pointing at {self.loomatic_python}: {argv!r}",
            )

        # UV_PYTHON_DOWNLOADS=never must still skip calling uv altogether.
        with self.subTest("downloads-never-skips-uv"):
            home_never = self.base / "home-downloads-never"
            home_never.mkdir()
            self.clear_uv_log()
            never_res = self.run_bootstrap_install(
                home=home_never,
                components=FIXTURE_COMPONENT,
                extra_env={**poisoned, "UV_PYTHON_DOWNLOADS": "never"},
            )
            self.assertEqual(never_res.returncode, 0, never_res.stderr + never_res.stdout[-2000:])
            self.assertEqual(
                self.read_uv_calls(),
                [],
                f"UV_PYTHON_DOWNLOADS=never must not invoke uv; calls were: {self.read_uv_calls()!r}",
            )
            fallback = self.assert_hook_python_not_dangling(home_never)
            self.assertTrue(os.path.samefile(fallback, sys.executable))

    def test_fallback_verifies_existing_hook_python_target(self) -> None:
        # Case A: HOOK_PYTHON pre-seeded to a /usr/bin/true-like non-Python executable.
        with self.subTest("non-python"):
            home_nonpy = self.base / "home-fallback-nonpy"
            home_nonpy.mkdir()
            non_python = self.base / "fake-true"
            non_python.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
            non_python.chmod(0o755)
            link_a = home_nonpy / HOOK_PYTHON
            link_a.parent.mkdir(parents=True, exist_ok=True)
            link_a.symlink_to(non_python)

            res_a = self.run_bootstrap_install(home=home_nonpy, components=FIXTURE_COMPONENT, with_uv=False)
            self.assertEqual(res_a.returncode, 0, res_a.stderr + res_a.stdout[-2000:])
            self.assert_warning_logged(res_a, "fallback with non-Python HOOK_PYTHON")
            fixed_a = self.assert_hook_python_not_dangling(home_nonpy)
            self.assertNotEqual(os.readlink(fixed_a), str(non_python),
                                "Fallback kept a non-Python HOOK_PYTHON target")
            self.assertTrue(os.path.samefile(fixed_a, sys.executable),
                            f"Expected bootstrap Python fallback, got {os.readlink(fixed_a)}")

        # Case B: HOOK_PYTHON pre-seeded to a Python < 3.11 wrapper.
        with self.subTest("python-below-min"):
            home_old = self.base / "home-fallback-oldpy"
            home_old.mkdir()
            old_python = self._write_fake_python(self.base / "python3.9", version="3.9")
            link_b = home_old / HOOK_PYTHON
            link_b.parent.mkdir(parents=True, exist_ok=True)
            link_b.symlink_to(old_python)

            res_b = self.run_bootstrap_install(home=home_old, components=FIXTURE_COMPONENT, with_uv=False)
            self.assertEqual(res_b.returncode, 0, res_b.stderr + res_b.stdout[-2000:])
            self.assert_warning_logged(res_b, "fallback with Python < 3.11 HOOK_PYTHON")
            fixed_b = self.assert_hook_python_not_dangling(home_old)
            self.assertNotEqual(os.readlink(fixed_b), str(old_python),
                                "Fallback kept a Python < 3.11 HOOK_PYTHON target")
            self.assertTrue(os.path.samefile(fixed_b, sys.executable),
                            f"Expected bootstrap Python fallback, got {os.readlink(fixed_b)}")

        # Case C: HOOK_PYTHON pre-seeded to the just-rejected broken pinned interpreter.
        with self.subTest("just-rejected-broken-pin"):
            home_broken = self.base / "home-fallback-broken-pin"
            home_broken.mkdir()
            broken_pin = home_broken / LOOMATIC_PYTHON_DIR / f"cpython-{self.pin}-test" / "bin" / f"python{self.pin}"
            broken_pin.parent.mkdir(parents=True, exist_ok=True)
            broken_pin.write_text("#!/bin/sh\necho 'broken pin' >&2\nexit 1\n", encoding="utf-8")
            broken_pin.chmod(0o755)
            link_c = home_broken / HOOK_PYTHON
            link_c.parent.mkdir(parents=True, exist_ok=True)
            link_c.symlink_to(broken_pin)

            res_c = self.run_bootstrap_install(home=home_broken, components=FIXTURE_COMPONENT, with_uv=False)
            self.assertEqual(res_c.returncode, 0, res_c.stderr + res_c.stdout[-2000:])
            self.assert_warning_logged(res_c, "fallback with broken pinned HOOK_PYTHON")
            fixed_c = self.assert_hook_python_not_dangling(home_broken)
            self.assertNotEqual(os.readlink(fixed_c), str(broken_pin),
                                "Fallback kept the just-rejected broken pinned interpreter")
            self.assertTrue(os.path.samefile(fixed_c, sys.executable),
                            f"Expected bootstrap Python fallback, got {os.readlink(fixed_c)}")

    def test_symlinked_install_dir_or_ancestor_skips_uv_warns_and_falls_back(self) -> None:
        # Case A: symlinked ~/.local/share/loomatic/python.
        with self.subTest("symlinked-install-dir"):
            outside_py = self.base / "outside-python"
            outside_py.mkdir()
            self.loomatic_python.parent.mkdir(parents=True, exist_ok=True)
            self.loomatic_python.symlink_to(outside_py)

            res_dir = self.run_bootstrap_install(components=FIXTURE_COMPONENT, with_uv=True)
            self.assertEqual(res_dir.returncode, 0, res_dir.stderr + res_dir.stdout[-2000:])
            self.assertEqual(self.read_uv_calls(), [],
                             f"uv must never run when {LOOMATIC_PYTHON_DIR} is a symlink: {self.read_uv_calls()!r}")
            self.assertEqual(list(outside_py.iterdir()), [],
                             "Bootstrap wrote through symlinked install dir")
            self.assert_warning_logged(res_dir, "symlinked install dir")
            fallback_a = self.assert_hook_python_not_dangling()
            self.assertTrue(os.path.samefile(fallback_a, sys.executable))

        # Case B: symlinked ancestor ~/.local/share/loomatic.
        with self.subTest("symlinked-ancestor"):
            home_anc = self.base / "home-symlinked-ancestor"
            home_anc.mkdir()
            outside_anc = self.base / "outside-loomatic"
            outside_anc.mkdir()
            (home_anc / ".local/share").mkdir(parents=True, exist_ok=True)
            (home_anc / ".local/share/loomatic").symlink_to(outside_anc)
            self.clear_uv_log()

            res_anc = self.run_bootstrap_install(home=home_anc, components=FIXTURE_COMPONENT, with_uv=True)
            self.assertEqual(res_anc.returncode, 0, res_anc.stderr + res_anc.stdout[-2000:])
            self.assertEqual(self.read_uv_calls(), [],
                             f"uv must never run when ~/.local/share/loomatic is a symlink: {self.read_uv_calls()!r}")
            self.assertEqual(list(outside_anc.iterdir()), [],
                             "Bootstrap wrote through symlinked ancestor ~/.local/share/loomatic")
            self.assert_warning_logged(res_anc, "symlinked ~/.local/share/loomatic ancestor")
            fallback_b = self.assert_hook_python_not_dangling(home_anc)
            self.assertTrue(os.path.samefile(fallback_b, sys.executable))

    def test_candidate_symlink_escape_rejected_while_internal_uv_link_allowed(self) -> None:
        # Case A: a candidate entry symlinking outside install_dir is never executed nor recorded.
        with self.subTest("escaping-candidate-symlink"):
            outside_dir = self.base / "outside-candidate"
            escape_marker = self.base / "escape-executed.marker"
            self._write_fake_python(
                outside_dir / "bin" / f"python{self.pin}",
                preamble=f"    open({str(escape_marker)!r}, 'w', encoding='utf-8').write('executed')\n",
            )
            self.loomatic_python.mkdir(parents=True, exist_ok=True)
            (self.loomatic_python / f"cpython-{self.pin}-escape").symlink_to(outside_dir)

            res_escape = self.run_bootstrap_install(components=FIXTURE_COMPONENT, with_uv=False)
            self.assertEqual(res_escape.returncode, 0, res_escape.stderr + res_escape.stdout[-2000:])
            self.assertFalse(escape_marker.exists(),
                             "Candidate symlink resolving outside install_dir must never be executed")
            self.assert_warning_logged(res_escape, "escaping candidate symlink with no other candidate")
            fallback = self.assert_hook_python_not_dangling()
            self.assertFalse(Path(os.readlink(fallback)).is_relative_to(self.loomatic_python),
                             f"Escaping candidate symlink must never be recorded: {os.readlink(fallback)}")
            self.assertTrue(os.path.samefile(fallback, sys.executable))

        # Case B: uv's own internal `cpython-<pin>-<plat> -> cpython-<pin>.<patch>-<plat>` link is allowed.
        with self.subTest("internal-uv-minor-to-patch-link"):
            home_internal = self.base / "home-internal-uv-link"
            home_internal.mkdir()
            py_dir = home_internal / LOOMATIC_PYTHON_DIR
            patch_dir = py_dir / f"cpython-{self.pin}.9-test"
            self._write_fake_python(patch_dir / "bin" / f"python{self.pin}")
            minor_link = py_dir / f"cpython-{self.pin}-test"
            minor_link.symlink_to(patch_dir.name)
            self.clear_uv_log()

            res_internal = self.run_bootstrap_install(home=home_internal, components=FIXTURE_COMPONENT, uv_install_fail=True)
            self.assertEqual(res_internal.returncode, 0, res_internal.stderr + res_internal.stdout[-2000:])
            self.assertEqual(self.read_uv_calls(), [],
                             f"Valid internal uv link should be reused without calling uv: {self.read_uv_calls()!r}")
            self.assertNotRegex(f"{res_internal.stdout}\n{res_internal.stderr}", re.compile(r"\bwarning\b", re.IGNORECASE),
                                f"Valid internal uv link should not warn:\n{res_internal.stdout}\n{res_internal.stderr}")
            recorded = self.assert_hook_python_not_dangling(home_internal)
            self.assertEqual(
                os.readlink(recorded),
                str(minor_link / "bin" / f"python{self.pin}"),
                "Expected HOOK_PYTHON to record uv's internal minor->patch link",
            )

    def test_uv_zero_exit_unverified_candidate_removes_created_dir(self) -> None:
        self.assertFalse(os.path.lexists(self.loomatic_python))
        result = self.run_bootstrap_install(components=FIXTURE_COMPONENT, uv_mode="broken")
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout[-2000:])
        self.assertTrue(self.read_uv_calls(), "Expected uv to run on fresh home")
        self.assert_warning_logged(result, "uv exit 0 with unverified interpreter")
        self.assertFalse(
            os.path.lexists(self.loomatic_python),
            f"Newly created {self.loomatic_python} must be removed after verification failure",
        )
        self.assertFalse(
            os.path.lexists(self.home / ".local/share/loomatic"),
            "Newly created ~/.local/share/loomatic must be removed after verification failure",
        )
        fallback = self.assert_hook_python_not_dangling()
        self.assertTrue(os.path.samefile(fallback, sys.executable))

    def test_post_install_selects_working_candidate_when_broken_sorts_first(self) -> None:
        result = self.run_bootstrap_install(components=FIXTURE_COMPONENT, uv_mode="broken-and-good")
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout[-2000:])
        install_calls = [c for c in self.read_uv_calls() if _uv_subcommand(c["argv"])[:2] == ["python", "install"]]
        self.assertTrue(install_calls, f"Expected uv python install call; calls were: {self.read_uv_calls()!r}")
        link = self.assert_hook_python_not_dangling()
        expected = self.loomatic_python / f"cpython-{self.pin}.9-good" / "bin" / f"python{self.pin}"
        self.assertEqual(
            os.readlink(link),
            str(expected),
            f"Broken first-sorting candidate must not prevent choosing {expected}, got {os.readlink(link)}",
        )
        self.assertNotRegex(f"{result.stdout}\n{result.stderr}", re.compile(r"\bwarning\b", re.IGNORECASE),
                            f"Working second candidate should succeed without warning:\n{result.stdout}\n{result.stderr}")

    def test_unreadable_install_dir_warns_and_falls_back(self) -> None:
        if hasattr(os, "geteuid") and os.geteuid() == 0:
            self.skipTest("root bypasses 0o000 directory permissions")
        self.loomatic_python.mkdir(parents=True, exist_ok=True)
        self.loomatic_python.chmod(0o000)

        def _restore_mode(path: Path) -> None:
            if os.path.lexists(path):
                path.chmod(0o700)

        self.addCleanup(_restore_mode, self.loomatic_python)

        result = self.run_bootstrap_install(components=FIXTURE_COMPONENT, with_uv=True)
        self.assertEqual(
            result.returncode,
            0,
            f"Unreadable install_dir must warn and fall back instead of crashing:\n{result.stderr}\n{result.stdout[-2000:]}",
        )
        self.assert_warning_logged(result, "unreadable install dir")
        fallback = self.assert_hook_python_not_dangling()
        self.assertTrue(os.path.samefile(fallback, sys.executable))

    def test_relative_home_and_control_whitespace_in_home_shebangs(self) -> None:
        # Case A: `--home <relative path>` never writes a relative shebang.
        with self.subTest("relative-home"):
            rel_home = self.base / "relhome"
            rel_home.mkdir()
            res_rel = self.run_bootstrap_install(
                home=rel_home,
                home_arg="relhome",
                cwd=self.base,
                components=FIXTURE_COMPONENT,
                extra_env={"UV_PYTHON_DOWNLOADS": "never"},
            )
            self.assertEqual(res_rel.returncode, 0, res_rel.stderr + res_rel.stdout[-2000:])
            lane_rel = rel_home / ".local/bin" / FIXTURE_PYTHON_LAUNCHER
            self.assertTrue(lane_rel.is_file(), f"Expected installed launcher at {lane_rel}")
            first_rel = lane_rel.read_bytes().split(b"\n", 1)[0]
            expected_abs = b"#!" + os.fsencode(rel_home / HOOK_PYTHON)
            self.assertIn(
                first_rel,
                (b"#!/usr/bin/env python3", expected_abs),
                f"Relative `--home relhome` must never write a relative shebang, got {first_rel!r}",
            )

        # Case B: home path containing vertical tab (\x0b) or form feed (\x0c) keeps `#!/usr/bin/env python3`.
        for label, ch in (("vertical-tab", "\x0b"), ("form-feed", "\x0c")):
            with self.subTest(label):
                weird_home = self.base / f"h{ch}d"
                weird_home.mkdir()
                shebang_len = len(b"#!" + os.fsencode(weird_home / HOOK_PYTHON))
                self.assertLessEqual(
                    shebang_len,
                    127,
                    f"Test path too long ({shebang_len} > 127) to isolate {label} check",
                )
                res_ws = self.run_bootstrap_install(
                    home=weird_home,
                    components=FIXTURE_COMPONENT,
                    extra_env={"UV_PYTHON_DOWNLOADS": "never"},
                )
                self.assertEqual(res_ws.returncode, 0, f"{label}: {res_ws.stderr}\n{res_ws.stdout[-2000:]}")
                first_ws = (weird_home / ".local/bin" / FIXTURE_PYTHON_LAUNCHER).read_bytes().split(b"\n", 1)[0]
                self.assertEqual(
                    first_ws,
                    b"#!/usr/bin/env python3",
                    f"Home containing {label} ({ch!r}) must keep env shebang, got {first_ws!r}",
                )

    def test_the_package_lists_uv_is_preferred_over_path_uv(self) -> None:
        # The agent-shell component installs uv with mise on Linux (#171, 8a) and links it from ~/.local/bin, often
        # before ~/.local/bin is on PATH: that uv installs the pinned CPython, not the PATH one.
        marker = self.base / "mise-uv.marker"
        data = self.home / ".local/share/mise"
        mise_uv = data / "installs/uv/0.13.9/uv"
        mise_uv.parent.mkdir(parents=True)
        mise_uv.write_text(f"#!/bin/sh\nprintf called > '{marker}'\nexec '{self.fake_bin / 'uv'}' \"$@\"\n",
                           encoding="utf-8")
        mise_uv.chmod(0o755)
        (self.home / ".local/bin").mkdir(parents=True)
        (self.home / ".local/bin/uv").symlink_to(mise_uv)
        result = self.run_bootstrap_install(components=FIXTURE_COMPONENT, with_uv=True,
                                            extra_env={"MISE_DATA_DIR": str(data)})
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout[-2000:])
        self.assertTrue(marker.exists(), "the uv mise linked into ~/.local/bin was not used")
        install_calls = [c for c in self.read_uv_calls() if _uv_subcommand(c["argv"])[:2] == ["python", "install"]]
        self.assertTrue(install_calls, "uv python install did not run")
        link = self.assert_hook_python_not_dangling()
        self.assertTrue(Path(os.readlink(link)).is_relative_to(self.loomatic_python))

    def test_unmanaged_local_bin_uv_is_not_preferred_over_path_uv(self) -> None:
        # Case A: unmanaged regular executable at ~/.local/bin/uv.
        with self.subTest("unmanaged-regular-file"):
            marker_file = self.base / "unmanaged-uv-file.marker"
            local_uv = self.home / ".local/bin/uv"
            local_uv.parent.mkdir(parents=True, exist_ok=True)
            local_uv.write_text(f"#!/bin/sh\nprintf called > '{marker_file}'\nexit 1\n", encoding="utf-8")
            local_uv.chmod(0o755)

            res_file = self.run_bootstrap_install(components=FIXTURE_COMPONENT, with_uv=True)
            self.assertEqual(res_file.returncode, 0, res_file.stderr + res_file.stdout[-2000:])
            self.assertFalse(marker_file.exists(), "Unmanaged ~/.local/bin/uv regular file must not be preferred over PATH uv")
            install_calls = [c for c in self.read_uv_calls() if _uv_subcommand(c["argv"])[:2] == ["python", "install"]]
            self.assertTrue(install_calls, "Expected fake uv on PATH to be invoked instead of unmanaged ~/.local/bin/uv")
            link_a = self.assert_hook_python_not_dangling()
            self.assertTrue(Path(os.readlink(link_a)).is_relative_to(self.loomatic_python))

        # Case B: unmanaged symlink at ~/.local/bin/uv pointing outside ~/.local/share/uv/.
        with self.subTest("unmanaged-symlink"):
            home_link = self.base / "home-unmanaged-uv-link"
            home_link.mkdir()
            marker_link = self.base / "unmanaged-uv-link.marker"
            outside_uv = self.base / "outside-uv"
            outside_uv.write_text(f"#!/bin/sh\nprintf called > '{marker_link}'\nexit 1\n", encoding="utf-8")
            outside_uv.chmod(0o755)
            (home_link / ".local/bin").mkdir(parents=True, exist_ok=True)
            (home_link / ".local/bin/uv").symlink_to(outside_uv)
            self.clear_uv_log()

            res_link = self.run_bootstrap_install(home=home_link, components=FIXTURE_COMPONENT, with_uv=True)
            self.assertEqual(res_link.returncode, 0, res_link.stderr + res_link.stdout[-2000:])
            self.assertFalse(marker_link.exists(), "Unmanaged ~/.local/bin/uv symlink must not be preferred over PATH uv")
            install_calls_b = [c for c in self.read_uv_calls() if _uv_subcommand(c["argv"])[:2] == ["python", "install"]]
            self.assertTrue(install_calls_b, "Expected fake uv on PATH to be invoked instead of unmanaged symlink")
            link_b = self.assert_hook_python_not_dangling(home_link)
            self.assertTrue(Path(os.readlink(link_b)).is_relative_to(home_link / LOOMATIC_PYTHON_DIR))

    def test_verification_rejects_spoofed_or_noisy_output_and_passes_isolated_no_bytecode(self) -> None:
        # Case A: shell script merely echoing `<pin>` is rejected.
        with self.subTest("echo-only-shell-script"):
            res_echo = self.run_bootstrap_install(components=FIXTURE_COMPONENT, uv_mode="echo-only")
            self.assertEqual(res_echo.returncode, 0, res_echo.stderr + res_echo.stdout[-2000:])
            self.assert_warning_logged(res_echo, "shell script echoing static pin version")
            fallback_a = self.assert_hook_python_not_dangling()
            self.assertFalse(
                Path(os.readlink(fallback_a)).is_relative_to(self.loomatic_python),
                f"Verification accepted a shell script echoing {self.pin!r}: {os.readlink(fallback_a)}",
            )
            self.assertTrue(os.path.samefile(fallback_a, sys.executable))

        # Case B: interpreter printing extra stdout lines before the answer is rejected.
        with self.subTest("noisy-stdout-candidate"):
            home_noisy = self.base / "home-noisy-python"
            home_noisy.mkdir()
            res_noisy = self.run_bootstrap_install(home=home_noisy, components=FIXTURE_COMPONENT, uv_mode="noisy")
            self.assertEqual(res_noisy.returncode, 0, res_noisy.stderr + res_noisy.stdout[-2000:])
            self.assert_warning_logged(res_noisy, "candidate with extra stdout lines")
            fallback_b = self.assert_hook_python_not_dangling(home_noisy)
            self.assertFalse(
                Path(os.readlink(fallback_b)).is_relative_to(home_noisy / LOOMATIC_PYTHON_DIR),
                f"Verification accepted a noisy candidate: {os.readlink(fallback_b)}",
            )
            self.assertTrue(os.path.samefile(fallback_b, sys.executable))

        # Case C: verification invokes the candidate with `-I` and `-B`.
        with self.subTest("verification-passes-I-and-B"):
            home_flags = self.base / "home-verify-flags"
            home_flags.mkdir()
            argv_log = self.base / "verify-argv.jsonl"
            candidate = home_flags / LOOMATIC_PYTHON_DIR / f"cpython-{self.pin}-test" / "bin" / f"python{self.pin}"
            self._write_fake_python(
                candidate,
                preamble=(
                    f"    import json\n"
                    f"    with open({str(argv_log)!r}, 'a', encoding='utf-8') as _h:\n"
                    f"        _h.write(json.dumps(sys.argv[1:]) + '\\n')\n"
                ),
            )
            res_flags = self.run_bootstrap_install(home=home_flags, components=FIXTURE_COMPONENT, uv_install_fail=True)
            self.assertEqual(res_flags.returncode, 0, res_flags.stderr + res_flags.stdout[-2000:])
            self.assertTrue(argv_log.is_file(), "Expected verification to invoke the candidate interpreter")
            invocations = [json.loads(line) for line in argv_log.read_text(encoding="utf-8").splitlines() if line.strip()]
            self.assertTrue(invocations, "Expected at least one recorded candidate invocation")
            saw_c, flags = _python_flags_before_c(invocations[0])
            self.assertTrue(saw_c, f"Expected verification invocation to use `-c`, got {invocations[0]!r}")
            self.assertTrue(
                {"I", "B"} <= flags,
                f"Expected verification to pass `-I` and `-B` before `-c`, got flags {sorted(flags)!r} in {invocations[0]!r}",
            )

    def test_failed_pin_install_cleanup_preserves_sibling_files_and_preexisting_ancestors(self) -> None:
        # Case A: fake uv fails (non-zero exit) on a fresh home while another process writes ~/.local/share/other-app/data.db.
        with self.subTest("uv-nonzero-preserves-sibling-in-local-share"):
            home_a = self.base / "home-cleanup-fail"
            home_a.mkdir()
            other_a = home_a / ".local/share/other-app/data.db"
            self.clear_uv_log()
            res_a = self.run_bootstrap_install(
                home=home_a,
                components=FIXTURE_COMPONENT,
                uv_install_fail=True,
                extra_env={
                    "FAKE_UV_PARTIAL_DIR": "1",
                    "FAKE_UV_TOUCH_FILE": str(other_a),
                },
            )
            self.assertEqual(res_a.returncode, 0, res_a.stderr + res_a.stdout[-2000:])
            self.assertTrue(self.read_uv_calls(), "Expected bootstrap to invoke fake uv")
            self.assert_warning_logged(res_a, "failed uv install on fresh home with sibling file")
            self.assertFalse(
                os.path.lexists(home_a / LOOMATIC_PYTHON_DIR),
                "Failed uv install must remove newly created ~/.local/share/loomatic/python",
            )
            self.assertFalse(
                os.path.lexists(home_a / ".local/share/loomatic"),
                "Failed uv install must remove empty ~/.local/share/loomatic created by this run",
            )
            self.assertTrue(
                other_a.is_file(),
                f"Cleanup deleted unrelated sibling file {other_a} written under ~/.local/share/",
            )
            self.assertEqual(other_a.read_text(encoding="utf-8"), "other-app-data\n")
            fallback_a = self.assert_hook_python_not_dangling(home_a)
            self.assertTrue(os.path.samefile(fallback_a, sys.executable))

        # Case B: fake uv exits 0 with a broken interpreter (verification fails) on a fresh home with a sibling file.
        with self.subTest("verification-failure-preserves-sibling-in-local-share"):
            home_b = self.base / "home-cleanup-verify-fail"
            home_b.mkdir()
            other_b = home_b / ".local/share/other-app/data.db"
            self.clear_uv_log()
            res_b = self.run_bootstrap_install(
                home=home_b,
                components=FIXTURE_COMPONENT,
                uv_mode="broken",
                extra_env={"FAKE_UV_TOUCH_FILE": str(other_b)},
            )
            self.assertEqual(res_b.returncode, 0, res_b.stderr + res_b.stdout[-2000:])
            self.assertTrue(self.read_uv_calls(), "Expected bootstrap to invoke fake uv")
            self.assert_warning_logged(res_b, "verification failure on fresh home with sibling file")
            self.assertFalse(
                os.path.lexists(home_b / LOOMATIC_PYTHON_DIR),
                "Verification failure must remove newly created ~/.local/share/loomatic/python",
            )
            self.assertFalse(
                os.path.lexists(home_b / ".local/share/loomatic"),
                "Verification failure must remove empty ~/.local/share/loomatic created by this run",
            )
            self.assertTrue(
                other_b.is_file(),
                f"Cleanup deleted unrelated sibling file {other_b} written under ~/.local/share/",
            )
            self.assertEqual(other_b.read_text(encoding="utf-8"), "other-app-data\n")
            fallback_b = self.assert_hook_python_not_dangling(home_b)
            self.assertTrue(os.path.samefile(fallback_b, sys.executable))

        # Case C: fake uv times out on a fresh home while another process writes ~/.local/share/other-app/data.db.
        with self.subTest("uv-timeout-preserves-sibling-in-local-share"):
            home_c = self.base / "home-cleanup-timeout"
            home_c.mkdir()
            other_c = home_c / ".local/share/other-app/data.db"
            self.clear_uv_log()
            env_c = self.install_env(
                home=home_c,
                with_uv=True,
                extra={
                    "FAKE_UV_PARTIAL_DIR": "1",
                    "FAKE_UV_TOUCH_FILE": str(other_c),
                    "FAKE_UV_SLEEP_S": "10",
                },
            )
            driver = (
                "import sys; "
                f"sys.path.insert(0, {str(self.bootstrap.parent)!r}); "
                "import bootstrap_app.python_pin as pp; "
                "pp.UV_INSTALL_TIMEOUT_S = 1.5; "
                "import bootstrap; "
                f"sys.exit(bootstrap.main(['install', '--yes', "
                f"'--home', {str(home_c)!r}, '--components', {FIXTURE_COMPONENT!r}]))"
            )
            res_c = subprocess.run(
                [sys.executable, "-c", driver],
                capture_output=True, text=True, env=env_c, timeout=60, cwd=self.repo,
            )
            self.assertEqual(res_c.returncode, 0, res_c.stderr + res_c.stdout[-2000:])
            self.assertTrue(self.read_uv_calls(), "Expected bootstrap to invoke fake uv before timeout")
            self.assert_warning_logged(res_c, "uv timeout on fresh home with sibling file")
            self.assertFalse(
                os.path.lexists(home_c / LOOMATIC_PYTHON_DIR),
                "Timed-out uv install must remove newly created ~/.local/share/loomatic/python",
            )
            self.assertFalse(
                os.path.lexists(home_c / ".local/share/loomatic"),
                "Timed-out uv install must remove empty ~/.local/share/loomatic created by this run",
            )
            self.assertTrue(
                other_c.is_file(),
                f"Cleanup on timeout deleted unrelated sibling file {other_c} written under ~/.local/share/",
            )
            self.assertEqual(other_c.read_text(encoding="utf-8"), "other-app-data\n")
            fallback_c = self.assert_hook_python_not_dangling(home_c)
            self.assertTrue(os.path.samefile(fallback_c, sys.executable))

        # Case D: pre-existing empty ancestors (~/.local/share or ~/.local/share/loomatic) are not removed.
        with self.subTest("preexisting-empty-local-share-preserved"):
            home_d = self.base / "home-cleanup-preexisting-share"
            (home_d / ".local/share").mkdir(parents=True)
            self.clear_uv_log()
            res_d = self.run_bootstrap_install(
                home=home_d,
                components=FIXTURE_COMPONENT,
                uv_install_fail=True,
                extra_env={"FAKE_UV_PARTIAL_DIR": "1"},
            )
            self.assertEqual(res_d.returncode, 0, res_d.stderr + res_d.stdout[-2000:])
            self.assertFalse(os.path.lexists(home_d / LOOMATIC_PYTHON_DIR))
            self.assertFalse(os.path.lexists(home_d / ".local/share/loomatic"))
            self.assertTrue(
                (home_d / ".local/share").is_dir() and not (home_d / ".local/share").is_symlink(),
                "Pre-existing empty ~/.local/share must not be removed by failed pin cleanup",
            )

        with self.subTest("preexisting-empty-loomatic-dir-preserved"):
            home_e = self.base / "home-cleanup-preexisting-loomatic"
            (home_e / ".local/share/loomatic").mkdir(parents=True)
            self.clear_uv_log()
            res_e = self.run_bootstrap_install(
                home=home_e,
                components=FIXTURE_COMPONENT,
                uv_install_fail=True,
                extra_env={"FAKE_UV_PARTIAL_DIR": "1"},
            )
            self.assertEqual(res_e.returncode, 0, res_e.stderr + res_e.stdout[-2000:])
            self.assertFalse(os.path.lexists(home_e / LOOMATIC_PYTHON_DIR))
            self.assertTrue(
                (home_e / ".local/share/loomatic").is_dir()
                and not (home_e / ".local/share/loomatic").is_symlink(),
                "Pre-existing empty ~/.local/share/loomatic must not be removed by failed pin cleanup",
            )

    def test_failed_pin_install_cleanup_never_deletes_outside_home_through_swapped_ancestor_symlink(self) -> None:
        # Case A: ~/.local/share/loomatic exists before uv, is swapped for a symlink to an outside directory
        # during fake uv, and fake uv exits non-zero. Cleanup must remove nothing outside $HOME.
        with self.subTest("swapped-ancestor-on-uv-failure"):
            home_a = self.base / "home-swap-fail"
            (home_a / ".local/share/loomatic").mkdir(parents=True)
            outside_a = self.base / "outside-swap-fail"
            precious_a = outside_a / "python" / "precious.txt"
            precious_a.parent.mkdir(parents=True)
            precious_a.write_text("do-not-delete\n", encoding="utf-8")
            keep_a = outside_a / "keep.txt"
            keep_a.write_text("keep\n", encoding="utf-8")
            self.clear_uv_log()

            res_a = self.run_bootstrap_install(
                home=home_a,
                components=FIXTURE_COMPONENT,
                uv_install_fail=True,
                extra_env={
                    "FAKE_UV_SWAP_PATH": str(home_a / ".local/share/loomatic"),
                    "FAKE_UV_SWAP_TARGET": str(outside_a),
                },
            )
            self.assertEqual(res_a.returncode, 0, res_a.stderr + res_a.stdout[-2000:])
            self.assertTrue(self.read_uv_calls(), "Expected bootstrap to invoke fake uv")
            self.assert_warning_logged(res_a, "failed uv install after ancestor symlink swap")
            self.assertTrue(
                precious_a.is_file(),
                f"Cleanup followed swapped ancestor symlink and deleted {precious_a} outside $HOME",
            )
            self.assertEqual(precious_a.read_text(encoding="utf-8"), "do-not-delete\n")
            self.assertTrue(keep_a.is_file(), f"Cleanup deleted {keep_a} outside $HOME")
            fallback_a = self.assert_hook_python_not_dangling(home_a)
            self.assertTrue(os.path.samefile(fallback_a, sys.executable))

        # Case B: ~/.local/share/loomatic is swapped for a symlink to an outside directory containing a working
        # interpreter and fake uv exits 0. Post-install must reject it without executing or deleting outside $HOME.
        with self.subTest("swapped-ancestor-on-uv-zero-exit"):
            home_b = self.base / "home-swap-zero"
            (home_b / ".local/share/loomatic").mkdir(parents=True)
            outside_b = self.base / "outside-swap-zero"
            precious_b = outside_b / "python" / "precious.txt"
            precious_b.parent.mkdir(parents=True)
            precious_b.write_text("do-not-delete\n", encoding="utf-8")
            exec_marker = self.base / "swapped-outside-executed.marker"
            self._write_fake_python(
                outside_b / "python" / f"cpython-{self.pin}-test" / "bin" / f"python{self.pin}",
                preamble=f"    open({str(exec_marker)!r}, 'w', encoding='utf-8').write('executed')\n",
            )
            self.clear_uv_log()

            res_b = self.run_bootstrap_install(
                home=home_b,
                components=FIXTURE_COMPONENT,
                uv_mode="noop",
                extra_env={
                    "FAKE_UV_SWAP_PATH": str(home_b / ".local/share/loomatic"),
                    "FAKE_UV_SWAP_TARGET": str(outside_b),
                },
            )
            self.assertEqual(res_b.returncode, 0, res_b.stderr + res_b.stdout[-2000:])
            self.assertTrue(self.read_uv_calls(), "Expected bootstrap to invoke fake uv")
            self.assert_warning_logged(res_b, "uv exit 0 after ancestor symlink swap")
            self.assertFalse(exec_marker.exists(), "Swapped outside interpreter must never be executed")
            self.assertTrue(
                precious_b.is_file(),
                f"Cleanup followed swapped ancestor symlink and deleted {precious_b} outside $HOME",
            )
            self.assertEqual(precious_b.read_text(encoding="utf-8"), "do-not-delete\n")
            fallback_b = self.assert_hook_python_not_dangling(home_b)
            self.assertTrue(os.path.samefile(fallback_b, sys.executable))

    def test_fallback_refuses_and_does_not_execute_hook_python_through_unsafe_pin_path(self) -> None:
        # Case A: HOOK_PYTHON points through a symlinked ~/.local/share/loomatic/python.
        with self.subTest("symlinked-install-dir"):
            home_a = self.base / "home-fallback-symlink-dir"
            home_a.mkdir()
            outside_a = self.base / "outside-fallback-dir"
            marker_a = self.base / "fallback-symlink-dir.marker"
            self._write_fake_python(
                outside_a / f"cpython-{self.pin}-moved" / "bin" / f"python{self.pin}",
                preamble=f"    open({str(marker_a)!r}, 'w', encoding='utf-8').write('executed')\n",
            )
            py_dir_a = home_a / LOOMATIC_PYTHON_DIR
            py_dir_a.parent.mkdir(parents=True, exist_ok=True)
            py_dir_a.symlink_to(outside_a)
            hook_a = home_a / HOOK_PYTHON
            hook_a.parent.mkdir(parents=True, exist_ok=True)
            hook_a.symlink_to(py_dir_a / f"cpython-{self.pin}-moved" / "bin" / f"python{self.pin}")
            self.clear_uv_log()

            res_a = self.run_bootstrap_install(home=home_a, components=FIXTURE_COMPONENT, with_uv=True)
            self.assertEqual(res_a.returncode, 0, res_a.stderr + res_a.stdout[-2000:])
            self.assertEqual(self.read_uv_calls(), [], "uv must not run when install dir is a symlink")
            self.assert_warning_logged(res_a, "HOOK_PYTHON through symlinked install dir")
            self.assertFalse(
                marker_a.exists(),
                "Fallback must not execute HOOK_PYTHON when reached through a symlinked install dir",
            )
            fixed_a = self.assert_hook_python_not_dangling(home_a)
            self.assertFalse(
                Path(os.readlink(fixed_a)).is_relative_to(py_dir_a),
                f"Fallback kept HOOK_PYTHON pointing through symlinked install dir: {os.readlink(fixed_a)}",
            )
            self.assertTrue(os.path.samefile(fixed_a, sys.executable))

        # Case B: HOOK_PYTHON points through a symlinked ancestor (~/.local/share/loomatic).
        with self.subTest("symlinked-ancestor"):
            home_b = self.base / "home-fallback-symlink-ancestor"
            home_b.mkdir()
            outside_b = self.base / "outside-fallback-ancestor"
            marker_b = self.base / "fallback-symlink-ancestor.marker"
            self._write_fake_python(
                outside_b / "python" / f"cpython-{self.pin}-moved" / "bin" / f"python{self.pin}",
                preamble=f"    open({str(marker_b)!r}, 'w', encoding='utf-8').write('executed')\n",
            )
            (home_b / ".local/share").mkdir(parents=True, exist_ok=True)
            (home_b / ".local/share/loomatic").symlink_to(outside_b)
            py_dir_b = home_b / LOOMATIC_PYTHON_DIR
            hook_b = home_b / HOOK_PYTHON
            hook_b.parent.mkdir(parents=True, exist_ok=True)
            hook_b.symlink_to(py_dir_b / f"cpython-{self.pin}-moved" / "bin" / f"python{self.pin}")
            self.clear_uv_log()

            res_b = self.run_bootstrap_install(home=home_b, components=FIXTURE_COMPONENT, with_uv=True)
            self.assertEqual(res_b.returncode, 0, res_b.stderr + res_b.stdout[-2000:])
            self.assertEqual(self.read_uv_calls(), [], "uv must not run when ancestor is a symlink")
            self.assert_warning_logged(res_b, "HOOK_PYTHON through symlinked ancestor")
            self.assertFalse(
                marker_b.exists(),
                "Fallback must not execute HOOK_PYTHON when reached through a symlinked ancestor",
            )
            fixed_b = self.assert_hook_python_not_dangling(home_b)
            self.assertFalse(
                Path(os.readlink(fixed_b)).is_relative_to(py_dir_b),
                f"Fallback kept HOOK_PYTHON pointing through symlinked ancestor: {os.readlink(fixed_b)}",
            )
            self.assertTrue(os.path.samefile(fixed_b, sys.executable))

        # Case C: HOOK_PYTHON points through an escaping candidate directory symlink inside install_dir.
        with self.subTest("escaping-candidate-dir-symlink"):
            home_c = self.base / "home-fallback-escape-cand"
            py_dir_c = home_c / LOOMATIC_PYTHON_DIR
            py_dir_c.mkdir(parents=True)
            outside_c = self.base / "outside-fallback-escape-cand"
            marker_c = self.base / "fallback-escape-cand.marker"
            self._write_fake_python(
                outside_c / "bin" / f"python{self.pin}",
                preamble=f"    open({str(marker_c)!r}, 'w', encoding='utf-8').write('executed')\n",
            )
            esc_entry = py_dir_c / f"cpython-{self.pin}-escape"
            esc_entry.symlink_to(outside_c)
            hook_c = home_c / HOOK_PYTHON
            hook_c.parent.mkdir(parents=True, exist_ok=True)
            hook_c.symlink_to(esc_entry / "bin" / f"python{self.pin}")
            self.clear_uv_log()

            res_c = self.run_bootstrap_install(home=home_c, components=FIXTURE_COMPONENT, uv_install_fail=True)
            self.assertEqual(res_c.returncode, 0, res_c.stderr + res_c.stdout[-2000:])
            self.assert_warning_logged(res_c, "HOOK_PYTHON through escaping candidate dir symlink")
            self.assertFalse(
                marker_c.exists(),
                "Fallback must not execute HOOK_PYTHON pointing through an escaping candidate symlink",
            )
            fixed_c = self.assert_hook_python_not_dangling(home_c)
            self.assertFalse(
                Path(os.readlink(fixed_c)).is_relative_to(py_dir_c),
                f"Fallback kept HOOK_PYTHON pointing through escaping candidate symlink: {os.readlink(fixed_c)}",
            )
            self.assertTrue(os.path.samefile(fixed_c, sys.executable))

        # Case D: HOOK_PYTHON points to an escaping binary symlink inside a real candidate directory (downloads=never).
        with self.subTest("escaping-candidate-binary-symlink"):
            home_d = self.base / "home-fallback-escape-bin"
            py_dir_d = home_d / LOOMATIC_PYTHON_DIR
            real_bin_dir = py_dir_d / f"cpython-{self.pin}-real" / "bin"
            real_bin_dir.mkdir(parents=True)
            outside_d = self.base / "outside-fallback-escape-bin"
            marker_d = self.base / "fallback-escape-bin.marker"
            outside_py = self._write_fake_python(
                outside_d / f"python{self.pin}",
                preamble=f"    open({str(marker_d)!r}, 'w', encoding='utf-8').write('executed')\n",
            )
            esc_bin = real_bin_dir / f"python{self.pin}"
            esc_bin.symlink_to(outside_py)
            hook_d = home_d / HOOK_PYTHON
            hook_d.parent.mkdir(parents=True, exist_ok=True)
            hook_d.symlink_to(esc_bin)
            self.clear_uv_log()

            res_d = self.run_bootstrap_install(
                home=home_d,
                components=FIXTURE_COMPONENT,
                extra_env={"UV_PYTHON_DOWNLOADS": "never"},
            )
            self.assertEqual(res_d.returncode, 0, res_d.stderr + res_d.stdout[-2000:])
            self.assertEqual(self.read_uv_calls(), [], "UV_PYTHON_DOWNLOADS=never must not invoke uv")
            self.assertFalse(
                marker_d.exists(),
                "Fallback must not execute HOOK_PYTHON when candidate binary symlinks outside install_dir",
            )
            fixed_d = self.assert_hook_python_not_dangling(home_d)
            self.assertFalse(
                Path(os.readlink(fixed_d)).is_relative_to(py_dir_d),
                f"Fallback kept HOOK_PYTHON pointing through escaping binary symlink: {os.readlink(fixed_d)}",
            )
            self.assertTrue(os.path.samefile(fixed_d, sys.executable))

    def test_pin_path_refused_normalizes_dotdot_and_checks_resolved_home_spelling(self) -> None:
        """Issue #119: pin_path_refused() normalizes the target (os.path.normpath) and also checks it against
        home.resolve() / PINNED_PYTHON_DIR, so a `..` segment or another spelling of the home cannot bypass the
        containment check."""
        # Case A: `..` segment reaching a symlinked install_dir.
        with self.subTest("dotdot-symlinked-install-dir"):
            home_a = self.base / "home-pin-refused-dotdot-dir"
            (home_a / ".local/share/other").mkdir(parents=True)
            outside_a = self.base / "outside-pin-refused-dotdot-dir"
            marker_a = self.base / "pin-refused-dotdot-dir.marker"
            self._write_fake_python(
                outside_a / f"cpython-{self.pin}-moved" / "bin" / f"python{self.pin}",
                preamble=f"    open({str(marker_a)!r}, 'w', encoding='utf-8').write('executed')\n",
            )
            py_dir_a = home_a / LOOMATIC_PYTHON_DIR
            py_dir_a.parent.mkdir(parents=True, exist_ok=True)
            py_dir_a.symlink_to(outside_a)
            dotdot_a = Path(f"{home_a}/.local/share/other/../loomatic/python/cpython-{self.pin}-moved/bin/python{self.pin}")

            app_a = BootstrapApp(repo_root=REPO, home=home_a, manifest={}, dry_run=False)
            self.assertTrue(
                app_a.pin_path_refused(dotdot_a),
                f"pin_path_refused() failed to normalize `..` segment for symlinked install_dir: {dotdot_a}",
            )

            hook_a = home_a / HOOK_PYTHON
            hook_a.parent.mkdir(parents=True, exist_ok=True)
            hook_a.symlink_to(dotdot_a)
            self.clear_uv_log()
            res_a = self.run_bootstrap_install(home=home_a, components=FIXTURE_COMPONENT, with_uv=True)
            self.assertEqual(res_a.returncode, 0, res_a.stderr + res_a.stdout[-2000:])
            self.assertEqual(self.read_uv_calls(), [], "uv must not run when install dir is a symlink")
            self.assert_warning_logged(res_a, "dotdot HOOK_PYTHON through symlinked install dir")
            self.assertFalse(
                marker_a.exists(),
                "Fallback must not execute HOOK_PYTHON reached via `..` through symlinked install dir",
            )
            fixed_a = self.assert_hook_python_not_dangling(home_a)
            self.assertTrue(os.path.samefile(fixed_a, sys.executable))

        # Case B: `..` segment reaching an escaping candidate symlink inside a real install_dir.
        with self.subTest("dotdot-escaping-candidate-symlink"):
            home_b = self.base / "home-pin-refused-dotdot-cand"
            py_dir_b = home_b / LOOMATIC_PYTHON_DIR
            py_dir_b.mkdir(parents=True)
            (home_b / "other").mkdir()
            outside_b = self.base / "outside-pin-refused-dotdot-cand"
            marker_b = self.base / "pin-refused-dotdot-cand.marker"
            self._write_fake_python(
                outside_b / "bin" / f"python{self.pin}",
                preamble=f"    open({str(marker_b)!r}, 'w', encoding='utf-8').write('executed')\n",
            )
            (py_dir_b / f"cpython-{self.pin}-escape").symlink_to(outside_b)
            dotdot_b = Path(f"{home_b}/other/../{LOOMATIC_PYTHON_DIR}/cpython-{self.pin}-escape/bin/python{self.pin}")

            app_b = BootstrapApp(repo_root=REPO, home=home_b, manifest={}, dry_run=False)
            self.assertTrue(
                app_b.pin_path_refused(dotdot_b),
                f"pin_path_refused() failed to normalize `..` segment for escaping candidate: {dotdot_b}",
            )

            hook_b = home_b / HOOK_PYTHON
            hook_b.parent.mkdir(parents=True, exist_ok=True)
            hook_b.symlink_to(dotdot_b)
            self.clear_uv_log()
            res_b = self.run_bootstrap_install(
                home=home_b,
                components=FIXTURE_COMPONENT,
                extra_env={"UV_PYTHON_DOWNLOADS": "never"},
            )
            self.assertEqual(res_b.returncode, 0, res_b.stderr + res_b.stdout[-2000:])
            self.assertEqual(self.read_uv_calls(), [], "UV_PYTHON_DOWNLOADS=never must not invoke uv")
            self.assertFalse(
                marker_b.exists(),
                "Fallback must not execute HOOK_PYTHON reached via `..` through escaping candidate symlink",
            )
            fixed_b = self.assert_hook_python_not_dangling(home_b)
            self.assertTrue(os.path.samefile(fixed_b, sys.executable))

        # Case C: another spelling of the home (symlinked home alias, target spelled via home.resolve())
        # reaching a symlinked install_dir.
        with self.subTest("resolved-home-spelling-symlinked-install-dir"):
            real_home_c = self.base / "home-pin-refused-real-dir"
            (real_home_c / ".local/share/loomatic").mkdir(parents=True)
            alias_home_c = self.base / "home-pin-refused-alias-dir"
            alias_home_c.symlink_to(real_home_c)
            outside_c = self.base / "outside-pin-refused-alias-dir"
            marker_c = self.base / "pin-refused-alias-dir.marker"
            self._write_fake_python(
                outside_c / f"cpython-{self.pin}-moved" / "bin" / f"python{self.pin}",
                preamble=f"    open({str(marker_c)!r}, 'w', encoding='utf-8').write('executed')\n",
            )
            (real_home_c / LOOMATIC_PYTHON_DIR).symlink_to(outside_c)
            resolved_target_c = real_home_c / LOOMATIC_PYTHON_DIR / f"cpython-{self.pin}-moved" / "bin" / f"python{self.pin}"

            app_c = BootstrapApp(repo_root=REPO, home=alias_home_c, manifest={}, dry_run=False)
            self.assertTrue(
                app_c.pin_path_refused(resolved_target_c),
                f"pin_path_refused() missed target under home.resolve() / PINNED_PYTHON_DIR: {resolved_target_c}",
            )

            hook_c = alias_home_c / HOOK_PYTHON
            hook_c.parent.mkdir(parents=True, exist_ok=True)
            hook_c.symlink_to(resolved_target_c)
            self.clear_uv_log()
            res_c = self.run_bootstrap_install(home=alias_home_c, components=FIXTURE_COMPONENT, with_uv=True)
            self.assertEqual(res_c.returncode, 0, res_c.stderr + res_c.stdout[-2000:])
            self.assertEqual(self.read_uv_calls(), [], "uv must not run when install dir is a symlink")
            self.assert_warning_logged(res_c, "resolved-home HOOK_PYTHON through symlinked install dir")
            self.assertFalse(
                marker_c.exists(),
                "Fallback must not execute HOOK_PYTHON spelled via home.resolve() through symlinked install dir",
            )
            fixed_c = self.assert_hook_python_not_dangling(alias_home_c)
            self.assertTrue(os.path.samefile(fixed_c, sys.executable))

        # Case D: resolved home spelling combined with `..` reaching an escaping candidate symlink.
        with self.subTest("resolved-home-spelling-with-dotdot-escaping-candidate"):
            real_home_d = self.base / "home-pin-refused-real-cand"
            (real_home_d / LOOMATIC_PYTHON_DIR).mkdir(parents=True)
            (real_home_d / "other").mkdir()
            alias_home_d = self.base / "home-pin-refused-alias-cand"
            alias_home_d.symlink_to(real_home_d)
            outside_d = self.base / "outside-pin-refused-alias-cand"
            marker_d = self.base / "pin-refused-alias-cand.marker"
            self._write_fake_python(
                outside_d / "bin" / f"python{self.pin}",
                preamble=f"    open({str(marker_d)!r}, 'w', encoding='utf-8').write('executed')\n",
            )
            (real_home_d / LOOMATIC_PYTHON_DIR / f"cpython-{self.pin}-escape").symlink_to(outside_d)
            resolved_dotdot_d = Path(
                f"{real_home_d}/other/../{LOOMATIC_PYTHON_DIR}/cpython-{self.pin}-escape/bin/python{self.pin}"
            )

            app_d = BootstrapApp(repo_root=REPO, home=alias_home_d, manifest={}, dry_run=False)
            self.assertTrue(
                app_d.pin_path_refused(resolved_dotdot_d),
                f"pin_path_refused() missed resolved-home + `..` escaping candidate: {resolved_dotdot_d}",
            )

            hook_d = alias_home_d / HOOK_PYTHON
            hook_d.parent.mkdir(parents=True, exist_ok=True)
            hook_d.symlink_to(resolved_dotdot_d)
            self.clear_uv_log()
            res_d = self.run_bootstrap_install(
                home=alias_home_d,
                components=FIXTURE_COMPONENT,
                extra_env={"UV_PYTHON_DOWNLOADS": "never"},
            )
            self.assertEqual(res_d.returncode, 0, res_d.stderr + res_d.stdout[-2000:])
            self.assertEqual(self.read_uv_calls(), [], "UV_PYTHON_DOWNLOADS=never must not invoke uv")
            self.assertFalse(
                marker_d.exists(),
                "Fallback must not execute HOOK_PYTHON spelled via home.resolve() + `..` through escaping candidate",
            )
            fixed_d = self.assert_hook_python_not_dangling(alias_home_d)
            self.assertTrue(os.path.samefile(fixed_d, sys.executable))

        # Case E: safe controls — valid target inside real install_dir (any spelling) and target outside pin dir
        # are not falsely refused.
        with self.subTest("safe-controls-not-falsely-refused"):
            real_py = real_home_d / LOOMATIC_PYTHON_DIR / f"cpython-{self.pin}-ok" / "bin" / f"python{self.pin}"
            self._write_fake_python(real_py)
            external_py = self.base / "external-system-python"
            self._write_fake_python(external_py)

            self.assertFalse(
                app_d.pin_path_refused(alias_home_d / LOOMATIC_PYTHON_DIR / f"cpython-{self.pin}-ok" / "bin" / f"python{self.pin}"),
                "legitimate target spelled via alias home should not be refused",
            )
            self.assertFalse(
                app_d.pin_path_refused(real_py),
                "legitimate target spelled via resolved home should not be refused",
            )
            self.assertFalse(
                app_d.pin_path_refused(
                    Path(f"{real_home_d}/other/../{LOOMATIC_PYTHON_DIR}/cpython-{self.pin}-ok/bin/python{self.pin}")
                ),
                "legitimate target normalized into safe install_dir should not be refused",
            )
            self.assertFalse(app_d.pin_path_refused(external_py), "target outside PINNED_PYTHON_DIR should not be refused")
            self.assertFalse(
                app_c.pin_path_refused(external_py),
                "target outside PINNED_PYTHON_DIR should not be refused even when install_dir is a symlink",
            )

    def test_pin_path_refused_blocks_dotdot_escaping_through_links(self) -> None:
        """PR #123 review finding #1 (issue #119): lexical os.path.normpath() must not collapse `..` segments
        after a symlinked PINNED_PYTHON_DIR, symlinked ancestor, or escaping candidate symlink to bypass
        pin_path_refused() and execute an outside wrapper during fallback."""
        # Case A (review Scenario A): trailing `..` after symlinked PINNED_PYTHON_DIR.
        with self.subTest("trailing-dotdot-through-symlinked-install-dir"):
            home_a = self.base / "home-dotdot-after-link-dir"
            outside_a = self.base / "outside-dotdot-after-link-dir"
            (outside_a / "a").mkdir(parents=True)
            marker_a = self.base / "dotdot-after-link-dir.marker"
            self._write_fake_python(
                outside_a / "wrapper",
                preamble=f"    open({str(marker_a)!r}, 'w', encoding='utf-8').write('executed')\n",
            )
            py_dir_a = home_a / LOOMATIC_PYTHON_DIR
            py_dir_a.parent.mkdir(parents=True, exist_ok=True)
            py_dir_a.symlink_to(outside_a / "a")
            target_a = Path(f"{home_a}/{LOOMATIC_PYTHON_DIR}/../wrapper")
            self.assertTrue(os.path.isfile(target_a) and os.access(target_a, os.X_OK))

            app_a = BootstrapApp(repo_root=REPO, home=home_a, manifest={}, dry_run=False)
            self.assertTrue(
                app_a.pin_path_refused(target_a),
                f"pin_path_refused() failed to refuse trailing `..` through symlinked install_dir: {target_a}",
            )

            hook_a = home_a / HOOK_PYTHON
            hook_a.parent.mkdir(parents=True, exist_ok=True)
            hook_a.symlink_to(target_a)
            self.clear_uv_log()
            res_a = self.run_bootstrap_install(home=home_a, components=FIXTURE_COMPONENT, with_uv=True)
            self.assertEqual(res_a.returncode, 0, res_a.stderr + res_a.stdout[-2000:])
            self.assertEqual(self.read_uv_calls(), [], "uv must not run when install dir is a symlink")
            self.assert_warning_logged(res_a, "trailing-dotdot HOOK_PYTHON through symlinked install dir")
            self.assertFalse(
                marker_a.exists(),
                "Fallback must not execute HOOK_PYTHON escaping symlinked install dir via `..`",
            )
            fixed_a = self.assert_hook_python_not_dangling(home_a)
            self.assertNotEqual(os.readlink(fixed_a), str(target_a))
            self.assertTrue(os.path.samefile(fixed_a, sys.executable))

        # Case B (review Scenario B): trailing `..` after escaping candidate symlink inside real PINNED_PYTHON_DIR.
        with self.subTest("trailing-dotdot-through-escaping-candidate-symlink"):
            home_b = self.base / "home-dotdot-after-link-cand"
            py_dir_b = home_b / LOOMATIC_PYTHON_DIR
            py_dir_b.mkdir(parents=True)
            outside_b = self.base / "outside-dotdot-after-link-cand"
            (outside_b / "a" / "b").mkdir(parents=True)
            marker_b = self.base / "dotdot-after-link-cand.marker"
            self._write_fake_python(
                outside_b / "wrapper",
                preamble=f"    open({str(marker_b)!r}, 'w', encoding='utf-8').write('executed')\n",
            )
            (py_dir_b / f"cpython-{self.pin}-esc").symlink_to(outside_b / "a" / "b")
            target_b = Path(f"{home_b}/{LOOMATIC_PYTHON_DIR}/cpython-{self.pin}-esc/../../wrapper")
            self.assertTrue(os.path.isfile(target_b) and os.access(target_b, os.X_OK))

            app_b = BootstrapApp(repo_root=REPO, home=home_b, manifest={}, dry_run=False)
            self.assertTrue(
                app_b.pin_path_refused(target_b),
                f"pin_path_refused() failed to refuse trailing `..` through escaping candidate symlink: {target_b}",
            )

            hook_b = home_b / HOOK_PYTHON
            hook_b.parent.mkdir(parents=True, exist_ok=True)
            hook_b.symlink_to(target_b)
            self.clear_uv_log()
            res_b = self.run_bootstrap_install(
                home=home_b,
                components=FIXTURE_COMPONENT,
                extra_env={"UV_PYTHON_DOWNLOADS": "never"},
            )
            self.assertEqual(res_b.returncode, 0, res_b.stderr + res_b.stdout[-2000:])
            self.assertEqual(self.read_uv_calls(), [], "UV_PYTHON_DOWNLOADS=never must not invoke uv")
            self.assertFalse(
                marker_b.exists(),
                "Fallback must not execute HOOK_PYTHON escaping candidate symlink via `..`",
            )
            fixed_b = self.assert_hook_python_not_dangling(home_b)
            self.assertNotEqual(os.readlink(fixed_b), str(target_b))
            self.assertTrue(os.path.samefile(fixed_b, sys.executable))

        # Case C: trailing `..` through a symlinked ancestor of PINNED_PYTHON_DIR.
        with self.subTest("trailing-dotdot-through-symlinked-ancestor-dir"):
            home_c = self.base / "home-dotdot-after-link-anc"
            outside_c = self.base / "outside-dotdot-after-link-anc"
            (outside_c / "a" / "python").mkdir(parents=True)
            marker_c = self.base / "dotdot-after-link-anc.marker"
            self._write_fake_python(
                outside_c / "a" / "wrapper",
                preamble=f"    open({str(marker_c)!r}, 'w', encoding='utf-8').write('executed')\n",
            )
            loomatic_dir_c = home_c / ".local/share/loomatic"
            loomatic_dir_c.parent.mkdir(parents=True, exist_ok=True)
            loomatic_dir_c.symlink_to(outside_c / "a")
            target_c = Path(f"{home_c}/{LOOMATIC_PYTHON_DIR}/../wrapper")
            self.assertTrue(os.path.isfile(target_c) and os.access(target_c, os.X_OK))

            app_c = BootstrapApp(repo_root=REPO, home=home_c, manifest={}, dry_run=False)
            self.assertTrue(
                app_c.pin_path_refused(target_c),
                f"pin_path_refused() failed to refuse trailing `..` through symlinked ancestor: {target_c}",
            )

            hook_c = home_c / HOOK_PYTHON
            hook_c.parent.mkdir(parents=True, exist_ok=True)
            hook_c.symlink_to(target_c)
            self.clear_uv_log()
            res_c = self.run_bootstrap_install(home=home_c, components=FIXTURE_COMPONENT, with_uv=True)
            self.assertEqual(res_c.returncode, 0, res_c.stderr + res_c.stdout[-2000:])
            self.assertEqual(self.read_uv_calls(), [], "uv must not run when install dir ancestor is a symlink")
            self.assert_warning_logged(res_c, "trailing-dotdot HOOK_PYTHON through symlinked ancestor dir")
            self.assertFalse(
                marker_c.exists(),
                "Fallback must not execute HOOK_PYTHON escaping symlinked ancestor via `..`",
            )
            fixed_c = self.assert_hook_python_not_dangling(home_c)
            self.assertNotEqual(os.readlink(fixed_c), str(target_c))
            self.assertTrue(os.path.samefile(fixed_c, sys.executable))

        # Case D (review Scenario D): combined leading `..` AND trailing `..` (direct, resolved home alias,
        # and escaping candidate symlink).
        with self.subTest("leading-and-trailing-dotdot-through-links"):
            real_home_d = self.base / "home-dotdot-both-real"
            (real_home_d / "other").mkdir(parents=True)
            (real_home_d / ".local/share/loomatic").mkdir(parents=True)
            alias_home_d = self.base / "home-dotdot-both-alias"
            alias_home_d.symlink_to(real_home_d)
            outside_d = self.base / "outside-dotdot-both"
            (outside_d / "a").mkdir(parents=True)
            marker_d = self.base / "dotdot-both.marker"
            self._write_fake_python(
                outside_d / "wrapper",
                preamble=f"    open({str(marker_d)!r}, 'w', encoding='utf-8').write('executed')\n",
            )
            (real_home_d / LOOMATIC_PYTHON_DIR).symlink_to(outside_d / "a")
            target_d = Path(f"{real_home_d}/other/../{LOOMATIC_PYTHON_DIR}/../wrapper")
            self.assertTrue(os.path.isfile(target_d) and os.access(target_d, os.X_OK))

            app_direct_d = BootstrapApp(repo_root=REPO, home=real_home_d, manifest={}, dry_run=False)
            app_alias_d = BootstrapApp(repo_root=REPO, home=alias_home_d, manifest={}, dry_run=False)
            self.assertTrue(
                app_direct_d.pin_path_refused(target_d),
                f"pin_path_refused() missed combined leading+trailing `..` (direct home): {target_d}",
            )
            self.assertTrue(
                app_alias_d.pin_path_refused(target_d),
                f"pin_path_refused() missed combined leading+trailing `..` (resolved home alias): {target_d}",
            )

            home_d_cand = self.base / "home-dotdot-both-cand"
            (home_d_cand / "other").mkdir(parents=True)
            py_dir_d_cand = home_d_cand / LOOMATIC_PYTHON_DIR
            py_dir_d_cand.mkdir(parents=True)
            (outside_d / "a" / "b").mkdir(parents=True, exist_ok=True)
            (py_dir_d_cand / f"cpython-{self.pin}-esc").symlink_to(outside_d / "a" / "b")
            target_d_cand = Path(
                f"{home_d_cand}/other/../{LOOMATIC_PYTHON_DIR}/cpython-{self.pin}-esc/../../wrapper"
            )
            self.assertTrue(os.path.isfile(target_d_cand) and os.access(target_d_cand, os.X_OK))
            app_d_cand = BootstrapApp(repo_root=REPO, home=home_d_cand, manifest={}, dry_run=False)
            self.assertTrue(
                app_d_cand.pin_path_refused(target_d_cand),
                f"pin_path_refused() missed combined leading+trailing `..` through escaping candidate: {target_d_cand}",
            )

            hook_d = alias_home_d / HOOK_PYTHON
            hook_d.parent.mkdir(parents=True, exist_ok=True)
            hook_d.symlink_to(target_d)
            self.clear_uv_log()
            res_d = self.run_bootstrap_install(home=alias_home_d, components=FIXTURE_COMPONENT, with_uv=True)
            self.assertEqual(res_d.returncode, 0, res_d.stderr + res_d.stdout[-2000:])
            self.assertEqual(self.read_uv_calls(), [], "uv must not run when install dir is a symlink")
            self.assert_warning_logged(res_d, "leading+trailing-dotdot HOOK_PYTHON through symlinked install dir")
            self.assertFalse(
                marker_d.exists(),
                "Fallback must not execute HOOK_PYTHON with leading+trailing `..` through symlinked install dir",
            )
            fixed_d = self.assert_hook_python_not_dangling(alias_home_d)
            self.assertNotEqual(os.readlink(fixed_d), str(target_d))
            self.assertTrue(os.path.samefile(fixed_d, sys.executable))

        # Case E: safe controls — uv's internal minor->patch candidate link, internal `..` staying inside a real
        # install_dir, and an external interpreter with `..` outside install_dir are not falsely refused.
        with self.subTest("safe-controls-internal-dotdot-and-uv-candidate-link"):
            home_e = self.base / "home-dotdot-safe"
            py_dir_e = home_e / LOOMATIC_PYTHON_DIR
            real_cand = py_dir_e / f"cpython-{self.pin}.10-real"
            (real_cand / "lib").mkdir(parents=True)
            real_py = real_cand / "bin" / f"python{self.pin}"
            self._write_fake_python(real_py)
            uv_alias = py_dir_e / f"cpython-{self.pin}-alias"
            uv_alias.symlink_to(real_cand)
            (self.base / "safe-other").mkdir(exist_ok=True)
            ext_py = self.base / "safe-external-python"
            self._write_fake_python(ext_py)

            app_e = BootstrapApp(repo_root=REPO, home=home_e, manifest={}, dry_run=False)
            self.assertFalse(
                app_e.pin_path_refused(uv_alias / "bin" / f"python{self.pin}"),
                "uv's internal minor->patch candidate symlink inside real install_dir should not be refused",
            )
            self.assertFalse(
                app_e.pin_path_refused(Path(f"{real_cand}/lib/../bin/python{self.pin}")),
                "internal `..` staying inside real install_dir should not be refused",
            )
            self.assertFalse(
                app_e.pin_path_refused(Path(f"{self.base}/safe-other/../safe-external-python")),
                "external interpreter with `..` never entering PINNED_PYTHON_DIR should not be refused",
            )

    def test_pin_path_refused_treats_posix_double_slash_like_single_slash(self) -> None:
        """PR #123 review finding #2 (issue #119): a target starting with POSIX `//` (same file for the kernel)
        must be refused like its single-slash spelling and never executed during fallback."""
        # Case A (review Scenario C): `//` spelling through symlinked PINNED_PYTHON_DIR.
        with self.subTest("double-slash-symlinked-install-dir"):
            home_a = self.base / "home-dblslash-dir"
            outside_a = self.base / "outside-dblslash-dir"
            marker_a = self.base / "dblslash-dir.marker"
            self._write_fake_python(
                outside_a / f"cpython-{self.pin}-moved" / "bin" / f"python{self.pin}",
                preamble=f"    open({str(marker_a)!r}, 'w', encoding='utf-8').write('executed')\n",
            )
            py_dir_a = home_a / LOOMATIC_PYTHON_DIR
            py_dir_a.parent.mkdir(parents=True, exist_ok=True)
            py_dir_a.symlink_to(outside_a)
            single_a = py_dir_a / f"cpython-{self.pin}-moved" / "bin" / f"python{self.pin}"
            double_a = Path("//" + str(single_a).lstrip("/"))
            self.assertEqual(double_a.parts[0], "//")
            self.assertTrue(os.path.isfile(double_a) and os.access(double_a, os.X_OK))

            app_a = BootstrapApp(repo_root=REPO, home=home_a, manifest={}, dry_run=False)
            self.assertTrue(
                app_a.pin_path_refused(double_a),
                f"pin_path_refused() failed to refuse POSIX `//` target through symlinked install_dir: {double_a}",
            )

            hook_a = home_a / HOOK_PYTHON
            hook_a.parent.mkdir(parents=True, exist_ok=True)
            hook_a.symlink_to(double_a)
            self.clear_uv_log()
            res_a = self.run_bootstrap_install(home=home_a, components=FIXTURE_COMPONENT, with_uv=True)
            self.assertEqual(res_a.returncode, 0, res_a.stderr + res_a.stdout[-2000:])
            self.assertEqual(self.read_uv_calls(), [], "uv must not run when install dir is a symlink")
            self.assert_warning_logged(res_a, "double-slash HOOK_PYTHON through symlinked install dir")
            self.assertFalse(
                marker_a.exists(),
                "Fallback must not execute `//` HOOK_PYTHON through symlinked install dir",
            )
            fixed_a = self.assert_hook_python_not_dangling(home_a)
            self.assertNotEqual(os.readlink(fixed_a), str(double_a))
            self.assertTrue(os.path.samefile(fixed_a, sys.executable))

        # Case B: `//` spelling through an escaping candidate symlink inside real PINNED_PYTHON_DIR.
        with self.subTest("double-slash-escaping-candidate-symlink"):
            home_b = self.base / "home-dblslash-cand"
            py_dir_b = home_b / LOOMATIC_PYTHON_DIR
            py_dir_b.mkdir(parents=True)
            outside_b = self.base / "outside-dblslash-cand"
            marker_b = self.base / "dblslash-cand.marker"
            self._write_fake_python(
                outside_b / "bin" / f"python{self.pin}",
                preamble=f"    open({str(marker_b)!r}, 'w', encoding='utf-8').write('executed')\n",
            )
            (py_dir_b / f"cpython-{self.pin}-esc").symlink_to(outside_b)
            single_b = py_dir_b / f"cpython-{self.pin}-esc" / "bin" / f"python{self.pin}"
            double_b = Path("//" + str(single_b).lstrip("/"))
            self.assertEqual(double_b.parts[0], "//")
            self.assertTrue(os.path.isfile(double_b) and os.access(double_b, os.X_OK))

            app_b = BootstrapApp(repo_root=REPO, home=home_b, manifest={}, dry_run=False)
            self.assertTrue(
                app_b.pin_path_refused(double_b),
                f"pin_path_refused() failed to refuse POSIX `//` escaping candidate symlink: {double_b}",
            )

            hook_b = home_b / HOOK_PYTHON
            hook_b.parent.mkdir(parents=True, exist_ok=True)
            hook_b.symlink_to(double_b)
            self.clear_uv_log()
            res_b = self.run_bootstrap_install(
                home=home_b,
                components=FIXTURE_COMPONENT,
                extra_env={"UV_PYTHON_DOWNLOADS": "never"},
            )
            self.assertEqual(res_b.returncode, 0, res_b.stderr + res_b.stdout[-2000:])
            self.assertEqual(self.read_uv_calls(), [], "UV_PYTHON_DOWNLOADS=never must not invoke uv")
            self.assertFalse(
                marker_b.exists(),
                "Fallback must not execute `//` HOOK_PYTHON through escaping candidate symlink",
            )
            fixed_b = self.assert_hook_python_not_dangling(home_b)
            self.assertNotEqual(os.readlink(fixed_b), str(double_b))
            self.assertTrue(os.path.samefile(fixed_b, sys.executable))

        # Case C: `//` combined with resolved home spelling and leading+trailing `..`.
        with self.subTest("double-slash-with-dotdot-and-resolved-home"):
            real_home_c = self.base / "home-dblslash-combo-real"
            (real_home_c / "other").mkdir(parents=True)
            (real_home_c / ".local/share/loomatic").mkdir(parents=True)
            alias_home_c = self.base / "home-dblslash-combo-alias"
            alias_home_c.symlink_to(real_home_c)
            outside_c = self.base / "outside-dblslash-combo"
            (outside_c / "a").mkdir(parents=True)
            marker_c = self.base / "dblslash-combo.marker"
            self._write_fake_python(
                outside_c / "wrapper",
                preamble=f"    open({str(marker_c)!r}, 'w', encoding='utf-8').write('executed')\n",
            )
            (real_home_c / LOOMATIC_PYTHON_DIR).symlink_to(outside_c / "a")
            double_c = Path("//" + f"{real_home_c}/other/../{LOOMATIC_PYTHON_DIR}/../wrapper".lstrip("/"))
            self.assertEqual(double_c.parts[0], "//")
            self.assertTrue(os.path.isfile(double_c) and os.access(double_c, os.X_OK))

            app_c = BootstrapApp(repo_root=REPO, home=alias_home_c, manifest={}, dry_run=False)
            self.assertTrue(
                app_c.pin_path_refused(double_c),
                f"pin_path_refused() failed to refuse `//` + resolved home + leading/trailing `..`: {double_c}",
            )

            hook_c = alias_home_c / HOOK_PYTHON
            hook_c.parent.mkdir(parents=True, exist_ok=True)
            hook_c.symlink_to(double_c)
            self.clear_uv_log()
            res_c = self.run_bootstrap_install(home=alias_home_c, components=FIXTURE_COMPONENT, with_uv=True)
            self.assertEqual(res_c.returncode, 0, res_c.stderr + res_c.stdout[-2000:])
            self.assertEqual(self.read_uv_calls(), [], "uv must not run when install dir is a symlink")
            self.assert_warning_logged(res_c, "double-slash + dotdot HOOK_PYTHON through symlinked install dir")
            self.assertFalse(
                marker_c.exists(),
                "Fallback must not execute `//` + dotdot HOOK_PYTHON through symlinked install dir",
            )
            fixed_c = self.assert_hook_python_not_dangling(alias_home_c)
            self.assertNotEqual(os.readlink(fixed_c), str(double_c))
            self.assertTrue(os.path.samefile(fixed_c, sys.executable))

        # Case D: safe controls — `//` targeting a legitimate interpreter inside real install_dir or outside
        # PINNED_PYTHON_DIR is handled like its single-slash spelling (not falsely refused).
        with self.subTest("double-slash-safe-controls"):
            home_d = self.base / "home-dblslash-safe"
            real_py = home_d / LOOMATIC_PYTHON_DIR / f"cpython-{self.pin}-ok" / "bin" / f"python{self.pin}"
            self._write_fake_python(real_py)
            ext_py = self.base / "dblslash-external-python"
            self._write_fake_python(ext_py)
            app_d = BootstrapApp(repo_root=REPO, home=home_d, manifest={}, dry_run=False)

            self.assertFalse(
                app_d.pin_path_refused(Path("//" + str(real_py).lstrip("/"))),
                "legitimate `//` target inside real install_dir should not be refused",
            )
            self.assertFalse(
                app_d.pin_path_refused(Path("//" + str(ext_py).lstrip("/"))),
                "external `//` target outside PINNED_PYTHON_DIR should not be refused",
            )


if __name__ == "__main__":
    unittest.main()
