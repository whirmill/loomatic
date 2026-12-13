#!/usr/bin/env python3
"""Tests for pinning the Loomatic hooks' and launchers' CPython with uv (issue #96).

Contract pinned here (hermetic: temporary homes, fake `uv` on PATH, no network):
- `.python-version` at the repository root holds one `3.<minor>` pin satisfying `pyproject.toml`
  `requires-python` and `harness_config.MIN_PYTHON`, and `.github/workflows/ci.yml` reads that pin instead of
  hardcoding a Python version in `uv python install` or `uv sync`.
- `scripts/bootstrap.py install` installs the pin with `uv` into `~/.local/share/loomatic/python` (`--no-bin`,
  never `--default`, never touching uv's global dir or `~/.local/bin`), verifies the interpreter (runs,
  `sys.version_info[:2]` equals the pin and `>= MIN_PYTHON`), and points `~/.local/lib/loomatic/python3`
  (`HOOK_PYTHON`) into `~/.local/share/loomatic/python`.
- Failure modes (no `uv` on PATH, `uv` exits non-zero, candidate fails verification) emit a warning, exit 0,
  and keep a valid pre-seeded `HOOK_PYTHON` target unchanged (or fall back to the bootstrap's own interpreter
  on first install / when a previous link was dangling), never leaving a dangling link.
- Rerunning with the pin already installed is idempotent (no reinstall call, `HOOK_PYTHON` unchanged).
- Installed Python launchers in `~/.local/bin` get `#!<home>/.local/lib/loomatic/python3` (the link path, not
  its target), while repository copies keep `#!/usr/bin/env python3` and still run from the checkout, and an
  installed `lane --help` runs directly via its shebang without consulting `python3` on PATH.
- `--dry-run` changes nothing in a fresh or seeded home.
"""
from __future__ import annotations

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
REPO = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(REPO / "scripts"))

import gate_python  # noqa: E402
from harness_config import HOOK_PYTHON, MIN_PYTHON  # noqa: E402

PIN_FILE = REPO / ".python-version"
CI_WORKFLOW = REPO / ".github/workflows/ci.yml"
PYPROJECT = REPO / "pyproject.toml"
LOOMATIC_PYTHON_DIR = ".local/share/loomatic/python"
# Fallback only while `.python-version` does not exist yet on the pre-implementation base.
DEFAULT_PIN_FALLBACK = "3.14"

# (component, repo_relative_source, installed_bin_name) for every Python (`#!/usr/bin/env python3`) launcher
# installed into `~/.local/bin` by `config/bootstrap.toml`.
PYTHON_LAUNCHERS: tuple[tuple[str, str, str], ...] = (
    ("mux", "mux/bin/lane", "lane"),
    ("mux", "mux/bin/lane-heavy", "lane-heavy"),
    ("mux", "mux/bin/mux", "mux"),
    ("mux", "mux/bin/mux-job", "mux-job"),
    ("mux", "mux/bin/mux-service", "mux-service"),
    ("mux", "mux/bin/mux-layout", "mux-layout"),
    ("herdr", "herdr/bin/herdr-layout", "herdr-layout"),
    ("herdr", "herdr/bin/herdr-service", "herdr-service"),
    ("herdr", "herdr/bin/herdr-job", "herdr-job"),
    ("herdr", "herdr/bin/via-mac-egress", "via-mac-egress"),
    ("worktrunk", "worktrunk/bin/wt-hydrate", "wt-hydrate"),
    ("git", "git/bin/git-ff-default", "git-ff-default"),
    ("discord", "discord/bin/discord", "discord"),
)
DARWIN_PYTHON_LAUNCHERS: tuple[tuple[str, str, str], ...] = (
    ("rex", "rex/bin/rex-app-settings", "rex-app-settings"),
)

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
import sys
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


