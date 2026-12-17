#!/usr/bin/env python3
"""lane, lane-heavy, mux-layout, mux-service, mux-job and mux: backend selection, env mapping, exec pass-through and the Rex slot."""
from __future__ import annotations

import json
import os
import shutil
import subprocess
import sys
import tempfile
import textwrap
import unittest
from pathlib import Path

sys.dont_write_bytecode = True  # no __pycache__ in the repository, run as a script too
import bytecode_snapshot  # noqa: E402
from fake_mux_fixtures import mux_launchers  # noqa: E402
from gate_python import system_path  # noqa: E402

ROOT = Path(__file__).resolve().parents[4]
BIN = ROOT / "tools/mux/bin"
LIB = ROOT / "tools/mux/lib"
NAMES = ("lane", "lane-heavy", "mux-layout", "mux-service", "mux-job", "mux")
HERDR = {"mux-layout": "herdr-layout", "mux-service": "herdr-service",
         "mux-job": "herdr-job"}

def mux_tree(tree: Path) -> Path:
    """A copy of the mux launchers and their lib/: tools/mux without the Herdr commands, plugins and tests (#174)."""
    (tree / "bin").mkdir(parents=True)
    for name in NAMES:
        shutil.copy2(BIN / name, tree / "bin" / name)
    shutil.copytree(LIB, tree / "lib")
    return tree


FAKE_HERDR = """#!/bin/sh
# Prints its name, arguments and the Herdr env it received, reads stdin, exits with FAKE_STATUS.
echo "tool=$(basename "$0")"
for a in "$@"; do echo "arg=$a"; done
env | grep -E '^(HERDR|MUX)_(LANE|HEAVY|SERVICE|JOB|CALL)_' | sort | sed 's/^/env=/'
if [ -n "${FAKE_STDIN:-}" ]; then echo "stdin=$(cat)"; fi
exit "${FAKE_STATUS:-0}"
"""


