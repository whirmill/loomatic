#!/usr/bin/env python3
"""The machine report (check_machines.py) names every drift with its remedy and never fails; fake herdr, ssh and tools, temporary homes."""
from __future__ import annotations

import contextlib
import hashlib
import importlib.util
import io
import json
import os
import re
import shutil
import socket
import subprocess
import sys
import tempfile
import threading
import tomllib
import unittest
from pathlib import Path
from unittest.mock import patch
from gate_python import SYSTEM_DIRS, python_dir

ROOT = Path(__file__).resolve().parents[1]
sys.dont_write_bytecode = True  # importlib's file loader must not write check_machines.py into the checkout
spec = importlib.util.spec_from_file_location("check_machines", ROOT / "scripts/check_machines.py")
check = importlib.util.module_from_spec(spec)
sys.modules["check_machines"] = check  # dataclasses resolve their module (Python 3.14)
spec.loader.exec_module(check)
claude_config = check.claude_config
CLAUDE_BASELINE = claude_config.read_settings(ROOT / "claude/.claude/settings.json")
FAKE_SECRET = "sk-ant-FIXTURE-never-reported"

FAKE_HERDR = """#!/bin/sh
case "$*" in
  "machine list --json") cat "$FAKE_DIR/machines.json" ;;
  "machine status --json") cat "$FAKE_DIR/status.json" ;;
esac
"""
# ssh <options> <target> "zsh -lc 'python3 -'": run the probe from stdin here, in the target's fake home.
FAKE_SSH = """#!/bin/sh
# ssh -G: a machine set up as docs/github-keys.md says (the herdr auth key, no agent), whatever stdin is.
[ "$1" = -G ] && { printf 'user me\\nidentityagent none\\n'; exit 0; }
for last; do :; done
[ -n "$FAKE_SSH_DOWN" ] && exit 255
for target; do case "$target" in me@*) host=${target#me@} ;; esac; done
HOME="$FAKE_DIR/home-$host" exec python3 -
"""
NODE_PIN = "24.22.3"
MANIFEST = {"defaults": {"components": {"default": ["herdr", "zsh", "codex", "claude", "pi"]}},
            "components": {name: {"kind": "sync"} for name in ("herdr", "zsh", "codex", "claude", "pi", "antigravity")},
            "dependencies": {
    "herdr": {"version_command": ["herdr", "--version"], "version_regex": r"^herdr ([0-9.]+)", "pinned_version": "0.9.5"},
    "pi-coding-agent": {"version_command": ["pi", "--version"], "version_regex": r"([0-9]+\.[0-9]+\.[0-9]+)",
                        "pinned_version": "1.8.0", "node_version": NODE_PIN},
    "kubectl": {"version_command": ["kubectl", "version", "--client"], "version_regex": r"Client Version: v([0-9.]+)",
                "pinned_version": "1.37.3"},
}}
SECRETS = 'export ALPHA_TOKEN="replace-me"\nexport BETA_URI="replace-me"\nexport TOGGLE="${TOGGLE:-0}"\n'
FILES = {".local/bin/herdr-service": b"#!/bin/sh\n# lane\n", ".zshrc": b"# zshrc\n"}
COMPONENT = {".local/bin/herdr-service": "herdr", ".zshrc": "zsh"}


def expected(path: str, data: bytes, component: str, platforms: frozenset[str] | None = None) -> check.Expected:
    return check.Expected(path, component, f"src/{path}", hashlib.sha256(data).hexdigest(), platforms)


def executable(path: Path, text: str) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text)
    path.chmod(0o755)


class SshAgentWarningTests(unittest.TestCase):
    """Machines connect unattended with the herdr auth key; an interactive agent would stall lanes and respawns."""

    def test_agent_none_is_quiet_and_an_agent_warns_with_the_remedy(self) -> None:
        quiet = "user me\nidentityagent none\nidentityfile /home/me/.ssh/id_ed25519_herdr_auth\n"
        self.assertIsNone(check.ssh_agent_warning("m1", "me@box", quiet))
        line = check.ssh_agent_warning("m1", "me@box", "user me\nidentityagent /x/1password/agent.sock\n")
        self.assertIn("WARNING machine m1", line)
        self.assertIn("/x/1password/agent.sock", line)
        self.assertIn("IdentityAgent none", line)
        self.assertIn("SSH_AUTH_SOCK", check.ssh_agent_warning("m1", "me@box", "user me\n"))

    def test_unattended_hosts_are_the_literal_names_of_identity_agent_none_blocks(self) -> None:
        text = ("# IdentityAgent none\nHost github.com\n  IdentityAgent none\nHost box 192.0.2.7 *.example !x\n"
                '  IdentityAgent="none"\nHost work-github\n  IdentityFile ~/.ssh/work.pub\nMatch host other\n'
                "  IdentityAgent none\nHost *\n  IdentityAgent /x/agent.sock\n")
        self.assertEqual(check.unattended_ssh_hosts(text), ["github.com", "box", "192.0.2.7"])

    @unittest.skipUnless(shutil.which("ssh"), "needs OpenSSH")
    def test_a_host_star_agent_before_an_unattended_host_warns_in_the_documented_order_none(self) -> None:
        """docs/github-keys.md's order for ~/.ssh/config.local: unattended hosts, then work aliases, then Host *
        with an agent. OpenSSH keeps the first value, so an agent rule above an unattended host shadows it."""
        unattended = ("Host github.com\n  HostName github.com\n  User git\n  IdentityFile ~/.ssh/id_ed25519_herdr_auth\n"
                      "  IdentitiesOnly yes\n  IdentityAgent none\n  AddKeysToAgent no\n\n"
                      "Host box 192.0.2.7\n  HostName 192.0.2.7\n  User me\n  IdentityFile ~/.ssh/id_ed25519_herdr_auth\n"
                      "  IdentitiesOnly yes\n  IdentityAgent none\n\n")
        work = "Host work-github\n  HostName github.com\n  User git\n  IdentityFile ~/.ssh/work_github.pub\n\n"
        agent = 'Host *\n  IdentityAgent "/x/agent.sock"\n'
        with tempfile.TemporaryDirectory() as raw:
            base = Path(raw)
            local, config = base / "config.local", base / "config"
            config.write_text(f"Include {local}\nHost *\nHost *\n  IdentitiesOnly yes\n")

            def resolve(host: str) -> str | None:
                result = subprocess.run(["ssh", "-G", "-F", str(config), host], capture_output=True, text=True,
                                        timeout=10)
                return result.stdout if result.returncode == 0 else None

            local.write_text(unattended + work + agent)
            self.assertEqual(check.unattended_ssh_warnings(local, resolve), [])
            self.assertIn("/x/agent.sock", resolve("work-github") or "")  # the work alias still gets the agent
            for wrong in (agent + unattended + work, unattended.split("Host box")[0] + agent + "Host box"
                          + unattended.split("Host box")[1] + work):
                local.write_text(wrong)
                warnings = check.unattended_ssh_warnings(local, resolve)
                shadowed = {"github.com", "box", "192.0.2.7"} if wrong.startswith("Host *") else {"box", "192.0.2.7"}
                self.assertEqual({line.split()[2] for line in warnings}, shadowed, warnings)
                self.assertTrue(all("/x/agent.sock" in line and "before every Host *" in line for line in warnings))
        self.assertEqual(check.unattended_ssh_warnings(Path(raw) / "missing", resolve), [])


class MachineReportTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.base = Path(self.tmp.name).resolve()
        bin_dir = self.base / "bin"
        for name, body in (("herdr", FAKE_HERDR), ("ssh", FAKE_SSH)):
            executable(bin_dir / name, body)
        self.commit = subprocess.run(["git", "-C", str(ROOT), "rev-parse", "HEAD"], capture_output=True, text=True).stdout.strip()
        self.ref = check.Reference("origin/main", self.commit, MANIFEST,
                                   [expected(path, data, COMPONENT[path]) for path, data in FILES.items()],
                                   ["ALPHA_TOKEN", "BETA_URI"], ["TOGGLE"], "github.com/o/r")
        self.old = {key: os.environ.get(key) for key in ("PATH", "HOME", "FAKE_DIR", "FAKE_SSH_DOWN", "XDG_STATE_HOME",
                                                         "PI_ENGRAM_HOME", "MACHINE_REPORT_SSHD_CONFIG_ROOT",
                                                         "MACHINE_REPORT_TEST_PLATFORM", "MUX_BACKEND", "REX_BLOCK",
                                                         "HERDR_ENV", "XDG_CONFIG_HOME")}
        os.environ.pop("PI_ENGRAM_HOME", None)
        # This machine's backend orders and judges the saved machines (machine_list.local_backend), never the
        # caller's pane: these Herdr fixtures pin herdr; the Rex host tests choose rex.
        for name in ("REX_BLOCK", "HERDR_ENV", "XDG_CONFIG_HOME"):
            os.environ.pop(name, None)
        os.environ["MUX_BACKEND"] = "herdr"
        os.environ.pop("FAKE_SSH_DOWN", None)
        # The system directories, without the pinned tools: a CI runner ships some of them in /usr/bin
        # (kubectl, az, gh), which a workstation does not, and the probes would count them as installed.
        pinned = {pin.get("command", name) for host in (check.Host("darwin", "arm64"), check.Host("linux", "x64"))
                  for name, pin in self.ref.pins_for(host).items()}
        system = self.base / "system-bin"
        system.mkdir()
        # Their python3 is not linked: the gate's comes first (gate_python, macOS's /usr/bin/python3 can crash).
        for directory in (Path("/usr/bin"), Path("/bin")):  # gate-python: copied without python, behind the gate's
            for entry in directory.iterdir() if directory.is_dir() else ():
                if entry.name not in pinned and not entry.name.startswith("python") \
                        and not os.path.lexists(system / entry.name):
                    (system / entry.name).symlink_to(entry)
        os.environ.update(PATH=os.pathsep.join([str(bin_dir), str(python_dir()), str(system)]), FAKE_DIR=str(self.base), HOME=str(self.home("local")),
                          XDG_STATE_HOME=str(self.base / "state"))
        self.machines([("a", "faraway", "box", True)], [("a", "reachable")])
        self.home("box")
        sshd = self.base / "sshd-box"
        (sshd / "sshd_config.d").mkdir(parents=True)
        (sshd / "sshd_config").write_text("Include sshd_config.d/*.conf\n")
        (sshd / "sshd_config.d/50-clientalive.conf").write_text("ClientAliveInterval 60\n")
        # Fake SSH runs the probe on this test host, so point Linux probes at
        # the fixture instead of the real machine's sshd configuration.
        os.environ["MACHINE_REPORT_SSHD_CONFIG_ROOT"] = str(sshd)

    def tearDown(self) -> None:
        for key, value in self.old.items():
            if value is None:
                os.environ.pop(key, None)
            else:
                os.environ[key] = value
        self.tmp.cleanup()

    def machines(self, rows: list[tuple[str, str, str, bool]], states: list[tuple[str, str]]) -> None:
        (self.base / "machines.json").write_text(json.dumps(
            [{"id": i, "label": label, "target": f"me@{host}", "enabled": on} for i, label, host, on in rows]))
        (self.base / "status.json").write_text(json.dumps([{"id": i, "status": s, "error": None} for i, s in states]))

    def home(self, name: str) -> Path:
        """A machine home that matches the reference exactly."""
        home = self.base / ("home-local" if name == "local" else f"home-{name}")
        if home.exists():
            return home
        node = home / f".nvm/versions/node/v{NODE_PIN}/bin/node"
        executable(node, f"#!/bin/sh\n[ \"$1\" = --version ] && echo v{NODE_PIN} || echo 1.8.0\n")  # node, or Pi through it
        executable(home / ".local/bin/pi", f'#!/usr/bin/env bash\n# Managed Pi CLI shim by loomatic bootstrap.\nexec {node} /x/cli.js "$@"\n')
        executable(home / ".local/bin/herdr", "#!/bin/sh\necho herdr 0.9.5\n")
        executable(home / ".local/bin/lane-heavy", "#!/bin/sh\necho '{\"max\": 4, \"lane_budget\": 9}'\n")
        executable(home / ".local/bin/kubectl", "#!/bin/sh\n[ \"$1\" = version ] && echo 'Client Version: v1.37.3' || printf 'aks-dev\\naks-prod\\n'\n")
        (home / ".kube").mkdir(parents=True)
        (home / ".kube/config").write_text("apiVersion: v1\n")
        for path, data in FILES.items():
            (home / path).parent.mkdir(parents=True, exist_ok=True)
            (home / path).write_bytes(data)
        state = home / ".local/state/loomatic"
        state.mkdir(parents=True)
        (state / "installed.json").write_text(json.dumps({"format": 1, "commit": self.commit, "components": [], "dependencies": []}))
        (home / ".config/zsh").mkdir(parents=True)
        (home / ".config/zsh/secrets.zsh").write_text('export ALPHA_TOKEN="value-never-read-out"\nexport BETA_URI="x"\n')
        for harness in check.SIGNING:
            (home / f".ssh/id_ed25519_{harness}_github.pub").parent.mkdir(parents=True, exist_ok=True)
            (home / f".ssh/id_ed25519_{harness}_github.pub").write_text("ssh-ed25519 AAAA\n")
        (home / ".ssh/id_ed25519_herdr_auth").write_text("key\n")
        (home / ".config/git").mkdir(parents=True)
        (home / ".config/git/allowed_signers").write_text("me ssh-ed25519 AAAA\n")
        for login in (".claude/.credentials.json", ".codex/auth.json", ".pi/agent/auth.json", ".config/gh/hosts.yml"):
            (home / login).parent.mkdir(parents=True, exist_ok=True)
            (home / login).write_text("{}\n")
        return home

    def lines(self) -> list[str]:
        return check.machine_lines(self.ref)

    def test_matching_machines_offline_and_disabled_ones(self) -> None:
        self.machines([("a", "faraway", "box", True), ("b", "nas", "nas", True), ("c", "old", "old", False)],
                      [("a", "reachable"), ("b", "offline")])
        lines = self.lines()
        self.assertEqual(len(lines), 4, lines)
        self.assertTrue(lines[0].startswith(f"machine {socket.gethostname().split('.')[0]} (this machine): matches origin/main"),
                        lines[0])
        self.assertTrue(lines[1].startswith("machine faraway: matches origin/main"), lines[1])
        self.assertTrue(lines[1].endswith("lane-heavy 4 slots, lane budget 9, notify off, memory sync off"), lines[1])
        self.assertIn("machine old: disabled", lines)
        # A budget from the neutral LANE_HEAVY_LANE_BUDGET names it.
        executable(self.home("box") / ".local/bin/lane-heavy", "#!/bin/sh\necho '{\"max\": 4, \"lane_budget\": 5, "
                   "\"lane_budget_source\": \"LANE_HEAVY_LANE_BUDGET\"}'\n")
        faraway = next(line for line in self.lines() if line.startswith("machine faraway: "))
        self.assertIn("lane budget 5 (LANE_HEAVY_LANE_BUDGET),", faraway)
        self.assertIn("WARNING machine nas: offline; lanes cannot run there", lines)
        self.assertNotIn("value-never-read-out", "\n".join(lines))

    def test_drift_is_named_with_its_remedy(self) -> None:
        box = self.home("box")
        executable(box / ".local/bin/herdr", "#!/bin/sh\necho herdr 0.9.4\n")
        # A shim from before the exact Pi Node pin, on the system Node.
        system = box / "usr/bin/node"
        executable(system, '#!/bin/sh\n[ "$1" = --version ] && echo v26.13.1 || echo 1.8.0\n')
        executable(box / ".local/bin/pi", f'#!/usr/bin/env bash\n# Managed Pi CLI shim by loomatic bootstrap.\nexec {system} /x/cli.js "$@"\n')
        (box / ".local/bin/herdr-service").write_text("# older\n")
        (box / ".local/state/loomatic/installed.json").write_text(json.dumps({"format": 1, "commit": "0" * 40}))
        (box / ".config/zsh/secrets.zsh").write_text('export ALPHA_TOKEN="x"\nexport GAMMA="x"\nexport TOGGLE=1\n')
        (box / ".codex/auth.json").unlink()
        lines = [line for line in self.lines() if line.split(":")[0].endswith(" faraway")]
        text = "\n".join(lines)
        self.assertTrue(all(line.startswith("WARNING machine faraway: ") for line in lines), lines)
        self.assertIn("herdr 0.9.4 (pin 0.9.5)", text)
        self.assertIn(f"Pi's Node 26.13.1 at {system} (pin {NODE_PIN} through nvm)", text)
        self.assertNotIn("pi-coding-agent 1.8.0", text)
        self.assertIn("python3 scripts/bootstrap.py deps install --yes --dependencies herdr,pi-coding-agent", text)
        self.assertIn(f"installed commit at {'0' * 12}, unknown here; files differ: ~/.local/bin/herdr-service", text)
        self.assertIn("python3 scripts/bootstrap.py install --yes --changed-since installed", text)
        self.assertIn("missing BETA_URI; extra GAMMA", text)  # TOGGLE is an optional toggle
        self.assertIn("missing codex login", text)
        # A record at the reference with drifted files asks for a files-only sync instead.
        (box / ".local/state/loomatic/installed.json").write_text(json.dumps({"format": 1, "commit": self.commit}))
        text = "\n".join(self.lines())
        self.assertIn("installed files do not match origin/main: files differ: ~/.local/bin/herdr-service", text)
        self.assertIn("install --yes --skip-dependency-install", text)
        (box / ".local/state/loomatic/installed.json").unlink()
        self.assertIn("no install record", "\n".join(self.lines()))
        # A record at the path it had before the project's rename is no longer read.
        former = box / ".local/state/dotfiles/installed.json"
        former.parent.mkdir(parents=True)
        former.write_text(json.dumps({"format": 1, "commit": self.commit}))
        self.assertIn("no install record", "\n".join(self.lines()))
        (box / ".local/state/loomatic/installed.json").write_text(json.dumps({"format": 1, "commit": "0" * 40}))
        self.assertIn(f"installed commit at {'0' * 12}, unknown here", "\n".join(self.lines()))

    def test_a_pin_read_through_its_managed_interpreter(self) -> None:
        # Posting has no --version: its pin is read by the uv tool environment's Python, a ~/ path on the machine.
        self.ref.manifest = json.loads(json.dumps(MANIFEST))
        self.ref.manifest["dependencies"]["posting"] = {
            "version_command": ["~/.local/share/uv/tools/posting/bin/python", "-c", "print('x')"],
            "version_regex": r"^([0-9]+\.[0-9]+\.[0-9]+)\s*$", "pinned_version": "2.11.1"}
        box = self.home("box")
        # A posting on PATH without the managed environment is not read: absent and unrecorded, it is no drift.
        executable(box / ".local/bin/posting", "#!/bin/sh\necho 2.10.0\n")
        self.assertNotIn("posting", self.faraway())
        python = box / ".local/share/uv/tools/posting/bin/python"
        executable(python, "#!/bin/sh\necho 2.10.0\n")
        self.assertIn("posting 2.10.0 (pin 2.11.1)", self.faraway())
        executable(python, "#!/bin/sh\necho 2.11.1\n")
        text = self.faraway()
        self.assertNotIn("(pin 2.11.1)", text)
        self.assertIn("extra posting", text)  # on the pin there, absent here

    def test_retired_secret_names_are_named_for_deletion(self) -> None:
        # The removed codext tmux wrapper's toggles left secrets.zsh.example: a machine that still exports them is
        # told to delete them, never to add them back to the example.
        box = self.home("box")
        (box / ".config/zsh/secrets.zsh").write_text(
            'export ALPHA_TOKEN="x"\nexport BETA_URI="x"\nexport CODEX_TMUX_AGENT_COLOR="${CODEX_TMUX_AGENT_COLOR:-1}"\n'
            'export CODEX_TMUX_AGENT_PANES=1\n')
        text = self.faraway()
        self.assertIn("secrets.zsh still exports retired names CODEX_TMUX_AGENT_COLOR, CODEX_TMUX_AGENT_PANES. "
                      "Remedy there: delete them from ~/.config/zsh/secrets.zsh", text)
        self.assertNotIn("names differ", text)
        (box / ".config/zsh/secrets.zsh").write_text('export ALPHA_TOKEN="x"\nexport BETA_URI="x"\n')
        self.assertNotIn("retired", self.faraway())

    def test_an_example_of_optional_names_still_defines_the_expected_names(self) -> None:
        # The public example exports only optional names: a machine needs none of them, its own names come from
        # secrets.names.local, and a name in neither is still extra.
        self.ref.secrets, self.ref.optional = [], ["OPT_KEY", "TOGGLE"]
        box = self.home("box")
        (box / ".config/zsh/secrets.zsh").write_text('export OPT_KEY="x"\n')
        self.assertNotIn("names differ", self.faraway())
        (box / ".config/zsh/secrets.zsh").write_text('export OPT_KEY="x"\nexport UNLISTED_TOKEN="x"\n')
        self.assertIn("names differ from secrets.zsh.example: extra UNLISTED_TOKEN", self.faraway())
        (box / ".config/zsh/secrets.names.local").write_text("UNLISTED_TOKEN\nPROJECT_TOKEN\n")
        text = self.faraway()
        self.assertIn("missing PROJECT_TOKEN", text)
        self.assertNotIn("UNLISTED_TOKEN", text)

    def test_the_shipped_example_demands_no_name_and_lists_only_names_the_repository_reads(self) -> None:
        exports = check.EXPORT.findall((ROOT / check.SECRETS_EXAMPLE).read_text())
        self.assertTrue(exports)
        # Only the file's own load guard is unconditional; any other required name would be demanded of every machine.
        self.assertEqual([name for name, value in exports if f"${{{name}:-" not in value], ["ZSH_SECRETS_CONFIG_LOADED"])
        tracked = subprocess.run(["git", "ls-files", "-z"], cwd=ROOT, check=True, capture_output=True).stdout
        readers = [ROOT / path for path in tracked.decode().split("\0") if path and not path.startswith("docs/")
                   and not path.startswith("scripts/test_") and path != check.SECRETS_EXAMPLE
                   and (ROOT / path).is_file()]
        texts = [path.read_text(errors="ignore") for path in readers]
        for name, _ in exports:
            with self.subTest(name=name):
                self.assertTrue(any(re.search(rf"\b{name}\b", text) for text in texts), f"nothing reads {name}")

    def test_the_machine_local_names_overlay_expects_names_per_machine(self) -> None:
        local, box = self.home("local"), self.home("box")
        extra = 'export ALPHA_TOKEN="x"\nexport BETA_URI="x"\nexport PROJECT_TOKEN="value-never-read-out"\nexport PROJECT_DB_URI="x"\n'
        for home in (local, box):
            (home / ".config/zsh/secrets.zsh").write_text(extra)

        def report(label: str) -> str:
            return "\n".join(line for line in self.lines() if line.split(":")[0].endswith(f" {label}"))

        this = f"{socket.gethostname().split('.')[0]} (this machine)"
        # Absent: the names only this machine needs are extra, on the remote machine and on this one.
        self.assertIn("extra PROJECT_DB_URI, PROJECT_TOKEN", report("faraway"))
        self.assertIn("or a name only this machine needs to ~/.config/zsh/secrets.names.local there", report("faraway"))
        self.assertIn("extra PROJECT_DB_URI, PROJECT_TOKEN", report(this))
        # Present on the remote machine only: it matches, this machine still warns (one overlay per machine).
        (box / ".config/zsh/secrets.names.local").write_text("# names only\nPROJECT_TOKEN\n\n  PROJECT_DB_URI  # db\n")
        self.assertTrue(report("faraway").startswith("machine faraway: matches origin/main"), report("faraway"))
        self.assertIn("extra PROJECT_DB_URI, PROJECT_TOKEN", report(this))
        (local / ".config/zsh/secrets.names.local").write_text("PROJECT_TOKEN\nPROJECT_DB_URI\n")
        self.assertTrue(report(this).startswith(f"machine {this}: matches origin/main"), report(this))
        # Its names are expected: one missing from secrets.zsh is named; a line that is not a name is named by
        # number, never by its text (it may hold a value).
        (box / ".config/zsh/secrets.names.local").write_text(
            "PROJECT_TOKEN\nPROJECT_DB_URI\nPROJECT_CACHE_URI\nPROJECT_KEY=value-never-read-out\n")
        text = report("faraway")
        self.assertIn("missing PROJECT_CACHE_URI", text)
        self.assertIn("names differ from secrets.zsh.example and ~/.config/zsh/secrets.names.local", text)
        self.assertIn("~/.config/zsh/secrets.names.local line 4 is not a name", text)
        self.assertNotIn("value-never-read-out", "\n".join(self.lines()))
        # An overlay that exists but is not readable text is named as such, not taken as absent.
        (box / ".config/zsh/secrets.names.local").write_bytes(b"PROJECT_TOKEN\n\xff\xfe value-never-read-out\n")
        text = report("faraway")
        self.assertIn("~/.config/zsh/secrets.names.local exists but cannot be read as UTF-8 text", text)
        self.assertNotIn("value-never-read-out", "\n".join(self.lines()))

    def test_symlinks_into_the_checkout_are_named(self) -> None:
        box = self.home("box")
        repo = box / "Sources/o/example-repo"
        (repo / "harlequin/Library").mkdir(parents=True)
        (box / ".local/state/loomatic/installed.json").write_text(
            json.dumps({"format": 1, "commit": self.commit, "components": [], "dependencies": [], "repo": str(repo)}))
        (box / "Library").symlink_to("Sources/o/example-repo/harlequin/Library")  # relative, like stow's
        (box / ".local/bin/ssh-fix-perms").symlink_to(repo / "ssh/bin/ssh-fix-perms")  # broken
        (box / "elsewhere").symlink_to(box / ".config")  # not into the checkout
        text = "\n".join(line for line in self.lines() if " faraway" in line.split(":")[0])
        self.assertIn("symlinks into the Loomatic checkout", text)
        self.assertIn("~/Library, ~/.local/bin/ssh-fix-perms. Remedy there: remove those links", text)
        self.assertNotIn("~/elsewhere", text)

    def test_legacy_backups_in_the_home_root_are_named_with_the_remedy(self) -> None:
        box = self.home("box")
        (box / ".dotfiles-prestow-20261101").mkdir()
        (box / ".dotfiles-prestow-20261102").mkdir()
        (box / ".dotfiles-prestow-20261102/secret.txt").write_text("contents-never-read-out\n")
        (box / ".dotfiles-backups").mkdir()
        (box / ".dotfiles-other").mkdir()  # not a backup name
        (box / ".local/state/loomatic/backups/20261127-090000").mkdir(parents=True)  # the new root is fine
        text = "\n".join(line for line in self.lines() if " faraway" in line.split(":")[0])
        self.assertIn("WARNING machine faraway: old bootstrap backups in the home root (3): ~/.dotfiles-backups, "
                      "~/.dotfiles-prestow-20261101, ~/.dotfiles-prestow-20261102. Remedy there: review them, then "
                      "delete them or move them out of the home root by hand", text)
        self.assertIn("~/.local/state/loomatic/backups/ and keeps the 10 most recent runs", text)
        self.assertNotIn(".dotfiles-other", text)
        self.assertNotIn("contents-never-read-out", text)
        self.assertTrue((box / ".dotfiles-prestow-20261101").is_dir())  # read-only: left alone
        for name in (".dotfiles-prestow-20261101", ".dotfiles-prestow-20261102", ".dotfiles-backups"):
            (box / name / "secret.txt").unlink(missing_ok=True)
            (box / name).rmdir()
        text = "\n".join(line for line in self.lines() if " faraway" in line.split(":")[0])
        self.assertTrue(text.startswith("machine faraway: matches origin/main"), text)

    def test_machines_are_compared_with_this_one(self) -> None:
        box = self.home("box")
        (box / ".local/bin/kubectl").unlink()
        (box / ".config/git/allowed_signers").write_text("me ssh-ed25519 BBBB\n")
        text = "\n".join(line for line in self.lines() if line.split(":")[0].endswith(" faraway"))
        self.assertIn("kube contexts differ from", text)
        self.assertIn("missing aks-dev, aks-prod", text)
        self.assertIn("pinned tools differ from", text)
        self.assertIn("absent kubectl", text)
        self.assertIn("allowed_signers differs from", text)

    def test_the_root_notifier_state_names_the_server_host_only(self) -> None:
        config = self.home("box") / ".config/mux/notify.toml"
        config.parent.mkdir(parents=True)
        config.write_text('enabled = true\nserver = "https://ntfy.example.org/base"\ntopic = "secret-topic"\n'
                          'token_env = "NTFY_TOKEN"\n')
        lines = self.lines()
        faraway = next(line for line in lines if line.startswith("machine faraway:"))
        self.assertIn(", notify on (ntfy.example.org), memory sync", faraway)
        self.assertNotIn("secret-topic", "\n".join(lines))
        self.assertNotIn("/base", "\n".join(lines))
        config.write_text(config.read_text().replace("enabled = true", "enabled = false"))
        self.assertIn(", notify off, ", next(line for line in self.lines() if line.startswith("machine faraway:")))
        config.write_text("enabled = [unclosed\n")
        self.assertIn("WARNING machine faraway: ~/.config/mux/notify.toml cannot be read. Remedy there: mux notify "
                      "status", "\n".join(self.lines()))

    def test_a_failed_project_sync_is_named(self) -> None:
        memory = self.home("box") / ".local/share/pi-engram-memory"
        (memory / "sync-state").mkdir(parents=True)
        (memory / "sync.json").write_text('{"format": 1, "remote": "git@github.com:o/m.git"}')
        (memory / "sync-state/github.com_o_r.json").write_text(json.dumps(
            {"time": "2026-11-26T10:00:00+00:00", "origin": "github.com/o/r", "pull": "offline", "push": "nothing"}))
        # Another project's success in the machine-wide file does not hide it.
        (memory / "sync-state.json").write_text('{"time": "2026-11-26T11:00:00+00:00", "pull": "ok", "push": "ok"}')
        self.assertIn("WARNING machine faraway: Engram memory sync failed: 2026-11-26T10:00:00+00:00 pull offline",
                      "\n".join(self.lines()))

    def test_a_sync_deferred_inside_a_lane_is_healthy(self) -> None:
        memory = self.home("box") / ".local/share/pi-engram-memory"
        (memory / "sync-state").mkdir(parents=True)
        (memory / "sync.json").write_text('{"format": 1, "remote": "git@github.com:o/m.git"}')
        deferred = {"time": "2026-11-26T10:00:00+00:00", "pull": "ok", "push": "deferred (lane)"}
        (memory / "sync-state/github.com_o_r.json").write_text(json.dumps({**deferred, "origin": "github.com/o/r"}))
        (memory / "sync-state/personal.json").write_text(json.dumps({**deferred, "origin": "personal"}))
        self.machines([("a", "faraway", "box", True)], [("a", "reachable")])
        lines = self.lines()
        self.assertNotIn("Engram", "\n".join(line for line in lines if line.startswith("WARNING")))
        line = next(item for item in lines if item.startswith("machine faraway:"))
        self.assertTrue(line.endswith("push deferred (lane), personal 2026-11-26T10:00:00+00:00 pull ok push deferred (lane)"),
                        line)
        # A failed pull inside a lane is still a failure.
        (memory / "sync-state/github.com_o_r.json").write_text(json.dumps(
            {**deferred, "origin": "github.com/o/r", "pull": "offline"}))
        self.assertIn("WARNING machine faraway: Engram memory sync failed: 2026-11-26T10:00:00+00:00 pull offline "
                      "push deferred (lane)", "\n".join(self.lines()))

    def test_a_project_sync_state_is_found_by_store_key_and_a_foreign_folded_one_ignored(self) -> None:
        memory = self.home("box") / ".local/share/pi-engram-memory"
        (memory / "sync-state").mkdir(parents=True)
        (memory / "sync.json").write_text('{"format": 1, "remote": "git@github.com:o/m.git"}')
        key = hashlib.sha256(b"origin:github.com/o/r").hexdigest()
        (memory / f"sync-state/{key}.json").write_text(json.dumps(
            {"time": "2026-11-26T10:00:00+00:00", "origin": "github.com/o/r", "pull": "offline", "push": "nothing"}))
        self.assertIn("WARNING machine faraway: Engram memory sync failed: 2026-11-26T10:00:00+00:00 pull offline",
                      "\n".join(self.lines()))
        # An older version's folded name shared with another origin (github.com/o_r): not this project's state.
        (memory / f"sync-state/{key}.json").unlink()
        (memory / "sync-state/github.com_o_r.json").write_text(json.dumps(
            {"time": "2026-11-26T10:00:00+00:00", "origin": "github.com/o_r", "pull": "offline", "push": "nothing"}))
        (memory / "sync-state.json").write_text(json.dumps(
            {"time": "2026-11-26T11:00:00+00:00", "origin": "github.com/o/r", "pull": "ok", "push": "ok"}))
        self.assertNotIn("Engram memory sync failed", "\n".join(self.lines()))

    def test_the_personal_store_sync_is_reported_and_its_failure_named(self) -> None:
        memory = self.home("box") / ".local/share/pi-engram-memory"
        (memory / "sync-state").mkdir(parents=True)
        (memory / "sync.json").write_text('{"format": 1, "remote": "git@github.com:o/m.git"}')
        ok = {"time": "2026-11-26T10:00:00+00:00", "pull": "ok", "push": "ok"}
        (memory / "sync-state/github.com_o_r.json").write_text(json.dumps({**ok, "origin": "github.com/o/r"}))
        self.machines([("a", "faraway", "box", True)], [("a", "reachable")])
        line = next(item for item in self.lines() if "faraway" in item)
        self.assertTrue(line.endswith("pull ok push ok, personal set up, not run yet"), line)
        (memory / "sync-state/personal.json").write_text(json.dumps({**ok, "origin": "personal"}))
        line = next(item for item in self.lines() if "faraway" in item)
        self.assertTrue(line.endswith("push ok, personal 2026-11-26T10:00:00+00:00 pull ok push ok"), line)
        (memory / "sync-state/personal.json").write_text(json.dumps(
            {**ok, "origin": "personal", "error": "Personal chunk c1 holds foreign records; nothing imported"}))
        self.assertIn("WARNING machine faraway: Engram personal memory sync failed: 2026-11-26T10:00:00+00:00 "
                      "pull ok push ok (Personal chunk c1 holds foreign records", "\n".join(self.lines()))

    # Each backend's service records and the command that manages them: herdr-service's, Rex mux-service's.
    SERVICE_STATES = {"herdr-service": ("state/herdr-service", {"pane_id": "w1:p9"}),
                      "mux-service": ("state/mux-service/rex", {"block_id": "block:9", "backend": "rex"})}

    def forward(self, port: int, permit: list[str] | None = None, cli: str = "herdr-service") -> None:
        """A borrowed-egress service record (herdr-service's or Rex mux-service's): ssh -R 127.0.0.1:<port> to
        the machine."""
        where, extra = self.SERVICE_STATES[cli]
        state = self.base / where
        state.mkdir(parents=True, exist_ok=True)
        permit = ["-o", "PermitRemoteOpen=api.example.invalid:443 kv.example.invalid:443"] if permit is None else permit
        (state / "egress-socks.json").write_text(json.dumps({**extra, "command": [
            "ssh", "-N", "-o", "BatchMode=yes", *permit, "-R", f"127.0.0.1:{port}", "me@box"]}))

    def test_a_reverse_socks_forward_is_checked_on_its_machine(self) -> None:
        for cli in self.SERVICE_STATES:
            with self.subTest(cli=cli):
                self.reverse_socks_forward_is_checked(cli)
                shutil.rmtree(self.base / self.SERVICE_STATES[cli][0])

    def reverse_socks_forward_is_checked(self, cli: str) -> None:
        server = socket.socket()
        self.addCleanup(server.close)
        server.bind(("127.0.0.1", 0))
        server.listen()
        port = server.getsockname()[1]

        def answer() -> None:  # one SOCKS5 greeting: no authentication accepted
            conn, _ = server.accept()
            with conn:
                if conn.recv(3) == bytes([5, 1, 0]):
                    conn.sendall(bytes([5, 0]))
        threading.Thread(target=answer, daemon=True).start()
        self.forward(port, cli=cli)
        self.assertTrue(self.lines()[1].endswith(f"SOCKS forward 127.0.0.1:{port} up"), self.lines())
        server.close()
        # Down: a port held bound but never listening refuses connections, and nothing else can take it (the
        # closed server's port could be reused by a parallel test).
        holder = socket.socket()
        self.addCleanup(holder.close)
        holder.bind(("127.0.0.1", 0))
        port = holder.getsockname()[1]
        self.forward(port, cli=cli)
        lines = self.lines()
        self.assertIn(f"WARNING machine faraway: SOCKS forward 127.0.0.1:{port} down. Remedy here: {cli} restart "
                      "egress-socks", lines)
        self.assertNotIn("bootstrap.py", "\n".join(lines))  # a sync does not bring a forward back
        # A forward open to any host is a warning, whatever its state; its remedy is the service, not a sync.
        for unbounded in ([], ["-o", "PermitRemoteOpen=any"]):
            self.forward(port, unbounded, cli)
            text = "\n".join(self.lines())
            self.assertIn(f"WARNING machine faraway: SOCKS forward 127.0.0.1:{port} has no PermitRemoteOpen", text)
            self.assertIn(f"Remedy here: start {cli} egress-socks with -o PermitRemoteOpen=", text)
            self.assertNotIn("bootstrap.py", text)
        self.forward(port, ["-oPermitRemoteOpen=api.example.invalid:443"], cli)
        self.assertNotIn("PermitRemoteOpen", "\n".join(self.lines()))
        # A deliberately stopped unbounded forward is neither probed nor reported as down.
        record = self.base / self.SERVICE_STATES[cli][0] / "egress-socks.json"
        self.forward(port, [], cli)
        record.write_text(json.dumps({**json.loads(record.read_text()), "stopped_at": 1}))
        self.assertEqual(check.socks_forwards("me@box"), ({}, set()))
        self.assertNotIn("SOCKS", "\n".join(self.lines()))
        record.unlink()
        self.assertNotIn("SOCKS", "\n".join(self.lines()))

    def test_the_compared_files_cover_the_lane_helpers(self) -> None:
        # The real manifest at HEAD: its herdr sync roots, per platform, and the contracts the custom kinds render.
        ref = check.reference("HEAD")
        manifest = tomllib.loads((ROOT / "config/bootstrap.toml").read_text())
        for host in (check.Host("darwin", "arm64"), check.Host("linux", "x64")):
            files = ref.expected(host, ref.components_for(host, {}))
            for target in ("~/.local/bin/via-mac-egress", "~/.local/lib/mux/lane_authority.py",
                           "~/.local/lib/mux/mux_lane/api.py",
                           "~/.local/lib/mux/mux_shared.py", "~/.local/share/herdr/plugins/laneguard/laneguard.py"):
                self.assertIn(target[2:], files, (host, target))
            # Antigravity is a default harness like the other three: expected without an install record.
            for target in (".claude/CLAUDE.md", ".codex/AGENTS.md", ".pi/agent/AGENTS.md", ".gemini/GEMINI.md",
                           ".local/bin/agent-memory", ".claude/skills/forge-pr-workflow/scripts/forge/core.py",
                           ".zshrc"):
                self.assertIn(target, files, (host, target))
            self.assertFalse(any("__pycache__" in path for path in files))
            self.assertNotIn(".local/bin/discord", files)  # opt-in: only with discord in the install record
            self.assertNotIn(".claude/skills/discord/SKILL.md", files)  # the discord component's optional skill
            self.assertIn(".local/bin/discord", ref.expected(host, ref.components_for(host, {"components": ["discord"]})))
            self.assertIn(".claude/skills/discord/SKILL.md",
                          ref.expected(host, ref.components_for(host, {"components": ["discord"]})))
        self.assertIn("Library/Application Support/harlequin/config.toml",
                      ref.expected(check.Host("darwin", "arm64"), {"harlequin"}))
        self.assertEqual(list(ref.expected(check.Host("linux", "x64"), {"harlequin"})), [".config/harlequin/config.toml"])
        for component, roots in check.CUSTOM_ROOTS.items():
            self.assertIn(component, manifest["components"])
            self.assertIn(manifest["components"][component]["kind"], ("sync_engram", "sync_claude", "sync_codex",
                                                                      "sync_pi", "sync_antigravity"))
            for root in roots:
                self.assertTrue((ROOT / root["source"]).exists(), root)

    def test_an_opt_in_file_counts_only_where_its_component_is_installed(self) -> None:
        # The synthetic MANIFEST leaves antigravity out of its defaults (the real one has it): it stands in for
        # an opt-in component that also brings a signing key.
        self.ref.files.append(expected(".gemini/GEMINI.md", b"# contract\n", "antigravity"))
        box, record = self.home("box"), self.home("box") / ".local/state/loomatic/installed.json"
        (box / ".ssh/id_ed25519_antigravity_github.pub").unlink()
        faraway = lambda: "\n".join(line for line in self.lines() if line.split(":")[0].endswith(" faraway"))
        self.assertIn("machine faraway: matches origin/main", faraway(), "absent and not installed: quiet")
        record.write_text(json.dumps({"format": 1, "commit": self.commit, "components": ["antigravity"], "dependencies": []}))
        text = faraway()
        self.assertIn("installed files do not match origin/main: files missing: ~/.gemini/GEMINI.md", text)
        self.assertIn("missing antigravity signing key", text)  # its key is expected with it, not before
        (box / ".ssh/id_ed25519_antigravity_github.pub").write_text("ssh-ed25519 AAAA\n")
        (box / ".gemini").mkdir()
        (box / ".gemini/GEMINI.md").write_bytes(b"# contract\n")
        self.assertIn("machine faraway: matches origin/main", faraway())
        (box / ".gemini/GEMINI.md").write_bytes(b"# older\n")
        self.assertIn("installed files do not match origin/main: files differ: ~/.gemini/GEMINI.md", faraway())

    def test_a_component_the_remembered_overlay_selects_is_expected_there(self) -> None:
        # The reference knows kit by its current name; the overlay may still use the former one (renamed_from).
        self.ref.manifest = {**MANIFEST, "components": {**MANIFEST["components"],
                                                        "kit": {"kind": "sync", "renamed_from": ["old-kit"]}}}
        overlay = self.base / "overlay"
        overlay.mkdir()
        (overlay / "loomatic-overlay.toml").write_text(
            'format = 1\n[selection]\ncomponents = ["antigravity", "zsh"]\n'
            '[machines.box.selection]\ncomponents = ["old-kit", "ghost"]\n'
            '[machines.other.selection]\ncomponents = ["pi-only-elsewhere"]\n')
        record = self.home("box") / ".local/state/loomatic/installed.json"
        faraway = lambda: "\n".join(line for line in self.lines() if line.split(":")[0].endswith(" faraway"))

        def remember(components: list[str], path: Path = overlay) -> None:
            record.write_text(json.dumps({"format": 1, "commit": self.commit, "components": components,
                                          "dependencies": [], "overlay": {"path": str(path), "machine": "box"}}))
        remember([])
        text = faraway()
        self.assertIn("WARNING machine faraway: overlay selection not installed there: antigravity, kit. "
                      "Remedy there, in its Loomatic checkout at origin/main: python3 scripts/bootstrap.py install --yes",
                      text)
        self.assertIn("note: overlay selection names components origin/main does not have: ghost", text)
        self.assertNotIn("pi-only-elsewhere", text)  # another machine's selection
        remember(["antigravity", "old-kit"])  # a record still naming the former name counts
        self.assertNotIn("overlay selection not installed", faraway())
        remember([], self.base / "gone")
        text = faraway()
        self.assertNotIn("overlay selection not installed", text)
        self.assertIn("note: overlay selection not checked there: the remembered overlay's loomatic-overlay.toml: "
                      "not readable", text)

    def test_root_contracts_are_compared_with_the_render_of_the_machines_profile(self) -> None:
        # The reference's contracts/ render with each machine's ~/.config/loomatic/profile.toml.
        self.ref.contracts = {"codex.md": "# Codex\nAnswer in {{language.user}}.\n"}
        self.ref.files.append(expected(".codex/AGENTS.md", b"# Codex\nAnswer in English.\n", "codex"))
        box = self.home("box")
        faraway = lambda: "\n".join(line for line in self.lines() if line.split(":")[0].endswith(" faraway"))
        (box / ".codex/AGENTS.md").write_text("# Codex\nAnswer in English.\n")
        self.assertIn("machine faraway: matches origin/main", faraway(), "no profile: the default render")
        (box / ".codex/AGENTS.md").write_text("# Codex\nAnswer in German.\n")
        self.assertIn("files differ: ~/.codex/AGENTS.md", faraway())
        # A profile at the path it had before the project's rename is no longer read.
        (box / ".config/dotfiles").mkdir(parents=True)
        (box / ".config/dotfiles/profile.toml").write_text('[language]\nuser = "German"\n')
        self.assertIn("files differ: ~/.codex/AGENTS.md", faraway())
        (box / ".config/loomatic").mkdir(parents=True)
        (box / ".config/loomatic/profile.toml").write_text('[language]\nuser = "German"\n')
        self.assertIn("machine faraway: matches origin/main", faraway(), "the profile's render")
        (box / ".config/loomatic/profile.toml").write_text('[language]\nreply = "German"\n')
        text = faraway()
        self.assertIn("profile: ~/.config/loomatic/profile.toml: unknown key language.reply", text)
        self.assertNotIn("German\"", text, "the profile's values are never printed")
        # A broken link or a directory at the path is what the bootstrap reads and refuses: never skipped.
        (box / ".config/loomatic/profile.toml").unlink()
        for make in (lambda: (box / ".config/loomatic/profile.toml").symlink_to(box / "nowhere"),
                     lambda: (box / ".config/loomatic/profile.toml").mkdir()):
            make()
            self.assertIn("profile: ~/.config/loomatic/profile.toml: the profile must be a regular file", faraway())
            path = box / ".config/loomatic/profile.toml"
            path.rmdir() if path.is_dir() and not path.is_symlink() else path.unlink()

    def test_a_default_harness_signing_key_is_expected_everywhere(self) -> None:
        (self.home("box") / ".ssh/id_ed25519_codex_github.pub").unlink()
        self.assertIn("WARNING machine faraway: missing codex signing key", "\n".join(self.lines()))

    def probed(self, label: str, host: tuple[str, str], home: str = "local") -> check.Machine:
        """A machine probed in a fake home, then reported as running on host (platform, arch)."""
        os.environ["HOME"] = str(self.home(home))
        if home != "local":
            os.environ["MACHINE_REPORT_SSHD_CONFIG_ROOT"] = str(self.base / f"sshd-{home}")
            os.environ["MACHINE_REPORT_TEST_PLATFORM"] = host[0]
        machine = check.probe(check.Machine(label, None if home == "local" else f"me@{home}"), self.ref)
        os.environ["HOME"] = str(self.home("local"))
        machine.target = None if home == "local" else f"me@{home}"
        machine.seen["host"] = {"platform": host[0], "arch": host[1]}
        return machine

    def test_linux_sshd_clientalive_present_absent_and_unreadable(self) -> None:
        config = self.base / "sshd-box/sshd_config.d/50-clientalive.conf"
        config.write_text("ClientAliveInterval 60\nClientAliveCountMax 3\n")
        machine = self.probed("faraway", ("linux", "x86_64"), "box")
        lines = check.report(machine, self.ref, [machine])
        self.assertEqual(machine.seen["sshd_clientalive"], "present")
        self.assertFalse(any("sshd ClientAliveInterval" in line for line in lines), lines)

        config.unlink()
        machine = self.probed("faraway", ("linux", "x86_64"), "box")
        lines = check.report(machine, self.ref, [machine])
        self.assertEqual(machine.seen["sshd_clientalive"], "absent")
        self.assertTrue(any("WARNING machine faraway: sshd has no ClientAliveInterval" in line
                            and "docs/linux-bootstrap-runbook.md#sshd-clientalive-on-a-linux-machine" in line for line in lines), lines)

        main = self.base / "sshd-box/sshd_config"
        main.unlink()
        main.mkdir()
        machine = self.probed("faraway", ("linux", "x86_64"), "box")
        lines = check.report(machine, self.ref, [machine])
        self.assertEqual(machine.seen["sshd_clientalive"], "unreadable")
        self.assertTrue(any("note: sshd ClientAliveInterval not checked" in line for line in lines), lines)
        self.assertFalse(any("sshd has no ClientAliveInterval" in line for line in lines), lines)

    def test_non_linux_probe_skips_sshd_clientalive(self) -> None:
        machine = self.probed("faraway", ("darwin", "arm64"), "box")
        self.assertIsNone(machine.seen["sshd_clientalive"])

    def test_pins_and_files_follow_the_platform(self) -> None:
        self.ref.manifest = json.loads(json.dumps(MANIFEST))
        self.ref.manifest["dependencies"]["macos-only"] = {
            "version_command": ["macos-only", "--version"], "version_regex": r"([0-9.]+)", "pinned_version": "2.0.0",
            "installers": {"default": {"method": "archive-release", "urls": {"darwin-arm64": "https://x.invalid/a"}}}}
        self.ref.files.append(expected("Library/mac.conf", b"mac\n", "zsh", frozenset({"darwin"})))
        executable(self.home("local") / ".local/bin/macos-only", "#!/bin/sh\necho 1.0.0\n")  # present, not at the pin
        self.assertIn("macos-only", self.ref.pins_for(check.Host("darwin", "arm64")))
        self.assertNotIn("macos-only", self.ref.pins_for(check.Host("linux", "x64")))
        self.assertNotIn("macos-only", self.ref.pins_for(check.Host("darwin", "x64")))
        self.assertIn("herdr", self.ref.pins_for(check.Host("linux", "arm64")))  # no per-host download: everywhere
        self.assertEqual(check.Host.of({"host": {"platform": "linux", "arch": "x86_64"}}), check.Host("linux", "x64"))
        linux = self.probed("tux", ("linux", "x86_64"))
        self.assertTrue(check.report(linux, self.ref, [linux])[0].startswith("machine tux: matches"))
        mac = self.probed("mac", ("darwin", "arm64"))
        text = "\n".join(check.report(mac, self.ref, [mac]))
        self.assertIn("macos-only 1.0.0 (pin 2.0.0)", text)
        self.assertIn("files missing: ~/Library/mac.conf", text)

    def test_an_unpinned_opt_in_dependency_is_expected_only_where_its_component_is_installed(self) -> None:
        self.ref.manifest = json.loads(json.dumps(MANIFEST))
        self.ref.manifest["components"]["herdr-app"] = {"kind": "dependencies", "dependencies": ["herdr-app", "herdr-core"]}
        self.ref.manifest["dependencies"].update({
            "herdr-app": {"platforms": ["darwin"], "detect_paths": ["~/Caskroom/herdr-app"]},
            "herdr-core": {"platforms": ["linux"], "detect_commands": ["herdr-core"]}})
        home = self.home("local")
        record = home / ".local/state/loomatic/installed.json"
        text = lambda host: "\n".join(check.report(machine := self.probed("m", host), self.ref, [machine]))
        self.assertIn("machine m: matches", text(("linux", "x86_64")), "not installed there: nothing expected")
        record.write_text(json.dumps({"format": 1, "commit": self.commit, "components": ["herdr-app"], "dependencies": []}))
        linux = text(("linux", "x86_64"))
        self.assertIn("herdr-app is installed but herdr-core is missing here", linux)
        self.assertIn("bootstrap.py install --yes --components herdr-app --dependencies none", linux)
        self.assertNotIn("herdr-app is missing", linux)  # the macOS cask is not expected on Linux
        self.assertIn("herdr-app is installed but herdr-app is missing here", text(("darwin", "arm64")))
        executable(home / ".local/bin/herdr-core", "#!/bin/sh\nexit 1\n")  # found, never run
        (home / "Caskroom/herdr-app").mkdir(parents=True)
        self.assertIn("machine m: matches", text(("linux", "x86_64")))
        self.assertIn("machine m: matches", text(("darwin", "arm64")))

    def fake_rex(self, home: str, cli: str, server: str | None, *, speaks: tuple[int, int] = (0, 31),
                 api: int = 31) -> None:
        """~/.local/bin/rex there, in Rex 1.0.1's output shape: `version` prints cli and the API revisions it speaks,
        `server status` the running server's version and revision (or fails: no server). It records every call, to
        prove the probe never starts a server."""
        status = (f'printf "you: uid 1000 over unix\\nversion: {server}\\napi: revision {api} (supports 0 to {api})\\n"'
                  if server else 'echo "Error: no Rex server" >&2; exit 4')
        executable(self.home(home) / ".local/bin/rex", f"""#!/bin/sh
echo "$*" >> "$HOME/rex-calls.log"
case "$*" in
  version) printf 'rex {cli}\\ncommit: x\\napi: revision {speaks[1]} (supports {speaks[0]} to {speaks[1]})\\n' ;;
  "--autostart=false --timeout=5s server status") {status} ;;
  *) exit 2 ;;
esac
""")

    def test_rex_drift_against_the_linux_pin(self) -> None:
        self.ref.manifest = json.loads(json.dumps(MANIFEST))
        self.ref.manifest["dependencies"]["rex"] = {
            "version_command": ["rex", "version"], "version_regex": r"(?m)^rex ([0-9.]+)\s*$", "pinned_version": "1.0.1",
            "installers": {"default": {"method": "archive-release", "urls": {
                "linux-x64": "https://x.invalid/c/rex-linux-amd64.tar.gz",
                "linux-arm64": "https://x.invalid/c/rex-linux-arm64.tar.gz"}}}}
        self.assertEqual(self.ref.rex_pin, "1.0.1")
        self.assertNotIn("rex", self.ref.pins_for(check.Host("darwin", "arm64")))
        # All at the pin: nothing to say, on the Mac or the Linux host.
        self.fake_rex("local", "1.0.1", "1.0.1")
        self.fake_rex("box", "1.0.1", "1.0.1")
        mac, tux = self.probed("mac", ("darwin", "arm64")), self.probed("tux", ("linux", "x86_64"), "box")
        self.assertEqual(mac.seen["rex"], {"cli": "1.0.1", "server": "1.0.1", "cli_api": [0, 31], "api": 31,
                                           "server_error": None})
        for machine in (mac, tux):
            self.assertTrue(check.report(machine, self.ref, [mac, tux])[0].startswith(f"machine {machine.label}: matches"))
        # Rex.app updated itself: the pin follows the Mac.
        self.fake_rex("local", "1.0.2", "1.0.2")
        text = "\n".join(check.report(self.probed("mac", ("darwin", "arm64")), self.ref, [mac]))
        self.assertIn("WARNING machine mac: Rex.app runs Rex 1.0.2, the Linux rex pin is 1.0.1", text)
        self.assertIn("move [dependencies.rex] in config/bootstrap.toml to 1.0.2", text)
        # The Linux host has the pinned binary, but its server still runs the old one: install, then a restart.
        self.fake_rex("box", "1.0.1", "1.0.0")
        text = "\n".join(check.report(self.probed("tux", ("linux", "x86_64"), "box"), self.ref, [mac]))
        self.assertIn("WARNING machine tux: the Rex server runs 1.0.0, the pin is 1.0.1", text)
        self.assertIn("deps install --yes --dependencies rex", text)
        self.assertIn("systemctl --user restart rex.service (ends that server's sessions; the user's call)", text)
        self.assertNotIn("rex 1.0.1 (pin", text)  # the binary is at the pin
        # A binary off the pin is the generic pin line; no server running says nothing more.
        self.fake_rex("box", "1.0.0", None)
        text = "\n".join(check.report(self.probed("tux", ("linux", "x86_64"), "box"), self.ref, [mac]))
        self.assertIn("rex 1.0.0 (pin 1.0.1)", text)
        self.assertNotIn("Rex server runs", text)
        calls = (self.home("box") / "rex-calls.log").read_text().splitlines()
        self.assertTrue(calls and all(call == "version" or call.startswith("--autostart=false ") for call in calls), calls)
        # No rex at all (a Linux machine before the pin): silent.
        (self.home("box") / ".local/bin/rex").unlink()
        self.ref.manifest["dependencies"].pop("rex")
        tux = self.probed("tux", ("linux", "x86_64"), "box")
        self.assertEqual(tux.seen["rex"], {"cli": None, "server": None, "cli_api": None, "api": None,
                                           "server_error": None})
        self.assertTrue(check.report(tux, self.ref, [tux])[0].startswith("machine tux: matches"))

    def test_a_rex_host_is_judged_by_its_rex_server(self) -> None:
        self.fake_rex("local", "1.0.1", "1.0.1")
        here = self.probed("here", ("linux", "x86_64"))

        def host_lines(**rex: object) -> str:
            self.fake_rex("box", "1.0.1", **rex) if rex else (self.home("box") / ".local/bin/rex").unlink()
            box = self.probed("box2 (Rex host)", ("linux", "x86_64"), "box")
            box.rex_host = True
            return "\n".join(check.report(box, self.ref, [here, box]))

        text = host_lines(server="1.0.1")
        self.assertTrue(text.startswith("machine box2 (Rex host): matches"), text)
        self.assertIn(", Rex server 1.0.1, API 31", text)
        text = host_lines(server=None)
        self.assertIn("WARNING machine box2 (Rex host): its Rex server does not answer rex server status "
                      "(Error: no Rex server (exit 4)): Rex lanes cannot run there. Remedy there: "
                      "systemctl --user start rex.service (docs/linux-bootstrap-runbook.md#rex-server-linux-only)",
                      text)
        text = host_lines(server="1.0.1", api=32)
        self.assertIn("its Rex server speaks API revision 32, this machine's rex 1.0.1 speaks 0 to 31: Rex lanes "
                      "from here cannot drive it", text)
        text = host_lines()
        self.assertIn("WARNING machine box2 (Rex host): no rex there: Rex lanes cannot run there. Remedy there, "
                      "in its Loomatic checkout at origin/main: python3 scripts/bootstrap.py deps install --yes "
                      "--dependencies rex", text)
        # A Herdr machine is not judged by a Rex server it does not use.
        box = self.probed("faraway", ("linux", "x86_64"), "box")
        self.assertTrue(check.report(box, self.ref, [here, box])[0].startswith("machine faraway: matches"))

    def saved_by_both(self, herdr: str) -> None:
        """The same SSH target saved by Rex (box2) and by Herdr (faraway), Herdr's status being herdr."""
        self.machines([("a", "faraway", "box", True)], [("a", herdr)])
        executable(self.base / "bin/rex", """#!/bin/sh
case "$*" in
  "hosts --json --autostart=false --timeout=10s")
    printf '{"home": {"label": ""}, "hosts": [{"host": {"label": "box2", "endpoints": ["ssh://me@box"]}}]}\\n' ;;
  *) exit 127 ;;
esac
""")
        self.fake_rex("local", "1.0.1", "1.0.1")

    def test_a_rex_host_with_herdr_down_is_still_probed_and_herdr_is_a_note(self) -> None:
        os.environ["MUX_BACKEND"] = "rex"  # Rex is this machine's backend: box2 is judged by its Rex server
        self.saved_by_both("unreachable")
        self.fake_rex("box", "1.0.1", "1.0.1")
        lines = [line for line in self.lines() if "box2" in line or "faraway" in line]
        self.assertEqual(len(lines), 2, lines)
        self.assertTrue(lines[0].startswith("machine box2: matches origin/main"), lines)
        self.assertEqual(lines[1], "machine box2: note: Herdr unreachable: only Herdr lanes need it, "
                                   "Rex lanes use its Rex server")
        self.assertNotIn("lanes cannot run there", "\n".join(self.lines()))

    def test_the_mirror_on_herdr_rex_problems_are_notes(self) -> None:
        # Herdr is this machine's backend: the same machine is Herdr's faraway, and its Rex checks are only notes.
        self.saved_by_both("reachable")
        self.fake_rex("box", "1.0.1", None)  # its Rex server is down
        lines = [line for line in self.lines() if "box2" in line or "faraway" in line]
        self.assertEqual(len(lines), 2, lines)
        self.assertTrue(lines[0].startswith("machine faraway: matches origin/main"), lines)
        self.assertTrue(lines[1].startswith("machine faraway: note: Rex: its Rex server does not answer rex server "
                                            "status"), lines)
        self.assertTrue(lines[1].endswith("(only Rex lanes need it, Herdr lanes use its Herdr)"), lines)
        # Its Herdr down is the warning there, as Rex's would be on Rex, yet it is still probed (Rex saved it too).
        self.saved_by_both("unreachable")
        lines = self.lines()
        self.assertIn("WARNING machine faraway: unreachable; Herdr lanes cannot run there (Rex saved it too: probed, "
                      "its Rex checks are notes)", lines)
        self.assertTrue(any(line.startswith("machine faraway: matches origin/main") for line in lines), lines)

    def test_with_no_backend_chosen_a_machine_saved_by_both_is_judged_by_both(self) -> None:
        # No choice here (no MUX_BACKEND, session or config.toml; there is no built-in backend): neither backend's
        # state is a note. Its Rex server down and its Herdr unreachable are both warnings, and it is still probed.
        del os.environ["MUX_BACKEND"]
        self.saved_by_both("unreachable")
        self.fake_rex("box", "1.0.1", None)
        lines = [line for line in self.lines() if "box2" in line or "faraway" in line]
        self.assertIn("WARNING machine box2 (Rex host): unreachable; Herdr lanes cannot run there (Rex saved it too: "
                      "probed, its Rex checks count)", lines)
        self.assertTrue(any(line.startswith("WARNING machine box2 (Rex host): its Rex server does not answer")
                            for line in lines), lines)
        self.assertFalse(any(": note: " in line for line in lines), lines)

    def test_a_machine_with_mux_but_no_backend_choice_gets_a_note(self) -> None:
        executable(self.home("box") / ".local/bin/mux", "#!/bin/sh\nexit 0\n")
        lines = [line for line in self.lines() if "faraway" in line]
        self.assertTrue(lines[0].startswith("machine faraway: matches origin/main"), lines)
        self.assertEqual(lines[1:], ["machine faraway: note: no mux backend chosen (~/.config/mux/config.toml sets no "
                                     "backend): there is no built-in one, so outside a Rex or Herdr session lane "
                                     "start, mux-job run, mux-service start and mux-layout stop there (exit 2). "
                                     "Remedy there: mux backend set rex|herdr (or bootstrap.py install --mux-backend "
                                     "rex|herdr)"])
        config = self.home("box") / ".config/mux/config.toml"
        config.parent.mkdir(parents=True)
        config.write_text("backend = \n")
        self.assertIn("(~/.config/mux/config.toml cannot be read)", "\n".join(self.lines()))
        for backend in ("rex", "herdr"):
            config.write_text(f'# chosen\nbackend = "{backend}"\n')
            self.assertEqual([line for line in self.lines() if "faraway" in line and "note" in line], [])
        # Without the mux commands there, no choice is expected.
        (self.home("box") / ".local/bin/mux").unlink()
        config.unlink()
        self.assertEqual([line for line in self.lines() if "faraway" in line and "note" in line], [])

    def test_pinned_tools_are_compared_only_within_a_platform_and_arch(self) -> None:
        box = self.home("box")
        (box / ".local/bin/kubectl").unlink()
        here = self.probed("here", ("linux", "x86_64"))
        mac = self.probed("mac", ("darwin", "arm64"), "box")
        self.assertNotIn("pinned tools differ", "\n".join(check.report(mac, self.ref, [here, mac])))
        other = self.probed("mac2", ("darwin", "arm64"))  # has kubectl, mac does not
        text = "\n".join(check.report(other, self.ref, [here, mac, other]))
        self.assertIn("pinned tools differ from mac (also darwin-arm64): extra kubectl", text)
        tux = self.probed("tux", ("linux", "amd64"), "box")
        self.assertIn("pinned tools differ from here (also linux-x64): absent kubectl",
                      "\n".join(check.report(tux, self.ref, [here, mac, other, tux])))


    def synced_claude(self, name: str, local: dict | None = None) -> tuple[Path, dict]:
        """Write a machine's ~/.claude/settings.json as a Claude sync leaves it from `local`."""
        settings = self.home(name) / ".claude/settings.json"
        settings.write_text(json.dumps(local or {}))
        with patch.dict(os.environ, {"CLAUDE_CONFIG_DIR": ""}):
            write = next(item for item in claude_config.plan(ROOT, self.home(name)) if item.path == settings)
        settings.write_bytes(write.content)
        return settings, json.loads(write.content)

    def faraway(self) -> str:
        return "\n".join(line for line in self.lines() if line.split(":")[0].endswith(" faraway"))

    def test_managed_claude_settings_ignore_local_additions(self) -> None:
        retired = claude_config.RetiredSettings(keys=((("env", "OLD_FLAG"), ("1",)),), allow=frozenset({"Bash(old *)"}))
        self.ref.claude = claude_config.managed_projection(CLAUDE_BASELINE, retired)
        rex = {"hooks": [{"type": "command", "command": "rex-session-start"}]}
        local = {"hooks": {"SessionStart": [rex], "PreToolUse": [{"matcher": "Edit", **rex}]}, "theme": "dark",
                 "permissions": {"allow": ["Bash(ls *)"], "deny": ["Read(secret)"]}, "enabledPlugins": {"p@m": True},
                 "env": {"LOCAL_ONLY": "yes", "OLD_FLAG": "mine"}}  # OLD_FLAG holds no formerly managed value
        self.synced_claude("local", local)
        self.synced_claude("box", local)
        lines = self.lines()
        self.assertEqual(len(lines), 2, lines)
        for line in lines:
            self.assertIn("installed commit and files, managed Claude settings, names", line)

    def test_managed_claude_drift_is_named_with_its_remedy(self) -> None:
        retired = claude_config.RetiredSettings(keys=((("env", "OLD_FLAG"), ("1",)),), allow=frozenset({"Bash(old *)"}))
        self.ref.claude = claude_config.managed_projection(CLAUDE_BASELINE, retired)
        self.synced_claude("local")
        settings, data = self.synced_claude("box")
        data["model"] = "sonnet"
        data["permissions"]["deny"].remove("Agent")
        data["hooks"]["PreToolUse"][0]["hooks"].insert(0, {"type": "command", "command": "local-first"})
        data["env"]["OLD_FLAG"] = "1"
        data["permissions"]["allow"].append("Bash(old *)")
        settings.write_text(json.dumps(data))
        lines = [line for line in self.lines() if line.split(":")[0].endswith(" faraway")]
        remedy = (". Remedy there, in its Loomatic checkout at origin/main: python3 scripts/bootstrap.py install --yes "
                  "--skip-dependency-install --components claude")
        self.assertEqual(lines, [
            "WARNING machine faraway: managed settings in ~/.claude/settings.json differ from origin/main: model "
            "differs, permissions.deny missing Agent" + remedy,
            "WARNING machine faraway: managed hooks in ~/.claude/settings.json differ from origin/main: PreToolUse "
            "lane guard group changed" + remedy,
            "WARNING machine faraway: retired settings still in ~/.claude/settings.json: env.OLD_FLAG, "
            "permissions.allow Bash(old *)" + remedy])
        settings.unlink()
        self.assertIn("WARNING machine faraway: ~/.claude/settings.json missing" + remedy, self.faraway())
        # Where the claude component is not expected, its settings are not compared.
        self.ref.manifest = json.loads(json.dumps(MANIFEST))
        self.ref.manifest["defaults"]["components"]["default"].remove("claude")
        self.assertIn("machine faraway: matches origin/main", self.faraway())
        self.assertNotIn("managed Claude settings", self.faraway())

    def test_managed_claude_settings_never_disclose_a_value(self) -> None:
        self.ref.claude = claude_config.managed_projection(CLAUDE_BASELINE)
        self.synced_claude("local")
        settings, data = self.synced_claude("box")
        data["apiKeyHelper"] = f"printf {FAKE_SECRET}"
        data["env"].update(ANTHROPIC_API_KEY=FAKE_SECRET, LOCAL_TOKEN=FAKE_SECRET)
        data["model"] = FAKE_SECRET
        settings.write_text(json.dumps(data))
        seen = check.probe(check.Machine("faraway", "me@box"), self.ref).seen  # over the fake SSH
        self.assertEqual(seen["claude_settings"]["leaves"], {"env.ANTHROPIC_API_KEY": "differs", "model": "differs"})
        self.assertNotIn(FAKE_SECRET, json.dumps(seen))
        text = self.faraway()
        self.assertNotIn(FAKE_SECRET, text)
        # A sync refuses the file while apiKeyHelper is set: a note, not a warning.
        self.assertNotIn("WARNING", text)
        self.assertIn("machine faraway: note: a Claude sync refuses ~/.claude/settings.json (apiKeyHelper is set); "
                      "it leaves as they are: managed settings in ~/.claude/settings.json differ from origin/main: "
                      "env.ANTHROPIC_API_KEY differs, model differs. Remedy there: resolve that by hand", text)
        self.assertIn("machine faraway: matches origin/main", text)
        self.assertNotIn("managed Claude settings", text)
        settings.write_text('{"env": {"ANTHROPIC_API_KEY": "' + FAKE_SECRET + '"}')  # truncated JSON
        text = self.faraway()
        self.assertNotIn(FAKE_SECRET, text)
        self.assertIn("note: ~/.claude/settings.json is not valid JSON, so a sync refuses it", text)

    def test_ssh_refused_or_no_machines_never_fail(self) -> None:
        os.environ["FAKE_SSH_DOWN"] = "1"
        self.assertIn("WARNING machine faraway: reachable in Herdr but not over SSH (BatchMode) for the report", self.lines())
        (self.base / "machines.json").write_text("[]")
        self.assertEqual(len(self.lines()), 1)
        self.assertEqual(len(check.machine_lines(self.ref, remote=False)), 1)

    def test_installed_launcher_shebang_matches_only_probed_home_spelled_and_resolved(self) -> None:
        """Issue #119: check_machines.py's launcher shebang normalization matches only the probed home's
        HOOK_PYTHON link path (as spelled and as resolved), never an arbitrary `/\\S*` prefix."""
        from harness_config import HOOK_PYTHON

        launcher_rel = ".local/bin/sample-launcher"
        launcher_body = b"import sys\nprint('ok')\n"
        launcher_src = b"#!/usr/bin/env python3\n" + launcher_body
        expected_digest = hashlib.sha256(launcher_src).hexdigest()
        self.ref.files.append(expected(launcher_rel, launcher_src, "herdr"))

        # Include regex metacharacters (`.` and `+`) in both real and symlinked home names to pin literal matching.
        real_home = self.home("real.v1+box")
        alias_home = self.base / "home-alias.v1+box"
        alias_home.symlink_to(real_home)
        launcher = real_home / launcher_rel
        launcher.parent.mkdir(parents=True, exist_ok=True)

        def probe_remote() -> tuple[dict[str, object], list[str]]:
            machine = check.probe(check.Machine("faraway", "me@alias.v1+box"), self.ref)
            self.assertIsNone(machine.error, machine.error)
            assert machine.seen is not None
            return machine.seen, check.report(machine, self.ref, [machine])

        def probe_local() -> tuple[dict[str, object], list[str]]:
            previous = os.environ.get("HOME")
            os.environ["HOME"] = str(alias_home)
            try:
                machine = check.probe(check.Machine("local"), self.ref)
            finally:
                if previous is None:
                    os.environ.pop("HOME", None)
                else:
                    os.environ["HOME"] = previous
            self.assertIsNone(machine.error, machine.error)
            assert machine.seen is not None
            return machine.seen, check.report(machine, self.ref, [machine])

        # Accepted: probed home as spelled, probed home resolved, and source env shebang.
        for label, content in (
            ("spelled-home", f"#!{alias_home}/{HOOK_PYTHON}\n".encode() + launcher_body),
            ("resolved-home", f"#!{real_home}/{HOOK_PYTHON}\n".encode() + launcher_body),
            ("env-shebang", launcher_src),
        ):
            with self.subTest(accepted=label):
                launcher.write_bytes(content)
                for mode, fn in (("remote", probe_remote), ("local", probe_local)):
                    seen, lines = fn()
                    self.assertEqual(
                        seen["digests"][launcher_rel],
                        expected_digest,
                        f"{mode} probe should normalize {label} launcher shebang to match source digest",
                    )
                    self.assertFalse(
                        any("files differ" in line for line in lines),
                        f"{mode} probe unexpectedly reported drift for {label}: {lines}",
                    )

        # Rejected: any other prefix ending in `/.local/lib/loomatic/python3` must report file drift.
        for label, content in (
            ("unrelated-prefix", f"#!/tmp/other-home/{HOOK_PYTHON}\n".encode() + launcher_body),
            ("sibling-home", f"#!{self.base}/home-other/{HOOK_PYTHON}\n".encode() + launcher_body),
            ("extended-home-prefix", f"#!{alias_home}-extra/{HOOK_PYTHON}\n".encode() + launcher_body),
            ("nested-under-home", f"#!{alias_home}/nested/{HOOK_PYTHON}\n".encode() + launcher_body),
            ("regex-dot-spoof", f"#!{str(alias_home).replace('.v1+', 'Xv1+')}/{HOOK_PYTHON}\n".encode() + launcher_body),
            ("root-prefix", f"#!/{HOOK_PYTHON}\n".encode() + launcher_body),
        ):
            with self.subTest(rejected=label):
                launcher.write_bytes(content)
                raw_digest = hashlib.sha256(content).hexdigest()
                for mode, fn in (("remote", probe_remote), ("local", probe_local)):
                    seen, lines = fn()
                    self.assertNotEqual(
                        seen["digests"][launcher_rel],
                        expected_digest,
                        f"{mode} probe must not accept foreign launcher prefix ({label})",
                    )
                    self.assertEqual(
                        seen["digests"][launcher_rel],
                        raw_digest,
                        f"{mode} probe must leave non-matching launcher bytes unmodified ({label})",
                    )
                    self.assertTrue(
                        any(f"files differ: ~/{launcher_rel}" in line for line in lines),
                        f"{mode} probe must report drift for foreign launcher prefix ({label}): {lines}",
                    )