def make_interpreter(target: Path, pin: str) -> None:
    target.parent.mkdir(parents=True, exist_ok=True)
    if os.path.lexists(target):
        target.unlink()
    mode = os.environ.get("FAKE_UV_MODE", "real")
    if mode == "broken":
        target.write_text("#!/bin/sh\\necho 'broken fake python' >&2\\nexit 1\\n", encoding="utf-8")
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
        if real_binary and os.path.isfile(real_binary) and os.access(real_binary, os.X_OK):
            target.symlink_to(real_binary)
        else:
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
            if os.environ.get("FAKE_UV_INSTALL_FAIL") == "1":
                print("error: fake uv python install failed", file=sys.stderr)
                return 1
            install_dir = resolve_install_dir(values)
            if install_dir is None:
                install_dir = Path(os.environ["FAKE_UV_GLOBAL_DIR"])
            pin = (positionals[0] if positionals else os.environ.get("UV_PYTHON")
                   or os.environ.get("FAKE_UV_DEFAULT_PIN", "3.14"))
            pin = pin.removeprefix("cpython-")
            target = install_dir / f"cpython-{{pin}}-test" / "bin" / f"python{{pin}}"
            make_interpreter(target, pin)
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

    def test_ci_workflow_reads_python_version_pin_instead_of_hardcoding(self) -> None:
        text = CI_WORKFLOW.read_text(encoding="utf-8")
        install_lines: list[tuple[int, str]] = []
        sync_lines: list[tuple[int, str]] = []
        for lineno, raw in enumerate(text.splitlines(), start=1):
            stripped = raw.strip()
            if stripped.startswith("#"):
                continue
            code = stripped.split("#", 1)[0]
            if re.search(r"\buv\s+python\s+install\b", code):
                install_lines.append((lineno, code))
            if re.search(r"\buv\s+sync\b", code):
                sync_lines.append((lineno, code))
        self.assertTrue(install_lines, f"Expected at least one `uv python install` step in {CI_WORKFLOW}")
        for lineno, code in install_lines:
            self.assertIsNone(
                re.search(r"\b3\.\d+(?:\.\d+)?\b", code),
                f"{CI_WORKFLOW.name}:{lineno} still hardcodes a Python version in `uv python install`: {code!r}",
            )
        for lineno, code in sync_lines:
            self.assertIsNone(
                re.search(r"(?:--python|-p)(?:=|\s+)3\.\d+(?:\.\d+)?\b", code),
                f"{CI_WORKFLOW.name}:{lineno} still hardcodes a Python version in `uv sync`: {code!r}",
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
        front = (self.fake_bin,) if with_uv else (self.empty_bin,)
        path = gate_python.system_path(*front)
        if not with_uv:
            self.assertIsNone(shutil.which("uv", path=path),
                              f"Test host unexpectedly has `uv` in system_path: {shutil.which('uv', path=path)}")
        real_pinned = find_real_python_binary(self.pin)
        env.update({
            "HOME": str(self.home),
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
        components: str = "mux",
        dry_run: bool = False,
        with_uv: bool = True,
        uv_mode: str = "real",
        uv_install_fail: bool = False,
        report_version: str | None = None,
        extra_env: dict[str, str] | None = None,
    ) -> subprocess.CompletedProcess[str]:
        cmd = [
            sys.executable,
            str(REPO / "scripts/bootstrap.py"),
            "install",
            "--yes",
            "--skip-dependency-install",
            "--home",
            str(self.home),
            "--components",
            components,
        ]
        if dry_run:
            cmd.append("--dry-run")
        env = self.install_env(
            with_uv=with_uv,
            uv_mode=uv_mode,
            uv_install_fail=uv_install_fail,
            report_version=report_version,
            extra=extra_env,
        )
        return subprocess.run(cmd, capture_output=True, text=True, env=env, timeout=180, cwd=REPO)

    def assert_warning_logged(self, result: subprocess.CompletedProcess[str], context: str) -> None:
        combined = f"{result.stdout}\n{result.stderr}"
        self.assertRegex(combined, re.compile(r"\bwarning\b", re.IGNORECASE),
                         f"Expected a WARNING for {context}; output was:\n{combined}")

    def assert_hook_python_not_dangling(self) -> Path:
        link = self.home / HOOK_PYTHON
        self.assertTrue(link.is_symlink(), f"Expected symlink at {link}")
        self.assertTrue(link.is_file() and os.access(link, os.X_OK),
                        f"HOOK_PYTHON at {link} (-> {os.readlink(link)}) is dangling or not executable")
        return link


class SuccessfulPinTests(BootstrapPinBase):
    """Happy path and rerun idempotency."""

    def test_bootstrap_pins_python_with_uv_into_loomatic_dir(self) -> None:
        result = self.run_bootstrap_install(components="mux")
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
        first = self.run_bootstrap_install(components="mux")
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
        second = self.run_bootstrap_install(components="mux", uv_install_fail=True)
        self.assertEqual(second.returncode, 0, second.stderr + second.stdout[-2000:])
        reinstall_calls = [c for c in self.read_uv_calls() if _uv_subcommand(c["argv"])[:2] == ["python", "install"]]
        self.assertEqual(reinstall_calls, [],
                         f"Rerun needlessly called `uv python install` again: {reinstall_calls!r}")
        self.assertEqual(os.readlink(link), first_target, "Rerun changed HOOK_PYTHON target")
        self.assertNotRegex(f"{second.stdout}\n{second.stderr}", re.compile(r"\bwarning\b", re.IGNORECASE),
                            f"Idempotent rerun should not warn:\n{second.stdout}\n{second.stderr}")


class FailureModeTests(BootstrapPinBase):
    """Failure modes warn, exit 0, preserve a valid previous link or fall back to bootstrap's own, never dangle."""

    def test_missing_uv_warns_and_preserves_preseeded_hook_python(self) -> None:
        preseeded = self.make_preseeded_python()
        result = self.run_bootstrap_install(components="mux", with_uv=False)
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout[-2000:])
        self.assert_warning_logged(result, "missing uv with pre-seeded HOOK_PYTHON")
        link = self.assert_hook_python_not_dangling()
        self.assertEqual(os.readlink(link), str(preseeded),
                         "Missing uv must preserve an existing valid HOOK_PYTHON link")

    def test_missing_uv_on_first_install_warns_and_falls_back_to_bootstrap_python(self) -> None:
        result = self.run_bootstrap_install(components="mux", with_uv=False)
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout[-2000:])
        self.assert_warning_logged(result, "missing uv on first install")
        link = self.assert_hook_python_not_dangling()
        self.assertTrue(os.path.samefile(link, sys.executable),
                        f"First install without uv must fall back to bootstrap Python, got {os.readlink(link)}")

    def test_missing_uv_replaces_dangling_hook_python_never_leaves_dangling(self) -> None:
        link = self.home / HOOK_PYTHON
        link.parent.mkdir(parents=True, exist_ok=True)
        link.symlink_to(self.base / "deleted-python")
        result = self.run_bootstrap_install(components="mux", with_uv=False)
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout[-2000:])
        self.assert_warning_logged(result, "missing uv with dangling HOOK_PYTHON")
        fixed = self.assert_hook_python_not_dangling()
        self.assertTrue(os.path.samefile(fixed, sys.executable),
                        f"Dangling HOOK_PYTHON must fall back to bootstrap Python, got {os.readlink(fixed)}")

    def test_uv_install_failure_warns_and_keeps_previous_or_fallback(self) -> None:
        # Case A: pre-seeded valid link is kept unchanged.
        preseeded = self.make_preseeded_python()
        result = self.run_bootstrap_install(components="mux", uv_install_fail=True)
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout[-2000:])
        self.assertTrue(self.read_uv_calls(), "Expected bootstrap to invoke `uv` before falling back")
        self.assert_warning_logged(result, "uv install failure with pre-seeded HOOK_PYTHON")
        link = self.assert_hook_python_not_dangling()
        self.assertEqual(os.readlink(link), str(preseeded),
                         "Failed `uv python install` must preserve pre-seeded HOOK_PYTHON")

        # Case B: first install falls back to bootstrap's own interpreter.
        link.unlink()
        self.clear_uv_log()
        first = self.run_bootstrap_install(components="mux", uv_install_fail=True)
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
            components="mux", uv_mode="wrong-version", report_version=wrong_minor,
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
            components="mux", uv_mode="wrong-version", report_version="3.9",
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
        res_broken = self.run_bootstrap_install(components="mux", uv_mode="broken")
        self.assertEqual(res_broken.returncode, 0, res_broken.stderr + res_broken.stdout[-2000:])
        self.assertTrue(self.read_uv_calls(), "Expected bootstrap to invoke `uv`")
        self.assert_warning_logged(res_broken, "broken candidate interpreter")
        kept = self.assert_hook_python_not_dangling()
        self.assertEqual(os.readlink(kept), str(preseeded),
                         "Broken candidate must not replace pre-seeded HOOK_PYTHON")


