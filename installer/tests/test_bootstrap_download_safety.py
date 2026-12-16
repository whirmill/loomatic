#!/usr/bin/env python3
from __future__ import annotations

import contextlib
import hashlib
import io
import stat
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from bootstrap import BootstrapApp
from bootstrap_downloads import DEFAULT_TIMEOUT, fetch

ROOT = Path(__file__).resolve().parents[2]


def ensure(condition: bool, message: str) -> None:
    if not condition:
        raise AssertionError(message)


def quiet_app(home: Path) -> BootstrapApp:
    from bootstrap import load_manifest

    app = BootstrapApp(repo_root=ROOT, home=home, manifest=load_manifest(ROOT / "installer/manifest.toml"), dry_run=False)
    app.manifest_digest_for_url = lambda url: "0" * 64
    return app


class BootstrapDownloadSafetyTests(unittest.TestCase):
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

    def test_downloaded_files_are_replaced_atomically(self) -> None:
        # The downloaded-binary half retired with the download-binary method, and the archive cases with the
        # archive-release method (Worktrunk moved to mise, #171, 8d): no dependency uses them.
        with tempfile.TemporaryDirectory() as raw_home, contextlib.redirect_stdout(io.StringIO()):
            home = Path(raw_home).resolve()
            app = quiet_app(home)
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
