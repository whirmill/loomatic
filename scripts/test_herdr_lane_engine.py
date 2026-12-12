#!/usr/bin/env python3
"""herdr-lane's engine in process: classification, own jobs, origin branches, lazy imports and the neutral LANE_* setting names."""
from __future__ import annotations

import argparse
import ast
import contextlib
import io
import json
import os
import shutil
import signal
import subprocess
import sys
import tempfile
import time
import unittest
import unittest.mock
from pathlib import Path

sys.dont_write_bytecode = True  # the file-backed machine-report import below must not write into scripts/

import fake_rex_hygiene as hygiene
from fake_mux_fixtures import temporary_directory  # noqa: E402
from test_herdr_lane import GIT_ENV, ROOT, git_repo, lane_module, no_auto_prune  # noqa: E402


class OriginBranchTests(unittest.TestCase):
    """origin_branch: a fetch decides, a stale origin/<branch> of a deleted branch is no base, and
    an unreachable origin falls back to the origin/<branch> already fetched, with a note."""

    def setUp(self) -> None:
        self.tmp = temporary_directory("hl-")
        self.base = Path(self.tmp.name)
        self.checkouts = lane_module("checkouts")
        self.old_env = {key: os.environ.get(key) for key in ("GIT_CONFIG_GLOBAL", "GIT_CONFIG_NOSYSTEM")}
        os.environ.update(GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_NOSYSTEM="1")
        who = {**GIT_ENV, "GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@t", "GIT_COMMITTER_NAME": "t",
               "GIT_COMMITTER_EMAIL": "t@t"}
        self.upstream = git_repo(self.base / "upstream", None)
        subprocess.run(["git", "-C", str(self.upstream), "commit", "-q", "--allow-empty", "-m", "i"], check=True,
                       env=who)
        self.repo = self.base / "repo"
        subprocess.run(["git", "clone", "-q", str(self.upstream), str(self.repo)], check=True, env=GIT_ENV)

    def tearDown(self) -> None:
        for key, value in self.old_env.items():
            if value is None:
                os.environ.pop(key, None)
            else:
                os.environ[key] = value
        self.tmp.cleanup()

    def git(self, *args: str, repo: Path | None = None) -> None:
        subprocess.run(["git", "-C", str(repo or self.repo), *args], check=True, env=GIT_ENV, capture_output=True)

    def test_a_fetch_decides_and_a_deleted_branch_is_no_base(self) -> None:
        self.assertEqual(self.checkouts.origin_branch(str(self.repo), "feat/none"), (False, None))
        self.git("branch", "feat/a", repo=self.upstream)
        self.assertEqual(self.checkouts.origin_branch(str(self.repo), "feat/a"), (True, None))
        self.git("branch", "-D", "feat/a", repo=self.upstream)  # merged and deleted: origin/feat/a is stale here
        self.assertEqual(self.checkouts.origin_branch(str(self.repo), "feat/a"), (False, None))
        self.assertEqual(self.checkouts.origin_branch(str(git_repo(self.base / "lone", None)), "feat/a"), (False, None))

    def test_a_deleted_branch_is_no_base_in_any_locale(self) -> None:
        # git translates its stderr: under a non-English locale "couldn't find remote ref" reads otherwise.
        with unittest.mock.patch.dict(os.environ, {"LANG": "fr_FR.UTF-8", "LC_ALL": "fr_FR.UTF-8", "LANGUAGE": "fr"}):
            self.assertEqual(self.checkouts.origin_branch(str(self.repo), "feat/none"), (False, None))

    def test_an_unreachable_origin_falls_back_to_the_fetched_ref(self) -> None:
        self.git("update-ref", "refs/remotes/origin/feat/o", "HEAD")
        self.git("remote", "set-url", "origin", str(self.base / "gone"))
        found, note = self.checkouts.origin_branch(str(self.repo), "feat/o")
        self.assertTrue(found)
        self.assertIn("fetch of origin/feat/o failed (", note)
        self.assertTrue(note.endswith("; using the origin/feat/o already fetched"), note)
        found, note = self.checkouts.origin_branch(str(self.repo), "feat/q")
        self.assertFalse(found)
        self.assertTrue(note.endswith("; no origin/feat/q known"), note)


