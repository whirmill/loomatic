#!/usr/bin/env python3
"""git-ff-default against real temporary repositories with a local bare origin."""
from __future__ import annotations

import importlib.machinery
import importlib.util
import json
import os
import subprocess
import sys
import tempfile
import unittest
import unittest.mock
from pathlib import Path

ROOT = Path(__file__).resolve().parents[4]
TOOL = ROOT / "tools/mux/bin/git-ff-default"
FAKE_HERDR = """#!/bin/sh
[ "$*" = "pane list" ] || exit 2
if [ -n "$FAKE_HERDR_DOWN" ]; then
  echo '{"error": {"code": "timeout", "message": "no answer"}}'; exit 1
fi
if [ ! -f "$FAKE_PANES" ]; then
  echo '{"error": {"code": "server_not_running", "message": "no herdr server"}}'; exit 1
fi
printf '{"result": {"panes": %s}}\\n' "$(cat "$FAKE_PANES")"
"""


# A stand-in for rex 1.0.1 (shapes and errors read from a real one): `rex --autostart=false ls --json` prints
# {"sessions": [{session_id, label}]}; `block ls -s SESSION --json --short=false` prints {"blocks": [...]}, and
# `block ls -A --json` exits 2 ("--json requires one session"), as the real one does; `block call -b B pwd`
# prints {"pwd": URL or path, "owner": ...}, or {} before the shell reported one. $FAKE_REX is its state:
# {"exit": status for every call, "ls": raw stdout for block ls, "blocks": [...] (each may name its "session",
# default session:01), "sessions": [...], "pwd": {block: result or {"exit": N}}}; every call is logged.
FAKE_REX = """#!{python}
import json, os, sys
argv = sys.argv[1:]
with open(os.environ["FAKE_REX_LOG"], "a") as log:
    log.write(json.dumps(argv) + "\\n")
assert argv[0] == "--autostart=false", argv
state = json.load(open(os.environ["FAKE_REX"]))
if state.get("exit") is not None:
    print("Error: could not reach the Rex server", file=sys.stderr)
    sys.exit(state["exit"])
if argv[1:] == ["ls", "--json"]:
    sessions = state.get("sessions") or [{{"session_id": "session:01", "label": "main"}}]
    print(json.dumps({{"sessions": sessions}}))
    sys.exit(0)
if argv[1:3] == ["block", "ls"] and "-A" in argv and "--json" in argv:
    print("Error: rex block ls --json requires one session. Pass -s SESSION", file=sys.stderr)
    sys.exit(2)
if argv[1:4] == ["block", "ls", "-s"] and argv[5:] == ["--json", "--short=false"]:
    rows = [row for row in state["blocks"] if row.get("session", "session:01") == argv[4]]
    print(state["ls"] if "ls" in state else json.dumps({{"blocks": rows}}))
    sys.exit(0)
if argv[1:3] == ["block", "call"] and argv[3] == "-b" and argv[5:] == ["pwd"]:
    known = {{row["block_id"] for row in state["blocks"]}}
    if argv[4] not in known:
        print(f'Error: block target "{{argv[4]}}" not found', file=sys.stderr)
        sys.exit(3)
    result = state.get("pwd", {{}}).get(argv[4], {{}})
    if "exit" in result:
        sys.exit(result["exit"])
    print(json.dumps(result))
    sys.exit(0)
sys.exit(2)
"""


class GitFfDefaultTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.base = Path(self.tmp.name).resolve()
        self.home = self.base / "home"
        self.home.mkdir()
        fake_bin = self.base / "bin"
        fake_bin.mkdir()
        (fake_bin / "herdr").write_text(FAKE_HERDR)
        (fake_bin / "herdr").chmod(0o755)
        self.panes = self.base / "panes.json"  # absent: no Herdr server running
        self.rex_state = self.base / "rex.json"
        self.rex_log = self.base / "rex.log"
        self.state = self.base / "state"
        self.env = {"PATH": f"{fake_bin}:{os.environ['PATH']}", "HOME": str(self.home), "GIT_CONFIG_NOSYSTEM": "1",
                    "FAKE_PANES": str(self.panes), "XDG_STATE_HOME": str(self.state),
                    "FAKE_REX": str(self.rex_state), "FAKE_REX_LOG": str(self.rex_log),
                    "GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.invalid", "GIT_COMMITTER_NAME": "t",
                    "GIT_COMMITTER_EMAIL": "t@example.invalid"}
        self.origin = self.base / "origin.git"
        self.upstream = self.base / "upstream"  # where "colleagues" push from
        self.clone = self.home / "Sources/o/r"
        self.git("init", "-q", "--bare", "-b", "main", str(self.origin), cwd=self.base)
        self.git("clone", "-q", str(self.origin), str(self.upstream), cwd=self.base)
        self.commit(self.upstream, "a.txt", "one\n")
        self.git("push", "-q", "origin", "main", cwd=self.upstream)
        self.git("clone", "-q", str(self.origin), str(self.clone), cwd=self.base)

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def git(self, *args: str, cwd: Path | None = None) -> str:
        return subprocess.run(["git", *args], cwd=cwd or self.clone, env=self.env, capture_output=True,
                              text=True, check=True).stdout.strip()

    def commit(self, where: Path, name: str, text: str) -> str:
        (where / name).write_text(text)
        self.git("add", name, cwd=where)
        self.git("commit", "-qm", f"edit {name}", cwd=where)
        return self.git("rev-parse", "HEAD", cwd=where)

    def advance(self, n: int = 1) -> str:
        for _ in range(n):
            self.pushed = getattr(self, "pushed", 0) + 1
            head = self.commit(self.upstream, f"up{self.pushed}.txt", f"{self.pushed}\n")
        self.git("push", "-q", "origin", "main", cwd=self.upstream)
        return head

    def run_tool(self, *args: str, cwd: Path | None = None, **env: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run([sys.executable, str(TOOL), *args], cwd=cwd or self.base, env={**self.env, **env},
                              capture_output=True, text=True, timeout=60)

    def record(self, folder: str, name: str, **data: object) -> None:
        (self.state / folder / name).parent.mkdir(parents=True, exist_ok=True)
        (self.state / folder / name).write_text(json.dumps(data))

    def install_rex(self, where: Path | None = None, **state: object) -> Path:
        """A fake rex at where (default: the home's ~/.local/bin/rex shim), with this state."""
        where = where or self.home / ".local/bin"
        where.mkdir(parents=True, exist_ok=True)
        (where / "rex").write_text(FAKE_REX.format(python=sys.executable))
        (where / "rex").chmod(0o755)
        self.rex(**state)
        return where / "rex"

    def rex(self, **state: object) -> None:
        self.rex_state.write_text(json.dumps({"blocks": [], **state}))

    def rex_calls(self) -> list[list[str]]:
        calls = [json.loads(line) for line in self.rex_log.read_text().splitlines()] if self.rex_log.exists() else []
        self.rex_log.unlink(missing_ok=True)
        return calls

    @staticmethod
    def block(block: str, label: str = "shell", creator: str = "com.superlogical.terminal") -> dict:
        return {"block_id": block, "label": label, "creator_name": creator, "flavor": f"{creator}.shell",
                "host_id": "00000000-0000-4000-8000-000000000001", "placement": "placed", "window_id": "window:01"}

    def test_a_rex_block_in_the_checkout_holds_it_like_a_pane(self) -> None:
        before = self.git("rev-parse", "HEAD")
        self.advance()
        sub = self.clone / "sub dir"
        self.install_rex(blocks=[self.block("block:01a1-api", "api"), self.block("block:01a1-away"),
                                 self.block("block:01a1-fresh"), self.block("block:01a1-plain", "")],
                         pwd={"block:01a1-api": {"pwd": f"file://mac.local{sub}".replace(" ", "%20"),
                                                 "owner": {"pid": 42, "name": "zsh"}},
                              "block:01a1-away": {"pwd": f"file://mac.local{self.home}"},
                              "block:01a1-plain": {"pwd": str(self.clone)}})  # block:01a1-fresh: {} (none yet)
        result = self.run_tool(str(self.clone))
        self.assertEqual(result.stdout, "~/Sources/o/r: skipped (in use by rex block block:01a1-api (api), "
                                        "rex block block:01a1-plain; --force updates anyway)\n")
        self.assertEqual(self.git("rev-parse", "origin/main"), before)  # not even fetched
        calls = self.rex_calls()
        self.assertEqual(calls[0], ["--autostart=false", "ls", "--json"])
        self.assertEqual(calls[1], ["--autostart=false", "block", "ls", "-s", "session:01", "--json", "--short=false"])
        self.assertEqual(sorted(call[4] for call in calls[2:]),
                         ["block:01a1-api", "block:01a1-away", "block:01a1-fresh", "block:01a1-plain"])
        self.assertTrue(all(call[0] == "--autostart=false" for call in calls))  # never starts a server
        # Herdr panes and Rex blocks are listed together; --force asks neither.
        self.panes.write_text(json.dumps([{"pane_id": "w1:p3", "cwd": str(self.clone)}]))
        self.assertIn("(in use by pane w1:p3, rex block block:01a1-api (api), rex block block:01a1-plain;",
                      self.run_tool(str(self.clone)).stdout)
        self.rex_calls()
        self.assertIn("main fast-forwarded 1 commit", self.run_tool("--force", str(self.clone)).stdout)
        self.assertEqual(self.rex_calls(), [])

    def test_the_callers_own_block_other_kinds_and_failed_calls_do_not_count(self) -> None:
        self.advance()
        self.install_rex(blocks=[self.block("block:01a1-me"), self.block("block:01a1-gone"),
                                 self.block("block:01a1-web", creator="com.superlogical.browser")],
                         pwd={"block:01a1-me": {"pwd": str(self.clone)},
                              "block:01a1-gone": {"exit": 3},  # closed between the listing and the call
                              "block:01a1-web": {"pwd": str(self.clone)}})
        result = self.run_tool(str(self.clone), REX_BLOCK="block:01a1-me")
        self.assertEqual(result.stdout, "~/Sources/o/r: main fast-forwarded 1 commit (origin/main)\n")
        self.assertNotIn("block:01a1-web", json.dumps(self.rex_calls()))  # not a terminal: no pwd call
        # Without the caller's REX_BLOCK the same block holds the checkout.
        self.advance()
        self.assertIn("(in use by rex block block:01a1-me (shell);", self.run_tool(str(self.clone)).stdout)

    def test_an_unreachable_rex_is_a_note_never_a_hold(self) -> None:
        head = self.advance()
        self.install_rex(exit=4)  # rex: the server could not be reached
        result = self.run_tool(str(self.clone))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, "~/Sources/o/r: main fast-forwarded 1 commit (origin/main); note: Rex did not "
                                        "answer (the Rex server could not be reached), its blocks not counted\n")
        self.assertEqual(self.git("rev-parse", "HEAD"), head)
        self.assertEqual(len(self.rex_calls()), 1)
        for state, reason in (({"ls": "not json"}, "rex block ls output unreadable"),
                              ({"ls": "[]", "exit": 1}, "rex ls exit 1")):
            self.rex(**state)
            self.assertIn(f"main up to date (origin/main); note: Rex did not answer ({reason}), its blocks not "
                          "counted", self.run_tool(str(self.clone)).stdout)
        # Rex stops answering midway: the blocks it already reported still hold the checkout.
        self.rex(blocks=[self.block("block:01a1-in"), self.block("block:01a1-lost"), self.block("block:01a1-late")],
                 pwd={"block:01a1-in": {"pwd": str(self.clone)}, "block:01a1-lost": {"exit": 4}})
        self.assertIn("skipped (in use by rex block block:01a1-in (shell); --force updates anyway); note: Rex did "
                      "not answer (the Rex server could not be reached), its blocks not counted",
                      self.run_tool(str(self.clone)).stdout)
        self.assertNotIn("block:01a1-late", json.dumps(self.rex_calls()))
        self.rex(exit=4)
        # A Herdr pane still holds the checkout; the note rides along.
        self.advance()
        self.panes.write_text(json.dumps([{"pane_id": "w1:p3", "cwd": str(self.clone)}]))
        self.assertIn("skipped (in use by pane w1:p3; --force updates anyway); note: Rex did not answer",
                      self.run_tool(str(self.clone)).stdout)
        # A checkout skipped before the in-use check never asks Rex, so it carries no note.
        self.git("switch", "-q", "-c", "feat/y")
        self.rex_calls()
        self.assertEqual(self.run_tool(str(self.clone)).stdout, "~/Sources/o/r: skipped (on branch feat/y, default main)\n")
        self.assertEqual(self.rex_calls(), [])

    def test_no_rex_installed_is_silent_and_rex_bin_dir_is_the_fallback(self) -> None:
        self.advance()
        shim = self.home / ".local/bin/rex"
        shim.parent.mkdir(parents=True)
        shim.write_text("#!/bin/sh\necho 'rex: no Rex CLI found' >&2\nexit 127\n")  # the managed shim, no Rex
        shim.chmod(0o755)
        self.assertEqual(self.run_tool(str(self.clone)).stdout,
                         "~/Sources/o/r: main fast-forwarded 1 commit (origin/main)\n")
        shim.unlink()
        rex_bin = self.base / "rex bin"
        self.install_rex(rex_bin, blocks=[self.block("block:01a1-x")], pwd={"block:01a1-x": {"pwd": str(self.clone)}})
        self.advance()
        self.assertIn("in use by rex block block:01a1-x", self.run_tool(str(self.clone), REX_BIN_DIR=str(rex_bin)).stdout)
        self.assertIn("main fast-forwarded 1 commit", self.run_tool(str(self.clone)).stdout)  # no CLI resolves

    def test_rex_path_reads_urls_and_plain_paths(self) -> None:
        loader = importlib.machinery.SourceFileLoader("git_ff_default_paths", str(TOOL))
        tool = importlib.util.module_from_spec(importlib.util.spec_from_loader(loader.name, loader))
        written, sys.dont_write_bytecode = sys.dont_write_bytecode, True
        try:
            loader.exec_module(tool)
        finally:
            sys.dont_write_bytecode = written
        self.assertEqual(tool.rex_path({"pwd": "file://mac.local/Users/me/My%20src", "owner": None}),
                         "/Users/me/My src")
        self.assertEqual(tool.rex_path({"pwd": "file:///srv/x"}), "/srv/x")
        self.assertEqual(tool.rex_path({"pwd": "/srv/plain"}), "/srv/plain")
        self.assertEqual(tool.rex_path("file://h/srv/bare"), "/srv/bare")
        for empty in ({}, {"pwd": ""}, None, [], {"pwd": "relative/dir"}, {"owner": {"pid": 1, "name": "zsh"}}):
            self.assertIsNone(tool.rex_path(empty), empty)

    def test_a_checkout_in_use_by_a_lane_or_service_is_skipped_before_any_fetch(self) -> None:
        before = self.git("rev-parse", "HEAD")
        self.advance()
        self.panes.write_text(json.dumps([{"pane_id": "w1:p2", "label": "review-x", "cwd": str(self.home)},
                                          {"pane_id": "w1:p4", "label": "svc-web", "cwd": "/"}]))
        self.record("lane", "review-x/.meta/lane.json", pane_id="w1:p2", cwd=str(self.clone))
        self.record("lane", "remote/.meta/lane.json", pane_id="w1:p2", cwd=str(self.clone), machine="box2")
        self.record("lane", "closed/.meta/lane.json", pane_id="w1:p9", cwd=str(self.clone))  # its pane is gone
        self.record("herdr-service", "web.json", pane_id="w9:p9", cwd=str(self.clone / "sub"))  # moved: its label
        result = self.run_tool(str(self.clone))
        self.assertEqual(result.stdout, "~/Sources/o/r: skipped (in use by lane review-x, service web; "
                                        "--force updates anyway)\n")
        self.assertEqual(self.git("rev-parse", "HEAD"), before)
        self.assertEqual(self.git("rev-parse", "origin/main"), before)  # not even fetched
        forced = self.run_tool("--force", str(self.clone))
        self.assertIn("main fast-forwarded 1 commit", forced.stdout)
        # Without a Herdr server, records are stale; without an answer, they count.
        self.advance()
        self.panes.unlink()
        self.assertIn("main fast-forwarded 1 commit", self.run_tool(str(self.clone)).stdout)
        self.advance()
        down = self.run_tool(str(self.clone), FAKE_HERDR_DOWN="1")
        self.assertIn("skipped (in use by lane closed (Herdr did not answer), lane review-x (Herdr did not answer), "
                      "service web (Herdr did not answer);", down.stdout)

    def test_rex_lane_and_service_records_hold_the_checkout_like_herdr_ones(self) -> None:
        # A Rex lane's start record (backend rex, its block as pane_id) and a Rex mux-service record (block_id):
        # live while Rex lists their block, even before its shell reported a directory; listed once, by record.
        before = self.git("rev-parse", "HEAD")
        self.advance()
        self.record("lane", "rex-lane/.meta/lane.json", backend="rex", pane_id="block:01a1-lane", cwd=str(self.clone))
        self.record("lane", "rex-closed/.meta/lane.json", backend="rex", pane_id="block:01a1-gone", cwd=str(self.clone))
        self.record("lane", "rex-me/.meta/lane.json", backend="rex", pane_id="block:01a1-me", cwd=str(self.clone))
        self.record("mux-service/rex", "web.json", block_id="block:01a1-web", cwd=str(self.clone / "sub"),
                    command=["serve"])
        self.record("mux-service/rex", "old.json", block_id="block:01a1-web", cwd=str(self.clone), stopped_at=1)
        self.install_rex(blocks=[self.block("block:01a1-lane", "rex-lane"), self.block("block:01a1-web", "web"),
                                 self.block("block:01a1-me")],
                         pwd={"block:01a1-web": {"pwd": str(self.clone)}})  # the lane's block: none reported yet
        self.panes.write_text(json.dumps([]))  # a Herdr server that lists no pane never drops a Rex record
        result = self.run_tool(str(self.clone), REX_BLOCK="block:01a1-me")
        self.assertEqual(result.stdout, "~/Sources/o/r: skipped (in use by lane rex-lane, service web; "
                                        "--force updates anyway)\n")
        self.assertEqual(self.git("rev-parse", "origin/main"), before)  # not even fetched
        # Rex does not answer: its records hold the checkout, as Herdr's do when Herdr does not answer.
        self.rex(exit=4)
        down = self.run_tool(str(self.clone), REX_BLOCK="block:01a1-me").stdout
        self.assertIn("skipped (in use by lane rex-closed (Rex did not answer), lane rex-lane (Rex did not answer), "
                      "service web (Rex did not answer); --force updates anyway); note: Rex did not answer", down)
        # Rex answers and lists none of their blocks: stale records, as without Rex at all.
        self.rex(blocks=[])
        self.assertIn("main fast-forwarded 1 commit", self.run_tool(str(self.clone)).stdout)
        self.advance()
        (self.home / ".local/bin/rex").unlink()
        self.assertIn("main fast-forwarded 1 commit", self.run_tool(str(self.clone)).stdout)

    def test_a_stopped_spec_does_not_count_but_independent_live_panes_do(self) -> None:
        self.record("herdr-service", "web.json", cwd=str(self.clone), command=["serve"], stopped_at=1)
        self.advance()
        self.assertIn("main fast-forwarded 1 commit", self.run_tool(str(self.clone), FAKE_HERDR_DOWN="1").stdout)
        self.advance()
        self.panes.write_text(json.dumps([{"pane_id": "w1:p9", "label": "svc-web", "cwd": str(self.clone)}]))
        result = self.run_tool(str(self.clone))
        self.assertIn("skipped (in use by pane w1:p9 (svc-web);", result.stdout)
        self.assertNotIn("service web", result.stdout)
        self.record("herdr-service", "uncertain.json", cwd=str(self.clone), stopped_at="unknown")
        result = self.run_tool(str(self.clone), FAKE_HERDR_DOWN="1")
        self.assertIn("service uncertain (Herdr did not answer)", result.stdout)
        self.assertNotIn("service web", result.stdout)

    def test_record_readers_mirror_herdr_backend_lane_and_herdr_service(self) -> None:
        # Users.of reads lane start records and herdr-service records like their owners do (this tool is
        # installed on its own): same directories, same records kept or skipped.
        def load(name: str, path: Path):
            loader = importlib.machinery.SourceFileLoader(name, str(path))
            module = importlib.util.module_from_spec(importlib.util.spec_from_loader(name, loader))
            loader.exec_module(module)
            return module

        written, sys.dont_write_bytecode = sys.dont_write_bytecode, True  # no __pycache__ in the sources
        sys.path.insert(0, str(ROOT / "tools/mux/lib"))
        try:
            tool, service = load("git_ff_default", TOOL), load("herdr_service", ROOT / "tools/mux/bin/herdr-service")
            state = importlib.import_module("mux_lane.state")
        finally:
            sys.path.remove(str(ROOT / "tools/mux/lib"))
            sys.dont_write_bytecode = written
        top = str(self.clone)
        # Each lane's start record in its lane directory (#234, 13d); g.lane, a flat record of the previous layout,
        # is read by neither, nor a record in a directory no lane can be named (.pane/, Upper/).
        for name, data in (("a/.meta/lane.json", {"pane_id": "w1:p1", "cwd": top}),
                           ("b/.meta/lane.json", {"cwd": top, "machine": "m"}), ("c/.meta/lane.json", "{broken"),
                           ("d/.meta/lane.json", [top]), ("e/.meta/lane.json", {"cwd": "/elsewhere"}),
                           ("f/.meta/lane.json", {"cwd": f"{top}/sub"}), ("g.lane", {"pane_id": "w1:p7", "cwd": top}),
                           (".pane/.meta/lane.json", {"cwd": top}), ("Upper/.meta/lane.json", {"cwd": top})):
            (self.state / "lane" / name).parent.mkdir(parents=True, exist_ok=True)
            (self.state / "lane" / name).write_text(data if isinstance(data, str) else json.dumps(data))
        for name, data in (("web.json", {"pane_id": "w1:p2", "cwd": f"{top}/sub"}), ("bad.json", "x"),
                           ("list.json", [top]), ("empty.json", {}), ("away.json", {"cwd": "/"})):
            (self.state / "herdr-service").mkdir(parents=True, exist_ok=True)
            (self.state / "herdr-service" / name).write_text(data if isinstance(data, str) else json.dumps(data))
        with unittest.mock.patch.dict(os.environ, {"XDG_STATE_HOME": str(self.state)}):
            users = tool.Users()
            users._panes = None  # Herdr did not answer: every record counts
            found = [entry.removesuffix(" (Herdr did not answer)") for entry in users.of(top, None)]
            lanes = [f"lane {lane}" for lane, data in state.lane_records(".lane")
                     if not data.get("machine") and tool.inside(data.get("cwd"), top)]
            services = [f"service {path.stem}" for path in sorted(service.record_dir().glob("*.json"))
                        if (data := service.read_record(path.stem)) and tool.inside(data.get("cwd"), top)]
        self.assertEqual(found, [*lanes, *services])
        self.assertEqual(found, ["lane a", "lane f", "service web"])
        # Rex mux-service's records: the directory its store keeps them in.
        written, sys.dont_write_bytecode = sys.dont_write_bytecode, True
        sys.path.insert(0, str(ROOT / "tools/mux/lib"))
        try:
            rex_service = importlib.import_module("mux_rex.service")
        finally:
            sys.path.remove(str(ROOT / "tools/mux/lib"))
            sys.dont_write_bytecode = written
        self.assertEqual("/".join(rex_service.ENTRY.state_parts), "mux-service/rex")
        self.assertIn('"mux-service/rex"', TOOL.read_text())

    def test_another_pane_in_the_checkout_counts_the_caller_never_does(self) -> None:
        worktree = self.base / "r.feat"
        self.git("worktree", "add", "-q", "-b", "feat/x", str(worktree))
        self.advance()
        self.panes.write_text(json.dumps([
            {"pane_id": "w1:p1", "cwd": str(self.clone)},  # the caller's own pane
            {"pane_id": "w1:p3", "label": "notes", "cwd": str(self.home), "foreground_cwd": str(self.clone / "a.txt")},
            {"pane_id": "w1:p5", "cwd": str(worktree)}]))  # in a linked worktree: not the primary checkout
        self.assertEqual(self.run_tool(cwd=self.clone, HERDR_PANE_ID="w1:p1").stdout,
                         "~/Sources/o/r: skipped (in use by pane w1:p3 (notes); --force updates anyway)\n")
        self.panes.write_text(json.dumps([{"pane_id": "w1:p1", "cwd": str(self.clone)}]))
        # A coordinator standing in the primary checkout starts a lane in a worktree: fresh main still works,
        # and so does the caller's own lane record.
        self.record("lane", "self/.meta/lane.json", pane_id="w1:p1", cwd=str(self.clone))
        lane = self.run_tool(str(worktree), cwd=self.clone, HERDR_PANE_ID="w1:p1")
        self.assertEqual(lane.stdout, "~/Sources/o/r: main fast-forwarded 1 commit (origin/main)\n")
        self.advance()
        self.assertIn("main fast-forwarded 1 commit", self.run_tool(cwd=self.clone, HERDR_PANE_ID="w1:p1").stdout)
    def test_fast_forwards_main_and_reports_count(self) -> None:
        head = self.advance(3)
        result = self.run_tool(str(self.clone))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, "~/Sources/o/r: main fast-forwarded 3 commits (origin/main)\n")
        self.assertEqual(self.git("rev-parse", "HEAD"), head)
        again = self.run_tool(str(self.clone))
        self.assertEqual(again.stdout, "~/Sources/o/r: main up to date (origin/main)\n")

    def test_worktree_and_subdirectory_map_to_the_primary_once(self) -> None:
        head = self.advance()
        worktree = self.base / "r.feat"
        self.git("worktree", "add", "-q", "-b", "feat/x", str(worktree))
        (self.clone / "sub").mkdir()
        result = self.run_tool(str(worktree), str(self.clone / "sub"), "--timeout", "30")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, "~/Sources/o/r: main fast-forwarded 1 commit (origin/main)\n")
        self.assertEqual(self.git("rev-parse", "HEAD"), head)
        self.assertNotEqual(self.git("rev-parse", "HEAD", cwd=worktree), head)  # the worktree's branch is untouched
        self.assertEqual(self.run_tool(cwd=worktree).stdout, "~/Sources/o/r: main up to date (origin/main)\n")

    def test_another_branch_checked_out_is_skipped_without_touching_main(self) -> None:
        before = self.git("rev-parse", "main")
        self.git("switch", "-q", "-c", "feat/y")
        self.advance()
        result = self.run_tool(str(self.clone))
        self.assertEqual(result.returncode, 0)
        self.assertEqual(result.stdout, "~/Sources/o/r: skipped (on branch feat/y, default main)\n")
        self.assertEqual(self.git("rev-parse", "main"), before)
        self.git("switch", "-q", "--detach")
        self.assertIn("skipped (detached HEAD)", self.run_tool(str(self.clone)).stdout)

    def test_unrelated_dirty_files_are_fine_a_conflicting_change_is_refused(self) -> None:
        head = self.advance()
        (self.clone / "local.txt").write_text("mine\n")
        (self.clone / "a.txt").write_text("dirty but untouched upstream\n")
        result = self.run_tool(str(self.clone))
        self.assertIn("main fast-forwarded 1 commit", result.stdout)
        self.assertEqual(self.git("rev-parse", "HEAD"), head)
        self.assertEqual((self.clone / "a.txt").read_text(), "dirty but untouched upstream\n")
        # Upstream now edits a.txt, which is dirty here: git refuses, nothing is stashed or reset.
        self.commit(self.upstream, "a.txt", "upstream edit\n")
        self.git("push", "-q", "origin", "main", cwd=self.upstream)
        result = self.run_tool(str(self.clone))
        self.assertEqual(result.returncode, 0)
        self.assertIn("skipped (git refused the fast-forward: error: Your local changes", result.stdout)
        self.assertEqual(self.git("rev-parse", "HEAD"), head)
        self.assertEqual((self.clone / "a.txt").read_text(), "dirty but untouched upstream\n")
        self.assertEqual(self.git("stash", "list"), "")

    def test_diverged_and_ahead(self) -> None:
        mine = self.commit(self.clone, "mine.txt", "x\n")
        self.assertEqual(self.run_tool(str(self.clone)).stdout,
                         "~/Sources/o/r: main up to date (origin/main, 1 local commit ahead)\n")
        self.advance()
        result = self.run_tool(str(self.clone))
        self.assertIn("skipped (main has diverged from origin/main: 1 local, 1 upstream)", result.stdout)
        self.assertEqual(self.git("rev-parse", "HEAD"), mine)

    def test_default_from_remote_head_when_origin_head_is_missing(self) -> None:
        self.git("remote", "set-head", "origin", "-d")
        head = self.advance()
        result = self.run_tool(str(self.clone))
        self.assertIn("main fast-forwarded 1 commit", result.stdout)
        self.assertEqual(self.git("rev-parse", "HEAD"), head)

    def test_fetch_failure_and_non_repositories_are_skips_with_exit_zero(self) -> None:
        self.git("remote", "set-url", "origin", str(self.base / "gone.git"))
        self.git("remote", "set-head", "origin", "main")
        result = self.run_tool(str(self.clone), str(self.base), str(self.base / "missing"))
        self.assertEqual(result.returncode, 0, result.stderr)
        lines = result.stdout.splitlines()
        self.assertEqual(len(lines), 3, lines)
        self.assertTrue(lines[0].startswith("~/Sources/o/r: skipped (fetch failed: "), lines)
        self.assertEqual(lines[1], f"{self.base}: skipped (not a git repository)")
        self.assertEqual(lines[2], f"{self.base / 'missing'}: skipped (no such path)")
        self.git("remote", "remove", "origin")
        self.assertIn("skipped (no origin remote)", self.run_tool(str(self.clone)).stdout)

    def test_usage_error_exits_two(self) -> None:
        self.assertEqual(self.run_tool("--timeout", "0").returncode, 2)
        self.assertEqual(self.run_tool("--bogus").returncode, 2)


if __name__ == "__main__":
    unittest.main()
