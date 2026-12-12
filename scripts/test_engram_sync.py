#!/usr/bin/env python3
"""agent-memory across machines: origin identity, migration and chunk sync through a Git repository.

Two "machines" are two memory homes and two clones of one repository with the same
origin URL; the memory repository is a local bare repository (file://). The core is a
fixture that speaks the save/export/import/sync subset agent-memory uses. No network,
model or user state.
"""
from __future__ import annotations

import argparse
import fcntl
import gzip
import importlib.util
import json
import os
import re
import sqlite3
import subprocess
import sys
import shutil
import tempfile
import threading
import time
import unittest
from pathlib import Path
from typing import Any
from unittest.mock import MagicMock, patch

from engram_fixture import Memory

REPO = Path(__file__).resolve().parents[1]
CLI = REPO / "pi/.pi/agent/packages/engram-memory/cli/engram_memory.py"
memory = Memory()

# Chunks are gzip JSON objects of sessions, observations, prompts and mutations (the core's own format);
# the manifest lists them; each store remembers which chunks it imported, like Engram's own sync. As in
# core 3.4.0:
# - `sync --project` exports only project-scope rows and `sync --all` every row; `export --project`
#   includes every scope of that project;
# - export picks a row whose sync id no chunk in the manifest holds, else only one whose second-precision
#   created_at/updated_at is later than the newest chunk's created_at in the manifest, any machine's: an
#   in-place update followed by another machine's chunk, or made in the second of the last chunk, is never
#   exported (internal/sync/sync.go filterObservationsForExport in v3.4.0);
# - `save` upserts onto the topic's active row only (deleted_at IS NULL); `delete ID` soft-deletes
#   (deleted_at and updated_at now, so it travels only by that same timestamp rule), `delete ID --hard`
#   removes the row and keeps a tombstone, exported as a delete mutation once, by chunk presence;
# - import upserts by sync id, keeps revisions and soft deletes, skips a revision that is not newer, and
#   applies delete mutations.
SYNC_CORE = r'''
import datetime,gzip,json,os,pathlib,socket,sqlite3,sys,uuid
args=sys.argv[1:]; command=args[0]
def option(name,default=None):
 return args[args.index(name)+1] if name in args else default
def now(): return datetime.datetime.now(datetime.timezone.utc).strftime('%Y-%m-%d %H:%M:%S')
def norm(t): return str(t).replace('T',' ').rstrip('Z')
db=sqlite3.connect(pathlib.Path(os.environ['ENGRAM_DATA_DIR'])/'engram.db');db.row_factory=sqlite3.Row
db.executescript('CREATE TABLE IF NOT EXISTS observations (id INTEGER PRIMARY KEY, project TEXT, scope TEXT, type TEXT, title TEXT, content TEXT, topic_key TEXT, revision_count INTEGER, created_at TEXT, updated_at TEXT, deleted_at TEXT, sync_id TEXT); CREATE TABLE IF NOT EXISTS tombstones (sync_id TEXT, project TEXT, deleted_at TEXT); CREATE TABLE IF NOT EXISTS imported (chunk TEXT);')
def upsert(row):
 old=db.execute('SELECT id,revision_count FROM observations WHERE sync_id=?',(row['sync_id'],)).fetchone()
 if old and old['revision_count']>=row['revision_count']: return
 if old: db.execute('UPDATE observations SET title=?,content=?,revision_count=?,topic_key=?,updated_at=?,deleted_at=? WHERE id=?',(row['title'],row['content'],row['revision_count'],row['topic_key'],row.get('updated_at'),row.get('deleted_at'),old['id']))
 else: db.execute('INSERT INTO observations(project,scope,type,title,content,topic_key,revision_count,created_at,updated_at,deleted_at,sync_id) VALUES(?,?,?,?,?,?,?,?,?,?,?)',(row['project'],row['scope'],row['type'],row['title'],row['content'],row['topic_key'],row['revision_count'],row.get('created_at'),row.get('updated_at'),row.get('deleted_at'),row['sync_id']))
def apply(mutation):
 if mutation.get('entity')!='observation' or mutation.get('op')!='delete': return
 if json.loads(mutation['payload']).get('hard_delete'): db.execute('DELETE FROM observations WHERE sync_id=?',(mutation['entity_key'],))
 else: db.execute('UPDATE observations SET deleted_at=? WHERE sync_id=? AND deleted_at IS NULL',(mutation['occurred_at'],mutation['entity_key']))
if command=='save':
 project=option('--project');scope=option('--scope','project');title,content=args[args.index('--')+1:];topic=option('--topic')
 old=db.execute('SELECT id FROM observations WHERE topic_key=? AND project=? AND scope=? AND deleted_at IS NULL ORDER BY updated_at DESC, id DESC',(topic,project,scope)).fetchone()
 if old: db.execute('UPDATE observations SET title=?, content=?, revision_count=revision_count+1, updated_at=? WHERE id=?',(title,content,now(),old['id']))
 else: db.execute('INSERT INTO observations(project,scope,type,title,content,topic_key,revision_count,created_at,updated_at,sync_id) VALUES(?,?,?,?,?,?,1,?,?,?)',(project,scope,option('--type'),title,content,topic,now(),now(),'obs-'+uuid.uuid4().hex[:16]))
 print('Memory saved: #%d'%(old['id'] if old else db.execute('SELECT max(id) FROM observations').fetchone()[0]))
elif command=='delete':
 row=db.execute('SELECT * FROM observations WHERE id=?',(int(args[1]),)).fetchone()
 if row is None: sys.stderr.write('engram: observation not found\n');sys.exit(1)
 if '--hard' in args:
  db.execute('DELETE FROM observations WHERE id=?',(row['id'],));db.execute('INSERT INTO tombstones VALUES(?,?,?)',(row['sync_id'],row['project'],now()))
 else: db.execute('UPDATE observations SET deleted_at=?,updated_at=? WHERE id=?',(now(),now(),row['id']))
 print('Observation #%d deleted'%row['id'])
elif command=='export':
 rows=[dict(r) for r in db.execute('SELECT * FROM observations') if '--all' in args or r['project']==option('--project')]
 pathlib.Path(args[1]).write_text(json.dumps({'version':1,'observations':rows,'sessions':[],'prompts':[]}));print('Exported')
elif command=='import':
 for row in json.loads(pathlib.Path(args[1]).read_text())['observations']: upsert(row)
 print('Imported')
elif command=='sync' and '--import' in args:
 manifest=json.loads(pathlib.Path('.engram/manifest.json').read_text())
 for chunk in manifest['chunks']:
  if db.execute('SELECT 1 FROM imported WHERE chunk=?',(chunk['id'],)).fetchone(): continue
  data=json.loads(gzip.decompress(pathlib.Path('.engram/chunks/%s.jsonl.gz'%chunk['id']).read_bytes()))
  for row in data.get('observations') or []: upsert(row)
  for mutation in data.get('mutations') or []: apply(mutation)
  db.execute('INSERT INTO imported VALUES(?)',(chunk['id'],))
 print('Imported chunks')
elif command=='sync':
 project=option('--project')
 path=pathlib.Path('.engram/manifest.json');manifest=json.loads(path.read_text()) if path.exists() else {'version':2,'chunks':[]}
 held,deleted=set(),set()
 for chunk in manifest['chunks']:
  data=json.loads(gzip.decompress(pathlib.Path('.engram/chunks/%s.jsonl.gz'%chunk['id']).read_bytes()))
  held|={row['sync_id'] for row in data.get('observations') or []};deleted|={m['entity_key'] for m in data.get('mutations') or []}
 cutoff=max((norm(c['created_at']) for c in manifest['chunks']),default='')
 rows=[dict(r) for r in db.execute('SELECT * FROM observations') if ('--all' in args or (r['project']==project and r['scope']=='project'))
       and (not cutoff or r['sync_id'] not in held or norm(r['created_at'])>cutoff or norm(r['updated_at'])>cutoff)]
 mutations=[{'entity':'observation','entity_key':t['sync_id'],'op':'delete','project':t['project'],'occurred_at':t['deleted_at'],
             'payload':json.dumps({'sync_id':t['sync_id'],'project':t['project'],'deleted':True,'hard_delete':True})}
            for t in db.execute('SELECT * FROM tombstones') if ('--all' in args or t['project']==project) and t['sync_id'] not in deleted]
 if not rows and not mutations: print('Nothing new to sync')
 else:
  chunk=uuid.uuid4().hex[:8];folder=pathlib.Path('.engram/chunks');folder.mkdir(parents=True,exist_ok=True)
  (folder/(chunk+'.jsonl.gz')).write_bytes(gzip.compress(json.dumps({'sessions':None,'observations':rows,'prompts':None,'mutations':mutations}).encode()))
  stamp=datetime.datetime.now(datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%S.%fZ')
  manifest['chunks'].append({'id':chunk,'created_by':socket.gethostname(),'created_at':stamp,'memories':len(rows)})
  path.write_text(json.dumps(manifest,indent=2))
  db.execute('INSERT INTO imported VALUES(?)',(chunk,))
  print('Created chunk '+chunk)
else: raise RuntimeError(command)
db.commit();db.close()
'''
# Rekey's failure injections: an import that writes its first row and then fails (a crash or a timeout
# after a partial write), and one that copies only its first row yet reports success.
IMPORT = " for row in json.loads(pathlib.Path(args[1]).read_text())['observations']: upsert(row)\n print('Imported')\n"
FAILING_IMPORT_CORE = SYNC_CORE.replace(IMPORT, " upsert(json.loads(pathlib.Path(args[1]).read_text())['observations'][0])"
                                        "\n db.commit();sys.exit(3)\n")
PARTIAL_IMPORT_CORE = SYNC_CORE.replace(IMPORT, " upsert(json.loads(pathlib.Path(args[1]).read_text())['observations'][0])"
                                        "\n print('Imported')\n")