class EngineTests(unittest.TestCase):
    """The one classification wait, watch, the remote ops and status share."""

    def setUp(self) -> None:
        self.engine = lane_module("engine", HERDR_LANE_IDLE_GRACE_S="300")
        self.look = self.engine.Look

    def judged(self, *args, **fields) -> tuple:
        verdict = self.engine.judge(self.look(*args, **fields))
        return verdict.kind, verdict.ends

    def test_every_outcome_and_its_precedence(self) -> None:
        jobs = lane_module("jobs")
        job = jobs.Job(42, "zsh", "npm", 1500.0)
        error = ["● done here", "■ stream error: unexpected status 401 Unauthorized", "› Ask Codex"]
        cases = [
            ((("idle",), {"has_file": True, "result": "RESULT: done", "checkpoints": ["x"]}), ("result", True)),
            ((("idle",), {"has_file": True, "result": "RESULT: done", "delivered": True}), ("result", False)),
            ((("blocked",), {"checkpoints": ["pick A"]}), ("checkpoint", True)),
            ((("blocked",), {}), ("blocked", True)),
            (((None, "agent_not_found"), {}), ("gone", True)),
            (((None, "herdr_unresponsive"), {}), ("error", False)),
            ((("working",), {"has_file": True}), ("working", False)),
            ((("unknown",), {"has_file": True}), ("working", False)),  # Codex read from its screen
            ((("idle",), {"has_file": True, "owed": False, "quiet_s": 9e9}), ("idle", False)),
            ((("idle",), {"has_file": True, "screen": lambda: error}), ("failed", True)),
            ((("done",), {"screen": lambda: error, "job": lambda: job}), ("failed", True)),  # before its job
            ((("idle",), {"has_file": True, "quiet_s": 9e9, "job": lambda: job}), ("idle-on-job", False)),
            ((("idle",), {"job": lambda: job}), ("idle-on-job", False)),
            ((("done",), {}), ("settled", True)),
            ((("idle",), {"has_file": True, "quiet_s": 299.0}), ("idle", False)),
            ((("idle",), {"has_file": True, "quiet_s": 300.0}), ("quiet", True)),
            ((("idle",), {"has_file": True, "quiet_s": 300.0, "reported": frozenset({"quiet"})}), ("quiet", False)),
            ((("idle",), {"reported": frozenset({"settled"})}), ("settled", False)),
            ((("idle",), {"screen": lambda: error, "reported": frozenset({"failed"})}), ("failed", False)),
        ]
        for (args, fields), expected in cases:
            self.assertEqual(self.judged(*args, **fields), expected, (args, fields))
        self.assertEqual(set(kind for _, (kind, _) in cases), set(self.engine.OUTCOMES))
        # The job notice: once per send, past its bound, only when the caller asked for it.
        notice = {"has_file": True, "job": lambda: job, "notice": True, "notice_s": 1200.0}
        self.assertEqual(self.judged("idle", idle_s=1199.0, **notice), ("idle-on-job", False))
        self.assertEqual(self.judged("idle", idle_s=1200.0, **notice), ("idle-on-job", True))
        self.assertEqual(self.judged("idle", idle_s=1200.0, reported=frozenset({"idle-on-job"}), **notice),
                         ("idle-on-job", False))
        self.assertEqual(self.judged("idle", idle_s=9e9, **{**notice, "notice": False}), ("idle-on-job", False))
        # The lane's own words and its tools' output are no harness error.
        words = ["⎿  Error: connect ECONNREFUSED 127.0.0.1:5432", "● 403 Forbidden for anonymous users"]
        self.assertEqual(self.judged("idle", screen=lambda: words), ("settled", True))
        quiet = self.engine.judge(self.look("idle", has_file=True, quiet_s=301.0, screen=lambda: ["● Waiting", ">"]))
        self.assertEqual(quiet.detail, ">")

    def test_a_tracker_reports_once_until_the_lane_works_again(self) -> None:
        engine = self.engine
        engine.lane_screen = lambda lane: ["● Waiting for the build", ">"]
        engine.own_job = lambda pane, since: None
        tracker = engine.Tracker("lane-t", Path("/nonexistent/result.md"), {"time": 1.0, "reported": ["quiet"]})
        tracker.see("idle", pane="w1:p1", now=100.0)
        self.assertEqual(tracker.judge(now=500.0).kind, "quiet")
        self.assertFalse(tracker.judge(now=500.0).ends)  # reported for this send already
        tracker.see("working", now=501.0)
        self.assertEqual(tracker.reported, set())  # a new stretch of work: news again
        tracker.see("idle", now=502.0)
        self.assertEqual((tracker.judge(now=600.0).kind, tracker.due()), ("idle", 802.0))
        verdict = tracker.judge(now=802.0)
        self.assertEqual((verdict.kind, verdict.ends, verdict.detail), ("quiet", True, ">"))
        self.assertEqual(tracker.reported, {"quiet"})
        # An own job restarts the grace; a coordinator's seed carries an earlier watch's clock on.
        engine.own_job = lambda pane, since: lane_module("jobs").Job(7, "zsh", "gh", 60.0)
        seeded = engine.Tracker("lane-t", Path("/nonexistent/result.md"), {"time": 1.0}, quiet_s=290.0)
        seeded.see("idle", now=1000.0)
        self.assertEqual(seeded.quiet_s(1000.0), 290.0)
        self.assertEqual(seeded.judge(now=1011.0).kind, "idle-on-job")
        self.assertLess(seeded.quiet_s(time.monotonic() + 1), 5)


