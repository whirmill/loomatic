#!/usr/bin/env python3
from __future__ import annotations

import contextlib
import hashlib
import io
import json
import os
import signal
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from pathlib import Path
from unittest.mock import patch

from bootstrap import BootstrapApp, BootstrapError
from bootstrap_app.install import INSTALL_LOCK, LOCK_TIMEOUT_ENV, install_lock
from bootstrap_sync import apply_directory_sync_plan, plan_directory_sync

SCRIPTS = Path(__file__).resolve().parents[2] / "installer/lib/loomatic_installer"
SINGLE = {"components": {"single": {"kind": "sync", "sync_roots": [{"source": "source", "target": "~/.managed", "type": "file"}]}}}


def ensure(condition: bool, message: str) -> None:
    if not condition:
        raise AssertionError(message)


def single_install(home: Path, repo: Path, *, dry_run: bool = False) -> str:
    output = io.StringIO()
    with contextlib.redirect_stdout(output):
        BootstrapApp(repo_root=repo, home=home, manifest=SINGLE, dry_run=dry_run).apply_install(
            components=["single"], dependencies=[], skip_dependency_install=True, deps_only=False)
    return output.getvalue()


# The child pauses inside the second component's directory sync, with the journal and the
# staging directory both in the home, until the parent's signal arrives.
CHILD = r"""
import sys, time
from pathlib import Path
sys.path.insert(0, sys.argv[1])
from bootstrap import BootstrapApp
import bootstrap_app.files as files
repo, home, marker = map(Path, sys.argv[2:5])
real_apply = files.apply_directory_sync_plan
def copy(source, target):
    marker.write_text("paused")
    time.sleep(60)
files.apply_directory_sync_plan = lambda plan: real_apply(plan, copy_file=copy)
manifest = {"components": {
    "first": {"kind": "sync", "sync_roots": [{"source": "first", "target": "~/.first", "type": "file"}]},
    "second": {"kind": "sync", "sync_roots": [{"source": "second", "target": "~/.second", "type": "directory", "delete": True}]},
}}
BootstrapApp(repo_root=repo, home=home, manifest=manifest, dry_run=False).apply_install(
    components=["first", "second"], dependencies=[], skip_dependency_install=True, deps_only=False)
"""


def home_state(home: Path) -> dict[str, bytes | None]:
    return {str(path.relative_to(home)): None if path.is_dir() else path.read_bytes() for path in home.rglob("*")}


