#!/usr/bin/env python3
"""Hermetic black-box tests for `agent-memory list` (#82).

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
REQUIRED_NOTE_KEYS = {"ref", "topic", "type", "title", "updated_at", "hash"}


class ListTests(unittest.TestCase):
    def setUp(self) -> None:
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.base = Path(self.temp.name).resolve()
        self.root = self.base / "memory"
        self.repo = self.base / "repo-a"
        self.other_repo = self.base / "repo-b"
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

    def run_cli(self, *args: str, cwd: Path | None = None, text: str | None = None,
                env: dict[str, str] | None = None) -> subprocess.CompletedProcess[str]:
        return subprocess.run(
            [sys.executable, str(CLI), *args],
            cwd=cwd or self.repo,
            env=env if env is not None else os.environ.copy(),
            input=text,
            text=True,
            capture_output=True,
            timeout=20,
        )

    def parse_json(self, raw: str, stream: str) -> dict[str, Any]:
        try:
            payload = json.loads(raw)
        except json.JSONDecodeError as exc:
            self.fail(f"Expected JSON on {stream}, got {raw!r}: {exc}")
        self.assertIsInstance(payload, dict, payload)
        return payload

    def invoke(self, *args: str, cwd: Path | None = None, text: str | None = None,
               success: bool = True) -> dict[str, Any]:
        result = self.run_cli(*args, cwd=cwd, text=text)
        self.assertEqual(result.returncode == 0, success, (result.returncode, result.stdout, result.stderr))
        if success:
            self.assertEqual(result.stderr, "", result.stderr)
            return self.parse_json(result.stdout, "stdout")
        self.assertEqual(result.stdout, "", result.stdout)
        return self.parse_json(result.stderr, "stderr")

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
             note_type: str = "decision", cwd: Path | None = None, confirm: bool = True, success: bool = True,
             replace_refs: list[str] | None = None, if_hashes: list[str] | None = None) -> dict[str, Any]:
        args = ["save", "--title", title, "--topic", topic, "--evidence", "Synthetic test case",
                "--type", note_type, "--scope", scope]
        if confirm:
            args.append("--confirm")
        for ref in replace_refs or ():
            args += ["--replace-ref", ref]
        for digest in if_hashes or ():
            args += ["--if-hash", digest]
        return self.invoke(*args, cwd=cwd, text=text, success=success)

    def assert_list_shape(self, payload: dict[str, Any], *, expected_scope: str) -> list[dict[str, Any]]:
        self.assertIn("scope", payload)
        self.assertIn("notes", payload)
        self.assertIn("count", payload)
        self.assertEqual(payload["scope"], expected_scope)
        notes = payload["notes"]
        self.assertIsInstance(notes, list)
        self.assertIsInstance(payload["count"], int)
        self.assertEqual(payload["count"], len(notes))
        for item in notes:
            self.assertIsInstance(item, dict)
            self.assertTrue(REQUIRED_NOTE_KEYS <= set(item.keys()), item)
            self.assertNotIn("content", item)
            self.assertNotIn("body", item)
            self.assertNotIn("observation", item)
            self.assertIsInstance(item["ref"], str)
            self.assertTrue(item["ref"].startswith(f"{expected_scope}:"), item)
            self.assertIsInstance(item["topic"], str)
            self.assertIsInstance(item["type"], str)
            self.assertIsInstance(item["title"], str)
            self.assertIsInstance(item["updated_at"], str)
            self.assertTrue(item["updated_at"], item)
            self.assertIsInstance(item["hash"], str)
            self.assertTrue(item["hash"], item)
        return notes

    def test_empty_stores_return_empty_list_and_create_no_store_dirs(self) -> None:
        proj_info = memory.store_info(self.root, memory.repository(self.repo), "project")
        pers_info = memory.store_info(self.root, memory.repository(self.repo), "personal")
        self.assertFalse(proj_info["directory"].exists())
        self.assertFalse(pers_info["directory"].exists())

        default_payload = self.invoke("list")
        self.assertEqual(self.assert_list_shape(default_payload, expected_scope="project"), [])

        explicit_project = self.invoke("list", "--scope", "project")
        self.assertEqual(self.assert_list_shape(explicit_project, expected_scope="project"), [])

        personal_payload = self.invoke("list", "--scope", "personal")
        self.assertEqual(self.assert_list_shape(personal_payload, expected_scope="personal"), [])

        self.assertFalse(proj_info["directory"].exists())
        self.assertFalse(pers_info["directory"].exists())

    def test_list_schema_values_round_trip_hash_and_no_bodies(self) -> None:
        sentinels = {
            "mux/a": "UNIQUE_BODY_SENTINEL_MUX_ALPHA",
            "git/b": "UNIQUE_BODY_SENTINEL_GIT_BETA",
            "zsh/c": "UNIQUE_BODY_SENTINEL_ZSH_GAMMA",
        }
        s1 = self.save("Mux lane policy", "mux/a", sentinels["mux/a"], note_type="decision")
        s2 = self.save("Git hook discovery", "git/b", sentinels["git/b"], note_type="discovery")
        s3 = self.save("Zsh prompt bugfix", "zsh/c", sentinels["zsh/c"], note_type="bugfix")

        raw = self.run_cli("list")
        self.assertEqual(raw.returncode, 0, (raw.stdout, raw.stderr))
        self.assertEqual(raw.stderr, "", raw.stderr)
        for sentinel in sentinels.values():
            self.assertNotIn(sentinel, raw.stdout)

        payload = self.parse_json(raw.stdout, "stdout")
        notes = self.assert_list_shape(payload, expected_scope="project")
        self.assertEqual(payload["count"], 3)
        self.assertEqual([n["ref"] for n in notes], [s3["ref"], s2["ref"], s1["ref"]])

        by_topic = {n["topic"]: n for n in notes}
        self.assertEqual(set(by_topic.keys()), set(sentinels.keys()))
        for item in by_topic.values():
            full = self.invoke("read", item["ref"])
            obs = full["observation"]
            self.assertEqual(item["ref"], full["ref"])
            self.assertEqual(item["topic"], obs["topic_key"])
            self.assertEqual(item["type"], obs["type"])
            self.assertEqual(item["title"], obs["title"])
            self.assertEqual(item["updated_at"], obs["updated_at"])
            self.assertEqual(item["hash"], full["hash"])

        # The ref and hash returned by `list` must work directly with `save --replace-ref --if-hash`.
        old_mux = by_topic["mux/a"]
        replaced = self.save(
            "Mux lane policy v2",
            "mux/a",
            "UNIQUE_BODY_SENTINEL_MUX_V2",
            note_type="decision",
            replace_refs=[old_mux["ref"]],
            if_hashes=[old_mux["hash"]],
        )
        after = self.invoke("list")
        after_notes = self.assert_list_shape(after, expected_scope="project")
        self.assertEqual(after["count"], 3)
        refs_after = {n["ref"] for n in after_notes}
        self.assertNotIn(old_mux["ref"], refs_after)
        self.assertIn(replaced["ref"], refs_after)
        new_mux = next(n for n in after_notes if n["topic"] == "mux/a")
        self.assertEqual(new_mux["title"], "Mux lane policy v2")
        self.assertNotEqual(new_mux["hash"], old_mux["hash"])

    def test_newest_first_ordering_and_stable_ties(self) -> None:
        n1 = self.save("First saved but newest", "ord/one", "body 1")
        n2 = self.save("Second saved and oldest", "ord/two", "body 2")
        n3 = self.save("Third saved tied middle", "ord/three", "body 3")
        n4 = self.save("Fourth saved tied middle", "ord/four", "body 4")

        info = memory.store_info(self.root, memory.repository(self.repo), "project")
        db = sqlite3.connect(info["directory"] / "data/engram.db")
        try:
            db.execute("UPDATE observations SET updated_at = '2026-12-12 10:00:00' WHERE topic_key = 'ord/one'")
            db.execute("UPDATE observations SET updated_at = '2026-12-10 10:00:00' WHERE topic_key = 'ord/two'")
            db.execute("UPDATE observations SET updated_at = '2026-12-11 10:00:00' WHERE topic_key = 'ord/three'")
            db.execute("UPDATE observations SET updated_at = '2026-12-11 10:00:00' WHERE topic_key = 'ord/four'")
            db.commit()
        finally:
            db.close()

        first_run = self.assert_list_shape(self.invoke("list"), expected_scope="project")
        refs = [n["ref"] for n in first_run]
        self.assertEqual(len(refs), 4)
        self.assertEqual(refs[0], n1["ref"])
        self.assertEqual(set(refs[1:3]), {n3["ref"], n4["ref"]})
        self.assertEqual(refs[3], n2["ref"])

        # Repeated calls must preserve the exact order (stable / deterministic on ties).
        second_run = self.assert_list_shape(self.invoke("list"), expected_scope="project")
        self.assertEqual([n["ref"] for n in second_run], refs)

    def test_scope_and_repository_isolation(self) -> None:
        a1 = self.save("Repo A note", "repo/a-one", "body a", scope="project", cwd=self.repo)
        b1 = self.save("Repo B note", "repo/b-one", "body b", scope="project", cwd=self.other_repo)
        p1 = self.save("Personal pref", "prefs/editor", "body p", scope="personal", note_type="preference")

        a_default = self.assert_list_shape(self.invoke("list", cwd=self.repo), expected_scope="project")
        self.assertEqual([n["ref"] for n in a_default], [a1["ref"]])

        a_explicit = self.assert_list_shape(
            self.invoke("list", "--scope", "project", cwd=self.repo), expected_scope="project"
        )
        self.assertEqual([n["ref"] for n in a_explicit], [a1["ref"]])

        b_project = self.assert_list_shape(
            self.invoke("list", "--scope", "project", cwd=self.other_repo), expected_scope="project"
        )
        self.assertEqual([n["ref"] for n in b_project], [b1["ref"]])

        p_from_a = self.assert_list_shape(
            self.invoke("list", "--scope", "personal", cwd=self.repo), expected_scope="personal"
        )
        p_from_b = self.assert_list_shape(
            self.invoke("list", "--scope", "personal", cwd=self.other_repo), expected_scope="personal"
        )
        self.assertEqual([n["ref"] for n in p_from_a], [p1["ref"]])
        self.assertEqual(p_from_a, p_from_b)

        # Only `project` and `personal` scopes are accepted.
        for bad_scope in ("both", "bogus"):
            bad = self.run_cli("list", "--scope", bad_scope)
            self.assertNotEqual(bad.returncode, 0, (bad_scope, bad.stdout, bad.stderr))
            self.assertEqual(bad.stdout, "", bad.stdout)

    def test_filters_topic_prefix_type_title_contains_and_combinations(self) -> None:
        n_root = self.save("Mux root overview", "mux", "body only alpha", note_type="decision")
        n_lanes = self.save("OBSOLETE: old lane routing", "mux/lanes", "body lanes", note_type="decision")
        n_deep = self.save("Fix obsolete lock wait", "mux/sub/deep", "body deep", note_type="bugfix")
        n_git = self.save("Git hook policy", "git/hooks", "OBSOLETE mentioned only in body", note_type="decision")
        n_other = self.save("Other note about mux", "other/mux", "body other", note_type="discovery")
        p_pref = self.save(
            "Personal Editor Preference", "prefs/editor", "body personal", scope="personal", note_type="preference"
        )
        self.save("Personal Git Note", "git/personal", "body personal git", scope="personal", note_type="config")

        # --topic-prefix
        by_mux = self.assert_list_shape(self.invoke("list", "--topic-prefix", "mux"), expected_scope="project")
        self.assertEqual([n["ref"] for n in by_mux], [n_deep["ref"], n_lanes["ref"], n_root["ref"]])

        by_sub = self.assert_list_shape(self.invoke("list", "--topic-prefix", "mux/sub"), expected_scope="project")
        self.assertEqual([n["ref"] for n in by_sub], [n_deep["ref"]])

        # --type
        by_decision = self.assert_list_shape(self.invoke("list", "--type", "decision"), expected_scope="project")
        self.assertEqual([n["ref"] for n in by_decision], [n_git["ref"], n_lanes["ref"], n_root["ref"]])

        by_bugfix = self.assert_list_shape(self.invoke("list", "--type", "bugfix"), expected_scope="project")
        self.assertEqual([n["ref"] for n in by_bugfix], [n_deep["ref"]])

        by_discovery = self.assert_list_shape(self.invoke("list", "--type", "discovery"), expected_scope="project")
        self.assertEqual([n["ref"] for n in by_discovery], [n_other["ref"]])

        bad_type = self.run_cli("list", "--type", "bogus")
        self.assertNotEqual(bad_type.returncode, 0, (bad_type.stdout, bad_type.stderr))
        self.assertEqual(bad_type.stdout, "", bad_type.stdout)

        # --title-contains (case-insensitive, title only — never matches body-only text)
        by_title_upper = self.assert_list_shape(
            self.invoke("list", "--title-contains", "OBSOLETE"), expected_scope="project"
        )
        by_title_lower = self.assert_list_shape(
            self.invoke("list", "--title-contains", "obsolete"), expected_scope="project"
        )
        self.assertEqual([n["ref"] for n in by_title_upper], [n_deep["ref"], n_lanes["ref"]])
        self.assertEqual([n["ref"] for n in by_title_lower], [n_deep["ref"], n_lanes["ref"]])

        # Combined filters (AND)
        combined = self.assert_list_shape(
            self.invoke("list", "--topic-prefix", "mux", "--type", "decision", "--title-contains", "obsolete"),
            expected_scope="project",
        )
        self.assertEqual([n["ref"] for n in combined], [n_lanes["ref"]])

        # Combined filters with no matches
        empty_match = self.invoke("list", "--topic-prefix", "mux", "--type", "discovery")
        self.assertEqual(self.assert_list_shape(empty_match, expected_scope="project"), [])

        # Filters on personal scope
        personal_filtered = self.assert_list_shape(
            self.invoke(
                "list", "--scope", "personal", "--topic-prefix", "prefs",
                "--type", "preference", "--title-contains", "editor",
            ),
            expected_scope="personal",
        )
        self.assertEqual([n["ref"] for n in personal_filtered], [p_pref["ref"]])

    def test_checkpoints_excluded_by_default_and_included_with_flag(self) -> None:
        d1 = self.save("Durable note one", "ops/one", "durable body 1")
        cp_main = self.invoke("checkpoint", text="## Goal\nCheckpoint on main.\n")
        self.assertEqual(cp_main["topic"], "sessions/main")

        subprocess.run(["git", "-C", str(self.repo), "checkout", "-q", "-b", "feat/list-check"],
                       check=True, capture_output=True)
        cp_branch = self.invoke("checkpoint", text="## Goal\nCheckpoint on feature branch.\n")
        self.assertEqual(cp_branch["topic"], "sessions/feat/list-check")
        d2 = self.save("Durable note two", "ops/two", "durable body 2")

        default_notes = self.assert_list_shape(self.invoke("list"), expected_scope="project")
        self.assertEqual([n["ref"] for n in default_notes], [d2["ref"], d1["ref"]])
        self.assertFalse(any(n["topic"].startswith("sessions/") for n in default_notes))
        self.assertFalse(any(n["type"] == "session_summary" for n in default_notes))

        # Filtering by sessions prefix without --include-checkpoints still excludes checkpoints.
        sessions_default = self.invoke("list", "--topic-prefix", "sessions")
        self.assertEqual(self.assert_list_shape(sessions_default, expected_scope="project"), [])

        # With --include-checkpoints, both checkpoints appear and round-trip through `read`.
        with_cp = self.assert_list_shape(self.invoke("list", "--include-checkpoints"), expected_scope="project")
        self.assertEqual(len(with_cp), 4)
        topics = {n["topic"] for n in with_cp}
        self.assertEqual(topics, {"ops/one", "ops/two", "sessions/main", "sessions/feat/list-check"})

        only_cp = self.assert_list_shape(
            self.invoke("list", "--include-checkpoints", "--topic-prefix", "sessions"),
            expected_scope="project",
        )
        self.assertEqual(len(only_cp), 2)
        for item in only_cp:
            self.assertEqual(item["type"], "session_summary")
            full = self.invoke("read", item["ref"])
            self.assertEqual(item["hash"], full["hash"])
            self.assertEqual(item["topic"], full["observation"]["topic_key"])

    def test_soft_deleted_notes_excluded_and_multi_note_topics_listed(self) -> None:
        active = self.save("Active note", "state/active", "active body")
        self.save("Soft deleted note", "state/deleted", "deleted body")

        info = memory.store_info(self.root, memory.repository(self.repo), "project")
        db = sqlite3.connect(info["directory"] / "data/engram.db")
        try:
            db.execute("UPDATE observations SET deleted_at = '2026-01-01 00:00:00' WHERE topic_key = 'state/deleted'")
            db.commit()
        finally:
            db.close()

        notes = self.assert_list_shape(self.invoke("list"), expected_scope="project")
        self.assertEqual([n["ref"] for n in notes], [active["ref"]])

        # An interrupted replacement leaves two active rows on the same topic: both appear.
        fail_marker = info["directory"] / "data/fail-delete"
        current = self.invoke("read", "--topic", "state/active")
        fail_marker.touch()
        try:
            self.save(
                "Active note v2", "state/active", "active body v2",
                replace_refs=[current["ref"]], if_hashes=[current["hash"]], success=False,
            )
        finally:
            fail_marker.unlink(missing_ok=True)

        both = self.assert_list_shape(self.invoke("list"), expected_scope="project")
        self.assertEqual(len(both), 2)
        self.assertEqual({n["topic"] for n in both}, {"state/active"})
        self.assertEqual(len({n["ref"] for n in both}), 2)

    def test_no_cap_below_500(self) -> None:
        self.save("Bulk note 000", "bulk/note-000", "bulk body 000", note_type="discovery")
        info = memory.store_info(self.root, memory.repository(self.repo), "project")
        db = sqlite3.connect(info["directory"] / "data/engram.db")
        try:
            db.execute("UPDATE observations SET updated_at = '2026-12-01 00:00:00' WHERE topic_key = 'bulk/note-000'")
            rows = [
                (
                    info["project"],
                    "project",
                    "discovery",
                    f"Bulk note {i:03d}",
                    f"bulk body {i:03d}",
                    f"bulk/note-{i:03d}",
                    1,
                    f"2026-12-01 {i // 60:02d}:{i % 60:02d}:00",
                    None,
                    f"obs-bulk-{i:03d}",
                )
                for i in range(1, 500)
            ]
            db.executemany(
                "INSERT INTO observations(project,scope,type,title,content,topic_key,revision_count,"
                "updated_at,deleted_at,sync_id) VALUES(?,?,?,?,?,?,?,?,?,?)",
                rows,
            )
            db.commit()
        finally:
            db.close()

        payload = self.invoke("list")
        notes = self.assert_list_shape(payload, expected_scope="project")
        self.assertEqual(payload["count"], 500)
        self.assertEqual(len(notes), 500)
        self.assertEqual(len({n["ref"] for n in notes}), 500)
        self.assertEqual(notes[0]["topic"], "bulk/note-499")
        self.assertEqual(notes[-1]["topic"], "bulk/note-000")

    def test_read_only_leaves_stores_and_sync_state_unchanged(self) -> None:
        self.save("Project readonly note", "ro/project", "project body")
        self.save("Personal readonly note", "ro/personal", "personal body", scope="personal")

        proj_dir = memory.store_info(self.root, memory.repository(self.repo), "project")["directory"]
        pers_dir = memory.store_info(self.root, memory.repository(self.repo), "personal")["directory"]

        def snapshot(directory: Path) -> dict[str, tuple[int, int, bytes] | None]:
            return {
                str(path.relative_to(directory)): (
                    (path.stat().st_size, path.stat().st_mtime_ns, path.read_bytes())
                    if path.is_file()
                    else None
                )
                for path in sorted(directory.rglob("*"))
            }

        before_proj = snapshot(proj_dir)
        before_pers = snapshot(pers_dir)
        self.assertIn("data/engram.db", before_proj)
        self.assertIn("data/engram.db", before_pers)

        self.assertEqual(self.invoke("list")["count"], 1)
        self.assertEqual(self.invoke("list", "--scope", "personal")["count"], 1)
        self.assertEqual(self.invoke("list", "--include-checkpoints")["count"], 1)
        self.assertEqual(
            self.invoke("list", "--topic-prefix", "ro", "--type", "decision", "--title-contains", "readonly")["count"],
            1,
        )

        self.assertEqual(snapshot(proj_dir), before_proj)
        self.assertEqual(snapshot(pers_dir), before_pers)
        self.assertFalse((self.root / "sync-state").exists())
        self.assertFalse((self.root / "sync.lock").exists())

    def test_outside_git_and_uninitialized_home(self) -> None:
        seed = self.save("Seed note", "edge/seed", "seed body")
        self.assertEqual([n["ref"] for n in self.assert_list_shape(self.invoke("list"), expected_scope="project")],
                         [seed["ref"]])

        # Outside any Git repository: default project scope must fail with JSON error on stderr.
        outside = self.invoke("list", cwd=self.base, success=False)
        self.assertIn("error", outside)

        # Uninitialized memory home: must never create the home directory or leak notes.
        fresh_home = self.base / "fresh-engram-home"
        env = {**os.environ, "PI_ENGRAM_HOME": str(fresh_home)}
        res = self.run_cli("list", env=env)
        self.assertFalse(fresh_home.exists())
        if res.returncode == 0:
            self.assertEqual(res.stderr, "", res.stderr)
            payload = self.parse_json(res.stdout, "stdout")
            self.assertEqual(payload.get("notes", []), [])
        else:
            self.assertEqual(res.stdout, "", res.stdout)
            payload = self.parse_json(res.stderr, "stderr")
            self.assertIn("error", payload)

    def test_disabled_repo_and_foreign_scope_refusal(self) -> None:
        seed = self.save("Visible project note", "safety/one", "safety body")
        self.assertEqual([n["ref"] for n in self.assert_list_shape(self.invoke("list"), expected_scope="project")],
                         [seed["ref"]])

        # Disabled repository: must not list the repository's notes.
        self.invoke("disable", "--confirm")
        disabled = self.run_cli("list")
        self.assertNotIn("Visible project note", disabled.stdout)
        if disabled.returncode == 0:
            self.assertEqual(disabled.stderr, "", disabled.stderr)
            payload = self.parse_json(disabled.stdout, "stdout")
            self.assertIs(payload.get("enabled"), False)
            self.assertNotIn("notes", payload)
        else:
            self.assertEqual(disabled.stdout, "", disabled.stdout)
            payload = self.parse_json(disabled.stderr, "stderr")
            self.assertIn("error", payload)

        # Re-enabled repository sees its note again.
        self.invoke("enable", "--confirm")
        self.assertEqual(self.invoke("list")["count"], 1)

        # Foreign-scope row injected into the project SQLite DB must be refused without disclosure.
        info = memory.store_info(self.root, memory.repository(self.repo), "project")
        db = sqlite3.connect(info["directory"] / "data/engram.db")
        try:
            db.execute(
                "INSERT INTO observations(project,scope,type,title,content,topic_key,revision_count,"
                "updated_at,deleted_at,sync_id) VALUES(?,?,?,?,?,?,?,?,?,?)",
                (
                    info["project"],
                    "personal",
                    "decision",
                    "FOREIGN_SCOPE_LEAK",
                    "foreign body",
                    "foreign/leak",
                    1,
                    "2026-12-12 12:00:00",
                    None,
                    "obs-foreign-1",
                ),
            )
            db.commit()
        finally:
            db.close()

        foreign_err = self.invoke("list", success=False)
        self.assertIn("error", foreign_err)
        self.assertNotIn("FOREIGN_SCOPE_LEAK", json.dumps(foreign_err))


if __name__ == "__main__":
    unittest.main()