class JobTests(unittest.TestCase):
    """own_job's decision (jobs.job_in) on synthetic `ps -o pid=,ppid=,etime=,comm=` listings."""

    def setUp(self) -> None:
        self.jobs = lane_module("jobs", HERDR_LANE_JOB_MIN_S="30", HERDR_LANE_HARNESS_GRACE_S="60")

    def test_a_long_lived_stray_shell_is_the_lanes_job_and_harness_helpers_are_not(self) -> None:
        listing = "\n".join([
            "  100     1  1-02:00:00 -zsh",  # the pane's shell (Herdr's shell_pid)
            "  200   100  1-01:59:58 /opt/bin/claude",  # the harness
            "  300   200  1-01:59:50 /bin/zsh",  # its MCP server's shell: started with the harness
            "  301   300  1-01:59:50 node",
            "  150   100    05:00:00 zsh",  # a direct child of the pane shell: a harness or a typed command
            "  400   200    03:00:00 /bin/zsh",  # the dev server it left running hours ago
            "  401   400    03:00:00 npm",
            "  402   401    03:00:00 node",
            "  500   200       00:10 sh",  # a status line or hook: seconds old
            "  999     1  2-00:00:00 zsh",  # another pane's shell
        ])
        job = self.jobs.job_in(listing, 100)
        self.assertEqual(job, self.jobs.Job(400, "zsh", "node", 10_800.0))
        self.assertEqual(str(job), "pid 400 (zsh, node)")
        self.assertIsNone(self.jobs.job_in(listing.replace("  400   200", "  400   999"), 100))  # not below it
        helpers = "\n".join(line for line in listing.splitlines() if not line.split()[0].startswith("40"))
        self.assertIsNone(self.jobs.job_in(helpers, 100))  # helpers, typed commands and young shells only

    def test_ages_and_odd_rows(self) -> None:
        self.assertEqual(self.jobs.elapsed_s("1-02:03:04"), 93_784)
        self.assertEqual(self.jobs.elapsed_s("05:06"), 306)
        self.assertIsNone(self.jobs.elapsed_s("soon"))
        listing = "garbage\n  100 1 10:00 zsh\n  200 100 09:00 claude\n  300 200 bad bash\n  310 200 01:00 bash"
        self.assertEqual(self.jobs.job_in(listing, 100), self.jobs.Job(310, "bash", None, 60.0))
        self.assertIsNone(self.jobs.own_job("", 1.0))
        self.assertIsNone(self.jobs.own_job("w1:p1", 0.0))  # no send: no task to wait on


