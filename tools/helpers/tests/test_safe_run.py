#!/usr/bin/env python3
"""safe-run (split out of test_pi_bootstrap.py, #174): the private TMPDIR and the masked secret stores."""
from __future__ import annotations

import os
import re
import shlex
import shutil
import socket
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

REPO = Path(__file__).resolve().parents[3]

SAFE_RUN = REPO / "tools/helpers/bin/safe-run"
# The stores safe-run masks: (path under HOME, created as a directory). Names only; the test home holds empty stand-ins.
SAFE_RUN_SECRETS = (
    (".ssh", True), (".gnupg", True), ("Library/Keychains", True), (".aws", True), (".netrc", False),
    (".config/gh", True), (".config/glab-cli", True), (".config/zsh/secrets.zsh", False), (".kube", True),
    (".azure", True), (".docker/config.json", False), (".pi/agent/auth.json", False), (".codex/auth.json", False),
    (".claude/.credentials.json", False), (".claude.json", False),
)


class SafeRunTests(unittest.TestCase):
    """tools/helpers/bin/safe-run: the private TMPDIR and the masked secret stores, through --dry-run (no sandbox runs)."""

    def setUp(self) -> None:
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name).resolve()
        self.home = self.root / "home"
        for name, is_dir in SAFE_RUN_SECRETS:
            target = self.home / name
            if is_dir:
                target.mkdir(parents=True)
            else:
                target.parent.mkdir(parents=True, exist_ok=True)
                target.touch()
        (self.root / "tmp").mkdir()
        self.bin = self.root / "bin"
        self.bin.mkdir()

    def dry_run(self, *options: str, system: str | None = None) -> list[str]:
        path = os.environ.get("PATH", "")
        if system:  # a fake uname picks the backend; --dry-run never starts it
            (self.bin / "uname").write_text(f"#!/bin/sh\necho {system}\n")
            (self.bin / "uname").chmod(0o755)
            path = f"{self.bin}:{path}"
        env = {"PATH": path, "HOME": str(self.home), "TMPDIR": f"{self.root / 'tmp'}/"}
        result = subprocess.run(["bash", str(SAFE_RUN), "--dry-run", *options, "--", "true"], env=env,
                                capture_output=True, text=True, check=True, cwd=self.root)
        self.assertEqual(list((self.root / "tmp").iterdir()), [], "the private directory is removed after the run")
        return shlex.split(result.stdout)

    def private_dir(self, argv: list[str]) -> str:
        values = [word.removeprefix("TMPDIR=") for word in argv if word.startswith("TMPDIR=")]
        self.assertEqual(len(values), 1, argv)
        self.assertRegex(values[0], rf"^{self.root / 'tmp'}/saferun\.[A-Za-z0-9]{{6}}$")
        return values[0]

    def test_seatbelt_profile_sets_tmpdir_and_masks_the_stores(self) -> None:
        argv = self.dry_run("--temp-home", system="Darwin")
        self.assertEqual(argv[:2], ["sandbox-exec", "-p"])
        profile, command = argv[2], argv[3:]
        private = self.private_dir(argv)
        self.assertEqual(command, ["env", f"TMPDIR={private}", f"HOME={private}/home", "true"])
        self.assertIn(f'(subpath "{private}")', profile)
        self.assertIn('(subpath "/private/tmp")(subpath "/tmp")', profile)  # the shared /tmp, as the header says
        for name, _ in SAFE_RUN_SECRETS:
            target = self.home / name
            self.assertIn(f'(deny file-read* (subpath "{target}"))(deny file-write* (subpath "{target}"))', profile)
        trusted = self.dry_run("--trust-home", system="Darwin")
        self.assertNotIn("deny file-read*", trusted[2])
        self.assertEqual(trusted[3:], ["env", f"TMPDIR={self.private_dir(trusted)}", "true"])

    def test_bwrap_arguments_set_tmpdir_and_mask_the_stores(self) -> None:
        argv = self.dry_run(system="Linux")
        self.assertEqual(argv[0], "bwrap")
        private = self.private_dir(argv)
        self.assertEqual(argv[-3:], ["env", f"TMPDIR={private}", "true"])
        joined = shlex.join(argv)
        self.assertIn(shlex.join(["--tmpfs", "/tmp", "--bind", private, private]), joined)
        for name, is_dir in SAFE_RUN_SECRETS:
            target = str(self.home / name)
            mask = ["--tmpfs", target] if is_dir else ["--ro-bind", "/dev/null", target]
            self.assertIn(shlex.join(mask), joined)
        self.assertNotIn(str(self.home), shlex.join(self.dry_run("--trust-home", system="Linux")))

    def test_help_names_what_is_writable_and_masked(self) -> None:
        text = subprocess.run(["bash", str(SAFE_RUN), "--help"], capture_output=True, text=True, check=True).stdout
        for phrase in ("TMPDIR", "SHARED system /tmp", "private, empty tmpfs", "--trust-home", "not a confidentiality"):
            self.assertIn(phrase, text)
        words = text.replace("#", " ").split()
        for name, _ in SAFE_RUN_SECRETS:
            self.assertIn(name, words)

    @unittest.skipUnless(shutil.which("sandbox-exec"), "macOS Seatbelt only")
    def test_seatbelt_run_writes_tmpdir_and_cannot_read_a_masked_file(self) -> None:
        env = {"PATH": os.environ.get("PATH", ""), "HOME": str(self.home), "TMPDIR": str(self.root / "tmp")}
        script = 'touch "$TMPDIR/x" && echo tmp-ok; cat "$HOME/.claude.json" 2>/dev/null || echo masked'
        result = subprocess.run(["bash", str(SAFE_RUN), "--", "sh", "-c", script], env=env, capture_output=True,
                                text=True, cwd=self.root)
        if "sandbox_apply" in result.stderr:
            self.skipTest("already inside a sandbox that forbids nesting")
        self.assertEqual(result.stdout.split(), ["tmp-ok", "masked"], result.stderr)

    def test_a_safe_run_masks_the_secrets_and_has_no_network(self) -> None:
        """D9 smoke test: a real safe-run (Seatbelt, or bubblewrap on Linux) cannot read a secret store under HOME nor
        connect to a listener on this machine's loopback, which the same command reaches outside it and with
        --network. Hermetic: a fixture secret and a local listener, nothing leaves the machine."""
        if not (shutil.which("sandbox-exec") if sys.platform == "darwin" else shutil.which("bwrap")):
            self.skipTest("no sandbox backend here (sandbox-exec on macOS, bwrap on Linux)")
        (self.home / ".config/zsh/secrets.zsh").write_text("export FIXTURE_TOKEN=fixture-secret-value\n")
        listener = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
        self.addCleanup(listener.close)
        listener.bind(("127.0.0.1", 0))
        listener.listen(8)
        port = listener.getsockname()[1]
        probe = (f"import socket\ntry:\n    socket.create_connection(('127.0.0.1', {port}), 2).close()\n"
                 "    print('net-ok')\nexcept OSError:\n    print('no-network')\n")
        script = f'cat "$HOME/.config/zsh/secrets.zsh" 2>/dev/null || echo masked; {shlex.quote(sys.executable)} -c {shlex.quote(probe)}'
        env = {"PATH": os.environ.get("PATH", ""), "HOME": str(self.home), "TMPDIR": str(self.root / "tmp")}

        def run(*options: str) -> list[str]:
            result = subprocess.run(["bash", str(SAFE_RUN), *options, "--", "sh", "-c", script], env=env,
                                    capture_output=True, text=True, cwd=self.root, timeout=60)
            if "sandbox_apply" in result.stderr or "bwrap:" in result.stderr:
                self.skipTest(f"the sandbox cannot start here: {result.stderr.strip()[:200]}")
            return result.stdout.split()

        outside = subprocess.run(["sh", "-c", script], env=env, capture_output=True, text=True, timeout=60).stdout
        self.assertEqual(outside.split(), ["export", "FIXTURE_TOKEN=fixture-secret-value", "net-ok"])
        self.assertEqual(run(), ["masked", "no-network"])
        self.assertEqual(run("--network"), ["masked", "net-ok"])

    def test_seatbelt_masks_symlinked_secret_dirs_and_files(self) -> None:
        """carbon-b F9: Seatbelt evaluates denies against kernel-resolved real paths, so symlinked secret dirs and
        files under $HOME must have their resolved targets denied in the Seatbelt profile."""
        vault = self.root / "vault"
        real_ssh = vault / "real-ssh"
        real_ssh.mkdir(parents=True)
        (real_ssh / "id_ed25519").write_text("SECRET-SSH-KEY\n")
        real_netrc = vault / "real-netrc"
        real_netrc.write_text("machine example.invalid login u password SECRET\n")
        shutil.rmtree(self.home / ".ssh")
        (self.home / ".ssh").symlink_to(real_ssh, target_is_directory=True)
        (self.home / ".netrc").unlink()
        (self.home / ".netrc").symlink_to(real_netrc)

        argv = self.dry_run(system="Darwin")
        self.assertEqual(argv[:2], ["sandbox-exec", "-p"])
        profile = argv[2]
        for label, resolved in (("symlinked .ssh dir", real_ssh), ("symlinked .netrc file", real_netrc)):
            with self.subTest(target=label):
                escaped = re.escape(str(resolved))
                self.assertRegex(profile, rf'\(deny file-read\* \((?:subpath|literal) "{escaped}"\)\)')
                self.assertRegex(profile, rf'\(deny file-write\* \((?:subpath|literal) "{escaped}"\)\)')

    def test_masks_antigravity_vast_colab_and_hf_stores(self) -> None:
        """carbon-b F9: safe-run must mask Antigravity, Vast, Colab and HuggingFace credential stores
        on both Darwin (Seatbelt) and Linux (bwrap), whether at directory or credential-file granularity."""
        extra_files = (
            ".gemini/oauth_creds.json",
            ".gemini/google_accounts.json",
            ".config/vastai/vast_api_key",
            ".config/colab-cli/token.json",
            ".cache/huggingface/token",
        )
        for rel in extra_files:
            path = self.home / rel
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text("secret-fixture\n")

        darwin_profile = self.dry_run(system="Darwin")[2]
        linux_argv = self.dry_run(system="Linux")
        linux_tmpfs = {linux_argv[i + 1] for i in range(len(linux_argv) - 1) if linux_argv[i] == "--tmpfs"}
        linux_devnull = {linux_argv[i + 2] for i in range(len(linux_argv) - 2)
                         if linux_argv[i] == "--ro-bind" and linux_argv[i + 1] == "/dev/null"}
        for rel in extra_files:
            target = self.home / rel
            # Either the secret file itself or a parent directory under $HOME must be masked.
            ancestors: list[Path] = []
            cur = target
            while cur != self.home:
                ancestors.append(cur)
                cur = cur.parent
            with self.subTest(backend="Darwin", secret=rel):
                read_denied = any(
                    re.search(rf'\(deny file-read\* \((?:subpath|literal) "{re.escape(str(p))}"\)\)', darwin_profile)
                    for p in ancestors
                )
                write_denied = any(
                    re.search(rf'\(deny file-write\* \((?:subpath|literal) "{re.escape(str(p))}"\)\)', darwin_profile)
                    for p in ancestors
                )
                self.assertTrue(read_denied and write_denied, f"Seatbelt profile did not mask {rel}")
            with self.subTest(backend="Linux", secret=rel):
                file_masked = str(target) in linux_devnull
                dir_masked = any(str(p) in linux_tmpfs for p in ancestors[1:])
                self.assertTrue(file_masked or dir_masked, f"bwrap args did not mask {rel}")

    @unittest.skipUnless(shutil.which("sandbox-exec"), "macOS Seatbelt only")
    def test_seatbelt_run_cannot_read_symlinked_secret_stores(self) -> None:
        """carbon-b F9 (live macOS Seatbelt): symlinked ~/.ssh and ~/.netrc must be unreadable inside safe-run."""
        vault = self.root / "live-vault"
        real_ssh = vault / "real-ssh"
        real_ssh.mkdir(parents=True)
        (real_ssh / "id_ed25519").write_text("SECRET-SSH-KEY\n")
        real_netrc = vault / "real-netrc"
        real_netrc.write_text("SECRET-NETRC\n")
        shutil.rmtree(self.home / ".ssh")
        (self.home / ".ssh").symlink_to(real_ssh, target_is_directory=True)
        (self.home / ".netrc").unlink()
        (self.home / ".netrc").symlink_to(real_netrc)
        env = {"PATH": os.environ.get("PATH", ""), "HOME": str(self.home), "TMPDIR": str(self.root / "tmp")}
        script = (
            'cat "$HOME/.ssh/id_ed25519" 2>/dev/null || echo ssh-link-masked; '
            'cat "$HOME/.netrc" 2>/dev/null || echo netrc-link-masked; '
            f'cat {shlex.quote(str(real_ssh / "id_ed25519"))} 2>/dev/null || echo ssh-target-masked; '
            f'cat {shlex.quote(str(real_netrc))} 2>/dev/null || echo netrc-target-masked'
        )
        result = subprocess.run(["bash", str(SAFE_RUN), "--", "sh", "-c", script], env=env, capture_output=True,
                                text=True, cwd=self.root)
        if "sandbox_apply" in result.stderr:
            self.skipTest("already inside a sandbox that forbids nesting")
        self.assertEqual(
            result.stdout.split(),
            ["ssh-link-masked", "netrc-link-masked", "ssh-target-masked", "netrc-target-masked"],
            result.stderr,
        )


if __name__ == "__main__":
    unittest.main()
