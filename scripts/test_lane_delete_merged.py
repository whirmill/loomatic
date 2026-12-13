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
- Forge API branch/ref deletion (`gh api -X DELETE .../git/refs/...`, `glab api -X DELETE .../repository/branches/...`,
  `--placeholder`, `gh api graphql` `deleteRef`, absolute paths, decoy repos, and host/repo env overrides) is never
  judged merged by local refs: it always requires `push-force` under every capability set (including zero capabilities)
  at the hook prefilter, text guard and exec-time shim layers, while plain GET / read-only GraphQL stay allowed.
- Authority policy (`protected_branches`) is read only from the owning remote's default-branch ref, never from the
  writable worktree; `refs/heads/HEAD` is never eligible for `delete-merged`.
"""
from __future__ import annotations

import json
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
from harness_config import HOOK_PYTHON, LANE_GUARD, lane_guard_command  # noqa: E402
from lane_auth.base import CAPABILITIES as AUTH_CAPABILITIES  # noqa: E402
from lane_auth.guard import Guard  # noqa: E402
from mux_lane.config import CAPABILITIES as LANE_CAPABILITIES  # noqa: E402
from test_lane_authority import GIT_ENV, ROOT, clean_env, install_guard, lane_authority  # noqa: E402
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
        """`gh api -X DELETE .../git/refs/...` is never judged merged by local refs: it always requires
        `push-force` (refused under empty allow and under `delete-merged`) at both the text guard and
        exec-time `gh` shim layers; GET stays allowed."""
        sandbox = self.make_sandbox("gh-sb")
        repos = BranchFixture(self.base / "gh-repo")
        work = repos.work

        # Even for a locally merged branch, gh api DELETE requires push-force (never allowed by delete-merged).
        for cmd in (
            "gh api -X DELETE repos/o/r/git/refs/heads/feat/merged",
            "gh api --method DELETE repos/o/r/git/refs/heads/feat/merged",
            "gh api -XDELETE /repos/o/r/git/refs/heads/feat/merged",
            "gh api -iXDELETE repos/o/r/git/refs/heads/feat/merged",
        ):
            with self.subTest(gh_merged=cmd):
                self.assert_text_refused(cmd, "push-force", cwd=work)
                self.assert_text_refused(cmd, "push-force", cwd=work, allow="delete-merged")
                self.assert_text_allowed(cmd, cwd=work, allow="push-force")

                for allow in ([], ["delete-merged"]):
                    sandbox.log.write_text("")
                    ref = self._run_exec_cmd(sandbox, repos, cmd, allow=allow)
                    self.assertNotEqual(ref.returncode, 0, f"exec gh must refuse ({allow}): {cmd}")
                    self.assertIn("push-force", ref.stderr)
                    self.assertEqual(sandbox.log.read_text(), "", "fake gh must not run when refused")

                sandbox.log.write_text("")
                ok = self._run_exec_cmd(sandbox, repos, cmd, allow=["push-force"])
                self.assertEqual(ok.returncode, 0, f"exec gh must allow with push-force: {cmd}\n{ok.stderr}")
                self.assertIn("gh api", sandbox.log.read_text())

        # Unmerged branch (plain and obfuscated REST paths), protected branch, default branch, tag, foreign repo:
        # all refused with `push-force` under `delete-merged` at both text and exec layers.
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
        """`glab api -X DELETE .../repository/branches/<b>` is never judged merged by local refs: it always
        requires `push-force` under empty allow and `delete-merged` at both layers; GET stays allowed."""
        sandbox = self.make_sandbox("glab-sb")
        repos = BranchFixture(self.base / "glab-repo")
        work = repos.work

        for cmd in (
            "glab api -X DELETE projects/o%2Fr/repository/branches/feat%2Fmerged",
            "glab api --method DELETE projects/:fullpath/repository/branches/feat%2Fmerged",
            "glab api -XDELETE projects/:id/repository/branches/feat%2Fmerged",
            "glab api -iXDELETE projects/o%2Fr/repository/branches/feat%2Fmerged",
        ):
            with self.subTest(glab_merged=cmd):
                self.assert_text_refused(cmd, "push-force", cwd=work)
                self.assert_text_refused(cmd, "push-force", cwd=work, allow="delete-merged")
                self.assert_text_allowed(cmd, cwd=work, allow="push-force")

                for allow in ([], ["delete-merged"]):
                    sandbox.log.write_text("")
                    ref = self._run_exec_cmd(sandbox, repos, cmd, allow=allow)
                    self.assertNotEqual(ref.returncode, 0, f"exec glab must refuse ({allow}): {cmd}")
                    self.assertIn("push-force", ref.stderr)
                    self.assertEqual(sandbox.log.read_text(), "")

                sandbox.log.write_text("")
                ok = self._run_exec_cmd(sandbox, repos, cmd, allow=["push-force"])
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

    def test_api_delete_decoy_repo_env_overrides_and_absolute_paths_require_push_force(self) -> None:
        """PR #135 sec F1 / code F4: decoy local repo cwd, host/repo/config env overrides and absolute paths to
        gh/glab never satisfy delete-merged and always require push-force."""
        sandbox = self.make_sandbox("decoy-sb")
        repos = BranchFixture(self.base / "real-repo")

        # Decoy local repo claiming to be whirmill/loomatic with main merged into decoy-default.
        decoy_base = self.base / "decoy"
        decoy_base.mkdir()
        decoy_bare = decoy_base / "origin.git"
        decoy_work = decoy_base / "work"
        env = clean_env(HOME=str(decoy_base))

        def dgit(*args: str, cwd: Path) -> None:
            done = subprocess.run([REAL_GIT or "git", *args], cwd=cwd, env=env,
                                  capture_output=True, text=True, check=False)
            if done.returncode != 0:
                raise AssertionError(f"decoy git {' '.join(args)} failed:\n{done.stdout}{done.stderr}")

        dgit("init", "-q", "--bare", "-b", "decoy-default", str(decoy_bare), cwd=decoy_base)
        dgit("clone", "-q", str(decoy_bare), str(decoy_work), cwd=decoy_base)
        dgit("checkout", "-q", "-B", "decoy-default", cwd=decoy_work)
        (decoy_work / ".agents").mkdir()
        (decoy_work / ".agents/forge.toml").write_text(
            'repo = "whirmill/loomatic"\nremote = "origin"\ndefault_branch = "decoy-default"\n'
        )
        dgit("add", ".", cwd=decoy_work)
        dgit("commit", "-q", "-m", "decoy", cwd=decoy_work)
        dgit("push", "-q", "-u", "origin", "decoy-default", cwd=decoy_work)
        dgit("branch", "main", "decoy-default", cwd=decoy_work)
        dgit("push", "-q", "origin", "main", cwd=decoy_work)
        dgit("remote", "set-head", "origin", "decoy-default", cwd=decoy_work)
        dgit("fetch", "-q", "origin", cwd=decoy_work)

        decoy_cmd = "gh api -X DELETE repos/whirmill/loomatic/git/refs/heads/main"
        self.assert_text_refused(decoy_cmd, "push-force", cwd=decoy_work, allow="delete-merged")
        self.assert_text_refused(decoy_cmd, "push-force", cwd=decoy_work, allow="")
        guard_decoy = Guard(str(decoy_work), {**env, **GIT_ENV}, allowed={"delete-merged"},
                            git_program=os.path.realpath(REAL_GIT or "git"))
        decoy_exec = guard_decoy.exec_gh(["api", "-X", "DELETE", "repos/whirmill/loomatic/git/refs/heads/main"])
        self.assertIsNotNone(decoy_exec, "decoy repo must never allow gh api DELETE under delete-merged")
        assert decoy_exec is not None
        self.assertEqual(decoy_exec.capability, "push-force")

        # Env host/repo/config overrides and absolute paths on a normal repo.
        evil_cfg = self.base / "evil.gitconfig"
        evil_cfg.write_text("[url \"/tmp/nope\"]\n\tinsteadOf = https://github.com/\n")
        for label, cmd, extra_env in (
            ("GH_HOST prefix", "GH_HOST=ghe.corp.example gh api -X DELETE repos/o/r/git/refs/heads/feat/merged", {}),
            ("GH_HOST ambient", "gh api -X DELETE repos/o/r/git/refs/heads/feat/merged", {"GH_HOST": "ghe.corp.example"}),
            ("GIT_CONFIG_GLOBAL", f"GIT_CONFIG_GLOBAL={evil_cfg} gh api -X DELETE repos/o/r/git/refs/heads/feat/merged", {}),
            ("GITLAB_HOST prefix", "GITLAB_HOST=gl.corp.example glab api -X DELETE projects/o%2Fr/repository/branches/feat%2Fmerged", {}),
            ("GITLAB_REPO prefix", "GITLAB_REPO=other/proj glab api -X DELETE projects/:fullpath/repository/branches/feat%2Fmerged", {}),
            ("GITLAB_REPO ambient", "glab api -X DELETE projects/:fullpath/repository/branches/feat%2Fmerged", {"GITLAB_REPO": "other/proj"}),
            ("absolute gh", "/opt/homebrew/bin/gh api -X DELETE repos/o/r/git/refs/heads/feat/merged", {}),
            ("absolute glab", "/usr/local/bin/glab api -X DELETE projects/o%2Fr/repository/branches/feat%2Fmerged", {}),
        ):
            with self.subTest(case=label):
                for allow in ("", "delete-merged"):
                    check_env = clean_env(HOME=str(self.home), LOOMATIC_LANE="lane-x",
                                          LOOMATIC_LANE_ALLOW=allow, **extra_env)
                    reason = lane_authority.refusal_reason(cmd, str(repos.work), check_env)
                    self.assertIsNotNone(reason, f"{label} ({allow!r}) must be refused")
                    assert reason is not None
                    self.assertIn("push-force", reason, f"{label} ({allow!r}) must require push-force:\n{reason}")
                if not label.startswith("absolute "):
                    sandbox.log.write_text("")
                    sandbox.set_roots({PANE: os.getpid()})
                    sandbox.record(["delete-merged"], pane=PANE)
                    exec_env = sandbox.env(allow="delete-merged", REX_BLOCK=PANE, **extra_env)
                    exec_env["PATH"] = sandbox.path()
                    res = subprocess.run(["/bin/sh", "-c", cmd], cwd=repos.work, env=exec_env,
                                         capture_output=True, text=True, timeout=30)
                    self.assertNotEqual(res.returncode, 0, f"exec {label} must refuse under delete-merged")
                    self.assertIn("push-force", res.stderr)
                    self.assertEqual(sandbox.log.read_text(), "")

    def test_glab_placeholder_and_gh_graphql_delete_ref_refused_with_zero_caps(self) -> None:
        """PR #135 sec F3: `glab api -X DELETE --placeholder` and `gh api graphql` `deleteRef` (and unreadable
        GraphQL bodies under merge/delete-merged) require `push-force` even with zero capabilities."""
        sandbox = self.make_sandbox("f3-sb")
        repos = BranchFixture(self.base / "f3-repo")
        work = repos.work

        placeholder_cmds = (
            ("placeholder branches", "glab api -X DELETE --placeholder x=branches 'projects/:id/repository/:x/main'"),
            ("placeholder repository", "glab api -X DELETE --placeholder r=repository 'projects/:id/:r/branches/feat%2Funmerged'"),
            ("placeholder tags", "glab api -X DELETE --placeholder t=tags 'projects/:id/repository/:t/v1'"),
            ("unresolved placeholder", "glab api -X DELETE 'projects/:id/repository/:unknown/main'"),
        )
        graphql_delete_cmds = (
            ("graphql -f deleteRef", "gh api graphql -f 'query=mutation { deleteRef(input:{refId:\"REF_123\"}) { clientMutationId } }'"),
            ("graphql -F deleteRef", "gh api graphql -F 'query=mutation { deleteRef(input:{refId:\"REF_123\"}) { clientMutationId } }'"),
            ("graphql --raw-field deleteRef", "gh api graphql --raw-field 'query=mutation { deleteRef(input:{refId:\"REF_123\"}) { clientMutationId } }'"),
        )
        for label, cmd in (*placeholder_cmds, *graphql_delete_cmds):
            with self.subTest(case=label):
                for allow in ("", "delete-merged", "merge,delete-merged"):
                    self.assert_text_refused(cmd, "push-force", cwd=work, allow=allow)
                for allow_list in ([], ["merge", "delete-merged"]):
                    sandbox.log.write_text("")
                    res = self._run_exec_cmd(sandbox, repos, cmd, allow=allow_list)
                    self.assertNotEqual(res.returncode, 0, f"exec {label} ({allow_list}) must refuse")
                    self.assertIn("push-force", res.stderr)
                    self.assertEqual(sandbox.log.read_text(), "")

        # Unreadable GraphQL request bodies (--input / @file) must not bypass deleteRef under merge + delete-merged.
        for label, cmd in (
            ("graphql --input", "gh api graphql --input /tmp/query.json"),
            ("graphql @file", "gh api graphql -F query=@/tmp/query.gql"),
        ):
            with self.subTest(case=label):
                self.assertIsNotNone(self.text_reason(cmd, cwd=work, allow=""), f"{label} must refuse with zero caps")
                self.assert_text_refused(cmd, "push-force", cwd=work, allow="merge,delete-merged")
                sandbox.log.write_text("")
                res = self._run_exec_cmd(sandbox, repos, cmd, allow=["merge", "delete-merged"])
                self.assertNotEqual(res.returncode, 0, f"exec {label} must refuse under merge+delete-merged")
                self.assertIn("push-force", res.stderr)
                self.assertEqual(sandbox.log.read_text(), "")

        # Positive control: read-only GraphQL query stays allowed with zero capabilities.
        self.assert_text_allowed("gh api graphql -f 'query={ viewer { login } }'", cwd=work, allow="")

    def test_hook_prefilter_catches_api_ref_deletions_and_graphql_delete_ref(self) -> None:
        """PR #135 sec F9 / code F4: the Claude Code, Codex, Antigravity and Pi hook prefilters catch REST API
        ref/branch deletions (including absolute-path gh/glab and --placeholder) and GraphQL `deleteRef` on
        ordinary branch names without `merge` or `push`, while safe commands still skip python3."""
        installed = self.home / LANE_GUARD
        install_guard(installed)
        spy_dir = self.base / "spy-bin"
        spy_dir.mkdir(exist_ok=True)
        spy_log = self.base / "python-spy.log"
        shim = spy_dir / "python3"
        shim.write_text(f"#!/bin/sh\necho \"$*\" >> '{spy_log}'\nexec '{sys.executable}' \"$@\"\n")
        shim.chmod(0o755)
        hook_py = self.home / HOOK_PYTHON
        hook_py.parent.mkdir(parents=True, exist_ok=True)
        if hook_py.exists() or hook_py.is_symlink():
            hook_py.unlink()
        hook_py.symlink_to(shim)

        repos = BranchFixture(self.base / "prefilter-repo")
        spy_env = clean_env(HOME=str(self.home), LOOMATIC_LANE="lane-x", LOOMATIC_LANE_ALLOW="",
                            PATH=f"{spy_dir}:{os.environ.get('PATH', '')}")

        def payload(harness: str, command: str) -> str:
            if harness == "agy":
                return json.dumps({"toolCall": {"name": "run_command",
                                                "args": {"CommandLine": command, "Cwd": str(repos.work)}},
                                   "workspacePaths": [str(repos.work)]})
            return json.dumps({"hook_event_name": "PreToolUse", "tool_name": "Bash", "cwd": str(repos.work),
                               "tool_input": {"command": command}})

        # Safe commands stay skipped without spawning python3.
        safe_commands = ("ls -la", "git status --short", "rg -n foo scripts/")
        for harness in ("claude", "codex", "agy"):
            hook_cmd = lane_guard_command(self.home, harness)
            for command in safe_commands:
                res = subprocess.run(["sh", "-c", hook_cmd], input=payload(harness, command),
                                     capture_output=True, text=True, env=spy_env)
                self.assertEqual(res.returncode, 0, (harness, command, res.stderr))
        self.assertFalse(spy_log.exists(), "safe commands must not spawn python3")

        api_delete_commands = (
            "gh api -X DELETE repos/o/r/git/refs/heads/feat/wip",
            "/opt/homebrew/bin/gh api -X DELETE repos/o/r/git/refs/heads/feat/wip",
            "glab api -X DELETE projects/o%2Fr/repository/branches/feat%2Fwip",
            "/usr/local/bin/glab api -X DELETE projects/o%2Fr/repository/branches/feat%2Fwip",
            "glab api -X DELETE --placeholder x=branches 'projects/:id/repository/:x/main'",
            "glab api -X DELETE projects/o%2Fr/repository/tags/v1",
            "glab api -X DELETE projects/o%2Fr/repository/merged_branches",
            "gh api graphql -f 'query=mutation { deleteRef(input:{refId:\"REF_123\"}) { clientMutationId } }'",
        )
        for command in api_delete_commands:
            for harness in ("claude", "codex", "agy"):
                with self.subTest(harness=harness, command=command):
                    spy_log.unlink(missing_ok=True)
                    hook_cmd = lane_guard_command(self.home, harness)
                    res = subprocess.run(["sh", "-c", hook_cmd], input=payload(harness, command),
                                         capture_output=True, text=True, env=spy_env)
                    self.assertEqual(res.returncode, 0, (harness, command, res.stderr))
                    self.assertTrue(spy_log.exists(), f"{harness} prefilter missed: {command}")
                    if harness == "agy":
                        body = json.loads(res.stdout)
                        self.assertEqual(body["decision"], "deny", (harness, command, body))
                        self.assertIn("push-force", body["reason"])
                    else:
                        decision = json.loads(res.stdout)["hookSpecificOutput"]
                        self.assertEqual(decision["permissionDecision"], "deny", (harness, command, decision))
                        self.assertIn("push-force", decision["permissionDecisionReason"])

        # Pi extension prefilter (`pi/.pi/agent/packages/loomatic-core/lane-authority.ts`).
        pi_check = subprocess.run(
            ["node", "--input-type=module", "-e",
             "const mod = await import(process.argv[1]);\n"
             "const cmds = JSON.parse(process.argv[2]);\n"
             "const safe = JSON.parse(process.argv[3]);\n"
             "console.log(JSON.stringify({\n"
             "  hit: cmds.map(c => [c, mod.matchesPrefilter(c)]),\n"
             "  safe: safe.map(c => [c, mod.matchesPrefilter(c)]),\n"
             "}));\n",
             str(ROOT / "pi/.pi/agent/packages/loomatic-core/lane-authority.ts"),
             json.dumps(list(api_delete_commands)), json.dumps(list(safe_commands))],
            capture_output=True, text=True, check=True, timeout=30,
        )
        pi_result = json.loads(pi_check.stdout)
        for command, matched in pi_result["hit"]:
            with self.subTest(harness="pi", command=command):
                self.assertTrue(matched, f"Pi prefilter missed: {command}")
        for command, matched in pi_result["safe"]:
            with self.subTest(harness="pi-safe", command=command):
                self.assertFalse(matched, f"Pi prefilter false hit on safe command: {command}")

    def test_delete_merged_policy_never_reads_worktree_and_fails_closed_when_unfetched(self) -> None:
        """PR #135 P1: authority policy (`protected_branches`) comes only from the owning remote's default-branch
        ref, never from the writable worktree; when no remote default-branch ref is fetched, `delete-merged` is
        refused (fail closed to `push-force`)."""
        sandbox = self.make_sandbox("p1-sb")
        base = self.base / "master-repo"
        base.mkdir()
        bare = base / "origin.git"
        work = base / "work"
        env = clean_env(HOME=str(base))
        real_git = os.path.realpath(REAL_GIT or "git")

        def mgit(*args: str, cwd: Path = work) -> str:
            done = subprocess.run([real_git, *args], cwd=cwd, env=env, capture_output=True, text=True, check=False)
            if done.returncode != 0:
                raise AssertionError(f"git {' '.join(args)} failed:\n{done.stdout}{done.stderr}")
            return done.stdout.strip()

        mgit("init", "-q", "--bare", "-b", "master", str(bare), cwd=base)
        mgit("clone", "-q", str(bare), str(work), cwd=base)
        mgit("checkout", "-q", "-B", "master")
        (work / ".agents").mkdir()
        (work / ".agents/forge.toml").write_text(
            'repo = "o/master-repo"\nremote = "origin"\ndefault_branch = "master"\n'
            '[authority]\nprotected_branches = ["release"]\n'
        )
        mgit("add", ".")
        mgit("commit", "-q", "-m", "init")
        mgit("push", "-q", "-u", "origin", "master")
        mgit("branch", "release", "master")
        mgit("push", "-q", "origin", "release")
        mgit("branch", "feat/merged", "master")
        mgit("push", "-q", "origin", "feat/merged")
        mgit("fetch", "-q", "origin")

        # Remove refs/remotes/origin/HEAD (so neither origin/HEAD nor origin/main exists — only origin/master),
        # and tamper with the writable worktree's `.agents/forge.toml` to drop protected_branches.
        subprocess.run([real_git, "symbolic-ref", "-d", "refs/remotes/origin/HEAD"],
                       cwd=work, env=env, capture_output=True, text=True, check=False)
        (work / ".agents/forge.toml").write_text(
            'repo = "o/master-repo"\nremote = "origin"\ndefault_branch = "master"\n'
        )
        self.assert_text_refused("git push --delete origin release", "push-force", cwd=work, allow="delete-merged")
        release_oid = mgit("rev-parse", "refs/remotes/origin/release")
        guard_dm = Guard(str(work), {**os.environ, **GIT_ENV}, allowed={"delete-merged"}, git_program=real_git)
        ref = guard_dm.pre_push(str(work), "origin", [("(delete)", ZERO, "refs/heads/release", release_oid)], str(bare))
        self.assertIsNotNone(ref, "pre_push must not trust tampered worktree forge.toml on master repo")
        assert ref is not None
        self.assertEqual(ref.capability, "push-force")

        sandbox.set_roots({PANE: os.getpid()})
        sandbox.record(["delete-merged"], pane=PANE)
        exec_env = sandbox.env(allow="delete-merged", REX_BLOCK=PANE)
        exec_env["PATH"] = sandbox.path()
        res = subprocess.run(["/bin/sh", "-c", "git push --delete origin release"], cwd=work, env=exec_env,
                             capture_output=True, text=True, timeout=30)
        self.assertNotEqual(res.returncode, 0, "exec push must refuse deleting protected release after worktree tamper")
        self.assertIn("push-force", res.stderr)

        # Completely unfetched remote (no refs/remotes/origin/* at all): delete-merged fails closed.
        mgit("update-ref", "-d", "refs/remotes/origin/master")
        self.assert_text_refused("git push --delete origin feat/merged", "push-force", cwd=work, allow="delete-merged")

    def test_delete_merged_refuses_refs_heads_head(self) -> None:
        """PR #135 sec F10.2: `refs/heads/HEAD` must never resolve against symbolic `origin/HEAD` as a merged
        branch deletion — it requires `push-force`."""
        sandbox = self.make_sandbox("head-sb")
        repos = BranchFixture(self.base / "head-repo")
        work = repos.work

        for cmd in ("git push --delete origin refs/heads/HEAD", "git push origin :refs/heads/HEAD"):
            with self.subTest(cmd=cmd):
                self.assert_text_refused(cmd, "push-force", cwd=work, allow="delete-merged")
                self.assert_text_refused(cmd, "push-force", cwd=work, allow="merge,delete-merged")
                res = self._run_exec_cmd(sandbox, repos, cmd, allow=["merge", "delete-merged"])
                self.assertNotEqual(res.returncode, 0, f"exec must refuse {cmd}")
                self.assertIn("push-force", res.stderr)


if __name__ == "__main__":
    unittest.main()
