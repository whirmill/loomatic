#!/usr/bin/env python3
"""Harness commits sign with the harness key as the user; user shells sign with plain ssh-keygen unless the
user opts into another signer (1Password's op-ssh-sign) in their own global Git config."""
from __future__ import annotations

import contextlib
import io
import os
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

from bootstrap import BootstrapApp, load_manifest

REPO = Path(__file__).resolve().parents[3]
SIGNER = REPO / "tools/helpers/bin/agent-aware-ssh-sign"
HARNESSES = ("codex", "claude", "pi", "antigravity")
PROCESS = {"antigravity": "agy"}  # the CLI binary, when it differs from the key name

# Stands in for op-ssh-sign: records the call and signs with the "user" key.
FAKE_OP = """#!/bin/bash
echo op >> "$HOME/op.log"
args=()
while [ "$#" -gt 0 ]; do
  case "$1" in
    -f) args+=(-f "$HOME/.ssh/user_key"); shift 2 ;;
    -U) shift ;;
    *) args+=("$1"); shift ;;
  esac
done
exec ssh-keygen "${args[@]}"
"""


class AgentSigningTests(unittest.TestCase):
    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        self.root = Path(self._tmp.name).resolve()
        self.home = self.root / "home"
        ssh = self.home / ".ssh"
        ssh.mkdir(parents=True)
        self.fingerprints: dict[str, str] = {}
        signers = []
        for name in ("user", *HARNESSES):
            key = ssh / ("user_key" if name == "user" else f"id_ed25519_{name}_github")
            subprocess.run(["ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", name, "-f", str(key)], check=True)
            public = key.with_name(key.name + ".pub").read_text().split()
            signers.append(f"me@example.com {public[0]} {public[1]}")
            self.fingerprints[name] = subprocess.run(
                ["ssh-keygen", "-lf", f"{key}.pub"], check=True, capture_output=True, text=True
            ).stdout.split()[1]
        (self.home / "allowed_signers").write_text("\n".join(signers) + "\n")
        fake_op = self.root / "op-ssh-sign"
        fake_op.write_text(FAKE_OP)
        fake_op.chmod(0o755)
        user_public = (ssh / "user_key.pub").read_text().strip()
        (self.home / ".gitconfig").write_text(
            "[user]\n  name = Me\n  email = me@example.com\n"
            f"  signingkey = {user_public}\n"
            "[gpg]\n  format = ssh\n"
            f'[gpg "ssh"]\n  program = {SIGNER}\n  allowedSignersFile = {self.home / "allowed_signers"}\n'
            "[commit]\n  gpgsign = true\n"
        )
        # Copies of bash give each launcher the process name the signer looks for.
        self.bin = self.root / "bin"
        self.bin.mkdir()
        for name in ("claude", "codex", "agy", "herdr", "tmux", "node"):
            shutil.copy2(shutil.which("bash") or "/bin/bash", self.bin / name)
        pi_cli = self.root / "lib/node_modules/pi-coding-agent/dist/cli.sh"
        pi_cli.parent.mkdir(parents=True)
        pi_cli.write_text('eval "$1"\n')
        self.pi_cli = pi_cli
        self.repo = self.root / "repo"
        self.repo.mkdir()
        self.env = {
            "HOME": str(self.home),
            "PATH": os.environ["PATH"],
            "OP_SSH_SIGN_PROGRAM": str(fake_op),
            "GIT_CONFIG_NOSYSTEM": "1",
        }
        subprocess.run(["git", "init", "-q", str(self.repo)], check=True, env=self.env)

    def tearDown(self) -> None:
        self._tmp.cleanup()

    def launcher(self, name: str, inner: str) -> str:
        # The trailing exit keeps bash from exec-ing the last command away.
        inner = f"{inner}; exit $?"
        if name == "pi":
            return f"{self.bin / 'node'} {self.pi_cli} {_quote(inner)}"
        return f"{self.bin / PROCESS.get(name, name)} -c {_quote(inner)}"

    def run_tree(self, command: str, **extra_env: str) -> subprocess.CompletedProcess[str]:
        # tmux is a barrier: the harness running this test must not count.
        return subprocess.run(
            [str(self.bin / "tmux"), "-c", f"{command}; exit $?"],
            cwd=self.repo, env=self.env | extra_env, capture_output=True, text=True,
        )

    def last(self, fmt: str, ref: str = "HEAD") -> str:
        return subprocess.run(
            ["git", "log", "-1", f"--format={fmt}", ref], cwd=self.repo, env=self.env,
            check=True, capture_output=True, text=True,
        ).stdout.strip()

    def op_calls(self) -> int:
        log = self.home / "op.log"
        return len(log.read_text().split()) if log.exists() else 0

    def test_each_harness_signs_with_its_own_key_as_the_user(self) -> None:
        for name in HARNESSES:
            with self.subTest(harness=name):
                result = self.run_tree(self.launcher(name, f"git commit -q --allow-empty -m {name}"))
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(self.last("%G? %GF %cn <%ce>"), f"G {self.fingerprints[name]} Me <me@example.com>")
        self.assertEqual(self.op_calls(), 0)

    def test_user_shell_uses_1password_even_with_leaked_markers(self) -> None:
        result = self.run_tree("git commit -q --allow-empty -m user", CODEX_THREAD_ID="leaked", CLAUDECODE="1",
                               PI_CODING_AGENT="true")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.last("%G? %GF"), f"G {self.fingerprints['user']}")
        self.assertEqual(self.op_calls(), 1)

    def without_1password(self, **settings: str) -> dict[str, str]:
        """The environment of a user with no OP_SSH_SIGN_PROGRAM, signing with a private key file (no agent);
        settings go into ~/.gitconfig.local, included from ~/.gitconfig as the overlay's file is."""
        env = {key: value for key, value in self.env.items() if key != "OP_SSH_SIGN_PROGRAM"}
        with (self.home / ".gitconfig").open("a") as handle:
            handle.write(f"[user]\n  signingkey = {self.home / '.ssh/user_key'}\n[include]\n  path = ~/.gitconfig.local\n")
        lines = "".join(f"  {key} = {value}\n" for key, value in settings.items())
        (self.home / ".gitconfig.local").write_text(f"[agent-aware-ssh-sign]\n{lines}" if lines else "")
        self.env = env
        return env

    def fake_op_on_path(self) -> None:
        bin_dir = self.root / "op-bin"
        bin_dir.mkdir()
        shutil.copy2(self.root / "op-ssh-sign", bin_dir / "op-ssh-sign")
        self.env = self.env | {"PATH": f"{bin_dir}:{self.env['PATH']}"}

    def test_user_shell_signs_with_ssh_keygen_by_default(self) -> None:
        self.without_1password()
        result = self.run_tree("git commit -q --allow-empty -m user")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.last("%G? %GF"), f"G {self.fingerprints['user']}")
        self.assertEqual(self.op_calls(), 0)

    def test_user_program_1password_opts_into_op_ssh_sign(self) -> None:
        self.without_1password(userProgram="1password")
        self.fake_op_on_path()
        result = self.run_tree("git commit -q --allow-empty -m user")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.last("%G? %GF"), f"G {self.fingerprints['user']}")
        self.assertEqual(self.op_calls(), 1)

    def test_user_program_names_any_signer(self) -> None:
        self.without_1password(userProgram=str(self.root / "op-ssh-sign"))
        result = self.run_tree("git commit -q --allow-empty -m user")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.op_calls(), 1)

    def test_repository_or_command_line_config_cannot_choose_the_user_signer(self) -> None:
        self.without_1password()
        hijack = str(self.root / "op-ssh-sign")
        subprocess.run(["git", "config", "agent-aware-ssh-sign.userProgram", hijack], cwd=self.repo, env=self.env, check=True)
        for command in ("git commit -q --allow-empty -m repo",
                        f"git -c agent-aware-ssh-sign.userProgram={hijack} commit -q --allow-empty -m cli"):
            with self.subTest(command=command):
                result = self.run_tree(command, GIT_CONFIG_COUNT="1", GIT_CONFIG_KEY_0="agent-aware-ssh-sign.userProgram",
                                       GIT_CONFIG_VALUE_0=hijack)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(self.last("%G? %GF"), f"G {self.fingerprints['user']}")
        self.assertEqual(self.op_calls(), 0)

    @unittest.skipIf(any(Path(path).exists() for path in ("/Applications/1Password.app/Contents/MacOS/op-ssh-sign",
                                                          "/opt/1Password/op-ssh-sign")),
                     "1Password is installed here: the fallback would find the real op-ssh-sign")
    def test_user_program_1password_without_1password_fails_closed(self) -> None:
        self.without_1password(userProgram="1password")
        result = self.run_tree("git commit -q --allow-empty -m user")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("op-ssh-sign is not installed", result.stderr)

    def test_multiplexer_started_inside_a_harness_stops_the_walk(self) -> None:
        inner = self.launcher("herdr", "git commit -q --allow-empty -m pane")
        result = self.run_tree(self.launcher("claude", inner))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.last("%GF"), self.fingerprints["user"])

    def test_nearest_harness_wins(self) -> None:
        inner = self.launcher("pi", "git commit -q --allow-empty -m nested")
        result = self.run_tree(self.launcher("codex", inner))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.last("%GF"), self.fingerprints["pi"])

    def test_harness_tag_is_signed_with_its_key(self) -> None:
        self.run_tree("git commit -q --allow-empty -m base")
        result = self.run_tree(self.launcher("claude", "git tag -s -m release v1"))
        self.assertEqual(result.returncode, 0, result.stderr)
        verify = subprocess.run(["git", "tag", "-v", "v1"], cwd=self.repo, env=self.env, capture_output=True, text=True)
        self.assertEqual(verify.returncode, 0, verify.stderr)
        self.assertIn(self.fingerprints["claude"], verify.stderr)

    def test_harness_refuses_a_foreign_identity(self) -> None:
        attempts = {
            "config override": ("git -c user.email=other@example.com commit -q --allow-empty -m x", {}),
            "committer env": ("git commit -q --allow-empty -m x", {"GIT_COMMITTER_NAME": "Other"}),
        }
        for label, (command, extra) in attempts.items():
            with self.subTest(label):
                result = self.run_tree(self.launcher("claude", command), **extra)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("refusing to sign as", result.stderr)
        # The author may differ (for example a rebased contribution); the committer is the user.
        result = self.run_tree(self.launcher("claude", "git commit -q --allow-empty -m x --author 'Other <o@example.com>'"))
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_missing_harness_key_fails_closed(self) -> None:
        (self.home / ".ssh/id_ed25519_pi_github").unlink()
        result = self.run_tree(self.launcher("pi", "git commit -q --allow-empty -m x"))
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("signing key not found", result.stderr)
        self.assertEqual(self.op_calls(), 0)

    def test_bootstrap_installs_the_signer_as_an_executable(self) -> None:
        manifest = load_manifest(REPO / "installer/manifest.toml")
        app = BootstrapApp(repo_root=REPO, home=self.home, manifest=manifest, dry_run=False)
        with contextlib.redirect_stdout(io.StringIO()):
            app.apply_install(components=["git"], dependencies=[], skip_dependency_install=True, deps_only=False)
        installed = self.home / ".local/bin/agent-aware-ssh-sign"
        self.assertEqual(installed.read_bytes(), SIGNER.read_bytes())
        self.assertTrue(os.access(installed, os.X_OK))


def _quote(text: str) -> str:
    return "'" + text.replace("'", "'\"'\"'") + "'"


if __name__ == "__main__":
    unittest.main()
