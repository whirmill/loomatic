#!/usr/bin/env python3
"""Hermetic regression tests for Engram CLI edge cases (#120, part of #101).

Pins:
1. `head_query` (`engram_app/base.py`) requires a fixed separator line between the
   origin/HEAD glob and `--abbrev-ref=loose HEAD`, so an ambiguous `refs/heads/HEAD`
   or `refs/HEAD` never shifts the glob output into the branch name and instead
   falls back to the per-value Git calls.
2. `file_uri()` (`engram_app/store.py`) rejects relative paths with ValueError like
   `Path.as_uri()` does while preserving `Path.as_uri()` parity for absolute paths.
3. `main()` (`engram_memory.py`) looks up `TarError` safely via
   `getattr(tar, "TarError", None)` instead of indexing `tar.TarError` directly.

Fixture core only: temporary homes, stores and Git repositories, never real user state.
"""
from __future__ import annotations

import contextlib
import io
import json
import os
import shutil
import subprocess
import sys
import tarfile
import tempfile
import types
import unittest
from pathlib import Path
from typing import Any
from unittest.mock import patch

from engram_fixture import Memory
from gate_python import system_path
from test_pi_engram_memory import CLI, FIXTURE_CORE

memory = Memory()


class EngramEdgeCasesTests(unittest.TestCase):
    def setUp(self) -> None:
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.base = Path(self.temp.name).resolve()
        self.home = self.base / "home"
        self.home.mkdir()
        self.root = self.base / "memory"
        self.real_git = shutil.which("git", path=system_path())
        self.assertIsNotNone(self.real_git, "git not found on gate_python.system_path()")
        self.env_patch = patch.dict(
            os.environ,
            {
                "HOME": str(self.home),
                "PATH": system_path(),
                "PI_ENGRAM_HOME": str(self.root),
                "PI_ENGRAM_SYNC": "manual",
            },
        )
        self.env_patch.start()
        self.addCleanup(self.env_patch.stop)
        self.fake_install()

    def git_run(self, cwd: Path, *args: str) -> subprocess.CompletedProcess[str]:
        assert self.real_git is not None
        env = {
            **os.environ,
            "GIT_CONFIG_GLOBAL": os.devnull,
            "GIT_CONFIG_NOSYSTEM": "1",
            "GIT_AUTHOR_NAME": "fixture",
            "GIT_AUTHOR_EMAIL": "fixture@example.invalid",
            "GIT_COMMITTER_NAME": "fixture",
            "GIT_COMMITTER_EMAIL": "fixture@example.invalid",
        }
        return subprocess.run(
            [self.real_git, "-C", str(cwd), *args],
            env=env,
            check=True,
            capture_output=True,
            text=True,
            timeout=20,
        )

    def init_repo(
        self,
        name: str,
        *,
        files: dict[str, str] | None = None,
        origin: str | None = "https://github.com/example/engram-edge-cases.git",
        with_origin_refs: bool = True,
        branch: str = "main",
    ) -> Path:
        repo = self.base / name
        repo.mkdir(parents=True, exist_ok=True)
        self.git_run(repo, "init", "-q")
        self.git_run(repo, "symbolic-ref", "HEAD", f"refs/heads/{branch}")
        if origin is not None:
            self.git_run(repo, "remote", "add", "origin", origin)
        if files:
            for rel, body in files.items():
                target = repo / rel
                target.parent.mkdir(parents=True, exist_ok=True)
                target.write_text(body, encoding="utf-8")
            self.git_run(repo, "add", "-A")
            self.git_run(repo, "commit", "-q", "-m", "initial")
            if with_origin_refs:
                self.git_run(repo, "update-ref", f"refs/remotes/origin/{branch}", "HEAD")
                self.git_run(repo, "symbolic-ref", "refs/remotes/origin/HEAD", f"refs/remotes/origin/{branch}")
        return repo

    def fake_install(self) -> None:
        memory.check_root(self.root)
        memory.initialize(self.root)
        directory = memory.runtime_dir(self.root)
        directory.mkdir(parents=True)
        data = (f"#!{sys.executable}\n" + FIXTURE_CORE).encode()
        (directory / "engram").write_bytes(data)
        (directory / "engram").chmod(0o700)
        name, sha = memory.archive_spec()
        memory.atomic_json(
            directory / "receipt.json",
            {
                "version": memory.VERSION,
                "platform": name,
                "archive_sha256": sha,
                "binary_sha256": memory.digest(data),
            },
        )

    def invoke(
        self,
        *args: str,
        cwd: Path,
        text: str | None = None,
        success: bool = True,
    ) -> dict[str, Any]:
        result = subprocess.run(
            [sys.executable, str(CLI), *args],
            cwd=cwd,
            env=os.environ.copy(),
            input=text,
            text=True,
            capture_output=True,
            timeout=20,
        )
        self.assertEqual(result.returncode == 0, success, (result.returncode, result.stdout, result.stderr))
        stream = result.stdout if success else result.stderr
        payload = json.loads(stream)
        self.assertIsInstance(payload, dict, payload)
        return payload

    def run_main_with_error(
        self,
        error: Exception,
        *,
        tar_entry: Any,
        absent: bool = False,
    ) -> tuple[int | None, str, BaseException | None]:
        """Run `engram_memory.main()` with `execute` raising `error` and controlled `sys.modules['tarfile']`."""
        old_umask = os.umask(0o077)
        os.umask(old_umask)
        stdout = io.StringIO()
        stderr = io.StringIO()
        exit_code: int | None = None
        raised: BaseException | None = None
        try:
            with (
                patch.object(sys, "argv", ["engram_memory.py", "status"]),
                memory.patched("execute", side_effect=error),
                patch.dict(sys.modules),
                contextlib.redirect_stdout(stdout),
                contextlib.redirect_stderr(stderr),
            ):
                if absent:
                    sys.modules.pop("tarfile", None)
                else:
                    sys.modules["tarfile"] = tar_entry
                try:
                    exit_code = memory.main()
                except BaseException as exc:  # noqa: BLE001 - intentional inspection for kill-check
                    raised = exc
                if absent:
                    self.assertNotIn("tarfile", sys.modules, "main() must not import tarfile during error handling")
        finally:
            os.umask(old_umask)
        return exit_code, stderr.getvalue(), raised

    # 1. Ambiguous refs/heads/HEAD and refs/HEAD in head_query().
    def test_ambiguous_refs_heads_head_falls_back_and_preserves_branch(self) -> None:
        repo = self.init_repo("ambig-refs-heads-head", files={"app.py": "v = 1\n"})
        first_sha = self.git_run(repo, "rev-parse", "HEAD").stdout.strip()
        self.git_run(repo, "checkout", "-q", "-b", "feat/ambig-head")
        (repo / "app.py").write_text("v = 2\n", encoding="utf-8")
        self.git_run(repo, "commit", "-q", "-am", "second")
        head_sha = self.git_run(repo, "rev-parse", "HEAD").stdout.strip()

        # Plumbing-created branch named HEAD makes `HEAD` ambiguous for rev-parse --abbrev-ref.
        self.git_run(repo, "update-ref", "refs/heads/HEAD", first_sha)

        for label, setup in (
            ("symbolic-origin-head", lambda: None),
            (
                "direct-origin-head",
                lambda: (
                    self.git_run(repo, "symbolic-ref", "-d", "refs/remotes/origin/HEAD"),
                    self.git_run(repo, "update-ref", "refs/remotes/origin/HEAD", first_sha),
                ),
            ),
        ):
            setup()
            self.assertIsNone(
                memory.head_query(repo),
                f"head_query must return None (fall back) when refs/heads/HEAD makes HEAD ambiguous ({label})",
            )
            for recall_flag in (False, True):
                info = memory.repository(repo, recall=recall_flag)
                self.assertEqual(info["branch"], "feat/ambig-head", (label, recall_flag))
                self.assertEqual(info["commit"], head_sha, (label, recall_flag))
                self.assertEqual(info["common_dir"], str((repo / ".git").resolve()), (label, recall_flag))
                self.assertEqual(info["worktree"], str(repo), (label, recall_flag))
                self.assertEqual(info["origin"], "github.com/example/engram-edge-cases", (label, recall_flag))

            status = self.invoke("status", cwd=repo)
            self.assertTrue(status["enabled"], label)
            self.assertEqual(status["repository"]["branch"], "feat/ambig-head", label)

            recalled = self.invoke("recall", "--source", "startup", cwd=repo)
            self.assertTrue(recalled["enabled"], label)
            self.assertEqual(recalled["branch"], "feat/ambig-head", label)

        # Restore symbolic origin/HEAD and verify checkpoint targets the real branch.
        self.git_run(repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
        cp = self.invoke("checkpoint", cwd=repo, text="## Goal\nAmbiguous HEAD branch checkpoint.")
        self.assertEqual(cp["topic"], "sessions/feat/ambig-head")
        cp_body = self.invoke("read", "--topic", "sessions/feat/ambig-head", cwd=repo)["observation"]["content"]
        self.assertIn(f"Commit: {head_sha}\n", cp_body)
        self.assertIn("Branch: feat/ambig-head\n", cp_body)
        after_cp = self.invoke("recall", "--source", "startup", cwd=repo)
        self.assertTrue(after_cp["checkpoint"])
        self.assertIn("Ambiguous HEAD branch checkpoint.", after_cp["text"])

        # Removing the ambiguous ref restores the fast single-call head_query path.
        self.git_run(repo, "update-ref", "-d", "refs/heads/HEAD")
        self.assertEqual(
            memory.head_query(repo),
            (
                str((repo / ".git").resolve()),
                str(repo),
                head_sha,
                "refs/remotes/origin/main",
                "feat/ambig-head",
            ),
        )

    def test_ambiguous_refs_head_falls_back_and_preserves_branch(self) -> None:
        repo = self.init_repo("ambig-refs-head", files={"app.py": "v = 1\n"})
        head_sha = self.git_run(repo, "rev-parse", "HEAD").stdout.strip()
        self.git_run(repo, "update-ref", "refs/HEAD", head_sha)

        self.assertIsNone(
            memory.head_query(repo),
            "head_query must return None (fall back) when refs/HEAD makes HEAD ambiguous",
        )
        for recall_flag in (False, True):
            info = memory.repository(repo, recall=recall_flag)
            self.assertEqual(info["branch"], "main")
            self.assertEqual(info["commit"], head_sha)

        status = self.invoke("status", cwd=repo)
        self.assertTrue(status["enabled"])
        self.assertEqual(status["repository"]["branch"], "main")

        recalled = self.invoke("recall", "--source", "startup", cwd=repo)
        self.assertTrue(recalled["enabled"])
        self.assertEqual(recalled["branch"], "main")

    def test_ambiguous_head_on_detached_head_reports_none_branch(self) -> None:
        for ref_name in ("refs/heads/HEAD", "refs/HEAD"):
            slug = ref_name.replace("/", "-")
            repo = self.init_repo(f"ambig-detached-{slug}", files={"app.py": "v = 1\n"})
            head_sha = self.git_run(repo, "rev-parse", "HEAD").stdout.strip()
            self.git_run(repo, "checkout", "-q", "--detach", head_sha)
            self.git_run(repo, "update-ref", ref_name, head_sha)

            self.assertIsNone(
                memory.head_query(repo),
                f"head_query must return None on detached HEAD when {ref_name} exists",
            )
            self.assertIsNone(memory.repository(repo)["branch"], ref_name)
            self.assertIsNone(memory.repository(repo, recall=True)["branch"], ref_name)

            status = self.invoke("status", cwd=repo)
            self.assertTrue(status["enabled"], ref_name)
            self.assertIsNone(status["repository"]["branch"], ref_name)

            recalled = self.invoke("recall", "--source", "startup", cwd=repo)
            self.assertTrue(recalled["enabled"], ref_name)
            self.assertIsNone(recalled["branch"], ref_name)

            cp = self.invoke("checkpoint", cwd=repo, text=f"## Goal\nDetached {ref_name} checkpoint.")
            self.assertEqual(cp["topic"], "sessions/detached", ref_name)

    def test_head_query_requires_fixed_separator_and_handles_true_branch(self) -> None:
        common = "/tmp/fixture-repo/.git"
        worktree = "/tmp/fixture-repo"
        sha = "a" * 40
        malformed_outputs = (
            ("unseparated-4-lines-branch", f"{common}\n{worktree}\n{sha}\nmain"),
            ("unseparated-4-lines-glob-shifted", f"{common}\n{worktree}\n{sha}\nrefs/remotes/origin/main"),
            ("unseparated-5-lines-legacy", f"{common}\n{worktree}\n{sha}\nrefs/remotes/origin/main\nmain"),
            ("bad-separator-5-lines", f"{common}\n{worktree}\n{sha}\nnot-a-separator\nmain"),
            ("bad-separator-6-lines", f"{common}\n{worktree}\n{sha}\nrefs/remotes/origin/main\nnot-a-separator\nmain"),
        )
        for label, raw_output in malformed_outputs:
            with memory.patched("git", return_value=raw_output):
                self.assertIsNone(
                    memory.head_query(self.base),
                    f"head_query must reject {label!r} without the required fixed separator",
                )

        # A branch literally named "true" must not collide with an --is-inside-work-tree separator.
        repo = self.init_repo("branch-named-true", files={"a.txt": "1\n"})
        head_sha = self.git_run(repo, "rev-parse", "HEAD").stdout.strip()
        self.git_run(repo, "checkout", "-q", "-b", "true")

        self.assertEqual(
            memory.head_query(repo),
            (str((repo / ".git").resolve()), str(repo), head_sha, "refs/remotes/origin/main", "true"),
        )
        self.git_run(repo, "symbolic-ref", "-d", "refs/remotes/origin/HEAD")
        self.assertEqual(
            memory.head_query(repo),
            (str((repo / ".git").resolve()), str(repo), head_sha, None, "true"),
        )

        # With both branch "true", origin/HEAD, and ambiguous refs/heads/HEAD, fallback still reports "true".
        self.git_run(repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
        self.git_run(repo, "update-ref", "refs/heads/HEAD", head_sha)
        self.assertIsNone(memory.head_query(repo))
        self.assertEqual(memory.repository(repo)["branch"], "true")

    # 2. file_uri() rejects relative paths like Path.as_uri().
    def test_file_uri_rejects_relative_paths_like_path_as_uri(self) -> None:
        for raw in ("engram.db", "data/engram.db", ".", "./engram.db", "../engram.db", ""):
            rel = Path(raw)
            with self.assertRaises(ValueError, msg=f"Path({raw!r}).as_uri() baseline"):
                rel.as_uri()
            with self.assertRaises(ValueError, msg=f"file_uri({raw!r}) must reject relative path"):
                memory.file_uri(rel)

        for raw in (
            "/tmp/engram.db",
            "/tmp/dir with space/q?x#y%20/engram.db",
            "/tmp/café/engram.db",
            "/",
        ):
            abs_path = Path(raw)
            self.assertEqual(memory.file_uri(abs_path), abs_path.as_uri(), raw)

    # 3. main() looks up TarError with getattr(tar, "TarError", None).
    def test_main_handles_tarfile_module_without_tar_error_attribute(self) -> None:
        stub_missing = types.ModuleType("tarfile")
        stub_none = types.ModuleType("tarfile")
        stub_none.TarError = None  # type: ignore[attr-defined]

        for label, stub in (("missing-attr", stub_missing), ("none-attr", stub_none)):
            code, err_text, raised = self.run_main_with_error(
                ValueError("explicit validation error"),
                tar_entry=stub,
            )
            self.assertIsNone(raised, f"main() must not crash on stub tarfile ({label}): {raised!r}")
            self.assertEqual(code, 1, label)
            self.assertEqual(json.loads(err_text), {"error": "explicit validation error"}, label)

            code, err_text, raised = self.run_main_with_error(
                OSError("sensitive-disk-path"),
                tar_entry=stub,
            )
            self.assertIsNone(raised, f"main() must not crash on stub tarfile ({label}): {raised!r}")
            self.assertEqual(code, 1, label)
            payload = json.loads(err_text)
            self.assertIn("Operation failed; details suppressed.", payload["error"], label)
            self.assertNotIn("sensitive-disk-path", payload["error"], label)

            code, _err_text, raised = self.run_main_with_error(
                RuntimeError("unexpected-boom"),
                tar_entry=stub,
            )
            self.assertIsNone(code, label)
            self.assertIsInstance(
                raised,
                RuntimeError,
                f"main() ({label}) must re-raise original RuntimeError instead of {raised!r}",
            )
            self.assertEqual(str(raised), "unexpected-boom", label)

        # Real tarfile.TarError is still caught with details suppressed.
        code, err_text, raised = self.run_main_with_error(
            tarfile.ReadError("sensitive-archive-payload"),
            tar_entry=tarfile,
        )
        self.assertIsNone(raised)
        self.assertEqual(code, 1)
        payload = json.loads(err_text)
        self.assertIn("Operation failed; details suppressed.", payload["error"])
        self.assertNotIn("sensitive-archive-payload", payload["error"])

        # Negative cache entry (None) and absent entry both work without importing tarfile.
        for label, kwargs in (
            ("tarfile-none", {"tar_entry": None, "absent": False}),
            ("tarfile-absent", {"tar_entry": None, "absent": True}),
        ):
            code, err_text, raised = self.run_main_with_error(ValueError("bad arg"), **kwargs)
            self.assertIsNone(raised, label)
            self.assertEqual(code, 1, label)
            self.assertEqual(json.loads(err_text), {"error": "bad arg"}, label)

            code, _err_text, raised = self.run_main_with_error(RuntimeError("boom"), **kwargs)
            self.assertIsNone(code, label)
            self.assertIsInstance(raised, RuntimeError, label)


if __name__ == "__main__":
    unittest.main()