assert FAILING_IMPORT_CORE != SYNC_CORE and PARTIAL_IMPORT_CORE != SYNC_CORE
ORIGIN = "git@github.com:Acme/App.git"
LANE_GUARD = REPO / "mux/lib/lane_authority.py"  # the lane's exec-time git guard: its shims and pre-push hook
BACKUP_ID = r"[0-9]{8}T[0-9]{6}Z-[0-9a-f]{32}"


def git(*args: str, cwd: Path) -> str:
    return subprocess.run(["git", *args], cwd=cwd, check=True, capture_output=True, text=True).stdout


class SyncTests(unittest.TestCase):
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
        self.machines = {}
        for name in ("mac", "linux"):
            checkout = self.base / name / "app"
            shutil.copytree(self._template / name / "app", checkout)
            self.machines[name] = {"root": self.base / name / "memory", "repo": checkout}
        self.gitconfig = self.base / "gitconfig"
        self.gitconfig.write_text("[user]\n\tname = Test\n\temail = test@example.com\n[commit]\n\tgpgsign = true\n")
        # The sync clone's git drops GIT_* (GIT_CONFIG_GLOBAL included) and reads $HOME/.gitconfig: a
        # temporary HOME without an identity, so the test never depends on the user's own Git config.
        (self.base / "home").mkdir()
        (self.base / "home/.gitconfig").write_text("[commit]\n\tgpgsign = true\n")
        self.env = patch.dict(os.environ, {"GIT_CONFIG_GLOBAL": str(self.gitconfig), "GIT_CONFIG_NOSYSTEM": "1",
                                           "HOME": str(self.base / "home"),
                                           "PI_ENGRAM_SYNC": "manual"})  # explicit syncs only
        self.env.start()
        self.addCleanup(self.env.stop)
        # Run inside a lane, a sync defers its push: drop the caller's lane (marker, shims, pre-push hook), as the
        # gate does; lane_env builds one explicitly.
        for key in [key for key in os.environ if key.startswith(("LOOMATIC_LANE", "GIT_CONFIG_COUNT",
                                                                    "GIT_CONFIG_KEY_", "GIT_CONFIG_VALUE_"))]:
            del os.environ[key]
        os.environ["PATH"] = os.pathsep.join(entry for entry in os.environ.get("PATH", "").split(os.pathsep)
                                             if entry and not (Path(entry) / "lane-shim.sh").is_file())

    def install(self, name: str, core: str = SYNC_CORE) -> None:
        """Install the fixture core (again: another variant of it)."""
        root = self.machines[name]["root"]
        memory.initialize(root)
        directory = memory.runtime_dir(root)
        directory.mkdir(parents=True, exist_ok=True)
        data = (f"#!{sys.executable}\n" + core).encode()
        (directory / "engram").write_bytes(data)
        (directory / "engram").chmod(0o700)
        name_, sha = memory.archive_spec()
        memory.atomic_json(directory / "receipt.json", {"version": memory.VERSION, "platform": name_,
                           "archive_sha256": sha, "binary_sha256": memory.digest(data)})

    def cli(self, name: str, *args: str, text: str | None = None, success: bool = True, cwd: Path | None = None,
            code: int | None = None) -> dict:
        """The command's JSON: stdout on success, stderr on failure; `code`: that exit status, stdout's JSON."""
        machine = self.machines[name]
        env = {**os.environ, "PI_ENGRAM_HOME": str(machine["root"])}
        result = subprocess.run([sys.executable, str(CLI), *args], cwd=cwd or machine["repo"], env=env, input=text,
                                text=True, capture_output=True, timeout=60)
        if code is not None:
            self.assertEqual(result.returncode, code, (result.stdout, result.stderr))
            return json.loads(result.stdout)
        self.assertEqual(result.returncode == 0, success, (result.stdout, result.stderr))
        return json.loads(result.stdout if success else result.stderr)

    def save(self, name: str, topic: str, body: str, scope: str = "project") -> None:
        self.cli(name, "save", "--title", topic, "--topic", topic, "--evidence", "test", "--type", "decision",
                 "--scope", scope, "--confirm", text=body)

    def bodies(self, name: str, scope: str = "project") -> set[str]:
        machine = self.machines[name]
        info = memory.store_info(machine["root"], memory.repository(machine["repo"]), scope)
        if not info["directory"].exists():
            return set()
        with memory.locked(machine["root"]) as fd:
            return {row["content"].split("\n")[0] for row in memory.records(machine["root"], info, fd)}

    def setup_sync(self, name: str) -> None:
        self.assertTrue(self.cli(name, "sync", "--setup", f"file://{self.remote}", "--confirm")["configured"])

    def test_remotes_normalize_to_one_identity(self) -> None:
        for url in ("git@github.com:Example-User/Example-Repo.git", "https://github.com/example-user/example-repo",
                    "ssh://git@github.com:22/example-user/example-repo.git", "https://user@github.com/example-user/example-repo.git/"):
            self.assertEqual(memory.normalize_remote(url), "github.com/example-user/example-repo", url)
        self.assertEqual(memory.normalize_remote("  git@github.com:a/b.git "), "github.com/a/b")
        for url in (None, "", "/srv/repo.git", "file:///srv/repo.git", "../repo", "git@host:../../etc",
                    " ./a/b", " /srv/repo.git", "FILE://host/a/b", "File:///srv/a/b", "git@host:a/./b", "host/./b"):
            self.assertIsNone(memory.normalize_remote(url), url)
        mac = memory.repository(self.machines["mac"]["repo"])
        linux = memory.repository(self.machines["linux"]["repo"])
        self.assertNotEqual(mac["id"], linux["id"])  # different paths
        self.assertEqual(memory.origin_key(mac), memory.origin_key(linux))  # one origin

    def test_a_path_keyed_store_is_used_until_migrated_then_moves_with_every_note(self) -> None:
        self.install("mac")
        machine = self.machines["mac"]
        repo = memory.repository(machine["repo"])
        with memory.patched("origin_key", return_value=None):  # an older install: path keys only
            os.environ["PI_ENGRAM_HOME"] = str(machine["root"])
            legacy = memory.store_info(machine["root"], repo, "project", legacy=True)
        memory.check_store(legacy, create=True)
        with memory.locked(machine["root"]) as fd:
            for topic in ("a/one", "a/two"):
                memory.run_core(machine["root"], legacy, ["save", "--project", legacy["project"], "--scope", "project",
                                "--type", "decision", "--topic", topic, "--", topic, "legacy " + topic], fd)
        self.assertEqual(self.cli("mac", "status")["identity"], "local path")
        plan = self.cli("mac", "migrate")
        self.assertEqual((plan["dry_run"], plan["notes"], plan["origin"]), (True, 2, "github.com/acme/app"))
        self.assertTrue(legacy["directory"].exists())
        done = self.cli("mac", "migrate", "--confirm")
        self.assertTrue(done["migrated"])
        self.assertFalse(legacy["directory"].exists())
        self.assertTrue(Path(done["legacy_kept"]).exists())
        self.assertEqual(self.cli("mac", "status")["identity"], "origin github.com/acme/app")
        self.assertEqual(self.bodies("mac"), {"legacy a/one", "legacy a/two"})
        self.assertEqual(self.cli("mac", "migrate")["reason"], "already on the origin identity")

    def test_notes_and_updates_travel_both_ways_through_the_memory_repository(self) -> None:
        for name in ("mac", "linux"):
            self.install(name)
            self.setup_sync(name)
        self.save("mac", "area/one", "from the mac")
        self.assertTrue(self.cli("mac", "sync")["synced"])
        self.assertTrue(self.cli("linux", "sync")["synced"])
        self.assertIn("from the mac", self.bodies("linux"))
        self.save("linux", "area/two", "from linux")
        self.cli("linux", "sync")
        self.cli("mac", "sync")
        self.assertEqual(self.bodies("mac"), {"from the mac", "from linux"})
        # Data clone commits are unsigned (no unattended signer prompts) and carry only chunks.
        clone = self.machines["mac"]["root"] / "sync"
        self.assertEqual(git("config", "commit.gpgsign", cwd=clone).strip(), "false")
        # Without a Git identity on the machine, chunks are committed as agent-memory.
        self.assertTrue(git("log", "-1", "--format=%ae", "origin/main", cwd=clone).startswith("agent-memory@"))
        files = git("ls-tree", "-r", "--name-only", "origin/main", cwd=clone).split()
        self.assertTrue(files and all(f.startswith("projects/github.com/acme/app/.engram/") for f in files), files)
        # Both machines save before either pulls: the second push is rejected, the manifests
        # conflict and are unioned, and every note arrives everywhere.
        self.save("mac", "area/three", "mac again")
        self.save("linux", "area/four", "linux again")
        self.assertTrue(self.cli("mac", "sync")["synced"])
        result = self.cli("linux", "sync")
        self.assertTrue(result["synced"], result)
        self.cli("mac", "sync")
        everything = {"from the mac", "from linux", "mac again", "linux again"}
        self.assertEqual(self.bodies("mac"), everything)
        self.assertEqual(self.bodies("linux"), everything)
        status = self.cli("linux", "status")["sync"]
        self.assertEqual(status["remote"], f"file://{self.remote}")
        self.assertEqual(status["last"]["pull"], "ok")

    def replace(self, name: str, topic: str, body: str, scope: str = "project") -> dict:
        """`save --replace-ref` from a fresh read of the topic."""
        row = self.cli(name, "read", "--topic", topic, "--scope", scope)
        return self.cli(name, "save", "--title", topic, "--topic", topic, "--evidence", "test", "--type", "decision",
                        "--scope", scope, "--replace-ref", row["ref"], "--if-hash", row["hash"], "--confirm", text=body)

    def test_a_replacement_reaches_other_machines_where_an_in_place_update_does_not(self) -> None:
        for name in ("mac", "linux"):
            self.install(name)
            self.setup_sync(name)
        self.save("mac", "area/one", "one v1")
        self.save("mac", "tools/editor", "editor v1", scope="personal")
        self.core_save("mac", "github.com/acme/app", "area/raw", "raw v1")
        self.assertTrue(self.cli("mac", "sync")["synced"])
        self.assertTrue(self.cli("linux", "sync")["synced"])
        self.assertEqual(self.bodies("linux"), {"one v1", "raw v1"})
        # mac changes three topics; linux syncs a note of its own first, so its chunk is the manifest's newest.
        replaced = self.replace("mac", "area/one", "one v2")
        self.assertEqual(replaced["replaced"], ["project:1"])
        self.assertNotEqual(replaced["ref"], "project:1")
        self.replace("mac", "tools/editor", "editor v2", scope="personal")
        self.core_save("mac", "github.com/acme/app", "area/raw", "raw v2")  # the core's own in-place update
        self.save("linux", "area/two", "two")
        self.save("linux", "tools/shell", "shell", scope="personal")
        self.assertTrue(self.cli("linux", "sync")["synced"])
        self.assertTrue(self.cli("mac", "sync")["synced"])
        self.assertTrue(self.cli("linux", "sync")["synced"])
        # The replacements arrived and the old versions left; the in-place update never left mac (core 3.4.0).
        self.assertEqual(self.bodies("linux"), {"one v2", "two", "raw v1"})
        self.assertEqual(self.bodies("mac"), {"one v2", "two", "raw v2"})
        self.assertEqual(self.bodies("linux", "personal"), {"editor v2", "shell"})
        topics = [row[3] for row in self.rows("linux", "github.com/acme/app")]
        self.assertEqual(sorted(topics), ["area/one", "area/raw", "area/two"])  # the old row is gone, not soft-deleted

    def test_an_interrupted_replacement_syncs_both_versions_and_the_next_replacement_removes_them(self) -> None:
        for name in ("mac", "linux"):
            self.install(name)
            self.setup_sync(name)
        self.save("mac", "area/one", "one v1")
        self.cli("mac", "sync")
        self.cli("linux", "sync")
        # Killed between the import of the new version and the delete of the old one.
        os.environ["PI_ENGRAM_HOME"] = str(self.machines["mac"]["root"])
        with memory.patched("run_core", side_effect=self.fail_deletes()):
            error = self.cli_in_process("mac", "area/one", "one v2")
        self.assertIn("but removing project:1 failed", error)
        self.cli("mac", "sync")
        self.cli("linux", "sync")
        self.assertEqual(self.bodies("linux"), {"one v1", "one v2"})  # nothing lost anywhere
        both = self.cli("linux", "read", "--topic", "area/one")["notes"]
        args = [value for note in both for value in ("--replace-ref", note["ref"], "--if-hash", note["hash"])]
        self.cli("linux", "save", "--title", "t", "--topic", "area/one", "--evidence", "test", "--type", "decision",
                 *args, "--confirm", text="one v3")
        self.cli("linux", "sync")
        self.cli("mac", "sync")
        self.assertEqual(self.bodies("mac"), {"one v3"})
        self.assertEqual(self.bodies("linux"), {"one v3"})

    def fail_deletes(self):
        real = memory.run_core

        def run(root, info, args, *rest, **options):
            if args[0] == "delete":
                raise ValueError("killed")
            return real(root, info, args, *rest, **options)
        return run

    def cli_in_process(self, name: str, topic: str, body: str) -> str:
        """A replacement run in this process (so run_core can be patched); its error message."""
        machine = self.machines[name]
        row = self.cli(name, "read", "--topic", topic)
        args = argparse.Namespace(title=topic, topic=topic, evidence="test", type="decision", scope="project",
                                  replace_ref=[row["ref"]], if_hash=[row["hash"]])
        repo = memory.repository(machine["repo"])
        info = memory.store_info(machine["root"], repo, "project")
        with memory.locked(machine["root"]) as fd, self.assertRaises(ValueError) as caught:
            memory.save(machine["root"], info, repo, args, body, fd)
        return str(caught.exception)

    def test_unconfigured_path_keyed_and_offline_syncs_say_why(self) -> None:
        self.install("mac")
        self.assertIn("not configured", self.cli("mac", "sync")["reason"])
        self.setup_sync("mac")
        self.save("mac", "area/one", "kept locally")
        self.remote.rename(self.base / "gone.git")  # the remote is unreachable
        result = self.cli("mac", "sync")
        self.assertFalse(result["synced"])
        self.assertEqual(result["pull"], "offline")
        self.assertIn("kept locally", self.bodies("mac"))
        error = self.cli("mac", "sync", "--setup", "not a url", "--confirm", success=False)["error"]
        self.assertIn("SSH or HTTPS Git URL", error)
        self.assertIn("requires --confirm", self.cli("mac", "sync", "--setup", "file:///x", success=False)["error"])

    def test_sync_state_is_per_project_with_failures_and_recall_warns(self) -> None:
        self.install("mac")
        self.setup_sync("mac")
        self.save("mac", "area/one", "kept locally")
        root = self.machines["mac"]["root"]
        self.assertIsNone(self.cli("mac", "recall")["sync_warning"])  # never synced: nothing to say
        self.assertTrue(self.cli("mac", "sync")["synced"])
        self.assertIsNone(self.cli("mac", "recall")["sync_warning"])
        self.remote.rename(self.base / "gone.git")
        self.assertFalse(self.cli("mac", "sync")["synced"])
        # Another project's later success (the machine-wide file) hides nothing.
        memory.write_sync_state(root, {"time": memory.datetime.now(memory.timezone.utc).isoformat(timespec="seconds"),
                                       "origin": "github.com/acme/other", "pull": "ok", "push": "ok"})
        recall = self.cli("mac", "recall")
        self.assertIn("sync for this project failed", recall["sync_warning"])
        self.assertTrue(recall["text"].startswith("Warning: Engram memory sync"), recall["text"])
        state = memory.read_sync_state(root, "github.com/acme/app")
        self.assertEqual(state["pull"], "offline")
        self.assertTrue(state["last_ok"])
        self.assertEqual(self.cli("mac", "status")["sync"]["last"]["pull"], "offline")
        # An Engram failure (timeout) is recorded too, even when the background sync swallows it.
        os.environ["PI_ENGRAM_HOME"] = str(root)
        repo = memory.repository(self.machines["mac"]["repo"])
        self.remote = self.base / "gone.git"
        with memory.patched("run_core", side_effect=ValueError("Engram timed out")):
            with self.assertRaisesRegex(ValueError, "timed out"):
                memory.sync(root, repo)
        self.assertEqual(memory.read_sync_state(root, "github.com/acme/app")["error"], "Engram timed out")
        # A good sync that is old is stale.
        state = memory.read_sync_state(root, "github.com/acme/app")
        memory.atomic_json(memory.sync_state_path(root, "github.com/acme/app"),
                           {**state, "error": None, "pull": "ok", "push": "ok", "last_ok": "2026-01-01T00:00:00+00:00"})
        self.assertIn("last succeeded 2026-01-01", self.cli("mac", "recall")["sync_warning"])

    def remote_files(self) -> list[str]:
        clone = self.machines["mac"]["root"] / "sync"
        git("fetch", "-q", "origin", cwd=clone)
        return git("ls-tree", "-r", "--name-only", "origin/main", cwd=clone).split()

    def test_colliding_origins_get_their_own_markers_and_sync_states(self) -> None:
        # Older versions folded "/" into "_": github.com/acme/foo_bar and github.com/acme_foo/bar shared one file.
        root = Path(tempfile.mkdtemp(prefix="engram-marker-")).resolve()
        self.addCleanup(shutil.rmtree, root, True)
        mine, other = "github.com/acme/foo_bar", "github.com/acme_foo/bar"
        self.assertNotEqual(memory.rekey_pending_path(root, mine), memory.rekey_pending_path(root, other))
        self.assertNotEqual(memory.sync_state_path(root, mine), memory.sync_state_path(root, other))
        self.assertEqual(memory.rekey_pending_path(root, mine).stem,
                         memory.origin_store(root, mine)["key"])  # the store key, as projects/<key>
        self.assertEqual(memory.sync_state_path(root, "personal").name, "personal.json")
        # Two pending rekeys into colliding origins no longer overwrite each other.
        memory.mark_rekey_pending(root, mine, "github.com/acme/old")
        memory.mark_rekey_pending(root, other, "github.com/acme/older")
        seen, theirs = memory.rekey_pending(root, mine), memory.rekey_pending(root, other)
        self.assertEqual((json.loads(seen)["to"], json.loads(theirs)["to"]), (mine, other))
        memory.clear_rekey_pending(root, other, seen)
        self.assertEqual(memory.rekey_pending(root, mine), seen, "another origin's sync cleared the marker")
        memory.clear_rekey_pending(root, mine, seen)
        self.assertIsNone(memory.rekey_pending(root, mine))
        self.assertEqual(memory.rekey_pending(root, other), theirs)
        # Successive markers differ by a random token, whatever the clock does.
        clock = MagicMock()
        clock.now.return_value = memory.datetime(2026, 1, 1, tzinfo=memory.timezone.utc)
        with memory.patched("datetime", clock):
            memory.mark_rekey_pending(root, mine, "github.com/acme/old")
            first = memory.rekey_pending(root, mine)
            memory.mark_rekey_pending(root, mine, "github.com/acme/old")
        self.assertNotEqual(memory.rekey_pending(root, mine), first)

    def test_an_older_versions_folded_marker_and_state_are_read_for_their_own_origin_only(self) -> None:
        root = Path(tempfile.mkdtemp(prefix="engram-legacy-")).resolve()
        self.addCleanup(shutil.rmtree, root, True)
        mine, other = "github.com/acme/foo_bar", "github.com/acme_foo/bar"
        (root / "rekey-pending").mkdir()
        legacy = root / "rekey-pending/github.com_acme_foo_bar.json"
        legacy.write_text(json.dumps({"from": "github.com/acme/old", "to": mine, "rekeyed_at": "x"}))
        seen = memory.rekey_pending(root, mine)
        self.assertEqual(seen, legacy.read_bytes())
        self.assertIsNone(memory.rekey_pending(root, other))
        memory.clear_rekey_pending(root, other, seen)
        self.assertTrue(legacy.exists())
        memory.clear_rekey_pending(root, mine, seen)  # the sync that pushed it drops the older marker
        self.assertFalse(legacy.exists())
        legacy.write_text("{unreadable")  # fail safe: pending for every origin folding to it, until a sync saw it
        self.assertIsNotNone(memory.rekey_pending(root, mine))
        self.assertIsNotNone(memory.rekey_pending(root, other))
        legacy.write_text(json.dumps({"to": mine}))
        memory.mark_rekey_pending(root, mine, "github.com/acme/old")  # replaces the older marker of this origin
        self.assertFalse(legacy.exists())
        self.assertEqual(json.loads(memory.rekey_pending(root, mine))["to"], mine)
        # Sync state: the folded file counts only for the origin it records; a write moves it to the new name.
        (root / "sync-state").mkdir()
        folded = root / "sync-state/github.com_acme_foo_bar.json"
        folded.write_text(json.dumps({"time": "t", "origin": other, "pull": "offline", "push": "nothing"}))
        self.assertIsNone(memory.read_sync_state(root, mine))
        self.assertEqual(memory.read_sync_state(root, other)["pull"], "offline")
        memory.write_sync_state(root, {"time": "2026-01-01T00:00:00+00:00", "origin": mine, "pull": "ok", "push": "ok"})
        self.assertTrue(folded.exists(), "another origin's state was removed")
        memory.write_sync_state(root, {"time": "2026-01-01T00:00:00+00:00", "origin": other, "pull": "ok", "push": "ok"})
        self.assertFalse(folded.exists())
        self.assertEqual(memory.read_sync_state(root, other)["pull"], "ok")

    def test_a_marker_removed_between_lookup_and_read_is_no_marker(self) -> None:
        # A background sync clears the marker after rekey_pending() saw the file: no FileNotFoundError escapes.
        root = Path(tempfile.mkdtemp(prefix="engram-toctou-")).resolve()
        self.addCleanup(shutil.rmtree, root, True)
        origin = "github.com/acme/renamed"
        memory.mark_rekey_pending(root, origin, "github.com/acme/app")
        real = Path.read_bytes

        def vanish(path: Path) -> bytes:
            if path.parent.name == "rekey-pending":
                path.unlink(missing_ok=True)
            return real(path)
        with patch.object(Path, "read_bytes", vanish):
            self.assertIsNone(memory.rekey_pending(root, origin))
        self.assertIsNone(memory.rekey_pending(root, origin))

    def test_personal_notes_travel_in_their_own_namespace(self) -> None:
        for name in ("mac", "linux"):
            self.install(name)
            self.setup_sync(name)
        self.save("mac", "area/one", "project from the mac")
        self.save("mac", "tools/editor", "personal from the mac", scope="personal")
        result = self.cli("mac", "sync")
        self.assertTrue(result["synced"] and result["personal"]["synced"] and result["personal"]["exported"], result)
        # linux has never had personal notes: its first sync creates the store and imports them.
        linux_personal = self.machines["linux"]["root"] / "personal"
        self.assertFalse(linux_personal.exists())
        self.assertTrue(self.cli("linux", "sync")["personal"]["synced"])
        self.assertEqual(self.bodies("linux", "personal"), {"personal from the mac"})
        self.assertEqual(self.bodies("linux"), {"project from the mac"})
        # Personal chunks live under personal/, project chunks under projects/<origin>/, never mixed.
        files = self.remote_files()
        personal = [f for f in files if f.startswith("personal/.engram/")]
        project = [f for f in files if f.startswith("projects/github.com/acme/app/.engram/")]
        self.assertEqual(sorted(personal + project), sorted(files))
        self.assertTrue(personal and project, files)
        clone = self.machines["mac"]["root"] / "sync"
        for name, prefix in ((personal, "pi-personal"), (project, "repo-")):
            for path in (f for f in name if f.endswith(".gz")):
                blob = subprocess.run(["git", "show", "origin/main:" + path], cwd=clone, check=True, capture_output=True).stdout
                rows = json.loads(gzip.decompress(blob))["observations"]
                self.assertTrue(all(r["project"].startswith(prefix) for r in rows), (path, rows))
        # Both machines save personal notes before either syncs: the manifests are unioned.
        self.save("mac", "tools/shell", "mac personal again", scope="personal")
        self.save("linux", "tools/pager", "linux personal", scope="personal")
        self.assertTrue(self.cli("mac", "sync")["personal"]["synced"])
        self.assertTrue(self.cli("linux", "sync")["personal"]["synced"])
        self.cli("mac", "sync")
        everything = {"personal from the mac", "mac personal again", "linux personal"}
        self.assertEqual(self.bodies("mac", "personal"), everything)
        self.assertEqual(self.bodies("linux", "personal"), everything)
        self.assertEqual(self.bodies("mac"), {"project from the mac"})  # personal never enters a project
        status = self.cli("linux", "status")["sync"]
        self.assertEqual((status["personal"]["pull"], status["personal"]["origin"]), ("ok", "personal"))
        self.assertTrue(status["personal"]["last_ok"])
        self.assertEqual(status["last"]["origin"], "github.com/acme/app")  # the project's own state
        self.assertEqual(memory.read_json(self.machines["linux"]["root"] / "sync-state.json")["origin"],
                         "github.com/acme/app")  # the machine-wide file stays a project's

    def test_an_empty_or_unused_personal_store_syncs_cleanly(self) -> None:
        for name in ("mac", "linux"):
            self.install(name)
            self.setup_sync(name)
        self.save("mac", "area/one", "project only")
        result = self.cli("mac", "sync")
        self.assertTrue(result["synced"] and result["personal"]["synced"], result)
        self.assertFalse(result["personal"]["exported"])
        self.assertFalse((self.machines["mac"]["root"] / "personal").exists())  # never used: never created
        self.assertFalse(any(f.startswith("personal/") for f in self.remote_files()))
        # A personal store whose database holds no rows exports nothing and reads as empty.
        root = self.machines["linux"]["root"]
        os.environ["PI_ENGRAM_HOME"] = str(root)
        info = memory.store_info(root, memory.repository(self.machines["linux"]["repo"]), "personal")
        with memory.locked(root) as fd:
            memory.run_core(root, info, ["export", str(self.base / "empty.json"), "--all"], fd)
        self.assertTrue((info["directory"] / "data/engram.db").exists())
        result = self.cli("linux", "sync")
        self.assertTrue(result["personal"]["synced"] and not result["personal"]["exported"], result)
        self.assertEqual(self.cli("linux", "search", "anything", "--scope", "personal")["sources"][0]["empty"], True)

    def test_a_repository_without_origin_still_syncs_personal_memory(self) -> None:
        for name in ("mac", "linux"):
            self.install(name)
            self.setup_sync(name)
        local = self.base / "mac" / "scratch"
        local.mkdir()
        git("init", "-q", cwd=local)
        self.cli("mac", "save", "--title", "t", "--topic", "tools/one", "--evidence", "test", "--scope", "personal",
                 "--confirm", text="personal from a local repository", cwd=local)
        result = self.cli("mac", "sync", cwd=local)
        self.assertFalse(result["synced"])
        self.assertIn("no network origin", result["reason"])
        self.assertTrue(result["personal"]["synced"] and result["personal"]["exported"], result)
        self.assertEqual(self.remote_files() and {f.split("/")[0] for f in self.remote_files()}, {"personal"})
        self.cli("linux", "sync")
        self.assertEqual(self.bodies("linux", "personal"), {"personal from a local repository"})

    def test_a_foreign_personal_chunk_is_refused_and_never_blocks_project_sync(self) -> None:
        for name in ("mac", "linux"):
            self.install(name)
            self.setup_sync(name)
        self.save("mac", "tools/one", "personal", scope="personal")
        self.cli("mac", "sync")
        # A project's row lands in the personal folder (a bug or a hand edit elsewhere).
        clone = self.machines["mac"]["root"] / "sync"
        chunks = clone / "personal/.engram/chunks"
        row = {"project": "repo-x", "scope": "project", "sync_id": "x", "revision_count": 1, "title": "t",
               "content": "foreign", "topic_key": "x/y", "type": "decision"}
        (chunks / "bad00001.jsonl.gz").write_bytes(gzip.compress(json.dumps({"observations": [row]}).encode()))
        manifest = json.loads((clone / "personal/.engram/manifest.json").read_text())
        manifest["chunks"].append({"id": "bad00001", "created_at": "z"})
        (clone / "personal/.engram/manifest.json").write_text(json.dumps(manifest))
        git("add", "-A", cwd=clone)
        git("commit", "-q", "-m", "foreign", cwd=clone)
        git("push", "-q", "origin", "HEAD:main", cwd=clone)
        self.save("linux", "area/one", "linux project")
        result = self.cli("linux", "sync")
        self.assertTrue(result["synced"], result)  # the project still synced and pushed
        self.assertFalse(result["personal"]["synced"])
        self.assertIn("foreign records", result["personal"]["error"])
        self.assertEqual(self.bodies("linux", "personal"), set())  # nothing imported, not even the good chunk
        self.cli("mac", "sync")
        self.assertIn("linux project", self.bodies("mac"))
        self.assertIn("personal memory sync failed", self.cli("linux", "recall")["sync_warning"])

    def test_a_stale_rebase_is_aborted_before_pulling(self) -> None:
        for name in ("mac", "linux"):
            self.install(name)
            self.setup_sync(name)
        self.save("mac", "area/one", "one")
        self.assertTrue(self.cli("mac", "sync")["synced"])
        self.cli("linux", "sync")
        self.cli("mac", "sync")
        # Both clones change one file differently; linux's pull stops mid-rebase (as a timeout would leave it).
        for name, text in (("mac", "a\n"), ("linux", "b\n")):
            clone = self.machines[name]["root"] / "sync"
            (clone / "stray.txt").write_text(text)
            git("add", "stray.txt", cwd=clone)
            git("commit", "-q", "-m", name, cwd=clone)
        git("push", "-q", "origin", "HEAD:main", cwd=self.machines["mac"]["root"] / "sync")
        clone = self.machines["linux"]["root"] / "sync"
        subprocess.run(["git", "-C", str(clone), "pull", "--rebase", "-q", "origin", "main"], capture_output=True)
        self.assertTrue((clone / ".git/rebase-merge").exists() or (clone / ".git/rebase-apply").exists())
        result = self.cli("linux", "sync")
        self.assertEqual(result["recovered"], "aborted a stale rebase")
        self.assertFalse((clone / ".git/rebase-merge").exists() or (clone / ".git/rebase-apply").exists())

    # Rekey: copy a project's store to another origin key.
    RENAMED = "git@github.com:acme/renamed.git"

    def rows(self, name: str, origin: str) -> list[tuple]:
        """Every row of an origin's store (soft-deleted ones too), straight from its database."""
        root = self.machines[name]["root"]
        info = memory.origin_store(root, origin)
        path = info["directory"] / "data/engram.db"
        if not path.exists():
            return []
        db = sqlite3.connect(path)
        try:
            return db.execute("SELECT project, scope, type, topic_key, title, content, revision_count, sync_id, "
                              "deleted_at FROM observations ORDER BY sync_id").fetchall()
        finally:
            db.close()

    def core_save(self, name: str, origin: str, topic: str, body: str) -> None:
        """A save straight into an origin's store: the same topic again is a new revision."""
        root = self.machines[name]["root"]
        info = memory.origin_store(root, origin)
        with memory.locked(root) as fd:
            memory.run_core(root, info, ["save", "--project", info["project"], "--scope", "project", "--type",
                            "decision", "--topic", topic, "--", topic, body], fd)

    def test_rekey_copies_notes_revisions_and_topics_and_a_second_run_is_a_no_op(self) -> None:
        self.install("mac")
        root, app = self.machines["mac"]["root"], self.machines["mac"]["repo"]
        self.core_save("mac", "github.com/acme/app", "area/one", "one v1")
        self.core_save("mac", "github.com/acme/app", "area/one", "one v2")  # revision 2
        self.core_save("mac", "github.com/acme/app", "area/two", "two")
        self.core_save("mac", "github.com/acme/app", "area/gone", "deleted")
        old = memory.origin_store(root, "github.com/acme/app")
        db = sqlite3.connect(old["directory"] / "data/engram.db")
        db.execute("UPDATE observations SET deleted_at='2026-12-01 00:00:00' WHERE topic_key='area/gone'")
        db.commit()
        db.close()
        before = self.rows("mac", "github.com/acme/app")
        files = sorted(str(p.relative_to(old["directory"])) for p in old["directory"].rglob("*"))
        new = memory.origin_store(root, "github.com/acme/renamed")
        # The plan: a URL or host/owner/repo on either side, from any directory; nothing written.
        plan = self.cli("mac", "rekey", "--from", "https://github.com/Acme/App.git", "--to", self.RENAMED,
                        cwd=self.base)
        self.assertEqual((plan["dry_run"], plan["from"], plan["to"], plan["notes"], plan["rows"], plan["to_copy"],
                          plan["target_existed"]), (True, "github.com/acme/app", "github.com/acme/renamed", 2, 3, 3, False))
        self.assertIn("--confirm", plan["next"])
        self.assertFalse(new["directory"].exists())
        done = self.cli("mac", "rekey", "--from", "github.com/acme/app", "--to", "github.com/acme/renamed", "--confirm")
        self.assertTrue(done["rekeyed"], done)
        self.assertIsNone(done["backup_id"])  # a new store: nothing to back up
        self.assertNotIn("sync", done)  # sync not set up
        self.assertIn("agent-memory doctor", done["next"])
        # Notes, revisions, topics, sync ids and soft deletes under the new key; the old key unchanged.
        copied = self.rows("mac", "github.com/acme/renamed")
        self.assertEqual([row[1:] for row in copied], [row[1:] for row in before])
        self.assertEqual({row[0] for row in copied}, {new["project"]})
        self.assertIn(("area/one", "one v2", 2), {(row[3], row[5], row[6]) for row in copied})
        self.assertEqual(self.rows("mac", "github.com/acme/app"), before)
        self.assertEqual(sorted(str(p.relative_to(old["directory"])) for p in old["directory"].rglob("*")), files)
        # A second run is a no-op: no import, no backup, nothing changed.
        again = self.cli("mac", "rekey", "--from", "github.com/acme/app", "--to", "github.com/acme/renamed", "--confirm")
        self.assertEqual((again["rekeyed"], again["to_copy"], again["target_existed"]), (False, 0, True))
        self.assertIn("already rekeyed", again["reason"])
        self.assertEqual(self.rows("mac", "github.com/acme/renamed"), copied)
        self.assertFalse((root / "backups" / new["key"]).exists())
        # The checkout moves to the new origin and uses the copy; the old key keeps working for the archive.
        git("remote", "set-url", "origin", self.RENAMED, cwd=app)
        self.assertEqual(self.cli("mac", "status")["identity"], "origin github.com/acme/renamed")
        self.assertEqual(self.bodies("mac"), {"one v2", "two"})
        self.save("mac", "new/only", "saved under the new key")
        self.core_save("mac", "github.com/acme/app", "area/one", "one v3")  # the archive moved on meanwhile
        plan = self.cli("mac", "rekey", "--from", "github.com/acme/app", "--to", "github.com/acme/renamed")
        self.assertEqual((plan["to_copy"], plan["target_existed"]), (1, True))
        done = self.cli("mac", "rekey", "--from", "github.com/acme/app", "--to", "github.com/acme/renamed", "--confirm")
        self.assertTrue(done["rekeyed"] and done["backup_id"], done)  # an existing target is backed up first
        self.assertEqual(self.bodies("mac"), {"one v3", "two", "saved under the new key"})  # merged, no duplicates
        self.assertEqual(len(self.rows("mac", "github.com/acme/renamed")), 4)
        # Refusals and nothing-to-do answers.
        self.assertIn("same origin", self.cli("mac", "rekey", "--from", "github.com/acme/app", "--to", ORIGIN,
                                              success=False)["error"])
        self.assertIn("network origin", self.cli("mac", "rekey", "--from", "/srv/app.git", "--to", self.RENAMED,
                                                 success=False)["error"])
        absent = self.cli("mac", "rekey", "--from", "github.com/acme/none", "--to", self.RENAMED, "--confirm")
        self.assertFalse(absent["rekeyed"])
        self.assertIn("no store for --from", absent["reason"])

    def test_a_rekeyed_store_reaches_another_machine_through_sync(self) -> None:
        for name in ("mac", "linux"):
            self.install(name)
            self.setup_sync(name)
        mac, linux = self.machines["mac"]["repo"], self.machines["linux"]["repo"]
        for checkout in (mac, linux):  # two unrelated histories: mac's commits are unknown on linux
            (checkout / "pkg").mkdir()
            (checkout / "pkg/kept.py").write_text(checkout.parent.name + "\n")
            git("add", "-A", cwd=checkout)
            git("-c", "commit.gpgsign=false", "commit", "-q", "-m", "base", cwd=checkout)
        head = git("rev-parse", "HEAD", cwd=mac).strip()
        self.save("mac", "area/one", "first")
        self.save("mac", "area/paths", "cites pkg/kept.py and pkg/gone.py")
        self.core_save("mac", "github.com/acme/app", "area/rev", "rev v1")
        self.core_save("mac", "github.com/acme/app", "area/rev", "rev v2")
        self.assertTrue(self.cli("mac", "sync")["synced"])
        self.assertTrue(self.cli("linux", "sync")["synced"])
        self.core_save("mac", "github.com/acme/app", "area/gone", "deleted before the rekey")
        db = sqlite3.connect(memory.origin_store(self.machines["mac"]["root"], "github.com/acme/app")["directory"]
                             / "data/engram.db")
        db.execute("UPDATE observations SET deleted_at='2026-12-01 00:00:00' WHERE topic_key='area/gone'")
        db.commit()
        db.close()
        linux_old = self.rows("linux", "github.com/acme/app")
        done = self.cli("mac", "rekey", "--from", ORIGIN, "--to", self.RENAMED, "--confirm")
        self.assertTrue(done["rekeyed"] and done["sync"]["synced"] and done["sync"]["exported"], done)
        self.assertEqual(done["sync"]["origin"], "github.com/acme/renamed")
        self.assertTrue(any(f.startswith("projects/github.com/acme/renamed/.engram/chunks/") for f in self.remote_files()))
        # Another machine imports the new key's chunks at its first sync from a checkout of the new origin.
        git("remote", "set-url", "origin", "https://github.com/acme/renamed", cwd=linux)
        self.assertEqual(self.rows("linux", "github.com/acme/renamed"), [])
        result = self.cli("linux", "sync")
        self.assertTrue(result["synced"], result)
        self.assertEqual([row[1:] for row in self.rows("linux", "github.com/acme/renamed")],
                         [row[1:] for row in self.rows("mac", "github.com/acme/renamed")])
        self.assertIn(("area/rev", "rev v2", 2), {(row[3], row[5], row[6]) for row in self.rows("linux", "github.com/acme/renamed")})
        # The soft delete travelled too: linux holds the row, deleted.
        self.assertIn(("area/gone", "2026-12-01 00:00:00"),
                      {(row[3], row[8]) for row in self.rows("linux", "github.com/acme/renamed")})
        self.assertEqual(self.rows("linux", "github.com/acme/app"), linux_old)  # its old key untouched
        # Rekeying there too adds nothing: the imported chunks kept the notes' sync ids.
        self.assertIn("already rekeyed", self.cli("linux", "rekey", "--from", ORIGIN, "--to", self.RENAMED)["reason"])
        # The doctor after the rekey lists the cited paths and commits to review on that checkout.
        report = self.cli("linux", "doctor", "--json")
        self.assertEqual([item["path"] for item in report["dead_paths"]], ["pkg/gone.py"])
        self.assertEqual({item["commit"] for item in report["unknown_commits"]}, {head})
        self.assertEqual({item["title"] for item in report["unknown_commits"]}, {"area/one", "area/paths"})
        git("remote", "set-url", "origin", self.RENAMED, cwd=mac)
        self.assertEqual(self.cli("mac", "doctor", "--json")["unknown_commits"], [])  # mac has that history

    def staging(self, name: str) -> list[str]:
        return sorted(path.name for path in (self.machines[name]["root"] / "projects").glob(".rekey-*"))

    def test_a_failed_or_partial_import_never_leaves_the_target_half_written(self) -> None:
        self.install("mac")
        root = self.machines["mac"]["root"]
        for topic in ("area/one", "area/two", "area/three"):
            self.core_save("mac", "github.com/acme/app", topic, topic + " body")
        before = self.rows("mac", "github.com/acme/app")
        new = memory.origin_store(root, "github.com/acme/renamed")
        rekey = ("rekey", "--from", "github.com/acme/app", "--to", "github.com/acme/renamed", "--confirm")
        # A new target: a failing import (after writing one row) or a partial one creates no store at all.
        for core, reason in ((FAILING_IMPORT_CORE, "Engram failed (exit 3)"), (PARTIAL_IMPORT_CORE, "copied 1 of 3 rows")):
            self.install("mac", core)
            error = self.cli("mac", *rekey, success=False)["error"]
            self.assertIn(reason, error)
            self.assertIn("the --from store is unchanged, nothing was promoted to --to", error)
            self.assertNotIn("backed up", error)
            self.assertFalse(new["directory"].exists())
            self.assertEqual(self.staging("mac"), [])  # the staged store and the exports are gone
            self.assertEqual(self.rows("mac", "github.com/acme/app"), before)
        # The temporary exports never touch --from, dry run or not.
        self.install("mac")
        files = sorted(str(p.relative_to(root / "projects")) for p in (root / "projects").rglob("*"))
        self.cli("mac", *rekey[:-1])
        self.assertEqual(sorted(str(p.relative_to(root / "projects")) for p in (root / "projects").rglob("*")), files)
        self.assertTrue(self.cli("mac", *rekey)["rekeyed"])
        # An existing target: unchanged by a failed or partial import, and the error names its backup.
        self.core_save("mac", "github.com/acme/app", "area/four", "four body")
        target = self.rows("mac", "github.com/acme/renamed")
        for core in (FAILING_IMPORT_CORE, PARTIAL_IMPORT_CORE):
            self.install("mac", core)
            error = self.cli("mac", *rekey, success=False)["error"]
            backup_id = re.search(rf"the --to store was backed up first \(({BACKUP_ID})\)", error)
            self.assertTrue(backup_id, error)
            self.assertTrue((root / "backups" / new["key"] / (backup_id[1] + ".sqlite")).is_file())
            self.assertEqual(self.rows("mac", "github.com/acme/renamed"), target)
            self.assertEqual(self.staging("mac"), [])
        # A rekey killed between the two renames of a promotion: the next one puts the data back and clears
        # the stale workspace; data on both sides is left for the user to compare.
        self.install("mac")
        (root / "projects/.rekey-stale/store").mkdir(parents=True)
        (new["directory"] / "data").rename(new["directory"] / "data.replaced")
        plan = self.cli("mac", *rekey[:-1])
        self.assertEqual((plan["dry_run"], plan["to_copy"]), (True, 1))
        self.assertEqual(self.rows("mac", "github.com/acme/renamed"), target)
        self.assertEqual(self.staging("mac"), [])
        (new["directory"] / "data.replaced").mkdir()
        self.assertIn("interrupted rekey", self.cli("mac", *rekey, success=False)["error"])
        (new["directory"] / "data.replaced").rmdir()
        done = self.cli("mac", *rekey)
        self.assertTrue(done["rekeyed"] and re.fullmatch(BACKUP_ID, done["backup_id"]), done)
        self.assertIn(("area/four", "four body"), {(row[3], row[5]) for row in self.rows("mac", "github.com/acme/renamed")})

    def test_rekey_never_downgrades_the_target_and_reports_topic_collisions(self) -> None:
        self.install("mac")
        self.core_save("mac", "github.com/acme/app", "area/one", "one v1")
        self.core_save("mac", "github.com/acme/app", "area/one", "one v2")
        rekey = ("rekey", "--from", "github.com/acme/app", "--to", "github.com/acme/renamed")
        self.assertEqual(self.cli("mac", *rekey)["topic_collisions"], [])
        self.assertTrue(self.cli("mac", *rekey, "--confirm")["rekeyed"])
        self.core_save("mac", "github.com/acme/renamed", "area/one", "one v3 under --to")  # newer in --to
        self.core_save("mac", "github.com/acme/renamed", "area/shared", "saved under --to")
        self.core_save("mac", "github.com/acme/app", "area/shared", "saved under --from")  # another note
        self.core_save("mac", "github.com/acme/app", "area/three", "three")
        plan = self.cli("mac", *rekey)
        self.assertEqual((plan["to_copy"], plan["topic_collisions"]), (2, ["area/shared"]), plan)
        self.assertIn("ambiguous", plan["warning"])
        done = self.cli("mac", *rekey, "--confirm")
        self.assertTrue(done["rekeyed"], done)
        self.assertEqual(done["topic_collisions"], ["area/shared"])
        # The full --from payload was imported, yet --to keeps its newer revision of area/one.
        self.assertEqual(sorted((row[3], row[5], row[6]) for row in self.rows("mac", "github.com/acme/renamed")),
                         [("area/one", "one v3 under --to", 3), ("area/shared", "saved under --from", 1),
                          ("area/shared", "saved under --to", 1), ("area/three", "three", 1)])

    def test_a_failed_sync_after_rekey_says_push_first_and_a_rerun_retries_it(self) -> None:
        self.install("mac")
        self.setup_sync("mac")
        root = self.machines["mac"]["root"]
        self.save("mac", "area/one", "first")
        self.assertTrue(self.cli("mac", "sync")["synced"])
        rekey = ("rekey", "--from", ORIGIN, "--to", self.RENAMED, "--confirm")
        pushed = lambda: any(f.startswith("projects/github.com/acme/renamed/") for f in self.remote_files())  # noqa: E731
        # A sync that records nothing (another sync held its lock) still leaves the push pending.
        args = argparse.Namespace(source=ORIGIN, target=self.RENAMED, confirm=True)
        busy = {"synced": False, "reason": "another sync is still running"}
        with memory.patched("sync", return_value=busy):
            result = memory.rekey_command(args, root, None)
        self.assertEqual((result["rekeyed"], result["incomplete"], result["sync"]), (True, "sync", busy))
        self.assertIn("local to this machine only", result["next"])
        self.assertIsNotNone(memory.rekey_pending(root, "github.com/acme/renamed"))
        # Offline: the rerun retries the sync of --to (the copy is done) and fails again, exit 2.
        self.remote.rename(self.base / "gone.git")
        offline = self.cli("mac", *rekey, code=2)
        self.assertEqual((offline["rekeyed"], offline["to_copy"], offline["incomplete"]), (False, 0, "sync"), offline)
        self.assertFalse(offline["sync"]["synced"])
        self.assertIn("rekey --from github.com/acme/app --to github.com/acme/renamed --confirm", offline["next"])
        self.assertIn("push it before switching other machines", offline["next"])
        (self.base / "gone.git").rename(self.remote)
        self.assertFalse(pushed())
        # Back online: the rerun pushes the copy; once synced, a rerun is a complete no-op.
        retried = self.cli("mac", *rekey)
        self.assertTrue(retried["sync"]["synced"] and not retried["rekeyed"], retried)
        self.assertNotIn("incomplete", retried)
        self.assertIn("git remote set-url origin", retried["next"])
        self.assertTrue(pushed())
        self.assertIsNone(memory.rekey_pending(root, "github.com/acme/renamed"))
        again = self.cli("mac", *rekey)
        self.assertNotIn("sync", again)
        self.assertIn("already rekeyed", again["reason"])

    def test_promotion_rolls_back_on_ctrl_c_between_its_renames(self) -> None:
        info = {"directory": self.base / "target"}
        stage = {"directory": self.base / "stage"}
        workspace = self.base / "workspace"
        for path, body in ((info["directory"] / "data", "old"), (stage["directory"] / "data", "new")):
            path.mkdir(parents=True)
            (path / "engram.db").write_text(body)
        workspace.mkdir()
        real, calls = os.rename, []

        def rename(source: Any, target: Any) -> None:
            calls.append(source)
            if len(calls) == 2:  # the staged data moving in
                raise KeyboardInterrupt
            real(source, target)
        with patch.object(memory.os, "rename", side_effect=rename), self.assertRaises(KeyboardInterrupt):
            memory.promote(stage, info, True, workspace)
        self.assertEqual((info["directory"] / "data/engram.db").read_text(), "old")
        self.assertFalse((info["directory"] / "data.replaced").exists())

    def test_an_interrupted_promotion_is_refused_by_every_command_until_rekey_recovers_it(self) -> None:
        self.install("mac")
        self.setup_sync("mac")
        root = self.machines["mac"]["root"]
        self.save("mac", "area/one", "first")
        rekey = ("rekey", "--from", ORIGIN, "--to", self.RENAMED)
        self.assertTrue(self.cli("mac", *rekey, "--confirm")["sync"]["synced"])
        renamed = self.checkout("renamed", self.RENAMED)
        new = memory.origin_store(root, "github.com/acme/renamed")
        old = memory.origin_store(root, "github.com/acme/app")
        target = self.rows("mac", "github.com/acme/renamed")
        # Killed between the two renames: --to's notes are in data.replaced/, no data/.
        (new["directory"] / "data").rename(new["directory"] / "data.replaced")
        for args in (("recall",), ("save", "--title", "t", "--topic", "area/t", "--evidence", "test", "--type",
                                   "decision", "--confirm"), ("sync",), ("search", "first"), ("doctor", "--json")):
            error = self.cli("mac", *args, text="body" if args[0] == "save" else None, cwd=renamed,
                             success=False)["error"]
            self.assertIn("interrupted rekey left this store's notes in data.replaced/", error, args)
            self.assertFalse((new["directory"] / "data").exists(), args)  # no empty database beside them
        # A rekey from that store as --from puts its notes back first instead of reading it as empty.
        (old["directory"] / "data").rename(old["directory"] / "data.replaced")
        plan = self.cli("mac", "rekey", "--from", self.RENAMED, "--to", "github.com/acme/third")
        self.assertEqual((plan["dry_run"], plan["rows"]), (True, 1), plan)
        self.assertTrue((new["directory"] / "data/engram.db").exists())
        self.assertFalse((new["directory"] / "data.replaced").exists())
        self.assertEqual(self.rows("mac", "github.com/acme/renamed"), target)
        # As --to (here the original store, set aside too): the rekey's own dry run recovers it.
        self.assertIn("interrupted rekey", self.cli("mac", "recall", success=False)["error"])
        self.cli("mac", "rekey", "--from", self.RENAMED, "--to", ORIGIN)
        self.assertEqual(self.bodies("mac"), {"first"})
        self.cli("mac", "recall", cwd=renamed)
        # As --to with --from absent or mistyped: --to is put back before --from is looked up.
        (old["directory"] / "data").rename(old["directory"] / "data.replaced")
        plan = self.cli("mac", "rekey", "--from", "github.com/acme/typo", "--to", ORIGIN)
        self.assertIn("no store for --from", plan["reason"])
        self.assertIn("put back the notes", plan["recovered"])
        self.assertEqual(self.bodies("mac"), {"first"})
        # Both data/ and data.replaced/: every command says to compare by hand, and rekey refuses to choose.
        (old["directory"] / "data.replaced").mkdir()
        self.assertIn("beside data/ in this store", self.cli("mac", "recall", success=False)["error"])
        self.assertIn("compare them with its backups by hand",
                      self.cli("mac", "rekey", "--from", self.RENAMED, "--to", ORIGIN, success=False)["error"])
        (old["directory"] / "data.replaced").rmdir()

    def pushes(self) -> int:
        """Commits of the memory repository touching the rekey target's folder."""
        return len(git("log", "--oneline", "main", "--", "projects/github.com/acme/renamed",
                       cwd=self.remote).splitlines())

    def test_an_interrupted_or_overtaken_post_rekey_sync_never_reads_as_pushed(self) -> None:
        self.install("mac")
        self.setup_sync("mac")
        root = self.machines["mac"]["root"]
        self.save("mac", "area/one", "first")
        rekey = ("rekey", "--from", ORIGIN, "--to", self.RENAMED, "--confirm")
        args = argparse.Namespace(source=ORIGIN, target=self.RENAMED, confirm=True)
        self.assertTrue(self.cli("mac", *rekey)["sync"]["synced"])  # --to now synced once (sync_ok)
        self.assertIsNone(memory.rekey_pending(root, "github.com/acme/renamed"))
        # Ctrl-C during the post-rekey sync: the pending push was recorded with the promotion.
        self.core_save("mac", "github.com/acme/app", "area/two", "second")
        with memory.patched("sync", side_effect=KeyboardInterrupt), self.assertRaises(KeyboardInterrupt):
            memory.rekey_command(args, root, None)
        self.assertTrue(memory.sync_ok(memory.read_sync_state(root, "github.com/acme/renamed")))
        self.assertIsNotNone(memory.rekey_pending(root, "github.com/acme/renamed"))
        self.assertIn("not pushed yet", memory.sync_warning(root, memory.repository(self.checkout("renamed", self.RENAMED))))
        before = self.pushes()
        retried = self.cli("mac", *rekey)
        self.assertTrue(retried["sync"]["synced"] and not retried["rekeyed"], retried)
        self.assertNotIn("incomplete", retried)
        self.assertEqual(self.pushes(), before + 1)
        self.assertIsNone(memory.rekey_pending(root, "github.com/acme/renamed"))
        # An older sync of --to that exported before the rekey and pushes after it (the rekey's own sync
        # gave up on the sync lock it held) writes a good sync state; the push stays pending.
        self.core_save("mac", "github.com/acme/renamed", "area/local", "saved under --to")  # its chunk to push
        self.core_save("mac", "github.com/acme/app", "area/three", "third")
        real, inner = memory.sync_git, {}

        def sync_git(clone: Path, *command: str, **options: Any) -> Any:
            if command[:1] == ("push",) and not inner:
                with memory.patched("SYNC_LOCK_WAIT", 0.3):
                    inner.update(memory.rekey_command(args, root, None))
            return real(clone, *command, **options)
        with memory.patched("sync_git", side_effect=sync_git):
            stale = memory.sync(root, {}, project=memory.origin_store(root, "github.com/acme/renamed"))
        self.assertEqual((inner["rekeyed"], inner["incomplete"]), (True, "sync"), inner)
        self.assertIn("another sync is still running", inner["sync"]["reason"])
        self.assertTrue(stale["synced"], stale)
        self.assertTrue(memory.sync_ok(memory.read_sync_state(root, "github.com/acme/renamed")))
        self.assertIsNotNone(memory.rekey_pending(root, "github.com/acme/renamed"))
        before = self.pushes()
        retried = self.cli("mac", *rekey)
        self.assertTrue(retried["sync"]["synced"] and not retried["rekeyed"] and retried["sync"]["exported"], retried)
        self.assertEqual(self.pushes(), before + 1)
        self.assertIsNone(memory.rekey_pending(root, "github.com/acme/renamed"))
        self.assertIn("already rekeyed", self.cli("mac", *rekey)["reason"])
        # A corrupt sync.json after the promotion: the copy's outcome is kept, incomplete, exit 2.
        self.core_save("mac", "github.com/acme/app", "area/four", "fourth")
        (root / "sync.json").write_text(json.dumps({"format": 1, "remote": "not a url"}))
        done = self.cli("mac", *rekey, code=2)
        self.assertTrue(done["rekeyed"] and re.fullmatch(BACKUP_ID, done["backup_id"]), done)
        self.assertEqual(done["incomplete"], "sync")
        self.assertIn("sync.json", done["sync"]["error"])
        self.assertIsNotNone(memory.rekey_pending(root, "github.com/acme/renamed"))

    def spawns(self) -> Any:
        """Records the detached `sync --background` starts; every other process (git) runs for real."""
        real = subprocess.Popen
        recorder = MagicMock()

        def popen(args: list[str], *rest: Any, **options: Any) -> Any:
            if args[-2:] == ["sync", "--background"]:
                return recorder(args, *rest, **options)
            return real(args, *rest, **options)
        return patch.object(memory.subprocess, "Popen", side_effect=popen), recorder

    def checkout(self, name: str, origin: str | None) -> Path:
        path = self.base / "mac" / name
        path.mkdir(parents=True)
        git("init", "-q", cwd=path)
        if origin:
            git("remote", "add", "origin", origin, cwd=path)
        return path

    def test_recall_and_save_start_a_background_sync_at_most_once_a_minute_per_project(self) -> None:
        self.install("mac")
        root = self.machines["mac"]["root"]
        app = self.machines["mac"]["repo"]
        other = self.checkout("other", "git@github.com:acme/other.git")
        local, scratch = self.checkout("local", None), self.checkout("scratch", None)
        os.environ.pop("PI_ENGRAM_SYNC")
        patcher, popen = self.spawns()
        with patcher:
            memory.start_background_sync(root, app)
            popen.assert_not_called()  # not configured
            memory.atomic_json(root / "sync.json", {"format": 1, "remote": "file:///x"})
            (root / "sync-started").touch()  # the former machine-wide stamp no longer holds anything back
            memory.start_background_sync(root, app)
            memory.start_background_sync(root, app)
            self.assertEqual(popen.call_count, 1)
            self.assertFalse((root / "sync-started").exists())
            self.assertEqual(popen.call_args.args[0][-2:], ["sync", "--background"])
            self.assertEqual(popen.call_args.kwargs["cwd"], app)
            self.assertTrue(popen.call_args.kwargs["start_new_session"])
            # Another project opened within the interval syncs too, once.
            memory.start_background_sync(root, other)
            memory.start_background_sync(root, other)
            self.assertEqual(popen.call_count, 2)
            self.assertEqual(popen.call_args.kwargs["cwd"], other)
            # Repositories whose memory stays local sync only the personal store: one stamp for all of them.
            memory.start_background_sync(root, local)
            memory.start_background_sync(root, scratch)
            self.assertEqual(popen.call_count, 3)
            self.assertEqual(sorted(path.name for path in (root / "sync-throttle").iterdir()),
                             ["github.com_acme_app.stamp", "github.com_acme_other.stamp", "personal.stamp"])
            stamp = memory.throttle_path(root, "github.com/acme/app")
            os.utime(stamp, (time.time() - 120, time.time() - 120))
            memory.start_background_sync(root, app)
            self.assertEqual(popen.call_count, 4)
            os.environ["PI_ENGRAM_SYNC"] = "manual"
            for path in (root / "sync-throttle").iterdir():
                path.unlink()
            for cwd in (app, other, local):
                memory.start_background_sync(root, cwd)
            self.assertEqual(popen.call_count, 4)

    def test_a_busy_sync_lock_waits_then_leaves_the_retry_to_the_next_trigger(self) -> None:
        self.install("mac")
        self.setup_sync("mac")
        root, app = self.machines["mac"]["root"], self.machines["mac"]["repo"]
        repo = memory.repository(app)
        self.save("mac", "area/one", "one")
        os.environ.pop("PI_ENGRAM_SYNC")
        holder = os.open(root / "sync.lock", os.O_CREAT | os.O_RDWR, 0o600)
        self.addCleanup(os.close, holder)
        patcher, popen = self.spawns()
        with patcher, memory.patched("SYNC_LOCK_WAIT", 0.3):
            memory.start_background_sync(root, app)
            self.assertEqual(popen.call_count, 1)
            # Still busy after the bounded wait: the sync gives up and drops this project's stamp only.
            memory.start_background_sync(root, self.checkout("other", "git@github.com:acme/other.git"))
            fcntl.flock(holder, fcntl.LOCK_EX | fcntl.LOCK_NB)
            started = time.monotonic()
            result = memory.sync(root, repo)
            self.assertGreaterEqual(time.monotonic() - started, 0.3)
            self.assertFalse(result["synced"])
            self.assertIn("another sync is still running", result["reason"])
            self.assertFalse(memory.throttle_path(root, "github.com/acme/app").exists())
            self.assertTrue(memory.throttle_path(root, "github.com/acme/other").exists())
            self.assertIsNone(memory.read_sync_state(root, "github.com/acme/app"))
            # So the next trigger retries at once instead of waiting out the interval.
            memory.start_background_sync(root, app)
            self.assertEqual(popen.call_count, 3)
            # A lock released within the wait: the sync runs after it.
            threading.Timer(0.2, fcntl.flock, (holder, fcntl.LOCK_UN)).start()
            with memory.patched("SYNC_LOCK_WAIT", 10.0):
                result = memory.sync(root, repo)
        self.assertTrue(result["synced"], result)
        self.assertTrue(result["exported"])
        self.assertTrue(memory.throttle_path(root, "github.com/acme/app").exists())

    def lane_env(self) -> dict[str, str]:
        """A delegated lane's environment, built as a lane's harness does (lane_exec_env): LOOMATIC_LANE, the
        lane's git shim first on PATH and its config-based pre-push hook. The lane holds no capability (no
        record under this HOME); this test's own lane, if any, is removed first."""
        guard = sys.modules.get("lane_authority")
        if guard is None:
            spec = importlib.util.spec_from_file_location("lane_authority", LANE_GUARD)
            assert spec is not None and spec.loader is not None
            guard = importlib.util.module_from_spec(spec)
            sys.modules["lane_authority"] = guard  # its dataclasses look their module up
            _bytecode, sys.dont_write_bytecode = sys.dont_write_bytecode, True  # no __pycache__ in mux/lib
            try:
                spec.loader.exec_module(guard)
            finally:
                sys.dont_write_bytecode = _bytecode
        shims = os.path.realpath(guard.shims_dir())
        env = {key: value for key, value in os.environ.items()
               if not key.startswith(("LOOMATIC_LANE", "REX_BLOCK", "HERDR_PANE_ID", "GIT_CONFIG_COUNT",
                                      "GIT_CONFIG_KEY_", "GIT_CONFIG_VALUE_"))}
        env["PATH"] = os.pathsep.join(entry for entry in os.environ.get("PATH", "").split(os.pathsep)
                                      if entry and os.path.realpath(entry) != shims)
        # Record sys.executable at $HOME/.local/lib/loomatic/python3 so lane-shim.sh's fail-closed check accepts it.
        recorded = self.base / "home/.local/lib/loomatic/python3"
        recorded.parent.mkdir(parents=True, exist_ok=True)
        if not recorded.exists():
            recorded.symlink_to(sys.executable)
        env.update(LOOMATIC_LANE="lane-x", LOOMATIC_LANE_ALLOW="")
        env.update(guard.lane_exec_env(env, python=sys.executable))
        return env

    def test_the_lane_name_or_its_shim_marker_defers_the_push(self) -> None:
        """LOOMATIC_LANE or LOOMATIC_LANE_SHIMS is a lane. Mutation caught: in_lane reading only one of them."""
        names = ("LOOMATIC_LANE", "LOOMATIC_LANE_SHIMS")
        outside = {key: value for key, value in os.environ.items() if key not in names}
        for name in names:
            with self.subTest(name=name), patch.dict(os.environ, {**outside, name: "x"}, clear=True):
                self.assertTrue(memory.in_lane())
        with patch.dict(os.environ, outside, clear=True):
            self.assertFalse(memory.in_lane())

    def test_a_sync_inside_a_lane_commits_locally_and_leaves_the_push_to_one_outside(self) -> None:
        for name in ("mac", "linux"):
            self.install(name)
            self.setup_sync(name)
        root, clone = self.machines["mac"]["root"], self.machines["mac"]["root"] / "sync"
        self.save("mac", "area/one", "before the lane")
        self.save("mac", "tools/editor", "personal before the lane", scope="personal")
        self.assertTrue(self.cli("mac", "sync")["synced"])
        first = memory.read_sync_state(root, "github.com/acme/app")
        pushed = git("rev-parse", "main", cwd=self.remote).strip()
        memory.mark_rekey_pending(root, "github.com/acme/app", "github.com/acme/old")
        with patch.dict(os.environ, self.lane_env(), clear=True):
            self.save("mac", "area/two", "inside the lane")
            self.save("mac", "tools/shell", "personal inside the lane", scope="personal")
            result = self.cli("mac", "sync")
            # Pulled, imported, exported and committed in the shared clone; no push was tried.
            self.assertTrue(result["synced"] and result["exported"] and result["personal"]["synced"], result)
            self.assertEqual((result["pull"], result["push"]), ("ok", "deferred (lane)"))
            self.assertEqual(git("rev-parse", "main", cwd=self.remote).strip(), pushed)
            self.assertEqual(git("rev-list", "--count", "origin/main..HEAD", cwd=clone).strip(), "1")
            self.assertEqual(git("status", "--porcelain", cwd=clone).strip(), "")
            for origin in ("github.com/acme/app", "personal"):
                state = memory.read_sync_state(root, origin)
                self.assertEqual((state["pull"], state["push"], state.get("error")), ("ok", "deferred (lane)", None))
                self.assertTrue(memory.sync_ok(state) and not memory.sync_pushed(state), state)
            # Healthy for recall, but not a full sync: last_ok stays, and the rekey's push is still owed.
            self.assertEqual(memory.read_sync_state(root, "github.com/acme/app")["last_ok"], first["last_ok"])
            self.assertIsNotNone(memory.rekey_pending(root, "github.com/acme/app"))
            recall = self.cli("mac", "recall")  # no failure named; only the rekey's owed push
            self.assertIn("rekeyed into this project's memory", recall["sync_warning"])
            self.assertNotIn("failed", recall["text"])
            # The guard is in force, not weakened: the same push by hand is refused by the git shim and, past
            # it, by the lane's pre-push hook, with this clone's main as the owning default branch.
            for label, env in (("shim", os.environ),
                               ("pre-push hook", {**os.environ, "PATH": os.pathsep.join(
                                   entry for entry in os.environ["PATH"].split(os.pathsep)
                                   if entry != os.environ["LOOMATIC_LANE_SHIMS"])})):
                refused = subprocess.run(["git", "-C", str(clone), "push", "--quiet", "origin", "HEAD:main"], env=env,
                                         capture_output=True, text=True, timeout=60)
                self.assertNotEqual(refused.returncode, 0, label)
                self.assertIn("lacks the merge capability", refused.stderr, label)
            self.assertEqual(git("rev-parse", "main", cwd=self.remote).strip(), pushed)
            # The lane's shims on PATH check without LOOMATIC_LANE too: still deferred.
            self.save("mac", "area/three", "inside the lane, marker gone")
            unmarked = {key: value for key, value in os.environ.items() if key != "LOOMATIC_LANE"}
            with patch.dict(os.environ, unmarked, clear=True):
                self.assertEqual(self.cli("mac", "sync")["push"], "deferred (lane)")
        self.cli("linux", "sync")
        self.assertNotIn("inside the lane", self.bodies("linux"))
        # The next sync outside a lane pushes every commit the lane left.
        result = self.cli("mac", "sync")
        self.assertEqual((result["push"], result["synced"]), ("ok", True), result)
        self.assertEqual(git("rev-list", "--count", "origin/main..HEAD", cwd=clone).strip(), "0")
        self.assertIsNone(memory.rekey_pending(root, "github.com/acme/app"))
        self.assertNotEqual(memory.read_sync_state(root, "github.com/acme/app")["last_ok"], None)
        self.cli("linux", "sync")
        self.assertEqual(self.bodies("linux"), {"before the lane", "inside the lane", "inside the lane, marker gone"})
        self.assertEqual(self.bodies("linux", "personal"), {"personal before the lane", "personal inside the lane"})


if __name__ == "__main__":
    unittest.main()
