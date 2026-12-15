#!/usr/bin/env python3
from __future__ import annotations

import contextlib
import hashlib
import io
import os
import stat
import tarfile
import tempfile
import unittest
import zipfile
from pathlib import Path
from unittest.mock import patch

from bootstrap import BootstrapApp, BootstrapError
from bootstrap_downloads import DEFAULT_TIMEOUT, extract_archive, fetch
from bootstrap_app.install import InstallTerminated

ROOT = Path(__file__).resolve().parents[2]


def ensure(condition: bool, message: str) -> None:
    if not condition:
        raise AssertionError(message)


def zip_payload(name: str, payload: bytes, *, mode: int = 0o100644) -> bytes:
    output = io.BytesIO()
    with zipfile.ZipFile(output, "w") as archive:
        info = zipfile.ZipInfo(name)
        info.external_attr = mode << 16
        archive.writestr(info, payload)
    return output.getvalue()


def tar_payload(name: str, payload: bytes, *, link: bool = False) -> bytes:
    output = io.BytesIO()
    with tarfile.open(fileobj=output, mode="w:gz") as archive:
        info = tarfile.TarInfo(name)
        if link:
            info.type = tarfile.SYMTYPE
            info.linkname = "outside"
            archive.addfile(info)
        else:
            info.size = len(payload)
            archive.addfile(info, io.BytesIO(payload))
    return output.getvalue()


def expect_rejected(payload: bytes, suffix: str, message: str) -> None:
    with tempfile.TemporaryDirectory() as raw_destination:
        try:
            extract_archive(payload, Path(raw_destination), suffix=suffix)
        except ValueError:
            return
    raise AssertionError(message)


def quiet_app(home: Path) -> BootstrapApp:
    from bootstrap import load_manifest

    app = BootstrapApp(repo_root=ROOT, home=home, manifest=load_manifest(ROOT / "installer/manifest.toml"), dry_run=False)
    app.manifest_digest_for_url = lambda url: "0" * 64
    return app


def staging_leftovers(parent: Path) -> list[str]:
    return sorted(path.name for path in parent.glob(".*.bootstrap-staging-*")) if parent.is_dir() else []


def partial_then(error: BaseException):
    """An extract_archive stand-in that writes part of the archive, then fails as error."""
    def extract(data: bytes, destination: Path, *, suffix: str) -> None:
        destination.mkdir(parents=True, exist_ok=True)
        (destination / "half-written").write_bytes(b"x")
        raise error
    return extract


