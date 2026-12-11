#!/usr/bin/env python3
"""Hermetic regressions for the opt-in delta component.

delta is a pinned archive-release artifact satisfied only by its bootstrap-managed
copy behind ~/.local/bin; the component syncs a git include and a lazygit overlay
that the managed zsh env lists after lazygit's own config.yml in LG_CONFIG_FILE.
lazygit's config.yml is never read or written. Without delta, git and lazygit
must behave as they do without the component: the git checks run the real git
in a pseudo-terminal (its pager starts only on a terminal) against a temporary
home, with fake delta and less scripts and a PATH holding only the commands the
test provides, so a delta on the host never leaks in. Where lazygit 0.66 or newer
is installed, it runs in a pseudo-terminal too, against the env's LG_CONFIG_FILE.
Downloads are faked; every home is temporary.
"""
from __future__ import annotations

import fcntl
import io
import os
import pty
import re
import select
import shlex
import shutil
import signal
import struct
import subprocess
import sys
import tarfile
import tempfile
import termios
import time
import unittest
from copy import deepcopy
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

from bootstrap import BootstrapApp, load_manifest
from bootstrap_journal import BootstrapError
from bootstrap_manifest import validate_manifest
from gate_python import system_path

ROOT = Path(__file__).resolve().parents[1]
PIN = "0.23.0"
TRIPLES = {"darwin-arm64": "aarch64-apple-darwin", "linux-x64": "x86_64-unknown-linux-gnu",
           "linux-arm64": "aarch64-unknown-linux-gnu"}
MACHINES = {"darwin-arm64": ("darwin", "arm64"), "linux-x64": ("linux", "x86_64"), "linux-arm64": ("linux", "aarch64")}
INCLUDE = "~/.config/delta/gitconfig"
OVERLAY = "~/.config/delta/lazygit.yml"
# lazygit's own config.yml: the component never reads or writes it.
LAZYGIT = {"darwin": "Library/Application Support/lazygit/config.yml", "linux": ".config/lazygit/config.yml"}
ENV_ZSH = ROOT / "zsh/.config/zsh/env.zsh"
# A stand-in delta: records its arguments, keeps every line (git add -p needs 1:1) and tags it.
FAKE_DELTA = '#!/bin/sh\necho "$*" >> "$DELTA_LOG"\nexec sed "s/^/D|/"\n'
# A stand-in less: records the LESS git hands it and tags every line.
FAKE_LESS = '#!/bin/sh\necho "LESS=$LESS $*" >> "$DELTA_LOG"\nexec sed "s/^/L|/"\n'
# The only host commands the git and renderer checks reach through PATH.
HOST_TOOLS = ("git", "sed", "cat")


def ensure(condition: bool, message: str) -> None:
    if not condition:
        raise AssertionError(message)


def manifest() -> dict:
    return load_manifest(ROOT / "config/bootstrap.toml")


def executable(path: Path, data: str | bytes) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_bytes(data.encode() if isinstance(data, str) else data)
    path.chmod(0o755)


def version_script(version: str) -> bytes:
    return f"#!/bin/sh\necho 'delta {version}'\n".encode()


def artifact(platform: str, version: str) -> bytes:
    """The release layout: delta-<version>-<triple>/delta beside LICENSE and README.md."""
    buffer = io.BytesIO()
    top = f"delta-{version}-{TRIPLES[platform]}"
    with tarfile.open(fileobj=buffer, mode="w:gz") as archive:
        for name, data, mode in (("delta", version_script(version), 0o755), ("LICENSE", b"MIT\n", 0o644)):
            info = tarfile.TarInfo(f"{top}/{name}")
            info.size, info.mode = len(data), mode
            archive.addfile(info, io.BytesIO(data))
    return buffer.getvalue()


def host_tools(directory: Path) -> None:
    """Wrappers for HOST_TOOLS, so a PATH of only this directory reaches them and nothing else."""
    for name in HOST_TOOLS:
        path = shutil.which(name)
        ensure(path is not None, f"{name} is required")
        executable(directory / name, f'#!/bin/sh\nexec "{path}" "$@"\n')


class GitHome:
    """A temporary home holding the managed ~/.gitconfig, a repository with one change,
    and a tool directory without delta unless one is added."""

    def __init__(self, root: Path, *, component: bool) -> None:
        self.home = root / "home"
        self.bin = root / "bin"
        self.repo = root / "repo"
        self.log = root / "calls.log"
        (self.home / ".config").mkdir(parents=True)
        shutil.copyfile(ROOT / "git/.gitconfig", self.home / ".gitconfig")
        (self.home / ".gitconfig.local").write_text("[user]\n  name = Test\n  email = test@example.invalid\n")
        if component:
            target = self.home / ".config/delta/gitconfig"
            target.parent.mkdir(parents=True)
            shutil.copyfile(ROOT / "delta/.config/delta/gitconfig", target)
        # PATH is this directory alone (git and the pager reach sh as /bin/sh): a delta elsewhere on the
        # host, even in /usr/bin, must not leak in.
        host_tools(self.bin)
        executable(self.bin / "less", FAKE_LESS)
        # Debian and Ubuntu build git with DEFAULT_PAGER=pager (their alternatives link to less): the same fake.
        executable(self.bin / "pager", FAKE_LESS)
        self.git("init", "-q", str(self.repo), cwd=root)
        (self.repo / "f.py").write_text("a\nb\nc\n")
        self.git("add", "f.py")
        self.git("commit", "-qm", "init")
        (self.repo / "f.py").write_text("a\nB\nc\nd\n")

    def add_delta(self) -> None:
        executable(self.bin / "delta", FAKE_DELTA)

    def env(self, **extra: str) -> dict[str, str]:
        env = {"HOME": str(self.home), "PATH": str(self.bin), "DELTA_LOG": str(self.log),
               "GIT_CONFIG_NOSYSTEM": "1", "TERM": "xterm-256color", "LANG": "C", "LC_ALL": "C",
               # The same commit in both homes, so their logs compare byte for byte.
               "GIT_AUTHOR_DATE": "2026-01-01T00:00:00Z", "GIT_COMMITTER_DATE": "2026-01-01T00:00:00Z"}
        env.update(extra)
        return {key: value for key, value in env.items() if value is not None}

    def git(self, *args: str, cwd: Path | None = None, stdin: str = "", **extra: str) -> str:
        result = subprocess.run(["git", *args], cwd=cwd or self.repo, env=self.env(**extra), input=stdin,
                                capture_output=True, text=True, check=True, timeout=60)
        return result.stdout

    def plain(self, *args: str, **extra: str) -> str:
        """git's output when it is not on a terminal (no pager), colour forced on."""
        return self.git("-c", "color.ui=always", *args, **extra)

    def paged(self, *args: str, **extra: str) -> bytes:
        """git's output on a terminal, where it starts its pager."""
        controller, terminal = pty.openpty()
        process = subprocess.Popen(["git", *args], cwd=self.repo, env=self.env(**extra), stdin=subprocess.DEVNULL,
                                   stdout=terminal, stderr=terminal, close_fds=True)
        os.close(terminal)
        chunks: list[bytes] = []
        try:
            while True:
                ready, _, _ = select.select([controller], [], [], 30)
                if not ready:
                    raise AssertionError(f"git {args} produced no output in 30 s")
                try:
                    chunk = os.read(controller, 65536)
                except OSError:  # EIO once every writer closed the terminal (Linux)
                    break
                if not chunk:
                    break
                chunks.append(chunk)
        finally:
            os.close(controller)
            process.wait(timeout=30)
        ensure(process.returncode == 0, f"git {args} exited {process.returncode}: {b''.join(chunks)!r}")
        return b"".join(chunks)

    def calls(self) -> list[str]:
        if not self.log.exists():
            return []
        lines = self.log.read_text().splitlines()
        self.log.unlink()
        return lines


