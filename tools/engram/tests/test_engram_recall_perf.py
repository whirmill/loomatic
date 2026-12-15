#!/usr/bin/env python3
"""Hermetic black-box tests for Engram recall performance and parity (#94).

Pins:
1. Git subprocess budget on SessionStart recall (<= 6 calls in an ordinary worktree with origin).
2. Byte-for-byte recall output parity (checkpoint line, notes, order, text, relevance slots).
3. Repository identity across linked worktrees, subdirectories, detached HEAD, unborn branch,
   no/local/network origin, outside Git, bare repository, and bare-linked worktrees, plus
   commit/dirty recording on save and checkpoint.
4. Lazy imports on recall startup/execution (no urllib.request, ssl or tarfile).

Fixture core only: temporary homes, stores and Git repositories, never real user state.
"""
from __future__ import annotations

import json
import os
import shlex
import shutil
import sqlite3
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from typing import Any

from engram_fixture import Memory
from gate_python import system_path
from test_pi_engram_memory import CLI, FIXTURE_CORE

memory = Memory()
FORBIDDEN_RECALL_IMPORTS = frozenset(("urllib.request", "ssl", "tarfile"))
MAX_RECALL_GIT_CALLS = 6


class EngramRecallPerfTests(unittest.TestCase):
    def setUp(self) -> None:
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.base = Path(self.temp.name).resolve()
        self.home = self.base / "home"
        self.home.mkdir()
        self.root = self.base / "memory"
        self.real_git = shutil.which("git", path=system_path())
        self.assertIsNotNone(self.real_git, "git not found on gate_python.system_path()")
        self.fake_install()

    def base_env(self, *, extra_path: Path | None = None, extra: dict[str, str] | None = None) -> dict[str, str]:
        path = system_path(extra_path) if extra_path is not None else system_path()
        env = {
            **os.environ,
            "HOME": str(self.home),
            "PATH": path,
            "PI_ENGRAM_HOME": str(self.root),
            "PI_ENGRAM_SYNC": "manual",
        }
        if extra:
            env.update(extra)
        return env

    def git_run(self, cwd: Path, *args: str) -> subprocess.CompletedProcess[str]:
        env = {
            **self.base_env(),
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
        origin: str | None = None,
        with_origin_refs: bool = False,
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
        env_before = os.environ.get("PI_ENGRAM_HOME")
        os.environ["PI_ENGRAM_HOME"] = str(self.root)
        try:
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
        finally:
            if env_before is None:
                os.environ.pop("PI_ENGRAM_HOME", None)
            else:
                os.environ["PI_ENGRAM_HOME"] = env_before

    def run_cli(
        self,
        *args: str,
        cwd: Path,
        text: str | None = None,
        extra_path: Path | None = None,
        python_flags: tuple[str, ...] = (),
    ) -> subprocess.CompletedProcess[str]:
        return subprocess.run(
            [sys.executable, *python_flags, str(CLI), *args],
            cwd=cwd,
            env=self.base_env(extra_path=extra_path),
            input=text,
            text=True,
            capture_output=True,
            timeout=20,
        )

    def invoke(
        self,
        *args: str,
        cwd: Path,
        text: str | None = None,
        success: bool = True,
        extra_path: Path | None = None,
    ) -> dict[str, Any]:
        result = self.run_cli(*args, cwd=cwd, text=text, extra_path=extra_path)
        self.assertEqual(result.returncode == 0, success, (result.returncode, result.stdout, result.stderr))
        stream = result.stdout if success else result.stderr
        payload = json.loads(stream)
        self.assertIsInstance(payload, dict, payload)
        return payload

    def save_note(
        self,
        cwd: Path,
        *,
        title: str,
        topic: str,
        text: str,
        note_type: str = "decision",
        scope: str = "project",
        evidence: str = "Synthetic test fixture",
    ) -> dict[str, Any]:
        return self.invoke(
            "save",
            "--title",
            title,
            "--topic",
            topic,
            "--evidence",
            evidence,
            "--type",
            note_type,
            "--scope",
            scope,
            "--confirm",
            cwd=cwd,
            text=text,
        )

    def make_recording_git(self, name: str = "git-wrapper") -> tuple[Path, Path]:
        wrapper_dir = self.base / name
        wrapper_dir.mkdir(parents=True, exist_ok=True)
        log_path = self.base / f"{name}.log"
        wrapper = wrapper_dir / "git"
        assert self.real_git is not None
        wrapper.write_text(
            "#!/bin/sh\n"
            f"printf '%s\\n' \"$*\" >> {shlex.quote(str(log_path))}\n"
            f"exec {shlex.quote(self.real_git)} \"$@\"\n",
            encoding="utf-8",
        )
        wrapper.chmod(0o755)
        return wrapper_dir, log_path

    def insert_rows(self, cwd: Path, rows: list[tuple[str, str, str, str, str]], scope: str = "project") -> None:
        """Insert (note_type, title, topic, content, updated_at) rows into an already-created store."""
        status = self.invoke("status", cwd=cwd)
        repo = status["repository"]
        info = memory.store_info(self.root, repo, scope)
        db = sqlite3.connect(info["directory"] / "data/engram.db")
        try:
            db.executemany(
                "INSERT INTO observations(project,scope,type,title,content,topic_key,revision_count,updated_at)"
                " VALUES(?,?,?,?,?,?,1,?)",
                [(info["project"], scope, kind, title, content, topic, stamp) for kind, title, topic, content, stamp in rows],
            )
            db.commit()
        finally:
            db.close()

    # 1. Git subprocess count on SessionStart recall.
    def test_recall_spawns_at_most_six_git_subprocesses(self) -> None:
        repo = self.init_repo(
            "ordinary-worktree",
            files={"pkg/app.py": "print('ok')\n", "README.md": "# fixture\n"},
            origin="https://github.com/example/engram-recall-perf.git",
            with_origin_refs=True,
        )
        self.save_note(
            repo,
            title="Use SQLite read-only path",
            topic="arch/storage",
            text="Recall reads metadata straight from SQLite.",
            note_type="decision",
        )
        self.save_note(
            repo,
            title="Keep recall concise",
            topic="prefs/output",
            text="Prefer single-line summaries.",
            note_type="preference",
            scope="personal",
        )
        self.invoke(
            "checkpoint",
            cwd=repo,
            text="## Goal\nCut recall latency on session start.\n## Progress\nBaseline measured.",
        )

        wrapper_dir, log_path = self.make_recording_git()
        payload = self.invoke("recall", "--source", "startup", cwd=repo, extra_path=wrapper_dir)

        self.assertTrue(payload["enabled"])
        self.assertTrue(payload["checkpoint"])
        self.assertEqual(payload["notes"], 2)
        self.assertTrue(log_path.exists(), "Recording git wrapper was not invoked during recall")
        calls = log_path.read_text(encoding="utf-8").splitlines()
        self.assertGreaterEqual(len(calls), 1, "Expected at least one git invocation to be recorded")
        self.assertLessEqual(
            len(calls),
            MAX_RECALL_GIT_CALLS,
            f"Expected at most {MAX_RECALL_GIT_CALLS} git calls for one recall, got {len(calls)}:\n"
            + "\n".join(f"  {index + 1}. git {cmd}" for index, cmd in enumerate(calls)),
        )

    # 2. Recall output parity (notes, order, text, checkpoint line, relevance slots).
    def test_recall_output_matches_pinned_baseline_across_sources(self) -> None:
        repo = self.init_repo(
            "repo-main",
            files={"pkg/app.py": "print('ok')\n", "README.md": "# fixture\n"},
            origin="https://github.com/example/engram-recall-perf.git",
            with_origin_refs=True,
        )
        self.save_note(
            repo,
            title="Use SQLite read-only path",
            topic="arch/storage",
            text="Recall reads metadata straight from SQLite.\nSecond line stays hidden.",
            note_type="decision",
        )
        self.save_note(
            repo,
            title="Sequential git calls dominate startup",
            topic="git/batching",
            text="Batch rev-parse queries into one call.\nExtra detail line.",
            note_type="discovery",
        )
        self.save_note(
            repo,
            title="Keep recall concise",
            topic="prefs/output",
            text="Prefer single-line summaries.",
            note_type="preference",
            scope="personal",
        )
        self.invoke(
            "checkpoint",
            cwd=repo,
            text=(
                "## Goal\n"
                "Cut recall latency on session start.\n"
                "## Progress\n"
                "Measured sequential git calls.\n"
                "Next step is batching rev-parse."
            ),
        )

        notes_block = (
            "Durable notes, newest first (3 of 3; `agent-memory read <ref>` for full text):\n"
            "- [discovery] Sequential git calls dominate startup (project:2, git/batching): "
            "Batch rev-parse queries into one call.\n"
            "- [decision] Use SQLite read-only path (project:1, arch/storage): "
            "Recall reads metadata straight from SQLite.\n"
            "- [preference] Keep recall concise (personal:1, prefs/output): "
            "Prefer single-line summaries."
        )
        common_fields = {
            "enabled": True,
            "repository": "repo-main",
            "branch": "main",
            "notes": 3,
            "checkpoint": True,
            "sync_warning": None,
            "memory_is_authority": False,
        }

        startup = self.invoke("recall", "--source", "startup", cwd=repo)
        self.assertEqual(
            startup,
            {
                **common_fields,
                "text": (
                    "Last checkpoint for this branch (project:3, fixture-002): "
                    "Cut recall latency on session start.\n"
                    "Full text: `agent-memory read project:3`.\n\n"
                    + notes_block
                ),
            },
        )

        resume = self.invoke("recall", "--source", "resume", cwd=repo)
        self.assertEqual(
            resume,
            {
                **common_fields,
                "text": (
                    "Last checkpoint for this branch (project:3, fixture-002): "
                    "Cut recall latency on session start.\n"
                    "Full text: `agent-memory read project:3`.\n"
                    "Measured sequential git calls.\n"
                    "Next step is batching rev-parse.\n\n"
                    + notes_block
                ),
            },
        )

        compact = self.invoke("recall", "--source", "compact", cwd=repo)
        self.assertEqual(
            compact,
            {
                **common_fields,
                "text": (
                    "Last checkpoint for this branch (project:3, fixture-002)\n"
                    "Full text: `agent-memory read project:3`.\n\n"
                    + notes_block
                ),
            },
        )

    def test_recall_relevance_output_pins_branch_uncommitted_and_untracked_changes(self) -> None:
        repo = self.init_repo(
            "repo-relevance",
            files={"pkg/alpha.py": "a = 1\n", "docs/beta.md": "beta\n", "other.txt": "other\n"},
            origin="https://github.com/example/engram-relevance.git",
            with_origin_refs=True,
        )
        self.git_run(repo, "checkout", "-q", "-b", "feat/perf-check")
        # Committed change relative to origin/main.
        (repo / "pkg/alpha.py").write_text("a = 2\n", encoding="utf-8")
        self.git_run(repo, "commit", "-q", "-am", "update alpha")
        # Seed store with older relevant notes and 60 newer filler notes.
        self.save_note(
            repo,
            title="Anchor note",
            topic="anchor/init",
            text="Initializes the fixture store.",
            note_type="decision",
        )
        rows = [
            ("decision", "Alpha module invariant", "pkg/alpha", "Keep pkg/alpha invariants intact.", "fixture-001"),
            ("discovery", "Beta doc caveat", "area/beta-doc", "Edit `docs/beta.md:3` carefully.", "fixture-002"),
            ("discovery", "Gamma untracked hint", "area/gamma-dir", "See `pkg/gamma.toml` layout.", "fixture-003"),
            ("decision", "Unrelated note", "area/zeta", "Nothing about these files.", "fixture-004"),
            *[
                ("decision", f"Filler {index:02d}", f"filler/item-{index:02d}", f"Filler body {index:02d}.", f"fixture-1{index:02d}")
                for index in range(60)
            ],
        ]
        self.insert_rows(repo, rows)
        self.invoke("checkpoint", cwd=repo, text="## Goal\nVerify relevance slots stay identical.")

        # Case 1: only committed branch change vs origin/main.
        committed_only = self.invoke("recall", "--source", "startup", cwd=repo)
        self.assertTrue(committed_only["enabled"])
        self.assertEqual(committed_only["branch"], "feat/perf-check")
        self.assertTrue(committed_only["checkpoint"])
        self.assertEqual(committed_only["notes"], 65)
        self.assertIn(
            "On this branch's changed files (1 of 1):\n"
            "- [decision] Alpha module invariant (project:2, pkg/alpha): Keep pkg/alpha invariants intact.",
            committed_only["text"],
        )

        # Case 2: add uncommitted tracked change (`docs/beta.md`) -> beta scores higher (cited exact path = 4) than alpha (3).
        (repo / "docs/beta.md").write_text("beta modified\n", encoding="utf-8")
        with_uncommitted = self.invoke("recall", "--source", "startup", cwd=repo)
        self.assertIn(
            "On this branch's changed files (2 of 2):\n"
            "- [discovery] Beta doc caveat (project:3, area/beta-doc): Edit `docs/beta.md:3` carefully.\n"
            "- [decision] Alpha module invariant (project:2, pkg/alpha): Keep pkg/alpha invariants intact.",
            with_uncommitted["text"],
        )
        self.assertNotIn("Unrelated note", with_uncommitted["text"])

        # Case 3: revert tracked edits and switch back to main with only an untracked file (`pkg/gamma.toml`).
        self.git_run(repo, "checkout", "--", "docs/beta.md")
        self.git_run(repo, "checkout", "-q", "main")
        (repo / "pkg/gamma.toml").write_text("k = 1\n", encoding="utf-8")
        untracked_only = self.invoke("recall", "--source", "startup", cwd=repo)
        self.assertEqual(untracked_only["branch"], "main")
        self.assertFalse(untracked_only["checkpoint"])
        self.assertIn(
            "On this branch's changed files (1 of 1):\n"
            "- [discovery] Gamma untracked hint (project:4, area/gamma-dir): See `pkg/gamma.toml` layout.",
            untracked_only["text"],
        )

    # 3. Repository identity across edge cases and commit/dirty recording.
    def test_repository_identity_linked_worktree_and_subdirectory(self) -> None:
        for label, origin in (("with-origin", "https://github.com/example/linked-app.git"), ("no-origin", None)):
            with self.subTest(case=label):
                main_repo = self.init_repo(
                    f"linked-main-{label}",
                    files={"sub/deep/file.txt": "hello\n"},
                    origin=origin,
                    with_origin_refs=origin is not None,
                )
                linked_wt = self.base / f"linked-wt-{label}"
                self.git_run(main_repo, "worktree", "add", "-q", "-b", "wt-branch", str(linked_wt))
                nested_dir = linked_wt / "sub/deep"

                main_status = self.invoke("status", cwd=main_repo)
                wt_status = self.invoke("status", cwd=linked_wt)
                sub_status = self.invoke("status", cwd=nested_dir)

                expected_common = str((main_repo / ".git").resolve())
                expected_origin = "github.com/example/linked-app" if origin else None
                expected_identity = f"origin {expected_origin}" if expected_origin else "local path"

                for entry, expected_wt, expected_branch in (
                    (main_status, str(main_repo), "main"),
                    (wt_status, str(linked_wt), "wt-branch"),
                    (sub_status, str(linked_wt), "wt-branch"),
                ):
                    self.assertTrue(entry["enabled"])
                    self.assertEqual(entry["identity"], expected_identity)
                    info = entry["repository"]
                    self.assertEqual(info["common_dir"], expected_common)
                    self.assertEqual(info["id"], main_status["repository"]["id"])
                    self.assertEqual(info["worktree"], expected_wt)
                    self.assertEqual(info["name"], Path(expected_wt).name)
                    self.assertEqual(info["origin"], expected_origin)
                    self.assertEqual(info["branch"], expected_branch)

                self.save_note(
                    main_repo,
                    title=f"Shared note {label}",
                    topic=f"shared/{label}",
                    text=f"Visible from every worktree ({label}).",
                )
                self.invoke("checkpoint", cwd=linked_wt, text=f"## Goal\nWorktree branch checkpoint {label}.")

                wt_recall = self.invoke("recall", "--source", "startup", cwd=linked_wt)
                sub_recall = self.invoke("recall", "--source", "startup", cwd=nested_dir)
                main_recall = self.invoke("recall", "--source", "startup", cwd=main_repo)

                self.assertEqual(wt_recall, sub_recall)
                self.assertTrue(wt_recall["enabled"])
                self.assertEqual(wt_recall["branch"], "wt-branch")
                self.assertTrue(wt_recall["checkpoint"])
                self.assertEqual(wt_recall["notes"], 1)
                self.assertIn(f"Shared note {label}", wt_recall["text"])
                self.assertIn(f"Worktree branch checkpoint {label}.", wt_recall["text"])

                self.assertEqual(main_recall["branch"], "main")
                self.assertFalse(main_recall["checkpoint"])
                self.assertIn(f"Shared note {label}", main_recall["text"])

                # Opt-out is keyed by common_dir id, so disabling main disables linked worktrees too.
                self.invoke("disable", "--confirm", cwd=main_repo)
                self.assertEqual(self.invoke("recall", "--source", "startup", cwd=linked_wt), {"enabled": False})
                self.invoke("enable", "--confirm", cwd=linked_wt)
                self.assertTrue(self.invoke("recall", "--source", "startup", cwd=main_repo)["enabled"])

    def test_repository_identity_detached_head_and_unborn_branch(self) -> None:
        # Detached HEAD.
        repo = self.init_repo(
            "detached-repo",
            files={"app.py": "x = 1\n"},
            origin="https://github.com/example/detached-app.git",
            with_origin_refs=True,
        )
        head_sha = self.git_run(repo, "rev-parse", "HEAD").stdout.strip()
        self.git_run(repo, "checkout", "-q", "--detach", "HEAD")

        status = self.invoke("status", cwd=repo)
        self.assertTrue(status["enabled"])
        self.assertIsNone(status["repository"]["branch"])
        self.assertEqual(status["repository"]["common_dir"], str((repo / ".git").resolve()))
        self.assertEqual(status["repository"]["worktree"], str(repo))
        self.assertEqual(status["repository"]["origin"], "github.com/example/detached-app")

        self.save_note(repo, title="Detached note", topic="state/detached", text="Saved on detached HEAD.")
        saved = self.invoke("read", "--topic", "state/detached", cwd=repo)["observation"]["content"]
        self.assertIn(f"Commit: {head_sha}\n", saved)
        self.assertIn("Branch: detached\n", saved)
        self.assertIn("Dirty tracked files: False\n", saved)

        cp = self.invoke("checkpoint", cwd=repo, text="## Goal\nDetached checkpoint goal.")
        self.assertEqual(cp["topic"], "sessions/detached")
        cp_content = self.invoke("read", "--topic", "sessions/detached", cwd=repo)["observation"]["content"]
        self.assertIn(f"Commit: {head_sha}\n", cp_content)
        self.assertIn("Branch: detached\n", cp_content)

        recalled = self.invoke("recall", "--source", "startup", cwd=repo)
        self.assertTrue(recalled["enabled"])
        self.assertIsNone(recalled["branch"])
        self.assertTrue(recalled["checkpoint"])
        self.assertEqual(recalled["notes"], 1)
        self.assertIn("Detached checkpoint goal.", recalled["text"])
        self.assertIn("Detached note", recalled["text"])

        # Unborn branch (git init with no commits yet).
        unborn = self.init_repo("unborn-repo", files=None, origin=None, branch="main")
        unborn_status = self.invoke("status", cwd=unborn)
        self.assertTrue(unborn_status["enabled"])
        self.assertEqual(unborn_status["repository"]["branch"], "main")
        self.assertEqual(unborn_status["repository"]["common_dir"], str((unborn / ".git").resolve()))
        self.assertEqual(unborn_status["repository"]["worktree"], str(unborn))
        self.assertIsNone(unborn_status["repository"]["origin"])

        self.save_note(unborn, title="Unborn note", topic="state/unborn", text="Saved before first commit.")
        unborn_saved = self.invoke("read", "--topic", "state/unborn", cwd=unborn)["observation"]["content"]
        self.assertIn("Commit: unborn\n", unborn_saved)
        self.assertIn("Branch: main\n", unborn_saved)
        self.assertIn("Dirty tracked files: False\n", unborn_saved)

        unborn_recall = self.invoke("recall", "--source", "startup", cwd=unborn)
        self.assertTrue(unborn_recall["enabled"])
        self.assertEqual(unborn_recall["branch"], "main")
        self.assertEqual(unborn_recall["notes"], 1)
        self.assertIn("Unborn note", unborn_recall["text"])

    def test_repository_identity_no_origin_local_origin_and_normalized_origin(self) -> None:
        no_origin = self.init_repo("no-origin", files={"a.txt": "1\n"}, origin=None)
        local_origin = self.init_repo("local-origin", files={"b.txt": "2\n"}, origin="/tmp/local-bare.git")
        ssh_origin = self.init_repo("ssh-origin", files={"c.txt": "3\n"}, origin="git@github.com:Example/Shared-App.git")
        https_origin = self.init_repo("https-origin", files={"c.txt": "3\n"}, origin="https://github.com/example/shared-app")

        for repo in (no_origin, local_origin):
            status = self.invoke("status", cwd=repo)
            self.assertIsNone(status["repository"]["origin"])
            self.assertEqual(status["identity"], "local path")

        self.save_note(no_origin, title="No-origin fact", topic="local/no-origin", text="Only in no-origin.")
        self.assertEqual(self.invoke("recall", "--source", "startup", cwd=no_origin)["notes"], 1)
        self.assertEqual(self.invoke("recall", "--source", "startup", cwd=local_origin)["notes"], 0)

        self.save_note(ssh_origin, title="Origin-shared fact", topic="shared/origin", text="Shared via normalized origin.")
        https_recall = self.invoke("recall", "--source", "startup", cwd=https_origin)
        self.assertTrue(https_recall["enabled"])
        self.assertEqual(https_recall["notes"], 1)
        self.assertIn("Origin-shared fact", https_recall["text"])

    def test_outside_git_bare_repository_and_bare_linked_worktree(self) -> None:
        # Outside any Git repository.
        outside = self.base / "not-a-repo"
        outside.mkdir()
        self.assertEqual(self.invoke("recall", "--source", "startup", cwd=outside), {"enabled": False})
        outside_status = self.invoke("status", cwd=outside)
        self.assertFalse(outside_status["enabled"])
        self.assertIsNone(outside_status["repository"])
        self.assertIn(
            "Cannot establish the current Git repository",
            self.invoke(
                "save",
                "--title",
                "x",
                "--topic",
                "x/y",
                "--evidence",
                "x",
                "--confirm",
                cwd=outside,
                text="body",
                success=False,
            )["error"],
        )

        # Bare repository and .git metadata directory: recall is silent, status has repository=None, writes fail.
        seed = self.init_repo("bare-seed", files={"f.txt": "seed\n"})
        bare = self.base / "bare.git"
        self.git_run(self.base, "clone", "--bare", "-q", str(seed), str(bare))

        for non_worktree in (bare, seed / ".git"):
            with self.subTest(cwd=non_worktree.name):
                self.assertEqual(self.invoke("recall", "--source", "startup", cwd=non_worktree), {"enabled": False})
                st = self.invoke("status", cwd=non_worktree)
                self.assertFalse(st["enabled"])
                self.assertIsNone(st["repository"])
                err = self.invoke(
                    "save",
                    "--title",
                    "x",
                    "--topic",
                    "x/y",
                    "--evidence",
                    "x",
                    "--confirm",
                    cwd=non_worktree,
                    text="body",
                    success=False,
                )["error"]
                self.assertIn("Cannot establish the current Git repository", err)

        # Worktrees attached to a bare repository share identity via bare.git as common_dir.
        wt_main = self.base / "bare-wt-main"
        wt_feat = self.base / "bare-wt-feat"
        self.git_run(bare, "worktree", "add", "-q", str(wt_main), "main")
        self.git_run(bare, "worktree", "add", "-q", "-b", "feat/bare-wt", str(wt_feat), "main")

        st_main = self.invoke("status", cwd=wt_main)
        st_feat = self.invoke("status", cwd=wt_feat)
        self.assertTrue(st_main["enabled"] and st_feat["enabled"])
        self.assertEqual(st_main["repository"]["common_dir"], str(bare))
        self.assertEqual(st_feat["repository"]["common_dir"], str(bare))
        self.assertEqual(st_main["repository"]["id"], st_feat["repository"]["id"])
        self.assertEqual(st_main["repository"]["worktree"], str(wt_main))
        self.assertEqual(st_feat["repository"]["worktree"], str(wt_feat))
        self.assertEqual(st_main["repository"]["branch"], "main")
        self.assertEqual(st_feat["repository"]["branch"], "feat/bare-wt")

        self.save_note(wt_main, title="Bare worktree fact", topic="bare/shared", text="Shared across bare worktrees.")
        feat_recall = self.invoke("recall", "--source", "startup", cwd=wt_feat)
        self.assertTrue(feat_recall["enabled"])
        self.assertEqual(feat_recall["branch"], "feat/bare-wt")
        self.assertEqual(feat_recall["notes"], 1)
        self.assertIn("Bare worktree fact", feat_recall["text"])

    def test_save_and_checkpoint_record_commit_and_dirty_tracked_files(self) -> None:
        repo = self.init_repo(
            "dirty-check-repo",
            files={"tracked.txt": "v1\n"},
            origin="https://github.com/example/dirty-check.git",
            with_origin_refs=True,
        )
        first_sha = self.git_run(repo, "rev-parse", "HEAD").stdout.strip()

        # Clean worktree.
        self.save_note(repo, title="Clean state", topic="state/clean", text="Clean worktree save.")
        clean_content = self.invoke("read", "--topic", "state/clean", cwd=repo)["observation"]["content"]
        self.assertIn(f"Commit: {first_sha}\n", clean_content)
        self.assertIn("Branch: main\n", clean_content)
        self.assertIn("Dirty tracked files: False\n", clean_content)

        # Untracked file alone does not mark tracked files dirty.
        (repo / "untracked.txt").write_text("not tracked\n", encoding="utf-8")
        self.save_note(repo, title="Untracked only", topic="state/untracked", text="Untracked file only.")
        untracked_content = self.invoke("read", "--topic", "state/untracked", cwd=repo)["observation"]["content"]
        self.assertIn("Dirty tracked files: False\n", untracked_content)
        (repo / "untracked.txt").unlink()

        # Unstaged modification to a tracked file marks dirty=True.
        (repo / "tracked.txt").write_text("v2-unstaged\n", encoding="utf-8")
        self.save_note(repo, title="Dirty unstaged", topic="state/dirty-unstaged", text="Modified tracked file.")
        unstaged_content = self.invoke("read", "--topic", "state/dirty-unstaged", cwd=repo)["observation"]["content"]
        self.assertIn(f"Commit: {first_sha}\n", unstaged_content)
        self.assertIn("Dirty tracked files: True\n", unstaged_content)

        # Staged modification to a tracked file also marks dirty=True.
        self.git_run(repo, "add", "tracked.txt")
        self.save_note(repo, title="Dirty staged", topic="state/dirty-staged", text="Staged tracked file.")
        staged_content = self.invoke("read", "--topic", "state/dirty-staged", cwd=repo)["observation"]["content"]
        self.assertIn("Dirty tracked files: True\n", staged_content)

        # After committing, dirty returns to False and Commit reflects the new HEAD.
        self.git_run(repo, "commit", "-q", "-m", "v2")
        second_sha = self.git_run(repo, "rev-parse", "HEAD").stdout.strip()
        self.assertNotEqual(second_sha, first_sha)
        self.save_note(repo, title="Committed v2", topic="state/v2", text="Clean after commit.")
        v2_content = self.invoke("read", "--topic", "state/v2", cwd=repo)["observation"]["content"]
        self.assertIn(f"Commit: {second_sha}\n", v2_content)
        self.assertIn("Dirty tracked files: False\n", v2_content)

        # Checkpoint also records the current commit and branch.
        self.invoke("checkpoint", cwd=repo, text="## Goal\nCheckpoint commit metadata check.")
        cp_content = self.invoke("read", "--topic", "sessions/main", cwd=repo)["observation"]["content"]
        self.assertIn(f"Commit: {second_sha}\n", cp_content)
        self.assertIn("Branch: main\n", cp_content)

    # 4. Lazy imports on recall startup and execution.
    def assert_recall_imports_light(self, *, cwd: Path, expect_enabled: bool, label: str) -> dict[str, Any]:
        result = self.run_cli(
            "recall",
            "--source",
            "startup",
            cwd=cwd,
            python_flags=("-X", "importtime"),
        )
        self.assertEqual(result.returncode, 0, (result.stdout, result.stderr))
        payload = json.loads(result.stdout)
        self.assertEqual(payload["enabled"], expect_enabled, payload)

        imported = {
            line.rsplit("|", 1)[1].strip()
            for line in result.stderr.splitlines()
            if line.startswith("import time:") and "|" in line
        }
        self.assertTrue(
            any(name == "engram_app" or name.startswith("engram_app.") for name in imported),
            f"Expected -X importtime output to include engram_app modules; got {len(imported)} modules",
        )
        forbidden = sorted(imported & FORBIDDEN_RECALL_IMPORTS)
        self.assertEqual(
            forbidden,
            [],
            f"Recall ({label}) imported forbidden heavy modules: {forbidden}",
        )
        return payload

    def test_recall_does_not_import_urllib_request_ssl_or_tarfile(self) -> None:
        repo = self.init_repo(
            "import-check-repo",
            files={"pkg/app.py": "ok = True\n"},
            origin="https://github.com/example/import-check.git",
            with_origin_refs=True,
        )
        self.save_note(repo, title="Project note", topic="imports/project", text="Stored in SQLite.")
        self.save_note(repo, title="Personal note", topic="imports/personal", text="Personal SQLite.", scope="personal")
        self.invoke("checkpoint", cwd=repo, text="## Goal\nVerify recall imports stay light.")

        payload = self.assert_recall_imports_light(cwd=repo, expect_enabled=True, label="populated-store")
        self.assertTrue(payload["checkpoint"])
        self.assertEqual(payload["notes"], 2)

    def test_recall_outside_git_does_not_import_urllib_request_ssl_or_tarfile(self) -> None:
        outside = self.base / "import-check-outside"
        outside.mkdir()
        self.assert_recall_imports_light(cwd=outside, expect_enabled=False, label="outside-git")


if __name__ == "__main__":
    unittest.main()
