#!/usr/bin/env python3
"""forge-task start/track/status/open/ready/finish against a fake gh and wt, with real git repositories and bare remotes."""
from __future__ import annotations

import importlib
import importlib.util
import json
import os
import shlex
import shutil
import signal
import subprocess
import sys
import tempfile
import time
import tomllib
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest import mock
from gate_python import system_path

ROOT = Path(__file__).resolve().parents[3]
TOOL = ROOT / "tools/forge/lib/forge_task.py"
FAKE_GH = r'''#!/usr/bin/env python3
import json, os, re, subprocess, sys
args = sys.argv[1:]
with open(os.environ["FAKE_LOG"], "a") as log:
    log.write(json.dumps(args) + "\n")
path = os.environ["FAKE_STATE"]
state = json.load(open(path))
def opt(name):
    return args[args.index(name) + 1] if name in args else None
def save():
    json.dump(state, open(path, "w"))
def out(value):
    print(json.dumps(value))
base = "https://github.com/o/r"
HINT = """hint: if you need to wait for the checks of this pull request to finish before continuing, use this instead of polling:
    gh event listen --resource o/r#9 --event checks
  - It prints the first event as a JSON line on stdout and exits; run it again to wait for the next one.
  - Add `--timeout` to stop waiting after a while, for example `--timeout 30m`; it then exits with status 8.
  - It misses changes made before it starts, so read the checks once it is running.
  - See `gh event listen --help` for other event types.
  - Event subscriptions are in preview and may not be enabled for your account.
"""
cmd = " ".join(args[:2])
if cmd == "repo view":
    out(state["repo"])
elif cmd == "api graphql":
    query = opt("-f")[len("query="):]
    var = dict(a.split("=", 1) for a in args[args.index("-f") + 3::2])
    if "mergeQueueEntry" in query:
        entry = {"state": "QUEUED", "position": 1} if state.get("queued") else None
        out({"data": {"repository": {"pullRequest": {"mergeQueueEntry": entry}}}})
    elif "addProjectV2ItemById" in query:
        state["status"].setdefault("ITEM_" + var["content"], None)
        save()
        out({"data": {"addProjectV2ItemById": {"item": {"id": "ITEM_" + var["content"]}}}})
    elif "projectItems" in query:
        names = {o["id"]: o["name"] for p in state["projects"] for o in p["field"]["options"]}
        item = "ITEM_I_" + var["number"]
        nodes = [{"id": item, "project": {"id": "PVT_1"},
                  "fieldValueByName": {"name": names[state["status"][item]]} if state["status"][item] else None}
                 ] if item in state["status"] else []
        out({"data": {"repository": {"issue": {"projectItems": {"nodes": nodes}}}}})
    elif "updateProjectV2ItemFieldValue" in query:
        state["status"][var["item"]] = var["option"]
        save()
        out({"data": {"updateProjectV2ItemFieldValue": {"projectV2Item": {"id": var["item"]}}}})
    else:
        out({"data": {"repository": {"projectsV2": {"nodes": state["projects"]}}}})
elif cmd == "issue view":
    out(state["issues"][args[2]])
elif cmd == "issue list":
    found = [{"number": i["number"], "title": i["title"]} for i in state["issues"].values() if i["state"] == "OPEN"]
    # GitHub's search reads a title as query syntax: a Conventional Commit scope, quotes or a qualifier in it
    # find nothing (checked on this repository: `chore(nvim): bump ... in:title` misses the existing issue).
    query = opt("--search") or ""
    if re.search(r'[()"]|(^|\s)-\w|\b(label|is):', query):
        found = []
    out(found[:int(opt("--limit") or 30)])
elif cmd == "api --paginate" and "/actions/runs" in args[2]:
    # The head's workflow runs and a run's jobs, two items per page as gh prints them (one JSON page after another).
    if state.get("runs_error"):
        print("HTTP 502: Bad Gateway", file=sys.stderr); sys.exit(1)
    jobs_of = re.search(r"/actions/runs/(\d+)/jobs", args[2])
    if jobs_of:
        key, items = "jobs", next(r for r in state["runs"] if str(r["id"]) == jobs_of[1])["jobs"]
    else:
        key, items = "workflow_runs", [{k: v for k, v in r.items() if k != "jobs"} for r in state["runs"]]
    total = state.get("runs_total", len(items)) if key == "workflow_runs" else len(items)
    for start in range(0, max(len(items), 1), 2):
        print(json.dumps({"total_count": total, key: items[start:start + 2]}))
elif cmd == "api --paginate":
    print("\n".join(state.get("milestones", [])))
elif cmd == "issue create":
    number = state["next"]; state["next"] += 1
    state["issues"][str(number)] = {"id": f"I_{number}", "number": number, "title": opt("--title"),
                                    "url": f"{base}/issues/{number}", "state": "OPEN", "body": open(opt("--body-file")).read(),
                                    "milestone": {"title": opt("--milestone")} if opt("--milestone") else None}
    save(); print(f"{base}/issues/{number}")
elif cmd == "issue edit":
    state["issues"][args[2]]["milestone"] = {"title": opt("--milestone")}; save()
elif cmd == "issue comment":
    state["comments"].append([args[2], opt("--body")]); save()
elif cmd == "issue close":
    state["issues"][args[2]]["state"] = "CLOSED"; save()
elif cmd == "pr list":
    out([p for p in state["prs"].values() if p["headRefName"] == opt("--head") and p["state"] == "OPEN"
         and opt("--base") in (None, p["baseRefName"])])
elif cmd == "pr create":
    number = state["next"]; state["next"] += 1
    body = open(opt("--body-file")).read()
    head = subprocess.run(["git", "--git-dir", state["bare"], "rev-parse", "refs/heads/" + opt("--head")],
                          capture_output=True, text=True).stdout.strip()
    closing = [{"id": f"I_{n}", "number": int(n), "repository": {"name": "r", "owner": {"login": "o"}}}
               for n in re.findall(r"Closes #(\d+)", body)]
    state["prs"][str(number)] = {"number": number, "url": f"{base}/pull/{number}", "state": "OPEN", "isDraft": "--draft" in args,
                                 "headRefOid": head, "headRefName": opt("--head"), "baseRefName": opt("--base"), "body": body,
                                 "title": opt("--title"), "mergeCommit": None, "closingIssuesReferences": closing,
                                 "reviewDecision": "", "mergeable": "MERGEABLE"}
    save(); print(f"{base}/pull/{number}")
elif cmd == "pr view":
    out(state["prs"][args[2]])
elif cmd == "pr ready":
    state["prs"][args[2]]["isDraft"] = False; save()
elif cmd == "pr checks":
    if state["checks"] == "garbage":
        print("not json"); print(HINT + "boom", file=sys.stderr); sys.exit(1)
    if state["checks"] is None:
        print("no checks reported on the 'x' branch", file=sys.stderr); sys.exit(1)
    out(state["checks"])
    sys.exit(8 if any(c["bucket"] == "pending" for c in state["checks"]) else
             1 if any(c["bucket"] != "pass" for c in state["checks"]) else 0)
elif cmd == "pr merge":
    pr = state["prs"][args[2]]
    if opt("--match-head-commit") != pr["headRefOid"]:
        print("head moved", file=sys.stderr); sys.exit(1)
    if state["merge_result"] == "QUEUED":
        state["queued"] = True
    if state["merge_result"] == "MERGED":
        git = ["git", "--git-dir", state["bare"]]
        tree = subprocess.run(git + ["rev-parse", pr["headRefOid"] + "^{tree}"], capture_output=True, text=True).stdout.strip()
        base_ref = "refs/heads/" + pr["baseRefName"]
        commit = subprocess.run(git + ["commit-tree", tree, "-p", base_ref, "-p", pr["headRefOid"], "-m", "Merge"],
                                capture_output=True, text=True, check=True).stdout.strip()
        subprocess.run(git + ["update-ref", base_ref, commit], check=True)
        pr["state"], pr["mergeCommit"] = "MERGED", {"oid": commit}
        # GitHub closes the linked issues only on a merge into the default branch.
        if state["autoclose"] and pr["baseRefName"] == state["repo"]["defaultBranchRef"]["name"]:
            for issue in pr["closingIssuesReferences"]:
                state["issues"][str(issue["number"])]["state"] = "CLOSED"
    save()
else:
    print("fake gh: unsupported " + " ".join(args), file=sys.stderr); sys.exit(2)
'''
FAKE_WT = r'''#!/usr/bin/env python3
import json, os, subprocess, sys
args = sys.argv[1:]
with open(os.environ["FAKE_LOG"], "a") as log:
    log.write(json.dumps(["wt", *args]) + "\n")
cwd, rest = args[1], args[2:]
branch = rest[-1]
listing = subprocess.run(["git", "worktree", "list", "--porcelain"], cwd=cwd, capture_output=True, text=True).stdout
path = None
for block in listing.split("\n\n"):
    if f"branch refs/heads/{branch}" in block:
        path = block.splitlines()[0][len("worktree "):]
subprocess.run(["git", "worktree", "remove", path], cwd=cwd, check=True)
if "--no-delete-branch" not in rest:
    subprocess.run(["git", "branch", "-d", branch], cwd=cwd, capture_output=True)
'''
FAKE_HERDR = r'''#!/usr/bin/env python3
import json, os, sys
args = sys.argv[1:]
with open(os.environ["FAKE_LOG"], "a") as log:
    log.write(json.dumps(["herdr", *args]) + "\n")
if args != ["machine", "list", "--json"]:
    print("fake herdr: unsupported " + " ".join(args), file=sys.stderr); sys.exit(2)
path = os.environ["FAKE_MACHINES"]
print(open(path).read() if os.path.exists(path) else "[]")
'''
# rex hosts --json --autostart=false ...: FAKE_REX_HOSTS's hosts, none without it (the shape of rex 1.0.1).
FAKE_REX = r'''#!/usr/bin/env python3
import json, os, sys
args = sys.argv[1:]
with open(os.environ["FAKE_LOG"], "a") as log:
    log.write(json.dumps(["rex", *args]) + "\n")
if args[:3] != ["hosts", "--json", "--autostart=false"]:
    print("fake rex: unsupported " + " ".join(args), file=sys.stderr); sys.exit(2)
path = os.environ["FAKE_REX_HOSTS"]
hosts = json.load(open(path)) if os.path.exists(path) else None
if isinstance(hosts, list):  # each host nested under "host", as rex 1.0.1 prints it
    hosts = [{"host": row, "from": "home", "held": False} for row in hosts]
print(json.dumps({"home": {"label": "", "endpoint": "unix:///tmp/rex.sock", "this_machine": True},
                  "hash": "h", "hosts": hosts}))
'''
# ssh <options> <target> <command>: runs the command here with the target's HOME (and its
# PATH, with or without git-ff-default, and its "env"); an unknown target is unreachable. Paths listed in
# the target's "absent" do not exist there (another machine's disk): they are rewritten.
FAKE_SSH = r'''#!/usr/bin/env python3
import json, os, shlex, subprocess, sys
args = sys.argv[1:]
with open(os.environ["FAKE_LOG"], "a") as log:
    log.write(json.dumps(["ssh", *args]) + "\n")
target, command = args[-2], args[-1]
path = os.environ["FAKE_SSH_HOSTS"]
hosts = json.load(open(path)) if os.path.exists(path) else {}
if target not in hosts:
    print(f"ssh: connect to host {target} port 22: Connection refused", file=sys.stderr); sys.exit(255)
env = {**os.environ, "HOME": hosts[target]["home"], "PATH": hosts[target]["path"]}
env.pop("SOURCES_ROOT", None)  # the target's own, never the caller's
env.update(hosts[target].get("env", {}))
for absent in hosts[target].get("absent", []):
    command = command.replace(absent, "/nonexistent-on-" + target.split("@")[-1])
argv = shlex.split(command)
if len(argv) == 3 and argv[:2] == ["sh", "-c"]:  # a plain POSIX shell (a machine's record, read before its zsh)
    sys.exit(subprocess.run(["sh", "-c", argv[2]], env=env, stdin=subprocess.DEVNULL).returncode)
if len(argv) != 3 or argv[:2] != ["zsh", "-lc"]:
    print("fake ssh: expected a zsh login command", file=sys.stderr); sys.exit(2)
# Keep the fixture PATH: macOS /etc/zprofile runs path_helper even with a temporary HOME.
sys.exit(subprocess.run(["zsh", "-flc", argv[2]], env=env, stdin=subprocess.DEVNULL).returncode)
'''
CONFIG = 'repo = "o/r"\nmerge_method = "merge"\n'
# A [post_merge.packages] command (finish prints it, never runs it).
# The command writes a sentinel if anything ever runs it: the notice only prints it.
PACKAGES_COMMAND = ('touch "$HOME/packages-command-ran"; py="$HOME/.local/lib/loomatic/python3"; [ -x "$py" ] || '
                    'py=python3; "$py" setup.py install --yes')
PROJECT = {"id": "PVT_1", "title": "Work", "field": {"id": "F_1", "options": [
    {"id": "opt_back", "name": "Backlog"}, {"id": "opt_prog", "name": "In progress"}, {"id": "opt_rev", "name": "Review"},
    {"id": "opt_rel", "name": "Da rilasciare"}, {"id": "opt_done", "name": "Done"}]}}


def load_tool(module: str):
    """A module of forge-task's package, without writing bytecode into the sources."""
    written, sys.dont_write_bytecode = sys.dont_write_bytecode, True
    try:
        return importlib.import_module(f"forge.{module}")
    finally:
        sys.dont_write_bytecode = written