class BootstrapAtomicityTests(unittest.TestCase):
    def test_managed_staging_never_follows_external_symlinks(self) -> None:
        import shutil
        for failure in (False, True):
            with tempfile.TemporaryDirectory() as raw:
                root=Path(raw); source=root/'source'; target=root/'target'; external=root/'external'
                source.mkdir();target.mkdir();external.mkdir()
                (source/'nested').mkdir()
                (source/'a').write_text('new');(source/'nested/file').write_text('new');(source/'z').write_text('new')
                (external/'file').write_text('keep');(external/'a').write_text('keep')
                (target/'a').symlink_to(external/'a');(target/'nested').symlink_to(external,target_is_directory=True)
                (target/'z').symlink_to(root/'missing');(target/'local').symlink_to(external,target_is_directory=True)
                copies=0
                def copy(src,dst):
                    nonlocal copies
                    copies+=1
                    if failure and copies==2: raise OSError('injected')
                    shutil.copy2(src,dst)
                try:apply_directory_sync_plan(plan_directory_sync(source,target,delete=True,exclude=['local/***']),copy_file=copy)
                except OSError:
                    ensure(failure,'unexpected copy failure')
                ensure((external/'file').read_text()=='keep' and (external/'a').read_text()=='keep','wrote through external symlink')
                ensure((target/'local').is_symlink(),'excluded link lost')
                if failure:ensure((target/'a').is_symlink() and (target/'nested').is_symlink(),'failed copy changed live links')
                else:ensure((target/'a').read_text()=='new' and (target/'nested/file').read_text()=='new' and not (target/'z').is_symlink(),'managed links not materialized')

    def test_retired_path_rolls_back(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            root=Path(raw); repo=root/'repo';home=root/'home';(repo/'installer/legacy').mkdir(parents=True);home.mkdir()
            (repo/'first').write_text('new');(home/'.retired').write_text('old')
            (repo/'installer/legacy/retired-paths.json').write_text(json.dumps({'first':{'~/.retired':hashlib.sha256(b'old').hexdigest()}}))
            manifest={'components':{'first':{'kind':'sync','sync_roots':[{'source':'first','target':'~/.first','type':'file'}]},
                                    'second':{'kind':'sync','sync_roots':[]}}}
            app=BootstrapApp(repo_root=repo,home=home,manifest=manifest,dry_run=False)
            app.doctor=lambda **kwargs: {'issues':[]}
            real_sync_component=app.sync_component
            def fail_second(name):
                if name=='second':
                    ensure(not (home/'.retired').exists(),'exact retired path was not moved');raise OSError('injected')
                real_sync_component(name)
            app.sync_component=fail_second
            try:app.apply_install(components=['first','second'],dependencies=[],skip_dependency_install=True,deps_only=False)
            except OSError:pass
            else:raise AssertionError('expected error')
            ensure((home/'.retired').read_text()=='old','retired path escaped rollback')

    def test_failed_copy_rolls_back_live_directory(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw)
            source, target = root / "source", root / "target"
            source.mkdir()
            target.mkdir()
            (source / "first").write_text("first", encoding="utf-8")
            (source / "second").write_text("second", encoding="utf-8")
            (target / "first").write_text("old", encoding="utf-8")
            (target / "local").write_text("local", encoding="utf-8")
            copied = 0

            def fail_second(source_path: Path, target_path: Path) -> None:
                nonlocal copied
                copied += 1
                if copied == 2:
                    raise OSError("injected copy failure")
                target_path.write_bytes(source_path.read_bytes())

            try:
                apply_directory_sync_plan(plan_directory_sync(source, target, delete=True, exclude=[]), copy_file=fail_second)
            except OSError as error:
                ensure("injected" in str(error), "unexpected failure")
            else:
                raise AssertionError("injected copy failure was not raised")
            ensure((target / "first").read_text(encoding="utf-8") == "old", "live tree changed after failed sync")
            ensure((target / "local").read_text(encoding="utf-8") == "local", "live tree cleanup ran before commit")
            ensure(not list(root.glob(".target.bootstrap-*")), "rollback/staging evidence leaked after rollback")

    def test_later_component_failure_restores_earlier_component(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw)
            repo, home = root / "repo", root / "home"
            repo.mkdir()
            home.mkdir()
            (repo / "first").write_text("new", encoding="utf-8")
            (repo / "second").write_text("new", encoding="utf-8")
            (home / ".first").write_text("old", encoding="utf-8")
            manifest = {
                "components": {
                    "first": {"kind": "sync", "sync_roots": [{"source": "first", "target": "~/.first", "type": "file"}]},
                    "second": {"kind": "sync", "sync_roots": [{"source": "second", "target": "~/.second", "type": "file"}]},
                }
            }
            app = BootstrapApp(repo_root=repo, home=home, manifest=manifest, dry_run=False)
            real_sync_component = app.sync_component

            def fail_after_first(name: str) -> None:
                if name == "second":
                    raise OSError("injected later component failure")
                real_sync_component(name)

            app.sync_component = fail_after_first  # type: ignore[method-assign]
            try:
                app.apply_install(components=["first", "second"], dependencies=[], skip_dependency_install=True, deps_only=False)
            except OSError as error:
                ensure("injected" in str(error), "unexpected component failure")
                pass
            else:
                raise AssertionError("later component failure was not raised")
            ensure((home / ".first").read_text(encoding="utf-8") == "old", "earlier component was not rolled back")
            ensure(not (home / ".second").exists(), "failed component left a target behind")
            ensure(not list(home.glob(".bootstrap-config-journal-*")), "configuration journal leaked after rollback")

    def test_codex_local_overlay_is_journaled_for_renderer_cleanup(self) -> None:
        app = BootstrapApp(
            repo_root=Path("/repo"),
            home=Path("/home"),
            manifest={"components": {"codex": {"kind": "sync_codex"}}},
            dry_run=False,
        )
        rollback_paths = app.configuration_rollback_paths(["codex"])
        ensure(
            Path("/home/.codex/config.local.toml") in rollback_paths,
            "Codex local overlay is not journaled before renderer cleanup",
        )
        ensure(
            Path("/home/.codex/skill-catalog") in rollback_paths,
            "the retired Codex skill catalog is not journaled before its removal",
        )

    def test_install_with_absent_home_creates_it_only_for_real_sync(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw)
            repo, home = root / "repo", root / "new-home"
            repo.mkdir()
            (repo / "source").write_text("managed", encoding="utf-8")
            manifest = {
                "components": {
                    "single": {"kind": "sync", "sync_roots": [{"source": "source", "target": "~/.managed", "type": "file"}]}
                }
            }
            dry_run = BootstrapApp(repo_root=repo, home=home, manifest=manifest, dry_run=True)
            dry_run.apply_install(components=["single"], dependencies=[], skip_dependency_install=True, deps_only=False)
            ensure(not home.exists(), "dry-run created an absent home")

            install = BootstrapApp(repo_root=repo, home=home, manifest=manifest, dry_run=False)
            install.apply_install(components=["single"], dependencies=[], skip_dependency_install=True, deps_only=False)
            ensure((home / ".managed").read_text(encoding="utf-8") == "managed", "install into absent home failed")
            ensure(not list(home.glob(".bootstrap-config-journal-*")), "journal leaked after successful install")

    def test_failure_with_absent_home_rolls_back_new_home(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw)
            repo, home = root / "repo", root / "new-home"
            repo.mkdir()
            (repo / "source").write_text("managed", encoding="utf-8")
            manifest = {"components": {"single": {"kind": "sync", "sync_roots": [{"source": "source", "target": "~/.managed", "type": "file"}]}}}
            app = BootstrapApp(repo_root=repo, home=home, manifest=manifest, dry_run=False)

            def fail_sync(name: str) -> None:
                raise OSError("injected sync failure")

            app.sync_component = fail_sync
            try:
                app.apply_install(components=["single"], dependencies=[], skip_dependency_install=True, deps_only=False)
            except OSError as error:
                ensure("injected" in str(error), "unexpected sync failure")
            else:
                raise AssertionError("injected sync failure was not raised")
            ensure(not home.exists(), "failed install left a new home behind")

    def test_second_install_waits_for_the_lock_then_fails(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw)
            repo, home = root / "repo", root / "home"
            repo.mkdir()
            home.mkdir()
            (repo / "source").write_text("managed", encoding="utf-8")
            output = io.StringIO()
            with patch.dict(os.environ, {LOCK_TIMEOUT_ENV: "0.5"}), install_lock(home, log=print):
                ensure((home / INSTALL_LOCK).is_file(), "the held lock has no file under ~/.local/state/loomatic")
                started = time.monotonic()
                try:
                    with contextlib.redirect_stdout(output):
                        BootstrapApp(repo_root=repo, home=home, manifest=SINGLE, dry_run=False).apply_install(
                            components=["single"], dependencies=[], skip_dependency_install=True, deps_only=False)
                except BootstrapError as error:
                    ensure("Another bootstrap install is running" in str(error) and "0.5s" in str(error), str(error))
                else:
                    raise AssertionError("a second install ran while the lock was held")
                ensure(time.monotonic() - started >= 0.5, "the second install did not wait for the lock")
                ensure("waiting up to 0.5s" in output.getvalue(), "the second install did not say it waits")
                ensure(not (home / ".managed").exists(), "the blocked install wrote into the home")
                started = time.monotonic()
                preview = single_install(home, repo, dry_run=True)
                ensure(time.monotonic() - started < 0.5 and "waiting" not in preview, "a dry run waited for the lock")
            ensure(list(home.iterdir()) == [], "the released lock left its file or directories in the home")

    def test_waiting_install_runs_once_the_lock_is_released(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw)
            repo, home = root / "repo", root / "home"
            repo.mkdir()
            (repo / "source").write_text("managed", encoding="utf-8")
            held, release = threading.Event(), threading.Event()

            def hold() -> None:
                with install_lock(home, log=print):
                    held.set()
                    release.wait(10)

            holder = threading.Thread(target=hold)
            holder.start()
            ensure(held.wait(10), "the holder never took the lock")
            timer = threading.Timer(0.3, release.set)
            timer.start()
            try:
                with patch.dict(os.environ, {LOCK_TIMEOUT_ENV: "10"}):
                    output = single_install(home, repo)
            finally:
                release.set()
                holder.join(10)
            ensure("waiting up to 10s" in output, "the second install did not wait")
            ensure((home / ".managed").read_text(encoding="utf-8") == "managed", "the waiting install did not run")
            ensure(not (home / INSTALL_LOCK).exists(), "the lock file outlived the install")

    def test_terminating_signal_rolls_back_and_cleans_up(self) -> None:
        for signum in (signal.SIGTERM, signal.SIGHUP):
            with tempfile.TemporaryDirectory() as raw:
                root = Path(raw)
                repo, home, marker = root / "repo", root / "home", root / "paused"
                (repo / "second").mkdir(parents=True)
                (repo / "first").write_text("new", encoding="utf-8")
                (repo / "second/a").write_text("new", encoding="utf-8")
                (home / ".second").mkdir(parents=True)
                (home / ".first").write_text("old", encoding="utf-8")
                (home / ".second/a").write_text("old", encoding="utf-8")
                (home / ".second/local").write_text("local", encoding="utf-8")
                before = home_state(home)
                child = subprocess.Popen([sys.executable, "-c", CHILD, str(SCRIPTS), str(repo), str(home), str(marker)],
                                         stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, text=True)
                try:
                    deadline = time.monotonic() + 30
                    while not marker.exists():
                        if child.poll() is not None:
                            raise AssertionError(f"child exited before the pause: {child.communicate()[1]}")
                        ensure(time.monotonic() < deadline, "child never reached the directory sync")
                        time.sleep(0.05)
                    ensure((home / ".first").read_text(encoding="utf-8") == "new", "the first component was not synced yet")
                    ensure(bool(list(home.glob(".bootstrap-config-journal-*"))), "no journal mid-configuration")
                    ensure(bool(list(home.glob("..second.bootstrap-*"))), "no staging directory mid-sync")
                    ensure((home / INSTALL_LOCK).exists(), "the install did not hold the lock")
                    child.send_signal(signum)
                    _, errors = child.communicate(timeout=30)
                finally:
                    if child.poll() is None:
                        child.kill()
                        child.wait()
                name = signal.Signals(signum).name
                ensure(child.returncode == 128 + signum, f"{name}: exit {child.returncode}, stderr {errors!r}")
                ensure(home_state(home) == before, f"{name}: the home was not restored")

    def test_orphaned_journal_from_killed_install_is_detected_by_later_run(self) -> None:
        # Regression (fable-b #11): a SIGKILLed install leaves a half-synced home and an orphaned
        # .bootstrap-config-journal-* directory. A later install must not silently ignore it: it must
        # either refuse with BootstrapError naming the journal or finish restoring it and remove it.
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw)
            repo, home, marker = root / "repo", root / "home", root / "paused"
            (repo / "second").mkdir(parents=True)
            (repo / "first").write_text("new", encoding="utf-8")
            (repo / "second/a").write_text("new", encoding="utf-8")
            (repo / "third").write_text("third-new", encoding="utf-8")
            (home / ".second").mkdir(parents=True)
            (home / ".first").write_text("old", encoding="utf-8")
            (home / ".second/a").write_text("old", encoding="utf-8")
            (home / ".second/local").write_text("local", encoding="utf-8")
            child = subprocess.Popen(
                [sys.executable, "-c", CHILD, str(SCRIPTS), str(repo), str(home), str(marker)],
                stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, text=True,
            )
            try:
                deadline = time.monotonic() + 30
                while not marker.exists():
                    if child.poll() is not None:
                        raise AssertionError(f"child exited before the pause: {child.communicate()[1]}")
                    ensure(time.monotonic() < deadline, "child never reached the directory sync")
                    time.sleep(0.05)
                ensure((home / ".first").read_text(encoding="utf-8") == "new", "the first component was not synced yet")
                orphans = list(home.glob(".bootstrap-config-journal-*"))
                ensure(len(orphans) == 1, f"expected one active journal mid-sync, got {orphans!r}")
                child.kill()
                child.wait(timeout=10)
            finally:
                if child.poll() is None:
                    child.kill()
                    child.wait()

            orphan = orphans[0]
            ensure(orphan.is_dir(), "SIGKILLed install did not leave an orphaned journal")
            manifest = {"components": {
                "third": {"kind": "sync", "sync_roots": [{"source": "third", "target": "~/.third", "type": "file"}]},
            }}
            output = io.StringIO()
            refused: BootstrapError | None = None
            try:
                with contextlib.redirect_stdout(output):
                    BootstrapApp(repo_root=repo, home=home, manifest=manifest, dry_run=False).apply_install(
                        components=["third"], dependencies=[], skip_dependency_install=True, deps_only=False)
            except BootstrapError as error:
                refused = error

            if refused is not None:
                ensure("journal" in str(refused).lower(), f"refusal did not mention the orphaned journal: {refused}")
                ensure(not (home / ".third").exists(), "refused install still wrote target files")
            else:
                ensure(
                    not orphan.exists() and not list(home.glob(".bootstrap-config-journal-*")),
                    f"later install silently succeeded and left orphaned journal behind: {list(home.glob('.bootstrap-config-journal-*'))!r}",
                )
                ensure(
                    (home / ".first").read_text(encoding="utf-8") == "old",
                    "later install removed the orphaned journal without restoring the half-synced home",
                )


if __name__ == "__main__":
    unittest.main()