class LauncherShebangTests(BootstrapPinBase):
    """Installed Python launchers pin `#!<home>/.local/lib/loomatic/python3`; repo copies keep env python3."""

    def test_installed_python_launchers_use_hook_python_link_shebang_and_repo_unchanged(self) -> None:
        launchers = list(PYTHON_LAUNCHERS)
        components = ["mux", "herdr", "worktrunk", "git", "discord", "engram-memory"]
        if sys.platform == "darwin":
            launchers.extend(DARWIN_PYTHON_LAUNCHERS)
            components.append("rex")

        result = self.run_bootstrap_install(components=",".join(components))
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout[-2000:])

        link = self.assert_hook_python_not_dangling()
        expected_shebang = f"#!{link}"
        link_target_shebang = f"#!{os.readlink(link)}"

        for _, repo_rel, bin_name in launchers:
            repo_path = REPO / repo_rel
            repo_lines = repo_path.read_text(encoding="utf-8").splitlines()
            self.assertEqual(repo_lines[0], "#!/usr/bin/env python3",
                             f"Repository copy {repo_rel} must keep `#!/usr/bin/env python3`")

            installed = self.home / ".local/bin" / bin_name
            self.assertTrue(installed.is_file() and not installed.is_symlink(),
                            f"Expected installed regular file at {installed}")
            self.assertTrue(os.access(installed, os.X_OK), f"Installed launcher {installed} is not executable")
            installed_lines = installed.read_text(encoding="utf-8").splitlines()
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

        # Non-Python shell launchers must keep their shell shebangs.
        ssh_sign = self.home / ".local/bin/agent-aware-ssh-sign"
        self.assertEqual(ssh_sign.read_text(encoding="utf-8").splitlines()[0], "#!/bin/bash")
        if sys.platform == "darwin":
            rex_shim = self.home / ".local/bin/rex"
            self.assertEqual(rex_shim.read_text(encoding="utf-8").splitlines()[0], "#!/bin/sh")

        # Engram's `agent-memory` launcher runs through HOOK_PYTHON (shell wrapper referencing HOOK_PYTHON, or
        # Python launcher with `#!<HOOK_PYTHON>` shebang; never bare `#!/usr/bin/env python3`).
        agent_memory = self.home / ".local/bin/agent-memory"
        self.assertTrue(agent_memory.is_file() and os.access(agent_memory, os.X_OK))
        am_text = agent_memory.read_text(encoding="utf-8")
        am_first = am_text.splitlines()[0]
        self.assertTrue(
            am_first == expected_shebang or (am_first == "#!/bin/sh" and HOOK_PYTHON in am_text),
            f"Installed agent-memory must run on HOOK_PYTHON, got shebang {am_first!r}",
        )

        # Repository copy still runs directly from the checkout.
        repo_run = subprocess.run(
            [str(REPO / "mux/bin/lane"), "--help"],
            capture_output=True, text=True, timeout=30,
            env=self.install_env(with_uv=False),
        )
        self.assertEqual(repo_run.returncode, 0, repo_run.stderr)
        self.assertIn("usage: lane", repo_run.stdout)

    def test_installed_lane_help_runs_directly_on_pinned_python_without_path_python3(self) -> None:
        if find_real_python_binary(self.pin) is None:
            self.skipTest(f"no real Python {self.pin} binary on this host to execute `#!` shebang directly")

        install = self.run_bootstrap_install(components="mux")
        self.assertEqual(install.returncode, 0, install.stderr + install.stdout[-2000:])
        link = self.assert_hook_python_not_dangling()
        self.assertTrue(
            Path(os.readlink(link)).is_relative_to(self.loomatic_python),
            f"HOOK_PYTHON ({os.readlink(link)}) must point inside {self.loomatic_python}",
        )

        # Place a failing decoy `python3` first on PATH: direct execution of `~/.local/bin/lane` must use its
        # `#!<home>/.local/lib/loomatic/python3` shebang and never invoke PATH's `python3`.
        decoy_bin = self.base / "decoy-bin"
        decoy_bin.mkdir()
        decoy = decoy_bin / "python3"
        decoy.write_text("#!/bin/sh\necho 'decoy python3 must not run' >&2\nexit 99\n", encoding="utf-8")
        decoy.chmod(0o755)

        run_env = self.install_env(with_uv=False)
        run_env["PATH"] = gate_python.system_path(decoy_bin)
        lane_run = subprocess.run(
            [str(self.home / ".local/bin/lane"), "--help"],
            capture_output=True, text=True, timeout=30, env=run_env, cwd=self.base,
        )
        self.assertEqual(lane_run.returncode, 0, f"installed lane --help failed: {lane_run.stderr}")
        self.assertIn("usage: lane", lane_run.stdout)
        self.assertEqual(lane_run.stderr, "")