class ForgeTaskTests(unittest.TestCase):
    _class_tmp: tempfile.TemporaryDirectory[str]
    _template: Path
    _bin_dir: Path
    _initial: str
    _head: str

    @classmethod
    def setUpClass(cls) -> None:
        super().setUpClass()
        cls._class_tmp = tempfile.TemporaryDirectory()
        base = Path(cls._class_tmp.name).resolve()
        cls._template = base
        cls._bin_dir = base / "bin"
        cls._bin_dir.mkdir()
        for name, body in (("gh", FAKE_GH), ("wt", FAKE_WT), ("herdr", FAKE_HERDR), ("rex", FAKE_REX), ("ssh", FAKE_SSH)):
            (cls._bin_dir / name).write_text(body.replace("/usr/bin/env python3", sys.executable, 1))
            (cls._bin_dir / name).chmod(0o755)
        # The machine registry finish reads (`mux hosts --json`): the repository's mux launcher, over the fakes.
        (cls._bin_dir / "mux").write_text(f"#!/bin/sh\nexec {shlex.quote(sys.executable)} "
                                          f"{shlex.quote(str(ROOT / 'tools/mux/bin/mux'))} \"$@\"\n")
        (cls._bin_dir / "mux").chmod(0o755)
        # The jobs finish asks about before removing a worktree (`mux-job status --json`): the repository's launcher,
        # never an installed one, over this test's home.
        (cls._bin_dir / "mux-job").write_text(f"#!/bin/sh\nexec {shlex.quote(sys.executable)} "
                                              f"{shlex.quote(str(ROOT / 'tools/mux/bin/mux-job'))} \"$@\"\n")
        (cls._bin_dir / "mux-job").chmod(0o755)
        git_env = {"PATH": os.environ["PATH"], "HOME": str(base), "GIT_CONFIG_NOSYSTEM": "1",
                   "GIT_CONFIG_GLOBAL": os.devnull, "GIT_AUTHOR_NAME": "t",
                   "GIT_AUTHOR_EMAIL": "t@example.invalid", "GIT_COMMITTER_NAME": "t",
                   "GIT_COMMITTER_EMAIL": "t@example.invalid"}

        def run_git(*args: str, cwd: Path) -> str:
            return subprocess.run(["git", *args], cwd=cwd, env=git_env, capture_output=True,
                                  text=True, check=True).stdout.strip()

        origin = base / "origin.git"
        main_repo, feat_repo = base / "main", base / "feat"
        run_git("init", "-q", "--bare", "-b", "main", str(origin), cwd=base)
        run_git("clone", "-q", str(origin), str(main_repo), cwd=base)
        (main_repo / ".agents").mkdir()
        (main_repo / ".agents/forge.toml").write_text(CONFIG)
        run_git("add", ".", cwd=main_repo)
        run_git("commit", "-qm", "init", cwd=main_repo)
        run_git("push", "-q", "origin", "main", cwd=main_repo)
        cls._initial = run_git("rev-parse", "HEAD", cwd=main_repo)
        run_git("worktree", "add", "-q", "-b", "feat/x", str(feat_repo), cwd=main_repo)
        (feat_repo / "change.txt").write_text("change\n")
        run_git("add", "change.txt", cwd=feat_repo)
        run_git("commit", "-qm", "change", cwd=feat_repo)
        run_git("push", "-q", "origin", "feat/x", cwd=feat_repo)
        cls._head = run_git("rev-parse", "HEAD", cwd=feat_repo)

    @classmethod
    def tearDownClass(cls) -> None:
        cls._class_tmp.cleanup()
        super().tearDownClass()

    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        base = Path(self.tmp.name).resolve()
        self.log, self.state_path = base / "calls.log", base / "state.json"
        self.env = {"PATH": f"{self._bin_dir}:{os.environ['PATH']}", "HOME": str(base), "GIT_CONFIG_NOSYSTEM": "1",
                    "GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.invalid", "GIT_COMMITTER_NAME": "t",
                    "GIT_COMMITTER_EMAIL": "t@example.invalid", "FAKE_LOG": str(self.log),
                    "FAKE_STATE": str(self.state_path), "FORGE_TASK_POLL_SECONDS": "0",
                    "FAKE_MACHINES": str(base / "machines.json"), "FAKE_REX_HOSTS": str(base / "rex-hosts.json"),
                    "FAKE_SSH_HOSTS": str(base / "ssh-hosts.json"),
                    # This machine's backend orders the saved machines (machine_list): these Herdr fixtures pin it.
                    "MUX_BACKEND": "herdr"}
        self.origin = base / "origin.git"
        self.main, self.feat = base / "main", base / "feat"
        for name in ("origin.git", "main", "feat"):
            shutil.copytree(self._template / name, base / name)
        old_root, new_root = str(self._template), str(base)
        for rel in ("main/.git/config", "feat/.git", "main/.git/worktrees/feat/gitdir"):
            path = base / rel
            path.write_text(path.read_text().replace(old_root, new_root))
        self.initial = self._initial
        self.head = self._head
        self.save({
            "repo": {"defaultBranchRef": {"name": "main"}, "deleteBranchOnMerge": False, "mergeCommitAllowed": True,
                     "squashMergeAllowed": True, "rebaseMergeAllowed": True},
            "projects": [PROJECT], "status": {}, "comments": [], "next": 20, "bare": str(self.origin),
            "autoclose": True, "merge_result": "MERGED", "checks": [{"name": "gate", "state": "SUCCESS", "bucket": "pass"}],
            "issues": {"7": {"id": "I_7", "number": 7, "title": "Task", "url": "https://github.com/o/r/issues/7",
                             "state": "OPEN", "body": "## Acceptance\n\n- [x] done\n"}},
            "prs": {"9": {"number": 9, "url": "https://github.com/o/r/pull/9", "state": "OPEN", "isDraft": True,
                          "headRefOid": self.head, "headRefName": "feat/x", "baseRefName": "main", "mergeCommit": None,
                          "closingIssuesReferences": [{"id": "I_7", "number": 7, "repository": {"name": "r", "owner": {"login": "o"}}}],
                          "reviewDecision": "", "mergeable": "MERGEABLE"}},
        })

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def git(self, *args: str, cwd: Path | None = None) -> str:
        return subprocess.run(["git", *args], cwd=cwd or self.main, env=self.env, capture_output=True,
                              text=True, check=True).stdout.strip()

    def save(self, state: dict) -> None:
        self.state_path.write_text(json.dumps(state))

    def state(self) -> dict:
        return json.loads(self.state_path.read_text())

    def update(self, **changes) -> None:
        self.save({**self.state(), **changes})

    def run_tool(self, *args: str, cwd: Path | None = None) -> subprocess.CompletedProcess[str]:
        return subprocess.run([sys.executable, str(TOOL), *args], cwd=cwd or self.feat, env=self.env,
                              capture_output=True, text=True, timeout=60)

    def calls(self) -> list[list[str]]:
        return [json.loads(line) for line in self.log.read_text().splitlines()] if self.log.exists() else []

    def called(self, *prefix: str) -> bool:
        return any(call[:len(prefix)] == list(prefix) for call in self.calls())

    def body_file(self, text: str = "## Outcome\n\nDo it.\n") -> str:
        path = Path(self.tmp.name) / "body.md"
        path.write_text(text)
        return str(path)

    def finish(self, *extra: str, head: str | None = None) -> subprocess.CompletedProcess[str]:
        return self.run_tool("finish", "9", "--head", head or self.head, *extra)

    # start

    def test_start_creates_issue_and_sets_project_status_by_name(self) -> None:
        result = self.run_tool("start", "--title", "New task", "--body-file", self.body_file())
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("#20 created", result.stdout)
        self.assertEqual(self.state()["status"], {"ITEM_I_20": "opt_prog"})
        self.assertIn("Work: In progress", result.stdout)
        self.assertTrue(result.stdout.startswith(f"Config   origin/main@{self.initial[:12]}\n"), result.stdout)
        self.assertNotIn("warning", result.stderr)

    def test_start_reuses_given_issue_or_same_title(self) -> None:
        for args in (("--issue", "7"), ("--title", "Task", "--body-file", self.body_file())):
            result = self.run_tool("start", *args)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn("#7 reused", result.stdout)
        self.assertFalse(self.called("issue", "create"))
        self.assertFalse(self.called("issue", "edit"))

    def test_start_reuses_an_exact_title_with_search_syntax_in_it(self) -> None:
        state = self.state()
        for number, title in ((8, 'fix(forge): reuse "quoted" titles label:x is:pr -word'),
                              (11, "chore(nvim): bump tree-sitter CLI archive pin to 0.27.2")):
            state["issues"][str(number)] = {**state["issues"]["7"], "id": f"I_{number}", "number": number,
                                            "title": title, "url": f"https://github.com/o/r/issues/{number}"}
            self.save(state)
            result = self.run_tool("start", "--title", title, "--body-file", self.body_file())
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn(f"#{number} reused (same title)", result.stdout)
        self.assertFalse(self.called("issue", "create"))
        listed = [call for call in self.calls() if call[:2] == ["issue", "list"]]
        self.assertTrue(listed and all("--search" not in call and "--limit" in call for call in listed), listed)

    def test_start_stops_when_open_issues_reach_the_listing_bound(self) -> None:
        state = self.state()
        state["issues"]["8"] = {**state["issues"]["7"], "id": "I_8", "number": 8, "title": "Other"}
        self.save(state)
        self.env["FORGE_TASK_OPEN_ISSUES_LIMIT"] = "2"
        stopped = self.run_tool("start", "--title", "Brand new", "--body-file", self.body_file())
        self.assertEqual(stopped.returncode, 1)
        self.assertIn("at least 2 open issues", stopped.stderr)
        self.assertFalse(self.called("issue", "create"))
        reused = self.run_tool("start", "--title", "Other", "--body-file", self.body_file())
        self.assertIn("#8 reused (same title)", reused.stdout)
        self.env["FORGE_TASK_OPEN_ISSUES_LIMIT"] = "3"
        created = self.run_tool("start", "--title", "Brand new", "--body-file", self.body_file())
        self.assertIn("#20 created", created.stdout)

    def test_start_without_project_and_closed_issue(self) -> None:
        self.update(projects=[])
        result = self.run_tool("start", "--issue", "7")
        self.assertIn("no linked Project", result.stdout)
        self.assertFalse(any("addProjectV2ItemById" in " ".join(c) for c in self.calls()))
        state = self.state()
        state["issues"]["7"]["state"] = "CLOSED"
        self.save(state)
        self.assertEqual(self.run_tool("start", "--issue", "7").returncode, 1)

    # track

    def track(self, *args: str) -> subprocess.CompletedProcess[str]:
        return self.run_tool("track", *args)

    def test_track_new_issue_planned_with_milestone(self) -> None:
        self.config('[status]\nplanned = "Backlog"\n')
        self.update(milestones=["M1", "M2"])
        result = self.track("--title", "Later", "--body-file", self.body_file(), "--milestone", "M2")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("#20 created", result.stdout)
        self.assertIn("#20 in milestone M2", result.stdout)
        self.assertIn("Project  Work: Backlog", result.stdout)
        self.assertEqual(self.state()["issues"]["20"]["milestone"], {"title": "M2"})
        self.assertEqual(self.state()["status"], {"ITEM_I_20": "opt_back"})
        self.assertNotIn("opt_prog", self.state()["status"].values())

    def test_track_new_issue_without_planned_or_milestone(self) -> None:
        result = self.track("--title", "Later", "--body-file", self.body_file())
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("#20 created", result.stdout)
        self.assertIn("Work: added without a Status (no `planned` status in .agents/forge.toml)", result.stdout)
        self.assertEqual(self.state()["status"], {"ITEM_I_20": None})
        self.assertIsNone(self.state()["issues"]["20"]["milestone"])
        self.assertFalse(any("updateProjectV2ItemFieldValue" in " ".join(c) for c in self.calls()))
        self.assertFalse(self.called("api", "--paginate"))

    def test_track_reused_issue_keeps_body_and_moves_milestone(self) -> None:
        self.config('[status]\nplanned = "Backlog"\n')
        self.update(milestones=["M2"])
        body = self.state()["issues"]["7"]["body"]
        for args in (("--issue", "7"), ("--title", "Task", "--body-file", self.body_file("other\n"))):
            result = self.track(*args, "--milestone", "M2")
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn("#7 reused", result.stdout)
        self.assertIn("#7 in milestone M2", result.stdout)
        self.assertEqual([c for c in self.calls() if c[:2] == ["issue", "edit"]],
                         [["issue", "edit", "7", "-R", "o/r", "--milestone", "M2"]])
        self.assertFalse(self.called("issue", "create"))
        self.assertEqual(self.state()["issues"]["7"]["body"], body)
        self.assertEqual(self.state()["status"], {"ITEM_I_7": "opt_back"})
        self.assertIn("Work: already Backlog", result.stdout)

    def test_track_reused_issue_without_planned_and_one_with_a_status(self) -> None:
        result = self.track("--issue", "7")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("#7 reused", result.stdout)
        self.assertEqual(self.state()["status"], {"ITEM_I_7": None})
        self.assertFalse(self.called("issue", "edit"))
        self.config('[status]\nplanned = "Backlog"\n')
        self.update(status={"ITEM_I_7": "opt_prog"})
        result = self.track("--issue", "7")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("already In progress; track never moves an issue that has a Status", result.stdout)
        self.assertEqual(self.state()["status"], {"ITEM_I_7": "opt_prog"})

    def test_track_stops_before_creating_on_missing_status_or_milestone(self) -> None:
        self.config('[status]\nplanned = "Someday"\n')
        result = self.track("--title", "Later", "--body-file", self.body_file())
        self.assertEqual(result.returncode, 1)
        self.assertIn("needs a human: Project 'Work' has no Status option 'Someday' (available: Backlog, "
                      "In progress, Review, Da rilasciare, Done)", result.stderr)
        self.config('[status]\nplanned = "Backlog"\n')
        result = self.track("--title", "Later", "--body-file", self.body_file(), "--milestone", "M9")
        self.assertEqual(result.returncode, 1)
        self.assertIn("no open milestone 'M9' (open: none)", result.stderr)
        self.assertFalse(self.called("issue", "create"))
        self.assertEqual(self.state()["status"], {})

    def test_track_without_project(self) -> None:
        self.update(projects=[])
        result = self.track("--issue", "7")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("Project  no linked Project", result.stdout)

    # status

    def test_status_moves_to_a_configured_step_and_comments_only_when_asked(self) -> None:
        self.config('[status]\nplanned = "Backlog"\nverify = "Da rilasciare"\n')
        result = self.run_tool("status", "7", "planned")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("Project  Work: Backlog (was not in the Project)", result.stdout)
        self.assertEqual(self.state()["comments"], [])
        result = self.run_tool("status", "7", "verify", "--comment", "waiting for the release")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("Work: Da rilasciare (was Backlog)", result.stdout)
        self.assertEqual(self.state()["status"], {"ITEM_I_7": "opt_rel"})
        self.assertEqual(self.state()["comments"], [["7", "Status Da rilasciare: waiting for the release"]])

    def test_status_already_set_does_nothing(self) -> None:
        self.update(status={"ITEM_I_7": "opt_prog"})
        result = self.run_tool("status", "7", "start", "--comment", "again")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("Work: already In progress; nothing done (no comment)", result.stdout)
        self.assertEqual(self.state()["comments"], [])
        self.assertFalse(any("updateProjectV2ItemFieldValue" in " ".join(c) for c in self.calls()))
        self.assertFalse(any("addProjectV2ItemById" in " ".join(c) for c in self.calls()))

    def test_status_refuses_missing_key_done_and_missing_option(self) -> None:
        for step, message in (("planned", "no `planned` step in [status] of .agents/forge.toml (configured: start, merged)"),
                              ("done", "`done` belongs to the release"), ("Done", "`done` belongs to the release")):
            result = self.run_tool("status", "7", step)
            self.assertEqual(result.returncode, 1, step)
            self.assertIn(message, result.stderr)
        self.config('[status]\ndone = "Done"\nplanned = "Icebox"\n')
        self.assertIn("`done` belongs to the release", self.run_tool("status", "7", "done").stderr)
        result = self.run_tool("status", "7", "planned")
        self.assertEqual(result.returncode, 1)
        self.assertIn("needs a human: Project 'Work' has no Status option 'Icebox' (available: Backlog, In progress, "
                      "Review, Da rilasciare, Done); Status options are never created here", result.stderr)
        self.assertEqual(self.state()["status"], {})
        self.update(projects=[])
        self.assertIn("links no Project", self.run_tool("status", "7", "start").stderr)

    # policy source

    def test_policy_comes_from_main_not_from_a_worktree_without_config(self) -> None:
        self.config('[status]\nstart = "Backlog"\n')
        self.git("rm", "-q", ".agents/forge.toml", cwd=self.feat)
        self.git("commit", "-qm", "drop config", cwd=self.feat)
        result = self.run_tool("start", "--issue", "7")
        self.assertEqual(result.returncode, 0, result.stderr)
        main = self.git("rev-parse", "origin/main")
        self.assertIn(f"Config   origin/main@{main[:12]}", result.stdout)
        self.assertEqual(self.state()["status"], {"ITEM_I_7": "opt_back"})

    def test_a_different_worktree_config_warns_and_main_wins(self) -> None:
        (self.feat / ".agents/forge.toml").write_text('required_checks = ["gate"]\n' + CONFIG + '[status]\nstart = "Review"\n')
        result = self.run_tool("start", "--issue", "7")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("warning: this worktree's .agents/forge.toml differs from origin/main in required_checks, "
                      "status.start; using origin/main", result.stderr)
        self.assertEqual(self.state()["status"], {"ITEM_I_7": "opt_prog"})

    def test_main_without_config_uses_the_defaults(self) -> None:
        self.git("rm", "-q", ".agents/forge.toml")
        self.git("commit", "-qm", "drop config")
        self.git("push", "-q", "origin", "main")
        main = self.git("rev-parse", "HEAD")
        result = self.run_tool("-R", "o/r", "start", "--issue", "7")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn(f"Config   defaults (no .agents/forge.toml on origin/main@{main[:12]})", result.stdout)
        self.assertIn("differs from origin/main", result.stderr)
        no_slug = self.run_tool("start", "--issue", "7")
        self.assertEqual(no_slug.returncode, 1)
        self.assertIn("cannot tell the GitHub repository from remote origin", no_slug.stderr)

    def test_an_unreachable_remote_stops_without_the_worktree_config(self) -> None:
        self.git("remote", "set-url", "origin", str(Path(self.tmp.name) / "gone.git"))
        result = self.run_tool("start", "--issue", "7")
        self.assertEqual(result.returncode, 1)
        self.assertIn("needs a human: cannot read the default branch of origin", result.stderr)
        self.assertIn("never used instead", result.stderr)
        self.assertNotIn("Config", result.stdout)
        self.assertEqual(self.calls(), [])

    def test_finish_config_from_head_on_a_pr_that_changes_it(self) -> None:
        self.update(checks=[{"name": "gate", "state": "SUCCESS", "bucket": "pass"},
                            {"name": "frontend", "state": "SKIPPED", "bucket": "skipping"}])
        self.config('required_checks = ["gate"]\n', on_head=True)
        blocked = self.finish()
        self.assertEqual(blocked.returncode, 1, "the PR cannot loosen its own policy without the flag")
        self.assertIn("frontend: skipping", blocked.stderr)
        self.assertIn("differs from origin/main in required_checks", blocked.stderr)
        result = self.finish("--config-from-head")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue(result.stdout.startswith(f"Config   feat/x@{self.head[:12]} (PR head, --config-from-head)\n"),
                        result.stdout)
        self.assertEqual(result.stdout.count("Config"), 1)
        self.assertIn("required gate passed; other checks: 0 passed, 1 skipped", result.stdout)
        self.assertEqual(self.state()["prs"]["9"]["state"], "MERGED")

    def test_finish_config_from_head_refused_when_the_pr_leaves_it(self) -> None:
        result = self.finish("--config-from-head")
        self.assertEqual(result.returncode, 1)
        self.assertIn("--config-from-head: PR #9 does not change .agents/forge.toml", result.stderr)
        self.assertFalse(self.called("pr", "merge"))
        self.assertFalse(self.called("pr", "ready"))
        self.config("", on_head=True, text=CONFIG.replace('"o/r"', '"o/other"'))
        result = self.finish("--config-from-head")
        self.assertEqual(result.returncode, 1)
        self.assertIn("the PR head names o/other via origin", result.stderr)
        self.assertFalse(self.called("pr", "merge"))

    # ready

    def config(self, extra: str, *, on_head: bool = False, text: str | None = None) -> None:
        """Change the forge config as a pushed commit on main (the policy) or on the task branch (the PR head)."""
        # Top-level keys must precede a table.
        text = text or (CONFIG + extra if extra.startswith("[") else extra + CONFIG)
        if not on_head:
            (self.main / ".agents/forge.toml").write_text(text)
            self.git("commit", "-qam", "config")
            self.git("push", "-q", "origin", "main")
            return
        (self.feat / ".agents/forge.toml").write_text(text)
        self.git("commit", "-qam", "config", cwd=self.feat)
        self.git("push", "-q", "origin", "feat/x", cwd=self.feat)
        self.head = self.git("rev-parse", "HEAD", cwd=self.feat)
        state = self.state()
        state["prs"]["9"]["headRefOid"] = self.head
        self.save(state)

    def test_ready_marks_the_pr_and_moves_closing_and_referenced_issues(self) -> None:
        self.config('[status]\nready = "Review"\n')
        state = self.state()
        state["issues"]["8"] = {**state["issues"]["7"], "id": "I_8", "number": 8, "url": "https://github.com/o/r/issues/8"}
        state["prs"]["9"]["body"] = "Work.\n\nRefs #8\n"
        self.save(state)
        result = self.run_tool("ready", "9")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse(self.state()["prs"]["9"]["isDraft"])
        self.assertEqual(self.state()["status"], {"ITEM_I_7": "opt_rev", "ITEM_I_8": "opt_rev"})
        self.assertEqual(sorted(c[0] for c in self.state()["comments"]), ["7", "8"])
        self.assertIn("Ready for review: https://github.com/o/r/pull/9", self.state()["comments"][0][1])

    def test_ready_without_a_ready_status_only_comments(self) -> None:
        result = self.run_tool("ready", "9")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("no `ready` status configured", result.stdout)
        self.assertEqual(self.state()["status"], {})
        self.assertEqual(len(self.state()["comments"]), 1)

    def test_merge_author_git_passes_the_checkout_email_to_the_merge(self) -> None:
        self.config('merge_author = "git"\n')
        for checkout in (self.main, self.feat):
            subprocess.run(["git", "-C", str(checkout), "config", "user.email", "owner@example.invalid"], check=True)
        result = self.finish()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue(self.called("pr", "merge", "9", "-R", "o/r", "--merge", "--match-head-commit", self.head,
                                    "--author-email", "owner@example.invalid"))

    def test_merge_author_only_accepts_git(self) -> None:
        self.config('merge_author = "me@example.invalid"\n')
        self.assertIn('merge_author must be "git"', self.run_tool("ready", "9").stderr)

    def test_without_merge_author_the_merge_names_no_author(self) -> None:
        self.assertEqual(self.finish().returncode, 0)
        merges = [c for c in self.calls() if c[:2] == ["pr", "merge"]]
        self.assertTrue(merges and all("--author-email" not in m for m in merges), merges)

    def test_a_configured_merged_status_and_further_keys(self) -> None:
        self.config('[status]\nshipped = ""\n')
        self.assertIn("[status] values must be Project Status names (shipped)", self.run_tool("ready", "9").stderr)
        self.config('[status]\nmerged = "Da rilasciare"\nshipped = "Done"\n')
        result = self.finish()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.state()["status"]["ITEM_I_7"], "opt_rel")

    def test_a_merge_queue_stops_as_queued_then_resumes(self) -> None:
        self.config("merge_queue = true\n")
        before = self.git("rev-parse", "HEAD")
        self.update(merge_result="QUEUED")
        queued = self.finish()
        self.assertEqual(queued.returncode, 1)
        self.assertIn("queued: PR #9 is in the merge queue", queued.stderr)
        merges = [c for c in self.calls() if c[:2] == ["pr", "merge"]]
        self.assertEqual(len(merges), 1)
        self.assertFalse(any(flag in merges[0] for flag in ("--merge", "--squash", "--rebase")))
        self.assertEqual(self.git("rev-parse", "HEAD"), before, "nothing after the merge ran")
        again = self.finish()  # still queued: no second enqueue
        self.assertIn("queued", again.stderr)
        self.assertEqual(len([c for c in self.calls() if c[:2] == ["pr", "merge"]]), 1)
        self.update(merge_result="MERGED", queued=False)
        subprocess.run(["gh", "pr", "merge", "9", "--match-head-commit", self.head], env=self.env, check=True)
        done = self.finish()
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertIn("already merged", done.stdout)

    # open

    def test_open_draft_with_refs_and_issue_comment(self) -> None:
        state = self.state()
        del state["prs"]["9"]
        self.save(state)
        result = self.run_tool("open", "--issue", "7", "--title", "Change", "--body-file", self.body_file())
        self.assertEqual(result.returncode, 0, result.stderr)
        pr = self.state()["prs"]["20"]
        self.assertTrue(pr["isDraft"])
        self.assertIn("\nRefs #7\n", pr["body"])
        self.assertEqual(pr["closingIssuesReferences"], [])
        self.assertEqual(self.state()["comments"], [["7", "Draft PR: https://github.com/o/r/pull/20"]])
        self.assertFalse(any("addProjectV2ItemById" in " ".join(c) for c in self.calls()))

    def test_open_closes_and_reuse_and_unpushed(self) -> None:
        state = self.state()
        del state["prs"]["9"]
        self.save(state)
        result = self.run_tool("open", "--issue", "7", "--title", "Change", "--body-file", self.body_file(), "--closes")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("Closes #7", self.state()["prs"]["20"]["body"])
        again = self.run_tool("open", "--issue", "7", "--title", "Change", "--body-file", self.body_file())
        self.assertIn("#20 reused", again.stdout)
        self.assertEqual(len(self.state()["comments"]), 1)
        (self.feat / "more.txt").write_text("x\n")
        self.git("add", "more.txt", cwd=self.feat)
        self.git("commit", "-qm", "more", cwd=self.feat)
        unpushed = self.run_tool("open", "--issue", "7", "--title", "Change", "--body-file", self.body_file())
        self.assertEqual(unpushed.returncode, 1)
        self.assertIn("push the branch first", unpushed.stderr)

    # lane authority

    def test_finish_success(self) -> None:
        result = self.finish(head=self.head[:12])
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue(self.called("pr", "ready", "9"))
        self.assertTrue(self.called("pr", "merge", "9", "-R", "o/r", "--merge", "--match-head-commit", self.head))
        state = self.state()
        merged = state["prs"]["9"]["mergeCommit"]["oid"]
        self.assertEqual(state["issues"]["7"]["state"], "CLOSED")
        self.assertEqual(state["status"], {"ITEM_I_7": "opt_done"})
        self.assertEqual(self.git("rev-parse", "HEAD"), merged)
        self.assertFalse(self.feat.exists())
        self.assertTrue(self.called("wt", "-C", str(self.main), "remove", "--foreground", "--no-delete-branch", "feat/x"))
        self.assertEqual(self.git("rev-parse", "feat/x"), self.head)
        self.assertNotIn("Mirror", result.stdout)

    def machines(self, *names: tuple[str, str | None, bool], sources_root: dict[str, str] | None = None) -> Path:
        """Saved Herdr machines (label, clone path under the home or None, has git-ff-default); m-down is
        unreachable. sources_root: label -> its SOURCES_ROOT, relative to its home."""
        base = Path(self.tmp.name).resolve()
        url = "git@github.com:o/r.git"  # a network origin (matched by name) that resolves to the bare origin
        (base / ".gitconfig").write_text(f'[url "{self.origin}"]\n\tinsteadOf = {url}\n')
        self.git("remote", "set-url", "origin", url)
        ff_bin, plain_bin = base / "remote-bin", base / "plain-bin"
        for bin_dir in (ff_bin, plain_bin):
            bin_dir.mkdir(exist_ok=True)
        if not (ff_bin / "git-ff-default").exists():
            (ff_bin / "git-ff-default").symlink_to(ROOT / "tools/mux/bin/git-ff-default")
        system = system_path()
        hosts, rows = {}, []
        for label, clone, has_tool in names:
            home = base / f"home-{label}"
            (home / "Sources").mkdir(parents=True)
            (home / ".gitconfig").write_text((base / ".gitconfig").read_text())
            if clone:
                self.git("clone", "-q", url, str(home / clone), cwd=base)
            if label != "m-down":
                hosts[f"user@{label}"] = {"home": str(home), "path": f"{ff_bin if has_tool else plain_bin}:{system}",
                                          "absent": [str(self.main)]}
                if label in (sources_root or {}):
                    hosts[f"user@{label}"]["env"] = {"SOURCES_ROOT": str(home / sources_root[label])}
            rows.append({"id": label, "label": label, "target": f"user@{label}", "enabled": label != "m-off"})
        (base / "ssh-hosts.json").write_text(json.dumps(hosts))
        (base / "machines.json").write_text(json.dumps(rows))
        return base

    def test_finish_without_saved_machines_only_fast_forwards_here(self) -> None:
        result = self.finish()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertNotIn("Machine", result.stdout)
        self.assertEqual(result.stderr, "")
        self.assertTrue(self.called("herdr", "machine", "list", "--json"))
        self.assertFalse(any(call[0] == "ssh" for call in self.calls()))

    def test_finish_two_machines_one_with_the_checkout(self) -> None:
        base = self.machines(("m1", "Sources/o/r", True), ("m2", "Sources/x/other", True))
        self.git("remote", "set-url", "origin", "git@github.com:x/other.git", cwd=base / "home-m2/Sources/x/other")
        result = self.finish()
        self.assertEqual(result.returncode, 0, result.stderr)
        merged = self.state()["prs"]["9"]["mergeCommit"]["oid"]
        self.assertEqual(self.git("rev-parse", "HEAD", cwd=base / "home-m1/Sources/o/r"), merged)
        # The merge commit and the feature commit.
        self.assertIn("Machine  m1: ~/Sources/o/r: main fast-forwarded 2 commits (origin/main)\n", result.stdout)
        self.assertIn(f"Machine  m2: skipped (no checkout of github.com/o/r under ~/Sources or at {self.main})\n",
                      result.stdout)
        for call in (c for c in self.calls() if c[0] == "ssh"):
            self.assertEqual(call[1:5], ["-o", "BatchMode=yes", "-o", "ConnectTimeout=5"], call)
            self.assertTrue(call[-1].startswith("zsh -lc "), call)
        self.assertFalse(self.feat.exists())  # the worktree is still removed after the machines step

    def test_finish_finds_checkouts_under_each_machines_sources_root(self) -> None:
        # m1 keeps its clones elsewhere (SOURCES_ROOT, like the Mac's volume); m2 has the
        # same relative clone under ~/Sources, which m1's search must not need.
        base = self.machines(("m1", "Code/o/r", True), ("m2", "Code/o/r", True), sources_root={"m1": "Code"})
        result = self.finish()
        self.assertEqual(result.returncode, 0, result.stderr)
        merged = self.state()["prs"]["9"]["mergeCommit"]["oid"]
        self.assertEqual(self.git("rev-parse", "HEAD", cwd=base / "home-m1/Code/o/r"), merged)
        self.assertIn("Machine  m1: ~/Code/o/r: main fast-forwarded 2 commits (origin/main)\n", result.stdout)
        self.assertIn(f"Machine  m2: skipped (no checkout of github.com/o/r under ~/Sources or at {self.main})\n",
                      result.stdout)
        self.assertNotEqual(self.git("rev-parse", "HEAD", cwd=base / "home-m2/Code/o/r"), merged)

    def test_finish_reaches_this_machines_backend_first_and_each_ssh_target_once(self) -> None:
        # With Rex chosen here: m1 is a Rex host and a Herdr machine (one line, as the Rex host); m2 is only a Herdr
        # machine; box3 has no ssh:// endpoint (tailnet only), and m-off is disabled in Rex.
        self.env["MUX_BACKEND"] = "rex"
        base = self.machines(("m1", "Sources/o/r", True), ("m2", "Sources/o/r", True))
        (base / "rex-hosts.json").write_text(json.dumps([
            {"label": "m1", "endpoints": ["m1.tail1234.ts.net", "ssh://user@m1"], "added_from": "mac"},
            {"label": "box3", "endpoints": ["box3.tail1234.ts.net"]},
            {"label": "m-off", "endpoints": ["ssh://user@m-off"], "enabled": False}]))
        result = self.finish()
        self.assertEqual(result.returncode, 0, result.stderr)
        merged = self.state()["prs"]["9"]["mergeCommit"]["oid"]
        for label in ("m1", "m2"):
            self.assertEqual(self.git("rev-parse", "HEAD", cwd=base / f"home-{label}/Sources/o/r"), merged)
        self.assertIn("Machine  m1: ~/Sources/o/r: main fast-forwarded 2 commits (origin/main)\n", result.stdout)
        self.assertIn("Machine  m2 (Herdr machine): ~/Sources/o/r: main fast-forwarded 2 commits (origin/main)\n",
                      result.stdout)
        self.assertIn("Machine  box3: skipped (no ssh:// endpoint to drive it over SSH (endpoints: "
                      "box3.tail1234.ts.net))\n", result.stdout)
        self.assertIn("Machine  m-off: skipped (disabled in Rex)\n", result.stdout)
        self.assertEqual(result.stdout.count("Machine  "), 4)
        self.assertLess(result.stdout.index("Machine  m1:"), result.stdout.index("Machine  m2 (Herdr machine):"))
        self.assertTrue(self.called("rex", "hosts", "--json", "--autostart=false", "--timeout=10s"))

    def test_finish_unreachable_disabled_and_toolless_machines_are_one_line_each(self) -> None:
        base = self.machines(("m1", "Sources/o/r", False), ("m-down", None, True), ("m-off", "Sources/o/r", True))
        result = self.finish()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("Machine  m1: skipped (git-ff-default not installed there)\n", result.stdout)
        self.assertIn("Machine  m-down: skipped (unreachable: ssh: connect to host user@m-down", result.stdout)
        self.assertIn("Machine  m-off: skipped (disabled in Herdr)\n", result.stdout)
        self.assertEqual(result.stdout.count("Machine  "), 3)
        merged = self.state()["prs"]["9"]["mergeCommit"]["oid"]
        for label in ("m1", "m-off"):
            self.assertNotEqual(self.git("rev-parse", "HEAD", cwd=base / f"home-{label}/Sources/o/r"), merged)
        self.assertFalse(any(call[0] == "ssh" and "user@m-off" in call for call in self.calls()))

    def post_merge(self, command: str, timeout: int = 60) -> None:
        """A [post_merge] policy on origin's default branch (the merge keeps it)."""
        with (self.main / ".agents/forge.toml").open("a") as config:
            config.write(f"[post_merge]\ncommand = {json.dumps(command)}\ntimeout = {timeout}\n")
        self.git("commit", "-qam", "post-merge policy")
        self.git("push", "-q", "origin", "main")

    def test_finish_runs_the_post_merge_command_here_and_on_each_machine(self) -> None:
        base = self.machines(("m1", "Sources/o/r", True), ("m2", "Sources/x/other", True))
        self.git("remote", "set-url", "origin", "git@github.com:x/other.git", cwd=base / "home-m2/Sources/x/other")
        self.post_merge('pwd >> "$HOME/post-merge-ran"; echo; echo synced')
        result = self.finish()
        self.assertEqual(result.returncode, 0, result.stderr)
        merged = self.state()["prs"]["9"]["mergeCommit"]["oid"]
        log = f"~/.cache/forge-task/post-merge-{merged[:12]}.log"
        self.assertIn(f"PostMerge here: post-merge ok: synced; log {base / '.cache/forge-task'}/post-merge-{merged[:12]}.log\n",
                      result.stdout)
        self.assertEqual((base / "post-merge-ran").read_text().split(), [str(self.main)])
        self.assertIn(f"Machine  m1: ~/Sources/o/r: main fast-forwarded 3 commits (origin/main); post-merge ok; "
                      f"log {log}\n", result.stdout)
        self.assertIn("synced", (base / "home-m1" / log[2:]).read_text())
        self.assertEqual(Path(base / "home-m1/post-merge-ran").read_text().split(), [str(base / "home-m1/Sources/o/r")])
        self.assertIn("Machine  m2: skipped (no checkout", result.stdout)
        self.assertFalse((base / "home-m2/post-merge-ran").exists())

    def test_a_failing_post_merge_is_reported_never_fatal(self) -> None:
        base = self.machines(("m1", "Sources/o/r", True))
        self.post_merge("echo broke; exit 3")
        result = self.finish()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("PostMerge here: post-merge failed (exit 3): broke; log ", result.stdout)
        self.assertIn("; post-merge failed (exit 3); log ~/.cache/forge-task/", result.stdout)
        self.assertFalse(self.feat.exists())  # finish carried on to the worktree step
        merged = self.state()["prs"]["9"]["mergeCommit"]["oid"]
        self.assertIn("broke", (base / f"home-m1/.cache/forge-task/post-merge-{merged[:12]}.log").read_text())

    def test_a_pending_post_merge_is_a_warning(self) -> None:
        self.machines(("m1", "Sources/o/r", True))
        self.post_merge("echo 'PENDING (needs sudo in an interactive run): yay -S --noconfirm btop'; exit 75")
        result = self.finish()
        self.assertEqual(result.returncode, 0, result.stderr)
        pending = "post-merge pending (exit 75: steps left for an interactive run, see the log)"
        self.assertIn(f"PostMerge here: {pending}: PENDING (needs sudo in an interactive run): yay -S --noconfirm btop; "
                      "log ", result.stdout)
        self.assertIn(f"; {pending}; log ~/.cache/forge-task/", result.stdout)
        self.assertNotIn("post-merge failed", result.stdout)

    def test_remote_post_merge_selects_first_pinned_checkout_and_keeps_output_in_log(self) -> None:
        tool = load_tool("machines")
        folder = "Sources/o/checkout's name $(false)"
        home = self.machines(("m1", folder, True)) / "home-m1"
        first, later = home / folder, home / "later"
        self.git("clone", "-q", str(self.origin), str(later))
        log = tool.POST_MERGE_LOG.format(sha=self.initial[:12])
        command = '''pwd > "$HOME/remote-cwd"
printf '%s\\n' 'private command output'; printf '%s\\n' 'private stderr' >&2'''
        with mock.patch.dict(os.environ, self.env, clear=True):
            run = tool.machine_post_merge("user@m1", [str(self.feat), str(first), str(later)], self.initial,
                                          (command, 10))
            self.assertEqual(run, f"post-merge ok; log {log}")
            self.assertEqual((home / "remote-cwd").read_text().strip(), str(first))
            output = (home / log[2:]).read_text()
            self.assertIn("private command output\nprivate stderr\n", output)
            self.assertEqual(tool.machine_post_merge("user@m1", [str(self.feat)], self.initial, ("false", 10)),
                             "post-merge skipped (no checkout there is at the merge)")
            self.assertEqual(tool.machine_post_merge("user@m1", [str(first)], self.initial, ("bad\0cmd", 10)),
                             "post-merge skipped (invalid supervisor input)")

    def test_remote_post_merge_skips_without_a_usable_ps_snapshot(self) -> None:
        tool = load_tool("machines")
        base = self.machines(("m1", "Sources/o/r", True))
        home = base / "home-m1"
        ps = base / "remote-bin/ps"
        ps.write_text("#!/bin/sh\n: > \"$HOME/ps-probed\"\nprintf 'private unusable snapshot\\n'\n")
        ps.chmod(0o755)
        with mock.patch.dict(os.environ, self.env, clear=True):
            line = tool.machine_post_merge("user@m1", [str(home / "Sources/o/r")], self.initial,
                                           ('touch "$HOME/post-merge-ran"', 900))
        self.assertTrue((home / "ps-probed").is_file(), "the remote supervisor did not invoke the fixture ps")
        self.assertEqual(line, "post-merge skipped (process observation via ps unavailable)")
        self.assertFalse((home / "post-merge-ran").exists())

    def test_remote_post_merge_uses_recorded_python_when_path_python3_is_old(self) -> None:
        # Regression (fable-b #12): when a target's login-shell `python3` is older than 3.11 (e.g. macOS
        # /usr/bin/python3 3.9), the remote post-merge launcher must try ~/.local/lib/loomatic/python3 first.
        tool = load_tool("machines")
        base = self.machines(("m1", "Sources/o/r", True))
        home = base / "home-m1"
        recorded = home / ".local/lib/loomatic/python3"
        recorded.parent.mkdir(parents=True, exist_ok=True)
        recorded.symlink_to(sys.executable)

        fake_old_py = base / "remote-bin/python3"
        fake_old_py.write_text(
            f"#!{sys.executable}\n"
            "from collections import namedtuple\n"
            "import sys\n"
            "args = list(sys.argv[1:])\n"
            "while args and args[0] in ('-I', '-B', '-S', '-u', '-E', '-s'):\n"
            "    args.pop(0)\n"
            "if len(args) >= 2 and args[0] == '-c':\n"
            "    code, rest = args[1], args[2:]\n"
            "    sys.argv = ['-c', *rest]\n"
            "    sys.executable = __file__\n"
            "    sys.version_info = namedtuple('version_info', 'major minor micro releaselevel serial')(3, 9, 6, 'final', 0)\n"
            "    exec(compile(code, '<string>', 'exec'), {'__name__': '__main__'})\n"
            "    sys.exit(0)\n"
            "sys.stderr.write('fake system python 3.9\\n')\n"
            "sys.exit(1)\n"
        )
        fake_old_py.chmod(0o755)
        log = tool.POST_MERGE_LOG.format(sha=self.initial[:12])
        with mock.patch.dict(os.environ, self.env, clear=True):
            line = tool.machine_post_merge("user@m1", [str(home / "Sources/o/r")], self.initial,
                                           ('touch "$HOME/post-merge-ran"', 30))
        self.assertEqual(line, f"post-merge ok; log {log}")
        self.assertTrue((home / "post-merge-ran").is_file(), "remote post-merge command did not run")

    def test_repo_post_merge_command_uses_recorded_python_when_path_python3_is_old(self) -> None:
        # Regression (fable-b #12): .agents/forge.toml's [post_merge].command must prefer
        # ~/.local/lib/loomatic/python3 over an older `python3` on PATH, and fall back to PATH `python3`
        # when no recorded interpreter exists.
        config = tomllib.loads((ROOT / ".agents/forge.toml").read_text())
        command = config["post_merge"]["command"]
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw)
            repo, home, fake_bin = root / "repo", root / "home", root / "bin"
            (repo / "installer").mkdir(parents=True)
            fake_bin.mkdir()
            marker = root / "ran.json"
            (repo / "installer/sync.py").write_text(
                "import json, sys\n"
                "from pathlib import Path\n"
                f"Path({str(marker)!r}).write_text(json.dumps({{'exe': sys.executable, 'argv': sys.argv[1:]}}))\n"
            )
            recorded = home / ".local/lib/loomatic/python3"
            recorded.parent.mkdir(parents=True, exist_ok=True)
            recorded.symlink_to(sys.executable)
            old_py = fake_bin / "python3"
            old_py.write_text("#!/bin/sh\necho 'Python 3.9 lacks tomllib' >&2\nexit 1\n")
            old_py.chmod(0o755)
            env = {**os.environ, "HOME": str(home), "PATH": system_path(fake_bin)}
            for shell_argv in (["sh", "-c", command], ["zsh", "-f", "-c", command]):
                if shell_argv[0] == "zsh" and subprocess.run(["sh", "-c", "command -v zsh >/dev/null"]).returncode != 0:
                    continue
                with self.subTest(shell=shell_argv[0]):
                    marker.unlink(missing_ok=True)
                    done = subprocess.run(shell_argv, cwd=repo, env=env, capture_output=True, text=True, timeout=15)
                    self.assertEqual(
                        done.returncode,
                        0,
                        f"[post_merge].command failed under {shell_argv[0]} with old PATH python3: "
                        f"stdout={done.stdout!r} stderr={done.stderr!r}",
                    )
                    ran = json.loads(marker.read_text())
                    self.assertEqual(Path(ran["exe"]).resolve(), Path(sys.executable).resolve())
                    self.assertEqual(ran["argv"], ["install", "--yes", "--skip-dependency-install"])
            # Fallback when no recorded interpreter exists: uses python3 on PATH.
            recorded.unlink()
            old_py.unlink()
            old_py.symlink_to(sys.executable)
            marker.unlink(missing_ok=True)
            done = subprocess.run(["sh", "-c", command], cwd=repo, env=env, capture_output=True, text=True, timeout=15)
            self.assertEqual(done.returncode, 0, done.stderr)
            self.assertTrue(marker.is_file())

    def test_remote_post_merge_gives_term_handler_time_to_roll_back(self) -> None:
        tool = load_tool("machines")
        home = self.machines(("m1", "Sources/o/r", True)) / "home-m1"
        command = shlex.join(["exec", sys.executable, "-c", '''
from pathlib import Path
import signal, time

def rollback(*args):
    time.sleep(0.15)
    Path("rolled-back").write_text("restored")
    raise SystemExit(0)

signal.signal(signal.SIGTERM, rollback)
while True:
    signal.pause()
'''])
        checkout = home / "Sources/o/r"
        with mock.patch.dict(os.environ, self.env, clear=True), mock.patch.object(tool, "POST_MERGE_GRACE_S", 1.5):
            line = tool.machine_post_merge("user@m1", [str(checkout)], self.initial, (command, 1))
        self.assertIn("timed out after 1 s and was stopped (SIGTERM)", line)
        self.assertEqual((checkout / "rolled-back").read_text(), "restored")

    def test_remote_post_merge_kills_descendant_even_after_command_leader_exits(self) -> None:
        tool = load_tool("machines")
        home = self.machines(("m1", "Sources/o/r", True)) / "home-m1"
        checkout = home / "Sources/o/r"
        descendant = '''
from pathlib import Path
import os, signal, time
signal.signal(signal.SIGTERM, signal.SIG_IGN)
Path("descendant").write_text(str(os.getpid()))
time.sleep(5)
'''
        leader = '''
from pathlib import Path
import subprocess, sys, time
subprocess.Popen([sys.executable, "-c", sys.argv[1]])
while not Path("descendant").exists():
    time.sleep(0.01)
Path("leader-exited").touch()
'''
        command = shlex.join(["exec", sys.executable, "-c", leader, descendant])
        with mock.patch.dict(os.environ, self.env, clear=True), mock.patch.object(tool, "POST_MERGE_GRACE_S", 1):
            line = tool.machine_post_merge("user@m1", [str(checkout)], self.initial, (command, 1))
        self.assertTrue((checkout / "leader-exited").exists())
        self.assertIn("timed out after 1 s and was killed (SIGKILL after 1 s of SIGTERM grace)", line)
        pid = (checkout / "descendant").read_text()
        state = subprocess.run(["ps", "-p", pid, "-o", "state="], capture_output=True, text=True).stdout.strip()
        self.assertTrue(not state or state.startswith("Z"), f"descendant is still alive: {state}")

    def test_remote_post_merge_ssh_budget_and_watchdog_survives_launcher_hup(self) -> None:
        tool = load_tool("machines")
        command = shlex.join(["exec", sys.executable, "-c", '''
from pathlib import Path
import signal, time

def rollback(*args):
    Path("after-disconnect").touch()
    raise SystemExit(0)

signal.signal(signal.SIGTERM, rollback)
Path("ready-to-disconnect").touch()
time.sleep(10)
'''])
        with mock.patch.object(tool, "POST_MERGE_GRACE_S", 1), mock.patch.object(tool, "ssh") as ssh:
            ssh.side_effect = load_tool("core").Stop("private transport diagnostics")
            line = tool.machine_post_merge("user@m1", [str(self.main)], self.initial, (command, 2))
            target, script, budget = ssh.call_args.args
        self.assertEqual(target, "user@m1")
        self.assertGreaterEqual(budget, 2 + 1 + 1 + 30)
        self.assertIn("unconfirmed", line)
        self.assertNotIn("private transport diagnostics", line)
        # Simulate loss of the channel-side shell and launcher, without SSH or host login rc files.
        with subprocess.Popen(["zsh", "-flc", script], env=self.env, start_new_session=True,
                              stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.PIPE) as launcher:
            try:
                limit = time.monotonic() + 5
                while not (self.main / "ready-to-disconnect").exists() and time.monotonic() < limit:
                    time.sleep(0.01)
                self.assertTrue((self.main / "ready-to-disconnect").exists())
                os.killpg(launcher.pid, signal.SIGHUP)
                out, err = launcher.communicate(timeout=3)
                self.assertEqual(launcher.returncode, -signal.SIGHUP, (out, err))
            finally:
                if launcher.poll() is None:
                    launcher.kill()
        log = Path(self.env["HOME"]) / tool.POST_MERGE_LOG.format(sha=self.initial[:12])[2:]
        limit = time.monotonic() + 5
        while "[forge-task] timeout-term" not in log.read_text() and time.monotonic() < limit:
            time.sleep(0.01)
        self.assertTrue((self.main / "after-disconnect").exists())
        self.assertIn("[forge-task] timeout-term", log.read_text())

    def test_a_post_merge_policy_needs_a_bounded_command(self) -> None:
        tool, core = load_tool("policy"), load_tool("core")
        for bad in ({"timeout": 10}, {"command": "x", "timeout": 99999}, {"command": "", "timeout": 5},
                    {"command": "x", "timeout": True}):
            with self.assertRaisesRegex(core.Stop, "post_merge"):
                tool.make_repo({"repo": "o/r", "post_merge": bad}, None, self.main, "", "test")
        repo = tool.make_repo({"repo": "o/r", "post_merge": {"command": "make sync"}}, None, self.main, "", "test")
        self.assertEqual(repo.post_merge, ("make sync", 900.0))

    # [post_merge.packages]: the package-command notice after the post-merge loop

    def package_policy(self, paths: list[str] | None) -> None:
        """A policy on origin's default branch with a [post_merge] sync and, unless paths is None, a packages table."""
        text = CONFIG + '[post_merge]\ncommand = "true"\ntimeout = 60\n'
        if paths is not None:
            text += f"[post_merge.packages]\npaths = {json.dumps(paths)}\ncommand = {json.dumps(PACKAGES_COMMAND)}\n"
        self.config("", text=text)

    def change_on_head(self, *files: str, update: bool = False) -> None:
        """A pushed commit on the PR head changing files; with update, the head merges origin's default branch
        instead (an up-to-date branch, whose merge commit's tree is the head's, as the fake gh merges)."""
        for rel in files:
            (self.feat / rel).parent.mkdir(parents=True, exist_ok=True)
            (self.feat / rel).write_text(f"{rel} changed\n")
        if update:
            self.git("fetch", "-q", "origin", "main", cwd=self.feat)
            self.git("merge", "-q", "--no-edit", "FETCH_HEAD", cwd=self.feat)
        else:
            self.git("add", "-A", cwd=self.feat)
            self.git("commit", "-qm", "packages", cwd=self.feat)
        self.git("push", "-q", "origin", "feat/x", cwd=self.feat)
        self.head = self.git("rev-parse", "HEAD", cwd=self.feat)
        state = self.state()
        state["prs"]["9"]["headRefOid"] = self.head
        self.save(state)

    def test_finish_prints_the_package_command_for_each_synced_machine_only(self) -> None:
        # m2 has no git-ff-default (the implicit skip of an access-only home today), m-down is unreachable and
        # m-off disabled: the loop skips them, so they get no command, with the reason.
        base = self.machines(("m1", "Sources/o/r", True), ("m2", "Sources/o/r", False), ("m-down", None, True),
                             ("m-off", "Sources/o/r", True))
        self.package_policy(["deps/Brewfile", "pkgs/*/package-lock.json"])
        self.change_on_head("pkgs/a/package-lock.json", "src/app.txt")
        result = self.finish()
        self.assertEqual(result.returncode, 0, result.stderr)
        out = result.stdout
        self.assertIn("Packages the merge changes pkgs/a/package-lock.json ([post_merge.packages] in "
                      ".agents/forge.toml): the post-merge sync does not install packages; on each synced machine, "
                      f"in its checkout, run `{PACKAGES_COMMAND}`\n", out)
        self.assertIn(f"Packages here: `{PACKAGES_COMMAND}` in {self.main}\n", out)
        self.assertIn(f"Packages m1: `{PACKAGES_COMMAND}` in {base / 'home-m1/Sources/o/r'}\n", out)
        self.assertIn("Packages m2: none (skipped: git-ff-default not installed there)\n", out)
        self.assertIn("Packages m-down: none (skipped: unreachable: ssh: connect to host user@m-down", out)
        self.assertIn("Packages m-off: none (skipped: disabled in Herdr)\n", out)
        self.assertEqual(out.count("\nPackages "), 6)
        # After the post-merge loop, in the machines' order; the command is printed, never run.
        self.assertLess(out.index("PostMerge here: "), out.index("Packages the merge"))
        self.assertLess(out.index("Packages m1:"), out.index("Packages m2:"))
        self.assertFalse(any("setup.py" in " ".join(call) for call in self.calls()), "never sent to a machine")
        self.assertEqual(list(Path(self.tmp.name).rglob("packages-command-ran")), [], "never run anywhere")

    # [post_merge.skip]: a machine whose own record names a skipped profile (Loomatic: access-only)
    SKIP = ('[post_merge.skip]\nfile = "~/.local/state/loomatic/installed.json"\nkey = "profile"\n'
            'values = ["access-only"]\n')
    SKIPPED = "skipped (~/.local/state/loomatic/installed.json names profile access-only)"

    def record(self, base: Path, label: str, profile: str) -> None:
        record = base / f"home-{label}/.local/state/loomatic/installed.json"
        record.parent.mkdir(parents=True, exist_ok=True)
        record.write_text(json.dumps({"format": 1, "profile": profile, "components": ["zsh"]}, indent=2) + "\n")

    def test_finish_skips_a_machine_whose_record_names_a_skipped_profile(self) -> None:
        # m1 is an access-only home (it has the checkout and git-ff-default, which no longer decide), m2 a full one,
        # m3 has no record: only m1 is skipped, by name, before any zsh call reaches it.
        base = self.machines(("m1", "Sources/o/r", True), ("m2", "Sources/o/r", True), ("m3", "Sources/o/r", True))
        self.record(base, "m1", "access-only")
        self.record(base, "m2", "full")
        self.config("", text=CONFIG + '[post_merge]\ncommand = "touch \\"$HOME/post-merge-ran\\""\ntimeout = 60\n'
                    + self.SKIP)
        result = self.finish()
        self.assertEqual(result.returncode, 0, result.stderr)
        merged = self.state()["prs"]["9"]["mergeCommit"]["oid"]
        self.assertIn(f"Machine  m1: {self.SKIPPED}\n", result.stdout)
        self.assertNotEqual(self.git("rev-parse", "HEAD", cwd=base / "home-m1/Sources/o/r"), merged)
        self.assertFalse((base / "home-m1/post-merge-ran").exists())
        for label in ("m2", "m3"):
            self.assertIn(f"Machine  {label}: ~/Sources/o/r: main fast-forwarded", result.stdout)
            self.assertEqual(self.git("rev-parse", "HEAD", cwd=base / f"home-{label}/Sources/o/r"), merged)
            self.assertTrue((base / f"home-{label}/post-merge-ran").exists())
        to_m1 = [call[-1] for call in self.calls() if call[0] == "ssh" and "user@m1" in call]
        self.assertEqual(len(to_m1), 1, to_m1)
        self.assertTrue(to_m1[0].startswith("sh -c "), to_m1)

    def test_a_skipped_profile_machine_gets_no_package_command_with_its_reason(self) -> None:
        base = self.machines(("m1", "Sources/o/r", True), ("m2", "Sources/o/r", True))
        self.record(base, "m2", "access-only")
        self.config("", text=CONFIG + '[post_merge]\ncommand = "true"\ntimeout = 60\n' + self.SKIP
                    + f"[post_merge.packages]\npaths = [\"deps/Brewfile\"]\ncommand = {json.dumps(PACKAGES_COMMAND)}\n")
        self.change_on_head("deps/Brewfile")
        result = self.finish()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn(f"Packages m1: `{PACKAGES_COMMAND}` in {base / 'home-m1/Sources/o/r'}\n", result.stdout)
        self.assertIn(f"Packages m2: none ({self.SKIPPED.replace('skipped (', 'skipped: ')}\n", result.stdout)

    def test_a_hostile_malformed_oversized_or_missing_record_never_skips_and_runs_nothing(self) -> None:
        # Each machine's record says access-only only in a form the skip must not trust (or not at all): none is
        # skipped, every one is fast-forwarded and gets its post-merge, and nothing in a record ever runs. The read
        # is bounded: an endless record (/dev/zero) ends it, and a record over the bound is not read as a profile.
        records: dict[str, bytes | None] = {
            "bad-json": b'{"profile": "access-only"',
            "array": b'["access-only"]',
            "not-a-string": b'{"profile": ["access-only"]}',
            "injection": b'{"profile": "$(touch \\"$HOME/pwned\\")access-only; touch \\"$HOME/pwned\\""}',
            "oversized": b'{"profile": "access-only"}' + b" " * 70000,
            # Over the bound only in bytes: newline translation of its CRLF padding would halve it below.
            "oversized-crlf": b'{"profile": "access-only"}' + b"\r\n" * 35000,
            "not-utf8": b'{"profile": "access-only", "note": "\xff\xfe"}',
            "deep": b"[" * 65536,
            "endless": None,  # a symlink to /dev/zero
            "missing": b"",  # no record at all
        }
        base = self.machines(*((label, "Sources/o/r", True) for label in records))
        for label, data in records.items():
            record = base / f"home-{label}/.local/state/loomatic/installed.json"
            record.parent.mkdir(parents=True, exist_ok=True)
            if data is None:
                record.symlink_to("/dev/zero")
            elif data:
                record.write_bytes(data)
        self.config("", text=CONFIG + '[post_merge]\ncommand = "touch \\"$HOME/post-merge-ran\\""\ntimeout = 60\n'
                    + self.SKIP)
        result = self.finish()
        self.assertEqual(result.returncode, 0, result.stderr)
        merged = self.state()["prs"]["9"]["mergeCommit"]["oid"]
        self.assertNotIn("skipped (", result.stdout)
        for label in records:
            with self.subTest(record=label):
                self.assertIn(f"Machine  {label}: ~/Sources/o/r: main fast-forwarded", result.stdout)
                self.assertEqual(self.git("rev-parse", "HEAD", cwd=base / f"home-{label}/Sources/o/r"), merged)
                self.assertTrue((base / f"home-{label}/post-merge-ran").exists())
        self.assertEqual(list(base.rglob("pwned")), [], "a record's content never runs")

    def test_the_record_path_is_read_literally_never_expanded_by_the_shell(self) -> None:
        # A configured path with shell syntax names that literal file under the home: the skip still reads it, and
        # the syntax never runs (neither in the sh -c script nor in the remote login shell that ssh hands it to).
        name = '$(touch "$HOME/pwned")`touch "$HOME/pwned"`;touch "$HOME/pwned" *'
        base = self.machines(("m1", "Sources/o/r", True))
        record = base / "home-m1/.local/state" / name / "installed.json"
        record.parent.mkdir(parents=True)
        record.write_text('{"profile": "access-only"}\n')
        skip = self.SKIP.replace("~/.local/state/loomatic/installed.json",
                                 f"~/.local/state/{name}/installed.json".replace("\\", "\\\\").replace('"', '\\"'))
        self.config("", text=CONFIG + '[post_merge]\ncommand = "true"\ntimeout = 60\n' + skip)
        result = self.finish()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn(f"Machine  m1: skipped (~/.local/state/{name}/installed.json names profile access-only)\n",
                      result.stdout)
        self.assertEqual(list(base.rglob("pwned")), [], "the configured path never runs")

    def test_post_merge_skip_policy_is_validated(self) -> None:
        tool, core = load_tool("policy"), load_tool("core")
        entry = {"file": "~/.local/state/loomatic/installed.json", "key": "profile", "values": ["access-only"]}
        for bad, message in (("x", "needs exactly file, key and values"),
                             ({**entry, "extra": 1}, "needs exactly file, key and values"),
                             ({"file": entry["file"], "key": "profile"}, "needs exactly file, key and values"),
                             ({**entry, "file": "/etc/passwd"}, "file must be a path under the home"),
                             ({**entry, "file": "~/../x.json"}, "file must be a path under the home"),
                             ({**entry, "file": "~/"}, "file must be a path under the home"),
                             ({**entry, "key": ""}, "key must be the record's key"),
                             ({**entry, "values": []}, "values must be a non-empty list"),
                             ({**entry, "values": ["a", "a"]}, "values must be a non-empty list")):
            with self.subTest(bad=bad), self.assertRaisesRegex(core.Stop, r"^\.agents/forge\.toml: \[post_merge\.skip\]"):
                try:
                    tool.make_repo({"repo": "o/r", "post_merge": {"command": "true", "skip": bad}}, None, self.main,
                                   "", "test")
                except core.Stop as error:
                    self.assertIn(message, str(error))
                    raise
        repo = tool.make_repo({"repo": "o/r", "post_merge": {"command": "true", "skip": entry}}, None, self.main, "", "t")
        self.assertEqual(repo.machine_skip, core.MachineSkip(entry["file"], "profile", ("access-only",)))
        self.assertIsNone(tool.make_repo({"repo": "o/r", "post_merge": {"command": "true"}}, None, self.main, "",
                                         "t").machine_skip)

    def test_an_unreadable_merged_diff_warns_instead_of_failing_the_finish(self) -> None:
        packages, core = load_tool("packages"), load_tool("core")
        notice = core.PackageNotice(("pkgs/**",), PACKAGES_COMMAND)
        # git cannot even start here (a missing working directory): the notice warns, it never raises.
        lines = packages.package_notice(notice, Path(self.tmp.name) / "no-such-checkout", "0" * 40, [])
        self.assertTrue(lines and "cannot be read" in lines[0], lines)

    def test_finish_prints_no_package_notice_when_no_listed_path_changed(self) -> None:
        # The policy commit on main changed .agents/forge.toml after the branch point, and the up-to-date head
        # contains it: the diff runs from the default tip before the merge, so only the PR's own change.txt counts.
        self.machines(("m1", "Sources/o/r", True))
        self.package_policy([".agents/forge.toml", "deps/**"])
        self.change_on_head(update=True)
        self.assertNotEqual(self.git("diff", "--name-only", self.initial, self.head, "--", ".agents"), "")
        result = self.finish()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("PostMerge here: post-merge ok", result.stdout)
        self.assertNotIn("Packages", result.stdout)

    def test_finish_without_a_packages_table_prints_no_package_notice(self) -> None:
        self.machines(("m1", "Sources/o/r", True))
        self.package_policy(None)
        self.change_on_head("deps/Brewfile", "pkgs/a/package-lock.json")
        result = self.finish()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("PostMerge here: post-merge ok", result.stdout)
        self.assertNotIn("Packages", result.stdout)

    def test_loomatics_packages_table_and_the_manifests_coarse_trigger(self) -> None:
        policy, jobs = load_tool("policy"), load_tool("jobs")
        data = tomllib.loads((ROOT / ".agents/forge.toml").read_text())
        self.assertIn("packages", data["post_merge"])
        notice = policy.make_repo(data, None, self.main, "refs/remotes/origin/main", "test").packages
        self.assertEqual(notice.command, 'py="$HOME/.local/lib/loomatic/python3"; [ -x "$py" ] || py=python3; '
                                         '"$py" installer/sync.py install --yes')
        listed = ["installer/Brewfile", "installer/Brewfile.optional", "installer/mise.toml", "installer/uv-tools.toml",
                  "installer/linux-packages.txt", "pi-packages/pi-render/package-lock.json",
                  "pi-packages/pi-gpu/package-lock.json", "installer/manifest.toml"]
        others = ["package-lock.json", "pi-packages/pi-render/package.json", "installer/sync.py",
                  "installer/lib/loomatic_installer/install.py", "installer/Brewfile.lock.json", "tools/forge/x.py"]
        compiled = jobs.matcher(notice.paths)
        self.assertEqual([p for p in listed + others if jobs.matches(compiled, p)], listed)
        # Any manifest change prints the notice (coarse, until stage 8d leaves only package lists).
        self.machines(("m1", "Sources/o/r", True))
        self.package_policy(list(notice.paths))
        self.change_on_head("installer/manifest.toml")
        result = self.finish()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("Packages the merge changes installer/manifest.toml ([post_merge.packages]", result.stdout)
        self.assertIn(f"Packages m1: `{PACKAGES_COMMAND}` in ", result.stdout)

    def test_a_packages_table_is_validated_and_an_unreadable_diff_still_notifies(self) -> None:
        policy, core = load_tool("policy"), load_tool("core")
        for bad in ([], {"paths": ["a"]}, {"paths": [], "command": "x"}, {"paths": ["!a"], "command": "x"},
                    {"paths": ["a{b}"], "command": "x"}, {"paths": ["a", "a"], "command": "x"},
                    {"paths": ["a"], "command": " "}, {"paths": ["a"], "command": "x", "when": "always"}):
            with self.assertRaisesRegex(core.Stop, r"\[post_merge.packages\]"):
                policy.make_repo({"repo": "o/r", "post_merge": {"command": "sync", "packages": bad}}, None,
                                 self.main, "", "test")
        repo = policy.make_repo({"repo": "o/r", "post_merge": {"command": "sync"}}, None, self.main, "", "test")
        self.assertIsNone(repo.packages)
        packages, machines = load_tool("packages"), load_tool("machines")
        self.assertEqual(machines.skip_reason("~/r: main fast-forwarded 1 commit; post-merge skipped (no checkout "
                                              "there is at the merge)"),
                         "the post-merge command was skipped: no checkout there is at the merge")
        # The fixture's first commit has no parent: the diff cannot be read, and the notice says so.
        notice = core.PackageNotice(("deps/**",), "make install")
        lines = packages.package_notice(notice, self.main, self.initial,
                                        [packages.Synced("here", (str(self.main),)),
                                         packages.Synced("m1", (), "unreachable")])
        self.assertTrue(lines[0].startswith(f"Packages the merged diff {self.initial[:12]}^1..{self.initial[:12]} "
                                            "cannot be read ("), lines)
        self.assertEqual(lines[1:], [f"Packages here: `make install` in {self.main}",
                                     "Packages m1: none (skipped: unreachable)"])

    def test_a_post_merge_that_ignores_sigterm_is_killed_and_finish_continues(self) -> None:
        self.env["FORGE_TASK_POST_MERGE_GRACE_S"] = "1"
        self.post_merge("trap '' TERM; sleep 30; echo late", timeout=1)
        started = time.monotonic()
        result = self.finish()
        self.assertLess(time.monotonic() - started, 20, "finish waited for the command it should have killed")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("PostMerge here: timed out after 1 s and was killed (SIGKILL, it ignored SIGTERM for 1 s); "
                      "log ", result.stdout)
        self.assertFalse(self.feat.exists())  # finish carried on to the worktree step

    def test_a_post_merge_that_honours_sigterm_is_stopped(self) -> None:
        tool, core = load_tool("machines"), load_tool("core")
        repo = core.Repo("o/r", "origin", self.main, post_merge=("sleep 30", 0.5))
        with mock.patch.dict(os.environ, {"HOME": self.env["HOME"]}):
            line = tool.post_merge_here(repo, self.main, "a" * 40)
        self.assertRegex(line, r"^PostMerge here: timed out after 0\.5 s and was stopped \(SIGTERM\); log ")

    def test_the_post_merge_grace_defaults_to_60_s_and_can_be_overridden(self) -> None:
        # 60 s lets a command that rolls back on SIGTERM (the bootstrap install) finish before SIGKILL.
        tool = load_tool("machines")
        written, sys.dont_write_bytecode = sys.dont_write_bytecode, True  # no bytecode in the sources
        try:
            for value, grace in ((None, 60.0), ("", 60.0), ("5", 5.0)):
                env = {k: v for k, v in os.environ.items() if k != "FORGE_TASK_POST_MERGE_GRACE_S"}
                if value is not None:
                    env["FORGE_TASK_POST_MERGE_GRACE_S"] = value
                with mock.patch.dict(os.environ, env, clear=True):
                    self.assertEqual(importlib.reload(tool).POST_MERGE_GRACE_S, grace, value)
        finally:
            importlib.reload(tool)
            sys.dont_write_bytecode = written

    def test_machine_listing_and_ssh_mirror_herdr_shared(self) -> None:
        # forge/machines.py mirrors tools/mux/lib/herdr_shared.py (forge-task is installed on its own): the same
        # `herdr machine list --json` rows (target, enabled, label else id) and the same SSH call, with
        # shorter bounds on purpose (a step of finish, bounded per machine): ConnectTimeout 5, keepalives 10 s x 2;
        # a connection of its own, as lane's held streams.
        tool, core = load_tool("machines"), load_tool("core")
        written, sys.dont_write_bytecode = sys.dont_write_bytecode, True
        sys.path.insert(0, str(ROOT / "tools/mux/lib"))
        try:
            shared = importlib.import_module("herdr_shared")
        finally:
            sys.path.remove(str(ROOT / "tools/mux/lib"))
            sys.dont_write_bytecode = written
        rows = [{"id": "m1", "label": "m1", "target": "user@m1", "enabled": True},
                {"id": "m-off", "label": "m-off", "target": "user@off", "enabled": False},
                {"id": "m3", "target": "user@m3"}]
        (Path(self.tmp.name) / "machines.json").write_text(json.dumps(rows))
        with mock.patch.dict(os.environ, self.env):
            lines = tool.fast_forward_machines(core.Repo("o/r", "origin", self.main), self.main)
            self.assertEqual(lines, ["Machine  m1: skipped (origin is not a network remote, so no checkout there can be "
                                     "matched)", "Machine  m-off: skipped (disabled in Herdr)",
                                     "Machine  m3: skipped (origin is not a network remote, so no checkout there can be "
                                     "matched)"])
            for row in rows:
                if row.get("enabled", True):
                    self.assertEqual(shared.saved_machine(row["id"]), {"label": row["id"], "target": row["target"]})
                else:
                    with self.assertRaisesRegex(shared.HerdrError, "is disabled"):
                        shared.saved_machine(row["id"])
        command = ["git-ff-default", "a b", "--x"]
        with mock.patch.object(tool.subprocess, "run",  # bytes: ssh decodes its output itself
                               return_value=subprocess.CompletedProcess([], 0, b"", b"")) as run:
            tool.ssh("user@m1", shlex.join(command), 5)
        bounds = {"ConnectTimeout=5": "ConnectTimeout=10", "ServerAliveInterval=10": "ServerAliveInterval=15",
                  "ServerAliveCountMax=2": "ServerAliveCountMax=4"}
        self.assertEqual([bounds.get(word, word) for word in run.call_args.args[0]],
                         shared.ssh_argv("user@m1", command, held=True))

    def test_finish_with_a_local_origin_matches_no_machine(self) -> None:
        (Path(self.tmp.name) / "machines.json").write_text(json.dumps([{"label": "m1", "target": "u@m1", "enabled": True}]))
        result = self.finish()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("Machine  m1: skipped (origin is not a network remote", result.stdout)
        self.assertFalse(any(call[0] == "ssh" for call in self.calls()))

    def test_gh_agent_hint_is_dropped_from_passed_through_output(self) -> None:
        self.update(checks="garbage")
        result = self.finish()
        self.assertEqual(result.returncode, 1)
        self.assertIn("cannot read checks: boom", result.stderr)
        self.assertNotIn("hint:", result.stderr)
        self.assertNotIn("event listen", result.stderr)

    def test_strip_gh_hint_keeps_everything_else(self) -> None:
        module = load_tool("core")
        hint = ("hint: if you need to wait for this pull request to be reviewed, merged, or closed before continuing, "
                "use this instead of polling:\n    gh event listen --resource o/r#9 --event pr\n"
                "  - See `gh event listen --help` for other event types.\n"
                "  - Event subscriptions are in preview and may not be enabled for your account.\n")
        self.assertEqual(module.strip_gh_hint("before\n" + hint + "  indented after\nafter\n"),
                         "before\n  indented after\nafter\n")
        self.assertEqual(module.strip_gh_hint(hint), "")
        self.assertEqual(module.strip_gh_hint("hint: something else\nx\n"), "hint: something else\nx\n")

    def test_finish_keeps_a_worktree_a_running_mux_job_uses(self) -> None:
        # A running mux-job of any owner whose cwd lies inside the feature worktree: finish merges, then keeps the
        # worktree; once the job ended, finish again removes it.
        sleeper = subprocess.Popen(["sleep", "120"], start_new_session=True)
        self.addCleanup(lambda: (sleeper.kill(), sleeper.wait()))
        jobs = Path(self.env["HOME"]) / ".local/state/mux-job/herdr"
        jobs.mkdir(parents=True, mode=0o700)
        now = time.time()
        (jobs / "build.json").write_text(json.dumps({
            "name": "build", "token": "tok", "backend": "herdr", "state": "running", "summary": "pnpm test",
            "cwd": str(self.feat / "src"), "created_at": now - 30, "started_at": now - 29,
            "runner_pid": sleeper.pid, "job_pgid": sleeper.pid, "owner_lane": "some-lane"}))
        kept = self.finish()
        self.assertEqual(kept.returncode, 1, kept.stdout + kept.stderr)
        self.assertIn(f"the worktree {self.feat} is in use by mux-job build (herdr, running in {self.feat / 'src'}; "
                      "stop it with MUX_BACKEND=herdr mux-job stop build, or wait for it); it was kept", kept.stderr)
        self.assertTrue(self.feat.exists())
        self.assertFalse(self.called("wt"))
        self.assertTrue(self.called("pr", "merge"))
        sleeper.kill()
        sleeper.wait()
        done = self.finish()
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertFalse(self.feat.exists())

    def test_finish_refuses_head_mismatch_and_dirty_worktree(self) -> None:
        result = self.finish(head=self.initial)
        self.assertEqual(result.returncode, 1)
        self.assertIn("not the reviewed --head", result.stderr)
        (self.feat / "stray.txt").write_text("x\n")
        result = self.finish()
        self.assertEqual(result.returncode, 1)
        self.assertIn("not clean", result.stderr)
        self.assertFalse(self.called("pr", "ready"))
        self.assertFalse(self.called("pr", "merge"))

    def test_finish_refuses_pending_failed_skipped_and_missing_checks(self) -> None:
        for bucket in ("pending", "fail", "cancel", "skipping"):
            self.update(checks=[{"name": "gate", "state": "X", "bucket": "pass"}, {"name": "ci", "state": "X", "bucket": bucket}])
            result = self.finish()
            self.assertEqual(result.returncode, 1, bucket)
            self.assertIn(f"ci: {bucket}", result.stderr)
        self.update(checks=None)
        result = self.finish()
        self.assertEqual(result.returncode, 1)
        self.assertIn("no checks at all", result.stderr)
        self.assertFalse(self.called("pr", "merge"))
        self.assertTrue(self.called("pr", "ready", "9"))
        result = self.finish("--allow-no-checks")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("accepted with --allow-no-checks", result.stdout)

    def test_finish_without_required_checks_still_blocks_skipped(self) -> None:
        self.update(checks=[{"name": "required-checks-pr", "state": "SUCCESS", "bucket": "pass"},
                            {"name": "frontend", "state": "SKIPPED", "bucket": "skipping"}])
        result = self.finish()
        self.assertEqual(result.returncode, 1)
        self.assertIn("pending, failed, canceled and skipped block", result.stderr)
        self.assertIn("frontend: skipping", result.stderr)
        self.assertFalse(self.called("pr", "merge"))

    def test_finish_required_pass_and_others_skipping_merges(self) -> None:
        self.config('required_checks = ["required-checks-pr"]\n')
        self.update(checks=[{"name": "required-checks-pr", "state": "SUCCESS", "bucket": "pass"},
                            {"name": "secret-scan", "state": "SUCCESS", "bucket": "pass"},
                            {"name": "frontend", "state": "SKIPPED", "bucket": "skipping"},
                            {"name": "backend", "state": "SKIPPED", "bucket": "skipping"}])
        result = self.finish()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("required required-checks-pr passed; other checks: 1 passed, 2 skipped", result.stdout)
        self.assertEqual(self.state()["prs"]["9"]["state"], "MERGED")

    def test_finish_required_skipping_or_missing_stops(self) -> None:
        self.config('required_checks = ["required-checks-pr"]\n')
        for checks, line in (([{"name": "required-checks-pr", "state": "SKIPPED", "bucket": "skipping"}],
                              "required-checks-pr: skipping"),
                             ([{"name": "required-checks-pr", "state": "PENDING", "bucket": "pending"}],
                              "required-checks-pr: pending"),
                             ([{"name": "frontend", "state": "SUCCESS", "bucket": "pass"}],
                              "required-checks-pr: missing"),
                             (None, "required-checks-pr: missing")):
            self.update(checks=checks)
            result = self.finish("--allow-no-checks")
            self.assertEqual(result.returncode, 1, line)
            self.assertIn("required checks (required_checks in .agents/forge.toml) missing or not passing", result.stderr)
            self.assertIn(line, result.stderr)
            self.assertNotIn("non-required", result.stderr)
        self.assertFalse(self.called("pr", "merge"))

    def test_finish_required_pass_but_non_required_failed_stops(self) -> None:
        self.config('required_checks = ["required-checks-pr"]\n')
        for bucket in ("fail", "cancel", "pending"):
            self.update(checks=[{"name": "required-checks-pr", "state": "SUCCESS", "bucket": "pass"},
                                {"name": "frontend", "state": "SKIPPED", "bucket": "skipping"},
                                {"name": "lint", "state": "X", "bucket": bucket}])
            result = self.finish()
            self.assertEqual(result.returncode, 1, bucket)
            self.assertIn("non-required checks pending, failed or canceled", result.stderr)
            self.assertIn(f"lint: {bucket}", result.stderr)
            self.assertNotIn("required checks (required_checks", result.stderr)
            self.assertNotIn("frontend", result.stderr)
        self.assertFalse(self.called("pr", "merge"))

    def test_finish_rejects_a_malformed_required_checks(self) -> None:
        for value in ('"required-checks-pr"', "[]", '[""]'):
            self.config(f"required_checks = {value}\n")
            result = self.finish()
            self.assertEqual(result.returncode, 1, value)
            self.assertIn("required_checks must be a non-empty list", result.stderr)

    def test_mirror_and_malformed_merge_method_and_project_stop_naming_the_key(self) -> None:
        tool, core = load_tool("policy"), load_tool("core")
        # forge-task pushes no mirror: a leftover [[mirror]] stops instead of being skipped silently.
        for bad, key in (({"mirror": [{"remote": "m", "branch": "main"}]}, r"\[\[mirror\]\] is no longer supported"),
                         ({"mirror": []}, r"\[\[mirror\]\] is no longer supported"),
                         ({"merge_method": "fast"}, r"merge_method must be one of merge, squash, rebase"),
                         ({"merge_method": ["merge"]}, r"merge_method must be one of"),
                         ({"project": 3}, r"project must be a Project title"),
                         ({"project": ""}, r"project must be a Project title")):
            with self.subTest(bad=bad), self.assertRaisesRegex(core.Stop, r"^\.agents/forge\.toml: " + key):
                tool.make_repo({"repo": "o/r", **bad}, None, self.main, "", "test")
        repo = tool.make_repo({"repo": "o/r", "merge_method": "squash", "project": "Work"}, None, self.main, "", "test")
        self.assertEqual((repo.merge_method, repo.project), ("squash", "Work"))

    def test_finish_keeps_a_remote_branch_that_moved_past_head(self) -> None:
        other = Path(self.tmp.name) / "other"
        self.git("clone", "-q", "-b", "feat/x", str(self.origin), str(other))
        (other / "late.txt").write_text("late\n")
        self.git("add", "late.txt", cwd=other)
        self.git("commit", "-qm", "late", cwd=other)
        self.git("push", "-q", "origin", "feat/x", cwd=other)
        moved = self.git("rev-parse", "HEAD", cwd=other)
        result = self.finish("--delete-branches")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("remote kept (moved past --head)", result.stdout)
        self.assertEqual(self.git("ls-remote", "origin", "refs/heads/feat/x").split()[0], moved)

    def test_the_remote_branch_deletion_is_one_push_leased_on_head(self) -> None:
        # A push lands between any read of the remote and the deletion: the read says --head, the
        # remote has moved. Only a deletion conditional on --head in the push itself keeps it.
        other = Path(self.tmp.name) / "other"
        self.git("clone", "-q", "-b", "feat/x", str(self.origin), str(other))
        (other / "late.txt").write_text("late\n")
        self.git("add", "late.txt", cwd=other)
        self.git("commit", "-qm", "late", cwd=other)
        self.git("push", "-q", "origin", "feat/x", cwd=other)
        moved = self.git("rev-parse", "HEAD", cwd=other)
        finishing, core = load_tool("finishing"), load_tool("core")
        real_run, real_sha, pushes = finishing.run, finishing.remote_sha, []

        def run(*args, **kwargs):
            if args[:2] == ("git", "push"):
                pushes.append(args)
            return real_run(*args, **kwargs)

        def stale_sha(*args, **kwargs):
            return real_sha(*args, **kwargs) if pushes else self.head

        with mock.patch.object(finishing, "run", run), mock.patch.object(finishing, "remote_sha", stale_sha), \
                mock.patch.dict(os.environ, self.env):
            lines = finishing.remove_worktree(core.Repo("o/r", "origin", self.main), "feat/x", self.head, None,
                                              self.main, True)
        self.assertEqual(pushes, [("git", "push", f"--force-with-lease=refs/heads/feat/x:{self.head}", "origin",
                                   ":refs/heads/feat/x")])
        self.assertEqual(self.git("ls-remote", "origin", "refs/heads/feat/x").split()[0], moved)
        self.assertIn("remote kept (moved past --head)", lines[-1])

    def test_finish_refuses_delete_branch_on_merge(self) -> None:
        state = self.state()
        state["repo"]["deleteBranchOnMerge"] = True
        self.save(state)
        result = self.finish()
        self.assertEqual(result.returncode, 1)
        self.assertIn("--delete-branches was not given", result.stderr)
        self.assertFalse(self.called("pr", "ready"))
        self.assertFalse(self.called("pr", "merge"))

    def test_finish_stops_on_unchecked_boxes_then_resumes(self) -> None:
        state = self.state()
        state["autoclose"] = False
        state["issues"]["7"]["body"] = "- [x] one\n- [ ] two\n"
        self.save(state)
        result = self.finish()
        self.assertEqual(result.returncode, 1)
        self.assertIn("unchecked boxes", result.stderr)
        self.assertEqual(self.state()["issues"]["7"]["state"], "OPEN")
        self.assertFalse(self.called("issue", "close"))
        self.assertTrue(self.feat.exists())
        state = self.state()
        state["issues"]["7"]["body"] = "- [x] one\n- [x] two\n"
        self.save(state)
        result = self.finish()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("already merged", result.stdout)
        self.assertIn("closed (all boxes checked)", result.stdout)
        self.assertEqual([c for c in self.calls() if c[:2] == ["pr", "merge"]].__len__(), 1)

    def test_finish_delete_branches(self) -> None:
        state = self.state()
        state["repo"]["deleteBranchOnMerge"] = True
        self.save(state)
        result = self.finish("--delete-branches")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue(self.called("wt", "-C", str(self.main), "remove", "--foreground", "feat/x"))
        self.assertEqual(self.git("ls-remote", "origin", "refs/heads/feat/x"), "")
        self.assertIn("Branch   local deleted; remote deleted or absent", result.stdout)

    def test_finish_stops_on_requested_changes_before_ready_and_merge(self) -> None:
        state = self.state()
        state["prs"]["9"]["reviewDecision"] = "CHANGES_REQUESTED"
        self.save(state)
        result = self.finish()
        self.assertEqual(result.returncode, 1)
        self.assertIn("review decision is CHANGES_REQUESTED", result.stderr)
        self.assertFalse(self.called("pr", "ready"))
        self.assertFalse(self.called("pr", "merge"))

    def test_a_retired_tests_table_is_ignored_with_a_warning(self) -> None:
        # #155: a [tests] table left in some repository's policy no longer gates ready or finish; both warn once.
        self.config('[tests]\npolicy = "required"\ntest_paths = ["tests/**"]\n')
        state = self.state()
        state["prs"]["9"]["body"] = "Work, with no test-authoring section.\n"
        self.save(state)
        warning = "[tests] is retired and ignored; remove it"
        ready = self.run_tool("ready", "9")
        self.assertEqual(ready.returncode, 0, ready.stderr)
        self.assertEqual(ready.stderr.count(warning), 1, ready.stderr)
        self.assertFalse(self.state()["prs"]["9"]["isDraft"])
        result = self.finish()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stderr.count(warning), 1, result.stderr)
        self.assertEqual(self.state()["prs"]["9"]["state"], "MERGED")

    # the develop branch (#155): feature PRs target it, one promotion PR per stage reaches main

    def develop(self, *, worktree: bool = False, extra: str = "") -> Path | None:
        """`develop = "develop"` in main's policy (plus extra), a develop branch on origin at main and PR #9 into it;
        with worktree, a local develop worktree too."""
        self.config(f'develop = "develop"\n{extra}')
        self.git("push", "-q", "origin", "main:develop")
        state = self.state()
        state["prs"]["9"]["baseRefName"] = "develop"
        self.save(state)
        if not worktree:
            return None
        path = Path(self.tmp.name).resolve() / "dev"
        self.git("fetch", "-q", "origin")
        self.git("worktree", "add", "-q", "-b", "develop", str(path), "origin/develop")
        return path

    def test_finish_into_develop_merges_without_checks_issues_machines_or_post_merge(self) -> None:
        # required_checks and the post_merge belong to the promotion PR into main, not to a PR into develop.
        base = self.machines(("m1", "Sources/o/r", True))
        dev = self.develop(worktree=True, extra='required_checks = ["pr-gate"]\n')
        self.post_merge('touch "$HOME/post-merge-ran"')  # appended: config() rewrites the file
        main_before = self.git("rev-parse", "refs/heads/main", cwd=self.origin)
        self.update(checks=None)
        result = self.finish()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("Checks   none reported (none required into the develop branch)\n", result.stdout)
        self.assertTrue(self.called("pr", "ready", "9"))
        self.assertTrue(self.called("pr", "merge", "9", "-R", "o/r", "--merge", "--match-head-commit", self.head))
        state = self.state()
        merged = state["prs"]["9"]["mergeCommit"]["oid"]
        self.assertEqual(self.git("rev-parse", "refs/heads/develop", cwd=self.origin), merged)
        self.assertEqual(self.git("rev-parse", "refs/heads/main", cwd=self.origin), main_before)
        self.assertEqual(self.git("rev-parse", "HEAD", cwd=dev), merged)
        self.assertEqual(self.git("rev-parse", "HEAD"), main_before, "the default worktree is not fast-forwarded")
        self.assertIn(f"Develop  develop == origin/develop == {merged[:12]} in {dev}\n", result.stdout)
        self.assertIn("Promote  the change reaches main with the stage's promotion PR (develop -> main)", result.stdout)
        self.assertEqual(state["issues"]["7"]["state"], "OPEN")
        self.assertEqual(state["status"], {})
        self.assertNotIn("PostMerge", result.stdout)
        self.assertNotIn("Machine", result.stdout)
        self.assertFalse(any(call[0] in ("ssh", "herdr", "rex") for call in self.calls()), self.calls())
        self.assertFalse((base / "post-merge-ran").exists())
        self.assertFalse(self.feat.exists())

    def test_finish_into_develop_refuses_a_failing_or_pending_check_and_keeps_the_pre_merge_stops(self) -> None:
        self.develop()
        for bucket in ("fail", "pending", "cancel"):
            self.update(checks=[{"name": "gate", "state": "X", "bucket": "pass"}, {"name": "ci", "state": "X", "bucket": bucket}])
            result = self.finish()
            self.assertEqual(result.returncode, 1, bucket)
            self.assertIn("into the develop branch none is required, but none may fail", result.stderr)
            self.assertIn(f"ci: {bucket}", result.stderr)
        self.assertFalse(self.called("pr", "merge"))
        mismatch = self.finish(head=self.initial)
        self.assertEqual(mismatch.returncode, 1)
        self.assertIn("not the reviewed --head", mismatch.stderr)
        state = self.state()
        state["prs"]["9"]["reviewDecision"] = "CHANGES_REQUESTED"
        self.save(state)
        changes = self.finish()
        self.assertEqual(changes.returncode, 1)
        self.assertIn("review decision is CHANGES_REQUESTED", changes.stderr)
        self.assertFalse(self.called("pr", "merge"))
        state["prs"]["9"]["reviewDecision"] = ""
        self.save(state)
        self.update(checks=[{"name": "gate", "state": "X", "bucket": "pass"}, {"name": "ci", "state": "X", "bucket": "skipping"}])
        result = self.finish()
        self.assertEqual(result.returncode, 0, result.stderr)
        merged = self.state()["prs"]["9"]["mergeCommit"]["oid"]
        self.assertIn("Checks   none required into the develop branch; 1 passed, 1 skipped\n", result.stdout)
        self.assertIn(f"Develop  origin/develop fetched at {merged[:12]}\n", result.stdout)

    def test_finish_into_main_with_develop_configured_is_unchanged(self) -> None:
        # The promotion PR (and any PR into the default branch) keeps every step: checks, issues, post_merge.
        self.config('develop = "develop"\nrequired_checks = ["gate"]\n')
        self.git("push", "-q", "origin", "main:develop")
        self.post_merge('touch "$HOME/post-merge-ran"')
        self.update(checks=None)
        missing = self.finish()
        self.assertEqual(missing.returncode, 1)
        self.assertIn("gate: missing", missing.stderr)
        self.update(checks=[{"name": "gate", "state": "SUCCESS", "bucket": "pass"}])
        result = self.finish()
        self.assertEqual(result.returncode, 0, result.stderr)
        state = self.state()
        merged = state["prs"]["9"]["mergeCommit"]["oid"]
        self.assertEqual(self.git("rev-parse", "refs/heads/main", cwd=self.origin), merged)
        self.assertEqual(self.git("rev-parse", "HEAD"), merged)
        self.assertEqual(state["issues"]["7"]["state"], "CLOSED")
        self.assertEqual(state["status"], {"ITEM_I_7": "opt_done"})
        self.assertIn("PostMerge here: post-merge ok", result.stdout)
        self.assertNotIn("Develop", result.stdout)
        self.assertNotIn("Promote", result.stdout)

    def test_finish_refuses_a_base_other_than_main_or_the_configured_develop(self) -> None:
        state = self.state()
        state["prs"]["9"]["baseRefName"] = "develop"
        self.save(state)
        without = self.finish()
        self.assertEqual(without.returncode, 1, "without the key a PR into develop is refused as today")
        self.assertIn("PR #9 targets develop, not the default branch main; ask the user", without.stderr)
        self.develop()
        state = self.state()
        state["prs"]["9"]["baseRefName"] = "release"
        self.save(state)
        result = self.finish()
        self.assertEqual(result.returncode, 1)
        self.assertIn("PR #9 targets release, not the default branch main or the develop branch develop", result.stderr)
        self.assertFalse(self.called("pr", "ready"))
        self.assertFalse(self.called("pr", "merge"))

    def test_open_targets_the_configured_develop_branch_unless_base_is_given(self) -> None:
        self.config('develop = "develop"\n')
        state = self.state()
        del state["prs"]["9"]
        self.save(state)
        result = self.run_tool("open", "--issue", "7", "--title", "Change", "--body-file", self.body_file())
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.state()["prs"]["20"]["baseRefName"], "develop")
        self.assertIn("PR       draft created into develop with `Refs #7`", result.stdout)
        state = self.state()
        state["prs"]["20"]["state"] = "CLOSED"
        self.save(state)
        override = self.run_tool("open", "--issue", "7", "--title", "Change", "--body-file", self.body_file(),
                                 "--base", "main")
        self.assertEqual(override.returncode, 0, override.stderr)
        self.assertEqual(self.state()["prs"]["21"]["baseRefName"], "main")
        self.git("checkout", "-q", "-b", "develop", cwd=self.feat)
        refused = self.run_tool("open", "--issue", "7", "--title", "Change", "--body-file", self.body_file())
        self.assertEqual(refused.returncode, 1)
        self.assertIn("run open from the task branch, not develop", refused.stderr)

    def test_open_without_develop_targets_the_default_branch(self) -> None:
        state = self.state()
        del state["prs"]["9"]
        self.save(state)
        result = self.run_tool("open", "--issue", "7", "--title", "Change", "--body-file", self.body_file())
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.state()["prs"]["20"]["baseRefName"], "main")

    def test_develop_must_name_another_branch(self) -> None:
        for value in ('"main"', '""', "3"):
            self.config(f"develop = {value}\n")
            result = self.run_tool("ready", "9")
            self.assertEqual(result.returncode, 1, value)
            self.assertIn("develop must be a branch name other than the default branch main", result.stderr)

    def test_develop_refuses_whitespace_and_a_leading_dash(self) -> None:
        for value in ('" develop"', '"develop "', '"dev elop"', '"dev\\telop"', '"-x"'):
            self.config(f"develop = {value}\n")
            result = self.run_tool("ready", "9")
            self.assertEqual(result.returncode, 1, value)
            self.assertIn("develop must be a branch name other than the default branch main "
                          "(no whitespace, no leading -", result.stderr)

    def test_open_reuses_only_an_open_pr_into_the_same_base(self) -> None:
        # The simpler of the review's two options: `pr list --base` filters, so --base main opens its own PR.
        self.config('develop = "develop"\n')
        state = self.state()
        del state["prs"]["9"]
        self.save(state)
        first = self.run_tool("open", "--issue", "7", "--title", "Change", "--body-file", self.body_file())
        self.assertEqual(first.returncode, 0, first.stderr)
        again = self.run_tool("open", "--issue", "7", "--title", "Change", "--body-file", self.body_file())
        self.assertIn("#20 reused", again.stdout)
        other = self.run_tool("open", "--issue", "7", "--title", "Change", "--body-file", self.body_file(),
                              "--base", "main")
        self.assertEqual(other.returncode, 0, other.stderr)
        self.assertNotIn("reused", other.stdout)
        self.assertIn("PR       draft created into main", other.stdout)
        self.assertEqual(self.state()["prs"]["21"]["baseRefName"], "main")

    def test_finish_into_develop_bypasses_the_merge_queue(self) -> None:
        # merge_queue describes the default branch: a PR into develop merges directly with the configured method.
        self.develop(extra="merge_queue = true\n")
        result = self.finish()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue(self.called("pr", "merge", "9", "-R", "o/r", "--merge", "--match-head-commit", self.head))
        self.assertFalse(any("mergeQueueEntry" in " ".join(call) for call in self.calls()))
        self.assertNotIn("(merge queue)", result.stdout)

    def test_finish_into_develop_stops_on_a_dirty_develop_worktree_before_merge(self) -> None:
        dev = self.develop(worktree=True)
        (dev / "stray.txt").write_text("stray\n")
        result = self.finish()
        self.assertEqual(result.returncode, 1)
        self.assertIn(f"the develop worktree {dev} is not clean", result.stderr)
        self.assertFalse(self.called("pr", "ready"))
        self.assertFalse(self.called("pr", "merge"))

    def test_finish_config_from_head_on_a_develop_pr_that_adds_the_key_merges_and_resumes(self) -> None:
        # Bootstrap: main has no develop key and the PR into develop adds it. Once merged, its config is on
        # develop, not on main, so a resume reads the head again instead of falling back to main's policy.
        self.git("push", "-q", "origin", "main:develop")
        state = self.state()
        state["prs"]["9"]["baseRefName"] = "develop"
        self.save(state)
        self.config('develop = "develop"\n', on_head=True)
        refused = self.finish()
        self.assertEqual(refused.returncode, 1)
        self.assertIn("PR #9 targets develop, not the default branch main; ask the user", refused.stderr)
        result = self.finish("--config-from-head")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn(f"Config   feat/x@{self.head[:12]} (PR head, --config-from-head)\n", result.stdout)
        merged = self.state()["prs"]["9"]["mergeCommit"]["oid"]
        self.assertEqual(self.git("rev-parse", "refs/heads/develop", cwd=self.origin), merged)
        self.assertIn("Promote  the change reaches main", result.stdout)
        resumed = self.run_tool("finish", "9", "--head", self.head, "--config-from-head", cwd=self.main)
        self.assertEqual(resumed.returncode, 0, resumed.stderr)
        self.assertIn(f"Config   feat/x@{self.head[:12]} (PR head, --config-from-head)\n", resumed.stdout)
        self.assertIn(f"Merged   {merged} (already merged)", resumed.stdout)
        self.assertEqual(len([c for c in self.calls() if c[:2] == ["pr", "merge"]]), 1)

    def test_finish_config_from_head_resume_into_main_keeps_the_default_branch_policy(self) -> None:
        # A PR merged into the default branch put its config there: a resume reads main, not the head.
        self.config('develop = "develop"\n', on_head=True)
        result = self.finish("--config-from-head")
        self.assertEqual(result.returncode, 0, result.stderr)
        resumed = self.run_tool("finish", "9", "--head", self.head, "--config-from-head", cwd=self.main)
        self.assertEqual(resumed.returncode, 0, resumed.stderr)
        self.assertIn("(--config-from-head unused: the PR is merged, the default branch holds its config)",
                      resumed.stdout)
        self.assertIn("(already merged)", resumed.stdout)

    # the promotion PR (develop -> main): develop outlives it

    def promotion_pr(self) -> Path:
        """A local develop worktree one pushed commit ahead of main, and PR #9 from it into main (the policy
        must already set develop)."""
        path = Path(self.tmp.name).resolve() / "dev"
        self.git("worktree", "add", "-q", "-b", "develop", str(path), "main")
        (path / "stage.txt").write_text("stage\n")
        self.git("add", "stage.txt", cwd=path)
        self.git("commit", "-qm", "stage", cwd=path)
        self.git("push", "-q", "origin", "develop", cwd=path)
        state = self.state()
        state["prs"]["9"].update(headRefName="develop", headRefOid=self.git("rev-parse", "HEAD", cwd=path))
        self.save(state)
        self.head = state["prs"]["9"]["headRefOid"]
        return path

    def test_finish_promotion_pr_keeps_the_develop_worktree_and_branch_and_runs_post_merge(self) -> None:
        self.config('develop = "develop"\n')
        self.post_merge('touch "$HOME/post-merge-ran"')
        dev = self.promotion_pr()
        result = self.finish()
        self.assertEqual(result.returncode, 0, result.stderr)
        state = self.state()
        merged = state["prs"]["9"]["mergeCommit"]["oid"]
        self.assertEqual(self.git("rev-parse", "refs/heads/main", cwd=self.origin), merged)
        self.assertEqual(self.git("rev-parse", "HEAD"), merged)
        self.assertEqual(state["issues"]["7"]["state"], "CLOSED")
        self.assertIn("PostMerge here: post-merge ok", result.stdout)
        self.assertTrue((Path(self.tmp.name).resolve() / "post-merge-ran").exists())
        self.assertTrue(dev.exists(), "the develop worktree is kept")
        self.assertEqual(self.git("rev-parse", "HEAD", cwd=dev), self.head)
        self.assertEqual(self.git("rev-parse", "refs/heads/develop"), self.head)
        self.assertEqual(self.git("rev-parse", "refs/heads/develop", cwd=self.origin), self.head)
        self.assertFalse(self.called("wt"))
        self.assertIn(f"Worktree {dev} kept: develop is the long-lived develop branch\n", result.stdout)
        self.assertIn("Branch   develop kept, local and remote", result.stdout)

    def test_finish_promotion_resume_reports_a_remote_develop_branch_deleted_elsewhere(self) -> None:
        self.config('develop = "develop"\n')
        self.promotion_pr()
        self.assertEqual(self.finish().returncode, 0)
        self.git("update-ref", "-d", "refs/heads/develop", cwd=self.origin)
        resumed = self.finish()
        self.assertEqual(resumed.returncode, 0, resumed.stderr)
        self.assertIn("already merged", resumed.stdout)
        self.assertNotIn("Branch   develop kept, local and remote", resumed.stdout)
        self.assertIn(f"Branch   develop MISSING on origin (kept locally): restore it with `git push origin "
                      f"{self.head}:refs/heads/develop`", resumed.stdout)

    def test_finish_promotion_pr_refuses_delete_branches_before_merge(self) -> None:
        self.config('develop = "develop"\n')
        dev = self.promotion_pr()
        result = self.finish("--delete-branches")
        self.assertEqual(result.returncode, 1)
        self.assertIn("PR #9 is the promotion PR of the long-lived develop branch, which is never deleted; "
                      "rerun without --delete-branches", result.stderr)
        self.assertFalse(self.called("pr", "ready"))
        self.assertFalse(self.called("pr", "merge"))
        self.assertTrue(dev.exists())
        self.assertEqual(self.git("rev-parse", "refs/heads/develop"), self.head)
        self.assertEqual(self.git("rev-parse", "refs/heads/develop", cwd=self.origin), self.head)

    def test_finish_promotion_pr_stops_before_merge_when_the_repository_deletes_head_branches(self) -> None:
        self.config('develop = "develop"\n')
        dev = self.promotion_pr()
        state = self.state()
        state["repo"]["deleteBranchOnMerge"] = True
        self.save(state)
        setting = self.finish()
        self.assertEqual(setting.returncode, 1)
        self.assertIn("merging this promotion PR would delete the long-lived develop branch", setting.stderr)
        self.assertFalse(self.called("pr", "ready"))
        self.assertFalse(self.called("pr", "merge"))
        self.assertTrue(dev.exists())
        self.assertEqual(self.git("rev-parse", "refs/heads/develop", cwd=self.origin), self.head)


    # the expected-jobs check (#174): the path-filtered jobs a PR's changes call for passed on its head

    MUX, FORGE = ".github/workflows/unit-mux.yml", ".github/workflows/unit-forge.yml"
    EXPECTED = (f'[[expected_jobs]]\nworkflow = "{MUX}"\njobs = ["mux (1)", "mux (2)"]\n'
                'paths = ["tools/mux/**", "!tools/mux/**.md"]\n\n'
                f'[[expected_jobs]]\nworkflow = "{FORGE}"\njobs = ["forge"]\npaths = ["tools/forge/**"]\n')

    def expected(self, *changed: str, top: str = "") -> None:
        """main's policy with the expected-jobs table (after top-level keys top) and PR #9's head brought up to main
        with the changed files."""
        self.config("", text=top + CONFIG + self.EXPECTED)
        self.feature(*changed)

    def feature(self, *changed: str) -> None:
        self.git("fetch", "-q", "origin", cwd=self.feat)
        self.git("merge", "-q", "--no-edit", "origin/main", cwd=self.feat)
        for name in changed:
            path = self.feat / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(f"{name}\n")
        self.git("add", "-A", cwd=self.feat)
        self.git("commit", "-qm", "work", cwd=self.feat)
        self.git("push", "-q", "origin", "feat/x", cwd=self.feat)
        self.head = self.git("rev-parse", "HEAD", cwd=self.feat)
        state = self.state()
        state["prs"]["9"]["headRefOid"] = self.head
        self.save(state)

    def run_of(self, run_id: int, workflow: str, *jobs: str | tuple[str, str, str | None], head: str | None = None,
               attempt: int = 1) -> dict:
        """A pull_request run of workflow on head (default: PR #9's), each job a name (passed) or (name, status,
        conclusion)."""
        sha = head or self.head
        rows = [(job, "completed", "success") if isinstance(job, str) else job for job in jobs]
        return {"id": run_id, "path": workflow, "head_sha": sha, "event": "pull_request", "run_attempt": attempt,
                "jobs": [{"name": n, "status": s, "conclusion": c, "head_sha": sha} for n, s, c in rows]}

    def api_reads(self) -> list[str]:
        return [call[2] for call in self.calls() if call[:2] == ["api", "--paginate"] and "/actions/runs" in call[2]]

    def test_expected_jobs_pass_when_every_affected_job_passed_on_the_latest_run(self) -> None:
        self.expected("tools/mux/a.py", "tools/forge/b.py")
        self.update(runs=[self.run_of(90, self.MUX, ("mux (1)", "completed", "failure"), "mux (2)"),
                          self.run_of(101, self.MUX, "mux (1)", "mux (2)", "lint", attempt=2),
                          self.run_of(102, self.FORGE, "forge"),
                          self.run_of(103, ".github/workflows/ci.yml", ("pr-gate", "completed", "success"))])
        base = self.git("rev-parse", "HEAD")  # main's tip, the merge base of the head brought up to it
        result = self.finish()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn(f"Jobs     3 changed paths from {base[:12]} to the head "
                      f"{self.head[:12]}; 2 of 2 expected workflows affected\n", result.stdout)
        self.assertIn(f"Jobs     {self.MUX} run 101 attempt 2: mux (1), mux (2) passed\n", result.stdout)
        self.assertIn(f"Jobs     {self.FORGE} run 102 attempt 1: forge passed\n", result.stdout)
        self.assertEqual(self.api_reads(), [
            f"repos/o/r/actions/runs?head_sha={self.head}&event=pull_request&per_page=100",
            "repos/o/r/actions/runs/101/jobs?filter=latest&per_page=100",
            "repos/o/r/actions/runs/102/jobs?filter=latest&per_page=100"])
        self.assertEqual(self.state()["prs"]["9"]["state"], "MERGED")

    def test_expected_jobs_refuse_absent_skipped_pending_failed_and_a_partial_shard_set(self) -> None:
        self.expected("tools/mux/a.py")
        for runs, line in (([], f"{self.MUX} / mux (1): missing (no run)"),
                           ([self.run_of(101, self.MUX, "mux (1)")], f"{self.MUX} / mux (2): missing"),
                           ([self.run_of(101, self.MUX, "mux (1)", ("mux (2)", "completed", "skipped"))],
                            f"{self.MUX} / mux (2): skipped"),
                           ([self.run_of(101, self.MUX, "mux (1)", ("mux (2)", "in_progress", None))],
                            f"{self.MUX} / mux (2): pending (in_progress)"),
                           ([self.run_of(101, self.MUX, "mux (1)", ("mux (2)", "completed", "failure"))],
                            f"{self.MUX} / mux (2): failure"),
                           ([self.run_of(101, self.MUX, "mux (1)", ("mux (2)", "completed", "cancelled"))],
                            f"{self.MUX} / mux (2): cancelled")):
            with self.subTest(line=line):
                self.update(runs=runs)
                result = self.finish()
                self.assertEqual(result.returncode, 1, result.stdout)
                self.assertIn(f"expected jobs (expected_jobs in .agents/forge.toml) missing or not passing on the "
                              f"head {self.head[:12]}", result.stderr)
                self.assertIn(line, result.stderr)
        self.assertFalse(self.called("pr", "merge"))

    def test_expected_jobs_refuse_a_run_of_an_earlier_head_and_a_head_behind_the_base(self) -> None:
        self.expected("tools/mux/a.py")
        earlier = self.git("rev-parse", "HEAD~1", cwd=self.feat)
        self.update(runs=[self.run_of(101, self.MUX, "mux (1)", "mux (2)", head=earlier)])
        stale = self.finish()
        self.assertEqual(stale.returncode, 1)
        self.assertIn(f"include runs of another head (not {self.head[:12]})", stale.stderr)
        self.assertIn(f"run 101 of {self.MUX}: head {earlier[:12]}", stale.stderr)
        self.update(runs=[self.run_of(101, self.MUX, "mux (1)", "mux (2)")])
        (self.main / "later.txt").write_text("later\n")
        self.git("add", "later.txt")
        self.git("commit", "-qm", "later")
        self.git("push", "-q", "origin", "main")
        behind = self.finish()
        self.assertEqual(behind.returncode, 1)
        self.assertIn(f"the head {self.head[:12]} does not contain the current main tip "
                      f"{self.git('rev-parse', 'HEAD')[:12]}", behind.stderr)
        self.assertFalse(self.called("pr", "merge"))

    def test_expected_jobs_a_docs_only_pr_passes_with_the_required_check_alone(self) -> None:
        # tools/mux/README.md is excluded by the mux entry's `!tools/mux/**.md`.
        self.expected("docs/guide.md", "tools/mux/README.md", top='required_checks = ["pr-gate"]\n')
        self.update(checks=[{"name": "pr-gate", "state": "SUCCESS", "bucket": "pass"},
                            {"name": "mux (1)", "state": "SKIPPED", "bucket": "skipping"}], runs_error=True)
        result = self.finish()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("required pr-gate passed; other checks: 0 passed, 1 skipped", result.stdout)
        self.assertIn("; 0 of 2 expected workflows affected\n", result.stdout)
        self.assertEqual(self.api_reads(), [], "nothing affected: no run is read")

    def test_expected_jobs_an_unaffected_units_absent_job_passes(self) -> None:
        self.expected("tools/forge/b.py")
        self.update(runs=[self.run_of(102, self.FORGE, "forge")])
        result = self.finish()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("; 1 of 2 expected workflows affected\n", result.stdout)
        self.assertIn(f"Jobs     {self.FORGE} run 102 attempt 1: forge passed\n", result.stdout)
        self.assertNotIn(self.MUX, result.stdout)

    def test_expected_jobs_refuse_an_undeterminable_affected_set(self) -> None:
        self.expected("tools/mux/a.py")
        self.update(runs=[self.run_of(101, self.MUX, "mux (1)", "mux (2)")], runs_error=True)
        failed = self.finish()
        self.assertEqual(failed.returncode, 1)
        self.assertIn("the affected set is undeterminable: `gh api repos/o/r/actions/runs?head_sha=", failed.stderr)
        self.assertIn("HTTP 502", failed.stderr)
        self.update(runs_error=False, runs_total=3)
        truncated = self.finish()
        self.assertEqual(truncated.returncode, 1)
        self.assertIn("listed 1 of 3 workflow_runs (a truncated listing)", truncated.stderr)
        # A head this checkout cannot read: the changed paths cannot be computed.
        state = self.state()
        gone = "1" * 40
        state["prs"]["9"].update(headRefName="feat/gone", headRefOid=gone)
        state.pop("runs_total")
        self.save(state)
        unreadable = self.finish(head=gone)
        self.assertEqual(unreadable.returncode, 1)
        self.assertIn(f"the affected set is undeterminable: cannot read the head {gone[:12]} from origin",
                      unreadable.stderr)
        self.assertFalse(self.called("pr", "merge"))

    def test_expected_jobs_absent_table_finishes_as_before(self) -> None:
        # Another repository (no [[expected_jobs]]) is unaffected: the same steps, no run read.
        result = self.finish()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual([line[:9] for line in result.stdout.splitlines()],
                         ["Config   ", "PR       ", "Ready    ", "Checks   ", "Merged   ", "Issue    ", "Default  ",
                          "Worktree ", "Branch   "])
        self.assertEqual(self.api_reads(), [])

    def test_expected_jobs_do_not_apply_into_develop(self) -> None:
        # No CI runs on a PR into develop: the check belongs to the promotion PR, as required_checks does.
        self.config("", text='develop = "develop"\n' + CONFIG + self.EXPECTED)
        self.git("push", "-q", "origin", "main:develop")
        self.feature("tools/mux/a.py")
        state = self.state()
        state["prs"]["9"]["baseRefName"] = "develop"
        self.save(state)
        self.update(runs=[], runs_error=True)
        result = self.finish()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertNotIn("Jobs", result.stdout)
        self.assertEqual(self.api_reads(), [])

    def test_expected_jobs_policy_is_validated(self) -> None:
        tool, core = load_tool("policy"), load_tool("core")
        entry = {"workflow": self.MUX, "jobs": ["mux (1)"], "paths": ["tools/mux/**"]}
        for bad, message in (([], "must be one or more tables"),
                             ({"workflow": self.MUX}, "must be one or more tables"),
                             ([{**entry, "extra": 1}], "needs exactly workflow, jobs and paths"),
                             ([{"workflow": self.MUX, "jobs": ["x"]}], "needs exactly workflow, jobs and paths"),
                             ([{**entry, "workflow": "unit-mux.yml"}], "workflow must be a file under .github/workflows/"),
                             ([{**entry, "jobs": []}], "jobs must be a non-empty list of distinct names"),
                             ([{**entry, "jobs": ["a", "a"]}], "jobs must be a non-empty list of distinct names"),
                             ([{**entry, "paths": "tools/**"}], "paths must be a non-empty list"),
                             ([{**entry, "paths": ["!docs/**"]}], "paths needs a pattern without !"),
                             ([{**entry, "paths": ["tools/{a,b}/**"]}], "unsupported path pattern 'tools/{a,b}/**'"),
                             ([entry, entry], f"{self.MUX} is listed twice")):
            with self.subTest(bad=bad), self.assertRaisesRegex(core.Stop, r"^\.agents/forge\.toml: \[\[expected_jobs\]\]"):
                try:
                    tool.make_repo({"repo": "o/r", "expected_jobs": bad}, None, self.main, "", "test")
                except core.Stop as error:
                    self.assertIn(message, str(error))
                    raise
        repo = tool.make_repo({"repo": "o/r", "expected_jobs": [entry]}, None, self.main, "", "test")
        self.assertEqual([(e.workflow, e.jobs, e.paths) for e in repo.expected_jobs],
                         [(self.MUX, ("mux (1)",), ("tools/mux/**",))])
        self.assertEqual(tool.make_repo({"repo": "o/r"}, None, self.main, "", "test").expected_jobs, [])

    def test_expected_jobs_glob_matcher_follows_github_paths_syntax(self) -> None:
        self.assertIsNotNone(importlib.util.find_spec("forge.jobs"), "forge-task has no expected-jobs matcher")
        jobs = load_tool("jobs")
        cases = (  # (patterns, path, affected): GitHub's filter pattern cheat sheet and the forms a table uses
            (("*",), "README.md", True), (("*",), "docs/README.md", False),
            (("*.jsx?",), "page.js", True), (("*.jsx?",), "page.jsx", True), (("*.jsx?",), "page.jsxx", False),
            (("a+b.txt",), "aaab.txt", True), (("a+b.txt",), "b.txt", False),
            (("**",), "all/the/way/down.txt", True), (("**.js",), "js/index.js", True), (("**.js",), "index.ts", False),
            (("docs/*",), "docs/a.md", True), (("docs/*",), "docs/sub/a.md", False),
            (("docs/**",), "docs/sub/a.md", True), (("docs/**",), "docsx/a.md", False),
            (("docs/**/*.md",), "docs/a.md", True), (("docs/**/*.md",), "docs/x/y/a.md", True),
            (("docs/**/*.md",), "docs/x/a.txt", False),
            (("**/docs/**",), "docs/hello.md", True), (("**/docs/**",), "space/docs/plan/s.doc", True),
            (("**/README.md",), "README.md", True), (("**/README.md",), "js/README.md", True),
            (("**/*src/**",), "a/src/app.js", True), (("**/*src/**",), "my-src/code/js/app.js", True),
            (("**/*-post.md",), "my-post.md", True), (("**/*-post.md",), "path/their-post.md", True),
            (("**/migrate-*.sql",), "db/migrate-v1.0.sql", True),
            (("[CB]at",), "Cat", True), (("[CB]at",), "Hat", False), (("[1-2]00",), "200", True),
            (("[1-2]00",), "300", False), (("tools/mux/shard[0-9a-z]/**",), "tools/mux/shardb/x.py", True),
            ((r"a\*b",), "a*b", True), ((r"a\*b",), "axb", False),
            (("*.md", "!README.md"), "README.md", False), (("*.md", "!README.md"), "guide.md", True),
            (("*.md", "!README.md", "README*"), "README.md", True),
            (("*.md", "!README.md", "README*"), "docs/README.md", False),
            (("tools/mux/**", "!tools/mux/**.md"), "tools/mux/docs/x.md", False),
            (("tools/mux/**", "!tools/mux/**.md"), "tools/mux/lib/x.py", True),
            (("ci/!x",), "ci/!x", True))
        for patterns, path, affected in cases:
            with self.subTest(patterns=patterns, path=path):
                self.assertEqual(jobs.matches(jobs.matcher(patterns), path), affected)
        for pattern in ("?a", "*?", "**+", "***", "[a", "[]", "[a.b]", "{a,b}", "a\\"):
            with self.subTest(pattern=pattern), self.assertRaises(ValueError):
                jobs.compile_pattern(pattern)


