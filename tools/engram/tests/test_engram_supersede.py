#!/usr/bin/env python3
"""Hermetic black-box tests for `agent-memory save --supersede-ref/--supersede-hash` (#83).

Fixture cores only: temporary memory homes and temporary Git repositories, no network,
model or user state.
"""
from __future__ import annotations

import json
import os
import shutil
import sqlite3
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from typing import Any
from unittest.mock import patch

from engram_fixture import Memory
from test_engram_sync import ORIGIN, SYNC_CORE
from test_pi_engram_memory import CLI, FIXTURE_CORE

memory = Memory()


class SaveSupersedeTests(unittest.TestCase):
    def setUp(self) -> None:
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.base = Path(self.temp.name).resolve()
        self.root = self.base / "memory"
        self.repo = self.base / "repo"
        self.other_repo = self.base / "other-repo"
        for repo in (self.repo, self.other_repo):
            repo.mkdir()
            subprocess.run(["git", "init", "-q", str(repo)], check=True, capture_output=True)
            subprocess.run(["git", "-C", str(repo), "symbolic-ref", "HEAD", "refs/heads/main"],
                           check=True, capture_output=True)
        self.environment = patch.dict(os.environ, {"PI_ENGRAM_HOME": str(self.root)})
        self.environment.start()
        self.addCleanup(self.environment.stop)
        self.fake_install()
        self.invoke("enable", "--confirm")
        self.invoke("enable", "--confirm", cwd=self.other_repo)

    def fake_install(self) -> None:
        memory.check_root(self.root)
        memory.initialize(self.root)
        directory = memory.runtime_dir(self.root)
        directory.mkdir(parents=True)
        data = (f"#!{sys.executable}\n" + FIXTURE_CORE).encode()
        (directory / "engram").write_bytes(data)
        (directory / "engram").chmod(0o700)
        name, sha = memory.archive_spec()
        memory.atomic_json(directory / "receipt.json", {"version": memory.VERSION, "platform": name,
                           "archive_sha256": sha, "binary_sha256": memory.digest(data)})

    def invoke(self, *args: str, cwd: Path | None = None, text: str | None = None,
               success: bool = True) -> dict[str, Any]:
        result = subprocess.run([sys.executable, str(CLI), *args], cwd=cwd or self.repo,
                                env=os.environ.copy(), input=text, text=True, capture_output=True, timeout=20)
        self.assertEqual(result.returncode == 0, success, (result.stdout, result.stderr))
        stream = result.stdout if success else result.stderr
        try:
            payload = json.loads(stream)
        except json.JSONDecodeError as exc:
            self.fail(f"Expected JSON on {'stdout' if success else 'stderr'} (rc={result.returncode}): "
                      f"stdout={result.stdout!r}, stderr={result.stderr!r} ({exc})")
        self.assertIsInstance(payload, dict, payload)
        if not success:
            self.assertIsInstance(payload.get("error"), str, payload)
            self.assertTrue(payload["error"].strip(), payload)
        return payload

    def save(self, title: str, topic: str, text: str = "synthetic durable note", *, scope: str = "project",
             note_type: str = "decision", confirm: bool = True, success: bool = True,
             replace_refs: list[str] | None = None, if_hashes: list[str] | None = None,
             supersede_refs: list[str] | None = None, supersede_hashes: list[str] | None = None,
             cwd: Path | None = None) -> dict[str, Any]:
        args = ["save", "--title", title, "--topic", topic, "--evidence", "Synthetic test case",
                "--type", note_type, "--scope", scope]
        if confirm:
            args.append("--confirm")
        for ref in replace_refs or ():
            args += ["--replace-ref", ref]
        for digest in if_hashes or ():
            args += ["--if-hash", digest]
        for ref in supersede_refs or ():
            args += ["--supersede-ref", ref]
        for digest in supersede_hashes or ():
            args += ["--supersede-hash", digest]
        return self.invoke(*args, cwd=cwd, text=text, success=success)

    def store_info(self, scope: str = "project", cwd: Path | None = None) -> dict[str, Any]:
        return memory.store_info(self.root, memory.repository(cwd or self.repo), scope)

    def snapshot(self, scope: str = "project", cwd: Path | None = None) -> list[tuple[Any, ...]] | None:
        db_path = self.store_info(scope, cwd=cwd)["directory"] / "data/engram.db"
        if not db_path.exists():
            return None
        db = sqlite3.connect(db_path)
        try:
            return db.execute(
                "SELECT id, project, scope, type, title, content, topic_key, revision_count, updated_at, deleted_at "
                "FROM observations ORDER BY id"
            ).fetchall()
        finally:
            db.close()

    def store_state(self, cwd: Path | None = None) -> tuple[Any, Any]:
        return (self.snapshot("project", cwd=cwd), self.snapshot("personal", cwd=cwd))

    def assert_superseded_refs(self, result: dict[str, Any], expected: list[str]) -> None:
        self.assertIn("superseded", result, result)
        superseded = result["superseded"]
        self.assertIsInstance(superseded, list, result)
        self.assertTrue(all(isinstance(ref, str) for ref in superseded), superseded)
        self.assertEqual(len(superseded), len(expected), superseded)
        self.assertEqual(set(superseded), set(expected), superseded)

    def assert_hard_deleted(self, ref: str, *, topic: str | None = None, cwd: Path | None = None) -> None:
        scope, raw_id = ref.split(":", 1)
        self.invoke("read", ref, cwd=cwd, success=False)
        if topic is not None:
            self.invoke("read", "--topic", topic, "--scope", scope, cwd=cwd, success=False)
        rows = self.snapshot(scope, cwd=cwd)
        self.assertIsNotNone(rows)
        assert rows is not None
        self.assertNotIn(int(raw_id), [row[0] for row in rows], (ref, rows))

    def test_cross_topic_supersede_on_new_topic_type_freedom_and_related_exclusion(self) -> None:
        self.save("Shell prompt layout", "zsh/old", "old prompt body", note_type="discovery")
        sibling = self.save("Shell alias rules", "zsh/sibling", "sibling body", note_type="decision")
        old_read = self.invoke("read", "--topic", "zsh/old")

        # Different type (decision superseding discovery), same area & identical title so `related`
        # would include `zsh/old` if superseded refs were not excluded.
        saved = self.save("Shell prompt layout", "zsh/new", "new consolidated prompt body",
                          note_type="decision",
                          supersede_refs=[old_read["ref"]], supersede_hashes=[old_read["hash"]])

        self.assertEqual(saved["scope"], "project")
        self.assertTrue(saved["ref"].startswith("project:"), saved)
        self.assertNotEqual(saved["ref"], old_read["ref"])
        self.assert_superseded_refs(saved, [old_read["ref"]])

        by_ref = self.invoke("read", saved["ref"])
        self.assertEqual(by_ref["observation"]["topic_key"], "zsh/new")
        self.assertEqual(by_ref["observation"]["type"], "decision")
        self.assertEqual(by_ref["observation"]["title"], "Shell prompt layout")
        self.assertIn("new consolidated prompt body", by_ref["observation"]["content"])
        self.assertEqual(self.invoke("read", "--topic", "zsh/new")["ref"], saved["ref"])

        self.assert_hard_deleted(old_read["ref"], topic="zsh/old")

        related_refs = [item["ref"] for item in saved["related"]]
        self.assertNotIn(old_read["ref"], related_refs, saved["related"])
        self.assertIn(sibling["ref"], related_refs, saved["related"])
        self.assertEqual(self.invoke("read", sibling["ref"])["observation"]["topic_key"], "zsh/sibling")

    def test_multiple_supersede_pairs_into_new_topic(self) -> None:
        self.save("Old config", "area/old-one", "body one", note_type="config")
        self.save("Old pattern", "other/old-two", "body two", note_type="pattern")
        r1 = self.invoke("read", "--topic", "area/old-one")
        r2 = self.invoke("read", "--topic", "other/old-two")

        saved = self.save("Unified architecture", "arch/unified", "combined body", note_type="decision",
                          supersede_refs=[r1["ref"], r2["ref"]],
                          supersede_hashes=[r1["hash"], r2["hash"]])

        self.assert_superseded_refs(saved, [r1["ref"], r2["ref"]])
        new_read = self.invoke("read", "--topic", "arch/unified")
        self.assertEqual(new_read["ref"], saved["ref"])
        self.assertIn("combined body", new_read["observation"]["content"])
        self.assert_hard_deleted(r1["ref"], topic="area/old-one")
        self.assert_hard_deleted(r2["ref"], topic="other/old-two")

    def test_merge_combines_replace_ref_and_multiple_supersede_refs(self) -> None:
        self.save("Core orchestration", "orch/keep", "initial core body", note_type="decision")
        self.save("Orchestration amendment", "orch/part1", "part one body", note_type="discovery")
        self.save("Routing addendum", "routing/part2", "part two body", note_type="pattern")
        sibling = self.save("Orchestration timeout", "orch/sibling", "untouched sibling", note_type="decision")

        keep = self.invoke("read", "--topic", "orch/keep")
        p1 = self.invoke("read", "--topic", "orch/part1")
        p2 = self.invoke("read", "--topic", "routing/part2")

        merged = self.save("Core orchestration", "orch/keep", "merged body covering keep + part1 + part2",
                           note_type="decision",
                           replace_refs=[keep["ref"]], if_hashes=[keep["hash"]],
                           supersede_refs=[p1["ref"], p2["ref"]],
                           supersede_hashes=[p1["hash"], p2["hash"]])

        self.assertNotEqual(merged["ref"], keep["ref"])
        self.assertEqual(merged["replaced"], [keep["ref"]])
        self.assert_superseded_refs(merged, [p1["ref"], p2["ref"]])

        current = self.invoke("read", "--topic", "orch/keep")
        self.assertEqual(current["ref"], merged["ref"])
        self.assertIn("merged body covering keep + part1 + part2", current["observation"]["content"])

        self.assert_hard_deleted(keep["ref"])
        self.assert_hard_deleted(p1["ref"], topic="orch/part1")
        self.assert_hard_deleted(p2["ref"], topic="routing/part2")

        related_refs = [item["ref"] for item in merged["related"]]
        for gone in (keep["ref"], p1["ref"], p2["ref"], merged["ref"]):
            self.assertNotIn(gone, related_refs, merged["related"])
        self.assertIn(sibling["ref"], related_refs, merged["related"])

    def test_cross_scope_project_to_personal_promotion_and_merge(self) -> None:
        # Promote project note to a new personal topic.
        self.save("General coding habit", "proj/habit", "project-scoped habit", scope="project", note_type="pattern")
        proj = self.invoke("read", "--topic", "proj/habit", "--scope", "project")

        promoted = self.save("General coding habit", "prefs/habit", "curated personal habit",
                             scope="personal", note_type="preference",
                             supersede_refs=[proj["ref"]], supersede_hashes=[proj["hash"]])

        self.assertEqual(promoted["scope"], "personal")
        self.assertTrue(promoted["ref"].startswith("personal:"), promoted)
        self.assert_superseded_refs(promoted, [proj["ref"]])
        pers_read = self.invoke("read", "--topic", "prefs/habit", "--scope", "personal")
        self.assertEqual(pers_read["ref"], promoted["ref"])
        self.assertIn("curated personal habit", pers_read["observation"]["content"])
        self.assertNotIn("Repository:", pers_read["observation"]["content"])
        self.assertNotIn("Branch:", pers_read["observation"]["content"])
        self.assert_hard_deleted(proj["ref"], topic="proj/habit")

        # Promote project note while keeping the same topic key in personal scope.
        self.save("Use uv for Python", "tools/uv", "project uv note", scope="project", note_type="config")
        proj_uv = self.invoke("read", "--topic", "tools/uv", "--scope", "project")
        promoted_same_topic = self.save("Use uv for Python", "tools/uv", "personal uv note",
                                        scope="personal", note_type="preference",
                                        supersede_refs=[proj_uv["ref"]], supersede_hashes=[proj_uv["hash"]])
        self.assert_superseded_refs(promoted_same_topic, [proj_uv["ref"]])
        self.assertEqual(self.invoke("read", "--topic", "tools/uv", "--scope", "personal")["ref"],
                         promoted_same_topic["ref"])
        self.assert_hard_deleted(proj_uv["ref"], topic="tools/uv")

        # Personal save combining --replace-ref (personal) with --supersede-ref (personal + project).
        self.save("Extra personal habit", "prefs/extra", "extra personal", scope="personal", note_type="preference")
        self.save("Extra project habit", "proj/extra", "extra project", scope="project", note_type="discovery")
        keep_p = self.invoke("read", "--topic", "prefs/habit", "--scope", "personal")
        extra_p = self.invoke("read", "--topic", "prefs/extra", "--scope", "personal")
        extra_proj = self.invoke("read", "--topic", "proj/extra", "--scope", "project")

        merged = self.save("General coding habit", "prefs/habit", "all habits merged",
                           scope="personal", note_type="preference",
                           replace_refs=[keep_p["ref"]], if_hashes=[keep_p["hash"]],
                           supersede_refs=[extra_p["ref"], extra_proj["ref"]],
                           supersede_hashes=[extra_p["hash"], extra_proj["hash"]])

        self.assertEqual(merged["replaced"], [keep_p["ref"]])
        self.assert_superseded_refs(merged, [extra_p["ref"], extra_proj["ref"]])
        self.assert_hard_deleted(keep_p["ref"])
        self.assert_hard_deleted(extra_p["ref"], topic="prefs/extra")
        self.assert_hard_deleted(extra_proj["ref"], topic="proj/extra")
        related_refs = [item["ref"] for item in merged["related"]]
        self.assertNotIn(extra_p["ref"], related_refs)
        self.assertNotIn(keep_p["ref"], related_refs)

    def test_refuse_personal_ref_from_project_save(self) -> None:
        self.save("Global preference", "prefs/global", "applies to every repo", scope="personal",
                  note_type="preference")
        self.save("Existing project note", "proj/keep", "project note", scope="project")
        pers = self.invoke("read", "--topic", "prefs/global", "--scope", "personal")
        before = self.store_state()

        self.save("Narrowed note", "proj/narrow", "trying to absorb personal into project",
                  scope="project", supersede_refs=[pers["ref"]], supersede_hashes=[pers["hash"]],
                  success=False)

        self.assertEqual(self.store_state(), before)
        self.assertEqual(self.invoke("read", pers["ref"])["hash"], pers["hash"])
        self.invoke("read", "--topic", "proj/narrow", success=False)

    def test_refuse_mismatched_pairs_wrong_order_and_duplicate_refs(self) -> None:
        self.save("First note", "a/one", "body one")
        self.save("Second note", "a/two", "body two")
        r1 = self.invoke("read", "--topic", "a/one")
        r2 = self.invoke("read", "--topic", "a/two")
        before = self.store_state()

        cases = (
            ("missing hash", [r1["ref"]], []),
            ("orphan hash", [], [r1["hash"]]),
            ("fewer hashes than refs", [r1["ref"], r2["ref"]], [r1["hash"]]),
            ("more hashes than refs", [r1["ref"]], [r1["hash"], r2["hash"]]),
            ("swapped hash order", [r1["ref"], r2["ref"]], [r2["hash"], r1["hash"]]),
            ("duplicate ref", [r1["ref"], r1["ref"]], [r1["hash"], r1["hash"]]),
        )
        for label, refs, hashes in cases:
            self.save("Should fail", "a/new", "body",
                      supersede_refs=refs, supersede_hashes=hashes, success=False)
            self.assertEqual(self.store_state(), before, label)

    def test_refuse_stale_wrong_unknown_and_soft_deleted_refs_atomically(self) -> None:
        self.save("Note one v1", "a/one", "one v1")
        self.save("Note two", "a/two", "two body")
        self.save("Soft deleted note", "a/soft", "soft body")
        r1_v1 = self.invoke("read", "--topic", "a/one")
        r2 = self.invoke("read", "--topic", "a/two")
        soft = self.invoke("read", "--topic", "a/soft")

        # Replace a/one so r1_v1 becomes stale and a new ref/hash is active.
        self.save("Note one v2", "a/one", "one v2", replace_refs=[r1_v1["ref"]], if_hashes=[r1_v1["hash"]])
        r1_v2 = self.invoke("read", "--topic", "a/one")

        # Soft-delete a/soft directly in SQLite.
        db = sqlite3.connect(self.store_info("project")["directory"] / "data/engram.db")
        try:
            db.execute("UPDATE observations SET deleted_at = '2026-01-01 00:00:00' WHERE topic_key = 'a/soft'")
            db.commit()
        finally:
            db.close()

        self.save("Personal seed", "prefs/seed", "personal seed", scope="personal", note_type="preference")
        pers_seed = self.invoke("read", "--topic", "prefs/seed", "--scope", "personal")

        before = self.store_state()
        cases = (
            ("wrong hash", "project", [r2["ref"]], ["0" * 64]),
            ("stale pre-replacement ref", "project", [r1_v1["ref"]], [r1_v1["hash"]]),
            ("current ref with old hash", "project", [r1_v2["ref"]], [r1_v1["hash"]]),
            ("unknown ref", "project", ["project:999"], ["0" * 64]),
            ("soft-deleted ref", "project", [soft["ref"]], [soft["hash"]]),
            ("valid first pair + bad second hash", "project",
             [r2["ref"], r1_v2["ref"]], [r2["hash"], "0" * 64]),
            ("valid first pair + unknown second ref", "project",
             [r2["ref"], "project:999"], [r2["hash"], "0" * 64]),
            ("cross-scope valid project + bad personal hash", "personal",
             [r2["ref"], pers_seed["ref"]], [r2["hash"], "0" * 64]),
            ("cross-scope valid personal + bad project hash", "personal",
             [pers_seed["ref"], r2["ref"]], [pers_seed["hash"], "0" * 64]),
            ("cross-scope valid project + unknown personal", "personal",
             [r2["ref"], "personal:999"], [r2["hash"], "0" * 64]),
        )
        for label, scope, refs, hashes in cases:
            self.save("Atomic failure", "a/never-created", "must not persist", scope=scope,
                      supersede_refs=refs, supersede_hashes=hashes, success=False)
            self.assertEqual(self.store_state(), before, label)

    def test_refuse_malformed_refs(self) -> None:
        self.save("Seed note", "a/seed", "seed body")
        before = self.store_state()
        for bad_ref in ("invalid", "project:0", "project:-1", "other:1", "../personal:1", "project:abc", ""):
            self.save("Bad ref save", "a/new", "body",
                      supersede_refs=[bad_ref], supersede_hashes=["0" * 64], success=False)
            self.assertEqual(self.store_state(), before, bad_ref)

    def test_refuse_same_topic_and_replace_ref_overlap(self) -> None:
        self.save("Target topic", "a/target", "target body")
        self.save("Other topic", "a/other", "other body")
        self.save("Personal target", "prefs/target", "personal body", scope="personal", note_type="preference")
        target = self.invoke("read", "--topic", "a/target")
        other = self.invoke("read", "--topic", "a/other")
        pers_target = self.invoke("read", "--topic", "prefs/target", "--scope", "personal")
        before = self.store_state()

        # Project save superseding its own topic without --replace-ref.
        self.save("Target topic", "a/target", "updated",
                  supersede_refs=[target["ref"]], supersede_hashes=[target["hash"]], success=False)
        self.assertEqual(self.store_state(), before)

        # --supersede-ref equal to --replace-ref.
        self.save("Target topic", "a/target", "updated",
                  replace_refs=[target["ref"]], if_hashes=[target["hash"]],
                  supersede_refs=[target["ref"]], supersede_hashes=[target["hash"]], success=False)
        self.assertEqual(self.store_state(), before)

        # Overlap mixed with a valid second supersede ref: nothing written, neither touched.
        self.save("Target topic", "a/target", "updated",
                  replace_refs=[target["ref"]], if_hashes=[target["hash"]],
                  supersede_refs=[other["ref"], target["ref"]],
                  supersede_hashes=[other["hash"], target["hash"]], success=False)
        self.assertEqual(self.store_state(), before)

        # Personal save superseding its own personal topic.
        self.save("Personal target", "prefs/target", "updated personal", scope="personal", note_type="preference",
                  supersede_refs=[pers_target["ref"]], supersede_hashes=[pers_target["hash"]], success=False)
        self.assertEqual(self.store_state(), before)

    def test_refuse_checkpoint_ref(self) -> None:
        cp = self.invoke("checkpoint", text="## Goal\nPreserve checkpoint.\n")
        self.assertEqual(cp["topic"], "sessions/main")
        cp_read = self.invoke("read", "--topic", "sessions/main")
        before = self.store_state()

        self.save("Try supersede checkpoint", "a/new", "body",
                  supersede_refs=[cp_read["ref"]], supersede_hashes=[cp_read["hash"]], success=False)
        self.assertEqual(self.store_state(), before)

        self.save("Try personal supersede checkpoint", "prefs/new", "body", scope="personal",
                  supersede_refs=[cp_read["ref"]], supersede_hashes=[cp_read["hash"]], success=False)
        self.assertEqual(self.store_state(), before)
        self.assertEqual(self.invoke("read", cp_read["ref"])["hash"], cp_read["hash"])

    def test_refuse_missing_confirm_secret_invalid_input_bad_replace_and_disabled_repo(self) -> None:
        self.save("Keep note", "a/keep", "keep body", note_type="decision")
        self.save("Old note", "a/old", "old body", note_type="discovery")
        keep = self.invoke("read", "--topic", "a/keep")
        old = self.invoke("read", "--topic", "a/old")
        before = self.store_state()

        # Missing --confirm.
        self.save("No confirm", "a/new", "body", confirm=False,
                  supersede_refs=[old["ref"]], supersede_hashes=[old["hash"]], success=False)
        self.assertEqual(self.store_state(), before)

        # Secret in new body: rejected before any delete, and secret is not echoed.
        secret = "token=synthetic-secret-value"
        err = self.save("Secret note", "a/new", secret,
                        supersede_refs=[old["ref"]], supersede_hashes=[old["hash"]], success=False)
        self.assertNotIn(secret, err["error"])
        self.assertEqual(self.store_state(), before)

        # Invalid topic / reserved sessions/ topic.
        for bad_topic in ("Bad/Topic", "sessions/manual"):
            self.save("Bad topic", bad_topic, "body",
                      supersede_refs=[old["ref"]], supersede_hashes=[old["hash"]], success=False)
            self.assertEqual(self.store_state(), before)

        # Bad --replace-ref hash / type mismatch paired with a valid --supersede-ref.
        self.save("Keep note", "a/keep", "body", note_type="decision",
                  replace_refs=[keep["ref"]], if_hashes=["0" * 64],
                  supersede_refs=[old["ref"]], supersede_hashes=[old["hash"]], success=False)
        self.assertEqual(self.store_state(), before)

        self.save("Keep note", "a/keep", "body", note_type="pattern",
                  replace_refs=[keep["ref"]], if_hashes=[keep["hash"]],
                  supersede_refs=[old["ref"]], supersede_hashes=[old["hash"]], success=False)
        self.assertEqual(self.store_state(), before)

        # Disabled repository refuses both project and personal saves with --supersede-ref.
        self.invoke("disable", "--confirm")
        self.save("Disabled project", "a/new", "body", scope="project",
                  supersede_refs=[old["ref"]], supersede_hashes=[old["hash"]], success=False)
        self.save("Disabled personal", "prefs/new", "body", scope="personal",
                  supersede_refs=[old["ref"]], supersede_hashes=[old["hash"]], success=False)
        self.assertEqual(self.store_state(), before)

    def test_cross_repository_isolation(self) -> None:
        self.save("Repo A secret", "a/only", "repo a body")
        note_a = self.invoke("read", "--topic", "a/only")
        before_a = self.store_state(cwd=self.repo)
        before_b = self.store_state(cwd=self.other_repo)

        self.save("Repo B attempt", "b/new", "body", cwd=self.other_repo,
                  supersede_refs=[note_a["ref"]], supersede_hashes=[note_a["hash"]], success=False)
        self.save("Personal from B", "prefs/from-b", "body", scope="personal", cwd=self.other_repo,
                  supersede_refs=[note_a["ref"]], supersede_hashes=[note_a["hash"]], success=False)

        self.assertEqual(self.store_state(cwd=self.repo), before_a)
        self.assertEqual(self.store_state(cwd=self.other_repo), before_b)

    def test_partial_delete_failure_preserves_new_note_and_names_refs(self) -> None:
        # Same-scope: save happens first, then delete fails -> new note preserved, old note kept, error names both.
        self.save("Old project note", "a/old", "old body")
        old = self.invoke("read", "--topic", "a/old")
        fail_marker = self.store_info("project")["directory"] / "data/fail-delete"
        fail_marker.touch()
        try:
            err = self.save("New project note", "a/new", "new preserved body",
                            supersede_refs=[old["ref"]], supersede_hashes=[old["hash"]], success=False)
        finally:
            fail_marker.unlink(missing_ok=True)

        new_note = self.invoke("read", "--topic", "a/new")
        self.assertIn("new preserved body", new_note["observation"]["content"])
        self.assertEqual(self.invoke("read", old["ref"])["hash"], old["hash"])
        self.assertIn(new_note["ref"], err["error"])
        self.assertIn(old["ref"], err["error"])

        # Cross-scope (project -> personal): personal save happens first, project delete fails -> both preserved.
        fail_marker.touch()
        try:
            err_cross = self.save("New personal note", "prefs/new", "personal preserved body",
                                  scope="personal",
                                  supersede_refs=[old["ref"]], supersede_hashes=[old["hash"]], success=False)
        finally:
            fail_marker.unlink(missing_ok=True)

        new_pers = self.invoke("read", "--topic", "prefs/new", "--scope", "personal")
        self.assertIn("personal preserved body", new_pers["observation"]["content"])
        self.assertEqual(self.invoke("read", old["ref"])["hash"], old["hash"])
        self.assertIn(new_pers["ref"], err_cross["error"])
        self.assertIn(old["ref"], err_cross["error"])


