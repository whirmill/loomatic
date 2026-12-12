#!/usr/bin/env python3
"""Hermetic black-box tests for `agent-memory save` reporting related notes (#69).

Fixture core only: temporary memory home and temporary Git repositories, no network,
model or user state.
"""
from __future__ import annotations

import json
import os
import sqlite3
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from typing import Any
from unittest.mock import patch

from engram_fixture import Memory
from test_pi_engram_memory import CLI, FIXTURE_CORE

memory = Memory()


class SaveRelatedTests(unittest.TestCase):
    def setUp(self) -> None:
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.base = Path(self.temp.name).resolve()
        self.root = self.base / "memory"
        self.repo = self.base / "repo"
        self.repo.mkdir()
        subprocess.run(["git", "init", "-q", str(self.repo)], check=True, capture_output=True)
        subprocess.run(["git", "-C", str(self.repo), "symbolic-ref", "HEAD", "refs/heads/main"],
                       check=True, capture_output=True)
        self.environment = patch.dict(os.environ, {"PI_ENGRAM_HOME": str(self.root)})
        self.environment.start()
        self.addCleanup(self.environment.stop)
        self.fake_install()
        self.invoke("enable", "--confirm")

    def invoke(self, *args: str, cwd: Path | None = None, text: str | None = None,
               success: bool = True) -> dict[str, Any]:
        result = subprocess.run([sys.executable, str(CLI), *args], cwd=cwd or self.repo,
                                env=os.environ.copy(), input=text, text=True, capture_output=True, timeout=20)
        self.assertEqual(result.returncode == 0, success, (result.stdout, result.stderr))
        return json.loads(result.stdout if success else result.stderr)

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

    def save(self, title: str, topic: str, text: str = "synthetic durable note", *, scope: str = "project",
             note_type: str = "decision", confirm: bool = True, success: bool = True,
             replace_refs: list[str] | None = None, if_hashes: list[str] | None = None) -> dict[str, Any]:
        args = ["save", "--title", title, "--topic", topic, "--evidence", "Synthetic test case",
                "--type", note_type, "--scope", scope]
        if confirm:
            args.append("--confirm")
        for ref in replace_refs or ():
            args += ["--replace-ref", ref]
        for digest in if_hashes or ():
            args += ["--if-hash", digest]
        return self.invoke(*args, text=text, success=success)

    def assert_saved_readable(self, result: dict[str, Any], *, topic: str, title: str, body: str,
                              scope: str = "project") -> None:
        self.assertIn("ref", result)
        ref = result["ref"]
        self.assertIsInstance(ref, str)
        self.assertTrue(ref.startswith(f"{scope}:"), ref)
        by_ref = self.invoke("read", ref)
        self.assertEqual(by_ref["ref"], ref)
        self.assertEqual(by_ref["observation"]["topic_key"], topic)
        self.assertEqual(by_ref["observation"]["title"], title)
        self.assertIn(body, by_ref["observation"]["content"])
        by_topic = self.invoke("read", "--topic", topic, "--scope", scope)
        self.assertEqual(by_topic["ref"], ref)

    def assert_related(self, result: dict[str, Any], expected: list[dict[str, str]]) -> None:
        self.assertIn("related", result)
        related = result["related"]
        self.assertIsInstance(related, list)
        self.assertLessEqual(len(related), 5)
        for item in related:
            self.assertIsInstance(item, dict)
            self.assertEqual(set(item.keys()), {"ref", "topic", "title"}, item)
        self.assertEqual(related, expected)
        if expected:
            self.assertIn("hint", result)
            hint = result["hint"]
            self.assertIsInstance(hint, str)
            self.assertIn("--replace-ref", hint)
            self.assertRegex(hint, r"(?i)\brelated\b")
        else:
            self.assertNotIn("hint", result)

    def test_empty_store_returns_empty_related_and_no_hint(self) -> None:
        project_note = self.save("Initial project note", "zsh/init", "project body")
        self.assert_related(project_note, [])
        self.assert_saved_readable(project_note, topic="zsh/init", title="Initial project note", body="project body")

        personal_note = self.save("Initial personal note", "prefs/init", "personal body", scope="personal")
        self.assert_related(personal_note, [])
        self.assert_saved_readable(personal_note, topic="prefs/init", title="Initial personal note",
                                   body="personal body", scope="personal")

    def test_same_area_matches_first_segment_and_slashless_topics(self) -> None:
        first = self.save("Prompt layout", "zsh/a", "body a")
        self.assert_related(first, [])
        self.assert_saved_readable(first, topic="zsh/a", title="Prompt layout", body="body a")

        other_area = self.save("Branch naming", "git/x", "body git")
        self.assert_related(other_area, [])
        self.assert_saved_readable(other_area, topic="git/x", title="Branch naming", body="body git")

        second = self.save("Alias cleanup", "zsh/b", "body b", note_type="discovery")
        self.assert_related(second, [
            {"ref": first["ref"], "topic": "zsh/a", "title": "Prompt layout"},
        ])
        self.assert_saved_readable(second, topic="zsh/b", title="Alias cleanup", body="body b")

        # Similar prefix with a different area name must not match `zsh`.
        prefix_only = self.save("Prefix mismatch", "zsh-extra/a", "body extra")
        self.assert_related(prefix_only, [])
        self.assert_saved_readable(prefix_only, topic="zsh-extra/a", title="Prefix mismatch", body="body extra")

        # A topic without `/` is its own area (`zsh`), matching `zsh/*`.
        slashless = self.save("Keybinding overview", "zsh", "body root")
        self.assert_related(slashless, [
            {"ref": second["ref"], "topic": "zsh/b", "title": "Alias cleanup"},
            {"ref": first["ref"], "topic": "zsh/a", "title": "Prompt layout"},
        ])
        self.assert_saved_readable(slashless, topic="zsh", title="Keybinding overview", body="body root")

        # Multi-segment topic uses the part before the first `/`.
        nested = self.save("Completion cache", "zsh/sub/deep", "body nested")
        self.assert_related(nested, [
            {"ref": slashless["ref"], "topic": "zsh", "title": "Keybinding overview"},
            {"ref": second["ref"], "topic": "zsh/b", "title": "Alias cleanup"},
            {"ref": first["ref"], "topic": "zsh/a", "title": "Prompt layout"},
        ])
        self.assert_saved_readable(nested, topic="zsh/sub/deep", title="Completion cache", body="body nested")

    def test_near_duplicate_title_across_areas_and_dissimilar_excluded(self) -> None:
        release = self.save("Release checklist for toolkit", "release/one", "release body")
        self.assert_related(release, [])
        self.assert_saved_readable(release, topic="release/one", title="Release checklist for toolkit",
                                   body="release body")

        uv_note = self.save("Use uv for Python tooling", "tools/uv", "uv body")
        self.assert_related(uv_note, [])
        self.assert_saved_readable(uv_note, topic="tools/uv", title="Use uv for Python tooling", body="uv body")

        dissimilar = self.save("Database migration rollback strategy", "docs/unrelated", "unrelated body")
        self.assert_related(dissimilar, [])
        self.assert_saved_readable(dissimilar, topic="docs/unrelated", title="Database migration rollback strategy",
                                   body="unrelated body")

        # Shares one word ("release") across areas, but difflib ratio (~0.42) is well below 0.85.
        partial = self.save("Release process overview", "workflow/partial-word", "partial body")
        self.assert_related(partial, [])
        self.assert_saved_readable(partial, topic="workflow/partial-word", title="Release process overview",
                                   body="partial body")

        # Difflib ratio >= 0.85 (~0.935) across different areas (`deploy` vs `release`).
        near_dup = self.save("Release checklist for the toolkit", "deploy/checklist", "deploy body")
        self.assert_related(near_dup, [
            {"ref": release["ref"], "topic": "release/one", "title": "Release checklist for toolkit"},
        ])
        self.assert_saved_readable(near_dup, topic="deploy/checklist", title="Release checklist for the toolkit",
                                   body="deploy body")

        # Identical once normalized (case and punctuation) across different areas (`python` vs `tools`).
        exact_norm = self.save("Use UV for python tooling!", "python/uv-rule", "python uv body")
        self.assert_related(exact_norm, [
            {"ref": uv_note["ref"], "topic": "tools/uv", "title": "Use uv for Python tooling"},
        ])
        self.assert_saved_readable(exact_norm, topic="python/uv-rule", title="Use UV for python tooling!",
                                   body="python uv body")

    def test_more_than_five_candidates_capped_at_five_in_spec_order(self) -> None:
        # Target title will be: "Deploy alpha beta gamma to db"
        # Normalized words with length >= 3: {"deploy", "alpha", "beta", "gamma"} ("to", "db" are < 3).
        # Dropped candidates (0 shared words; 1 shared word with older id than c5_one_new_short).
        self.save("Unrelated topic one", "ops/zero-shared", "body 1")
        self.save("Alpha config", "ops/one-old", "body 2")
        # Near-duplicate (ratio ~0.983) on another area, with only 3 shared words and lower id than c7:
        # must still rank #1 because near-duplicate-title notes come first.
        c3_near_dup = self.save("Deploy alpha beta gammas to db", "other/near-dup", "body 3")
        c4_two_old = self.save("Alpha beta setup", "ops/two-old", "body 4")
        # Shares only 1 word >= 3 ("gamma"); "to" and "db" are length 2 and must not count.
        # Newer id than c2_one_old, so it takes slot #5 while c2_one_old is dropped.
        c5_one_new_short = self.save("Gamma to db", "ops/one-new-short", "body 5")
        c6_two_new = self.save("Beta gamma notes", "ops/two-new", "body 6")
        # Shares all 4 words >= 3 and has a higher id than c3_near_dup, but ratio (~0.557) < 0.85.
        c7_four_shared = self.save(
            "Deploy alpha beta gamma with extra unrelated rollout checklist notes",
            "ops/four-shared", "body 7",
        )
        # Unrelated area and dissimilar title: never a candidate.
        self.save("Completely orthogonal subject", "misc/unrelated", "body 8")

        target = self.save("Deploy alpha beta gamma to db", "ops/target", "target body")
        self.assert_related(target, [
            {"ref": c3_near_dup["ref"], "topic": "other/near-dup", "title": "Deploy alpha beta gammas to db"},
            {"ref": c7_four_shared["ref"], "topic": "ops/four-shared",
             "title": "Deploy alpha beta gamma with extra unrelated rollout checklist notes"},
            {"ref": c6_two_new["ref"], "topic": "ops/two-new", "title": "Beta gamma notes"},
            {"ref": c4_two_old["ref"], "topic": "ops/two-old", "title": "Alpha beta setup"},
            {"ref": c5_one_new_short["ref"], "topic": "ops/one-new-short", "title": "Gamma to db"},
        ])
        self.assert_saved_readable(target, topic="ops/target", title="Deploy alpha beta gamma to db",
                                   body="target body")

    def test_replacement_excludes_replaced_notes_and_lists_sibling(self) -> None:
        first = self.save("Shell prompt layout", "zsh/a", "version one")
        self.assert_related(first, [])
        sibling = self.save("Shell alias cleanup", "zsh/b", "sibling body")
        self.assert_related(sibling, [
            {"ref": first["ref"], "topic": "zsh/a", "title": "Shell prompt layout"},
        ])

        current = self.invoke("read", "--topic", "zsh/a")
        replaced = self.save("Shell prompt layout", "zsh/a", "version two",
                             replace_refs=[current["ref"]], if_hashes=[current["hash"]])
        self.assertEqual(replaced["replaced"], [first["ref"]])
        self.assert_related(replaced, [
            {"ref": sibling["ref"], "topic": "zsh/b", "title": "Shell alias cleanup"},
        ])
        self.assert_saved_readable(replaced, topic="zsh/a", title="Shell prompt layout", body="version two")

        # Replacing a solo note with no sibling produces empty `related` and no `hint`.
        solo = self.save("Solo branch policy", "git/solo", "solo v1")
        self.assert_related(solo, [])
        solo_read = self.invoke("read", "--topic", "git/solo")
        solo_replaced = self.save("Solo branch policy", "git/solo", "solo v2",
                                  replace_refs=[solo_read["ref"]], if_hashes=[solo_read["hash"]])
        self.assert_related(solo_replaced, [])
        self.assert_saved_readable(solo_replaced, topic="git/solo", title="Solo branch policy", body="solo v2")

        # Multi-note replacement (after an interrupted supersede) excludes every replaced ref.
        info = memory.store_info(self.root, memory.repository(self.repo), "project")
        fail_marker = info["directory"] / "data/fail-delete"
        current_a = self.invoke("read", "--topic", "zsh/a")
        fail_marker.touch()
        try:
            self.save("Shell prompt layout", "zsh/a", "version three partial",
                      replace_refs=[current_a["ref"]], if_hashes=[current_a["hash"]], success=False)
        finally:
            fail_marker.unlink(missing_ok=True)
        both = self.invoke("read", "--topic", "zsh/a")
        self.assertEqual(len(both["notes"]), 2)
        merged = self.save("Shell prompt layout", "zsh/a", "version three clean",
                           replace_refs=[n["ref"] for n in both["notes"]],
                           if_hashes=[n["hash"] for n in both["notes"]])
        self.assertEqual(merged["replaced"], [n["ref"] for n in both["notes"]])
        self.assert_related(merged, [
            {"ref": sibling["ref"], "topic": "zsh/b", "title": "Shell alias cleanup"},
        ])
        self.assert_saved_readable(merged, topic="zsh/a", title="Shell prompt layout", body="version three clean")

    def test_scope_isolation_between_project_and_personal(self) -> None:
        proj_one = self.save("Configure shell prompt", "zsh/proj-one", "project body 1", scope="project")
        self.assert_related(proj_one, [])
        self.assert_saved_readable(proj_one, topic="zsh/proj-one", title="Configure shell prompt",
                                   body="project body 1", scope="project")

        # Same area AND identical title in personal scope: must not see the project note.
        pers_one = self.save("Configure shell prompt", "zsh/pers-one", "personal body 1", scope="personal")
        self.assert_related(pers_one, [])
        self.assert_saved_readable(pers_one, topic="zsh/pers-one", title="Configure shell prompt",
                                   body="personal body 1", scope="personal")

        # Second personal save in `zsh` sees only the personal note.
        pers_two = self.save("Personal alias list", "zsh/pers-two", "personal body 2", scope="personal")
        self.assert_related(pers_two, [
            {"ref": pers_one["ref"], "topic": "zsh/pers-one", "title": "Configure shell prompt"},
        ])
        self.assert_saved_readable(pers_two, topic="zsh/pers-two", title="Personal alias list",
                                   body="personal body 2", scope="personal")

        # Second project save in `zsh` sees only the project note.
        proj_two = self.save("Project alias list", "zsh/proj-two", "project body 2", scope="project")
        self.assert_related(proj_two, [
            {"ref": proj_one["ref"], "topic": "zsh/proj-one", "title": "Configure shell prompt"},
        ])
        self.assert_saved_readable(proj_two, topic="zsh/proj-two", title="Project alias list",
                                   body="project body 2", scope="project")

        # Near-duplicate title across areas in personal scope lists only the personal twin, not the project one.
        pers_dup = self.save("Configure shell prompt!", "editor/prompt", "personal dup body", scope="personal")
        self.assert_related(pers_dup, [
            {"ref": pers_one["ref"], "topic": "zsh/pers-one", "title": "Configure shell prompt"},
        ])
        self.assert_saved_readable(pers_dup, topic="editor/prompt", title="Configure shell prompt!",
                                   body="personal dup body", scope="personal")

    def test_checkpoints_are_excluded_even_on_near_duplicate_title(self) -> None:
        cp_main = self.invoke("checkpoint", text="## Goal\nFinish issue 69.\n")
        self.assertEqual(cp_main["topic"], "sessions/main")

        # Title is normalized-identical to "Session checkpoint: main".
        first = self.save("Session checkpoint main", "ops/checkpoint-twin", "durable note 1")
        self.assert_related(first, [])
        self.assert_saved_readable(first, topic="ops/checkpoint-twin", title="Session checkpoint main",
                                   body="durable note 1")

        subprocess.run(["git", "-C", str(self.repo), "checkout", "-q", "-b", "feat/check"],
                       check=True, capture_output=True)
        cp_branch = self.invoke("checkpoint", text="## Goal\nBranch checkpoint.\n")
        self.assertEqual(cp_branch["topic"], "sessions/feat/check")

        second = self.save("Session checkpoint feat check", "other/checkpoint-twin", "durable note 2")
        self.assert_related(second, [])
        self.assert_saved_readable(second, topic="other/checkpoint-twin", title="Session checkpoint feat check",
                                   body="durable note 2")

        # Normal siblings in `ops` still appear while both checkpoints stay excluded.
        sibling = self.save("Ops sibling note", "ops/sibling", "durable note 3")
        self.assert_related(sibling, [
            {"ref": first["ref"], "topic": "ops/checkpoint-twin", "title": "Session checkpoint main"},
        ])
        self.assert_saved_readable(sibling, topic="ops/sibling", title="Ops sibling note", body="durable note 3")

    def test_soft_deleted_notes_are_excluded(self) -> None:
        active = self.save("Shell prompt active", "zsh/active", "active body")
        self.assert_related(active, [])
        self.save("Shell prompt deleted", "zsh/deleted", "deleted body")

        info = memory.store_info(self.root, memory.repository(self.repo), "project")
        db = sqlite3.connect(info["directory"] / "data/engram.db")
        try:
            db.execute("UPDATE observations SET deleted_at = '2026-01-01 00:00:00' WHERE topic_key = 'zsh/deleted'")
            db.commit()
        finally:
            db.close()

        # Same area and identical title to the soft-deleted note: only the active note appears.
        fresh = self.save("Shell prompt deleted", "zsh/fresh", "fresh body")
        self.assert_related(fresh, [
            {"ref": active["ref"], "topic": "zsh/active", "title": "Shell prompt active"},
        ])
        self.assert_saved_readable(fresh, topic="zsh/fresh", title="Shell prompt deleted", body="fresh body")

    def test_failed_saves_have_no_related_or_hint(self) -> None:
        seed = self.save("Shell prompt setup", "zsh/seed", "seed body")
        self.assert_saved_readable(seed, topic="zsh/seed", title="Shell prompt setup", body="seed body")

        failures = (
            self.save("Shell prompt setup", "zsh/secret", "token=synthetic-secret-value", success=False),
            self.save("Shell prompt setup", "Bad/Topic", "bad topic body", success=False),
            self.save("Shell prompt setup", "sessions/manual", "reserved namespace body", success=False),
            self.save("Shell prompt setup", "zsh/seed", "duplicate topic without replace", success=False),
            self.save("Shell prompt setup", "zsh/no-confirm", "missing confirm", confirm=False, success=False),
            self.save("Shell prompt setup", "zsh/empty-body", "", success=False),
        )
        for error in failures:
            self.assertIn("error", error)
            self.assertNotIn("related", error)
            self.assertNotIn("hint", error)
        self.assert_related(seed, [])


if __name__ == "__main__":
    unittest.main()