FAKE_MUX_JOB = """#!/usr/bin/env python3
import json, os, sys
# Each backend's answer to `mux-job status --json`, from the test's spec: its exit code and stdout.
spec = json.load(open(os.environ["FAKE_MUX_JOB_SPEC"]))[os.environ["MUX_BACKEND"]]
sys.stdout.write(spec["stdout"])
sys.stderr.write(spec.get("stderr", ""))
sys.exit(spec["code"])
"""


class JobHoldingTests(unittest.TestCase):
    """finish's check before it removes a worktree (finishing.job_holding), each backend's `mux-job status --json`
    a fake: absent mux-job and a backend whose tool is missing (exit 127) let it go on; a status that fails or answers
    garbage stops it (the worktree is kept)."""

    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.base = Path(tmp.name).resolve()
        self.bin = self.base / "bin"
        self.bin.mkdir()
        self.tree = self.base / "wt-feat-x"
        (self.tree / "src").mkdir(parents=True)
        self.spec = self.base / "spec.json"
        self.module = load_tool("finishing")

    def holding(self, rex: dict | None = None, herdr: dict | None = None, *, installed: bool = True) -> str | None:
        if installed:
            (self.bin / "mux-job").write_text(FAKE_MUX_JOB.replace("/usr/bin/env python3", sys.executable, 1))
            (self.bin / "mux-job").chmod(0o755)
        missing = {"code": 127, "stdout": ""}
        self.spec.write_text(json.dumps({"rex": rex or missing, "herdr": herdr or missing}))
        env = {"PATH": system_path(self.bin), "FAKE_MUX_JOB_SPEC": str(self.spec)}
        with mock.patch.dict(os.environ, env):
            return self.module.job_holding(self.tree)

    def stopped(self, **answers: dict) -> str:
        try:
            self.holding(**answers)
        except self.module.Stop as error:
            return str(error)
        except Exception as error:  # noqa: BLE001 - anything but a Stop is the failure under test
            self.fail(f"not a clean Stop: {error!r}")
        self.fail("no Stop: the worktree would be removed")

    def jobs(self, *rows: object) -> dict:
        return {"code": 0, "stdout": json.dumps({"jobs": list(rows)})}

    def test_absent_or_missing_mux_job_lets_finish_remove_the_worktree(self) -> None:
        self.assertIsNone(self.holding(installed=False))  # no mux-job on PATH: no job can run here
        self.assertIsNone(self.holding())  # both backends' tools missing (exit 127)
        self.assertIsNone(self.holding(herdr=self.jobs({"name": "old", "state": "done", "cwd": str(self.tree)},
                                                       {"name": "far", "state": "running", "cwd": str(self.base)})))

    def test_a_running_job_inside_the_worktree_holds_it(self) -> None:
        held = self.holding(rex=self.jobs({"name": "build", "state": "running", "cwd": str(self.tree / "src")}))
        self.assertEqual(held, f"mux-job build (rex, running in {self.tree / 'src'}; stop it with MUX_BACKEND=rex "
                               "mux-job stop build, or wait for it)")

    def test_a_failing_or_garbage_status_keeps_the_worktree(self) -> None:
        kept = "the worktree was kept: rerun finish once mux-job status answers"
        for answer, said in (({"code": 1, "stdout": "", "stderr": "server down"}, "herdr: server down"),
                             ({"code": 2, "stdout": ""}, "herdr: exit 2"),
                             ({"code": 0, "stdout": "not json"}, "herdr: not json"),
                             ({"code": 0, "stdout": "[]"}, "herdr: []"),
                             (self.jobs("junk"), "herdr: "),
                             (self.jobs({"name": "ok", "state": "done", "cwd": "/x"}, ["junk"]), "herdr: ")):
            message = self.stopped(herdr=answer)
            self.assertIn(f"cannot tell whether a mux-job uses {self.tree} (mux-job status, {said}", message)
            self.assertIn(kept, message)


