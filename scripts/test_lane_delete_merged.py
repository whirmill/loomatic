#!/usr/bin/env python3
"""Issue #116: the `delete-merged` capability and forge API branch-deletion guard (#103 phase 1).

Pins:
- `delete-merged` is a recognized capability in `lane_auth.base.CAPABILITIES`, `mux_lane.config.CAPABILITIES`,
  `lane start --allow` and `lane allow` (Herdr and Rex alike).
- Text guard (`Guard.check` / `lane_authority.refusal_reason`) and exec-time guard (`git` shim +
  `lane_authority.py pre-push` hook) allow deleting a remote branch on the owning remote with `delete-merged`
  only when all of the following hold:
  - the branch tip is an ancestor of `refs/remotes/<owning>/<default>`;
  - the target is not the default branch;
  - the target is not in `[authority] protected_branches` of `.agents/forge.toml` on the owning default branch;
  - it is a branch ref (`refs/heads/...`), not a tag.
- Otherwise (unmerged branch, default branch, protected branch, tag deletion, missing default ref, missing
  remote tracking ref, force push, or mixed push with an unmerged ref) the deletion falls back to requiring
  `push-force` (fail closed), and non-owning remotes still require `push-mirror`. `push-force` continues to
  allow deleting any non-default branch.
- Forge API branch deletion (`gh api -X DELETE .../git/refs/heads/<b>`, obfuscated REST paths, and the
  `glab api -X DELETE .../repository/branches/<b>` equivalent) is judged by the exact same `delete-merged` /
  `push-force` split at both the text and exec-time shim layers, while plain GET requests remain allowed.
"""
from __future__ import annotations

import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "mux/lib"))

import fake_rex_hygiene as hygiene  # noqa: E402
from lane_auth.base import CAPABILITIES as AUTH_CAPABILITIES  # noqa: E402
from lane_auth.guard import Guard  # noqa: E402
from mux_lane.config import CAPABILITIES as LANE_CAPABILITIES  # noqa: E402
from test_lane_authority import GIT_ENV, clean_env, lane_authority  # noqa: E402
from test_lane_core import LifecycleTestCase, no_auto_prune  # noqa: E402
from test_lane_exec_guard import PANE, REAL_GIT, Sandbox  # noqa: E402
from test_lane_rex import LaneRexTestCase  # noqa: E402
from test_lane_sub_coordinator import clean_lane_env  # noqa: E402

NO_AUTO_PRUNE = no_auto_prune()
ZERO = "0" * 40
FORGE_TOML_PROTECTED = (
    'repo = "o/r"\n'
    'remote = "origin"\n'
    '[authority]\n'
    'protected_branches = ["release"]\n'
)


def setUpModule() -> None:
    NO_AUTO_PRUNE.start()
    hygiene.install()


def tearDownModule() -> None:
    NO_AUTO_PRUNE.stop()