class PinnedInventoryTests(unittest.TestCase):
    """The expected files and their digests come from one reference tree, never from the running worktree."""

    MANIFEST = """
[defaults.components]
default = ["core", "codex"]
[components.core]
kind = "sync"
sync_roots = [
  { source = "core/rc", target = "~/.corerc", type = "file" },
  { source = "core/lib", target = "~/.local/lib/core", type = "dir", delete = true, exclude = ["skip/***"] },
  { source = "core/mac.conf", target = "~/Library/core.conf", type = "file", platform = "darwin" },
  { source = "core/linux.conf", target = "~/.config/core.conf", type = "file", platforms = ["linux"] },
  { source = "core/link", target = "~/.corelink", type = "file" },
  { source = "core/branch-only", target = "~/.local/bin/branch-only", type = "file" },
  { source = "core/rc", target = "$ELSEWHERE/rc", type = "file" },
]
[components.codex]
kind = "sync_codex"
[components.extra]
kind = "sync"
sync_roots = [{ source = "extra/tool", target = "~/.local/bin/extra", type = "file" }]
"""

    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.repo = Path(self.tmp.name).resolve()
        self.git("init", "-q", "-b", "main")
        for key, value in (("user.name", "t"), ("user.email", "t@example.invalid"), ("commit.gpgsign", "false")):
            self.git("config", key, value)
        self.write({"config/bootstrap.toml": self.MANIFEST, "core/rc": "rc 1\n", "core/lib/a.py": "a\n",
                    "core/lib/skip/x.py": "skipped\n", "core/lib/__pycache__/a.cpython-314.pyc": "cache\n",
                    "core/mac.conf": "mac\n", "core/linux.conf": "linux\n", "extra/tool": "extra\n",
                    "codex/.codex/AGENTS.md": "# agents\n",
                    "zsh/.config/zsh/secrets.zsh.example": 'export A="x"\nexport T="${T:-0}"\n',
                    "claude/.claude/settings.json": '{"model": "one", "permissions": {"deny": ["Agent"]}}'})
        (self.repo / "core/link").symlink_to("rc")  # not a regular file: not compared
        self.git("add", "-A", "-f")
        self.git("commit", "-q", "-m", "one")
        self.first = self.git("rev-parse", "HEAD")
        self.write({"core/rc": "rc 2\n", "core/lib/b.py": "b\n", "claude/.claude/settings.json": '{"model": "two"}',
                    "claude/retired-settings.toml": 'keys = [{path = ["old"], values = [1]}]\nallow = []\ndeny = []\n'})
        self.git("add", "-A", "-f")
        self.git("commit", "-q", "-m", "two")
        self.second = self.git("rev-parse", "HEAD")
        # The worktree drifts from both: the inventory never reads it.
        self.write({"core/lib/c.py": "worktree only\n", "core/rc": "worktree\n", "claude/.claude/settings.json": "{"})

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def git(self, *args: str) -> str:
        return subprocess.run(["git", "-C", str(self.repo), *args], capture_output=True, text=True, check=True).stdout.strip()

    def write(self, files: dict[str, str]) -> None:
        for path, text in files.items():
            (self.repo / path).parent.mkdir(parents=True, exist_ok=True)
            (self.repo / path).write_text(text)

    def test_inventory_and_digests_come_from_the_reference(self) -> None:
        sha = lambda text: hashlib.sha256(text.encode()).hexdigest()
        first, second = check.reference(self.first, self.repo), check.reference(self.second, self.repo)
        linux, mac = check.Host("linux", "x64"), check.Host("darwin", "arm64")
        files = {path: item.digest for path, item in first.expected(linux, first.components_for(linux, {})).items()}
        self.assertEqual(files, {".corerc": sha("rc 1\n"), ".local/lib/core/a.py": sha("a\n"),
                                 ".config/core.conf": sha("linux\n"), ".codex/AGENTS.md": sha("# agents\n")})
        later = second.expected(linux, second.components_for(linux, {}))
        self.assertEqual(later[".corerc"].digest, sha("rc 2\n"))
        self.assertIn(".local/lib/core/b.py", later)  # only at the second ref: expected there, missing until synced
        self.assertNotIn(".local/lib/core/c.py", later)  # only in the worktree: never
        self.assertEqual(set(first.expected(mac, first.components_for(mac, {}))) - set(files),
                         {"Library/core.conf"})
        self.assertNotIn(".config/core.conf", first.expected(mac, first.components_for(mac, {})))
        # Opt-in: only with the install record listing it; unknown names in a record are ignored.
        self.assertNotIn("extra", first.components_for(linux, {}))
        self.assertEqual(first.components_for(linux, {"components": ["extra", "gone"]}), {"core", "codex", "extra"})
        self.assertIn(".local/bin/extra", first.expected(linux, first.components_for(linux, {"components": ["extra"]})))
        self.assertEqual((first.secrets, first.optional), (["A"], ["T"]))

    def test_the_claude_projection_comes_from_the_reference(self) -> None:
        first, second = check.reference(self.first, self.repo), check.reference(self.second, self.repo)
        self.assertEqual((first.claude["leaves"], first.claude["rules"]), ([[["model"], "one"]], {"allow": [], "deny": ["Agent"]}))
        self.assertEqual((first.claude["retired_keys"], first.claude_error), ([], None))
        self.assertEqual((second.claude["leaves"], second.claude["retired_keys"]), ([[["model"], "two"]], [[["old"], [1]]]))
        self.write({"claude/retired-settings.toml": 'keys = [{path = ["model"], values = ["one"]}]\nallow = []\ndeny = []\n'})
        self.git("add", "claude/retired-settings.toml")
        self.git("commit", "-q", "-m", "clash")
        clash = check.reference(self.git("rev-parse", "HEAD"), self.repo)
        self.assertIsNone(clash.claude)
        self.assertIn("both managed and retired", clash.claude_error)
        with patch.object(check, "probe", lambda machine, ref: machine):  # no machine is probed
            lines = check.machine_lines(clash, remote=False)
        self.assertIn("WARNING machines: managed Claude settings not compared", "\n".join(lines))

    def test_files_only_on_one_side_are_named(self) -> None:
        first = check.reference(self.first, self.repo)
        self.assertEqual(check.branch_only(first, self.second), [".local/lib/core/b.py"])
        self.assertEqual(check.branch_only(check.reference(self.second, self.repo), self.first), [])
        self.assertEqual(check.branch_only(first, self.first), [])
        self.write({"core/branch-only": "new\n"})  # named by the manifest, only on a later branch commit
        self.git("add", "core/branch-only")
        self.git("commit", "-q", "-m", "three")
        second = check.reference(self.second, self.repo)
        self.assertNotIn(".local/bin/branch-only", {item.path for item in second.files})
        self.assertEqual(check.branch_only(second), [".local/bin/branch-only"])
        self.assertIn("machines: not compared until on " + self.second + " (only on this checkout's HEAD): "
                      "~/.local/bin/branch-only", check.machine_lines(second, remote=False))