class RemoteSupervisorTests(unittest.TestCase):
    """Execute the shipped supervisor with fake process observation and monotonic time."""

    sha = "a" * 40
    own_row = b"10 10 Ss\n"
    live_row = b"30 20 S\n"
    zombie_row = b"30 20 Z+\n"

    def setUp(self) -> None:
        self.tool = load_tool("machines")
        self.remote = {"__name__": "fake_supervisor"}
        exec(self.tool.REMOTE_POST_MERGE, self.remote)
        self.now = 0.0
        self.anchor, self.child = mock.Mock(pid=20), mock.Mock()
        self.process = mock.Mock(wraps=subprocess, TimeoutExpired=subprocess.TimeoutExpired,
                                 SubprocessError=subprocess.SubprocessError,
                                 run=mock.Mock(), Popen=mock.Mock(side_effect=[self.anchor, self.child]))
        self.killpg = mock.Mock(side_effect=self.check_anchor_pinned)
        home = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.remote.update(
            os=SimpleNamespace(getpid=lambda: 10, getpgrp=lambda: 10, killpg=self.killpg),
            subprocess=self.process,
            signal=SimpleNamespace(signal=mock.Mock(), SIGCHLD=signal.SIGCHLD, SIG_DFL=signal.SIG_DFL,
                                   SIGTERM=signal.SIGTERM, SIGKILL=signal.SIGKILL),
            time=SimpleNamespace(monotonic=lambda: self.now, sleep=self.advance),
            sys=SimpleNamespace(argv=["-c", json.dumps([self.sha, ["."], "command", 900, 60])],
                                version_info=sys.version_info, executable=sys.executable),
            Path=SimpleNamespace(home=lambda: home),
        )

    def advance(self, seconds: float) -> None:
        self.assertGreaterEqual(seconds, 0)
        self.now += seconds

    def check_anchor_pinned(self, pgid: int, sig: signal.Signals) -> None:
        self.assertEqual(pgid, self.anchor.pid)
        self.anchor.wait.assert_not_called()
        self.anchor.poll.assert_not_called()
        self.anchor.kill.assert_not_called()

    def observe(self, *snapshots: bytes | Exception) -> None:
        results = iter(snapshots)

        def ps(argv, *, timeout, **kwargs):
            self.assertEqual(argv[0], "ps")
            self.assertEqual(timeout, 1)
            self.advance(0.25)
            snapshot = next(results)
            if isinstance(snapshot, Exception):
                raise snapshot
            return subprocess.CompletedProcess(argv, 0, stdout=snapshot)

        self.process.run.side_effect = ps

    def test_command_returning_at_deadline_keeps_its_exit_status(self) -> None:
        def finished(*, timeout):
            self.advance(timeout)
            return 17

        self.child.wait.side_effect = finished
        self.observe(self.own_row + b"20 20 S\n" + self.zombie_row)
        self.assertEqual(self.remote["supervise"](".", "command", 900, 60, None), "exit 17")
        self.assertEqual(self.now, 900.25)
        self.process.run.assert_called_once()
        self.killpg.assert_not_called()

    def test_live_descendant_at_deadline_is_signalled_with_anchor_pinned(self) -> None:
        def finished(*, timeout):
            self.advance(timeout)
            return 0

        self.child.wait.side_effect = finished
        live = self.own_row + self.live_row
        self.observe(live, live, self.own_row + self.zombie_row)
        self.assertEqual(self.remote["supervise"](".", "command", 900, 0.25, None), "timeout-kill")
        self.assertEqual(self.killpg.call_args_list, [mock.call(20, signal.SIGTERM), mock.call(20, signal.SIGKILL)])
        self.assertEqual(self.process.Popen.call_args_list[1].kwargs["process_group"], 20)

    def test_observer_lost_after_child_exit_does_not_poll_until_deadline(self) -> None:
        self.child.wait.return_value = 0
        self.observe(OSError("private ps diagnostics"))
        self.assertEqual(self.remote["supervise"](".", "command", 900, 60, None), "observation-lost")
        self.assertEqual(self.now, 60.25)
        self.process.run.assert_called_once()
        self.assertEqual(self.killpg.call_args_list, [mock.call(20, signal.SIGTERM), mock.call(20, signal.SIGKILL)])

    def test_observer_lost_during_term_grace_does_not_confirm_stop(self) -> None:
        def timed_out(*, timeout):
            self.advance(timeout)
            raise subprocess.TimeoutExpired("command", timeout)

        self.child.wait.side_effect = timed_out
        self.observe(b"incomplete snapshot\n")
        self.assertEqual(self.remote["supervise"](".", "command", 900, 60, None), "timeout-observation-lost")
        self.assertEqual(self.now, 960)
        self.process.run.assert_called_once()
        self.assertEqual(self.killpg.call_args_list, [mock.call(20, signal.SIGTERM), mock.call(20, signal.SIGKILL)])

    def test_preflight_rejects_failed_or_invalid_ps_without_launching(self) -> None:
        for invalid in (FileNotFoundError("ps"), subprocess.TimeoutExpired("ps", 1), b"", self.live_row,
                        self.own_row + b"30 20 INVALID\n"):
            with self.subTest(invalid=invalid):
                def ps(argv, **kwargs):
                    if argv[0] == "git":
                        return subprocess.CompletedProcess(argv, 0, stdout=self.sha.encode())
                    self.assertEqual(kwargs["timeout"], 1)
                    if isinstance(invalid, Exception):
                        raise invalid
                    return subprocess.CompletedProcess(argv, 0, stdout=invalid)

                self.process.run.side_effect = ps
                self.assertEqual(self.remote["main"](), "observation-unavailable")
                self.process.Popen.assert_not_called()
                self.killpg.assert_not_called()

    def test_log_footer_failure_preserves_status_and_uses_a_fixed_warning(self) -> None:
        self.process.run.return_value = subprocess.CompletedProcess([], 0, stdout=self.sha.encode())
        self.remote["process_snapshot"] = mock.Mock(return_value=[self.own_row.split()])
        for status, result in (("exit 3", "failed (exit 3)"), ("timeout-term", "was stopped (SIGTERM)")):
            for operation in ("write", "__exit__"):  # close also flushes the buffered footer
                with self.subTest(status=status, operation=operation):
                    out = mock.MagicMock()
                    out.__enter__.return_value = out
                    getattr(out, operation).side_effect = OSError("private log diagnostics")
                    self.remote.update(open=mock.Mock(return_value=out), supervise=mock.Mock(return_value=status))
                    observed = self.remote["main"]()
                    self.assertEqual(observed, status + " log-warning")
                    reply = subprocess.CompletedProcess([], 0, f"private login output\nforge-task-post-merge {observed}\n",
                                                        "private transport output")
                    with mock.patch.object(self.tool, "ssh", return_value=reply):
                        summary = self.tool.machine_post_merge("fake", ["."], self.sha, ("command", 900))
                    self.assertIn(result, summary)
                    self.assertTrue(summary.endswith(" (status footer may be incomplete)"), summary)
                    self.assertNotIn("private", summary)


class SkillInvariantTests(unittest.TestCase):
    """The skills keep authority and judgement; the script holds the mechanics."""

    def test_skills_point_at_the_script_and_keep_authority_limits(self) -> None:
        forge = (ROOT / "skills/forge-pr-workflow/SKILL.md").read_text()
        finish = (ROOT / "skills/finish-pr/SKILL.md").read_text()
        for text in (forge, finish):
            self.assertIn("scripts/forge_task.py", text)
        self.assertIn("need separate authority", forge)

    def test_repository_policy_is_config_without_a_mirror(self) -> None:
        config = tomllib.loads((ROOT / ".agents/forge.toml").read_text())
        self.assertNotIn("mirror", config)
        self.assertEqual(config["status"]["planned"], "Backlog")


if __name__ == "__main__":
    unittest.main()