class BootstrapDownloadSafetyTests(unittest.TestCase):
    def test_safe_archives_extract(self) -> None:
        with tempfile.TemporaryDirectory() as raw_destination:
            destination = Path(raw_destination)
            extract_archive(zip_payload("bin/tool", b"ok"), destination, suffix="tool.zip")
            ensure((destination / "bin/tool").read_bytes() == b"ok", "safe zip did not extract")
            extract_archive(tar_payload("bin/other", b"ok"), destination, suffix="other.tar.gz")
            ensure((destination / "bin/other").read_bytes() == b"ok", "safe tar did not extract")

    def test_unsafe_archives_are_rejected(self) -> None:
        expect_rejected(zip_payload("../escape", b"x"), "bad.zip", "zip traversal was accepted")
        expect_rejected(zip_payload("link", b"x", mode=0o120777), "link.zip", "zip symlink was accepted")
        expect_rejected(tar_payload("link", b"", link=True), "link.tar.gz", "tar symlink was accepted")

    def test_fetch_checks_digest_and_uses_timeout(self) -> None:
        data = b"verified"

        class Response:
            def __enter__(self):
                return self

            def __exit__(self, *_args):
                return False

            def read(self) -> bytes:
                return data

        with patch("bootstrap_downloads.urllib.request.urlopen", return_value=Response()) as opener:
            ensure(fetch("https://example.test/tool", sha256=hashlib.sha256(data).hexdigest()) == data, "verified download changed")
            ensure(opener.call_args.kwargs["timeout"] == DEFAULT_TIMEOUT, "download timeout was not set")
        with patch("bootstrap_downloads.urllib.request.urlopen", return_value=Response()):
            try:
                fetch("https://example.test/tool", sha256="0" * 64)
            except ValueError:
                pass
            else:
                raise AssertionError("digest mismatch was accepted")

    def test_antigen_uses_verified_manifest_download(self) -> None:
        root = Path(__file__).resolve().parents[2]
        from bootstrap import load_manifest

        manifest = load_manifest(root / "installer/manifest.toml")
        installer = manifest["dependencies"]["antigen"]["installers"]["default"]
        with tempfile.TemporaryDirectory() as raw_home:
            app = BootstrapApp(repo_root=root, home=Path(raw_home), manifest=manifest, dry_run=False)
            with patch("bootstrap_downloads.fetch", return_value=b"antigen") as verified_fetch:
                app.install_antigen()
            verified_fetch.assert_called_once_with(installer["url"], sha256=installer["sha256"])
            target = Path(raw_home) / ".antigen/antigen.zsh"
            ensure(target.read_bytes() == b"antigen", "Antigen was not written from the verified download")

    def test_archive_release_is_staged_and_renamed_into_place(self) -> None:
        install = dict(url="https://example.invalid/tool.tar.gz", name="tool", version="1.0.0",
                       binary_path="pkg/tool", command="tool", ignore_detected_command=True)
        payload = tar_payload("pkg/tool", b"#!/bin/sh\necho tool 1.0.0\n")
        with tempfile.TemporaryDirectory() as raw_home, contextlib.redirect_stdout(io.StringIO()):
            home = Path(raw_home).resolve()
            app = quiet_app(home)
            share = home / ".local/share/tool"
            install_root = share / "1.0.0"
            # A failure or a stop mid-extraction leaves neither the final directory nor the staging one.
            for error in (ValueError("corrupt archive"), InstallTerminated(15)):
                with patch("bootstrap_downloads.fetch", return_value=payload), \
                        patch("bootstrap_downloads.extract_archive", side_effect=partial_then(error)):
                    try:
                        app.install_archive_release(**install)
                    except (ValueError, InstallTerminated):
                        pass
                    else:
                        raise AssertionError("an interrupted extraction did not propagate")
                ensure(not install_root.exists(), f"{error!r} left a partial {install_root}")
                ensure(staging_leftovers(share) == [], f"{error!r} left {staging_leftovers(share)}")
            # An archive without the command never becomes the version directory.
            with patch("bootstrap_downloads.fetch", return_value=tar_payload("pkg/other", b"x")):
                try:
                    app.install_archive_release(**install)
                except BootstrapError:
                    pass
                else:
                    raise AssertionError("an archive without its command was installed")
            ensure(not install_root.exists() and staging_leftovers(share) == [], "an incomplete archive was kept")
            # A killed run's staging directory goes on the next run, which installs the complete tree.
            killed = share / ".1.0.0.bootstrap-staging-dead"
            (killed / "pkg").mkdir(parents=True)
            (killed / "pkg/half").write_bytes(b"x")
            with patch("bootstrap_downloads.fetch", return_value=payload):
                app.install_archive_release(**install)
            ensure(staging_leftovers(share) == [], "a killed run's staging directory was kept")
            binary = install_root / "pkg/tool"
            ensure(binary.read_bytes().startswith(b"#!/bin/sh"), "the staged tree was not renamed into place")
            ensure(os.access(binary, os.X_OK), "the installed command is not executable")
            plain = home / "plain"
            plain.mkdir()
            ensure(stat.S_IMODE(install_root.stat().st_mode) == stat.S_IMODE(plain.stat().st_mode),
                   "the version directory does not have a plain directory's mode")
            ensure((home / ".local/bin/tool").resolve() == binary, "the command was not linked")
            # A leftover while the tool is already present is removed too.
            killed.mkdir()
            with patch("bootstrap_downloads.fetch", side_effect=AssertionError("present tool was fetched")):
                app.install_archive_release(**install)
            ensure(staging_leftovers(share) == [], "a leftover next to a present install was kept")

    def test_partial_version_directory_from_an_older_run_is_replaced(self) -> None:
        install = dict(url="https://example.invalid/tool.tar.gz", name="tool", version="2.0.0",
                       binary_path="pkg/tool", command="tool", ignore_detected_command=True)
        with tempfile.TemporaryDirectory() as raw_home, contextlib.redirect_stdout(io.StringIO()):
            home = Path(raw_home).resolve()
            app = quiet_app(home)
            install_root = home / ".local/share/tool/2.0.0"
            (install_root / "pkg").mkdir(parents=True)
            (install_root / "pkg/half").write_bytes(b"x")
            with patch("bootstrap_downloads.fetch", return_value=tar_payload("pkg/tool", b"#!/bin/sh\n")):
                app.install_archive_release(**install)
            ensure(sorted(path.name for path in (install_root / "pkg").iterdir()) == ["tool"], "the partial tree was merged")
            backups = list(home.glob(".local/state/loomatic/backups/*/.local/share/tool/2.0.0/pkg/half"))
            ensure(len(backups) == 1, "the partial tree was not moved to the backup")

    def test_downloaded_binaries_and_files_are_replaced_atomically(self) -> None:
        gh_archive = tar_payload("gh_1/bin/gh", b"#!/bin/sh\necho gh new\n")
        with tempfile.TemporaryDirectory() as raw_home, contextlib.redirect_stdout(io.StringIO()):
            home = Path(raw_home).resolve()
            app = quiet_app(home)
            bin_dir = home / ".local/bin"
            gh = bin_dir / "gh"
            bin_dir.mkdir(parents=True)
            gh.write_bytes(b"old gh")
            installer = {"version": "1", "url": "https://example.invalid/gh.tar.gz"}
            # A failure at the final rename keeps the old gh whole and leaves no temporary file.
            with patch("bootstrap_downloads.fetch", return_value=gh_archive), \
                    patch("bootstrap_sync.os.replace", side_effect=OSError("disk full")):
                try:
                    app.install_gh_local(installer)
                except OSError:
                    pass
                else:
                    raise AssertionError("a failed gh write was not reported")
            ensure(gh.read_bytes() == b"old gh" and sorted(p.name for p in bin_dir.iterdir()) == ["gh"],
                   "a failed gh write touched the old copy or left a temporary file")
            with patch("bootstrap_downloads.fetch", return_value=gh_archive):
                app.install_gh_local(installer)
            ensure(gh.read_bytes() == b"#!/bin/sh\necho gh new\n" and stat.S_IMODE(gh.stat().st_mode) == 0o755,
                   "gh was not replaced with mode 0755")

            with patch("shutil.which", return_value=None):
                with patch("bootstrap_downloads.fetch", return_value=b"tool"), \
                        patch("bootstrap_sync.os.replace", side_effect=OSError("disk full")):
                    try:
                        app.install_downloaded_binary(url="https://example.invalid/tool", binary="tool")
                    except OSError:
                        pass
                ensure(not (bin_dir / "tool").exists() and sorted(p.name for p in bin_dir.iterdir()) == ["gh"],
                       "a failed binary download left a partial file")
                with patch("bootstrap_downloads.fetch", return_value=b"tool"):
                    app.install_downloaded_binary(url="https://example.invalid/tool", binary="tool")
            ensure(stat.S_IMODE((bin_dir / "tool").stat().st_mode) == 0o755, "the binary lost its mode")

            target = home / "data/file.txt"
            with patch("bootstrap_downloads.fetch", return_value=b"data"), \
                    patch("bootstrap_sync.os.replace", side_effect=OSError("disk full")):
                try:
                    app.install_downloaded_file(url="https://example.invalid/file", target_path=str(target))
                except OSError:
                    pass
            ensure(list(target.parent.iterdir()) == [], "a failed file download left a partial file")
            with patch("bootstrap_downloads.fetch", return_value=b"data"):
                app.install_downloaded_file(url="https://example.invalid/file", target_path=str(target))
            ensure(target.read_bytes() == b"data" and stat.S_IMODE(target.stat().st_mode) == 0o644,
                   "the downloaded file was not written with mode 0644")


if __name__ == "__main__":
    unittest.main()