# PAGER as git reads it: unset (less), cat and empty (no pager), and command lines git hands to the
# shell: assignments, lists, compound commands, pipelines and quoting.
PAGERS = (None, "cat", "", "sed s/^/P:/", "LESS=-S less", "FOO=1 sed s/^/F:/", "false || sed s/^/OR:/",
          "sed s/^/1:/; echo AFTER", "(sed s/^/S:/)", "{ sed s/^/B:/; }", "sed s/^/A:/ | sed s/^/Z:/",
          "sed 's/^/Q: /'")


def lazygit_command() -> str:
    text = (ROOT / "delta/.config/delta/lazygit.yml").read_text()
    content = [line for line in text.splitlines() if line.strip() and not line.lstrip().startswith("#")]
    # The overlay holds git.diffRenderers and nothing else: every other key stays the user's.
    ensure([line for line in content if not line.startswith(" ")] == ["git:"]
           and [line for line in content if re.match(r"^ {2}\S", line)] == ["  diffRenderers:"],
           f"lazygit overlay layout: {content}")
    commands = re.findall(r"^\s+command: '(.*)'$", text, flags=re.M)
    ensure(len(commands) == 1, f"lazygit renderer commands: {commands}")
    ensure(re.findall(r"^\s+- type: (\S+)$", text, flags=re.M) == ["rawGit"], "the raw git renderer is missing")
    ensure("\t" not in text, "tabs in YAML")
    return commands[0]


def core_pager() -> str:
    text = (ROOT / "delta/.config/delta/gitconfig").read_text()
    match = re.search(r'^\s*pager = "(.*)"$', text, flags=re.M)
    ensure(match is not None, "core.pager missing")
    return match.group(1).replace('\\"', '"')


# Host commands env.zsh runs while it is sourced; nothing else (a lazygit in /usr/bin) is reachable.
ENV_TOOLS = ("grep", "uname", "zsh")
REPORT = 'print -r -- "${LG_CONFIG_FILE-<unset>}"; print -r -- "${ZSH_DELTA_LG_CONFIG_FILE-<unset>}"'


def run_env_zsh(home: Path, tools: Path, script: str, env: dict[str, str] | None = None) -> list[str]:
    """Lines printed by `script` in a zsh -f with a temporary HOME and only `tools` on PATH."""
    base = {"HOME": str(home), "PATH": str(tools), "LANG": "C", "LC_ALL": "C"}
    base.update(env or {})
    zsh = shutil.which("zsh")
    ensure(zsh is not None, "zsh is required")
    result = subprocess.run([zsh, "-f", "-c", script], env=base, capture_output=True, text=True, timeout=60)
    ensure(result.returncode == 0, f"env.zsh failed: {result.stderr}")
    return result.stdout.splitlines()


def zsh_env(home: Path, tools: Path, *, env: dict[str, str] | None = None, child: bool = False,
            setup: str = "") -> tuple[str, str]:
    """(LG_CONFIG_FILE, ZSH_DELTA_LG_CONFIG_FILE) after `setup` and sourcing env.zsh, or in a zsh started from
    that shell (which sources it again, as every managed shell does)."""
    script = f'source {shlex.quote(str(ENV_ZSH))}'
    script = f"{setup}; {script}; " + (f"zsh -f -c {shlex.quote(script + '; ' + REPORT)}" if child else REPORT)
    lines = run_env_zsh(home, tools, script, env)
    ensure(len(lines) == 2, f"env.zsh output: {lines!r}")
    return lines[0], lines[1]


def env_tools(directory: Path) -> None:
    for name in ENV_TOOLS:
        path = shutil.which(name)
        ensure(path is not None, f"{name} is required")
        executable(directory / name, f'#!/bin/sh\nexec "{path}" "$@"\n')


def lazygit_binary() -> str | None:
    """A lazygit with git.diffRenderers (0.66 or newer), else None."""
    path = shutil.which("lazygit")
    if not path:
        return None
    out = subprocess.run([path, "--version"], capture_output=True, text=True, timeout=30).stdout
    match = re.search(r"version=(\d+)\.(\d+)\.", out)
    return path if match and (int(match[1]), int(match[2])) >= (0, 66) else None


def run_lazygit(binary: str, repo: Path, env: dict[str, str], log: Path, expect: str) -> tuple[int | None, bytes]:
    """lazygit in a pseudo-terminal until `expect` appears in the call log (or it exits); (exit status, output)."""
    pid, controller = pty.fork()
    if pid == 0:  # the child: the terminal is its controlling one, as lazygit needs
        try:
            fcntl.ioctl(0, termios.TIOCSWINSZ, struct.pack("HHHH", 40, 160, 0, 0))
            os.chdir(repo)
            os.execve(binary, [binary], env)
        finally:
            os._exit(127)
    output, status = b"", None
    deadline = time.monotonic() + 60
    try:
        while time.monotonic() < deadline:
            if log.exists() and expect in log.read_text():
                break
            ready, _, _ = select.select([controller], [], [], 0.2)
            if ready:
                try:
                    chunk = os.read(controller, 65536)
                except OSError:
                    chunk = b""
                if not chunk:
                    done, raw = os.waitpid(pid, 0)
                    status = os.waitstatus_to_exitcode(raw)
                    break
                output += chunk
    finally:
        # Close the terminal first: on macOS a killed process cannot finish exiting while its unread output
        # waits to drain.
        os.close(controller)
        if status is None:
            os.kill(pid, signal.SIGKILL)
            os.waitpid(pid, 0)
    return status, output


