#!/usr/bin/env python3
"""Hermetic package/CLI regressions; fixture core only, no network/model/user state."""
from __future__ import annotations

import contextlib
import hashlib
import io
import json
import os
import shutil
import sqlite3
import subprocess
import sys
import tarfile
import tempfile
import time
import unittest
from datetime import datetime, timedelta, timezone
from pathlib import Path
from unittest.mock import patch

from engram_fixture import Memory

REPO = Path(__file__).resolve().parents[3]
PACKAGE = REPO / "pi-packages/pi-engram-memory"
# The package's cli/ is assembled from tools/engram/lib, its skill from skills/engram-memory (#174).
LIB = REPO / "tools/engram/lib"
CLI = LIB / "engram_memory.py"
memory = Memory()

FIXTURE_CORE = r'''
import json,os,pathlib,sqlite3,sys
assert os.environ['ENGRAM_CLOUD_AUTOSYNC']=='0'
assert os.environ['ENGRAM_NO_UPDATE_CHECK']=='1'
assert 'ENGRAM_URL' not in os.environ and 'OPENAI_API_KEY' not in os.environ
args=sys.argv[1:]; command=args[0]
def option(name,default=None):
 return args[args.index(name)+1] if name in args else default
project=option('--project'); scope=option('--scope','project')
file=pathlib.Path(os.environ['ENGRAM_DATA_DIR'])/'engram.db'
db=sqlite3.connect(file);db.row_factory=sqlite3.Row
db.executescript('CREATE TABLE IF NOT EXISTS observations (id INTEGER PRIMARY KEY, project TEXT, scope TEXT, type TEXT, title TEXT, content TEXT, topic_key TEXT, revision_count INTEGER, updated_at TEXT, deleted_at TEXT, sync_id TEXT); CREATE TABLE IF NOT EXISTS user_prompts (id INTEGER);')
stamp=lambda: 'fixture-%03d'%(db.execute('SELECT count(*) FROM observations').fetchone()[0])
if command=='save':
 title,content=args[args.index('--')+1:];topic=option('--topic')
 old=db.execute('SELECT id FROM observations WHERE topic_key=? AND project=? AND scope=? AND deleted_at IS NULL',(topic,project,scope)).fetchone()  # the core upserts onto the active row only
 if old: db.execute('UPDATE observations SET title=?, content=?, revision_count=revision_count+1 WHERE id=?',(title,content,old['id']))
 else: db.execute('INSERT INTO observations(project,scope,type,title,content,topic_key,revision_count,updated_at,sync_id) VALUES(?,?,?,?,?,?,1,?,?)',(project,scope,option('--type'),title,content,topic,stamp(),'obs-%s'%os.urandom(8).hex()))
 db.commit();print('Memory saved')
elif command=='import':
 for row in json.loads(pathlib.Path(args[1]).read_text())['observations']:
  db.execute('INSERT INTO observations(project,scope,type,title,content,topic_key,revision_count,updated_at,sync_id) VALUES(?,?,?,?,?,?,?,?,?)',(row['project'],row['scope'],row['type'],row['title'],row['content'],row['topic_key'],row['revision_count'],stamp(),row['sync_id']))
 db.commit();print('Imported')
elif command=='delete':
 if (file.parent/'fail-delete').exists(): sys.exit(5)  # a run killed between the import and the delete
 db.execute('DELETE FROM observations WHERE id=?' if '--hard' in args else "UPDATE observations SET deleted_at='x' WHERE id=?",(int(args[1]),))
 db.commit();print('Observation deleted')
elif command=='export':
 rows=[dict(r) for r in db.execute('SELECT * FROM observations WHERE project=?',(project,))]
 if not rows:  # the real core rejects a scoped export of a project with no rows
  other=(file.parent/'other-project').exists()
  sys.stderr.write('engram: unknown project: %s\n'%('someone-else' if other else project));sys.exit(1)
 pathlib.Path(args[1]).write_text(json.dumps({'observations':rows}));print('Exported')
elif command in ('search','context'):
 rows=list(db.execute('SELECT * FROM observations WHERE project=? AND scope=?',(project,scope)))
 query=args[1] if command=='search' else ''
 for r in rows:
  if not query or query in r['content'] or query in r['title'] or query in (r['topic_key'] or ''): print(f"#{r['id']} {r['title']}: {r['content'][:300]}")
elif command=='obsidian-export':
 vault=pathlib.Path(option('--vault'));vault.mkdir(exist_ok=True)
 (vault/'fixture.md').write_text('fixture export')
 print('exported')
else: raise RuntimeError(command)
db.close()
'''


class MemoryPackageTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.base = Path(self.temp.name).resolve()
        self.root = self.base / "memory"
        self.a, self.b = self.base / "repo-a", self.base / "repo-b"
        for repo in (self.a, self.b):
            repo.mkdir()
            subprocess.run(["git", "init", "-q", str(repo)], check=True, capture_output=True)
        self.environment = patch.dict(os.environ, {"PI_ENGRAM_HOME": str(self.root)})
        self.environment.start()
        self.addCleanup(self.environment.stop)

    def invoke(self, *args, cwd=None, text=None, success=True):
        result = subprocess.run([sys.executable, str(CLI), *args], cwd=cwd or self.a,
                                env=os.environ.copy(), input=text, text=True, capture_output=True, timeout=20)
        self.assertEqual(result.returncode == 0, success, (result.stdout, result.stderr))
        return json.loads(result.stdout if success else result.stderr)

    def fake_install(self):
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

    def save(self, title="project fact", text="project-only marker", scope="project", cwd=None, success=True, **extra):
        args = ["save", "--title", title, "--topic", extra.pop("topic", "fixture/topic"),
                "--evidence", "Explicit synthetic user request", "--type", "decision", "--confirm", "--scope", scope]
        for key, value in extra.items():
            args += ["--" + key.replace("_", "-"), value]
        return self.invoke(*args, cwd=cwd, text=text, success=success)

    def test_save_body_errors_name_stdin_and_sizes(self):
        self.fake_install()
        args = ("save", "--title", "fixture", "--topic", "fixture/topic", "--evidence", "Synthetic request")
        # Nothing piped from a non-interactive caller: explicit, and before --confirm.
        for confirm in ((), ("--confirm",)):
            error = self.invoke(*args, *confirm, text="", success=False)["error"]
            self.assertIn("Missing note text", error)
            self.assertIn("--evidence is only its source", error)
        error = self.invoke(*args, "--confirm", text="x" * 4001, success=False)["error"]
        self.assertIn("got 4001 bytes", error)
        note = self.base / "note.txt"
        note.write_text("note from file")
        self.assertIn("Memory saved", self.invoke(*args, "--confirm", "--text-file", str(note))["result"])
        dash = ("save", "--title", "fixture dash", "--topic", "fixture/dash", "--evidence", "Synthetic request")
        self.assertIn("Memory saved", self.invoke(*dash, "--confirm", "--text-file", "-",
                                                  text="note from stdin dash")["result"])
        error = self.invoke(*args, "--confirm", "--text-file", str(self.base / "missing.txt"), success=False)["error"]
        self.assertIn("Cannot read --text-file", error)
        help_text = subprocess.run([sys.executable, str(CLI), "save", "--help"], capture_output=True, text=True).stdout
        self.assertIn("read from stdin", help_text)
        self.assertIn("not the note body", " ".join(help_text.split()))

    def test_non_git_and_unregistered_operations_have_no_side_effect(self):
        status = self.invoke("status", cwd=self.base)
        self.assertFalse(status["enabled"])
        self.assertIsNone(status["repository"])
        for command in (("search", "test"), ("context",), ("read", "personal:1"), ("enable", "--confirm")):
            self.invoke(*command, cwd=self.base, success=False)
        (self.a / ".engram").mkdir()
        (self.a / ".engram/config.json").write_text('{"enabled":true}')
        self.invoke("search", "test", success=False)
        self.invoke("enable", success=False)
        self.assertFalse(self.root.exists())

    def test_on_by_default_silent_outside_git_before_install_and_when_disabled(self):
        for cwd in (self.base, self.a):
            self.assertEqual(self.invoke("recall", cwd=cwd), {"enabled": False})
            self.assertEqual(self.invoke("checkpoint", cwd=cwd, text="## Goal\nx"), {"enabled": False})
        self.assertFalse(self.root.exists())
        self.fake_install()
        self.assertEqual(self.invoke("recall", cwd=self.base), {"enabled": False})
        self.assertTrue(self.invoke("status")["enabled"])
        self.assertTrue(self.invoke("recall")["enabled"])  # no opt-in step
        self.invoke("disable", "--confirm")
        self.assertEqual(self.invoke("recall"), {"enabled": False})
        self.assertEqual(self.invoke("checkpoint", text="## Goal\nx"), {"enabled": False})
        self.invoke("search", "x", success=False)
        self.assertTrue(self.invoke("recall", cwd=self.b)["enabled"])  # opt-out is per repository

    def test_recall_context_is_protocol_plus_digest_or_empty_fallback(self):
        """The hooks inject recall's `context` verbatim: the protocol names agent-memory, then the digest."""
        self.fake_install()
        empty = self.invoke("recall")
        self.assertIn("context", empty)
        self.assertEqual(memory.PROTOCOL.splitlines()[0],
                         "Engram project memory is active here (rules: skill `engram-memory`).")
        self.assertIn('run `agent-memory search "<terms>"`', memory.PROTOCOL)
        self.assertNotIn("pi-memory", memory.PROTOCOL)
        self.assertIn("save it to project scope without being asked.", memory.PROTOCOL)
        self.assertIn("- Verify the paths, commands and state a note names before relying on it.", memory.PROTOCOL)
        self.assertEqual(empty["notes"], 0)
        self.assertEqual(empty["text"], "")  # unchanged for Pi, which formats text itself
        self.assertEqual(empty["context"], f"{memory.PROTOCOL}\n\nNo notes saved yet for this repository.")
        self.assertEqual(memory.EMPTY_RECALL, "No notes saved yet for this repository.")
        self.save("context fact", "context marker", topic="context/fact")
        result = self.invoke("recall")
        self.assertIn("context fact (project:1", result["text"])
        self.assertEqual(result["context"], f"{memory.PROTOCOL}\n\n{result['text'].strip()}")

    def test_errors_name_the_agent_memory_command(self):
        self.assertIn("`agent-memory install`", self.invoke("search", "x", success=False)["error"])
        self.fake_install()
        self.invoke("disable", "--confirm")
        error = self.invoke("search", "x", success=False)["error"]
        self.assertIn("`agent-memory enable --confirm`", error)
        self.assertNotIn("pi-memory", error)

    def test_checkpoint_condenses_redacts_and_upserts_per_branch(self):
        self.fake_install()
        self.invoke("enable", "--confirm")
        subprocess.run(["git", "-C", str(self.a), "checkout", "-q", "-b", "Feat/Branch_X.1"], check=True)
        summary = ("## Goal\nShip the feature.\n\n## Key Decisions\n- Use native compaction.\n"
                   "\n## Noise\n" + "irrelevant " * 2000 + "\n\n## Next Steps\n1. token=abcdefgh12345678 then test\n")
        first = self.invoke("checkpoint", text=summary)
        self.assertEqual(first["topic"], "sessions/feat/branch_x-1")
        self.assertFalse(first["replaced"])
        second = self.invoke("checkpoint", text=summary.replace("Ship", "Finish"))
        self.assertTrue(second["replaced"])
        note = self.invoke("read", "--topic", "sessions/feat/branch_x-1")["observation"]
        self.assertEqual(note["type"], "session_summary")
        self.assertEqual(note["id"], 2)  # a new observation: an in-place update would not reach other machines
        self.assertIn("Finish the feature", note["content"])
        self.assertIn("Use native compaction", note["content"])
        self.assertNotIn("irrelevant", note["content"])
        self.assertNotIn("abcdefgh12345678", note["content"])
        self.assertIn("[redacted]", note["content"])
        self.assertLessEqual(len(note["content"].encode()), memory.CHECKPOINT_LIMIT + 400)
        # Model-written checkpoints (Codex) use the short headings from the skill.
        self.invoke("checkpoint", text="## Goal\nG\n\n## Decisions\nshort-decision\n\n## Constraints\nshort-constraint\n")
        content = self.invoke("read", "--topic", "sessions/feat/branch_x-1")["observation"]["content"]
        self.assertIn("short-decision", content)
        self.assertIn("short-constraint", content)
        self.assertNotIn("Pi compaction", content)
        self.invoke("checkpoint", text="## Goal\n" + "y" * 50000)
        self.assertLessEqual(len(self.invoke("read", "--topic", "sessions/feat/branch_x-1")["observation"]["content"].encode()), memory.CHECKPOINT_LIMIT + 400)
        # Ordinary saves cannot write into the reserved checkpoint namespace.
        self.save(topic="sessions/feat/branch_x-1", success=False)

    def test_recall_is_bounded_and_prefers_branch_checkpoint(self):
        self.fake_install()
        self.invoke("enable", "--confirm")
        for index in range(60):
            self.save(f"decision {index}", f"durable marker {index}\nsecond line", topic=f"area/topic-{index}")
        self.save("personal pref", "personal marker", "personal", topic="prefs/one")
        self.invoke("checkpoint", text="<analysis>\n## Goal\nbranch goal marker\n## Progress\nexcerpt marker")
        result = self.invoke("recall")
        self.assertTrue(result["enabled"])
        self.assertTrue(result["checkpoint"])
        self.assertLessEqual(len(result["text"].encode()), memory.RECALL_BUDGET + 8)
        # A fresh start gets the checkpoint by reference: its first line and the read command, no body.
        self.assertTrue(result["text"].startswith("Last checkpoint for this branch (project:"), result["text"])
        self.assertIn("): branch goal marker\nFull text: `agent-memory read project:", result["text"])
        self.assertNotIn("excerpt marker", result["text"])
        resumed = self.invoke("recall", "--source", "resume")["text"]  # a resume adds a few lines of body
        self.assertIn("branch goal marker", resumed)
        self.assertIn("\nexcerpt marker\n", resumed)
        self.assertNotIn("Session checkpoint. Repository", resumed)
        now = datetime(2026, 12, 1, 12, 0, tzinfo=timezone.utc)
        self.assertEqual([memory.age(stamp, now) for stamp in ("2026-12-01 11:15:00", "2026-11-30 09:00:00",
                          "2026-11-20 12:00:00", "fixture-001")], ["45m ago", "27h ago", "11d ago", ""])
        compacted = self.invoke("recall", "--source", "compact")["text"]  # the summary is already in context
        self.assertNotIn("branch goal marker", compacted)
        self.assertIn("Full text: `agent-memory read project:", compacted)
        self.assertIn("decision 59 (project:", result["text"])
        self.assertNotIn("second line", result["text"])
        notes = result["text"].split("newest first", 1)[1].splitlines()[1:]
        self.assertTrue(notes and all(line.startswith("- [") for line in notes), notes)
        self.assertEqual(result["notes"], 61)
        other = self.invoke("recall", cwd=self.b)
        self.assertEqual(other["notes"], 1)  # only the shared personal note
        self.assertNotIn("decision 59", other["text"])
        self.assertIn("personal pref", other["text"])

    def test_registry_opt_out_and_personal_visibility(self):
        self.fake_install()
        self.invoke("enable", "--confirm")
        self.save()
        self.save("personal fact", "personal-only marker", "personal")
        text = json.dumps(self.invoke("search", "marker"))
        self.assertIn("project-only marker", text)
        self.assertIn("personal-only marker", text)
        self.assertEqual(self.invoke("read", "personal:1")["observation"]["title"], "personal fact")
        other = json.dumps(self.invoke("search", "marker", cwd=self.b))
        self.assertNotIn("project-only marker", other)
        self.assertIn("personal-only marker", other)
        self.invoke("read", "project:1", cwd=self.b, success=False)
        self.invoke("disable", "--confirm")
        self.invoke("read", "personal:1", success=False)
        self.invoke("enable", "--confirm")
        self.assertEqual(self.invoke("read", "project:1")["observation"]["title"], "project fact")
        personal = self.invoke("read", "personal:1")["observation"]["content"]
        self.assertNotIn(str(self.a), personal)
        self.assertNotIn("Branch:", personal)
        self.assertNotIn("Repository:", personal)

    def test_full_read_and_stale_topic_replacement(self):
        self.fake_install()
        self.invoke("enable", "--confirm")
        first = self.save(text="Long marker " + "x" * 1000)
        self.assertEqual(first["ref"], "project:1")
        row = self.invoke("read", "project:1")
        self.assertIn("x" * 1000, row["observation"]["content"])
        self.assertEqual(self.invoke("read", "--topic", "fixture/topic"), row)
        existing = self.invoke("save", "--title", "new", "--topic", "fixture/topic", "--evidence", "fixture", "--type",
                               "decision", "--confirm", text="new", success=False)["error"]
        self.assertIn("Topic fixture/topic exists (project:1)", existing)
        # A replacement is a new observation (it reaches other machines, see test_engram_sync): a new ref.
        new = self.save(text="Updated marker", replace_ref=row["ref"], if_hash=row["hash"])
        self.assertEqual((new["ref"], new["replaced"]), ("project:2", ["project:1"]))
        self.assertIn("refs change when a note is replaced", self.invoke("read", "project:1", success=False)["error"])
        current = self.invoke("read", "--topic", "fixture/topic")
        self.assertEqual(current["ref"], "project:2")
        self.assertIn("Updated marker", current["observation"]["content"])
        self.assertIn("#2", json.dumps(self.invoke("search", "fixture/topic", "--scope", "project")))
        # The old ref and hash are stale: refused, named, never matched by topic alone.
        stale = self.save(text="stale", replace_ref=row["ref"], if_hash=row["hash"], success=False)["error"]
        self.assertIn("--replace-ref project:1 is not a current note of topic fixture/topic (now project:2)", stale)
        changed = self.save(text="stale", replace_ref=current["ref"], if_hash=row["hash"], success=False)["error"]
        self.assertIn("--if-hash does not match project:2", changed)
        typed = self.invoke("save", "--title", "t", "--topic", "fixture/topic", "--evidence", "fixture", "--type",
                            "pattern", "--replace-ref", current["ref"], "--if-hash", current["hash"], "--confirm",
                            text="typed", success=False)["error"]
        self.assertIn("a replacement keeps the type", typed)
        gone = self.save(text="x", topic="fixture/gone", replace_ref="project:9", if_hash="0", success=False)["error"]
        self.assertIn("holds no note any more", gone)
        self.invoke("read", "../personal:1", success=False)
        self.assertIn("No project note has topic", self.invoke("read", "--topic", "fixture/none", success=False)["error"])

    def test_an_interrupted_replacement_keeps_both_versions_and_the_next_one_replaces_them(self):
        self.fake_install()
        self.invoke("enable", "--confirm")
        self.save(text="version one")
        row = self.invoke("read", "--topic", "fixture/topic")
        # The new version is saved first (imported beside the old one), then the old one deleted: a run
        # killed in between (here a failing delete) loses nothing.
        info = memory.store_info(self.root, memory.repository(self.a), "project")
        (info["directory"] / "work/replace-killed/store").mkdir(parents=True)  # a scratch store a kill left
        (info["directory"] / "data/fail-delete").touch()
        error = self.save(text="version two", replace_ref=row["ref"], if_hash=row["hash"], success=False)["error"]
        self.assertIn("The new version is saved as project:2, but removing project:1 failed", error)
        (info["directory"] / "data/fail-delete").unlink()
        self.assertEqual(list((info["directory"] / "work").iterdir()), [])  # removed, and this run's own too
        both = self.invoke("read", "--topic", "fixture/topic")
        self.assertEqual([note["ref"] for note in both["notes"]], ["project:1", "project:2"])
        self.assertEqual([note["observation"]["content"].split("\n")[0] for note in both["notes"]],
                         ["version one", "version two"])
        several = self.save(text="three", replace_ref="project:2", if_hash=both["notes"][1]["hash"], success=False)
        self.assertIn("holds 2 notes (project:1, project:2)", several["error"])
        args = []
        for note in both["notes"]:
            args += ["--replace-ref", note["ref"], "--if-hash", note["hash"]]
        done = self.invoke("save", "--title", "t", "--topic", "fixture/topic", "--evidence", "fixture", "--type",
                           "decision", *args, "--confirm", text="version three")
        self.assertEqual(done["replaced"], ["project:1", "project:2"])
        last = self.invoke("read", "--topic", "fixture/topic")
        self.assertEqual(last["ref"], done["ref"])
        self.assertTrue(last["observation"]["content"].startswith("version three"))

    def test_backup_restore_is_consistent_scoped_and_non_overwriting(self):
        self.fake_install()
        self.invoke("enable", "--confirm")
        self.save()
        saved = self.invoke("backup")
        backup = Path(saved["path"])
        self.assertEqual(backup.stat().st_mode & 0o777, 0o600)
        self.invoke("restore", saved["backup_id"], "--confirm", success=False)
        self.invoke("enable", "--confirm", cwd=self.b)
        self.invoke("restore", saved["backup_id"], "--confirm", cwd=self.b, success=False)
        self.invoke("restore", saved["backup_id"], "--scope", "personal", "--confirm", success=False)
        info = memory.store_info(self.root, memory.repository(self.a), "project")
        (info["directory"] / "data/engram.db").unlink()  # Disposable fixture only.
        self.invoke("restore", saved["backup_id"], success=False)
        self.invoke("restore", saved["backup_id"], "--confirm")
        self.assertEqual(self.invoke("read", "project:1")["observation"]["title"], "project fact")

    def test_portable_copy_and_no_credentials_forwarded(self):
        self.fake_install()
        package = self.base / "outside-checkout/package"
        shutil.copytree(PACKAGE, package)
        shutil.copytree(LIB, package / "cli", ignore=shutil.ignore_patterns("__pycache__"))
        shutil.copytree(REPO / "skills/engram-memory", package / "skills/engram-memory")
        script = package / "cli/engram_memory.py"
        subprocess.run([sys.executable, str(script), "enable", "--confirm"], cwd=self.a, env=os.environ.copy(), check=True, capture_output=True)
        with patch.dict(os.environ, {"ENGRAM_URL": "https://foreign.invalid", "OPENAI_API_KEY": "never-forward-987", "ENGRAM_CLOUD_AUTOSYNC": "1"}):
            self.save()
            self.invoke("context")
        settings = json.loads((PACKAGE / "package.json").read_text())
        self.assertEqual(settings["pi"]["extensions"], ["./extensions/engram.ts"])
        self.assertEqual(settings["pi"]["skills"], ["./skills"])
        # The extension resolves the CLI relative to itself, so a portable copy works.
        self.assertIn('"../cli/engram_memory.py"', (package / "extensions/engram.ts").read_text())
        self.assertTrue(settings["private"])
        self.assertNotIn("publishConfig", settings)
        self.assertFalse((self.root / "personal").exists())

    def test_git_identity_is_not_overridden_and_worktrees_share(self):
        with patch.dict(os.environ, {"GIT_DIR": str(self.b / ".git"), "GIT_CONFIG_COUNT": "99"}):
            repo = memory.repository(self.a)
        self.assertEqual(repo["common_dir"], str(self.a / ".git"))
        self.assertIsNone(repo["commit"])
        def answers(cwd, *args, optional=False):
            if "--git-common-dir" in args:
                return str(self.a / ".git")
            if "--show-toplevel" in args:
                return str(cwd)
            if "worktree" in args:
                return f"worktree {self.a}\0\0worktree {self.b}\0\0"
            return "fixture"
        with memory.patched("git", side_effect=answers):
            self.assertEqual(memory.repository(self.a)["id"], memory.repository(self.b)["id"])

    def test_storage_and_registry_mismatch_fail_closed(self):
        self.root.mkdir()
        (self.root / "engram.db").write_text("unrelated")
        self.invoke("enable", "--confirm", success=False)
        self.assertEqual((self.root / "engram.db").read_text(), "unrelated")
        with patch.dict(os.environ, {"PI_ENGRAM_HOME": str(self.a / "new-memory")}):
            self.invoke("enable", "--confirm", success=False)
            self.assertFalse((self.a / "new-memory").exists())
        shutil.rmtree(self.root)
        self.fake_install()
        self.invoke("enable", "--confirm")
        path = self.root / "repositories.json"
        data = memory.registry(self.root)
        data["repositories"]["foreign"] = {"common_dir": str(self.b / ".git"), "enabled": True}
        memory.atomic_json(path, data)
        self.invoke("search", "anything", success=False)

    def test_foreign_git_metadata_and_bare_storage_refused_even_for_install(self):
        bare = self.base / "bare.git"
        subprocess.run(["git", "init", "--bare", "-q", str(bare)], check=True, capture_output=True)
        for parent in (self.b / ".git", bare):
            target = parent / "private-memory"
            with patch.dict(os.environ, {"PI_ENGRAM_HOME": str(target)}), \
                    patch.object(memory.urllib.request, "urlopen", side_effect=AssertionError("No downloads")) as download:
                with self.assertRaisesRegex(ValueError, "outside every Git"):
                    memory.execute(memory.parser().parse_args(["install"]), self.base)
                with self.assertRaisesRegex(ValueError, "outside every Git"):
                    memory.execute(memory.parser().parse_args(["enable", "--confirm"]), self.a)
                download.assert_not_called()
                self.assertFalse(target.exists())

    def test_symlink_tamper_and_core_version_drift(self):
        self.fake_install()
        self.invoke("enable", "--confirm")
        (self.root / "personal").symlink_to(self.base / "absent")
        self.invoke("read", "personal:1", success=False)
        (self.root / "personal").unlink()
        self.save()
        info = memory.store_info(self.root, memory.repository(self.a), "project")
        marker = info["directory"] / "store.json"
        data = memory.read_json(marker)
        data["core_version"] = "99.0.0"
        memory.atomic_json(marker, data)
        self.invoke("context", success=False)
        binary, _ = memory.verified_binary(self.root)
        binary.write_bytes(b"changed")
        self.invoke("install", success=False)

    def test_secret_gate_and_confirmation(self):
        self.fake_install()
        self.invoke("enable", "--confirm")
        for text in ("token=synthetic", "https://user:pass@host", "<private>text</private>", "ghp_" + "A" * 36):
            rejected = self.invoke("save", "--title", "fixture", "--topic", "fixture/topic", "--evidence", "fixture", "--confirm", text=text, success=False)
            self.assertNotIn(text, rejected["error"])
        self.invoke("save", "--title", "fixture", "--topic", "fixture/topic", "--evidence", "fixture", text="allowed text", success=False)
        self.invoke("search", "--", "--all", success=False)
        self.assertFalse((self.root / "personal").exists())

    def test_redact_forms_and_linear_time(self):
        """Every credential form stays masked; a long run of scheme or JWT characters is linear."""
        for text, expected in (
            ("see https://user:pass@host/x", "see [redacted]host/x"),
            ("Postgres+SSL://fixture:p%40ss%3Aw@db:5432", "[redacted]db:5432"),
            ("git.ssh-x://u:p:q@h", "[redacted]h"),
            ("redis://u:pw@[::1]:6379", "[redacted][::1]:6379"),
            ("1+http://u:p@h", "1+[redacted]h"),  # the scheme starts at its first letter
            ("jwt-eyJhbGc.eyJzdWI.c2ln and eyJa.eyJb.c", "jwt-[redacted] and [redacted]"),
            ("x eyJ-eyJ-eyJa.eyJb.c", "x [redacted]"),
            ("https://example.com/a:b@c a://u@h eyJa.b.c", None),  # no credential, unchanged
        ):
            self.assertEqual(memory.redact(text), expected or text, text)
        size = 200_000
        for adversarial in ("y" * size, "a1+.-" * (size // 5), "ab://cd:ef " * (size // 11), "a:b@c:" * (size // 6),
                            "a://u:" + "p:" * (size // 2), "eyJ-" * (size // 4), "eyJa.eyJb-" * (size // 10)):
            start = time.process_time()
            memory.redact(adversarial)
            with contextlib.suppress(ValueError):  # the timing matters, not the verdict
                memory.reject_secrets(adversarial)
            self.assertLess(time.process_time() - start, 1, adversarial[:20])

    def test_root_lock_excludes_other_processes_and_no_retry(self):
        self.fake_install()
        self.invoke("enable", "--confirm")
        with memory.patched("LOCK_WAIT", 0.3), memory.locked(self.root):
            with self.assertRaisesRegex(ValueError, "busy"), memory.locked(self.root, wait=0.3):
                pass
        holder = subprocess.Popen([sys.executable, "-c", "import fcntl,os,sys,time; fd=os.open(sys.argv[1], os.O_RDWR); fcntl.flock(fd, fcntl.LOCK_EX); print('held', flush=True); time.sleep(1)", str(self.root / "operation.lock")], stdout=subprocess.PIPE, text=True)
        self.assertEqual(holder.stdout.readline().strip(), "held")
        self.assertTrue(self.invoke("recall")["enabled"])  # waits instead of failing
        holder.wait(timeout=10)
        repo = memory.repository(self.a)
        info = memory.store_info(self.root, repo, "project")
        with memory.locked(self.root) as fd, patch.object(memory.subprocess, "run", side_effect=subprocess.TimeoutExpired("fixture", 30)) as run:
            with self.assertRaisesRegex(ValueError, "outcome may be unknown"):
                memory.run_core(self.root, info, ["save"], fd)
            self.assertEqual(run.call_count, 1)

    def test_foreign_export_rows_are_never_disclosed(self):
        self.fake_install()
        self.invoke("enable", "--confirm")
        self.save()
        info = memory.store_info(self.root, memory.repository(self.a), "project")
        db = sqlite3.connect(info["directory"] / "data/engram.db")
        try:
            db.execute("UPDATE observations SET scope='personal'")
            db.commit()
        finally:
            db.close()
        self.invoke("read", "project:1", success=False)

    def test_first_save_into_existing_empty_store(self):
        # engram.db exists (sync or checkpoint setup) but the project has no rows yet.
        self.fake_install()
        self.invoke("enable", "--confirm")
        self.save()  # creates the store; then empty it to leave engram.db with no project rows
        info = memory.store_info(self.root, memory.repository(self.a), "project")
        data = info["directory"] / "data"
        db = sqlite3.connect(data / "engram.db")
        try:
            db.execute("DELETE FROM observations")
            db.commit()
        finally:
            db.close()
        self.assertEqual(self.invoke("search", "marker")["sources"][0], {"scope": "project", "empty": True})
        self.save()
        self.assertIn("project-only marker", self.invoke("search", "marker")["sources"][0]["preview"])
        # Any other core failure stays fatal, an "unknown project" naming another project included.
        db = sqlite3.connect(data / "engram.db")
        try:
            db.execute("DELETE FROM observations")
            db.commit()
        finally:
            db.close()
        (data / "other-project").touch()
        self.assertIn("Engram failed", self.invoke("search", "marker", success=False)["error"])

    def test_release_installer_integrity_and_selective_extraction(self):
        memory.initialize(self.root)
        stream = io.BytesIO()
        with tarfile.open(fileobj=stream, mode="w:gz") as archive:
            for name, body in (("engram", b"fixture-binary"), ("../../escape", b"unused")):
                entry = tarfile.TarInfo(name)
                entry.size = len(body)
                archive.addfile(entry, io.BytesIO(body))
        data = stream.getvalue()
        with memory.patched("archive_spec", return_value=("fixture", memory.digest(data))), \
                patch.object(memory.urllib.request, "urlopen", return_value=io.BytesIO(data)):
            info = memory.install(self.root)
            self.assertEqual(info["binary_sha256"], memory.digest(b"fixture-binary"))
            memory.install(self.root)
        self.assertFalse((self.base / "escape").exists())
        other = self.base / "other-home"
        memory.initialize(other)
        with patch.object(memory.urllib.request, "urlopen", return_value=io.BytesIO(b"bad archive")):
            with self.assertRaisesRegex(ValueError, "hash mismatch"):
                memory.install(other)

    def test_root_orphan_is_not_adopted(self):
        self.fake_install()
        info = memory.store_info(self.root, memory.repository(self.a), "project")
        original = Path.exists
        def exists(path):
            return True if str(path) == "/.engram/engram.db" else original(path)
        with memory.locked(self.root) as fd, patch.object(Path, "exists", exists), patch.object(memory.subprocess, "run") as run:
            with self.assertRaisesRegex(ValueError, "orphan"):
                memory.run_core(self.root, info, ["save"], fd)
            run.assert_not_called()


    # Recall reads row metadata from the core's SQLite file read-only; the
    # scoped core export is the reference behavior and the fallback.
    def recall_store(self):
        """Project notes (ties, a soft delete), a personal note and a branch checkpoint."""
        self.fake_install()
        self.invoke("enable", "--confirm")
        for index in range(12):
            self.save(f"decision {index}", f"\n## durable marker {index}\nsecond line", topic=f"area/topic-{index}")
        self.save("personal pref", "personal marker", "personal", topic="prefs/one")
        self.invoke("checkpoint", text="## Goal\nbranch goal marker\n## Progress\nexcerpt marker\nmore")
        repo = memory.repository(self.a)
        info = memory.store_info(self.root, repo, "project")
        db = sqlite3.connect(info["directory"] / "data/engram.db")
        try:
            db.execute("UPDATE observations SET updated_at='fixture-tie' WHERE id IN (3, 5, 7)")
            db.execute("UPDATE observations SET deleted_at='fixture-gone' WHERE id = 4")
            db.commit()
        finally:
            db.close()
        return repo, info["directory"] / "data"

    def recall_both(self, repo, source="startup"):
        with memory.locked(self.root) as fd:
            with memory.patched("run_core", side_effect=AssertionError("core run during a metadata recall")):
                metadata = memory.recall(self.root, repo, fd, source)
            with memory.patched("metadata_supported", return_value=False):
                exported = memory.recall(self.root, repo, fd, source)
        return metadata, exported

    def test_recall_metadata_read_matches_export(self):
        repo, _ = self.recall_store()
        for source in ("resume", "compact", "startup"):
            metadata, exported = self.recall_both(repo, source)
            self.assertEqual(metadata, exported)
        self.assertEqual(metadata["notes"], 12)  # 11 project notes (one soft-deleted) and the personal one
        self.assertNotIn("(project:4,", metadata["text"])  # soft-deleted
        self.assertIn("durable marker 11", metadata["text"])
        self.assertIn("branch goal marker", metadata["text"])
        tied = [line for line in metadata["text"].splitlines() if "project:3," in line or "project:5," in line
                or "project:7," in line]
        self.assertEqual(len(tied), 3)
        self.assertTrue(tied[0].startswith("- [decision] decision 2 (project:3,"), tied)  # ties keep id order
        for budget in (300, 700, 4000):
            with memory.locked(self.root) as fd:
                small = memory.recall(self.root, repo, fd, budget=budget)
                with memory.patched("metadata_supported", return_value=False):
                    self.assertEqual(memory.recall(self.root, repo, fd, budget=budget), small)

    def test_recall_large_store_reads_metadata_and_few_bodies(self):
        self.fake_install()
        self.invoke("enable", "--confirm")
        self.save()
        repo = memory.repository(self.a)
        data = memory.store_info(self.root, repo, "project")["directory"] / "data"
        db = sqlite3.connect(data / "engram.db")
        try:
            project = db.execute("SELECT project FROM observations").fetchone()[0]
            db.executemany("INSERT INTO observations(project,scope,type,title,content,topic_key,revision_count,updated_at)"
                           " VALUES(?,?,?,?,?,?,1,?)",
                           [(project, "project", "decision", f"bulk {index}", f"bulk body {index}\n" + "x" * 3000,
                             f"bulk/{index}", f"2026-01-{1 + index % 28:02d} {index % 24:02d}:00:00") for index in range(5000)])
            db.commit()
        finally:
            db.close()
        before = {path.name: (path.stat().st_size, path.stat().st_mtime_ns) for path in data.iterdir()}
        original = memory.Listing.content
        with memory.locked(self.root) as fd, \
                memory.patched("run_core", side_effect=AssertionError("core run during a metadata recall")), \
                patch.object(memory.Listing, "content", autospec=True, side_effect=original) as content:
            started = time.monotonic()
            result = memory.recall(self.root, repo, fd)
            elapsed = time.monotonic() - started
        shown = result["text"].count("\n- [")
        self.assertEqual(result["notes"], 5001)
        self.assertGreater(shown, 0)
        self.assertLessEqual(content.call_count, shown + 1)  # the shown bodies and the one that did not fit
        self.assertLess(elapsed, 5.0)  # a full export of 15 MB of bodies is no longer read
        self.assertEqual({path.name: (path.stat().st_size, path.stat().st_mtime_ns) for path in data.iterdir()}, before)
        work = data.parent / "work"
        self.assertEqual([path.name for path in work.iterdir() if path.name.startswith("read-")], [])
        # Every topic `bulk/N` matches the changed `bulk/7.py`: relevance still reads at most
        # CANDIDATE_BODIES bodies beyond the ones recall shows.
        with memory.locked(self.root) as fd, \
                memory.patched("run_core", side_effect=AssertionError("core run during a metadata recall")), \
                patch.object(memory.Listing, "content", autospec=True, side_effect=original) as content:
            started = time.monotonic()
            result = memory.recall(self.root, repo, fd, changed=["bulk/7.py"])
            elapsed = time.monotonic() - started
        read = {call.args[1]["id"] for call in content.call_args_list}
        self.assertIn("On this branch's changed files", result["text"])
        self.assertLessEqual(len(read), shown + 1 + memory.CANDIDATE_BODIES)
        self.assertLess(elapsed, 5.0)
        self.assertEqual(result["notes"], 5001)

    def test_recall_falls_back_to_export_on_schema_or_sqlite_trouble(self):
        repo, data = self.recall_store()
        database = data / "engram.db"
        _, reference = self.recall_both(repo)
        pristine = database.read_bytes()
        rows = [{"id": 1, "project": memory.store_info(self.root, repo, "project")["project"], "scope": "project",
                 "type": "decision", "title": "exported only", "content": "fallback marker", "topic_key": "area/x",
                 "updated_at": "fixture-999"}]

        def breaks(action, *, timeout=None):
            database.write_bytes(pristine)
            for suffix in ("-wal", "-shm", "-journal"):
                Path(f"{database}{suffix}").unlink(missing_ok=True)
            holder = action()
            holder = holder if isinstance(holder, sqlite3.Connection) else None
            try:
                before = sorted(path.name for path in data.iterdir())
                with memory.locked(self.root) as fd, memory.patched("records", return_value=rows), \
                        memory.patched("READ_TIMEOUT", timeout or memory.READ_TIMEOUT):
                    result = memory.recall(self.root, repo, fd)
                self.assertIn("exported only (project:1, area/x): fallback marker", result["text"])
                self.assertEqual(sorted(path.name for path in data.iterdir()), before)  # nothing created by recall
            finally:
                if holder is not None:
                    holder.close()

        def sql(statement):
            def action():
                db = sqlite3.connect(database)
                db.executescript(statement)
                db.close()
            return action

        breaks(sql("DROP TABLE observations"))  # missing table
        breaks(sql("ALTER TABLE observations RENAME COLUMN topic_key TO topic"))  # changed column
        breaks(sql("ALTER TABLE observations RENAME COLUMN id TO ident"))  # changed key
        breaks(lambda: database.write_bytes(b"not a database" * 100))  # not SQLite at all
        breaks(lambda: database.write_bytes(pristine[:100] + b"\xff" * (len(pristine) - 100)))  # corrupt pages

        def locked_db():
            db = sqlite3.connect(database, isolation_level=None)
            db.execute("BEGIN EXCLUSIVE")
            return db

        breaks(locked_db, timeout=0.1)  # a foreign lock: fall back rather than wait

        def wal_without_files():  # SQLite would create -wal/-shm on a read-only open
            db = sqlite3.connect(database)
            db.execute("PRAGMA journal_mode=WAL")
            db.close()

        breaks(wal_without_files)
        # A content read that fails after the metadata read takes the export's bodies.
        connection = sqlite3.connect(":memory:")
        connection.close()
        listing = memory.Listing([{"id": 1}], connection, "p", lambda: [{"id": 1, "content": "late body"}])
        self.assertEqual(listing.content({"id": 1}), "late body")
        # Restored, the metadata path gives the export's output again.
        database.write_bytes(pristine)
        metadata, _ = self.recall_both(repo)
        self.assertEqual(metadata, reference)

    def test_recall_reads_a_live_wal_without_writing_it(self):
        repo, data = self.recall_store()
        database = data / "engram.db"
        writer = sqlite3.connect(database)
        try:
            writer.execute("PRAGMA journal_mode=WAL")
            writer.execute("PRAGMA wal_autocheckpoint=0")
            writer.execute("UPDATE observations SET title='only in the wal' WHERE id = 3")
            writer.commit()
            files = {name: (path.stat().st_size, path.stat().st_mtime_ns)
                     for name, path in ((p.name, p) for p in data.iterdir()) if name != "engram.db-shm"}
            metadata, exported = self.recall_both(repo)
            self.assertEqual(metadata, exported)
            self.assertIn("only in the wal", metadata["text"])
            self.assertEqual({p.name: (p.stat().st_size, p.stat().st_mtime_ns) for p in data.iterdir()
                              if p.name != "engram.db-shm"}, files)
        finally:
            writer.close()

    # Relevance slots: a few recall lines for notes on the branch's changed files.
    def git(self, repo, *args):
        env = {**os.environ, "GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_NOSYSTEM": "1",
               "GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.invalid",
               "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.invalid"}
        return subprocess.run(["git", "-C", str(repo), *args], env=env, check=True, capture_output=True, text=True)

    def commit_main(self, repo, files):
        self.git(repo, "symbolic-ref", "HEAD", "refs/heads/main")
        for name, text in files.items():
            (repo / name).parent.mkdir(parents=True, exist_ok=True)
            (repo / name).write_text(text)
        self.git(repo, "add", "-A")
        self.git(repo, "commit", "-q", "-m", "base")

    def insert(self, repo, rows, scope="project"):
        """Rows (title, topic, content, updated_at) straight into a store the CLI created."""
        info = memory.store_info(self.root, repo, scope)
        db = sqlite3.connect(info["directory"] / "data/engram.db")
        try:
            db.executemany("INSERT INTO observations(project,scope,type,title,content,topic_key,revision_count,updated_at)"
                           " VALUES(?,?,?,?,?,?,1,?)",
                           [(info["project"], scope, "decision", title, content, topic, stamp) for title, topic, content, stamp in rows])
            db.commit()
        finally:
            db.close()
        return info["directory"] / "data"

    def test_recall_relevance_slots_follow_changed_files(self):
        self.commit_main(self.a, {"pkg/alpha.py": "a\n", "docs/beta.md": "b\n", "other.txt": "o\n"})
        self.git(self.a, "checkout", "-q", "-b", "feature")
        (self.a / "pkg/alpha.py").write_text("changed\n")
        self.git(self.a, "commit", "-q", "-am", "feature")
        (self.a / "docs/beta.md").write_text("uncommitted\n")
        (self.a / "new").mkdir()
        (self.a / "new/gamma.toml").write_text("untracked\n")
        repo = memory.repository(self.a)
        changed = memory.changed_files(repo)
        self.assertEqual(sorted(changed), ["docs/beta.md", "new/", "pkg/alpha.py"])
        self.fake_install()
        self.invoke("enable", "--confirm")
        self.save()
        self.insert(repo, [("alpha decision", "pkg/alpha", "About the alpha module", "2026-01-01 00:00:00"),
                           ("beta caveat", "area/unrelated", "Edit `docs/beta.md:3` carefully", "2026-01-02 00:00:00"),
                           ("zeta note", "area/zeta", "Nothing about this branch", "2026-01-03 00:00:00"),
                           ("alpha thoughts", "area/thoughts", "A title hint, no path", "2026-01-04 00:00:00")]
                    + [(f"filler {index}", f"filler/{index}", "filler body", f"2026-06-{1 + index % 28:02d} 00:{index:02d}:00")
                       for index in range(60)])
        with memory.locked(self.root) as fd:
            plain = memory.recall(self.root, repo, fd)
            self.assertEqual(memory.recall(self.root, repo, fd, changed=[]), plain)  # no changes: today's output
            slotted = memory.recall(self.root, repo, fd, changed=changed)
            with memory.patched("metadata_supported", return_value=False):
                self.assertEqual(memory.recall(self.root, repo, fd, changed=changed), slotted)  # export fallback agrees
        for text in (plain["text"], slotted["text"]):
            self.assertLessEqual(len(text.encode()), memory.RECALL_BUDGET)
        self.assertNotIn("alpha decision", plain["text"])
        self.assertNotIn("On this branch's changed files", plain["text"])
        self.assertEqual(slotted["notes"], plain["notes"])
        section = slotted["text"].split("On this branch's changed files (2 of 2):\n")[1].split("\n\n")[0].splitlines()
        self.assertEqual(len(section), 2, slotted["text"])
        # beta cites `docs/beta.md` (4); alpha's topic `pkg/alpha` names the top-level pkg/ (1) and a stem (2).
        self.assertTrue(section[0].startswith("- [decision] beta caveat ("), section)
        self.assertTrue(section[1].startswith("- [decision] alpha decision ("), section)
        self.assertNotIn("zeta note", slotted["text"])
        self.assertNotIn("alpha thoughts", slotted["text"])  # a title match reads the body, scores nothing
        newest = [line for line in slotted["text"].split("newest first")[1].splitlines() if line.startswith("- [")]
        self.assertLess(len(newest), plain["text"].count("\n- ["))  # same budget: the slots take room from the rest
        # The CLI computes the changed files itself.
        self.assertEqual(self.invoke("recall")["text"], slotted["text"])
        # Clean branch, no Git, or a directory outside Git: no changes, so no slots.
        self.commit_main(self.b, {"x.txt": "x\n"})
        self.assertEqual(memory.changed_files(memory.repository(self.b)), [])
        self.assertEqual(memory.changed_files(None), [])
        (self.base / "plain").mkdir()
        self.assertEqual(memory.changed_files({"worktree": str(self.base / "plain")}), [])
        with memory.patched("GIT_TIMEOUT", 0):
            self.assertEqual(memory.changed_files(repo), [])  # past its deadline: nothing, not an error

    def test_relevance_scores_topics_and_cited_paths(self):
        changes = memory.Changes(["herdr/lib/herdr_backend_lane/api.py", "docs/pi-engram-memory.md", "README.md"])
        self.assertEqual(changes.topic_score("herdr/lane-api"), 3)  # top-level "herdr" 1, the words lane, api 1 each
        self.assertEqual(changes.topic_score("herdr_backend_lane/api"), 4)  # a deeper directory and a stem: 2 each
        self.assertEqual(changes.topic_score("pi/openrouter"), 0)  # no changed path under pi/
        self.assertEqual(changes.topic_score("tools/package-manager"), 0)
        self.assertEqual(changes.cited_score("see `herdr/lib/herdr_backend_lane/api.py:42`"), 4)
        self.assertEqual(changes.cited_score("in herdr/lib/ there"), 3)
        self.assertEqual(changes.cited_score("absolute /herdr/lib/herdr_backend_lane/api.py, ~/x/api.py, https://h/herdr/lib/x"), 0)
        self.assertEqual(memory.cited_paths("./rel/y.sh, ../up/x.py and pkg/old/ or pkg/old.py."),
                         {"rel/y.sh": False, "pkg/old": True, "pkg/old.py": False})
        self.assertEqual(changes.title_score("Lane API seam for herdr"), 3)  # lane, api, herdr
        self.assertFalse(memory.Changes([]))

    # The doctor: a strictly read-only report.
    def doctor_store(self):
        self.commit_main(self.a, {"pkg/alive.py": "a\n"})
        self.fake_install()
        self.invoke("enable", "--confirm")
        self.save("Use uv for Python tooling", "body", topic="tools/uv")
        self.save("Use UV for python tooling!", "personal twin", "personal", topic="prefs/uv")
        repo = memory.repository(self.a)
        now = datetime.now(timezone.utc)
        recent, old = ((now - delta).strftime("%Y-%m-%d %H:%M:%S") for delta in (timedelta(days=2), timedelta(days=200)))
        data = self.insert(repo, [
            ("cites paths", "area/paths", "pkg/alive.py, pkg/gone.py, pkg/old/, other/missing.py, ../x/y.py, "
             "plan/topic and ~/z/q.py", recent),
            ("Release checklist for the toolkit", "release/one", "body", recent),
            ("Release checklist for toolkit", "release/two", "body", recent),
            ("Something else entirely", "area/else", "body", old),
            ("Session checkpoint: a", "sessions/a", "pkg/gone-too.py", old),
            ("Session checkpoint: b", "sessions/b", "body", recent),
            # After a rekey to another history: a full SHA this repository lacks, and a short one it has.
            ("Notes on the old history", "area/commits",
             f"Commit: {'0123456789' * 4}, see commit {self.git(self.a, 'rev-parse', 'HEAD').stdout.strip()[:8]}", recent),
            ("Session checkpoint: c", "sessions/c", f"Commit: {'9876543210' * 4}", recent)])
        self.invoke("checkpoint", text="## Goal\nbranch goal")
        return repo, data

    def test_doctor_reports_each_finding_type(self):
        repo, _ = self.doctor_store()
        trap = {"side_effect": AssertionError("doctor must not write, lock, export or run the core")}
        with memory.patched("run_core", **trap), memory.patched("records", **trap), \
                memory.patched("locked", **trap), memory.patched("initialize", **trap), \
                memory.patched("atomic_json", **trap):
            result = memory.doctor(self.root, repo)
            narrow = memory.doctor(self.root, repo, "project", 365)
        self.assertTrue(result["enabled"] and result["read_only"])
        self.assertEqual(result["notes"], {"project": 10, "personal": 1})
        self.assertEqual([item["path"] for item in result["dead_paths"]], ["pkg/gone.py", "pkg/old"])
        # Only the missing commit, not the saves' own HEAD commit nor a checkpoint's (other branches' work).
        self.assertEqual([(item["title"], item["commit"]) for item in result["unknown_commits"]],
                         [("Notes on the old history", "0123456789" * 4)])
        self.assertEqual({item["title"] for item in result["stale_topics"]},
                         {"Something else entirely", "Session checkpoint: a"})
        self.assertTrue(all(item["days"] >= 90 for item in result["stale_topics"]))
        pairs = {tuple(sorted(item["titles"])) for item in result["near_duplicates"]}
        self.assertEqual(pairs, {("Release checklist for the toolkit", "Release checklist for toolkit"),
                                 ("Use UV for python tooling!", "Use uv for Python tooling")})
        self.assertIn(1.0, [item["similarity"] for item in result["near_duplicates"]])  # same once normalized
        self.assertEqual(narrow["notes"], {"project": 10})
        self.assertEqual(narrow["stale_topics"], [])
        self.assertEqual(len(narrow["near_duplicates"]), 1)  # the personal twin is out of scope
        text = memory.report(result)
        for heading in ("Cited paths missing from this checkout (2):", "Topics not updated for 90 days or more (2):",
                        "Near-duplicate titles (2):", "Cited commits missing from this repository (1):",
                        "nothing was changed"):
            self.assertIn(heading, text)
        # Git failing is "not checked", never "none".
        self.assertIsNone(memory.missing_commits(self.base / "no-such-checkout", ["abc1234"]))
        self.assertEqual(memory.missing_commits(self.a, []), set())
        self.assertIn("Cited commits missing from this repository: not checked (Git failed).",
                      memory.report({**result, "unknown_commits": None}))
        self.assertEqual(memory.cited_commits("Commit: unborn, commit message, commit defaced, COMMIT ABC1234 "
                                              + "a" * 64), ["abc1234"])
        # Not a commit when glued to a word character, as \b used to exclude: commit abc1234_test, x_<sha>.
        self.assertEqual(memory.cited_commits("commit abc1234_test, x_" + "b" * 40 + ", " + "c" * 40 + "_y"), [])

    def write_object(self, kind, body):
        """Write a loose object into self.a; its SHA-1."""
        return subprocess.run(["git", "-C", str(self.a), "hash-object", "-t", kind, "-w", "--stdin"], input=body,
                              env={**os.environ, "GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_NOSYSTEM": "1"},
                              check=True, capture_output=True).stdout.decode().strip()

    def test_doctor_commit_check_handles_ambiguous_absent_and_non_commit_objects(self):
        self.commit_main(self.a, {"pkg/alive.py": "a\n"})
        tree = self.git(self.a, "rev-parse", "HEAD^{tree}").stdout.strip()

        def sha(kind, body):
            return hashlib.sha1(f"{kind} {len(body)}\0".encode() + body).hexdigest()

        def commit(i):
            return f"tree {tree}\nauthor t <t@x> 0 +0000\ncommitter t <t@x> 0 +0000\n\nm{i}\n".encode()

        # Two commits sharing a 4-hex prefix (found by hashing, then written), and a blob sharing another
        # commit's prefix.
        seen, pair, i = {}, None, 0
        while pair is None:
            prefix = sha("commit", commit(i))[:4]
            pair = (seen[prefix], i) if prefix in seen else None
            seen.setdefault(prefix, i)
            i += 1
        ambiguous = sha("commit", commit(pair[0]))[:4]
        for index in pair:
            self.write_object("commit", commit(index))
        lone = self.write_object("commit", commit(i))
        j = 0
        while sha("blob", b"%d" % j)[:4] != lone[:4]:
            j += 1
        self.write_object("blob", b"%d" % j)
        blob = self.write_object("blob", b"just a blob\n")
        absent = "deadbee1"  # no object of this fresh repository starts so (a 1 in 2^32 chance)
        cited = [ambiguous, lone[:4], blob, tree, absent, lone]
        # An ambiguous short SHA exists; a short SHA a commit and a blob share names the commit; a blob, a tree
        # and an absent SHA are missing as commits.
        self.assertEqual(memory.missing_commits(self.a, cited), {blob, tree, absent})
        self.assertEqual(memory.missing_commits(self.a, [lone]), set())

    def test_doctor_cites_commits_only_in_the_forms_notes_use(self):
        cited = memory.cited_commits
        self.assertEqual(cited("Commit: `abc1234`. Also commit `def5678` and commits 0a1b2c3d, Commit: 9f8e7d6"),
                         ["abc1234", "def5678", "0a1b2c3d", "9f8e7d6"])
        for text in ("commit 20261207", "result-20261207-114238 after commit 20261207-114238", "commit abc1234-x",
                     "last commit\nabc1234", "commit abcdefab", "commit `20261207`", "commit abc1234x", "commitabc1234"):
            self.assertEqual(cited(text), [], text)
        self.assertEqual(cited("Commit: " + "0123456789" * 4 + "\n"), ["0123456789" * 4])

    def test_doctor_is_read_only(self):
        repo, data = self.doctor_store()
        (self.root / "operation.lock").unlink()

        def snapshot():
            return {str(path.relative_to(self.root)): (path.stat().st_size, path.stat().st_mtime_ns,
                                                     path.read_bytes() if path.is_file() else None)
                    for path in sorted(self.root.rglob("*"))}

        before = snapshot()
        self.assertTrue(any(name.endswith("data/engram.db") for name in before))
        reported = self.invoke("doctor", "--json")
        self.assertEqual([item["path"] for item in reported["dead_paths"]], ["pkg/gone.py", "pkg/old"])
        text = subprocess.run([sys.executable, str(CLI), "doctor", "--stale-days", "30"], cwd=self.a,
                              env=os.environ.copy(), text=True, capture_output=True, timeout=20)
        self.assertEqual(text.returncode, 0, text.stderr)  # findings are a report, not a failure
        self.assertTrue(text.stdout.startswith("Engram doctor (read-only)"), text.stdout)
        self.assertIn("Topics not updated for 30 days or more (2):", text.stdout)
        self.assertEqual(snapshot(), before)  # no byte, size, mtime or new file anywhere: not even the lock
        self.assertFalse((self.root / "operation.lock").exists())
        # A store the read-only path cannot read is an error, never the export fallback.
        with memory.patched("metadata_supported", return_value=False), \
                memory.patched("records", side_effect=AssertionError("export from the doctor")):
            with self.assertRaisesRegex(ValueError, "cannot be read read-only"):
                memory.doctor(self.root, repo)
        self.assertEqual(snapshot(), before)
        self.assertEqual(self.invoke("doctor", "--stale-days", "0", success=False),
                         {"error": "--stale-days must be at least 1"})
        # Disabled, no memory home, outside Git: reported, nothing created.
        self.invoke("disable", "--confirm")
        self.assertEqual(self.invoke("doctor", "--json"),
                         {"enabled": False, "reason": "memory is disabled for this repository"})
        (self.base / "plain").mkdir()
        self.assertEqual(self.invoke("doctor", "--json", cwd=self.base / "plain"),
                         {"enabled": False, "reason": "not in a Git repository"})
        fresh = self.base / "fresh-home"
        with patch.dict(os.environ, {"PI_ENGRAM_HOME": str(fresh)}):
            self.assertEqual(self.invoke("doctor", "--json"),
                             {"enabled": False, "reason": "no memory home yet; nothing to check"})
        self.assertFalse(fresh.exists())


if __name__ == "__main__":
    unittest.main()