class BranchFixture:
    """Hermetic git checkout with bare `origin` and `backup` remotes and four refs on `origin`:
    - `main` (default branch, with `.agents/forge.toml` protecting `release`)
    - `feat/merged` (tip IS an ancestor of `origin/main`)
    - `feat/unmerged` (tip is NOT an ancestor of `origin/main`)
    - `release` (tip IS an ancestor of `origin/main`, listed in `[authority] protected_branches`)
    - tag `v1` on `origin/main`
    """

    def __init__(self, base: Path, *, forge_toml: str = FORGE_TOML_PROTECTED) -> None:
        self.base = base
        base.mkdir(parents=True, exist_ok=True)
        self.env = clean_env(HOME=str(base))
        self.bare = {name: base / f"{name}.git" for name in ("origin", "backup")}
        for path in self.bare.values():
            self.git("init", "-q", "--bare", "-b", "main", str(path), cwd=base)
        self.work = base / "work"
        self.git("clone", "-q", str(self.bare["origin"]), str(self.work), cwd=base)
        self.git("checkout", "-q", "-B", "main")
        self.git("remote", "add", "backup", str(self.bare["backup"]))
        (self.work / "README.md").write_text("base\n")
        (self.work / ".agents").mkdir(parents=True, exist_ok=True)
        (self.work / ".agents/forge.toml").write_text(forge_toml)
        self.git("add", ".")
        self.git("commit", "-q", "-m", "init")
        self.git("push", "-q", "-u", "origin", "main")
        self.git("remote", "set-head", "origin", "main")
        self.git("tag", "v1")
        self.git("push", "-q", "origin", "refs/tags/v1")

        # `feat/merged`: commit on branch, merge into main, push both so `origin/feat/merged` <= `origin/main`.
        self.git("switch", "-q", "-c", "feat/merged")
        (self.work / "merged.txt").write_text("merged\n")
        self.git("add", "merged.txt")
        self.git("commit", "-q", "-m", "merged feature")
        self.git("push", "-q", "origin", "feat/merged")
        self.git("push", "-q", "backup", "feat/merged")
        self.git("switch", "-q", "main")
        self.git("merge", "-q", "--no-ff", "feat/merged", "-m", "merge feat/merged")
        self.git("push", "-q", "origin", "main")

        # `release`: points at a commit merged into `origin/main`, but protected by forge.toml.
        self.git("branch", "release", "feat/merged")
        self.git("push", "-q", "origin", "release")

        # `feat/unmerged`: commit NOT merged into `origin/main`.
        self.git("switch", "-q", "-c", "feat/unmerged")
        (self.work / "unmerged.txt").write_text("unmerged\n")
        self.git("add", "unmerged.txt")
        self.git("commit", "-q", "-m", "unmerged feature")
        self.git("push", "-q", "origin", "feat/unmerged")

        # Fetch all remotes so `refs/remotes/origin/*` are populated.
        self.git("fetch", "-q", "--all")
        self.git("switch", "-q", "feat/merged")

    def git(self, *args: str, cwd: Path | None = None) -> str:
        done = subprocess.run([REAL_GIT or "git", *args], cwd=cwd or self.work, env=self.env,
                              capture_output=True, text=True, check=False)
        if done.returncode != 0:
            raise AssertionError(f"git {' '.join(args)} failed:\n{done.stdout}{done.stderr}")
        return done.stdout.strip()

    def remote_head(self, remote: str, branch: str) -> str | None:
        done = subprocess.run([REAL_GIT or "git", "rev-parse", "--verify", "-q", f"refs/heads/{branch}"],
                              cwd=self.bare[remote], env=self.env, capture_output=True, text=True, check=False)
        return done.stdout.strip() if done.returncode == 0 else None

    def repush_merged(self) -> None:
        self.git("push", "-q", "origin", "feat/merged:refs/heads/feat/merged")
        self.git("fetch", "-q", "origin")


class DeleteMergedCapabilityCliHerdrTests(LifecycleTestCase):
    """`delete-merged` is registered in CAPABILITIES and accepted by `lane start --allow` and `lane allow` on Herdr."""

    def setUp(self) -> None:
        super().setUp()
        clean_lane_env(self.env)

    def test_delete_merged_in_capabilities_and_herdr_cli(self) -> None:
        self.assertIn("delete-merged", AUTH_CAPABILITIES)
        self.assertIn("delete-merged", LANE_CAPABILITIES)

        started = self.run_tool("start", "dm-1", "--kind", "claude", "--allow", "delete-merged",
                                "--cwd", str(self.cwd), "--force")
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        self.assertEqual(self.record("dm-1").get("allow"), ["delete-merged"])

        dropped = self.run_tool("allow", "dm-1", "-delete-merged")
        self.assertEqual(dropped.returncode, 0, dropped.stdout + dropped.stderr)
        self.assertEqual(self.record("dm-1").get("allow"), [])

        added = self.run_tool("allow", "dm-1", "+delete-merged")
        self.assertEqual(added.returncode, 0, added.stdout + added.stderr)
        self.assertEqual(self.record("dm-1").get("allow"), ["delete-merged"])