class SaveSupersedeSyncTests(unittest.TestCase):
    _class_tmp: tempfile.TemporaryDirectory[str]
    _template: Path

    @classmethod
    def setUpClass(cls) -> None:
        super().setUpClass()
        cls._class_tmp = tempfile.TemporaryDirectory()
        tpl = Path(cls._class_tmp.name).resolve()
        cls._template = tpl
        git_env = {**os.environ, "GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_NOSYSTEM": "1"}
        subprocess.run(["git", "init", "-q", "--bare", "-b", "main", str(tpl / "memory.git")], check=True, env=git_env)
        for name in ("mac", "linux"):
            checkout = tpl / name / "app"
            checkout.mkdir(parents=True)
            subprocess.run(["git", "init", "-q"], cwd=checkout, check=True, env=git_env)
            subprocess.run(["git", "remote", "add", "origin",
                            ORIGIN if name == "mac" else "https://github.com/acme/app"],
                           cwd=checkout, check=True, env=git_env)

    @classmethod
    def tearDownClass(cls) -> None:
        cls._class_tmp.cleanup()
        super().tearDownClass()

    def setUp(self) -> None:
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.base = Path(self.temp.name).resolve()
        self.remote = self.base / "memory.git"
        shutil.copytree(self._template / "memory.git", self.remote)
        self.machines: dict[str, dict[str, Path]] = {}
        for name in ("mac", "linux"):
            checkout = self.base / name / "app"
            shutil.copytree(self._template / name / "app", checkout)
            self.machines[name] = {"root": self.base / name / "memory", "repo": checkout}
        self.gitconfig = self.base / "gitconfig"
        self.gitconfig.write_text("[user]\n\tname = Test\n\temail = test@example.com\n[commit]\n\tgpgsign = true\n")
        (self.base / "home").mkdir()
        (self.base / "home/.gitconfig").write_text("[commit]\n\tgpgsign = true\n")
        self.env = patch.dict(os.environ, {"GIT_CONFIG_GLOBAL": str(self.gitconfig), "GIT_CONFIG_NOSYSTEM": "1",
                                           "HOME": str(self.base / "home"), "PI_ENGRAM_SYNC": "manual"})
        self.env.start()
        self.addCleanup(self.env.stop)
        for key in [key for key in os.environ if key.startswith(("LOOMATIC_LANE", "GIT_CONFIG_COUNT",
                                                                    "GIT_CONFIG_KEY_", "GIT_CONFIG_VALUE_"))]:
            del os.environ[key]
        os.environ["PATH"] = os.pathsep.join(entry for entry in os.environ.get("PATH", "").split(os.pathsep)
                                             if entry and not (Path(entry) / "lane-shim.sh").is_file())
        for name in ("mac", "linux"):
            self.install(name)
            self.assertTrue(self.cli(name, "sync", "--setup", f"file://{self.remote}", "--confirm")["configured"])

    def install(self, name: str) -> None:
        root = self.machines[name]["root"]
        memory.initialize(root)
        directory = memory.runtime_dir(root)
        directory.mkdir(parents=True, exist_ok=True)
        data = (f"#!{sys.executable}\n" + SYNC_CORE).encode()
        (directory / "engram").write_bytes(data)
        (directory / "engram").chmod(0o700)
        platform_name, sha = memory.archive_spec()
        memory.atomic_json(directory / "receipt.json", {"version": memory.VERSION, "platform": platform_name,
                           "archive_sha256": sha, "binary_sha256": memory.digest(data)})

    def cli(self, name: str, *args: str, text: str | None = None, success: bool = True) -> dict[str, Any]:
        machine = self.machines[name]
        env = {**os.environ, "PI_ENGRAM_HOME": str(machine["root"])}
        result = subprocess.run([sys.executable, str(CLI), *args], cwd=machine["repo"], env=env, input=text,
                                text=True, capture_output=True, timeout=60)
        self.assertEqual(result.returncode == 0, success, (result.stdout, result.stderr))
        stream = result.stdout if success else result.stderr
        try:
            payload = json.loads(stream)
        except json.JSONDecodeError as exc:
            self.fail(f"Expected JSON on {'stdout' if success else 'stderr'} (rc={result.returncode}): "
                      f"stdout={result.stdout!r}, stderr={result.stderr!r} ({exc})")
        self.assertIsInstance(payload, dict, payload)
        return payload

    def test_supersede_propagates_new_note_and_tombstone_across_machines(self) -> None:
        self.cli("mac", "save", "--title", "Old decision", "--topic", "a/old", "--evidence", "test",
                 "--type", "decision", "--confirm", text="old synced body")
        self.cli("mac", "sync")
        self.cli("linux", "sync")
        self.assertIn("old synced body", self.cli("linux", "read", "--topic", "a/old")["observation"]["content"])

        old = self.cli("mac", "read", "--topic", "a/old")
        saved = self.cli("mac", "save", "--title", "New decision", "--topic", "b/new", "--evidence", "test",
                         "--type", "decision", "--supersede-ref", old["ref"], "--supersede-hash", old["hash"],
                         "--confirm", text="new synced body")
        self.assertEqual(saved["superseded"], [old["ref"]])
        self.cli("mac", "sync")

        self.cli("linux", "sync")
        self.assertIn("new synced body", self.cli("linux", "read", "--topic", "b/new")["observation"]["content"])
        self.cli("linux", "read", "--topic", "a/old", success=False)

    def test_project_to_personal_promotion_propagates_across_machines(self) -> None:
        self.cli("mac", "save", "--title", "Project rule", "--topic", "proj/rule", "--evidence", "test",
                 "--type", "pattern", "--confirm", text="project rule body")
        self.cli("mac", "sync")
        self.cli("linux", "sync")
        self.assertIn("project rule body", self.cli("linux", "read", "--topic", "proj/rule")["observation"]["content"])

        old = self.cli("mac", "read", "--topic", "proj/rule")
        promoted = self.cli("mac", "save", "--scope", "personal", "--title", "Personal rule",
                            "--topic", "prefs/rule", "--evidence", "test", "--type", "preference",
                            "--supersede-ref", old["ref"], "--supersede-hash", old["hash"],
                            "--confirm", text="promoted personal body")
        self.assertEqual(promoted["superseded"], [old["ref"]])
        self.cli("mac", "sync")

        self.cli("linux", "sync")
        pers = self.cli("linux", "read", "--topic", "prefs/rule", "--scope", "personal")
        self.assertIn("promoted personal body", pers["observation"]["content"])
        self.cli("linux", "read", "--topic", "proj/rule", "--scope", "project", success=False)


if __name__ == "__main__":
    unittest.main()
