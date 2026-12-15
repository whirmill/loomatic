#!/usr/bin/env python3
"""Check portable Git and SSH precedence in isolated fixtures."""
from __future__ import annotations

import os
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path


ROOT = Path(__file__).resolve().parents[2]


def ensure(condition: bool, message: str) -> None:
    if not condition:
        raise AssertionError(message)


class ConfigPrecedenceTests(unittest.TestCase):
    def test_git_include_last(self) -> None:
        if not shutil.which("git"):
            return
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw)
            source = (ROOT / "dotfiles/git/.gitconfig").read_text(encoding="utf-8")
            source = source.replace("~/.gitconfig.local", str(home / ".gitconfig.local"))
            (home / ".gitconfig").write_text(source, encoding="utf-8")
            (home / ".gitconfig.local").write_text("[pull]\n  rebase = true\n[init]\n  defaultBranch = fixture\n", encoding="utf-8")
            env = os.environ | {"HOME": raw, "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": str(home / ".gitconfig")}
            for key, expected in (("pull.rebase", "true"), ("init.defaultbranch", "fixture")):
                actual = subprocess.check_output(["git", "config", "--global", "--includes", "--get", key], env=env, text=True).strip()
                ensure(actual == expected, f"Git local override failed for {key}: {actual}")

    def test_ssh_include_precedence(self) -> None:
        if not shutil.which("ssh"):
            return
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw)
            ssh_dir = home / ".ssh"
            ssh_dir.mkdir(parents=True)
            source = (ROOT / "dotfiles/ssh/.ssh/config").read_text(encoding="utf-8")
            source = source.replace("~/.ssh/", str(ssh_dir) + "/")
            (ssh_dir / "config").write_text(source, encoding="utf-8")
            (ssh_dir / "config.local").write_text("Host target\n  User local\n  ServerAliveInterval 11\nHost local-only\n  User local-only\n", encoding="utf-8")
            # A ~/.ssh/config.macos an earlier install included is no longer read; config.local's last Host block
            # does not leak into the portable defaults.
            (ssh_dir / "config.macos").write_text("Host target other\n  User macos\n  ServerAliveInterval 33\n", encoding="utf-8")
            for host, user, interval in (("target", "local", "11"), ("other", None, "60"), ("plain", None, "60"),
                                         ("local-only", "local-only", "60")):
                output = subprocess.check_output(["ssh", "-G", "-F", str(ssh_dir / "config"), host], env=os.environ | {"HOME": raw}, text=True, stderr=subprocess.DEVNULL)
                values = dict(line.split(" ", 1) for line in output.splitlines() if " " in line)
                ensure(values.get("serveraliveinterval") == interval, f"SSH precedence failed for {host}: {values.get('serveraliveinterval')}")
                if user:
                    ensure(values.get("user") == user, f"SSH Host scope leaked for {host}: {values.get('user')}")
                else:
                    ensure(values.get("user") not in ("local", "local-only", "macos"),
                           f"SSH Host scope leaked for {host}: {values.get('user')}")


if __name__ == "__main__":
    unittest.main()