class MissingZshMachineReportTests(unittest.TestCase):
    """Issue #2: SSH works but zsh is missing -> clear WARNING naming machine and fix; SSH failure stays unreachable."""

    FIX = "install zsh there; on umbrelOS after every OS update: sudo apt-get install -y zsh"
    FAKE_SHELL_SSH = r'''#!/bin/sh
[ "$1" = -G ] && { printf 'user me\nidentityagent none\n'; exit 0; }
for last; do :; done
target=""
while [ $# -gt 1 ]; do
  case "$1" in
    -o) shift 2 ;;
    *) target="$1"; shift ;;
  esac
done
printf '%s\t%s\n' "$target" "$last" >> "$FAKE_SSH_LOG"
if [ -n "$FAKE_SSH_DOWN" ]; then
  echo "ssh: connect to host box port 22: Connection refused" >&2
  exit 255
fi
host=${target#me@}
case ",$FAKE_NO_ZSH_HOSTS," in
  *",$host,"*) PATH="$FAKE_NO_ZSH_PATH" HOME="$FAKE_DIR/home-$host" exec sh -c "$last" ;;
esac
if [ "$FAKE_BROKEN_PROBE_HOST" = "$host" ]; then
  PATH="$FAKE_BROKEN_PROBE_PATH" HOME="$FAKE_DIR/home-$host" exec sh -c "$last"
fi
PATH="$FAKE_WITH_ZSH_PATH" HOME="$FAKE_DIR/home-$host" exec sh -c "$last"
'''

    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.base = Path(self.tmp.name).resolve()
        self.ssh_log = self.base / "ssh.log"
        bin_dir = self.base / "bin"
        executable(bin_dir / "herdr", FAKE_HERDR)
        executable(bin_dir / "ssh", self.FAKE_SHELL_SSH)
        executable(bin_dir / "rex", """#!/bin/sh
case "$*" in
  "hosts --json --autostart=false --timeout=10s") cat "$FAKE_DIR/rex-hosts.json" ;;
  *) exit 127 ;;
esac
""")
        self.commit = subprocess.run(["git", "-C", str(ROOT), "rev-parse", "HEAD"], capture_output=True, text=True).stdout.strip()
        self.ref = check.Reference("origin/main", self.commit, MANIFEST,
                                   [expected(path, data, COMPONENT[path]) for path, data in FILES.items()],
                                   ["ALPHA_TOKEN", "BETA_URI"], ["TOGGLE"], "github.com/o/r")
        pinned = {pin.get("command", name) for host in (check.Host("darwin", "arm64"), check.Host("linux", "x64"))
                  for name, pin in self.ref.pins_for(host).items()}
        no_zsh_system = self.base / "no-zsh-system"
        no_zsh_system.mkdir()
        for raw in SYSTEM_DIRS:
            directory = Path(raw)
            for entry in directory.iterdir() if directory.is_dir() else ():
                if entry.name != "zsh" and entry.name not in pinned and not entry.name.startswith("python") \
                        and not os.path.lexists(no_zsh_system / entry.name):
                    (no_zsh_system / entry.name).symlink_to(entry)
        with_zsh_bin = self.base / "with-zsh-bin"
        executable(with_zsh_bin / "zsh", '#!/bin/sh\n[ "$1" = "-lc" ] && exec sh -c "$2"\nexit 2\n')
        broken_bin = self.base / "broken-bin"
        executable(broken_bin / "python3", '#!/bin/sh\necho "probe crashed" >&2\nexit 1\n')
        self.no_zsh_path = os.pathsep.join([str(python_dir()), str(no_zsh_system)])
        self.with_zsh_path = os.pathsep.join([str(with_zsh_bin), self.no_zsh_path])
        self.broken_probe_path = os.pathsep.join([str(broken_bin), self.with_zsh_path])
        sshd = self.base / "sshd-box"
        (sshd / "sshd_config.d").mkdir(parents=True)
        (sshd / "sshd_config").write_text("Include sshd_config.d/*.conf\n")
        (sshd / "sshd_config.d/50-clientalive.conf").write_text("ClientAliveInterval 60\n")
        self.keys = ("PATH", "HOME", "FAKE_DIR", "FAKE_SSH_DOWN", "FAKE_SSH_LOG", "FAKE_NO_ZSH_HOSTS",
                     "FAKE_NO_ZSH_PATH", "FAKE_WITH_ZSH_PATH", "FAKE_BROKEN_PROBE_HOST", "FAKE_BROKEN_PROBE_PATH",
                     "XDG_STATE_HOME", "PI_ENGRAM_HOME", "MACHINE_REPORT_SSHD_CONFIG_ROOT",
                     "MACHINE_REPORT_TEST_PLATFORM", "MUX_BACKEND", "REX_BLOCK", "HERDR_ENV", "XDG_CONFIG_HOME")
        self.old = {key: os.environ.get(key) for key in self.keys}
        for key in ("PI_ENGRAM_HOME", "REX_BLOCK", "HERDR_ENV", "XDG_CONFIG_HOME", "FAKE_SSH_DOWN",
                    "FAKE_NO_ZSH_HOSTS", "FAKE_BROKEN_PROBE_HOST"):
            os.environ.pop(key, None)
        os.environ.update(
            PATH=os.pathsep.join([str(bin_dir), str(python_dir()), str(no_zsh_system)]),
            FAKE_DIR=str(self.base),
            FAKE_SSH_LOG=str(self.ssh_log),
            FAKE_NO_ZSH_PATH=self.no_zsh_path,
            FAKE_WITH_ZSH_PATH=self.with_zsh_path,
            FAKE_BROKEN_PROBE_PATH=self.broken_probe_path,
            HOME=str(self.home("local")),
            XDG_STATE_HOME=str(self.base / "state"),
            MACHINE_REPORT_SSHD_CONFIG_ROOT=str(sshd),
            MUX_BACKEND="herdr",
        )
        self.home("box")
        self.home("umbrel")
        (self.base / "machines.json").write_text(json.dumps(
            [{"id": "a", "label": "faraway", "target": "me@box", "enabled": True}]))
        (self.base / "status.json").write_text(json.dumps([{"id": "a", "status": "reachable", "error": None}]))
        (self.base / "rex-hosts.json").write_text(json.dumps({"home": {"label": ""}, "hosts": []}))

    def tearDown(self) -> None:
        for key, value in self.old.items():
            if value is None:
                os.environ.pop(key, None)
            else:
                os.environ[key] = value
        self.tmp.cleanup()

    def home(self, name: str) -> Path:
        home = self.base / ("home-local" if name == "local" else f"home-{name}")
        if home.exists():
            return home
        node = home / f".nvm/versions/node/v{NODE_PIN}/bin/node"
        executable(node, f"#!/bin/sh\n[ \"$1\" = --version ] && echo v{NODE_PIN} || echo 1.8.0\n")
        executable(home / ".local/bin/pi", f'#!/usr/bin/env bash\n# Managed Pi CLI shim by loomatic bootstrap.\nexec {node} /x/cli.js "$@"\n')
        executable(home / ".local/bin/herdr", "#!/bin/sh\necho herdr 0.9.5\n")
        executable(home / ".local/bin/lane-heavy", "#!/bin/sh\necho '{\"max\": 4, \"lane_budget\": 9}'\n")
        executable(home / ".local/bin/kubectl", "#!/bin/sh\n[ \"$1\" = version ] && echo 'Client Version: v1.37.3' || printf 'aks-dev\\naks-prod\\n'\n")
        (home / ".kube").mkdir(parents=True)
        (home / ".kube/config").write_text("apiVersion: v1\n")
        for path, data in FILES.items():
            (home / path).parent.mkdir(parents=True, exist_ok=True)
            (home / path).write_bytes(data)
        state = home / ".local/state/loomatic"
        state.mkdir(parents=True)
        (state / "installed.json").write_text(json.dumps({"format": 1, "commit": self.commit, "components": [], "dependencies": []}))
        (home / ".config/zsh").mkdir(parents=True)
        (home / ".config/zsh/secrets.zsh").write_text('export ALPHA_TOKEN="value-never-read-out"\nexport BETA_URI="x"\n')
        for harness in check.SIGNING:
            (home / f".ssh/id_ed25519_{harness}_github.pub").parent.mkdir(parents=True, exist_ok=True)
            (home / f".ssh/id_ed25519_{harness}_github.pub").write_text("ssh-ed25519 AAAA\n")
        (home / ".ssh/id_ed25519_herdr_auth").write_text("key\n")
        (home / ".config/git").mkdir(parents=True)
        (home / ".config/git/allowed_signers").write_text("me ssh-ed25519 AAAA\n")
        for login in (".claude/.credentials.json", ".codex/auth.json", ".pi/agent/auth.json", ".config/gh/hosts.yml"):
            (home / login).parent.mkdir(parents=True, exist_ok=True)
            (home / login).write_text("{}\n")
        return home

    def ssh_calls(self, target: str) -> list[str]:
        if not self.ssh_log.exists():
            return []
        return [cmd for line in self.ssh_log.read_text().splitlines()
                for seen_target, _, cmd in [line.partition("\t")] if seen_target == target]

    def test_zsh_present_reports_normally_without_extra_probe(self) -> None:
        lines = check.machine_lines(self.ref)
        faraway = [line for line in lines if line.startswith("machine faraway: ")]
        self.assertEqual(len(faraway), 1, lines)
        self.assertTrue(faraway[0].startswith("machine faraway: matches origin/main"), faraway[0])
        self.assertEqual(len(self.ssh_calls("me@box")), 1, self.ssh_calls("me@box"))

    def test_ssh_unreachable_keeps_not_reachable_wording(self) -> None:
        os.environ["FAKE_SSH_DOWN"] = "1"
        herdr_lines = check.machine_lines(self.ref)
        self.assertIn("WARNING machine faraway: reachable in Herdr but not over SSH (BatchMode) for the report",
                      herdr_lines)
        self.assertNotIn("zsh is not installed", "\n".join(herdr_lines))
        # Rex-only host keeps the plain "not reachable over SSH (BatchMode)" wording.
        os.environ["MUX_BACKEND"] = "rex"
        (self.base / "machines.json").write_text("[]")
        (self.base / "rex-hosts.json").write_text(json.dumps({
            "home": {"label": ""}, "hosts": [{"host": {"label": "umbrel", "endpoints": ["ssh://me@umbrel"]}}]}))
        rex_lines = check.machine_lines(self.ref)
        self.assertIn("WARNING machine umbrel: not reachable over SSH (BatchMode) for the report", rex_lines)
        self.assertNotIn("zsh is not installed", "\n".join(rex_lines))

    def test_ssh_ok_but_zsh_missing_warns_with_fix_for_herdr_machine(self) -> None:
        os.environ["FAKE_NO_ZSH_HOSTS"] = "box"
        herdr_lines = [line for line in check.machine_lines(self.ref) if "faraway" in line]
        self.assertEqual(len(herdr_lines), 1, herdr_lines)
        self.assertTrue(herdr_lines[0].startswith("WARNING machine faraway:"), herdr_lines[0])
        self.assertIn("zsh is not installed", herdr_lines[0])
        self.assertIn(self.FIX, herdr_lines[0])
        self.assertNotIn("not over SSH (BatchMode)", herdr_lines[0])
        self.assertNotIn("not reachable over SSH", herdr_lines[0])
        box_calls = self.ssh_calls("me@box")
        self.assertGreaterEqual(len(box_calls), 2, box_calls)
        self.assertFalse(box_calls[-1].startswith("zsh "), box_calls)

    def test_ssh_ok_but_zsh_missing_warns_with_fix_for_rex_host(self) -> None:
        # Rex host (like umbrelOS after an OS update) whose SSH works but zsh is not installed.
        os.environ["MUX_BACKEND"] = "rex"
        os.environ["FAKE_NO_ZSH_HOSTS"] = "umbrel"
        (self.base / "machines.json").write_text("[]")
        (self.base / "rex-hosts.json").write_text(json.dumps({
            "home": {"label": ""}, "hosts": [{"host": {"label": "umbrel", "endpoints": ["ssh://me@umbrel"]}}]}))
        rex_lines = [line for line in check.machine_lines(self.ref) if "umbrel" in line]
        self.assertEqual(len(rex_lines), 1, rex_lines)
        self.assertTrue(rex_lines[0].startswith("WARNING machine umbrel:"), rex_lines[0])
        self.assertIn("zsh is not installed", rex_lines[0])
        self.assertIn(self.FIX, rex_lines[0])
        self.assertNotIn("not over SSH (BatchMode)", rex_lines[0])
        self.assertNotIn("not reachable over SSH", rex_lines[0])
        umbrel_calls = self.ssh_calls("me@umbrel")
        self.assertGreaterEqual(len(umbrel_calls), 2, umbrel_calls)
        self.assertFalse(umbrel_calls[-1].startswith("zsh "), umbrel_calls)

    def test_zsh_present_but_probe_fails_does_not_claim_zsh_missing(self) -> None:
        os.environ["FAKE_BROKEN_PROBE_HOST"] = "box"
        lines = [line for line in check.machine_lines(self.ref) if "faraway" in line]
        self.assertEqual(len(lines), 1, lines)
        self.assertIn("not over SSH (BatchMode)", lines[0])
        self.assertNotIn("zsh is not installed", lines[0])