class LazyImportTests(unittest.TestCase):
    """The command line imports each command's modules when it dispatches it; a wait or watch has
    every module it can reach loaded before its loop, and no wait or watch loop or signal handler imports."""

    LIB = ROOT / "mux/lib/mux_lane"
    # Modules a wait or watch runs in: no import statement inside any of their functions.
    LOOP_MODULES = ("sending.py", "waiting.py", "watching.py", "following.py", "engine.py")
    # Wait loops and signal handlers (and what a handler calls) in other modules, by qualified name.
    GUARDED = {"remote_ops.py": ("remote_watch", "remote_watch.stop", "remote_lanes", "remote_lanes.stop"),
               "processes.py": ("stopped_message", "wake")}
    # What `--help` may load of the engine; the others wait for their command.
    HELP_MODULES = {"mux_lane", "mux_lane.backend", "mux_lane.cli", "mux_lane.config", "mux_lane.ctx",
                    "mux_lane.errors", "mux_lane.texts"}

    @staticmethod
    def functions(tree: ast.Module) -> dict[str, ast.AST]:
        """Every function of a module by qualified name (`outer.inner`, `Class.method`)."""
        found: dict[str, ast.AST] = {}

        def walk(node: ast.AST, prefix: str) -> None:
            for child in ast.iter_child_nodes(node):
                if isinstance(child, (ast.FunctionDef, ast.AsyncFunctionDef, ast.ClassDef)):
                    name = f"{prefix}{child.name}"
                    if not isinstance(child, ast.ClassDef):
                        found[name] = child
                    walk(child, f"{name}.")
                else:
                    walk(child, prefix)

        walk(tree, "")
        return found

    @staticmethod
    def imports_in(node: ast.AST) -> list[str]:
        return [f"line {each.lineno}: {ast.unparse(each)}" for each in ast.walk(node)
                if isinstance(each, (ast.Import, ast.ImportFrom))]

    def test_no_import_inside_wait_and_watch_loops_or_signal_handlers(self) -> None:
        for name in self.LOOP_MODULES:
            functions = self.functions(ast.parse((self.LIB / name).read_text()))
            self.assertTrue(functions, name)
            for qualified, node in functions.items():
                self.assertEqual(self.imports_in(node), [], f"{name} {qualified}")
        for name, guarded in self.GUARDED.items():
            functions = self.functions(ast.parse((self.LIB / name).read_text()))
            for qualified in guarded:
                self.assertIn(qualified, functions, f"{name}: {qualified} is gone: update GUARDED")
                self.assertEqual(self.imports_in(functions[qualified]), [], f"{name} {qualified}")
        # The handlers themselves: each signal.signal(..., handler) installs a function guarded above.
        for name in (*self.LOOP_MODULES, *self.GUARDED):
            functions = self.functions(ast.parse((self.LIB / name).read_text()))
            for call in ast.walk(ast.parse((self.LIB / name).read_text())):
                if (isinstance(call, ast.Call) and ast.unparse(call.func) == "signal.signal"
                        and len(call.args) == 2 and isinstance(call.args[1], ast.Name)
                        and call.args[1].id not in ("prev", "previous")):
                    handlers = [qualified for qualified in functions if qualified.split(".")[-1] == call.args[1].id]
                    self.assertTrue(handlers, f"{name}: handler {call.args[1].id}")
                    for qualified in handlers:
                        self.assertEqual(self.imports_in(functions[qualified]), [], f"{name} {qualified}")

    def test_a_wait_or_watch_loads_every_module_its_lazy_imports_name(self) -> None:
        # Imports elsewhere in a function (import cycles, start-only paths) are cache hits in a wait or watch:
        # sending, watching and remote_ops (a remote watch) load every module those name, before any loop.
        script = (
            "import ast, importlib, json, pathlib, sys\n"
            "sys.path.insert(0, sys.argv[1]); sys.dont_write_bytecode = True\n"
            "for name in ('sending', 'watching', 'remote_ops'):\n"
            "    importlib.import_module(f'mux_lane.{name}')\n"
            "missing = []\n"
            "for path in sorted(pathlib.Path(sys.argv[1], 'mux_lane').glob('*.py')):\n"
            "    if f'mux_lane.{path.stem}' not in sys.modules:\n"
            "        continue  # a module a wait never loads (suspend, the command line): its imports never run there\n"
            "    for function in ast.walk(ast.parse(path.read_text())):\n"
            "        if not isinstance(function, (ast.FunctionDef, ast.AsyncFunctionDef)):\n"
            "            continue\n"
            "        for node in ast.walk(function):\n"
            "            if isinstance(node, ast.ImportFrom):\n"
            "                base = 'mux_lane' + (f'.{node.module}' if node.module else '') if node.level else node.module\n"
            "                names = [base] if node.module else [f'{base}.{alias.name}' for alias in node.names]\n"
            "            elif isinstance(node, ast.Import):\n"
            "                names = [alias.name for alias in node.names]\n"
            "            else:\n"
            "                continue\n"
            "            missing += [f'{path.name} {function.name}: {name}' for name in names if name not in sys.modules]\n"
            "print(json.dumps(missing))\n")
        done = subprocess.run([sys.executable, "-c", script, str(ROOT / "mux/lib")], capture_output=True, text=True,
                              timeout=60, env={**os.environ, "PYTHONDONTWRITEBYTECODE": "1"})
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(json.loads(done.stdout), [])

    def loaded_by(self, tool: str, *argv: str) -> tuple[int, str, set[str]]:
        """Run the command line in a fresh Python as `tool`: its exit code, output and the mux_lane modules loaded."""
        script = (
            "import contextlib, io, json, sys\n"
            "sys.path.insert(0, sys.argv[1]); sys.dont_write_bytecode = True\n"
            "from mux_lane import cli, ctx\n"
            "ctx.LAUNCHER_BACKEND = 'rex' if sys.argv[2] == 'lane' else 'herdr'\n"
            "sys.argv = sys.argv[2:]\n"
            "out = io.StringIO()\n"
            "with contextlib.redirect_stdout(out):\n"
            "    try:\n"
            "        code = cli.main()\n"
            "    except SystemExit as stop:\n"
            "        code = stop.code\n"
            "print(json.dumps([code, out.getvalue(), sorted(m for m in sys.modules if m.startswith('mux_lane'))]))\n")
        done = subprocess.run([sys.executable, "-c", script, str(ROOT / "mux/lib"), tool, *argv], capture_output=True,
                              text=True, timeout=60, env={**os.environ, "PYTHONDONTWRITEBYTECODE": "1"})
        self.assertEqual(done.returncode, 0, done.stderr)
        code, out, modules = json.loads(done.stdout)
        return code, out, set(modules)

    def test_help_loads_only_the_parser(self) -> None:
        for tool in ("herdr-lane", "lane"):
            code, out, modules = self.loaded_by(tool, "--help")
            self.assertEqual(code, 0)
            self.assertIn(f"usage: {tool}", out)
            self.assertLessEqual(modules, self.HELP_MODULES, tool)
            code, out, modules = self.loaded_by(tool, "help", "all")
            self.assertEqual(code, 0)
            self.assertLessEqual(modules, self.HELP_MODULES, tool)
        self.assertIn("delegated Rex lanes", self.loaded_by("lane", "--help")[1])  # its launcher backend's label

    def test_every_subcommand_has_help_and_its_dispatch_imports_resolve(self) -> None:
        cli = lane_module("cli")
        parser = cli.build_parser()
        commands = next(action for action in parser._actions if isinstance(action, argparse._SubParsersAction))
        self.assertGreater(len(commands.choices), 20)
        for name in commands.choices:
            out = io.StringIO()
            with contextlib.redirect_stdout(out), self.assertRaises(SystemExit) as stop:
                parser.parse_args([name, "--help"])
            self.assertEqual(stop.exception.code, 0, name)
            self.assertIn(f"usage: herdr-lane {name}", out.getvalue())
        # Each `from .module import name` the dispatcher runs names a real module and attribute.
        dispatched = [node for node in ast.walk(ast.parse((self.LIB / "cli.py").read_text()))
                      if isinstance(node, ast.ImportFrom) and node.level and node.col_offset > 0]
        self.assertGreater(len(dispatched), 15)
        for node in dispatched:
            module = sys.modules[f"mux_lane.{node.module}"]
            for alias in node.names:
                self.assertTrue(hasattr(module, alias.name), f"mux_lane.{node.module}.{alias.name}")


