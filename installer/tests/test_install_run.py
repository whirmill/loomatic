#!/usr/bin/env python3
"""The install run (installer/lib/loomatic_installer/bootstrap_app/install.py, bootstrap_sync.py): one install per home
(the install lock), a stop by SIGTERM or SIGHUP after its cleanups, an absent home created only by a real sync, and the
directory sync's staging. Moved from test_bootstrap_atomicity.py when the configuration journal retired (#171, 8b)."""
from __future__ import annotations

import contextlib
import io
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

from bootstrap import BACKUP_ROOT, BootstrapApp, BootstrapError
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


# The child pauses inside the second component's directory sync, with the
# staging directory in the home, until the parent's signal arrives.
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


class InstallRunTests(unittest.TestCase):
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

    def test_a_failure_before_any_configuration_write_logs_no_recovery_line(self) -> None:
        # The recovery line is for a run that left part of the configuration synced: a preflight refusal wrote
        # nothing, so it has nothing to recover.
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw)
            repo, home = root / "repo", root / "home"
            repo.mkdir()
            home.mkdir()
            (repo / "source").write_text("managed", encoding="utf-8")
            app = BootstrapApp(repo_root=repo, home=home, manifest=SINGLE, dry_run=False)
            output = io.StringIO()
            with patch.object(app, "doctor", return_value={"issues": ["injected refusal"]}), \
                    contextlib.redirect_stdout(output), self.assertRaisesRegex(BootstrapError, "injected refusal"):
                app.apply_install(components=["single"], dependencies=[], skip_dependency_install=True, deps_only=False)
            ensure("not rolled back" not in output.getvalue(), f"a recovery line for a run that wrote nothing: {output.getvalue()!r}")
            ensure(not (home / ".managed").exists(), "the refused run wrote the configuration")

    def test_terminating_signal_stops_the_install_and_cleans_up(self) -> None:
        # SIGTERM or SIGHUP mid-sync: exit 128 + the signal once every cleanup ran (the directory sync's staging is
        # removed, the live directory is as it was, the install lock is released). Nothing is rolled back (#171, 8b):
        # the component synced before it stays synced.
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
                before = home_state(home / ".second")
                child = subprocess.Popen([sys.executable, "-c", CHILD, str(SCRIPTS), str(repo), str(home), str(marker)],
                                         stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
                try:
                    deadline = time.monotonic() + 30
                    while not marker.exists():
                        if child.poll() is not None:
                            raise AssertionError(f"child exited before the pause: {child.communicate()[1]}")
                        ensure(time.monotonic() < deadline, "child never reached the directory sync")
                        time.sleep(0.05)
                    ensure((home / ".first").read_text(encoding="utf-8") == "new", "the first component was not synced yet")
                    ensure(bool(list(home.glob("..second.bootstrap-*"))), "no staging directory mid-sync")
                    ensure((home / INSTALL_LOCK).exists(), "the install did not hold the lock")
                    child.send_signal(signum)
                    output, errors = child.communicate(timeout=30)
                finally:
                    if child.poll() is None:
                        child.kill()
                        child.wait()
                name = signal.Signals(signum).name
                ensure(child.returncode == 128 + signum, f"{name}: exit {child.returncode}, stderr {errors!r}")
                ensure(home_state(home / ".second") == before, f"{name}: the interrupted directory changed")
                ensure(not list(home.glob("..second.bootstrap-*")), f"{name}: the staging directory was left behind")
                ensure(not (home / INSTALL_LOCK).exists(), f"{name}: the install lock was left behind")
                ensure((home / ".first").read_text(encoding="utf-8") == "new", f"{name}: the synced component changed")
                # The stop says what to do: the synced files stay, the backups are in this run's directory (it moved
                # .second/local there before the pause), and a rerun finishes the sync.
                backups = list((home / BACKUP_ROOT).iterdir())
                ensure(len(backups) == 1, f"{name}: backup directories {backups}")
                recovery = ("[bootstrap] The install did not finish: the files it already synced were not rolled back; "
                            f"the replaced files are backed up in {backups[0]}; fix the error and rerun "
                            "installer/sync.py install\n")
                ensure(f"[bootstrap] Install stopped by {name}\n{recovery}" in output, f"{name}: no recovery line in {output!r}")


if __name__ == "__main__":
    unittest.main()