class PinnedSelectionMachineReportTests(unittest.TestCase):
    """Issue #53: check_machines judges a machine with a pinned selection against that selection only."""

    PIN_MANIFEST = {
        "defaults": {"components": {"default": ["herdr", "zsh", "git", "codex", "claude", "pi"]}},
        "components": {
            **{name: {"kind": "sync"} for name in ("herdr", "zsh", "git", "codex", "claude", "pi", "antigravity")},
            "nvim": {"kind": "sync", "installed_marker": "~/.local/state/loomatic/nvim.installed",
                     "former_default": True},
        },
        "dependencies": MANIFEST["dependencies"],
    }
    PIN_FILES = {
        ".local/bin/herdr-service": b"#!/bin/sh\n# lane\n",
        ".zshrc": b"# zshrc\n",
        ".gitconfig": b"[user]\n\tname = t\n",
        ".codex/AGENTS.md": b"# codex\n",
        ".claude/CLAUDE.md": b"# claude\n",
        ".config/nvim/init.lua": b"-- nvim\n",
    }
    PIN_COMPONENT = {
        ".local/bin/herdr-service": "herdr",
        ".zshrc": "zsh",
        ".gitconfig": "git",
        ".codex/AGENTS.md": "codex",
        ".claude/CLAUDE.md": "claude",
        ".config/nvim/init.lua": "nvim",
    }

    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory(prefix="pin-report-")
        self.addCleanup(self.tmp.cleanup)
        self.base = Path(self.tmp.name).resolve()
        bin_dir = self.base / "bin"
        executable(bin_dir / "herdr", FAKE_HERDR)
        executable(bin_dir / "ssh", FAKE_SSH)
        # Shadow macOS /usr/bin/security so Keychain never leaks a host Claude login into fake homes.
        executable(bin_dir / "security", "#!/bin/sh\nexit 44\n")
        self.commit = subprocess.run(
            ["git", "-C", str(ROOT), "rev-parse", "HEAD"], capture_output=True, text=True, check=True,
        ).stdout.strip()
        self.ref = check.Reference(
            "origin/main",
            self.commit,
            json.loads(json.dumps(self.PIN_MANIFEST)),
            [expected(path, data, self.PIN_COMPONENT[path]) for path, data in self.PIN_FILES.items()],
            ["ALPHA_TOKEN", "BETA_URI"],
            ["TOGGLE"],
            "github.com/o/r",
            claude=claude_config.managed_projection(CLAUDE_BASELINE),
        )
        self.old = {
            key: os.environ.get(key)
            for key in ("PATH", "HOME", "FAKE_DIR", "FAKE_SSH_DOWN", "XDG_STATE_HOME",
                        "PI_ENGRAM_HOME", "MACHINE_REPORT_SSHD_CONFIG_ROOT",
                        "MACHINE_REPORT_TEST_PLATFORM", "MUX_BACKEND", "REX_BLOCK",
                        "HERDR_ENV", "XDG_CONFIG_HOME", "CLAUDE_CONFIG_DIR")
        }
        self.addCleanup(self._restore_env)
        for name in ("PI_ENGRAM_HOME", "REX_BLOCK", "HERDR_ENV", "XDG_CONFIG_HOME", "FAKE_SSH_DOWN"):
            os.environ.pop(name, None)
        os.environ["MUX_BACKEND"] = "herdr"
        os.environ["CLAUDE_CONFIG_DIR"] = ""

        pinned = {
            pin.get("command", name)
            for host in (check.Host("darwin", "arm64"), check.Host("linux", "x64"))
            for name, pin in self.ref.pins_for(host).items()
        }
        system = self.base / "system-bin"
        system.mkdir()
        for directory in (Path("/usr/bin"), Path("/bin")):  # gate-python: copied without python, behind the gate's
            for entry in directory.iterdir() if directory.is_dir() else ():
                if entry.name not in pinned and not entry.name.startswith("python") \
                        and not os.path.lexists(system / entry.name):
                    (system / entry.name).symlink_to(entry)

        self.local_home = self._make_full_home("local")
        self.box_home = self.base / "home-box"
        self.box_home.mkdir()
        sshd = self.base / "sshd-box"
        (sshd / "sshd_config.d").mkdir(parents=True)
        (sshd / "sshd_config").write_text("Include sshd_config.d/*.conf\n")
        (sshd / "sshd_config.d/50-clientalive.conf").write_text("ClientAliveInterval 60\n")
        os.environ.update(
            PATH=os.pathsep.join([str(bin_dir), str(python_dir()), str(system)]),
            FAKE_DIR=str(self.base),
            HOME=str(self.local_home),
            XDG_STATE_HOME=str(self.base / "state"),
            MACHINE_REPORT_SSHD_CONFIG_ROOT=str(sshd),
        )
        (self.base / "machines.json").write_text(json.dumps(
            [{"id": "a", "label": "faraway", "target": "me@box", "enabled": True}],
        ))
        (self.base / "status.json").write_text(json.dumps([{"id": "a", "status": "reachable", "error": None}]))

    def _restore_env(self) -> None:
        for key, value in self.old.items():
            if value is None:
                os.environ.pop(key, None)
            else:
                os.environ[key] = value

    def _make_full_home(self, name: str) -> Path:
        home = self.base / ("home-local" if name == "local" else f"home-{name}")
        node = home / f".nvm/versions/node/v{NODE_PIN}/bin/node"
        executable(node, f'#!/bin/sh\n[ "$1" = --version ] && echo v{NODE_PIN} || echo 1.8.0\n')
        executable(home / ".local/bin/pi",
                   f'#!/usr/bin/env bash\n# Managed Pi CLI shim by loomatic bootstrap.\nexec {node} /x/cli.js "$@"\n')
        executable(home / ".local/bin/herdr", "#!/bin/sh\necho herdr 0.9.5\n")
        executable(home / ".local/bin/lane-heavy", '#!/bin/sh\necho \'{"max": 4, "lane_budget": 9}\'\n')
        for path, data in self.PIN_FILES.items():
            if self.PIN_COMPONENT[path] == "nvim":
                continue
            (home / path).parent.mkdir(parents=True, exist_ok=True)
            (home / path).write_bytes(data)
        settings = home / ".claude/settings.json"
        settings.parent.mkdir(parents=True, exist_ok=True)
        settings.write_text("{}")
        with patch.dict(os.environ, {"CLAUDE_CONFIG_DIR": ""}):
            write = next(item for item in claude_config.plan(ROOT, home) if item.path == settings)
        settings.write_bytes(write.content)
        state = home / ".local/state/loomatic"
        state.mkdir(parents=True)
        (state / "installed.json").write_text(
            json.dumps({"format": 1, "commit": self.commit, "components": [], "dependencies": []}),
        )
        (home / ".config/zsh").mkdir(parents=True)
        (home / ".config/zsh/secrets.zsh").write_text('export ALPHA_TOKEN="x"\nexport BETA_URI="x"\n')
        for harness in check.SIGNING:
            (home / f".ssh/id_ed25519_{harness}_github.pub").parent.mkdir(parents=True, exist_ok=True)
            (home / f".ssh/id_ed25519_{harness}_github.pub").write_text("ssh-ed25519 AAAA\n")
        (home / ".ssh/id_ed25519_herdr_auth").write_text("key\n")
        (home / ".config/git").mkdir(parents=True)
        (home / ".config/git/allowed_signers").write_text("me ssh-ed25519 AAAA\n")
        for login in (".claude/.credentials.json", ".codex/auth.json", ".pi/agent/auth.json", ".config/gh/hosts.yml"):
            (home / login).parent.mkdir(parents=True, exist_ok=True)
            (home / login).write_text("{}\n")
        return home

    def _seed_minimal_box(
        self,
        components: list[str],
        *,
        logins: tuple[str, ...] = (),
        signing: tuple[str, ...] = (),
    ) -> None:
        """Populate `box_home` with only the requested component files, logins and signing keys."""
        if self.box_home.exists():
            shutil.rmtree(self.box_home)
        self.box_home.mkdir()
        executable(self.box_home / ".local/bin/lane-heavy", '#!/bin/sh\necho \'{"max": 2, "lane_budget": 4}\'\n')
        (self.box_home / ".config/zsh").mkdir(parents=True)
        (self.box_home / ".config/zsh/secrets.zsh").write_text('export ALPHA_TOKEN="x"\nexport BETA_URI="x"\n')
        (self.box_home / ".ssh").mkdir(parents=True)
        (self.box_home / ".ssh/id_ed25519_herdr_auth").write_text("key\n")
        (self.box_home / ".config/git").mkdir(parents=True)
        (self.box_home / ".config/git/allowed_signers").write_text("me ssh-ed25519 AAAA\n")
        (self.box_home / ".config/gh").mkdir(parents=True)
        (self.box_home / ".config/gh/hosts.yml").write_text("{}\n")
        for path, data in self.PIN_FILES.items():
            if self.PIN_COMPONENT[path] in components:
                (self.box_home / path).parent.mkdir(parents=True, exist_ok=True)
                (self.box_home / path).write_bytes(data)
        login_paths = {
            "claude": ".claude/.credentials.json",
            "codex": ".codex/auth.json",
            "pi": ".pi/agent/auth.json",
        }
        for harness in logins:
            target = self.box_home / login_paths[harness]
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_text("{}\n")
        for harness in signing:
            target = self.box_home / f".ssh/id_ed25519_{harness}_github.pub"
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_text("ssh-ed25519 AAAA\n")

    def _run_bootstrap(self, *extra_args: str) -> None:
        """Invoke bootstrap.main against `box_home` so bootstrap itself writes installed.json."""
        import bootstrap
        import bootstrap_app.install as bootstrap_install

        clean_env = {key: value for key, value in os.environ.items() if not key.startswith("LOOMATIC_")}
        stdout_buf = io.StringIO()
        stderr_buf = io.StringIO()
        with (
            patch.dict(os.environ, clean_env, clear=True),
            patch.object(bootstrap, "load_manifest", return_value=self.ref.manifest),
            patch.object(bootstrap.BootstrapApp, "doctor", return_value={"issues": []}),
            patch.object(bootstrap.BootstrapApp, "install_dependency", return_value=None),
            patch.object(bootstrap.BootstrapApp, "sync_component", return_value=None),
            patch.object(bootstrap.BootstrapApp, "install_pi_extensions", return_value=None),
            patch.object(bootstrap.BootstrapApp, "install_antigen", return_value=None),
            patch.object(bootstrap.BootstrapApp, "clear_zsh_runtime_artifacts", return_value=None),
            patch.object(bootstrap.BootstrapApp, "ensure_local_templates", return_value=None),
            patch.object(bootstrap.BootstrapApp, "print_next_steps", return_value=None),
            patch.object(bootstrap.BootstrapApp, "record_hook_python", return_value=None),
            patch.object(bootstrap.BootstrapApp, "apply_overlay", return_value=None),
            patch.object(bootstrap_install, "render_codex_config", return_value=None),
            contextlib.redirect_stdout(stdout_buf),
            contextlib.redirect_stderr(stderr_buf),
        ):
            try:
                code = bootstrap.main(["install", "--yes", "--home", str(self.box_home), *extra_args])
            except SystemExit as exit_exc:
                code = exit_exc.code if isinstance(exit_exc.code, int) else 1
            except bootstrap.BootstrapError as error:
                stderr_buf.write(f"bootstrap error: {error}\n")
                code = 1
        self.assertEqual(code, 0, f"bootstrap {extra_args} exited {code}: {stderr_buf.getvalue()}{stdout_buf.getvalue()}")

    def faraway_lines(self) -> list[str]:
        return [line for line in check.machine_lines(self.ref) if line.split(":")[0].endswith(" faraway")]

    def test_pinned_machine_without_harnesses_has_no_unselected_warnings(self) -> None:
        self._seed_minimal_box(["zsh", "git", "nvim"])
        self._run_bootstrap("--components", "zsh,git,nvim", "--pin-selection")

        lines = self.faraway_lines()
        text = "\n".join(lines)
        self.assertTrue(
            lines and lines[0].startswith("machine faraway: matches origin/main"),
            f"expected pinned machine to match origin/main with no warnings, got:\n{text}",
        )
        self.assertFalse(any(line.startswith("WARNING") for line in lines), text)
        for forbidden in ("herdr-service", "AGENTS.md", "CLAUDE.md", "settings.json",
                          "login", "signing key", "pinned tools differ"):
            self.assertNotIn(forbidden, text)

    def test_pinned_machine_still_warns_on_drift_in_pinned_components(self) -> None:
        self._seed_minimal_box(["zsh", "git", "nvim"])
        self._run_bootstrap("--components", "zsh,git,nvim", "--pin-selection")

        (self.box_home / ".zshrc").write_text("# drifted\n")
        text = "\n".join(self.faraway_lines())
        self.assertIn("WARNING machine faraway:", text)
        self.assertIn("files differ: ~/.zshrc", text)
        self.assertNotIn("herdr-service", text)
        self.assertNotIn("signing key", text)

        (self.box_home / ".zshrc").write_bytes(self.PIN_FILES[".zshrc"])
        (self.box_home / ".config/nvim/init.lua").unlink()
        text = "\n".join(self.faraway_lines())
        self.assertIn("files missing: ~/.config/nvim/init.lua", text)

        (self.box_home / ".config/nvim/init.lua").write_bytes(self.PIN_FILES[".config/nvim/init.lua"])
        record_path = self.box_home / ".local/state/loomatic/installed.json"
        record = json.loads(record_path.read_text())
        record["commit"] = "0" * 40
        record_path.write_text(json.dumps(record))
        text = "\n".join(self.faraway_lines())
        self.assertIn(f"installed commit at {'0' * 12}, unknown here", text)
        self.assertIn("install --yes --changed-since installed", text)

    def test_pinned_machine_with_one_harness_checks_only_that_harness(self) -> None:
        self._seed_minimal_box(["zsh", "codex"], logins=("codex",), signing=("codex",))
        self._run_bootstrap("--components", "zsh,codex", "--pin-selection")

        lines = self.faraway_lines()
        text = "\n".join(lines)
        self.assertTrue(
            lines and lines[0].startswith("machine faraway: matches origin/main"),
            f"expected zsh+codex pinned machine to match origin/main, got:\n{text}",
        )
        self.assertFalse(any(line.startswith("WARNING") for line in lines), text)

        # Missing pinned harness's key and login MUST warn; unselected harnesses still stay silent.
        (self.box_home / ".ssh/id_ed25519_codex_github.pub").unlink()
        (self.box_home / ".codex/auth.json").unlink()
        text = "\n".join(self.faraway_lines())
        self.assertIn("missing codex signing key", text)
        self.assertIn("codex login", text)
        for unselected in ("claude", "pi", "antigravity", "herdr-service", "settings.json"):
            self.assertNotIn(unselected, text)

        # Drift in the pinned harness's file warns.
        (self.box_home / ".ssh/id_ed25519_codex_github.pub").write_text("ssh-ed25519 AAAA\n")
        (self.box_home / ".codex/auth.json").write_text("{}\n")
        (self.box_home / ".codex/AGENTS.md").write_text("# drifted\n")
        self.assertIn("files differ: ~/.codex/AGENTS.md", "\n".join(self.faraway_lines()))

    def test_unpinning_restores_full_default_checks_in_machine_report(self) -> None:
        self._seed_minimal_box(["zsh", "git"])
        self._run_bootstrap("--components", "zsh,git", "--pin-selection")
        self.assertTrue(
            self.faraway_lines()[0].startswith("machine faraway: matches origin/main"),
            self.faraway_lines(),
        )

        self._run_bootstrap("--unpin-selection")
        text = "\n".join(self.faraway_lines())
        self.assertIn("WARNING machine faraway:", text)
        self.assertIn("~/.local/bin/herdr-service", text)
        self.assertIn("codex signing key", text)
        self.assertIn("claude login", text)
        self.assertIn("codex login", text)
        self.assertIn("pi login", text)


if __name__ == "__main__":
    unittest.main()