class DryRunTests(BootstrapPinBase):
    """`--dry-run` plans the pin without calling `uv python install` or mutating the home."""

    def test_dry_run_changes_nothing_in_fresh_or_seeded_home(self) -> None:
        # Fresh empty home: nothing created, no `uv python install`, planned pin logged.
        fresh = self.run_bootstrap_install(components="mux", dry_run=True)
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
        lane = self.home / ".local/bin/lane"
        lane.parent.mkdir(parents=True, exist_ok=True)
        sentinel = b"#!/usr/bin/env python3\n# sentinel unchanged by dry-run\n"
        lane.write_bytes(sentinel)
        lane.chmod(0o755)
        self.clear_uv_log()

        seeded = self.run_bootstrap_install(components="mux", dry_run=True)
        self.assertEqual(seeded.returncode, 0, seeded.stderr + seeded.stdout[-2000:])
        self.assertEqual(
            [c for c in self.read_uv_calls() if _uv_subcommand(c["argv"])[:2] == ["python", "install"]],
            [],
            f"Dry run on seeded home must not run `uv python install`: {self.read_uv_calls()!r}",
        )
        self.assertFalse(self.loomatic_python.exists(), "Dry run created ~/.local/share/loomatic/python")
        self.assertEqual(os.readlink(self.home / HOOK_PYTHON), str(preseeded),
                         "Dry run changed HOOK_PYTHON")
        self.assertEqual(lane.read_bytes(), sentinel, "Dry run changed ~/.local/bin/lane")
        seeded_out = f"{seeded.stdout}\n{seeded.stderr}"
        self.assertTrue(
            LOOMATIC_PYTHON_DIR in seeded_out
            or (re.search(r"\buv\b", seeded_out) is not None and self.pin in seeded_out),
            f"Dry run on seeded home should report the planned pinned Python install:\n{seeded_out}",
        )


if __name__ == "__main__":
    unittest.main()