class DeltaBootstrapTests(unittest.TestCase):
    def test_component_and_pin_are_declared(self) -> None:
        data = manifest()
        ensure(not validate_manifest(data), f"manifest issues: {validate_manifest(data)}")
        component = data["components"]["delta"]
        ensure(component["kind"] == "sync" and component["dependencies"] == ["delta"], f"delta component: {component}")
        roots = [(root["source"], root["target"], root["type"], root.get("platform")) for root in component["sync_roots"]]
        ensure(roots == [("delta/.config/delta/gitconfig", INCLUDE, "file", None),
                         ("delta/.config/delta/lazygit.yml", OVERLAY, "file", None)], f"delta sync roots: {roots}")
        ensure(component["installed_marker"] == "~/.local/state/loomatic/delta.installed",
               "the marker must be the state file only the bootstrap writes")
        for platform, defaults in data["defaults"]["components"].items():
            ensure("delta" not in defaults, f"delta is a default component on {platform}; it is opt-in")
        for platform, defaults in data["defaults"]["dependencies"].items():
            ensure("delta" not in defaults, f"delta is a default dependency on {platform}; it is opt-in")
        for alias, names in data["aliases"]["dependencies"].items():
            ensure("delta" not in names, f"the {alias} alias pulls delta in")
        config = data["dependencies"]["delta"]
        ensure(config["pinned_version"] == PIN and "minimum_version" not in config, "delta is not pinned exactly")
        ensure(config.get("managed_only") is True, "delta accepts unmanaged copies")
        ensure(set(config["installers"]) == {"default"}, "delta must use one installer everywhere")
        installer = config["installers"]["default"]
        ensure(installer["method"] == "archive-release" and installer["version"] == PIN, "delta installer")
        ensure(set(installer["urls"]) == set(TRIPLES), f"delta platforms: {sorted(installer['urls'])}")
        ensure(set(installer["sha256"]) == set(installer["urls"].values()), "delta digests do not match its URLs")
        for platform, triple in TRIPLES.items():
            ensure(installer["urls"][platform] == f"https://github.com/dandavison/delta/releases/download/{PIN}/delta-{PIN}-{triple}.tar.gz",
                   f"delta {platform} URL")
            ensure(installer["binary_paths"][platform] == f"delta-{PIN}-{triple}/delta", f"delta {platform} binary path")
        ensure(component["targets"] == component["backup_targets"] == [INCLUDE, OVERLAY],
               f"delta targets: {component['targets']}")
        ensure(not (ROOT / "scripts/delta_config.py").exists() and not (ROOT / "delta/lazygit").exists(),
               "the removed lazygit config merger is back")

    def test_version_probe_is_exact(self) -> None:
        data = manifest()
        config = data["dependencies"]["delta"]
        with tempfile.TemporaryDirectory() as raw:
            app = BootstrapApp(repo_root=ROOT, home=Path(raw), manifest=data, dry_run=False)
            for version, exact in ((PIN, True), ("0.23.1", False), ("0.22.0", False), ("1.23.0", False)):
                result = SimpleNamespace(returncode=0, stdout=f"delta {version}\n", stderr="")
                with patch.object(app.runner, "run", return_value=result):
                    ensure(app.dependency_command_check_passes(config) == exact, f"delta probe for {version}")

    def test_archive_pin_replaces_unmanaged_copies(self) -> None:
        data = manifest()
        installer = data["dependencies"]["delta"]["installers"]["default"]
        for platform, (os_key, machine) in MACHINES.items():
            url = installer["urls"][platform]
            with tempfile.TemporaryDirectory() as raw:
                home = Path(raw).resolve()
                # Homebrew's git-delta already has the exact pin, and a hand-placed copy sits in ~/.local/bin.
                brew = home / "brew/bin"
                executable(brew / "delta", version_script(PIN))
                local = home / ".local/bin/delta"
                executable(local, version_script(PIN))
                app = BootstrapApp(repo_root=ROOT, home=home, manifest=data, dry_run=False)
                app.platform.key = os_key
                with patch("os.uname", return_value=SimpleNamespace(machine=machine)), patch(
                        "bootstrap_downloads.fetch", return_value=artifact(platform, PIN)) as download, patch.dict(
                        "os.environ", {"PATH": f"{home / '.local/bin'}:{brew}"}):
                    before = app.pin_report("delta")
                    ensure(not before["exact"] and before["unmanaged"], f"{platform}: unmanaged delta accepted: {before}")
                    app.install_dependency("delta")
                    download.assert_called_once_with(url, sha256=installer["sha256"][url])
                    app.invalidate_dependency_probe("delta")
                    report = app.pin_report("delta")
                    app.invalidate_dependency_probe("delta")
                    app.install_dependency("delta")
                    ensure(download.call_count == 1, f"{platform}: the managed pin was reinstalled")
                installed = home / ".local/share/delta" / PIN / installer["binary_paths"][platform]
                ensure(local.is_symlink() and local.resolve() == installed, f"{platform}: delta not linked from its version dir")
                ensure(os.access(installed, os.X_OK), f"{platform}: delta is not executable")
                ensure(report["exact"] and report["version"] == PIN, f"{platform} pin report: {report}")
                ensure(report["shadowed"] == [str(brew / "delta")], f"{platform}: Homebrew delta not reported: {report}")
                backups = list(app.backup_dir.rglob("delta"))
                ensure(len(backups) == 1 and backups[0].read_bytes() == version_script(PIN),
                       f"{platform}: the hand-placed delta was not backed up")

    def test_darwin_x64_fails_cleanly(self) -> None:
        """Upstream ships no Intel macOS build: the install names the missing URL and downloads nothing."""
        data = manifest()
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw).resolve()
            app = BootstrapApp(repo_root=ROOT, home=home, manifest=data, dry_run=False)
            app.platform.key = "darwin"
            with patch("os.uname", return_value=SimpleNamespace(machine="x86_64")), patch(
                    "bootstrap_downloads.fetch") as download, patch.dict("os.environ", {"PATH": system_path()}):
                try:
                    app.install_dependency("delta")
                except BootstrapError as error:
                    message = str(error)
                else:
                    raise AssertionError("delta installed on darwin-x64")
            ensure("platform=darwin arch=x86_64" in message, f"darwin-x64 error: {message}")
            ensure(not download.called and not (home / ".local/share/delta").exists(), "darwin-x64 downloaded something")

    def test_selection_and_sync(self) -> None:
        data = manifest()
        with tempfile.TemporaryDirectory() as raw:
            app = BootstrapApp(repo_root=ROOT, home=Path(raw), manifest=data, dry_run=True)
            installs: list[str] = []
            app.platform.available_installers = lambda: []
            app.is_dependency_present = lambda name, config: False
            app.install_dependency = lambda name: installs.append(name)
            app.print_next_steps = lambda selected: None
            app.apply_install(components=["delta"], dependencies=[], skip_dependency_install=False, deps_only=False)
            ensure(installs == ["delta"], f"the delta component installed {installs}")
            installs.clear()
            app.apply_install(components=["delta"], dependencies=[], skip_dependency_install=True, deps_only=False)
            ensure(installs == [], f"--skip-dependency-install still installed {installs}")
        user = 'gui:\n  nerdFontsVersion: "3"\ngit:\n  paging:\n    pager: delta --dark --paging=never\n'
        for os_key, other in (("darwin", "linux"), ("linux", "darwin")):
            for existing in (None, user):
                with tempfile.TemporaryDirectory() as raw:
                    home = Path(raw).resolve()
                    local = home / LAZYGIT[os_key]
                    if existing is not None:
                        local.parent.mkdir(parents=True)
                        local.write_text(existing)
                        local.chmod(0o600)
                        stamp = local.stat().st_mtime_ns
                    app = BootstrapApp(repo_root=ROOT, home=home, manifest=data, dry_run=False)
                    app.platform.key = os_key
                    ensure("delta" not in app.installed_opt_in_components(), f"{os_key}: delta counted before its sync")
                    app.sync_component("delta")
                    synced = {home / target[2:]: ROOT / source for source, target in
                              (("delta/.config/delta/gitconfig", INCLUDE), ("delta/.config/delta/lazygit.yml", OVERLAY))}
                    for target, source in synced.items():
                        ensure(target.read_bytes() == source.read_bytes() and not target.is_symlink(), f"{os_key}: {target}")
                    if existing is None:
                        ensure(not local.exists() and not local.parent.exists(), f"{os_key}: created lazygit's config")
                    else:
                        ensure(local.read_text() == existing and local.stat().st_mtime_ns == stamp
                               and local.stat().st_mode & 0o777 == 0o600, f"{os_key}: touched lazygit's config.yml")
                        ensure(not app.backup_dir.exists() or not list(app.backup_dir.rglob("config.yml")),
                               f"{os_key}: backed up lazygit's config.yml")
                    ensure(not (home / LAZYGIT[other]).exists(), f"{os_key}: wrote the {other} lazygit path")
                    ensure("delta" in app.installed_opt_in_components(), f"{os_key}: the marker does not mark delta installed")
                    # Idempotent: a second sync writes nothing.
                    before = {path: path.read_bytes() for path in synced}
                    again = BootstrapApp(repo_root=ROOT, home=home, manifest=data, dry_run=False)
                    again.platform.key = os_key
                    again.sync_component("delta")
                    ensure({path: path.read_bytes() for path in before} == before, f"{os_key}: the second sync changed files")
                    ensure(not again.backup_dir.exists() or not [path for path in again.backup_dir.rglob("*") if path.is_file()],
                           f"{os_key}: the second sync backed up again")
            # A local edit of the overlay is backed up and replaced.
            with tempfile.TemporaryDirectory() as raw:
                home = Path(raw).resolve()
                overlay = home / OVERLAY[2:]
                overlay.parent.mkdir(parents=True)
                overlay.write_text("git: {}\n")
                app = BootstrapApp(repo_root=ROOT, home=home, manifest=data, dry_run=False)
                app.platform.key = os_key
                app.sync_component("delta")
                ensure(overlay.read_bytes() == (ROOT / "delta/.config/delta/lazygit.yml").read_bytes(), "overlay not replaced")
                backups = list(app.backup_dir.rglob("lazygit.yml"))
                ensure(len(backups) == 1 and backups[0].read_text() == "git: {}\n", "the local overlay was not backed up")

    def test_gitconfig_includes_delta_before_local(self) -> None:
        text = (ROOT / "git/.gitconfig").read_text()
        paths = re.findall(r"^\s*path = (\S+)$", text, flags=re.M)
        ensure(paths[-2:] == [INCLUDE, "~/.gitconfig.local"], f"include order: {paths}")

    def test_git_without_delta_behaves_as_without_the_component(self) -> None:
        with tempfile.TemporaryDirectory() as plain_raw, tempfile.TemporaryDirectory() as managed_raw:
            plain = GitHome(Path(plain_raw), component=False)
            managed = GitHome(Path(managed_raw), component=True)
            for pager in PAGERS:
                for args in (("diff",), ("log", "-p", "-1"), ("show", "--stat")):
                    expected = plain.paged(*args, PAGER=pager)
                    expected_calls = plain.calls()
                    got = managed.paged(*args, PAGER=pager)
                    ensure(got == expected, f"git {args} with PAGER={pager!r}: {got!r} != {expected!r}")
                    ensure(managed.calls() == expected_calls, f"git {args} with PAGER={pager!r} ran other commands")
            ensure(plain.paged("diff").splitlines()[0].startswith(b"L|"), "the fake less never ran")
            plain.calls()
            # GIT_PAGER, -c core.pager, --no-pager and output that is not a terminal bypass the component.
            for args, extra in ((("diff",), {"GIT_PAGER": "LESS=-S less"}), (("-c", "core.pager=sed s/^/C:/", "diff"), {}),
                                (("--no-pager", "diff"), {})):
                expected, got = plain.paged(*args, **extra), managed.paged(*args, **extra)
                ensure(got == expected and managed.calls() == plain.calls(), f"git {args} {extra}: {got!r} != {expected!r}")
            ensure(managed.plain("diff") == plain.plain("diff"), "git diff off a terminal differs without delta")
            # git add -p with colour: the diff filter must pass git's own lines through.
            stdin = "q\n"
            expected = plain.git("-c", "color.ui=always", "add", "-p", stdin=stdin)
            got = managed.git("-c", "color.ui=always", "add", "-p", stdin=stdin)
            ensure(got == expected, f"git add -p differs without delta: {got!r} != {expected!r}")
            ensure("\x1b[" in got, "git add -p ran without colour, so the diff filter was not exercised")

    def test_git_uses_delta_when_present(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = GitHome(Path(raw), component=True)
            home.add_delta()
            for pager in PAGERS:
                out = home.paged("diff", PAGER=pager)
                ensure(out.splitlines()[0].startswith(b"D|"), f"PAGER={pager!r}: delta did not page git diff: {out!r}")
                ensure(home.calls() == ["--navigate"], f"PAGER={pager!r}: delta arguments")
            out = home.git("-c", "color.ui=always", "add", "-p", stdin="q\n")
            ensure("D|" in out, f"git add -p did not filter through delta: {out!r}")
            ensure(home.calls() == ["--color-only"], "git add -p ran delta without --color-only")
            # GIT_PAGER, -c core.pager, --no-pager and output that is not a terminal still bypass delta.
            for args, extra, first in ((("diff",), {"GIT_PAGER": "sed s/^/G:/"}, b"G:"),
                                       (("-c", "core.pager=sed s/^/C:/", "diff"), {}, b"C:"),
                                       (("--no-pager", "diff"), {}, b"\x1b[1mdiff --git")):
                out = home.paged(*args, **extra)
                ensure(out.splitlines()[0].startswith(first) and home.calls() == [], f"git {args} {extra}: {out!r}")
            ensure(home.plain("diff").startswith("\x1b[1mdiff --git") and home.calls() == [], "delta paged a pipe")
            # A local override in ~/.gitconfig.local still wins over the component.
            with (home.home / ".gitconfig.local").open("a") as local:
                local.write("[core]\n  pager = sed s/^/X:/\n")
            out = home.paged("diff")
            ensure(out.splitlines()[0].startswith(b"X:") and home.calls() == [], f"~/.gitconfig.local lost to delta: {out!r}")

    def test_lazygit_renderer_falls_back_to_git_output(self) -> None:
        command = lazygit_command()
        ensure(command == "if command -v delta >/dev/null 2>&1; then exec delta --{{colorScheme}} "
           "--features=theme-{{colorScheme}} --paging=never; fi; exec cat", f"lazygit delta command: {command}")
        diff = "\x1b[1mdiff --git a/f b/f\x1b[m\n\x1b[32m+x\x1b[m\n"
        for scheme in ("dark", "light"):
            resolved = command.replace("{{colorScheme}}", scheme)
            with tempfile.TemporaryDirectory() as raw:
                tools, log = Path(raw) / "bin", Path(raw) / "calls.log"
                host_tools(tools)
                env = {"PATH": str(tools), "DELTA_LOG": str(log)}
                # lazygit names the renderer as GIT_PAGER, and git runs it with sh.
                out = subprocess.run(["/bin/sh", "-c", resolved], input=diff, env=env, capture_output=True, text=True,
                                     timeout=30)
                ensure(out.returncode == 0 and out.stdout == diff and not log.exists(),
                       f"{scheme}: without delta the renderer changed git's diff: {out}")
                executable(tools / "delta", FAKE_DELTA)
                out = subprocess.run(["/bin/sh", "-c", resolved], input=diff, env=env, capture_output=True, text=True,
                                     timeout=30)
                ensure(out.returncode == 0 and out.stdout.startswith("D|"), f"{scheme}: delta did not render: {out}")
                ensure(log.read_text().splitlines() == [f"--{scheme} --features=theme-{scheme} --paging=never"],
                       f"{scheme}: delta arguments")

    def test_pager_fallback_under_each_shell(self) -> None:
        """The fallback as git runs it (sh -c <core.pager>) against PAGER run directly (sh -c <PAGER>), under
    every POSIX shell present: dash is /bin/sh on Debian, bash on macOS and Arch."""
        fallback = core_pager()
        ensure("eval" not in fallback and fallback.endswith('exec /bin/sh -c -- "$p"'), f"core.pager: {fallback}")
        shells = [shell for shell in ("/bin/sh", "/bin/dash", "/bin/bash") if Path(shell).is_file()]
        text = "diff --git a/f b/f\n+x\n"
        with tempfile.TemporaryDirectory() as raw:
            tools = Path(raw) / "bin"
            host_tools(tools)
            executable(tools / "less", FAKE_LESS)
            for shell in shells:
                for pager in [value for value in PAGERS if value not in ("", "cat")]:
                    env = {"PATH": str(tools), "DELTA_LOG": str(Path(raw) / "log"), "LANG": "C", "LC_ALL": "C"}
                    if pager is not None:
                        env["PAGER"] = pager
                    run = lambda command: subprocess.run([shell, "-c", command], input=text, env=env, capture_output=True,
                                                         text=True, timeout=30)
                    expected, got = run(pager or "less"), run(fallback)
                    ensure((got.returncode, got.stdout, got.stderr) == (expected.returncode, expected.stdout, expected.stderr),
                           f"{shell} PAGER={pager!r}: {got} != {expected}")

    def test_delta_theme_follows_the_terminal(self) -> None:
        text = (ROOT / "delta/.config/delta/gitconfig").read_text()
        sections = dict(re.findall(r'^\[delta(?: "([^"]+)")?\]\n((?:  .*\n|  #.*\n)+)', text, flags=re.M))
        main = re.sub(r"(?m)^\s*#.*\n", "", sections[""])
        ensure("features = theme-dark" in main and "syntax-theme" not in main,
               "a syntax-theme in the main [delta] section beats --features, so lazygit could not go light")
        ensure("syntax-theme = Dracula" in sections["theme-dark"] and "syntax-theme" in sections["theme-light"]
               and "Dracula" not in sections["theme-light"], f"delta theme features: {sections}")

    def test_env_overlay_code_starts_no_process(self) -> None:
        """The overlay code runs at every shell start, agent shells included: no command substitution, no command."""
        text = ENV_ZSH.read_text()
        start, end = text.index("zsh_delta_lg_path() {"), text.index("# Per-process marker")
        code = "\n".join(line for line in text[start:end].splitlines() if not line.lstrip().startswith("#"))
        ensure("$(" not in code and "`" not in code and "command " not in code and "lazygit --" not in code,
               "the lazygit overlay code starts a process")
        # $commands fills zsh's whole command table from PATH (about 3 ms per shell start).
        ensure("commands[" not in code and "whence" not in code, "the lazygit overlay code hashes PATH")
        ensure(text.rstrip().endswith("zsh_delta_lazygit_config"), "the overlay must be computed after secrets.zsh")

    def test_zsh_env_lists_the_overlay(self) -> None:
        """env.zsh sets LG_CONFIG_FILE to lazygit's config.yml (when it exists) then the overlay, only while the
    overlay and lazygit are present, never over a value set elsewhere (an empty one, or one from secrets.zsh,
    too), recomputes only its own value, and sets nothing when the config.yml lazygit reads is uncertain."""
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw).resolve()
            home, tools, lgbin = root / "home", root / "bin", root / "lgbin"
            home.mkdir()
            env_tools(tools)
            overlay = home / OVERLAY[2:]
            config_dir = root / "lazygit config"
            user = config_dir / "config.yml"
            unset = ("<unset>", "<unset>")
            # A lazygit that records every call: the env finds config.yml itself and never starts it.
            log = root / "lazygit.log"
            fake = f'#!/bin/sh\necho "$*" >> "{log}"\n'
            executable(tools / "lazygit", fake)
            ensure(zsh_env(home, tools) == unset, "LG_CONFIG_FILE set without the overlay")
            overlay.parent.mkdir(parents=True)
            shutil.copyfile(ROOT / "delta/.config/delta/lazygit.yml", overlay)
            (tools / "lazygit").unlink()
            ensure(zsh_env(home, tools) == unset, "LG_CONFIG_FILE set without lazygit on PATH")
            executable(tools / "lazygit", fake)
            cd = {"CONFIG_DIR": str(config_dir)}
            only = (str(overlay), str(overlay))
            # No config.yml: lazygit refuses a missing listed file, so only the overlay.
            ensure(zsh_env(home, tools, env=cd) == only, "overlay alone")
            config_dir.mkdir()
            user.write_text("gui:\n  showIcons: true\n")
            before = (user.read_bytes(), user.stat().st_mtime_ns)
            both = f"{user},{overlay}"
            ensure(zsh_env(home, tools, env=cd) == (both, both), "config.yml then the overlay")
            ensure(zsh_env(home, tools, env=cd, child=True) == (both, both), "a child shell keeps the list")
            # Without CONFIG_DIR, the platform's default directory.
            default = home / LAZYGIT["darwin" if sys.platform == "darwin" else "linux"]
            default.parent.mkdir(parents=True)
            default.write_text("{}\n")
            ensure(zsh_env(home, tools) == (f"{default},{overlay}",) * 2, "the platform default config.yml")
            default.unlink()
            # A CONFIG_DIR lazygit cannot see (not exported) does not count.
            ensure(zsh_env(home, tools, setup=f"CONFIG_DIR={shlex.quote(str(config_dir))}") == only,
                   "an unexported CONFIG_DIR counted")
            # The env's own earlier value is recomputed: config.yml created since, or deleted since.
            ensure(zsh_env(home, tools, env={**cd, "LG_CONFIG_FILE": str(overlay), "ZSH_DELTA_LG_CONFIG_FILE": str(overlay)})
                   == (both, both), "the env's own earlier value was not recomputed")
            ensure(zsh_env(home, tools, env={"LG_CONFIG_FILE": both, "ZSH_DELTA_LG_CONFIG_FILE": both}) == only,
                   "a config.yml no longer read stayed listed")
            # A value set anywhere else wins, an empty one too; a marker it replaced goes.
            for value in ("/mine.yml", ""):
                for marker in ({}, {"ZSH_DELTA_LG_CONFIG_FILE": both}):
                    for child in (False, True):
                        ensure(zsh_env(home, tools, env={**cd, "LG_CONFIG_FILE": value, **marker}, child=child)
                               == (value, "<unset>"), f"overrode the user's LG_CONFIG_FILE: {value!r} {marker} {child}")
            # secrets.zsh is sourced before the list is computed: what it exports counts in the first shell, and
            # its child shells (which do not source it again) inherit the result.
            secrets = home / ".config/zsh/secrets.zsh"
            secrets.parent.mkdir(parents=True)
            (tools / "lazygit").unlink()
            executable(lgbin / "lazygit", fake)
            for text, expected in ((f"export CONFIG_DIR={shlex.quote(str(config_dir))} PATH={shlex.quote(str(lgbin))}:$PATH\n",
                                    (both, both)),
                                   ("export LG_CONFIG_FILE=/mine.yml\n", ("/mine.yml", "<unset>")),
                                   ("export LG_CONFIG_FILE=\n", ("", "<unset>"))):
                secrets.write_text(text)
                for child in (False, True):
                    ensure(zsh_env(home, tools, env={**cd, "PATH": f"{tools}:{lgbin}"} if "PATH=" not in text else None,
                                   child=child) == expected, f"secrets.zsh {text!r} (child {child})")
            ensure(zsh_env(home, tools, env={"ZSH_ENV_SECRETS_LOADED": "1"}) == unset, "secrets.zsh sourced twice")
            secrets.unlink()
            executable(tools / "lazygit", fake)
            # Uncertain: a relative CONFIG_DIR, a .. component, a config.yml lazygit could not read, another
            # platform. Nothing is set (lazygit reads its own config.yml alone), and the env's own value goes.
            weird = root / "dir"
            (weird / "config.yml").mkdir(parents=True)
            cases = [({"CONFIG_DIR": "lazygit config"}, ""), ({"CONFIG_DIR": f"{root}/x/../lazygit config"}, ""),
                     ({"XDG_CONFIG_HOME": f"{root}/x/.."}, ""), ({"XDG_CONFIG_DIRS": f"/etc:{root}/x/.."}, ""),
                     ({"CONFIG_DIR": str(weird)}, ""), ({}, "OSTYPE=plan9")]
            for extra, setup in cases:
                for old in ({}, {"LG_CONFIG_FILE": both, "ZSH_DELTA_LG_CONFIG_FILE": both}):
                    ensure(zsh_env(home, tools, env={**extra, **old}, setup=setup) == unset, f"uncertain: {extra} {setup}")
            # A comma in a path would split the list (and leave the user's config out): nothing is set, and the
            # env's own earlier value goes.
            comma = root / "a,b"
            comma.mkdir()
            (comma / "config.yml").write_text("{}\n")
            for old in ({}, {"LG_CONFIG_FILE": both, "ZSH_DELTA_LG_CONFIG_FILE": both}):
                ensure(zsh_env(home, tools, env={"CONFIG_DIR": str(comma), **old}) == unset, f"a comma path was listed: {old}")
            comma_home = root / "h,ome"
            (comma_home / OVERLAY[2:]).parent.mkdir(parents=True)
            shutil.copyfile(overlay, comma_home / OVERLAY[2:])
            ensure(zsh_env(comma_home, tools, env=cd) == unset, "a comma in the overlay path was listed")
            ensure(zsh_env(home, tools, env={"CONFIG_DIR": str(root / "none")}) == only, "a missing config dir")
            ensure((user.read_bytes(), user.stat().st_mtime_ns) == before, "env.zsh touched lazygit's config.yml")
            # Once the overlay is gone, the env drops only its own value.
            overlay.unlink()
            ensure(zsh_env(home, tools, env={**cd, "LG_CONFIG_FILE": both, "ZSH_DELTA_LG_CONFIG_FILE": both}) == unset,
                   "a removed overlay stayed listed")
            ensure(zsh_env(home, tools, env={"LG_CONFIG_FILE": "/mine.yml"}) == ("/mine.yml", "<unset>"),
                   "the user's LG_CONFIG_FILE was dropped")
            ensure(not log.exists(), f"env.zsh started lazygit: {log.read_text() if log.exists() else ''}")

    def test_env_finds_config_like_lazygit(self) -> None:
        """env.zsh's pure-zsh search finds the config.yml the installed lazygit reads (its --print-config-dir, in a
    temporary home), for CONFIG_DIR, XDG_CONFIG_HOME (absolute, ~, $HOME, relative, empty), XDG_CONFIG_DIRS,
    the platform defaults and the legacy jesseduffield/lazygit directories. A mismatch means lazygit changed
    its search: update zsh_delta_lazygit_user_config."""
        binary = lazygit_binary()
        if binary is None:
            print("delta: lazygit 0.66 or newer absent, config search comparison not run")
            return
        platform_home = "Library/Application Support" if sys.platform == "darwin" else ".config"
        # (files under the case directory, environment, unexported zsh assignments); H is the home, R the case root.
        cases: list[tuple[list[str], dict[str, str], str]] = [
            ([], {}, ""),
            ([f"H/{platform_home}/lazygit"], {}, ""),
            (["H/.config/lazygit"], {}, ""),
            ([f"H/{platform_home}/lazygit", "H/.config/jesseduffield/lazygit"], {}, ""),
            ([f"H/{platform_home}/jesseduffield/lazygit", "H/.config/jesseduffield/lazygit"], {}, ""),
            (["R/xdg/lazygit", f"H/{platform_home}/lazygit"], {"XDG_CONFIG_HOME": "R/xdg"}, ""),
            ([f"H/{platform_home}/lazygit", "H/.config/lazygit"], {"XDG_CONFIG_HOME": "R/xdg"}, ""),
            (["H/xdg/lazygit"], {"XDG_CONFIG_HOME": "~/xdg"}, ""),
            (["H/xdg/lazygit"], {"XDG_CONFIG_HOME": "$HOME/xdg"}, ""),
            (["H/xdg/lazygit"], {"XDG_CONFIG_HOME": "~xdg"}, ""),
            ([f"H/{platform_home}/lazygit", "rel/lazygit"], {"XDG_CONFIG_HOME": "rel"}, ""),
            ([f"H/{platform_home}/lazygit"], {"XDG_CONFIG_HOME": ""}, ""),
            (["R/xdg/lazygit"], {"XDG_CONFIG_HOME": "R//xdg/./"}, ""),
            (["R/c1/lazygit", "H/c2/lazygit"], {"XDG_CONFIG_DIRS": "rel::~/c2:R/c1"}, ""),
            (["H/.config/lazygit"], {"XDG_CONFIG_DIRS": "R/c1"}, ""),
            (["H/.config/lazygit"], {"XDG_CONFIG_DIRS": "rel"}, ""),
            (["R/c1/jesseduffield/lazygit", f"H/{platform_home}/lazygit"], {"XDG_CONFIG_DIRS": "R/c1"}, ""),
            (["R/cd", f"H/{platform_home}/lazygit"], {"CONFIG_DIR": "R/cd"}, ""),
            ([f"H/{platform_home}/lazygit"], {"CONFIG_DIR": "R/cd/"}, ""),
            ([f"H/{platform_home}/lazygit"], {"CONFIG_DIR": ""}, ""),
            ([f"H/{platform_home}/lazygit"], {}, "CONFIG_DIR=R/cd XDG_CONFIG_HOME=R/xdg"),
            (["link:H/.config/lazygit"], {}, ""),
            (["dangling:" + f"H/{platform_home}/lazygit", "H/.config/lazygit"], {}, ""),
        ]
        for files, variables, setup in cases:
            with tempfile.TemporaryDirectory() as raw:
                root = Path(raw).resolve()
                home, tools = root / "home", root / "bin"
                home.mkdir()
                env_tools(tools)

                def place(text: str) -> str:
                    return text.replace("R/", f"{root}/").replace("H/", f"{home}/")

                for spec in files:
                    kind, _, where = spec.rpartition(":")
                    target = Path(place(where)) if where.startswith(("H/", "R/")) else root / where
                    target.mkdir(parents=True, exist_ok=True)
                    if kind == "link":
                        (root / "real.yml").write_text("{}\n")
                        (target / "config.yml").symlink_to(root / "real.yml")
                    elif kind == "dangling":
                        (target / "config.yml").symlink_to(root / "missing.yml")
                    else:
                        (target / "config.yml").write_text("{}\n")
                variables = {name: place(value) for name, value in variables.items()}
                # lazygit resolves a relative XDG path against nothing (it falls back), so run both in the case root.
                reported = subprocess.run([binary, "--print-config-dir"], env={"HOME": str(home), "PATH": system_path(),
                                          **variables}, cwd=root, capture_output=True, text=True, check=True,
                                          timeout=30).stdout.rstrip("\n")
                expected = f"{reported}/config.yml" if os.path.exists(f"{reported}/config.yml") else ""
                probe = (f"cd {shlex.quote(str(root))}; {place(setup)}; source {shlex.quote(str(ENV_ZSH))}; "
                     'zsh_delta_lazygit_user_config; print -r -- "$?:$REPLY"')
                lines = run_env_zsh(home, tools, probe, variables)
                ensure(lines == [f"0:{expected}"], f"config search {files} {variables} {setup!r}: zsh {lines}, "
                                               f"lazygit {reported!r}")

    def test_startup_modes_list_the_overlay(self) -> None:
        """Login, interactive and agent (bash-compatible zsh -lc) shells and their children list config.yml then the
    overlay, with a CONFIG_DIR from secrets.zsh counted in the first shell."""
        from test_zsh_startup import fixture, run_zsh

        with tempfile.TemporaryDirectory(prefix="delta-startup-") as raw:
            home = Path(raw).resolve()
            env = fixture(home)
            for name in ("LG_CONFIG_FILE", "ZSH_DELTA_LG_CONFIG_FILE", "CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_CONFIG_DIRS"):
                env.pop(name, None)
            lgbin = home / "lgbin"
            executable(lgbin / "lazygit", "#!/bin/sh\nexit 1\n")
            env["PATH"] = f"{lgbin}:{env.get('PATH', system_path())}"
            overlay = home / OVERLAY[2:]
            overlay.parent.mkdir(parents=True)
            shutil.copyfile(ROOT / "delta/.config/delta/lazygit.yml", overlay)
            user = home / "lg config/config.yml"
            user.parent.mkdir()
            user.write_text("{}\n")
            with (home / ".config/zsh/secrets.zsh").open("a") as handle:
                handle.write(f"export CONFIG_DIR={shlex.quote(str(user.parent))}\n")
            both = f"{user},{overlay}"
            probe = 'print -r -- "lg:$LG_CONFIG_FILE"'
            for mode, extra in (("-lc", {}), ("-ic", {}), ("-lic", {}), ("-lc", {"CLAUDECODE": "1"})):
                for command in (probe, f"zsh -lc {shlex.quote(probe)}", f"zsh -ic {shlex.quote(probe)}"):
                    output = run_zsh([mode, command], {**env, **extra})
                    ensure(f"lg:{both}" in output.splitlines(), f"zsh {mode} {extra} {command!r}: {output!r}")

    def test_real_lazygit_reads_the_overlay(self) -> None:
        """The installed lazygit, given the LG_CONFIG_FILE env.zsh computes, renders with the overlay's delta over the
    user's own renderer, keeps the user's other keys, writes neither file, and starts without a config.yml."""
        binary = lazygit_binary()
        if binary is None:
            print("delta: lazygit 0.66 or newer absent, real lazygit check not run")
            return
        with tempfile.TemporaryDirectory() as raw:
            root = Path(raw).resolve()
            home, tools, log = root / "home", root / "bin", root / "calls.log"
            home.mkdir()
            host_tools(tools)
            env_tools(tools)
            executable(tools / "lazygit", f'#!/bin/sh\nexec "{binary}" "$@"\n')
            executable(tools / "delta", FAKE_DELTA)
            executable(tools / "userpager", '#!/bin/sh\necho "userpager $*" >> "$DELTA_LOG"\nexec cat\n')
            overlay = home / OVERLAY[2:]
            overlay.parent.mkdir(parents=True)
            shutil.copyfile(ROOT / "delta/.config/delta/lazygit.yml", overlay)
            repo = root / "repo"
            env = {"HOME": str(home), "PATH": str(tools), "DELTA_LOG": str(log), "TERM": "xterm-256color",
                   "LANG": "C", "LC_ALL": "C", "GIT_CONFIG_NOSYSTEM": "1",
                   "GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.invalid",
                   "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.invalid"}
            for args in (("init", "-q", str(repo)), ("-C", str(repo), "commit", "-q", "--allow-empty", "-m", "init")):
                subprocess.run(["git", *args], env=env, check=True, capture_output=True, timeout=60)
            (repo / "f.txt").write_text("a\n")
            subprocess.run(["git", "-C", str(repo), "add", "f.txt"], env=env, check=True, capture_output=True, timeout=60)
            expect = "--dark --features=theme-dark --paging=never"
            # Without config.yml: only the overlay is listed, and lazygit starts.
            lg_file, _ = zsh_env(home, tools)
            ensure(lg_file == str(overlay), f"LG_CONFIG_FILE without config.yml: {lg_file}")
            status, output = run_lazygit(binary, repo, {**env, "LG_CONFIG_FILE": lg_file}, log, expect)
            ensure(status is None and expect in log.read_text(), f"lazygit with the overlay alone: {status} {output[-400:]!r}")
            log.unlink()
            # With the user's own renderer (current syntax, so lazygit migrates nothing) the overlay still wins.
            config_dir = Path(subprocess.run([binary, "--print-config-dir"], env=env, capture_output=True, text=True,
                                             check=True, timeout=30).stdout.strip())
            ensure(config_dir.is_relative_to(home), f"lazygit config dir outside the temporary home: {config_dir}")
            user = config_dir / "config.yml"
            user.parent.mkdir(parents=True, exist_ok=True)
            user.write_text("gui:\n  showIcons: false\ngit:\n  autoFetch: false\n  diffRenderers:\n"
                        "    - name: mine\n      command: userpager\n")
            before = {path: path.read_bytes() for path in (user, overlay)}
            lg_file, _ = zsh_env(home, tools)
            ensure(lg_file == f"{user},{overlay}", f"LG_CONFIG_FILE with config.yml: {lg_file}")
            status, output = run_lazygit(binary, repo, {**env, "LG_CONFIG_FILE": lg_file}, log, expect)
            calls = log.read_text() if log.exists() else ""
            ensure(status is None and expect in calls and "userpager" not in calls,
                   f"lazygit did not render with the overlay: {status} {calls!r} {output[-400:]!r}")
            ensure({path: path.read_bytes() for path in before} == before, "lazygit rewrote config.yml or the overlay")
            # The reverse order would let the user's renderer win: the order is what makes the overlay apply.
            log.unlink()
            status, output = run_lazygit(binary, repo, {**env, "LG_CONFIG_FILE": f"{overlay},{user}"}, log, "userpager")
            ensure(status is None and "userpager" in log.read_text(), f"lazygit list order: {output[-400:]!r}")

    def test_validator_rejects_loose_pins(self) -> None:
        broken = []
        for mutate in (
            lambda d: d["dependencies"]["delta"]["installers"]["default"].__setitem__("version", "0.22.0"),
            lambda d: d["dependencies"]["delta"].pop("pinned_version"),
            lambda d: d["dependencies"]["delta"]["installers"].__setitem__("brew", {"method": "package", "package": "git-delta"}),
            lambda d: d["dependencies"]["delta"]["installers"]["default"]["urls"].__setitem__(
                "linux-x64", "https://github.com/dandavison/delta/releases/latest/download/delta-x86_64-unknown-linux-gnu.tar.gz"),
            lambda d: d["dependencies"]["delta"]["installers"]["default"]["sha256"].popitem(),
            lambda d: d["components"]["delta"].__setitem__("dependencies", ["git-delta"]),
            lambda d: d["components"]["delta"].pop("installed_marker"),
        ):
            invalid = deepcopy(manifest())
            mutate(invalid)
            broken.append(bool(validate_manifest(invalid)))
        ensure(all(broken), f"invalid delta manifests were accepted: {broken}")


if __name__ == "__main__":
    unittest.main()