class DeleteMergedCapabilityCliRexTests(LaneRexTestCase):
    """`delete-merged` is accepted by `lane start --allow` and `lane allow` on Rex."""

    def env(self, **extra: str) -> dict[str, str]:
        base = super().env()
        clean_lane_env(base)
        return {**base, **extra}

    def test_delete_merged_in_rex_cli(self) -> None:
        started = self.lane("start", "dm-rx", "--kind", "claude", "--allow", "delete-merged",
                            "--cwd", str(self.cwd), "--force", FAKE_AGENT_MODE="idle")
        self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
        self.assertEqual(self.record("dm-rx").get("allow"), ["delete-merged"])

        dropped = self.lane("allow", "dm-rx", "-delete-merged")
        self.assertEqual(dropped.returncode, 0, dropped.stdout + dropped.stderr)
        self.assertEqual(self.record("dm-rx").get("allow"), [])

        added = self.lane("allow", "dm-rx", "+delete-merged")
        self.assertEqual(added.returncode, 0, added.stdout + added.stderr)
        self.assertEqual(self.record("dm-rx").get("allow"), ["delete-merged"])


class DeleteMergedGuardAndApiTests(unittest.TestCase):
    """Text guard, exec-time git shim + pre-push hook, and `gh api` / `glab api` DELETE rules."""

    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.base = Path(self.tmp.name).resolve()
        self.home = self.base / "home"
        self.home.mkdir()

    def text_reason(self, command: str, *, cwd: Path, allow: str = "") -> str | None:
        env = clean_env(HOME=str(self.home), LOOMATIC_LANE="lane-x", LOOMATIC_LANE_ALLOW=allow)
        return lane_authority.refusal_reason(command, str(cwd), env)

    def assert_text_allowed(self, command: str, *, cwd: Path, allow: str = "") -> None:
        reason = self.text_reason(command, cwd=cwd, allow=allow)
        self.assertIsNone(reason, f"expected allowed ({allow!r}): {command}\ngot: {reason}")

    def assert_text_refused(self, command: str, capability: str, *, cwd: Path, allow: str = "") -> None:
        reason = self.text_reason(command, cwd=cwd, allow=allow)
        self.assertIsNotNone(reason, f"expected refusal ({capability}) with allow={allow!r}: {command}")
        assert reason is not None
        self.assertIn(capability, reason, f"expected {capability!r} in refusal for {command}:\n{reason}")

    def test_text_guard_git_push_delete_merged_vs_push_force(self) -> None:
        """Text guard splits merged branch deletions (`delete-merged`) from unmerged, default, protected,
        tag, force-push, non-owning-remote and missing-ref pushes (`push-force` / `merge` / `push-mirror`)."""
        repos = BranchFixture(self.base / "text")
        work = repos.work

        # Merged non-default non-protected branch: needs delete-merged (or push-force).
        for command in (
            "git push --delete origin feat/merged",
            "git push -d origin feat/merged",
            "git push origin :feat/merged",
            "git push origin :refs/heads/feat/merged",
        ):
            with self.subTest(merged_delete=command):
                self.assert_text_refused(command, "delete-merged", cwd=work)
                self.assert_text_allowed(command, cwd=work, allow="delete-merged")
                self.assert_text_allowed(command, cwd=work, allow="push-force")

        # Unmerged branch: needs push-force, NOT satisfied by delete-merged.
        for command in (
            "git push --delete origin feat/unmerged",
            "git push -d origin feat/unmerged",
            "git push origin :feat/unmerged",
        ):
            with self.subTest(unmerged_delete=command):
                self.assert_text_refused(command, "push-force", cwd=work, allow="delete-merged")
                self.assert_text_allowed(command, cwd=work, allow="push-force")

        # Default branch: never eligible for delete-merged (even with merge + delete-merged).
        for command in ("git push --delete origin main", "git push origin :main"):
            with self.subTest(default_delete=command):
                self.assert_text_refused(command, "merge", cwd=work, allow="delete-merged")
                self.assert_text_refused(command, "push-force", cwd=work, allow="merge,delete-merged")

        # Protected branch (ancestor of origin/main, declared in [authority] protected_branches): needs push-force.
        for command in ("git push --delete origin release", "git push origin :release"):
            with self.subTest(protected_delete=command):
                self.assert_text_refused(command, "push-force", cwd=work, allow="delete-merged")
                self.assert_text_allowed(command, cwd=work, allow="push-force")

        # Editing local worktree `.agents/forge.toml` cannot unprotect `release` (origin/main wins).
        (work / ".agents/forge.toml").write_text('repo = "o/r"\nremote = "origin"\n')
        self.assert_text_refused("git push --delete origin release", "push-force", cwd=work, allow="delete-merged")

        # Non-owning remote still needs push-mirror.
        self.assert_text_refused("git push --delete backup feat/merged", "push-mirror", cwd=work, allow="delete-merged")

        # Tag deletion is not a branch deletion: needs push-force.
        for command in ("git push --delete origin refs/tags/v1", "git push origin :refs/tags/v1"):
            with self.subTest(tag_delete=command):
                self.assert_text_refused(command, "push-force", cwd=work, allow="delete-merged")

        # Force pushes (not deletions) still need push-force.
        for command in (
            "git push --force origin feat/merged",
            "git push -f origin feat/merged",
            "git push --force-with-lease origin feat/merged",
            "git push origin +HEAD:feat/merged",
        ):
            with self.subTest(force_push=command):
                self.assert_text_refused(command, "push-force", cwd=work, allow="delete-merged")

        # Mixed push (merged deletion + unmerged deletion) needs push-force.
        self.assert_text_refused("git push --delete origin feat/merged feat/unmerged",
                                 "push-force", cwd=work, allow="delete-merged")

        # Unknown / unfetched remote branch fails closed to push-force.
        self.assert_text_refused("git push --delete origin feat/never-fetched",
                                 "push-force", cwd=work, allow="delete-merged")

        # Missing default ref (`refs/remotes/origin/main` and `HEAD` deleted) fails closed to push-force.
        repos.git("symbolic-ref", "-d", "refs/remotes/origin/HEAD")
        repos.git("update-ref", "-d", "refs/remotes/origin/main")
        self.assert_text_refused("git push --delete origin feat/merged",
                                 "push-force", cwd=work, allow="delete-merged")

    def _run_exec_cmd(self, sandbox: Sandbox, repos: BranchFixture, command: str, *, allow: list[str],
                      pane: str = PANE) -> subprocess.CompletedProcess[str]:
        sandbox.set_roots({pane: os.getpid()})
        sandbox.record(allow, pane=pane)
        pane_env = {"REX_BLOCK": pane} if pane.startswith("block:") else {"HERDR_PANE_ID": pane}
        env = sandbox.env(allow=",".join(allow), **pane_env)
        env["PATH"] = sandbox.path()
        return subprocess.run(["/bin/sh", "-c", command], cwd=repos.work, env=env,
                              capture_output=True, text=True, timeout=30)

    def make_sandbox(self, name: str) -> Sandbox:
        path = self.base / name
        path.mkdir(parents=True, exist_ok=True)
        return Sandbox(path)

    def test_exec_guard_and_pre_push_delete_merged(self) -> None:
        """Exec-time git shim AND pre-push hook enforce `delete-merged` vs `push-force` on both Rex and Herdr."""
        sandbox = self.make_sandbox("exec-sb")
        repos = BranchFixture(self.base / "exec-repo")
        real_git = os.path.realpath(REAL_GIT or "git")

        # Both Rex and Herdr bindings allow deleting merged branch with `delete-merged` and refuse without it.
        for backend, pane in (("rex", "block:dm-rex"), ("herdr", "w1:p88")):
            with self.subTest(backend=backend):
                refused = self._run_exec_cmd(sandbox, repos, "git push --delete origin feat/merged",
                                             allow=[], pane=pane)
                self.assertNotEqual(refused.returncode, 0, f"{backend}: empty allow must refuse merged delete")
                self.assertIn("delete-merged", refused.stderr)
                self.assertIsNotNone(repos.remote_head("origin", "feat/merged"))

                ok = self._run_exec_cmd(sandbox, repos, "git push --delete origin feat/merged",
                                        allow=["delete-merged"], pane=pane)
                self.assertEqual(ok.returncode, 0, f"{backend}: delete-merged must allow:\n{ok.stdout}{ok.stderr}")
                self.assertIsNone(repos.remote_head("origin", "feat/merged"))
                repos.repush_merged()

        # Pre-push hook directly (calling real git to bypass shim): allowed with `delete-merged`, refused without.
        refused_hook = self._run_exec_cmd(sandbox, repos, f"{real_git} push origin :feat/merged", allow=[])
        self.assertNotEqual(refused_hook.returncode, 0)
        self.assertIn("delete-merged", refused_hook.stderr)
        self.assertIsNotNone(repos.remote_head("origin", "feat/merged"))

        ok_hook = self._run_exec_cmd(sandbox, repos, f"{real_git} push origin :feat/merged", allow=["delete-merged"])
        self.assertEqual(ok_hook.returncode, 0, ok_hook.stdout + ok_hook.stderr)
        self.assertIsNone(repos.remote_head("origin", "feat/merged"))
        repos.repush_merged()

        # `push-force` still allows deleting a merged branch too.
        ok_pf = self._run_exec_cmd(sandbox, repos, "git push -d origin feat/merged", allow=["push-force"])
        self.assertEqual(ok_pf.returncode, 0, ok_pf.stdout + ok_pf.stderr)
        self.assertIsNone(repos.remote_head("origin", "feat/merged"))
        repos.repush_merged()

        # Unmerged branch, protected branch, default branch and force push refused with `delete-merged` at both layers.
        for label, command, branch in (
            ("unmerged shim", "git push --delete origin feat/unmerged", "feat/unmerged"),
            ("unmerged pre-push", f"{real_git} push origin :feat/unmerged", "feat/unmerged"),
            ("protected shim", "git push --delete origin release", "release"),
            ("protected pre-push", f"{real_git} push origin :release", "release"),
            ("default branch", "git push --delete origin main", "main"),
        ):
            with self.subTest(refused=label):
                caps = ["merge", "delete-merged"] if branch == "main" else ["delete-merged"]
                res = self._run_exec_cmd(sandbox, repos, command, allow=caps)
                self.assertNotEqual(res.returncode, 0, f"{label} must be refused:\n{res.stdout}{res.stderr}")
                self.assertIn("push-force", res.stderr)
                self.assertIsNotNone(repos.remote_head("origin", branch), f"{label} must not delete {branch}")

        # Force push (amended commit on feat/merged) still refused with `delete-merged`.
        pushed_merged = repos.remote_head("origin", "feat/merged")
        repos.git("commit", "-q", "--amend", "-m", "amended merged")
        fp = self._run_exec_cmd(sandbox, repos, "git push --force origin feat/merged", allow=["delete-merged"])
        self.assertNotEqual(fp.returncode, 0)
        self.assertIn("push-force", fp.stderr)
        self.assertEqual(repos.remote_head("origin", "feat/merged"), pushed_merged)

        # Direct Guard.pre_push unit checks (including missing default ref fail-closed).
        merged_oid = pushed_merged
        unmerged_oid = repos.remote_head("origin", "feat/unmerged")
        release_oid = repos.remote_head("origin", "release")
        main_oid = repos.remote_head("origin", "main")
        tag_oid = repos.git("rev-parse", "refs/tags/v1")
        assert merged_oid and unmerged_oid and release_oid and main_oid

        guard_dm = Guard(str(repos.work), {**os.environ, **GIT_ENV}, allowed={"delete-merged"}, git_program=real_git)
        url = str(repos.bare["origin"])
        self.assertIsNone(guard_dm.pre_push(str(repos.work), "origin",
                                            [("(delete)", ZERO, "refs/heads/feat/merged", merged_oid)], url))
        for label, target, oid in (
            ("unmerged", "refs/heads/feat/unmerged", unmerged_oid),
            ("protected", "refs/heads/release", release_oid),
            ("tag", "refs/tags/v1", tag_oid),
        ):
            ref = guard_dm.pre_push(str(repos.work), "origin", [("(delete)", ZERO, target, oid)], url)
            self.assertIsNotNone(ref, f"pre_push must refuse {label}")
            assert ref is not None
            self.assertEqual(ref.capability, "push-force", f"pre_push {label} must need push-force")

        # Missing default ref: pre_push AND exec shim fail closed to push-force.
        repos.git("symbolic-ref", "-d", "refs/remotes/origin/HEAD")
        repos.git("update-ref", "-d", "refs/remotes/origin/main")
        ref_missing = guard_dm.pre_push(str(repos.work), "origin",
                                        [("(delete)", ZERO, "refs/heads/feat/merged", merged_oid)], url)
        self.assertIsNotNone(ref_missing, "missing default ref must fail closed in pre_push")
        assert ref_missing is not None
        self.assertEqual(ref_missing.capability, "push-force")

        missing_exec = self._run_exec_cmd(sandbox, repos, "git push --delete origin feat/merged",
                                          allow=["delete-merged"])
        self.assertNotEqual(missing_exec.returncode, 0, "missing default ref must fail closed at exec time")
        self.assertIn("push-force", missing_exec.stderr)

    def test_gh_api_delete_branch_ref_text_and_exec(self) -> None:
        """`gh api -X DELETE .../git/refs/heads/<b>` is judged identically to `git push --delete` at both the
        text guard and exec-time `gh` shim layers; GET stays allowed."""
        sandbox = self.make_sandbox("gh-sb")
        repos = BranchFixture(self.base / "gh-repo")
        work = repos.work

        # Merged branch deletion via gh api: refused without cap, allowed with delete-merged or push-force.
        for cmd in (
            "gh api -X DELETE repos/o/r/git/refs/heads/feat/merged",
            "gh api --method DELETE repos/o/r/git/refs/heads/feat/merged",
            "gh api -XDELETE /repos/o/r/git/refs/heads/feat/merged",
        ):
            with self.subTest(gh_merged=cmd):
                self.assert_text_refused(cmd, "delete-merged", cwd=work)
                self.assert_text_allowed(cmd, cwd=work, allow="delete-merged")
                self.assert_text_allowed(cmd, cwd=work, allow="push-force")

                sandbox.log.write_text("")
                ref = self._run_exec_cmd(sandbox, repos, cmd, allow=[])
                self.assertNotEqual(ref.returncode, 0, f"exec gh must refuse without cap: {cmd}")
                self.assertIn("delete-merged", ref.stderr)
                self.assertEqual(sandbox.log.read_text(), "", "fake gh must not run when refused")

                sandbox.log.write_text("")
                ok = self._run_exec_cmd(sandbox, repos, cmd, allow=["delete-merged"])
                self.assertEqual(ok.returncode, 0, f"exec gh must allow with delete-merged: {cmd}\n{ok.stderr}")
                self.assertIn("gh api", sandbox.log.read_text())

        # Unmerged branch (plain and obfuscated REST paths), protected branch, default branch, tag, foreign repo:
        # all refused with `delete-merged` at both text and exec layers.
        must_refuse_dm = (
            ("unmerged", "gh api -X DELETE repos/o/r/git/refs/heads/feat/unmerged", "push-force"),
            ("unmerged double slash", "gh api -X DELETE repos/o/r/git/refs//heads/feat/unmerged", "push-force"),
            ("unmerged dot segment", "gh api -X DELETE repos/o/r/git/refs/./heads/feat/unmerged", "push-force"),
            ("unmerged pct-encoded", "gh api -X DELETE repos/o/r/git/refs/%68eads/feat/unmerged", "push-force"),
            ("protected branch", "gh api -X DELETE repos/o/r/git/refs/heads/release", "push-force"),
            ("foreign repo", "gh api -X DELETE repos/other/repo/git/refs/heads/feat/merged", "push-force"),
            ("tag ref", "gh api -X DELETE repos/o/r/git/refs/tags/v1", "push-force"),
        )
        for label, cmd, needed in must_refuse_dm:
            with self.subTest(gh_refused=label):
                self.assert_text_refused(cmd, needed, cwd=work, allow="delete-merged")
                sandbox.log.write_text("")
                ref = self._run_exec_cmd(sandbox, repos, cmd, allow=["delete-merged"])
                self.assertNotEqual(ref.returncode, 0, f"exec gh must refuse {label}: {cmd}")
                self.assertIn(needed, ref.stderr)
                self.assertEqual(sandbox.log.read_text(), "")
                # push-force allows non-default deletions.
                self.assert_text_allowed(cmd, cwd=work, allow="push-force")

        # Default branch deletion via gh api refused even with merge + delete-merged.
        main_cmd = "gh api -X DELETE repos/o/r/git/refs/heads/main"
        self.assert_text_refused(main_cmd, "push-force", cwd=work, allow="merge,delete-merged")
        sandbox.log.write_text("")
        main_exec = self._run_exec_cmd(sandbox, repos, main_cmd, allow=["merge", "delete-merged"])
        self.assertNotEqual(main_exec.returncode, 0)
        self.assertEqual(sandbox.log.read_text(), "")

        # Plain GET (no -X DELETE) stays allowed without capabilities.
        get_cmd = "gh api repos/o/r/git/refs/heads/feat/unmerged"
        self.assert_text_allowed(get_cmd, cwd=work, allow="")
        sandbox.log.write_text("")
        get_exec = self._run_exec_cmd(sandbox, repos, get_cmd, allow=[])
        self.assertEqual(get_exec.returncode, 0, get_exec.stderr)
        self.assertIn("gh api", sandbox.log.read_text())

        # Missing default ref fails closed to push-force for gh api DELETE too.
        repos.git("symbolic-ref", "-d", "refs/remotes/origin/HEAD")
        repos.git("update-ref", "-d", "refs/remotes/origin/main")
        merged_cmd = "gh api -X DELETE repos/o/r/git/refs/heads/feat/merged"
        self.assert_text_refused(merged_cmd, "push-force", cwd=work, allow="delete-merged")
        sandbox.log.write_text("")
        missing_exec = self._run_exec_cmd(sandbox, repos, merged_cmd, allow=["delete-merged"])
        self.assertNotEqual(missing_exec.returncode, 0)
        self.assertIn("push-force", missing_exec.stderr)
        self.assertEqual(sandbox.log.read_text(), "")

    def test_glab_api_delete_branch_text_and_exec(self) -> None:
        """`glab api -X DELETE .../repository/branches/<b>` follows the same `delete-merged` / `push-force`
        rules at both the text and exec-time `glab` shim layers; GET stays allowed."""
        sandbox = self.make_sandbox("glab-sb")
        repos = BranchFixture(self.base / "glab-repo")
        work = repos.work

        for cmd in (
            "glab api -X DELETE projects/o%2Fr/repository/branches/feat%2Fmerged",
            "glab api --method DELETE projects/:fullpath/repository/branches/feat%2Fmerged",
        ):
            with self.subTest(glab_merged=cmd):
                self.assert_text_refused(cmd, "delete-merged", cwd=work)
                self.assert_text_allowed(cmd, cwd=work, allow="delete-merged")
                self.assert_text_allowed(cmd, cwd=work, allow="push-force")

                sandbox.log.write_text("")
                ref = self._run_exec_cmd(sandbox, repos, cmd, allow=[])
                self.assertNotEqual(ref.returncode, 0)
                self.assertIn("delete-merged", ref.stderr)
                self.assertEqual(sandbox.log.read_text(), "")

                sandbox.log.write_text("")
                ok = self._run_exec_cmd(sandbox, repos, cmd, allow=["delete-merged"])
                self.assertEqual(ok.returncode, 0, ok.stderr)
                self.assertIn("glab api", sandbox.log.read_text())

        for label, cmd in (
            ("unmerged", "glab api -X DELETE projects/o%2Fr/repository/branches/feat%2Funmerged"),
            ("protected", "glab api -X DELETE projects/o%2Fr/repository/branches/release"),
            ("default branch", "glab api -X DELETE projects/o%2Fr/repository/branches/main"),
        ):
            with self.subTest(glab_refused=label):
                caps = "merge,delete-merged" if label == "default branch" else "delete-merged"
                self.assert_text_refused(cmd, "push-force", cwd=work, allow=caps)
                sandbox.log.write_text("")
                ref = self._run_exec_cmd(sandbox, repos, cmd, allow=caps.split(","))
                self.assertNotEqual(ref.returncode, 0)
                self.assertIn("push-force", ref.stderr)
                self.assertEqual(sandbox.log.read_text(), "")

        # Plain GET stays allowed.
        get_cmd = "glab api projects/o%2Fr/repository/branches/feat%2Funmerged"
        self.assert_text_allowed(get_cmd, cwd=work, allow="")
        sandbox.log.write_text("")
        get_exec = self._run_exec_cmd(sandbox, repos, get_cmd, allow=[])
        self.assertEqual(get_exec.returncode, 0, get_exec.stderr)
        self.assertIn("glab api", sandbox.log.read_text())


if __name__ == "__main__":
    unittest.main()