class MuxLaunchersTest(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = Path(tempfile.mkdtemp(prefix="mux launchers "))
        self.addCleanup(shutil.rmtree, self.tmp, True)
        self.home = self.tmp / "home"
        self.home.mkdir()
        self.herdr_bin = self.tmp / "herdr bin"
        self.herdr_bin.mkdir()
        for tool in HERDR.values():
            path = self.herdr_bin / tool
            path.write_text(FAKE_HERDR)
            path.chmod(0o755)
        self.launchers = mux_launchers(self.tmp / "launchers")

    def env(self, **extra: str) -> dict[str, str]:
        base = {"PATH": system_path(self.herdr_bin), "HOME": str(self.home)}
        return {**base, **extra}

    def run_tool(self, name: str, *args: str, bin_dir: Path | None = None, stdin: str | None = None,
                 **env: str) -> subprocess.CompletedProcess[str]:
        # The repository's interpreter (3.11+, tomllib), as the other launcher tests do; by default the repository's
        # launchers without the Herdr commands beside them (mux_launchers).
        return subprocess.run([sys.executable, str((bin_dir or self.launchers) / name), *args], env=self.env(**env), input=stdin, text=True,
                              capture_output=True, check=False)

    def backend(self, **env: str) -> dict[str, str]:
        done = self.run_tool("mux", "backend", "--json", **env)
        self.assertEqual(done.returncode, 0, done.stderr)
        return json.loads(done.stdout)

    def test_launchers_are_one_file(self) -> None:
        texts = {name: (BIN / name).read_bytes() for name in NAMES}
        self.assertEqual(len(set(texts.values())), 1)
        for name in NAMES:
            self.assertTrue(os.access(BIN / name, os.X_OK), name)

    def test_selection_order(self) -> None:
        self.assertEqual(self.backend(), {"backend": None, "reason": None,
                                          "config": str(self.home / ".config/mux/config.toml")})
        self.assertEqual(self.backend(REX_BLOCK="block:1")["backend"], "rex")
        # A Herdr pane inside a Rex terminal inherits REX_BLOCK: Herdr wins.
        self.assertEqual(self.backend(REX_BLOCK="block:1", HERDR_ENV="1")["backend"], "herdr")
        self.assertEqual(self.backend(REX_BLOCK="block:1", HERDR_ENV="1", MUX_BACKEND="rex")["reason"], "MUX_BACKEND")
        config = self.home / ".config/mux/config.toml"
        config.parent.mkdir(parents=True)
        config.write_text('backend = "rex"\n')
        self.assertEqual(self.backend(), {"backend": "rex", "reason": str(config), "config": str(config)})
        self.assertEqual(self.backend(HERDR_ENV="1")["backend"], "herdr")
        xdg = self.tmp / "xdg"
        (xdg / "mux").mkdir(parents=True)
        (xdg / "mux/config.toml").write_text('backend = "herdr"\n')
        self.assertEqual(self.backend(XDG_CONFIG_HOME=str(xdg))["reason"], str(xdg / "mux/config.toml"))
        done = self.run_tool("mux", "backend")
        self.assertEqual(done.stdout, f"rex ({config})\n")

    def test_invalid_choices_fail(self) -> None:
        done = self.run_tool("lane", "status", MUX_BACKEND="tmux")
        self.assertEqual((done.returncode, done.stdout), (2, ""))
        self.assertIn("MUX_BACKEND='tmux' is not one of rex, herdr", done.stderr)
        config = self.home / ".config/mux/config.toml"
        config.parent.mkdir(parents=True)
        for text, message in (('backend = "zellij"\n', "is not one of"), ("backend = \n", "cannot read")):
            config.write_text(text)
            done = self.run_tool("mux", "backend")
            self.assertEqual(done.returncode, 2)
            self.assertIn(message, done.stderr)
        self.assertEqual(self.run_tool("mux", "frontend").returncode, 2)
        self.assertEqual(self.run_tool("mux", "--help").returncode, 0)

    def test_backend_set_writes_this_machines_choice(self) -> None:
        config = self.home / ".config/mux/config.toml"
        done = self.run_tool("mux", "backend", "set", "herdr")
        self.assertEqual((done.returncode, done.stderr), (0, ""))
        self.assertEqual(done.stdout, f'backend = "herdr" written to {config}\n')
        self.assertEqual(config.read_text(), 'backend = "herdr"\n')
        self.assertEqual(config.stat().st_mode & 0o777, 0o644)
        self.assertEqual(self.backend(), {"backend": "herdr", "reason": str(config), "config": str(config)})
        # Other keys, tables and comments stay; the top-level line is replaced in place; the mode is kept.
        config.write_text('# mine\nfoo = 1 # kept\nbackend = "herdr"\n\n[table]\nbackend = "other"\n')
        config.chmod(0o600)
        done = self.run_tool("mux", "backend", "set", "rex")
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(config.read_text(), '# mine\nfoo = 1 # kept\nbackend = "rex"\n\n[table]\nbackend = "other"\n')
        self.assertEqual(config.stat().st_mode & 0o777, 0o600)
        # No top-level backend yet: a new line before the first table (a top-level key after it would be the table's).
        config.write_text('foo = "bar"\n[table]\nx = 1')
        self.assertEqual(self.run_tool("mux", "backend", "set", "herdr").returncode, 0)
        self.assertEqual(config.read_text(), 'foo = "bar"\nbackend = "herdr"\n[table]\nx = 1\n')
        done = self.run_tool("mux", "backend", "set", "herdr")
        self.assertEqual(done.stdout, f'backend = "herdr" already in {config}\n')
        self.assertEqual(sorted(path.name for path in config.parent.iterdir()), ["config.toml"])  # no temporary left
        # XDG_CONFIG_HOME is honoured, like the reader; inside a session the session still wins, and says so.
        xdg = self.tmp / "xdg"
        done = self.run_tool("mux", "backend", "set", "rex", XDG_CONFIG_HOME=str(xdg), HERDR_ENV="1")
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual((xdg / "mux/config.toml").read_text(), 'backend = "rex"\n')
        self.assertIn("here herdr still wins (inside a Herdr pane (HERDR_ENV=1))", done.stdout)

    def test_backend_set_refuses_without_writing(self) -> None:
        config = self.home / ".config/mux/config.toml"
        for args in (("set", "tmux"), ("set",), ("set", "rex", "herdr")):
            done = self.run_tool("mux", "backend", *args)
            self.assertEqual(done.returncode, 2, args)
            self.assertFalse(config.exists(), args)
        self.assertIn("backend 'tmux' is not one of rex, herdr (usage: mux backend set rex|herdr)",
                      self.run_tool("mux", "backend", "set", "tmux").stderr)
        config.parent.mkdir(parents=True)
        for text, message in (("backend = \n", "cannot read"),
                              ('x = [\n[1],\n]\n', "cannot set backend in"),  # a line it cannot edit
                              ('"backend" = "rex"\n', "cannot set backend in")):
            config.write_text(text)
            done = self.run_tool("mux", "backend", "set", "herdr")
            self.assertEqual(done.returncode, 2, text)
            self.assertIn(message, done.stderr)
            self.assertEqual(config.read_text(), text)
        config.unlink()
        target = self.tmp / "elsewhere.toml"
        target.write_text('backend = "rex"\n')
        config.symlink_to(target)
        done = self.run_tool("mux", "backend", "set", "herdr")
        self.assertEqual(done.returncode, 2)
        self.assertIn("is a symlink", done.stderr)
        self.assertEqual((config.is_symlink(), target.read_text()), (True, 'backend = "rex"\n'))

    def rex_tree(self) -> Path:
        """A copy of mux/ whose Rex job, service and layout modules print their arguments (no rex needed)."""
        tree = self.tmp / "tree"
        mux_tree(tree)
        for module in ("job", "service", "layout"):
            (tree / f"lib/mux_rex/{module}.py").write_text(
                f"def main(argv):\n    print('rex {module}', argv)\n    return 0\n")
        return tree

    def record(self, *parts: str) -> None:
        directory = self.home.joinpath(".local/state", *parts[:-1])
        directory.mkdir(parents=True, exist_ok=True)
        (directory / f"{parts[-1]}.json").write_text("{}\n")

    def test_no_choice_stops_what_needs_a_backend(self) -> None:
        # There is no built-in backend. Outside a session, without MUX_BACKEND or this machine's
        # config.toml (a temporary HOME has none), a command that creates something exits 2 naming the fix, and runs
        # nothing: no Herdr tool, no Rex module.
        tree = self.rex_tree()
        config = self.home / ".config/mux/config.toml"
        self.assertEqual(self.backend(), {"backend": None, "reason": None, "config": str(config)})
        done = self.run_tool("mux", "backend")
        self.assertEqual((done.returncode, done.stderr), (0, ""))
        self.assertTrue(done.stdout.startswith("none (no backend chosen"), done.stdout)
        for tool, args in (("mux-job", ("run", "build", "--", "true")), ("mux-service", ("start", "web", "--cwd", ".",
                                                                                         "--", "true")),
                           ("mux-layout", ("menu",)), ("mux-layout", ()), ("mux-job", ()),
                           ("mux-service", ("list", "--machine", "box")), ("mux-job", ("wait",)),
                           ("mux-job", ("frobnicate",))):
            done = self.run_tool(tool, *args, bin_dir=tree / "bin")
            self.assertEqual((done.returncode, done.stdout), (2, ""), (tool, args, done.stdout))
            self.assertIn(f"{tool}: no backend chosen", done.stderr)
            self.assertIn("run `mux backend set rex|herdr` on this machine", done.stderr)
            self.assertIn(str(config), done.stderr)
        done = self.run_tool("lane", "start", "x", "--kind", "claude", "--cwd", str(self.tmp), bin_dir=tree / "bin")
        self.assertEqual((done.returncode, done.stdout), (2, ""), done.stderr)
        self.assertIn("lane start: no backend chosen", done.stderr)
        # Help needs no choice: lane's engine has one help for both, the others name each backend's.
        done = self.run_tool("lane", "--help", bin_dir=tree / "bin")
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertIn("usage: lane", done.stdout)
        self.assertIn("delegated Rex or Herdr lanes", done.stdout)
        for tool in ("mux-job", "mux-service", "mux-layout"):
            done = self.run_tool(tool, "--help", bin_dir=tree / "bin")
            self.assertEqual(done.returncode, 0, done.stderr)
            self.assertIn(f"MUX_BACKEND=rex {tool} --help, MUX_BACKEND=herdr {tool} --help", done.stdout)
        # Any choice runs it: the session, MUX_BACKEND or this machine's config.
        for env in ({"REX_BLOCK": "block:1"}, {"MUX_BACKEND": "rex"}):
            done = self.run_tool("mux-layout", "menu", bin_dir=tree / "bin", **env)
            self.assertEqual((done.returncode, done.stdout, done.stderr), (0, "rex layout ['menu']\n", ""), env)
        self.assertEqual(self.run_tool("mux", "backend", "set", "herdr").returncode, 0)
        done = self.run_tool("mux-layout", "menu", bin_dir=tree / "bin")
        self.assertEqual((done.returncode, done.stdout.splitlines()[0]), (0, "tool=herdr-layout"), done.stderr)
        # lane-heavy needs no backend.
        config.unlink()
        done = self.run_tool("lane-heavy", "status", "--json", LANE_HEAVY_DIR=str(self.tmp / "heavy"))
        self.assertEqual((done.returncode, done.stderr), (0, ""))

    def test_no_choice_runs_record_keyed_jobs_and_services_on_their_records_backend(self) -> None:
        tree = self.rex_tree()
        bin_dir = tree / "bin"
        # Nothing recorded: the listings answer empty, with the hint; a named record that does not exist stops.
        done = self.run_tool("mux-job", "status", "--json", bin_dir=bin_dir)
        self.assertEqual((done.returncode, json.loads(done.stdout)), (0, {"jobs": []}), done.stderr)
        self.assertIn("mux-job: nothing recorded here; no backend chosen", done.stderr)
        done = self.run_tool("mux-service", "list", bin_dir=bin_dir)
        self.assertEqual((done.returncode, done.stdout), (0, ""))
        done = self.run_tool("mux-job", "log", "build", bin_dir=bin_dir)
        self.assertEqual((done.returncode, done.stdout), (2, ""))
        self.assertIn("build is recorded under neither backend, and no backend chosen", done.stderr)
        # A name that is not a record name never reaches the file system (a path is no record).
        (self.home / ".local/state/mux-job").mkdir(parents=True)
        (self.home / ".local/state/mux-job/escape.json").write_text("{}\n")
        done = self.run_tool("mux-job", "log", "../escape", bin_dir=bin_dir)
        self.assertEqual(done.returncode, 2)
        self.assertIn("../escape is recorded under neither backend", done.stderr)
        # A Rex job and a Herdr service: each command keyed by them runs on that backend.
        self.record("mux-job", "rex", "build")
        self.record("herdr-service", "web")
        for tool, args, expected in (
                ("mux-job", ("status",), ["rex job ['status']"]),
                ("mux-job", ("log", "build", "--lines", "5"), ["rex job ['log', 'build', '--lines', '5']"]),
                ("mux-job", ("wait", "build", "--timeout-min", "1", "--foreground"),
                 ["rex job ['wait', 'build', '--timeout-min', '1', '--foreground']"]),
                ("mux-job", ("stop", "build"), ["rex job ['stop', 'build']"]),
                ("mux-job", ("clean",), ["rex job ['clean']"]),
                ("mux-service", ("list",), ["tool=herdr-service", "arg=list"]),
                ("mux-service", ("stop", "web"), ["tool=herdr-service", "arg=stop", "arg=web"]),
                ("mux-service", ("restart", "web", "--workspace", "w2"),
                 ["tool=herdr-service", "arg=restart", "arg=web", "arg=--workspace", "arg=w2"])):
            done = self.run_tool(tool, *args, bin_dir=bin_dir)
            self.assertEqual((done.returncode, done.stdout.splitlines(), done.stderr), (0, expected, ""), (tool, args))
        # Records that do not decide stop with the fix: a name under both backends, names on different backends,
        # a listing with records under both; and creating still needs a choice, whatever is recorded.
        self.record("mux-job", "herdr", "build")
        self.record("mux-job", "herdr", "test")
        self.record("mux-job", "rex", "lint")
        for args, message in ((("stop", "build"), "build is recorded under both rex and herdr"),
                              (("stop", "test", "lint"), "the records are on different backends (test: herdr, lint: rex)"),
                              (("status",), "records under both rex and herdr"),
                              (("run", "test", "--", "true"), "mux-job: no backend chosen")):
            done = self.run_tool("mux-job", *args, bin_dir=bin_dir)
            self.assertEqual((done.returncode, done.stdout), (2, ""), args)
            self.assertIn(message, done.stderr)
            self.assertIn("mux backend set rex|herdr", done.stderr)
        done = self.run_tool("mux-job", "log", "test", bin_dir=bin_dir)
        self.assertEqual(done.stdout.splitlines(), ["tool=herdr-job", "arg=log", "arg=test"], done.stderr)
        # A choice wins over the records.
        done = self.run_tool("mux-job", "stop", "build", bin_dir=bin_dir, MUX_BACKEND="rex")
        self.assertEqual(done.stdout, "rex job ['stop', 'build']\n")

    def test_herdr_backend_passes_everything_through(self) -> None:
        for name, tool in HERDR.items():
            done = self.run_tool(name, "start", "a b", "", "--json", HERDR_ENV="1", FAKE_STATUS="7")
            self.assertEqual(done.returncode, 7, done.stderr)
            self.assertEqual(done.stdout.splitlines(), [f"tool={tool}", "arg=start", "arg=a b", "arg=", "arg=--json"])
            self.assertEqual(done.stderr, "")
        done = self.run_tool("mux-service", "send", stdin="brief text", FAKE_STDIN="1", MUX_BACKEND="herdr")
        self.assertIn("stdin=brief text", done.stdout.splitlines())

    def test_neutral_env_names_reach_herdr_unchanged(self) -> None:
        done = self.run_tool("mux-service", "status", MUX_SERVICE_MACHINE="box2",
                             MUX_CALL_S="4", LANE_="ignored", MUX_JOB_STOP_S="2",
                             MUX_BACKEND="herdr")
        self.assertEqual(done.returncode, 0, done.stderr)
        env = sorted(line for line in done.stdout.splitlines() if line.startswith("env="))
        self.assertEqual(env, ["env=MUX_CALL_S=4", "env=MUX_JOB_STOP_S=2",
                               "env=MUX_SERVICE_MACHINE=box2"])
        self.assertEqual(done.stderr, "")

    def test_herdr_tool_next_to_the_launcher_wins_over_path(self) -> None:
        installed = self.tmp / "installed"
        (installed / "bin").mkdir(parents=True)
        shutil.copytree(LIB / "mux_dispatch", installed / "lib/mux/mux_dispatch")
        shutil.copy2(BIN / "mux-service", installed / "bin/mux-service")
        sibling = installed / "bin/herdr-service"
        sibling.write_text("#!/bin/sh\necho sibling\n")
        sibling.chmod(0o755)
        self.assertEqual(self.run_tool("mux-service", bin_dir=installed / "bin", MUX_BACKEND="herdr").stdout,
                         "sibling\n")

    def test_missing_pieces_fail_clearly(self) -> None:
        (self.herdr_bin / "herdr-service").unlink()
        done = self.run_tool("mux-service", "list", MUX_BACKEND="herdr")
        self.assertEqual(done.returncode, 127)
        self.assertIn("herdr-service not found: sync the herdr component", done.stderr)
        alone = self.tmp / "alone"
        alone.mkdir()
        shutil.copy2(BIN / "lane", alone / "lane")
        done = self.run_tool("lane", bin_dir=alone)
        self.assertEqual(done.returncode, 1)
        self.assertIn("mux_dispatch package is missing", done.stderr)
        renamed = self.tmp / "renamed"
        mux_tree(renamed)
        os.rename(renamed / "bin/lane", renamed / "bin/lanes")
        done = self.run_tool("lanes", bin_dir=renamed / "bin")
        self.assertEqual(done.returncode, 2)
        self.assertIn("unknown launcher name 'lanes'", done.stderr)
        no_heavy = self.tmp / "no-heavy"
        (no_heavy / "bin").mkdir(parents=True)
        shutil.copytree(LIB / "mux_dispatch", no_heavy / "lib/mux/mux_dispatch")
        shutil.copy2(BIN / "lane-heavy", no_heavy / "bin/lane-heavy")
        done = self.run_tool("lane-heavy", "true", bin_dir=no_heavy / "bin")
        self.assertEqual(done.returncode, 1)
        self.assertIn("its mux_heavy module is missing: sync the mux component", done.stderr)

    def test_rex_backend_without_its_module(self) -> None:
        for name, step in (("lane", "mux_rex.lane"), ("mux-layout", "mux_rex.layout"), ("mux-service", "mux_rex.service")):
            module = {"lane": "lane", "mux-layout": "layout", "mux-service": "service"}[name]
            if (LIB / "mux_rex" / f"{module}.py").exists():
                continue  # landed: its own test covers it
            done = self.run_tool(name, "status", REX_BLOCK="block:1")
            self.assertEqual((done.returncode, done.stdout), (69, ""), name)
            self.assertIn(f"the Rex backend of {name} is not available yet ({step})", done.stderr)

    def test_mux_job_runs_herdr_job_on_herdr(self) -> None:
        # mux-job has both backends; on Herdr it execs herdr-job (its core runs for real in test_mux_job_generic.py).
        for env in ({"MUX_BACKEND": "herdr"}, {"HERDR_ENV": "1"}):
            done = self.run_tool("mux-job", "status", "--json", MUX_JOB_POLL_S="0.5", **env)
            self.assertEqual(done.returncode, 0, done.stderr)
            self.assertEqual(done.stdout.splitlines(), ["tool=herdr-job", "arg=status", "arg=--json",
                                                        "env=MUX_JOB_POLL_S=0.5"], env)
        done = self.run_tool("mux-job", "--help", MUX_BACKEND="rex")
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertIn("usage: mux-job", done.stdout)

    def test_a_tool_without_a_herdr_backend_exits_69(self) -> None:
        # The parity rule's recorded gap (docs/mux.md): a tool with no Herdr command refuses on Herdr, runs nothing.
        code = textwrap.dedent(f"""
            import os, sys
            sys.path.insert(0, {str(LIB)!r})
            from mux_dispatch import core
            core.TOOLS["rex-only"] = core.Tool(None, "mux_rex.job", "test")
            os.environ["MUX_BACKEND"] = "herdr"
            sys.exit(core.main("rex-only", ["status"], __import__("pathlib").Path("/nonexistent")))
        """)
        done = subprocess.run([sys.executable, "-B", "-c", code], env=self.env(), text=True, capture_output=True)
        self.assertEqual((done.returncode, done.stdout), (69, ""))
        self.assertIn("rex-only: rex-only has no Herdr backend (Rex only; backend herdr: MUX_BACKEND)", done.stderr)

    def test_lane_heavy_runs_mux_heavy_in_process_on_both_backends(self) -> None:
        # mux_heavy's slots (/tmp/lane-heavy-<uid>) are shared by Herdr and Rex lanes: lane-heavy runs
        # mux_heavy in-process in 1 Python on both backends.
        heavy_dir = str(self.tmp / "heavy")
        for env in ({"HERDR_ENV": "1"}, {"REX_BLOCK": "block:1"}, {"MUX_BACKEND": "rex"}):
            done = self.run_tool("lane-heavy", "status", "--json", LANE_HEAVY_DIR=heavy_dir,
                                 LANE_HEAVY_MAX="3", LANE_HEAVY_LANE_BUDGET="5", **env)
            self.assertEqual(done.returncode, 0, done.stderr)
            report = json.loads(done.stdout)
            self.assertEqual((report["dir"], report["max"], report["lane_budget"], report["lane_budget_source"]),
                             (heavy_dir, 3, 5, "LANE_HEAVY_LANE_BUDGET"), env)
            self.assertEqual(done.stderr, "", env)
        # 1 Python process (catches both subprocess spawn and os.execve re-invocation): run lane-heavy via its
        # shebang through a counting python3 shim with real herdr/bin also on PATH.
        py_log = self.tmp / "python-invocations.log"
        py_bin = self.tmp / "py-bin"
        py_bin.mkdir()
        shim = py_bin / "python3"
        shim.write_text(f"#!/bin/sh\necho \"$*\" >> {str(py_log)!r}\nexec {sys.executable!r} \"$@\"\n")
        shim.chmod(0o755)
        run_env = self.env(LANE_HEAVY_DIR=heavy_dir,
                           PATH=system_path(py_bin, self.herdr_bin))
        done = subprocess.run([str(BIN / "lane-heavy"), "true"], env=run_env, text=True, capture_output=True,
                              timeout=30)
        self.assertEqual(done.returncode, 0, done.stderr)
        invocations = py_log.read_text().splitlines()
        self.assertEqual(len(invocations), 1, f"expected 1 Python process, got {invocations}")
        self.assertFalse(any(LIB.rglob("__pycache__")), "lane-heavy must not write bytecode")

    def test_lane_on_rex_runs_the_lane_tool_with_rex_as_its_backend(self) -> None:
        done = self.run_tool("lane", "help", REX_BLOCK="block:1")
        self.assertEqual(done.returncode, 0, done.stderr)
        # Rex is the launcher's backend: status's own pane asks Rex for the caller's block, never Herdr for its pane
        # (no rex here, so it says why; lane would look for a Herdr pane instead).
        for env, why in (({"REX_BLOCK": "block:1"}, "REX_BLOCK=block:1 (rex not found"),
                         ({"MUX_BACKEND": "rex"}, "REX_BLOCK is unset")):
            done = self.run_tool("lane", "status", **env)
            self.assertEqual(done.returncode, 0, done.stderr)
            own = (done.stdout.splitlines() or [""])[0]
            self.assertTrue(own.startswith("own pane: unknown (cannot find your own Rex block"), done.stdout)
            self.assertIn(why, own)
            self.assertNotIn("Herdr pane", done.stdout + done.stderr)
        self.assertFalse(any((ROOT / "tools/mux/lib/mux_lane").rglob("__pycache__")), "lane must not write bytecode")

    def test_mux_service_on_rex_runs_the_rex_backend_and_writes_no_bytecode(self) -> None:
        """mux-service with MUX_BACKEND=rex runs the Rex entry (mux_rex/service.py: list with no record asks Rex
        nothing); neither it nor the mux_rex package it imports leaves bytecode in the repository (moved from
        test_mux_rex_service's launcher case, #211; the installer's
        CheckoutBytecodeTests runs this guard over a planted cache)."""
        before = {path: bytecode_snapshot.snapshot(path) for path in (LIB, LIB / "mux_rex")}
        done = self.run_tool("mux-service", "list", MUX_BACKEND="rex", XDG_STATE_HOME=str(self.tmp / "state"))
        self.assertEqual((done.returncode, done.stdout, done.stderr), (0, "", ""))
        done = self.run_tool("mux-service", "--help", MUX_BACKEND="rex")
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertIn("Rex backend of mux-service", done.stdout)
        for path, snapshot in before.items():
            self.assertEqual(bytecode_snapshot.written(snapshot, path), [], f"bytecode written in {path}")

    def test_rex_module_plugs_in(self) -> None:
        tree = self.tmp / "tree"
        mux_tree(tree)
        (tree / "lib/mux_rex").mkdir(exist_ok=True)
        (tree / "lib/mux_rex/__init__.py").write_text("")
        (tree / "lib/mux_rex/layout.py").write_text(textwrap.dedent("""\
            import sys
            def main(argv):
                print("rex layout", argv)
                return 5
            """))
        (tree / "lib/mux_rex/service.py").write_text("import missing_dependency_of_service\n")
        done = self.run_tool("mux-layout", "menu", "x y", bin_dir=tree / "bin", REX_BLOCK="block:1")
        self.assertEqual((done.returncode, done.stdout), (5, "rex layout ['menu', 'x y']\n"), done.stderr)
        # A module that exists but fails to import is a real error, not "not available yet".
        done = self.run_tool("mux-service", bin_dir=tree / "bin", REX_BLOCK="block:1")
        self.assertEqual(done.returncode, 1)
        self.assertIn("missing_dependency_of_service", done.stderr)
        self.assertFalse(any(tree.rglob("__pycache__")), "launchers must not write bytecode")


if __name__ == "__main__":
    unittest.main()