class NeutralEnvNameTests(unittest.TestCase):
    """Every lane setting is LANE_<X> with the permanent alias HERDR_LANE_<X>, the neutral name winning; the
    call bound is one setting under four names. The Herdr engine side (scripts/test_lane_rex.py has Rex's)."""

    CALL_NAMES = ("LANE_CALL_S", "MUX_CALL_S", "HERDR_LANE_CALL_S", "HERDR_CALL_S")

    def only(self, values: dict[str, str], *names: str):
        """os.environ without `names` (and the call-bound names), plus `values`, until the test ends."""
        patch = unittest.mock.patch.dict(os.environ)
        patch.start()
        self.addCleanup(patch.stop)
        for name in (*names, *self.CALL_NAMES):
            os.environ.pop(name, None)
        os.environ.update(values)

    def cases(self, suffix: str) -> list[tuple[dict[str, str], str]]:
        """Each name alone, then both set (the neutral one wins): (environment, the value read)."""
        neutral, alias = f"LANE_{suffix}", f"HERDR_LANE_{suffix}"
        return [({neutral: "7"}, "7"), ({alias: "8"}, "8"), ({neutral: "7", alias: "8"}, "7")]

    def test_config_constants_read_the_neutral_name_first(self) -> None:
        for attribute, suffix in (("IDLE_GRACE_S", "IDLE_GRACE_S"), ("PRUNE_DAYS", "PRUNE_DAYS"),
                                  ("WATCH_POLL_S", "WATCH_POLL_S"), ("LOCK_TIMEOUT_S", "LOCK_TIMEOUT_S"),
                                  ("CODEX_QUEUE_TIMEOUT_S", "CODEX_QUEUE_TIMEOUT_S")):
            for env, value in self.cases(suffix):
                with self.subTest(attribute=attribute, env=env), unittest.mock.patch.dict(os.environ):
                    for name in (f"LANE_{suffix}", f"HERDR_LANE_{suffix}"):
                        os.environ.pop(name, None)
                    self.assertEqual(getattr(lane_module("config", **env), attribute), float(value))

    def test_the_call_bound_is_one_setting_under_four_names(self) -> None:
        for name in self.CALL_NAMES:
            with self.subTest(alone=name), unittest.mock.patch.dict(os.environ):
                for other in self.CALL_NAMES:
                    os.environ.pop(other, None)
                self.assertEqual(lane_module("config", **{name: "3"}).HERDR_CALL_S, 3.0)
        # The first set wins: LANE_CALL_S, MUX_CALL_S, then the aliases.
        for env, value in (({"LANE_CALL_S": "1", "MUX_CALL_S": "2", "HERDR_LANE_CALL_S": "3", "HERDR_CALL_S": "4"}, 1),
                           ({"MUX_CALL_S": "2", "HERDR_LANE_CALL_S": "3", "HERDR_CALL_S": "4"}, 2),
                           ({"HERDR_LANE_CALL_S": "3", "HERDR_CALL_S": "4"}, 3), ({}, 60)):
            with self.subTest(env=env), unittest.mock.patch.dict(os.environ):
                for other in self.CALL_NAMES:
                    os.environ.pop(other, None)
                self.assertEqual(lane_module("config", **env).HERDR_CALL_S, float(value))

    def test_runtime_readers_take_the_neutral_name_first(self) -> None:
        processes, autoprune, state, ledger = (lane_module("processes"), lane_module("autoprune"),
                                               lane_module("state"), lane_module("ledger"))
        readers = (("CODEX_QUEUE_TIMEOUT_S", processes.codex_queue_timeout), ("LOCK_TIMEOUT_S", state.lock_timeout),
                   ("FLUSH_TIMEOUT_S", ledger.flush_timeout), ("FLUSHER_TIMEOUT_S", ledger.flusher_timeout))
        for suffix, reader in readers:
            for env, value in self.cases(suffix):
                with self.subTest(suffix=suffix, env=env):
                    self.only(env, f"LANE_{suffix}", f"HERDR_LANE_{suffix}", "LANE_LOCK_TIMEOUT_S",
                              "HERDR_LANE_LOCK_TIMEOUT_S")
                    self.assertEqual(reader(), float(value))
        for env, enabled in (({"LANE_AUTO_PRUNE": "0"}, False), ({"HERDR_LANE_AUTO_PRUNE": "0"}, False),
                             ({"LANE_AUTO_PRUNE": "1", "HERDR_LANE_AUTO_PRUNE": "0"}, True), ({}, True)):
            with self.subTest(env=env):
                self.only(env, "LANE_AUTO_PRUNE", "HERDR_LANE_AUTO_PRUNE")
                self.assertIs(autoprune.enabled(), enabled)
        ignored = {signal.SIGINT: signal.getsignal(signal.SIGINT), signal.SIGQUIT: signal.getsignal(signal.SIGQUIT)}
        for number in ignored:
            signal.signal(number, signal.SIG_IGN)  # as `... &` in a non-interactive shell starts it
        try:
            for env, refused in (({}, True), ({"LANE_ASYNC_OK": "1"}, False), ({"HERDR_LANE_ASYNC_OK": "1"}, False),
                                 ({"LANE_ASYNC_OK": "0", "HERDR_LANE_ASYNC_OK": "1"}, True)):
                with self.subTest(env=env):
                    self.only(env, "LANE_ASYNC_OK", "HERDR_LANE_ASYNC_OK")
                    self.assertIs(processes.async_list(), refused)
        finally:
            for number, handler in ignored.items():
                signal.signal(number, handler)

    def test_a_wedged_herdr_is_bounded_by_each_call_name(self) -> None:
        slow = Path(tempfile.mkdtemp(prefix="lane env names "))
        self.addCleanup(shutil.rmtree, slow, True)
        (slow / "herdr").write_text("#!/bin/sh\nexec sleep 20\n")
        (slow / "herdr").chmod(0o755)
        self.only({"PATH": f"{slow}{os.pathsep}{os.environ['PATH']}"})
        for env in ({"LANE_CALL_S": "0.5"}, {"MUX_CALL_S": "0.5"}, {"HERDR_LANE_CALL_S": "0.5"},
                    {"HERDR_CALL_S": "0.5"}, {"LANE_CALL_S": "0.5", "HERDR_LANE_CALL_S": "60"},
                    {"MUX_CALL_S": "0.5", "HERDR_CALL_S": "60"}):
            with self.subTest(env=env):
                api = lane_module("api", **env)
                started = time.monotonic()
                self.assertEqual(api.herdr("agent", "get", "x"), (None, "herdr_unresponsive"))
                self.assertLess(time.monotonic() - started, 10)

    def test_lane_help_names_the_neutral_settings(self) -> None:
        script = ("import sys; sys.path.insert(0, sys.argv[1]); sys.dont_write_bytecode = True\n"
                  "from mux_lane import ctx, texts\nctx.TOOL = sys.argv[2]\n"
                  "print(texts.tool_words(texts.TOPICS['state']))\n")
        shown = {}
        for tool in ("herdr-lane", "lane"):
            done = subprocess.run([sys.executable, "-c", script, str(ROOT / "mux/lib"), tool], capture_output=True,
                                  text=True, timeout=60, env={**os.environ, "PYTHONDONTWRITEBYTECODE": "1"})
            self.assertEqual(done.returncode, 0, done.stderr)
            shown[tool] = done.stdout
        self.assertIn("plus HERDR_LANE_CALL_S, default", shown["herdr-lane"])
        self.assertIn("plus LANE_CALL_S, default", shown["lane"])
        self.assertIn("unless LANE_AUTO_PRUNE=0", shown["lane"])
        for text in shown.values():  # the rule itself reads the same under both names
            self.assertIn("read as LANE_<X>, else as its permanent alias\nHERDR_LANE_<X>", text)

    def test_lane_tool_words_uses_lane_heavy_in_briefs_and_help(self) -> None:
        # carbon-a #7: under neutral `lane`, briefs and help name `lane-heavy` / `LANE_HEAVY_`, not `herdr-heavy`.
        script = (
            "import json, sys; sys.path.insert(0, sys.argv[1]); sys.dont_write_bytecode = True\n"
            "from mux_lane import ctx, texts\n"
            "ctx.TOOL = sys.argv[2]\n"
            "print(json.dumps({\n"
            "    'rules': texts.tool_words(texts.STANDING_RULES),\n"
            "    'start': texts.tool_words(texts.COMMAND_HELP['start']),\n"
            "    'env': texts.tool_words('HERDR_HEAVY_LANE_BUDGET'),\n"
            "}))\n"
        )
        shown = {}
        for tool in ("herdr-lane", "lane"):
            done = subprocess.run([sys.executable, "-c", script, str(ROOT / "mux/lib"), tool], capture_output=True,
                                  text=True, timeout=60, env={**os.environ, "PYTHONDONTWRITEBYTECODE": "1"})
            self.assertEqual(done.returncode, 0, done.stderr)
            shown[tool] = json.loads(done.stdout)
        self.assertIn("as `lane-heavy <command>`", shown["lane"]["rules"])
        self.assertNotIn("herdr-heavy", shown["lane"]["rules"])
        self.assertIn("lane-heavy", shown["lane"]["start"])
        self.assertNotIn("herdr-heavy", shown["lane"]["start"])
        self.assertEqual(shown["lane"]["env"], "LANE_HEAVY_LANE_BUDGET")
        self.assertIn("as `herdr-heavy <command>`", shown["herdr-lane"]["rules"])


NO_AUTO_PRUNE = no_auto_prune()


def setUpModule() -> None:
    NO_AUTO_PRUNE.start()
    hygiene.install()


def tearDownModule() -> None:
    NO_AUTO_PRUNE.stop()
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
