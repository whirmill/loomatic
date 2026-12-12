#!/usr/bin/env python3
"""Hermetic black-box tests for `agent-memory delete` (#79).

Fixture core only: temporary HOME, temporary memory home and temporary Git
repository, no network, model or real user state.
"""
from __future__ import annotations

import json
import os
import re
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


class DeleteMemoryTests(unittest.TestCase):
    def setUp(self) -> None:
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.base = Path(self.temp.name).resolve()
        self.home = self.base / "home"
        self.home.mkdir()
        self.root = self.base / "memory"
        self.repo = self.base / "repo"
        self.repo.mkdir()
        self.environment = patch.dict(os.environ, {"HOME": str(self.home), "PI_ENGRAM_HOME": str(self.root)})
        self.environment.start()
        self.addCleanup(self.environment.stop)
        subprocess.run(["git", "init", "-q", str(self.repo)], check=True, capture_output=True)
        subprocess.run(["git", "-C", str(self.repo), "symbolic-ref", "HEAD", "refs/heads/main"],
                       check=True, capture_output=True)
        self.fake_install()
        self.invoke("enable", "--confirm")

    def run_cli(self, *args: str, cwd: Path | None = None, text: str | None = None) -> subprocess.CompletedProcess[str]:
        return subprocess.run([sys.executable, str(CLI), *args], cwd=cwd or self.repo,
                              env=os.environ.copy(), input=text, text=True, capture_output=True, timeout=20)

    def invoke(self, *args: str, cwd: Path | None = None, text: str | None = None,
               success: bool = True) -> dict[str, Any]:
        result = self.run_cli(*args, cwd=cwd, text=text)
        self.assertEqual(result.returncode == 0, success, (result.returncode, result.stdout, result.stderr))
        stream = result.stdout if success else result.stderr
        try:
            payload = json.loads(stream)
        except json.JSONDecodeError as exc:
            self.fail(f"Expected JSON on {'stdout' if success else 'stderr'}, got {stream!r}: {exc}")
        self.assertIsInstance(payload, dict, payload)
        if not success:
            self.assertIn("error", payload)
            self.assertIsInstance(payload["error"], str)
            self.assertTrue(payload["error"].strip(), payload)
        return payload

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

    def assert_search_presence(self, query: str, needle: str, *, present: bool, scope: str = "both") -> None:
        result = self.invoke("search", query, "--scope", scope)
        previews = [source.get("preview", "") for source in result["sources"]]
        found = any(needle in preview for preview in previews)
        self.assertEqual(found, present, (query, needle, scope, result))

    def test_help_lists_delete_command(self) -> None:
        top = self.run_cli("--help")
        self.assertEqual(top.returncode, 0, (top.stdout, top.stderr))
        match = re.search(r"\{([^}]+)\}", top.stdout)
        self.assertIsNotNone(match, top.stdout)
        assert match is not None
        commands = [name.strip() for name in match.group(1).split(",")]
        self.assertIn("delete", commands, top.stdout)

        sub = self.run_cli("delete", "--help")
        self.assertEqual(sub.returncode, 0, (sub.stdout, sub.stderr))
        self.assertIn("--if-hash", sub.stdout)
        self.assertIn("--confirm", sub.stdout)

    def test_delete_project_note_removes_note_and_preserves_sibling(self) -> None:
        saved_target = self.save("Temporary build rule", "tools/ephemeral",
                                 "Distinctive xylophone-project-token body")
        saved_sibling = self.save("Permanent build rule", "tools/keeper",
                                  "Distinctive sibling-project-token body")
        target = self.invoke("read", saved_target["ref"])
        sibling = self.invoke("read", saved_sibling["ref"])

        self.assert_search_presence("xylophone-project-token", "xylophone-project-token", present=True, scope="project")

        deleted = self.invoke("delete", target["ref"], "--if-hash", target["hash"], "--confirm")
        self.assertEqual(deleted.get("deleted"), target["ref"], deleted)
        self.assertEqual(deleted.get("topic"), "tools/ephemeral", deleted)
        self.assertEqual(deleted.get("title"), "Temporary build rule", deleted)

        self.invoke("read", target["ref"], success=False)
        self.invoke("read", "--topic", "tools/ephemeral", success=False)
        self.assert_search_presence("xylophone-project-token", "xylophone-project-token", present=False,
                                    scope="project")
        self.assert_search_presence("xylophone-project-token", "Temporary build rule", present=False, scope="both")

        sibling_after = self.invoke("read", sibling["ref"])
        self.assertEqual(sibling_after["hash"], sibling["hash"])
        self.assertEqual(self.invoke("read", "--topic", "tools/keeper")["hash"], sibling["hash"])

        # Deleting the same ref a second time is refused and leaves the sibling intact.
        self.invoke("delete", target["ref"], "--if-hash", target["hash"], "--confirm", success=False)
        self.assertEqual(self.invoke("read", sibling["ref"])["hash"], sibling["hash"])

    def test_delete_personal_note_removes_note_and_preserves_sibling(self) -> None:
        saved_target = self.save("Temporary editor preference", "prefs/ephemeral",
                                 "Distinctive marimba-personal-token body", scope="personal")
        saved_sibling = self.save("Permanent editor preference", "prefs/keeper",
                                  "Distinctive keeper-personal-token body", scope="personal")
        target = self.invoke("read", saved_target["ref"])
        sibling = self.invoke("read", saved_sibling["ref"])

        self.assert_search_presence("marimba-personal-token", "marimba-personal-token", present=True, scope="personal")

        deleted = self.invoke("delete", target["ref"], "--if-hash", target["hash"], "--confirm")
        self.assertEqual(deleted.get("deleted"), target["ref"], deleted)
        self.assertEqual(deleted.get("topic"), "prefs/ephemeral", deleted)
        self.assertEqual(deleted.get("title"), "Temporary editor preference", deleted)

        self.invoke("read", target["ref"], success=False)
        self.invoke("read", "--topic", "prefs/ephemeral", "--scope", "personal", success=False)
        self.assert_search_presence("marimba-personal-token", "marimba-personal-token", present=False,
                                    scope="personal")
        self.assert_search_presence("marimba-personal-token", "Temporary editor preference", present=False,
                                    scope="both")

        sibling_after = self.invoke("read", sibling["ref"])
        self.assertEqual(sibling_after["hash"], sibling["hash"])
        self.assertEqual(self.invoke("read", "--topic", "prefs/keeper", "--scope", "personal")["hash"],
                         sibling["hash"])

    def test_cross_scope_isolation(self) -> None:
        proj_one = self.invoke("read", self.save("Project note one", "scope/proj-1", "proj body 1")["ref"])
        proj_id = proj_one["ref"].split(":", 1)[1]

        # Personal store has no note with proj_one's numeric id: must refuse and keep project note intact.
        self.invoke("delete", f"personal:{proj_id}", "--if-hash", proj_one["hash"], "--confirm", success=False)
        self.assertEqual(self.invoke("read", proj_one["ref"])["hash"], proj_one["hash"])

        pers_one = self.invoke(
            "read",
            self.save("Personal note one", "scope/pers-1", "pers body 1", scope="personal")["ref"],
        )
        proj_two = self.invoke("read", self.save("Project note two", "scope/proj-2", "proj body 2")["ref"])
        pers_id = pers_one["ref"].split(":", 1)[1]
        proj_two_id = proj_two["ref"].split(":", 1)[1]

        # Same numeric id in both scopes: mismatched scope/hash is refused and deletes neither.
        self.invoke("delete", f"personal:{proj_id}", "--if-hash", proj_one["hash"], "--confirm", success=False)
        self.invoke("delete", f"project:{pers_id}", "--if-hash", pers_one["hash"], "--confirm", success=False)
        # Project id that does not exist in personal store is refused.
        self.invoke("delete", f"personal:{proj_two_id}", "--if-hash", proj_two["hash"], "--confirm", success=False)

        self.assertEqual(self.invoke("read", proj_one["ref"])["hash"], proj_one["hash"])
        self.assertEqual(self.invoke("read", pers_one["ref"])["hash"], pers_one["hash"])
        self.assertEqual(self.invoke("read", proj_two["ref"])["hash"], proj_two["hash"])

        # Deleting project:1 never touches personal:1.
        deleted_proj = self.invoke("delete", proj_one["ref"], "--if-hash", proj_one["hash"], "--confirm")
        self.assertEqual(deleted_proj.get("deleted"), proj_one["ref"])
        self.invoke("read", proj_one["ref"], success=False)
        self.assertEqual(self.invoke("read", pers_one["ref"])["hash"], pers_one["hash"])

        # Personal id that no longer exists in project store is refused.
        self.invoke("delete", f"project:{pers_id}", "--if-hash", pers_one["hash"], "--confirm", success=False)
        self.assertEqual(self.invoke("read", pers_one["ref"])["hash"], pers_one["hash"])

        # Deleting personal:1 succeeds and leaves project:2 untouched.
        deleted_pers = self.invoke("delete", pers_one["ref"], "--if-hash", pers_one["hash"], "--confirm")
        self.assertEqual(deleted_pers.get("deleted"), pers_one["ref"])
        self.invoke("read", pers_one["ref"], success=False)
        self.assertEqual(self.invoke("read", proj_two["ref"])["hash"], proj_two["hash"])

    def test_refusals_missing_flags_and_wrong_hash(self) -> None:
        proj = self.invoke("read", self.save("Guarded project note", "guard/proj", "guarded project body")["ref"])
        pers = self.invoke(
            "read",
            self.save("Guarded personal note", "guard/pers", "guarded personal body", scope="personal")["ref"],
        )

        # Without --confirm
        self.invoke("delete", proj["ref"], "--if-hash", proj["hash"], success=False)
        self.invoke("delete", pers["ref"], "--if-hash", pers["hash"], success=False)
        # Without --if-hash
        self.invoke("delete", proj["ref"], "--confirm", success=False)
        self.invoke("delete", pers["ref"], "--confirm", success=False)
        # Wrong hash and empty hash
        self.invoke("delete", proj["ref"], "--if-hash", "0" * 64, "--confirm", success=False)
        self.invoke("delete", proj["ref"], "--if-hash", "", "--confirm", success=False)
        self.invoke("delete", pers["ref"], "--if-hash", "wrong-hash", "--confirm", success=False)

        self.assertEqual(self.invoke("read", proj["ref"])["hash"], proj["hash"])
        self.assertEqual(self.invoke("read", pers["ref"])["hash"], pers["hash"])

    def test_refusals_stale_hash_and_replaced_ref(self) -> None:
        first_saved = self.save("Replaceable note", "ops/replaceable", "version one body")
        old = self.invoke("read", first_saved["ref"])

        replaced = self.save("Replaceable note", "ops/replaceable", "version two body",
                             replace_refs=[old["ref"]], if_hashes=[old["hash"]])
        current = self.invoke("read", replaced["ref"])
        self.assertNotEqual(old["ref"], current["ref"])
        self.assertNotEqual(old["hash"], current["hash"])

        # Current ref with stale (pre-replacement) hash -> refused.
        self.invoke("delete", current["ref"], "--if-hash", old["hash"], "--confirm", success=False)
        # Already-replaced ref with its old hash -> refused.
        self.invoke("delete", old["ref"], "--if-hash", old["hash"], "--confirm", success=False)
        # Already-replaced ref with the current note's hash -> refused.
        self.invoke("delete", old["ref"], "--if-hash", current["hash"], "--confirm", success=False)

        self.assertEqual(self.invoke("read", current["ref"])["hash"], current["hash"])
        self.assertEqual(self.invoke("read", "--topic", "ops/replaceable")["hash"], current["hash"])

    def test_refusals_unknown_and_malformed_refs(self) -> None:
        proj = self.invoke("read", self.save("Existing project note", "valid/proj", "project intact body")["ref"])
        pers = self.invoke(
            "read",
            self.save("Existing personal note", "valid/pers", "personal intact body", scope="personal")["ref"],
        )

        # Unknown refs
        self.invoke("delete", "project:999", "--if-hash", proj["hash"], "--confirm", success=False)
        self.invoke("delete", "personal:999", "--if-hash", pers["hash"], "--confirm", success=False)

        # Malformed refs
        for bad_ref in ("project:abc", "foo:1", "project:0", "../personal:1", "1"):
            self.invoke("delete", bad_ref, "--if-hash", proj["hash"], "--confirm", success=False)

        self.assertEqual(self.invoke("read", proj["ref"])["hash"], proj["hash"])
        self.assertEqual(self.invoke("read", pers["ref"])["hash"], pers["hash"])

    def test_delete_one_note_from_multi_note_topic(self) -> None:
        first_saved = self.save("Multi note v1", "ops/multi", "Distinctive multi-alpha-token body")
        first_read = self.invoke("read", first_saved["ref"])

        info = memory.store_info(self.root, memory.repository(self.repo), "project")
        fail_marker = info["directory"] / "data/fail-delete"
        fail_marker.touch()
        try:
            self.save("Multi note v2", "ops/multi", "Distinctive multi-beta-token body",
                      replace_refs=[first_read["ref"]], if_hashes=[first_read["hash"]], success=False)
        finally:
            fail_marker.unlink(missing_ok=True)

        both = self.invoke("read", "--topic", "ops/multi")
        self.assertIn("notes", both)
        self.assertEqual(len(both["notes"]), 2)
        first, second = both["notes"]

        deleted = self.invoke("delete", first["ref"], "--if-hash", first["hash"], "--confirm")
        self.assertEqual(deleted.get("deleted"), first["ref"], deleted)
        self.assertEqual(deleted.get("topic"), "ops/multi", deleted)
        self.assertEqual(deleted.get("title"), "Multi note v1", deleted)

        self.invoke("read", first["ref"], success=False)
        remaining_by_ref = self.invoke("read", second["ref"])
        self.assertEqual(remaining_by_ref["hash"], second["hash"])

        remaining_by_topic = self.invoke("read", "--topic", "ops/multi")
        self.assertNotIn("notes", remaining_by_topic)
        self.assertEqual(remaining_by_topic["ref"], second["ref"])
        self.assertEqual(remaining_by_topic["hash"], second["hash"])

        self.assert_search_presence("multi-alpha-token", "multi-alpha-token", present=False, scope="project")
        self.assert_search_presence("multi-beta-token", "multi-beta-token", present=True, scope="project")

    def test_delete_checkpoint(self) -> None:
        sibling = self.invoke("read", self.save("Durable sibling", "ops/durable", "durable-sibling-token")["ref"])

        cp = self.invoke("checkpoint", text="## Goal\nFinish checkpoint-delete-token work.\n")
        self.assertEqual(cp["topic"], "sessions/main")
        cp_read = self.invoke("read", "--topic", "sessions/main")
        self.assertTrue(self.invoke("recall")["checkpoint"])
        self.assert_search_presence("checkpoint-delete-token", "checkpoint-delete-token", present=True,
                                    scope="project")

        # Refusals still protect checkpoints.
        self.invoke("delete", cp_read["ref"], "--if-hash", cp_read["hash"], success=False)
        self.invoke("delete", cp_read["ref"], "--if-hash", "wrong-hash", "--confirm", success=False)
        self.assertEqual(self.invoke("read", cp_read["ref"])["hash"], cp_read["hash"])

        deleted = self.invoke("delete", cp_read["ref"], "--if-hash", cp_read["hash"], "--confirm")
        self.assertEqual(deleted.get("deleted"), cp_read["ref"], deleted)
        self.assertEqual(deleted.get("topic"), "sessions/main", deleted)
        self.assertEqual(deleted.get("title"), cp_read["observation"]["title"], deleted)

        self.invoke("read", cp_read["ref"], success=False)
        self.invoke("read", "--topic", "sessions/main", success=False)
        self.assert_search_presence("checkpoint-delete-token", "checkpoint-delete-token", present=False,
                                    scope="project")
        self.assertFalse(self.invoke("recall")["checkpoint"])
        self.assertEqual(self.invoke("read", sibling["ref"])["hash"], sibling["hash"])


if __name__ == "__main__":
    unittest.main()
