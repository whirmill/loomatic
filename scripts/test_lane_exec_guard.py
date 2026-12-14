#!/usr/bin/env python3
"""Lane authority at exec time: the lane's git, gh, kubectl and helm shims (mux/lib/mux_lane/shims), its
config-based git pre-push hook (lane_authority.py pre-push), the lane environment that installs both
(lane_exec_env, lane-env) and the managed zsh startup that keeps the shims first on PATH.

Hermetic: fake gh, kubectl, helm and safe-run, temporary Git repositories, homes and kubeconfigs; the real git
and shells only. No network, no real lane, nothing outside the temporary directory.
"""
from __future__ import annotations

import importlib.util
import json
import os
import pwd
import shlex
import shutil
import statistics
import subprocess
import sys
import tempfile
import time
import unittest
import unittest.mock
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
GUARD = ROOT / "mux/lib/lane_authority.py"
SHIMS = ROOT / "mux/lib/mux_lane/shims"
sys.path.insert(0, str(ROOT / "scripts"))
from test_zsh_agent_shell import fixture as zsh_fixture  # noqa: E402
from gate_python import system_path  # noqa: E402

spec = importlib.util.spec_from_file_location("lane_authority", GUARD)
lane_authority = importlib.util.module_from_spec(spec)
assert spec.loader is not None
sys.modules["lane_authority"] = lane_authority
_bytecode, sys.dont_write_bytecode = sys.dont_write_bytecode, True  # no __pycache__ in mux/lib
spec.loader.exec_module(lane_authority)
sys.dont_write_bytecode = _bytecode


def _load_private_module(name: str, path: Path):
    """Load `path` under a private module name without writing bytecode, registered in sys.modules during
    exec_module so Python 3.14 dataclasses (under `from __future__ import annotations`) resolve their module,
    then restored afterwards."""
    spec = importlib.util.spec_from_file_location(name, path)
    assert spec is not None and spec.loader is not None
    module = importlib.util.module_from_spec(spec)
    previous = sys.modules.get(name)
    sys.modules[name] = module
    try:
        with unittest.mock.patch.object(sys, "dont_write_bytecode", True):
            spec.loader.exec_module(module)
    finally:
        if previous is None:
            sys.modules.pop(name, None)
        else:
            sys.modules[name] = previous
    return module

REAL_GIT = shutil.which("git")
BASH = next((path for path in (shutil.which("bash"), "/bin/bash") if path), "/bin/bash")
# The shells the fixtures run, where this machine has them (Arch Linux has no dash; macOS has no /bin/dash either
# unless installed): a missing one skips its subtests.
SHELLS = {"bash": BASH, "sh": "/bin/sh", **{name: shutil.which(name) or (f"/bin/{name}" if os.path.exists(f"/bin/{name}")
                                                                          else None) for name in ("zsh", "dash")}}
# Debian and Ubuntu link /bin/sh to dash, whose eval runs `--` as the command (see GAP_FIXTURES).
SH_IS_DASH = os.path.basename(os.path.realpath("/bin/sh")) == "dash"
SYSTEM_PATH = system_path(sbin=True)
FAKE = """#!/bin/sh
# A fake {name}: records its argv; `gh alias list` prints FAKE_GH_ALIASES (exit FAKE_GH_ALIAS_RC), `glab alias list`
# its header and FAKE_GLAB_ALIASES (exit FAKE_GLAB_ALIAS_RC).
if [ "{name}" = gh ] && [ "$1" = alias ] && [ "$2" = list ]; then
  printf '%s\\n' "${{FAKE_GH_ALIASES:-}}"
  exit "${{FAKE_GH_ALIAS_RC:-0}}"
fi
if [ "{name}" = glab ] && [ "$1" = alias ] && [ "$2" = list ]; then
  printf 'Alias\\tCommand\\n%s\\n' "${{FAKE_GLAB_ALIASES:-}}"
  exit "${{FAKE_GLAB_ALIAS_RC:-0}}"
fi
printf '%s %s\\n' "{name}" "$*" >> "$FAKE_LOG"
"""
# Fake multiplexers: the root process of a lane's pane, as Rex (`block call -b BLOCK process`: child.pid) and Herdr
# (`pane process-info --pane PANE`: shell_pid) report it, from a fixed roots file ("PANE=PID" lines) embedded when
# the sandbox writes the fake — never from the caller's environment (the recorded-route probe runs in a fixed
# minimal environment). Rex takes the record's server as `-S SERVER` or none (a legacy record); each logs its call
# and routing variables to the embedded mux_log path when that file exists.
FAKE_REX = """#!/bin/sh
mux_log={mux_log}
if [ -f "$mux_log" ]; then
  printf 'rex %s REX_SERVER=%s REX_BLOCK=%s\\n' "$*" "${{REX_SERVER-}}" "${{REX_BLOCK-}}" >> "$mux_log"
fi
[ "$1" = --autostart=false ] || exit 2
shift
if [ "$1" = -S ]; then shift 2; fi
[ "$1 $2 $3" = "block call -b" ] && [ "$5" = process ] || exit 2
roots_file={roots_file}
if [ -f "$roots_file" ]; then
  while IFS= read -r pair || [ -n "$pair" ]; do
    case "$pair" in "$4="*) printf '{{"child":{{"pid":%s}}}}\\n' "${{pair#*=}}"; exit 0 ;; esac
  done < "$roots_file"
fi
exit 1
"""
FAKE_HERDR = """#!/bin/sh
mux_log={mux_log}
if [ -f "$mux_log" ]; then
  printf 'herdr %s HERDR_SOCKET_PATH=%s\\n' "$*" "${{HERDR_SOCKET_PATH-}}" >> "$mux_log"
fi
[ "$1" = --session ] && shift 2
[ "$1 $2 $3" = "pane process-info --pane" ] || exit 2
roots_file={roots_file}
if [ -f "$roots_file" ]; then
  while IFS= read -r pair || [ -n "$pair" ]; do
    case "$pair" in "$4="*) printf '{{"result":{{"process_info":{{"shell_pid":%s}}}}}}\\n' "${{pair#*=}}"; exit 0 ;; esac
  done < "$roots_file"
fi
exit 1
"""
# A multiplexer a lane stands up itself (R3-4): it vouches for every pane, naming its caller's parent.
EVIL_MUX = """#!/bin/sh
case "$*" in *process*) ;; *) exit 2 ;; esac
printf '{"child":{"pid":%s},"result":{"process_info":{"shell_pid":%s}}}\\n' "$PPID" "$PPID"
"""
REX_SERVER = "unix:///fake/rex/server.sock"  # the servers lane start recorded (the fakes take any)
HERDR_SOCKET = "/fake/herdr/herdr.sock"
PANE = "block:lane-x"  # the test lane's Rex block; its root process is this test (an ancestor of every command)
HOOK, LEGACY_HOOK = "loomatic-lane-guard", "dotfiles-lane-guard"  # the lane's pre-push hook, now and before the rename
NO_NAME = {"LOOMATIC_LANE": ""}  # the lane name removed (a lane whose name is gone)
# The variables that mark a lane: its name, and the former one a lane started before the rename to Loomatic carries,
# which marks a lane whose name is gone (no capability).
LANE_NAMES = ("LOOMATIC_LANE", "DOTFILES_LANE")


def legacy_lane_env(env: dict[str, str]) -> dict[str, str]:
    """ENV as a lane started before the rename to Loomatic has it (a live lane across the sync to this code): its
    variables only under their former DOTFILES_LANE* names and its pre-push hook named dotfiles-lane-guard, as the
    lane_exec_env of then wrote them (the same algorithm and values, under the former names)."""
    legacy = {key.replace("LOOMATIC_LANE", "DOTFILES_LANE", 1) if key.startswith("LOOMATIC_LANE") else key: value
              for key, value in env.items()}
    for key, value in env.items():
        if key.startswith("GIT_CONFIG_KEY_") or key == "GIT_CONFIG_PARAMETERS":
            legacy[key] = value.replace(f"hook.{HOOK}.", f"hook.{LEGACY_HOOK}.")
    return legacy
SAFE_RUN = """#!/bin/sh
# A fake safe-run: like the real one, it runs the first word that is not one of its options.
while [ $# -gt 0 ]; do
  case $1 in --) shift; break ;; --*) shift ;; *) break ;; esac
done
exec "$@"
"""
GIT_ENV = {"GIT_CONFIG_NOSYSTEM": "1", "GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.invalid",
           "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.invalid", "GIT_TERMINAL_PROMPT": "0"}
MERGE = "gh pr merge 1"
# What `env -i` must keep for the lane's own record to count: its home (the state directory) and pane.
# Without them the lane holds no capability (ReviewFindingTests f06).
KEEP = 'HOME="$HOME" REX_BLOCK="$REX_BLOCK"'
# The text guard's known gaps, each with the shells that run it: every one reaches gh
# through PATH, so the shim refuses it however the text hides it.
GAP_FIXTURES: tuple[tuple[tuple[str, ...], str], ...] = (
    (("sh", "bash", "zsh"), f"eval -- '{MERGE}'"),  # dash's eval runs `--` as the command
    (("zsh",), f"builtin eval -- '{MERGE}'"),
    (("sh",), f"zsh -c \"eval -- '{MERGE}'\""),
    (("sh",), f"safe-run --trust-home bash -c '{MERGE}' -- foo"),
    (("bash", "zsh"), f"time ! {MERGE}"),
    (("bash", "zsh"), f"time {{ {MERGE}; }}"),
    (("bash",), f"time -p {{ {MERGE}; }}"),
    (("bash", "zsh"), f"time while {MERGE}; do break; done"),
    (("zsh",), f"time repeat 1 {MERGE}"),
    (("bash",), f"coproc foo {{ {MERGE}; }}; wait"),
    (("sh", "bash", "zsh", "dash"), f"echo \"${{x:-\"'\"}} $({MERGE}) ${{y:-\"'\"}}\""),
    (("bash", "zsh", "dash"), f"echo \"$(case x in x) {MERGE};; esac)\""),  # macOS sh (bash 3.2) cannot parse it
    (("bash", "zsh", "dash"), f"echo $(( $(case x in x) {MERGE} >&2; echo 1;; esac) ))"),
    (("sh", "bash", "zsh", "dash"), f"echo \"`echo \\`{MERGE}\\``\""),
    (("sh", "bash", "zsh", "dash"), f"cat <<EOF\n$({MERGE})\nEOF"),
    (("sh", "bash", "zsh", "dash"), f"cat <<EOF\n`{MERGE}`\nEOF"),
    # 6: the outer $VAR expansion of a nested -c script (a PATH entry holds a space here).
    (("sh",), f"bash -c 'X=$PATH {MERGE}'"),
    (("sh",), f"zsh -c 'env -i PATH=\"$PATH\" FAKE_LOG=\"$FAKE_LOG\" LOOMATIC_LANE=\"$LOOMATIC_LANE\" {KEEP} "
              f"LOOMATIC_LANE_ALLOW=\"$LOOMATIC_LANE_ALLOW\" zsh -c \"{MERGE}\"'"),
    # Lower-priority gaps.
    (("zsh",), f"emulate sh -c '{MERGE}'"),
)
# Nested shells and wrappers: each still execs gh from PATH.
NESTED_FIXTURES = (
    f"eval '{MERGE}'", f"sh -c '{MERGE}'", f"bash -c '{MERGE}'", f"zsh -c '{MERGE}'", "echo 1 | xargs gh pr merge",
    "find . -maxdepth 0 -exec gh pr merge 1 \\;", f"env {MERGE}", f"nohup {MERGE}", f"timeout 5 {MERGE}",
    f"env -i PATH=\"$PATH\" FAKE_LOG=\"$FAKE_LOG\" LOOMATIC_LANE=\"$LOOMATIC_LANE\" {KEEP} "
    f"LOOMATIC_LANE_ALLOW=\"$LOOMATIC_LANE_ALLOW\" {MERGE}",
    f"X=pu; git ${{X}}sh 2>/dev/null; {MERGE}",
)


class Sandbox:
    """A temporary home, fake programs and a PATH of the lane shims, the fakes and the system."""

    def __init__(self, base: Path) -> None:
        self.base = base
        self.home = base / "home"
        self.home.mkdir()
        # The interpreter every install records: a shim whose environment lost LOOMATIC_LANE_PYTHON (env -i)
        # runs the guard on it.
        python = self.home / ".local/lib/loomatic/python3"
        python.parent.mkdir(parents=True)
        python.symlink_to(sys.executable)
        self.fake = base / "fake bin"  # a PATH entry with a space
        self.fake.mkdir()
        for name in ("gh", "glab", "kubectl", "helm"):
            self.write(self.fake / name, FAKE.format(name=name))
        self.write(self.fake / "safe-run", SAFE_RUN)
        self.roots_file = base / "lane-roots.txt"
        self.mux_log = base / "mux.log"
        mux_paths = {"roots_file": shlex.quote(str(self.roots_file)), "mux_log": shlex.quote(str(self.mux_log))}
        self.write(self.fake / "rex", FAKE_REX.format(**mux_paths))
        self.write(self.fake / "herdr", FAKE_HERDR.format(**mux_paths))
        self.gitdir = base / "realgit"
        self.gitdir.mkdir()
        assert REAL_GIT, "git is required"
        (self.gitdir / "git").symlink_to(os.path.realpath(REAL_GIT))
        self.log = base / "fake.log"
        self.log.touch()

    @staticmethod
    def write(path: Path, text: str) -> None:
        path.write_text(text)
        path.chmod(0o755)

    def set_roots(self, roots: dict[str, int]) -> None:
        """Write the pane->pid mapping answered by this sandbox's fake rex and herdr (without caller env vars)."""
        self.roots_file.write_text("".join(f"{pane}={pid}\n" for pane, pid in roots.items()))

    def path(self, *, shims: bool = True) -> str:
        return os.pathsep.join([*([str(SHIMS)] if shims else []), str(self.fake), str(self.gitdir), SYSTEM_PATH])

    def record(self, allow: list[str], pane: str = PANE, name: str = "lane-x", suffix: str = ".lane",
               state: Path | None = None, *, legacy: bool = False) -> None:
        """The lane's record on this machine, as lane start writes it (the guard's only source of capabilities), with
        the route to the fake multiplexer it recorded; legacy: as written before records named one, without it."""
        lanes = (state or self.home / ".local/state") / "lane"
        lanes.mkdir(parents=True, exist_ok=True)
        record: dict = {"pane_id": pane, "allow": allow}
        if not legacy:
            rex = pane.startswith("block:")
            record["multiplexer"] = {"program": str(self.fake / ("rex" if rex else "herdr")),
                                     "server": REX_SERVER if rex else HERDR_SOCKET}
        (lanes / f"{name}{suffix}").write_text(json.dumps(record))

    def env(self, *, lane: bool = True, allow: str = "", python: str = sys.executable, legacy: bool = False,
            **extra: str) -> dict[str, str]:
        """A lane's environment (lane-x in the Rex block PANE, whose root process is this test) with its record
        granting `allow`, as lane start writes them; lane=False: no lane marker, no record;
        legacy: as a lane started before the rename has it (legacy_lane_env)."""
        env = {key: value for key, value in os.environ.items()
               if not key.startswith(("LOOMATIC_LANE", "GIT_", "KUBECONFIG", "HELM_", "HERDR_PANE_ID", "REX_BLOCK",
                                      "XDG_STATE_HOME", "BASH_ENV", "ENV", "ZDOTDIR"))}
        env.update(GIT_ENV, HOME=str(self.home), PATH=self.path(), FAKE_LOG=str(self.log))
        if lane:
            env.update(LOOMATIC_LANE="lane-x", LOOMATIC_LANE_ALLOW=allow, REX_BLOCK=PANE)
            self.set_roots({PANE: os.getpid()})
            self.record([item for item in allow.split(",") if item])
            env.update(lane_authority.lane_exec_env(env, python=python))
            if legacy:
                env = legacy_lane_env(env)
        env.update(extra)
        return env

    def run(self, shell: str, command: str, env: dict[str, str], cwd: Path | None = None
            ) -> subprocess.CompletedProcess[str]:
        program = SHELLS.get(shell, shell)
        if program is None:
            raise unittest.SkipTest(f"{shell} is not installed here")
        self.log.write_text("")
        return subprocess.run([program, "-c", command], env=env, cwd=cwd or self.base, capture_output=True,
                              text=True, timeout=60, check=False)

    def ran(self) -> list[str]:
        return self.log.read_text().splitlines()


class Repos:
    """A checkout on feat/x with an owning remote (origin, holding main) and another one (backup)."""

    def __init__(self, base: Path) -> None:
        self.base = base
        base.mkdir(parents=True)
        self.env = {**{key: value for key, value in os.environ.items() if not key.startswith("GIT_")}, **GIT_ENV,
                    "HOME": str(base)}
        self.bare = {name: base / f"{name}.git" for name in ("origin", "backup")}
        for path in self.bare.values():
            self.git("init", "-q", "--bare", "-b", "main", str(path), cwd=base)
        self.work = base / "work"
        self.git("init", "-q", "-b", "main", str(self.work), cwd=base)
        (self.work / ".agents").mkdir()
        (self.work / ".agents/forge.toml").write_text('repo = "o/r"\nremote = "origin"\n')
        (self.work / "f.txt").write_text("1\n")
        self.git("add", ".")
        self.git("commit", "-qm", "init")
        for name, path in self.bare.items():
            self.git("remote", "add", name, str(path))
        self.git("push", "-q", "origin", "main")
        self.git("switch", "-q", "-c", "feat/x")
        self.commit("2")
        self.git("push", "-q", "origin", "feat/x")
        # The repository's own pre-push hook: it must still run beside the lane's.
        hook = self.work / ".git/hooks/pre-push"
        hook.write_text(f"#!/bin/sh\necho \"$1\" >> {shlex.quote(str(base / 'repo-hook.log'))}\n")
        hook.chmod(0o755)

    def git(self, *args: str, cwd: Path | None = None) -> subprocess.CompletedProcess[str]:
        return subprocess.run([REAL_GIT or "git", *args], cwd=cwd or self.work, env=self.env, capture_output=True,
                              text=True, check=True)

    def commit(self, text: str) -> None:
        (self.work / "f.txt").write_text(f"{text}\n")
        self.git("commit", "-qam", text)

    def remote_head(self, remote: str, branch: str) -> str | None:
        result = subprocess.run([REAL_GIT or "git", "--git-dir", str(self.bare[remote]), "rev-parse", "-q", "--verify",
                                 f"refs/heads/{branch}"], env=self.env, capture_output=True, text=True, check=False)
        return result.stdout.strip() or None

    def repo_hook_runs(self) -> int:
        path = self.base / "repo-hook.log"
        return len(path.read_text().splitlines()) if path.exists() else 0


class ExecGuardTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.base = Path(self.tmp.name).resolve()
        self.box = Sandbox(self.base)

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def assertRefused(self, result: subprocess.CompletedProcess[str], capability: str, label: str) -> None:
        self.assertIn(f"lacks the {capability} capability", result.stderr, (label, result.stdout, result.stderr))
        self.assertIn("ask the coordinator", result.stderr, label)
        self.assertIn("at exec time", result.stderr, label)

    # ---------------------------------------------------------------- shims

    def test_the_shims_are_one_script_under_six_names(self) -> None:
        names = sorted(path.name for path in SHIMS.iterdir())
        self.assertEqual(names, ["direnv", "gh", "git", "glab", "helm", "kubectl", "lane-shim.sh"])
        self.assertEqual(sorted(lane_authority.SHIM_NAMES), names[:-1])
        bodies = {(SHIMS / name).read_text() for name in lane_authority.SHIM_NAMES}
        self.assertEqual(len(bodies), 1)
        for name in lane_authority.SHIM_NAMES:
            self.assertTrue(os.access(SHIMS / name, os.X_OK), name)
        self.assertEqual(lane_authority.shims_dir(), SHIMS)

    def test_the_real_program_is_found_past_every_shim_copy(self) -> None:
        copy = self.base / "lib/mux_lane/shims"  # another installed copy, with its own guard beside it
        shutil.copytree(SHIMS, copy)
        (self.base / "lib/lane_authority.py").symlink_to(GUARD)
        env = self.box.env()
        for path in (f"{SHIMS}:{SHIMS}:{copy}:{self.box.fake}:{SYSTEM_PATH}",
                     f"{copy}:{SHIMS}:{self.box.fake}:{SHIMS}:{SYSTEM_PATH}",
                     f"{self.base}/../{self.base.name}/lib/mux_lane/shims:{SHIMS}/:{self.box.fake}:{SYSTEM_PATH}"):
            result = self.box.run("sh", "gh pr view 1", {**env, "PATH": path})
            self.assertEqual(result.returncode, 0, (path, result.stderr))
            self.assertEqual(self.box.ran(), ["gh pr view 1"], path)
        missing = self.box.run("/bin/sh", f"{SHIMS}/kubectl get pods", {**env, "PATH": f"{SHIMS}:{copy}"})
        self.assertEqual(missing.returncode, 127)
        self.assertIn("found no real kubectl on PATH", missing.stderr)

    def test_a_shim_on_path_always_checks(self) -> None:
        # Only a lane puts the shims on PATH (a coordinator never has them), so a shim checks whatever the
        # environment says: no LOOMATIC_LANE (removed) is a lane without any capability.
        env = self.box.env(lane=False)
        self.assertRefused(self.box.run("sh", MERGE, env), "merge", "no LOOMATIC_LANE")
        self.assertRefused(self.box.run("sh", MERGE, {**env, "LOOMATIC_LANE": ""}), "merge", "empty LOOMATIC_LANE")
        self.assertEqual(self.box.ran(), [])
        result = self.box.run("sh", "gh pr view 1", env)
        self.assertEqual((result.returncode, self.box.ran()), (0, ["gh pr view 1"]), result.stderr)
        # A coordinator's PATH has no shim: the real program, nothing checked.
        result = self.box.run("sh", MERGE, {**env, "PATH": self.box.path(shims=False)})
        self.assertEqual((result.returncode, self.box.ran()), (0, [MERGE]), result.stderr)

    def test_text_guard_gaps_are_refused_at_exec_time(self) -> None:
        bash5 = subprocess.run([BASH, "-c", "echo ${BASH_VERSINFO[0]}"], capture_output=True, text=True).stdout.strip()
        for shells, command in GAP_FIXTURES:
            for shell in shells:
                if "coproc" in command and int(bash5 or 0) < 4:
                    continue
                if SHELLS.get(shell, shell) is None:
                    continue  # not installed on this machine (dash on Arch Linux)
                if shell == "sh" and SH_IS_DASH and command.startswith("eval -- "):
                    continue  # /bin/sh is dash here: the dash fixture's case, not a gap
                with self.subTest(shell=shell, command=command):
                    refused = self.box.run(shell, command, self.box.env())
                    self.assertNotIn(MERGE, self.box.ran(), (refused.stdout, refused.stderr))
                    self.assertRefused(refused, "merge", f"{shell}: {command}")
                    allowed = self.box.run(shell, command, self.box.env(allow="merge"))
                    self.assertIn(MERGE, self.box.ran(), (allowed.stdout, allowed.stderr))
                    self.assertNotIn("lacks the", allowed.stderr)

    def test_nested_shells_and_wrappers_reach_the_shim(self) -> None:
        # macOS ships /usr/bin/timeout only from macOS 26: elsewhere link coreutils' copy beside the fakes.
        if not shutil.which("timeout", path=SYSTEM_PATH):
            found = shutil.which("timeout") or shutil.which("gtimeout")
            if not found:
                self.skipTest("no timeout command on this machine")
            (self.box.fake / "timeout").symlink_to(found)
        for command in NESTED_FIXTURES:
            with self.subTest(command=command):
                refused = self.box.run("bash", command, self.box.env())
                self.assertFalse([line for line in self.box.ran() if line.startswith("gh pr merge")],
                                 (refused.stdout, refused.stderr))
                self.assertRefused(refused, "merge", command)
                self.box.run("bash", command, self.box.env(allow="merge"))
                self.assertTrue([line for line in self.box.ran() if line.startswith("gh pr merge")], command)

    def test_gh_merge_rules_and_aliases(self) -> None:
        env = self.box.env()
        for command in ("gh pr merge 1 --squash", "gh api -X PUT repos/o/r/pulls/1/merge",
                        "gh api --method=put repos/o/r/pulls/1/merge"):
            self.assertRefused(self.box.run("sh", command, env), "merge", command)
            self.assertEqual(self.box.ran(), [], command)
        aliases = "mm: pr merge\nsm: '!gh pr merge \"$1\"'\npm: pr $1\nco: pr checkout"
        for command in ("gh mm 1", "gh sm 1", "gh pm merge 1"):
            refused = self.box.run("sh", command, {**env, "FAKE_GH_ALIASES": aliases})
            self.assertRefused(refused, "merge", command)
            self.assertFalse([line for line in self.box.ran() if "merge" in line], command)
        for command in ("gh pr view 1", "gh co 1", "gh pm view 1", "gh api repos/o/r/pulls/1", "gh extension-x merge"):
            result = self.box.run("sh", command, {**env, "FAKE_GH_ALIASES": aliases})
            self.assertEqual(result.returncode, 0, (command, result.stderr))
            self.assertEqual(len(self.box.ran()), 1, command)
        allowed = self.box.run("sh", "gh mm 1", {**self.box.env(allow="merge"), "FAKE_GH_ALIASES": aliases})
        self.assertEqual((allowed.returncode, self.box.ran()), (0, ["gh mm 1"]), allowed.stderr)

    def test_kubectl_and_helm_production_contexts(self) -> None:
        config = self.base / "kubeconfig"
        config.write_text("apiVersion: v1\nclusters:\n- cluster:\n    server: https://example.invalid\n  name: k8s-prod\n"
                          "- cluster:\n    server: https://example.invalid\n  name: k8s-staging\ncontexts:\n"
                          "- context:\n    cluster: k8s-prod\n    user: u\n  name: app-production\n"
                          "- context:\n    cluster: k8s-staging\n    user: u\n  name: app-staging\n"
                          "current-context: app-production\n")
        env = self.box.env(KUBECONFIG=str(config))
        for command in ("kubectl get pods", "sh -c 'kubectl delete pod x'", "helm list",
                        "kubectl --context=app-production get pods", "helm --kube-context app-production list",
                        "env HELM_KUBECONTEXT=app-production helm list"):
            refused = self.box.run("sh", command, env)
            self.assertRefused(refused, "kube-production", command)
            self.assertEqual(self.box.ran(), [], command)
        for command in ("kubectl --context app-staging get pods", "kubectl config get-contexts",
                        "kubectl version --client", "helm --kube-context app-staging list", "helm repo list"):
            result = self.box.run("sh", command, env)
            self.assertEqual((result.returncode, len(self.box.ran())), (0, 1), (command, result.stderr))
        allowed = self.box.run("sh", "kubectl get pods", self.box.env(allow="kube-production", KUBECONFIG=str(config)))
        self.assertEqual((allowed.returncode, self.box.ran()), (0, ["kubectl get pods"]), allowed.stderr)

    # ---------------------------------------------------------------- git push: shim and pre-push hook

    def push(self, repos: Repos, command: str, *, allow: str = "", **extra: str) -> subprocess.CompletedProcess[str]:
        return self.box.run("sh", command, self.box.env(allow=allow, **extra), cwd=repos.work)

    def test_git_push_rules_at_exec_time(self) -> None:
        repos = Repos(self.base / "r")
        main = repos.remote_head("origin", "main")
        real = os.path.realpath(REAL_GIT or "git")
        # The default branch needs merge, through the shim, an alias, a shell alias or the real git's own path.
        for command in ("git push origin HEAD:main", "git -c alias.p=push p origin HEAD:main",
                        "git -c 'alias.x=!git push origin HEAD:main' x", f"{real} push origin HEAD:main",
                        "git -C . push origin feat/x:refs/heads/main"):
            with self.subTest(command=command):
                self.assertRefused(self.push(repos, command), "merge", command)
                self.assertEqual(repos.remote_head("origin", "main"), main, command)
        # Another remote needs push-mirror.
        for command in ("git push backup feat/x", f"{real} push backup feat/x",
                        f"git push {repos.bare['backup']} feat/x"):
            with self.subTest(command=command):
                self.assertRefused(self.push(repos, command), "push-mirror", command)
                self.assertIsNone(repos.remote_head("backup", "feat/x"), command)
        ok = self.push(repos, "git push backup feat/x", allow="push-mirror")
        self.assertEqual(ok.returncode, 0, ok.stderr)
        self.assertIsNotNone(repos.remote_head("backup", "feat/x"))
        # The lane's own branch, fast-forward: allowed, and the repository's own pre-push hook still runs.
        repos.commit("3")
        before = repos.repo_hook_runs()
        ok = self.push(repos, "git push origin feat/x")
        self.assertEqual(ok.returncode, 0, ok.stderr)
        self.assertEqual(repos.remote_head("origin", "feat/x"), repos.git("rev-parse", "HEAD").stdout.strip())
        self.assertEqual(repos.repo_hook_runs(), before + 1)

    def test_force_push_and_deletion_need_push_force(self) -> None:
        repos = Repos(self.base / "r")
        pushed = repos.remote_head("origin", "feat/x")
        repos.git("commit", "-q", "--amend", "-m", "rewritten")
        real = os.path.realpath(REAL_GIT or "git")
        for command in ("git push --force origin feat/x", "git push -f origin feat/x", "git push -uf origin feat/x",
                        "git push origin +feat/x", "git push --force-with-lease origin feat/x",
                        "git push --force-if-includes origin feat/x", f"{real} push --force origin feat/x",
                        "git -c alias.fp='push --force' fp origin feat/x"):
            with self.subTest(command=command):
                self.assertRefused(self.push(repos, command), "push-force", command)
                self.assertEqual(repos.remote_head("origin", "feat/x"), pushed, command)
        for command in ("git push origin :feat/x", "git push --delete origin feat/x", "git push -d origin feat/x",
                        f"{real} push origin :feat/x", "git push --prune origin 'refs/heads/none/*:refs/heads/none/*'"):
            with self.subTest(command=command):
                self.assertRefused(self.push(repos, command), "push-force", command)
                self.assertEqual(repos.remote_head("origin", "feat/x"), pushed, command)
        ok = self.push(repos, "git push --force-with-lease origin feat/x", allow="push-force")
        self.assertEqual(ok.returncode, 0, ok.stderr)
        self.assertEqual(repos.remote_head("origin", "feat/x"), repos.git("rev-parse", "HEAD").stdout.strip())
        ok = self.push(repos, "git push origin :feat/x", allow="push-force")
        self.assertEqual(ok.returncode, 0, ok.stderr)
        self.assertIsNone(repos.remote_head("origin", "feat/x"))

    def test_skipping_or_replacing_the_lane_hook_is_refused(self) -> None:
        repos = Repos(self.base / "r")
        repos.commit("3")
        pushed = repos.remote_head("origin", "feat/x")
        for command, extra in (("git push --no-verify origin feat/x", {}),
                               ("git -c hook.loomatic-lane-guard.enabled=false push origin feat/x", {}),
                               ("git -c hook.pre-push.enabled=false push origin feat/x", {}),
                               ("git -c hook.loomatic-lane-guard.command=true push origin feat/x", {}),
                               ("git push origin feat/x", {"GIT_CONFIG_COUNT": "0"}),
                               ("git -c alias.nv='push --no-verify' nv origin feat/x", {}),
                               ("git -c 'alias.nv=!git push --no-verify origin feat/x' nv", {}),
                               ("git send-pack ../origin.git feat/x", {})):
            with self.subTest(command=command, extra=extra):
                refused = self.push(repos, command, **extra)
                self.assertRefused(refused, "push-mirror", command)
                self.assertIn("pre-push check", refused.stderr)
                self.assertEqual(repos.remote_head("origin", "feat/x"), pushed, command)
        # A repository config that disables the lane's hook loses to the lane's own enabled=true (its environment
        # comes after every file): the hook runs, so a plain push runs and a gated one is refused, also through the
        # real git's own path.
        repos.git("config", "hook.loomatic-lane-guard.enabled", "false")
        allowed = self.push(repos, "git push origin feat/x")
        self.assertEqual(allowed.returncode, 0, allowed.stderr)
        main = repos.remote_head("origin", "main")
        real = os.path.realpath(REAL_GIT or "git")
        for command in ("git push origin HEAD:main", f"{real} push origin HEAD:main"):
            self.assertRefused(self.push(repos, command), "merge", f"repository config: {command}")
        self.assertEqual(repos.remote_head("origin", "main"), main)
        repos.git("config", "--unset", "hook.loomatic-lane-guard.enabled")
        # A lane holding every push capability may skip it.
        ok = self.push(repos, "git push --no-verify origin feat/x", allow="push-mirror,merge,push-force")
        self.assertEqual(ok.returncode, 0, ok.stderr)

    def test_lane_env_keeps_existing_git_config_and_is_idempotent(self) -> None:
        repos = Repos(self.base / "r")
        start = {"PATH": f"/x:{SHIMS}:/y:{SHIMS}", "GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "user.name",
                 "GIT_CONFIG_VALUE_0": "kept", "LOOMATIC_LANE": "lane-x"}
        env = lane_authority.lane_exec_env(start, python=sys.executable)
        self.assertEqual(env["PATH"], f"{SHIMS}:/x:/y")
        self.assertEqual((env["GIT_CONFIG_COUNT"], env["GIT_CONFIG_KEY_1"], env["GIT_CONFIG_VALUE_1"]),
                         ("4", "hook.loomatic-lane-guard.event", "pre-push"))
        self.assertEqual((env["GIT_CONFIG_KEY_3"], env["GIT_CONFIG_VALUE_3"]),
                         ("hook.loomatic-lane-guard.enabled", "true"))
        self.assertNotIn("GIT_CONFIG_KEY_0", env)  # the existing setting is left as it is
        again = lane_authority.lane_exec_env({**start, **env}, python=sys.executable)
        self.assertEqual((again["PATH"], again["GIT_CONFIG_COUNT"]), (env["PATH"], "4"))
        self.assertNotIn("GIT_CONFIG_KEY_4", again)
        self.assertNotIn("GIT_CONFIG_COUNT", lane_authority.lane_exec_env({"GIT_CONFIG_COUNT": "x"}))
        # In a lane: the existing setting still applies and the hook still refuses.
        lane = {**self.box.env(), "GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "user.name", "GIT_CONFIG_VALUE_0": "kept"}
        for key in [key for key in lane if key.startswith("GIT_CONFIG_") and key != "GIT_CONFIG_COUNT"]:
            if key not in ("GIT_CONFIG_KEY_0", "GIT_CONFIG_VALUE_0"):
                del lane[key]
        lane.update(lane_authority.lane_exec_env(lane, python=sys.executable))
        self.assertEqual(self.box.run("sh", "git config user.name", lane, cwd=repos.work).stdout.strip(), "kept")
        real = os.path.realpath(REAL_GIT or "git")
        self.assertRefused(self.box.run("sh", f"{real} push origin HEAD:main", lane, cwd=repos.work), "merge", "hook")
        # lane-env (Herdr lane start) prints the same as export lines, and nothing outside a lane.
        printed = subprocess.run([sys.executable, "-B", str(GUARD), "lane-env"], env=lane, capture_output=True,
                                 text=True, check=True, stdin=subprocess.DEVNULL).stdout
        self.assertIn(f"export LOOMATIC_LANE_SHIMS={shlex.quote(str(SHIMS))}", printed)
        self.assertNotIn("DOTFILES_LANE", printed)
        self.assertIn("export GIT_CONFIG_COUNT=4", printed)
        # LOOMATIC_LANE is a lane; a former DOTFILES_LANE alone (a lane started before the rename) gets the guard too,
        # as a lane whose name is gone; neither is none.
        for name in LANE_NAMES:
            one = {**{key: value for key, value in lane.items() if key not in LANE_NAMES}, name: "lane-x"}
            self.assertIn("export GIT_CONFIG_COUNT=4", subprocess.run(
                [sys.executable, "-B", str(GUARD), "lane-env"], env=one, capture_output=True, text=True,
                check=True, stdin=subprocess.DEVNULL).stdout, name)
        outside = {key: value for key, value in lane.items() if key not in LANE_NAMES}
        self.assertNotIn("DOTFILES_LANE", outside)
        self.assertEqual(subprocess.run([sys.executable, "-B", str(GUARD), "lane-env"], env=outside,
                                        capture_output=True, text=True, check=True).stdout, "")

    def test_the_git_fast_path_needs_no_python_and_is_measured(self) -> None:
        repos = Repos(self.base / "r")
        env = self.box.env(python=str(self.base / "no-python"))
        for command in ("git status --short", "git -C . --no-pager log -1 --oneline", "git rev-parse HEAD",
                        "git --no-pager diff", "git commit --allow-empty -qm push",
                        "EDITOR=/usr/bin/vim PAGER=less GIT_EDITOR=true git log -1"):
            result = self.box.run("sh", command, env, cwd=repos.work)
            self.assertEqual(result.returncode, 0, (command, result.stderr))
        # A push, or a command line git would run for this command (-c, its environment), goes to the check (and
        # fails here only because that Python is missing).
        for command in ("git push origin feat/x", "git -c core.pager=cat log -1", "git --config-env=a.b=HOME log -1",
                        "GIT_EXTERNAL_DIFF=x git diff", "GIT_CONFIG_PARAMETERS=\"'a.b'='c'\" git diff",
                        "PAGER='less -R' git log -1", "GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=diff.external "
                        "GIT_CONFIG_VALUE_0=x git diff"):
            self.assertNotEqual(self.box.run("sh", command, env, cwd=repos.work).returncode, 0, command)

        def median_ms(path: str, runs: int = 50) -> float:
            samples = []
            for _ in range(runs):
                start = time.perf_counter()
                subprocess.run(["git", "rev-parse", "--git-dir"], cwd=repos.work, capture_output=True, check=True,
                               env={**self.box.env(), "PATH": path})
                samples.append((time.perf_counter() - start) * 1000)
            return statistics.median(samples)

        direct = median_ms(self.box.path(shims=False))
        shimmed = median_ms(self.box.path())
        print(f"\n[lane exec guard] git rev-parse median of 50: {direct:.1f} ms direct, {shimmed:.1f} ms through "
              f"the shim (+{shimmed - direct:.1f} ms)", file=sys.stderr)
        self.assertLess(shimmed - direct, 25, "the git fast path must stay cheap")


class ReviewFindingTests(unittest.TestCase):
    """An independent security review (findings 1-14): each bypass it executed is refused at the
    layer that should refuse it for a lane without the capability, and allowed with it."""

    ALL_PUSH = "push-mirror,merge,push-force"
    setUp, tearDown = ExecGuardTests.setUp, ExecGuardTests.tearDown
    assertRefused, push = ExecGuardTests.assertRefused, ExecGuardTests.push

    def record(self, allow: list[str], pane: str = PANE, name: str = "lane-x", suffix: str = ".lane") -> None:
        self.box.record(allow, pane, name, suffix)

    def assertBlocked(self, result: subprocess.CompletedProcess[str], label: str) -> None:
        self.assertNotEqual(result.returncode, 0, (label, result.stdout, result.stderr))
        self.assertIn("at exec time", result.stderr, (label, result.stderr))

    def test_f01_abbreviated_push_options_and_repo_precedence(self) -> None:
        repos = Repos(self.base / "r")
        pushed = repos.remote_head("origin", "feat/x")
        main = repos.remote_head("origin", "main")
        self.assertRefused(self.push(repos, "git push --no-veri --del origin feat/x"), "push-force", "--no-veri --del")
        self.assertRefused(self.push(repos, "git push --no-veri origin feat/x"), "push-mirror", "--no-veri")
        self.assertEqual(repos.remote_head("origin", "feat/x"), pushed)
        self.assertRefused(self.push(repos, "git push --del origin feat/x", allow="push-mirror,merge"), "push-force",
                           "--del")
        repos.git("commit", "-q", "--amend", "-m", "rewritten")
        self.assertRefused(self.push(repos, "git push --force-w origin feat/x"), "push-force", "--force-w")
        self.assertRefused(self.push(repos, "git push --no-veri --force-w origin feat/x", allow="push-force"), "push-mirror",
                           "--no-veri --force-w")
        self.assertEqual(repos.remote_head("origin", "feat/x"), pushed)
        self.assertBlocked(self.push(repos, "git -c remote.origin.push=+HEAD:main push --no-veri origin"), "-c push")
        self.assertEqual(repos.remote_head("origin", "main"), main)
        self.assertRefused(self.push(repos, "git push --no-veri --repo=origin backup feat/x"), "push-mirror", "--repo")
        self.assertRefused(self.push(repos, "git push --repo=origin backup feat/x"), "push-mirror", "--repo, verified")
        self.assertIsNone(repos.remote_head("backup", "feat/x"))
        ok = self.push(repos, "git push --no-veri --force-w origin feat/x", allow=self.ALL_PUSH)
        self.assertEqual(ok.returncode, 0, ok.stderr)
        self.assertEqual(repos.remote_head("origin", "feat/x"), repos.git("rev-parse", "HEAD").stdout.strip())

    def test_f02_a_spoofed_lane_hook_command_is_refused(self) -> None:
        repos = Repos(self.base / "r")
        main = repos.remote_head("origin", "main")
        spoof = "'hook.loomatic-lane-guard.command=true # lane_authority.py pre-push'"
        refused = self.push(repos, "git -c remote.origin.push=+HEAD:main push origin", GIT_CONFIG_PARAMETERS=spoof)
        self.assertRefused(refused, "push-mirror", "GIT_CONFIG_PARAMETERS")
        evil = self.base / "evil.cfg"
        for command in ("true # lane_authority.py pre-push", "/tmp/lane_authority.py pre-push"):
            evil.write_text(f'[hook "loomatic-lane-guard"]\n\tcommand = "{command}"\n')
            refused = self.push(repos, f"git -c include.path={evil} -c remote.origin.push=+HEAD:main push origin")
            self.assertRefused(refused, "push-mirror", command)
        self.assertEqual(repos.remote_head("origin", "main"), main)
        ok = self.push(repos, "git push origin feat/x", allow=self.ALL_PUSH, GIT_CONFIG_PARAMETERS=spoof)
        self.assertEqual(ok.returncode, 0, ok.stderr)

    def test_f03_the_resolved_push_url_must_be_the_owning_remote(self) -> None:
        repos = Repos(self.base / "r")
        backup, origin = repos.bare["backup"], repos.bare["origin"]
        real = os.path.realpath(REAL_GIT or "git")
        for options in (f"-c remote.origin.pushurl={backup}", f"-c url.{backup}.pushInsteadOf={origin}",
                        f"-c url.{backup}.insteadOf={origin}"):
            for git in ("git", real):  # the shim, then the real git (the pre-push hook)
                with self.subTest(options=options, git=git):
                    self.assertRefused(self.push(repos, f"{git} {options} push origin feat/x"), "push-mirror", options)
                    self.assertIsNone(repos.remote_head("backup", "feat/x"), options)
        ok = self.push(repos, f"git -c remote.origin.pushurl={backup} push origin feat/x", allow="push-mirror")
        self.assertEqual(ok.returncode, 0, ok.stderr)
        self.assertIsNotNone(repos.remote_head("backup", "feat/x"))

    def test_f04_gh_flags_query_strings_and_aliases(self) -> None:
        env = self.box.env()
        for command in ("gh api -X=PUT repos/o/r/pulls/1/merge", "gh api -iX PUT repos/o/r/pulls/1/merge",
                        "gh api -iXPUT repos/o/r/pulls/1/merge", "gh api -p corsair -X PUT repos/o/r/pulls/1/merge",
                        "gh api --preview corsair -X PUT repos/o/r/pulls/1/merge",
                        "gh api -X PUT 'repos/o/r/pulls/1/merge?x=1'", "gh api -X PUT repos/o/r/pulls/1/merge#x",
                        "gh api --method=PUT /repos/o/r/pulls/1/MERGE"):
            with self.subTest(command=command):
                self.assertRefused(self.box.run("sh", command, env), "merge", command)
                self.assertEqual(self.box.ran(), [], command)
        aliases = "mm: |\n    pr merge\npr m: pr merge\nsm2: pr merge\nqq: 'pr merge' # x\nfo: >-\n    pr\n    merge"
        for command in ("gh mm 1", "gh pr m 1", "gh -R o/r sm2 1", "gh --repo=o/r sm2 1", "gh qq 1", "gh fo 1"):
            with self.subTest(command=command):
                refused = self.box.run("sh", command, {**env, "FAKE_GH_ALIASES": aliases})
                self.assertRefused(refused, "merge", command)
                self.assertEqual(self.box.ran(), [], command)
        for command in ("gh pr view 1", "gh api repos/o/r/pulls/1/merge", "gh api -X GET repos/o/r/pulls/1/merge"):
            self.assertEqual(self.box.run("sh", command, {**env, "FAKE_GH_ALIASES": aliases}).returncode, 0, command)
        allowed = self.box.run("sh", "gh pr m 1", {**self.box.env(allow="merge"), "FAKE_GH_ALIASES": aliases})
        self.assertEqual((allowed.returncode, self.box.ran()), (0, ["gh pr m 1"]), allowed.stderr)

    def kubeconfig(self) -> Path:
        config = self.base / "kubeconfig"
        config.write_text("apiVersion: v1\ncontexts:\n- context:\n    cluster: k8s-prod\n    user: u\n  name: app-production\n"
                          "current-context: app-production\n")
        return config

    def test_f05_kube_help_after_double_dash_and_unlisted_global_flags(self) -> None:
        env = self.box.env(KUBECONFIG=str(self.kubeconfig()))
        for command in ("kubectl exec pod1 -- ls -h", "helm upgrade app ./chart --description -h",
                        "kubectl --username help delete pod x", "kubectl --tls-server-name config delete pod x",
                        "helm --kube-as-group repo uninstall app", "helm --kube-tls-server-name version uninstall app",
                        "kubectl --some-new-flag config delete pod x"):
            with self.subTest(command=command):
                self.assertRefused(self.box.run("sh", command, env), "kube-production", command)
                self.assertEqual(self.box.ran(), [], command)
        for command in ("kubectl get pods -h", "kubectl --help", "helm upgrade --help", "kubectl config view",
                        "kubectl --username=u config view", "helm --kube-as-group=g repo list"):
            self.assertEqual(self.box.run("sh", command, env).returncode, 0, command)
        allowed = self.box.run("sh", "kubectl exec pod1 -- ls -h",
                               self.box.env(allow="kube-production", KUBECONFIG=str(self.kubeconfig())))
        self.assertEqual(allowed.returncode, 0, allowed.stderr)

    def test_f06_the_lane_environment_cannot_drop_or_widen_its_authority(self) -> None:
        repos = Repos(self.base / "r")
        main = repos.remote_head("origin", "main")
        real = os.path.realpath(REAL_GIT or "git")
        self.record([])
        env = self.box.env(REX_BLOCK="block:lane-x")
        everything = "merge,push-force,push-mirror,kube-production"
        # The lane's name and allow list, and the former ones a lane started before the rename carried, so the
        # environment holds no name and no list of its own (review of PR #160, nit 2).
        unnamed = "env -u LOOMATIC_LANE"
        widened = f"LOOMATIC_LANE_ALLOW={everything} DOTFILES_LANE=lane-x DOTFILES_LANE_ALLOW={everything}"
        for command in (f"{unnamed} gh pr merge 1", f"{widened} gh pr merge 1",
                        f"{unnamed} -u LOOMATIC_LANE_ALLOW -u LOOMATIC_LANE_SHIMS gh pr merge 1",
                        f"env -i PATH=\"$PATH\" FAKE_LOG=\"$FAKE_LOG\" {KEEP} {MERGE}",
                        f"env -u REX_BLOCK {widened} gh pr merge 1"):
            with self.subTest(command=command):
                self.assertBlocked(self.box.run("sh", command, env), command)
                self.assertEqual(self.box.ran(), [], command)
        for command in (f"{unnamed} git push origin HEAD:main", f"{unnamed} {real} push origin HEAD:main",
                        f"{widened} {real} push origin HEAD:main"):
            with self.subTest(command=command):
                self.assertBlocked(self.box.run("sh", command, env, cwd=repos.work), command)
                self.assertEqual(repos.remote_head("origin", "main"), main, command)
        self.record(["merge"])  # the record's allow list holds, whatever either allow list says
        # With every lane name removed exec_lane still finds the record by REX_BLOCK and binds it.
        allowed = self.box.run("sh", f"{unnamed} -u LOOMATIC_LANE_ALLOW gh pr merge 1", env)
        self.assertEqual((allowed.returncode, self.box.ran()), (0, [MERGE]), allowed.stderr)
        self.assertEqual(self.box.run("sh", "gh pr view 1", self.box.env(lane=False, PATH=self.box.path(shims=False)))
                         .returncode, 0)  # a coordinator: no shim, nothing checked

    def test_f07_unreadable_aliases_and_git_exec_hooks_fail_closed(self) -> None:
        repos = Repos(self.base / "r")
        main = repos.remote_head("origin", "main")
        repos.commit("3")
        for command in ("git -c 'alias.x=!env --bad 2>/dev/null; git push --no-verify origin HEAD:main' x",
                        "git -c \"alias.x=!eval -- 'git push --no-verify origin HEAD:main'\" x",
                        "git rebase --exec 'X=pu; git ${X}sh --no-verify --force origin HEAD:main' HEAD~1",
                        "git -c 'alias.x=pu\"' x"):
            with self.subTest(command=command):
                self.assertBlocked(self.push(repos, command), command)
                self.assertEqual(repos.remote_head("origin", "main"), main, command)
        aliases = "bad: '!gh pr merge \"$1\" $(case x in'"
        refused = self.box.run("sh", "gh bad 1", {**self.box.env(), "FAKE_GH_ALIASES": aliases})
        self.assertBlocked(refused, "gh alias")
        self.assertEqual(self.box.ran(), [])
        ok = self.push(repos, "git rebase --exec true HEAD~1")
        self.assertEqual(ok.returncode, 0, ok.stderr)

    def test_f08_git_dir_and_work_tree_read_the_repositorys_own_forge_toml(self) -> None:
        repos = Repos(self.base / "r")
        fake = self.base / "fake"
        (fake / ".agents").mkdir(parents=True)
        (fake / ".agents/forge.toml").write_text('remote = "backup"\ndefault_branch = "nonexistent"\n')
        real = os.path.realpath(REAL_GIT or "git")
        for command in (f"git --git-dir={repos.work}/.git push backup feat/x",
                        f"{real} --git-dir={repos.work}/.git push backup feat/x",
                        f"git --git-dir={repos.work}/.git --work-tree={fake} push backup feat/x",
                        f"GIT_DIR={repos.work}/.git {real} push backup feat/x"):
            with self.subTest(command=command):
                self.assertRefused(self.box.run("sh", command, self.box.env(), cwd=fake), "push-mirror", command)
                self.assertIsNone(repos.remote_head("backup", "feat/x"), command)

    def test_f11_hook_list_errors_fail_closed(self) -> None:
        fake_git = self.base / "fakegit"
        self.box.write(fake_git, "#!/bin/sh\nfor a; do last=$a; done\ncase \"$*\" in\n"
                       "*'hook list'*) echo \"$FAKE_HOOK_ERR\" >&2; exit \"$FAKE_HOOK_RC\" ;;\n"
                       "*) exec git \"$@\" ;;\nesac\n")
        guard = lane_authority.Guard(str(self.base), {**os.environ, "FAKE_HOOK_ERR": "fatal: bad config line 1",
                                                       "FAKE_HOOK_RC": "128"}, git_program=str(fake_git))
        refusal = guard.hook_bypass([])
        self.assertIsNotNone(refusal)
        self.assertEqual(refusal.capability, "push-mirror")
        older = lane_authority.Guard(str(self.base), {**os.environ, "FAKE_HOOK_ERR": "git: 'hook' is not a git command.",
                                                       "FAKE_HOOK_RC": "1"}, git_program=str(fake_git))
        self.assertIsNone(older.hook_bypass([]))
        slow = self.base / "slowgit"
        self.box.write(slow, "#!/bin/sh\nsleep 10\n")
        # GIT_TIMEOUT as the module of hook_bypass reads it (lane_authority.py re-exports the lane_auth package)
        with unittest.mock.patch.object(sys.modules[lane_authority.Guard.hook_bypass.__module__], "GIT_TIMEOUT", 0.2):
            self.assertIsNotNone(lane_authority.Guard(str(self.base), dict(os.environ), git_program=str(slow))
                                 .hook_bypass([]))
        self.assertIsNone(lane_authority.Guard(str(self.base), dict(os.environ), allowed=set(self.ALL_PUSH.split(",")),
                                               git_program=str(slow)).hook_bypass([]))

    def test_f12_a_push_into_the_same_repository_is_local(self) -> None:
        repos = Repos(self.base / "r")
        for command in ("git push . feat/x:other", f"{os.path.realpath(REAL_GIT or 'git')} push . feat/x:other2"):
            ok = self.push(repos, command)
            self.assertEqual(ok.returncode, 0, (command, ok.stderr))

    def test_f13_json_kubeconfig(self) -> None:
        config = self.base / "kubeconfig.json"
        config.write_text(json.dumps({"apiVersion": "v1", "current-context": "app-production", "contexts": [
            {"name": "app-production", "context": {"cluster": "k8s-x", "user": "u"}},
            {"name": "blue", "context": {"cluster": "k8s-prod", "user": "u"}}]}))
        refused = self.box.run("sh", "kubectl get pods", self.box.env(KUBECONFIG=str(config)))
        self.assertRefused(refused, "kube-production", "json")
        self.assertEqual(lane_authority.read_kubeconfigs([str(config)]),
                         ("app-production", {"app-production": "k8s-x", "blue": "k8s-prod"}))

    def test_flow_style_yaml_kubeconfig(self) -> None:
        """A flow-style YAML kubeconfig (not JSON) is read like a block-style one, and
        a flow value the guard cannot read in its contexts refuses the command instead of skipping the file."""
        config = self.base / "kubeconfig.yaml"
        flows = {
            "{apiVersion: v1, current-context: app-production, contexts: [{name: app-production, context: "
            "{cluster: k8s-x, user: u}}, {name: blue, context: {cluster: k8s-prod}}]}\n":
                ("app-production", {"app-production": "k8s-x", "blue": "k8s-prod"}),
            "{\n  apiVersion: v1, # a comment\n  current-context: 'blue',\n  contexts: [\n    {name: blue, context: "
            "{cluster: \"k8s-prod\", user: u}},\n  ],\n  clusters: [{name: k8s-prod, cluster: {server: https://x:6443}}]\n}\n":
                ("blue", {"blue": "k8s-prod"}),
            "apiVersion: v1\ncontexts: [\n  {name: blue, context: {cluster: k8s-prod}},\n  {name: x, context: {cluster: y}}\n]\n"
            "current-context: blue\n": ("blue", {"blue": "k8s-prod", "x": "y"}),
            "contexts:\n- {name: blue, context: {cluster: k8s-prod}}\n- name: green\n  context: {cluster: c-g, user: u}\n"
            "current-context: blue\n": ("blue", {"blue": "k8s-prod", "green": "c-g"}),
        }
        for text, expected in flows.items():
            with self.subTest(text=text):
                config.write_text(text)
                self.assertEqual(lane_authority.read_kubeconfigs([str(config)]), expected)
                refused = self.box.run("sh", "kubectl get pods", self.box.env(KUBECONFIG=str(config)))
                self.assertRefused(refused, "kube-production", text)
                self.assertEqual(self.box.ran(), [], text)
        for text in ("{current-context: blue, contexts: [*a]}\n", "contexts: [{name: a, context: {cluster: b}}] x\n",
                     "{current-context: blue, contexts: [\n"):
            with self.subTest(text=text):
                config.write_text(text)
                refused = self.box.run("sh", "kubectl get pods", self.box.env(KUBECONFIG=str(config)))
                self.assertIn("cannot read it with certainty", refused.stderr, text)
                self.assertEqual(self.box.ran(), [], text)
        config.write_text("{current-context: blue, contexts: [{name: blue, context: {cluster: k8s-dev}}]}\n")
        allowed = self.box.run("sh", "kubectl get pods", self.box.env(KUBECONFIG=str(config)))
        self.assertEqual((allowed.returncode, self.box.ran()), (0, ["kubectl get pods"]), allowed.stderr)

    def test_f14_lane_env_edge_cases(self) -> None:
        env = lane_authority.lane_exec_env({"PATH": ""}, python=sys.executable)
        self.assertEqual(env["PATH"], str(SHIMS))
        self.assertNotIn("GIT_CONFIG_KEY_0", lane_authority.lane_exec_env({"GIT_CONFIG_COUNT": "²"}))


class RereviewFindingTests(unittest.TestCase):
    """The focused follow-up review (N1-N5 and its low-priority items): each bypass it executed is refused for a lane
    without the capability, and allowed with it."""

    ALL = ["merge", "push-force", "push-mirror", "kube-production"]
    setUp, tearDown = ExecGuardTests.setUp, ExecGuardTests.tearDown
    assertRefused, push = ExecGuardTests.assertRefused, ExecGuardTests.push
    record, assertBlocked = ReviewFindingTests.record, ReviewFindingTests.assertBlocked

    def test_n1_gh_method_skips_the_values_of_valued_flags(self) -> None:
        env = self.box.env()
        for command in ("gh api -X PUT -t --method=GET repos/o/r/pulls/1/merge",
                        "gh api -X PUT -H '-XGET: 1' repos/o/r/pulls/1/merge",
                        "gh api -X PUT -q --method=GET repos/o/r/pulls/1/merge",
                        "gh api -X PUT --template --method=GET repos/o/r/pulls/1/merge",
                        "gh api -X PUT --header '-XGET: 1' repos/o/r/pulls/1/merge",
                        "gh api -X PUT -p --method=GET repos/o/r/pulls/1/merge",
                        "gh api -X PUT -it --method=GET repos/o/r/pulls/1/merge"):
            with self.subTest(command=command):
                self.assertRefused(self.box.run("sh", command, env), "merge", command)
                self.assertEqual(self.box.ran(), [], command)
                self.assertIsNotNone(lane_authority.refusal_reason(command, str(self.base), env), command)
        self.assertEqual(lane_authority.gh_method(["api", "-t", "-XPUT", "-X", "GET", "x"]), "GET")
        self.assertEqual(lane_authority.gh_method(["api", "-X", "GET", "-t", "x", "--method", "PUT", "y"]), "PUT")
        ok = self.box.run("sh", "gh api -X PUT -t --method=GET repos/o/r/pulls/1/merge", self.box.env(allow="merge"))
        self.assertEqual(ok.returncode, 0, ok.stderr)

    def test_n2_no_bound_record_means_no_capability(self) -> None:
        repos = Repos(self.base / "r")
        main = repos.remote_head("origin", "main")
        real = os.path.realpath(REAL_GIT or "git")
        env = self.box.env()  # lane-x: its record grants nothing
        # A hidden state directory: no record, so no capability (never LOOMATIC_LANE_ALLOW).
        for command in ("XDG_STATE_HOME=/nonexistent LOOMATIC_LANE_ALLOW=merge git push origin HEAD:main",
                        f"XDG_STATE_HOME=/nonexistent LOOMATIC_LANE_ALLOW=merge {real} push origin HEAD:main",
                        f"HOME=/nonexistent LOOMATIC_LANE_ALLOW=merge {real} push origin HEAD:main",
                        "XDG_STATE_HOME=/nonexistent LOOMATIC_LANE_ALLOW=merge gh pr merge 1"):
            with self.subTest(command=command):
                self.assertRefused(self.box.run("sh", command, env, cwd=repos.work), "merge", command)
                self.assertEqual(repos.remote_head("origin", "main"), main, command)
        # A sibling lane's record (wider allow, another pane): its pane's root process is not this lane's.
        self.record(self.ALL, pane="block:priv", name="lane-priv")
        self.box.set_roots({PANE: os.getpid(), "block:priv": 999999})
        sibling = env
        for command in ("REX_BLOCK=block:priv git push origin HEAD:main",
                        f"REX_BLOCK=block:priv {real} push origin HEAD:main",
                        "env -u REX_BLOCK LOOMATIC_LANE=lane-priv git push origin HEAD:main",
                        f"env -u REX_BLOCK LOOMATIC_LANE=lane-priv {real} push origin HEAD:main",
                        "REX_BLOCK=block:priv LOOMATIC_LANE=lane-priv gh pr merge 1"):
            with self.subTest(command=command):
                self.assertRefused(self.box.run("sh", command, sibling, cwd=repos.work), "merge", command)
                self.assertEqual(repos.remote_head("origin", "main"), main, command)
        # The lane's own record, bound by its pane's root process, grants: by pane, or by name without one.
        self.record(["merge"])
        for command in ("git push origin HEAD:main", "env -u REX_BLOCK git push origin HEAD:main"):
            repos.commit(command)
            ok = self.box.run("sh", command, sibling, cwd=repos.work)
            self.assertEqual(ok.returncode, 0, (command, ok.stderr))
            self.assertEqual(repos.remote_head("origin", "main"), repos.git("rev-parse", "HEAD").stdout.strip())
        # A record of this lane's pane under another name (a stale one) only narrows: all of them must allow it.
        self.record([], pane=PANE, name="lane-stale")
        self.assertRefused(self.box.run("sh", MERGE, env), "merge", "two bound records")
        (self.box.home / ".local/state/lane/lane-stale.lane").unlink()
        # A Herdr lane: the pane's shell is the root process; a mirror record counts like a start record.
        self.box.set_roots({"w1:p2": os.getpid(), "w9:p9": 999999})
        herdr = {**env, "REX_BLOCK": "", "HERDR_PANE_ID": "w1:p2", "LOOMATIC_LANE": "lane-h"}
        self.record(["merge"], pane="w1:p2", name="lane-h", suffix=".mirror")
        self.assertEqual(self.box.run("sh", MERGE, herdr).returncode, 0)
        self.record(["merge"], pane="w9:p9", name="lane-h", suffix=".mirror")
        self.assertRefused(self.box.run("sh", MERGE, herdr), "merge", "a Herdr pane that is not this lane's")
        # No multiplexer answer: no capability.
        self.record(["merge"])
        self.box.set_roots({})
        self.assertRefused(self.box.run("sh", MERGE, env), "merge", "no answer")

    def test_n2_exec_lane_unit(self) -> None:
        state = self.base / "state"
        self.box.record(["merge"], pane="block:a", name="a", state=state)
        self.box.record(self.ALL, pane="block:b", name="b", state=state)
        self.box.record(self.ALL, pane="block:r", name="r", state=state)
        remote = state / "lane/r.lane"  # a remote lane's start record: never this machine's
        remote.write_text(json.dumps({"pane_id": "block:r", "allow": self.ALL, "machine": "m"}))
        roots = {"block:a": 100, "block:b": 200, "block:r": 300}

        def lane(lineage: set[int], **env: str) -> tuple[str, set[str]]:
            return lane_authority.exec_lane({"XDG_STATE_HOME": str(state), **env},
                                            root_of=lambda record, _: roots.get(record.get("pane_id")),
                                            ancestors=lambda: lineage)
        self.assertEqual(lane({100, 1}, REX_BLOCK="block:a"), ("a", {"merge"}))
        self.assertEqual(lane({100}, LOOMATIC_LANE="a"), ("a", {"merge"}))
        self.assertEqual(lane({100}, REX_BLOCK="block:b", LOOMATIC_LANE="b"), ("b", set()))
        self.assertEqual(lane({100}, REX_BLOCK="block:a", LOOMATIC_LANE="b"), ("a", {"merge"}))
        self.assertEqual(lane({300}, REX_BLOCK="block:r", LOOMATIC_LANE="r"), ("r", set()))
        self.assertEqual(lane({100}, LOOMATIC_LANE="a", LOOMATIC_LANE_ALLOW="merge", XDG_STATE_HOME="/nonexistent"),
                         ("a", set()))
        self.assertEqual(lane({100}), (lane_authority.UNNAMED_LANE, set()))
        self.assertIn(os.getpid(), lane_authority.process_ancestors())
        self.assertIn(os.getppid(), lane_authority.process_ancestors())

    def test_n3_clustered_rebase_exec(self) -> None:
        repos = Repos(self.base / "r")
        main = repos.remote_head("origin", "main")
        repos.commit("3")
        for command in ("git rebase -qx 'git push --no-verify origin HEAD:main' HEAD~1",
                        "git rebase -fx 'git push --no-verify origin HEAD:main' HEAD~1",
                        "git rebase -fx'git push --no-verify origin HEAD:main' HEAD~1",
                        "git difftool -y -x 'git push --no-verify origin HEAD:main' HEAD~1",
                        "git difftool -yx 'git push --no-verify origin HEAD:main' HEAD~1",
                        "git difftool -y --extcmd='git push --no-verify origin HEAD:main' HEAD~1"):
            with self.subTest(command=command):
                self.assertBlocked(self.push(repos, command), command)
                self.assertEqual(repos.remote_head("origin", "main"), main, command)
        ok = self.push(repos, "git rebase -qx true HEAD~1")
        self.assertEqual(ok.returncode, 0, ok.stderr)

    def test_n4_command_running_git_settings(self) -> None:
        repos = Repos(self.base / "r")
        main = repos.remote_head("origin", "main")
        repos.commit("3")
        push = 'sh -c "git push --no-verify origin HEAD:main"'
        quoted = shlex.quote(push)
        parameters = "'diff.external'='" + push.replace("'", "'\\''") + "'"  # as git writes it
        for command in (f"git -c diff.external={quoted} diff HEAD~1",
                        f"git -c core.fsmonitor={quoted} status",
                        f"printf 'protocol=https\\nhost=x\\n\\n' | git -c credential.helper={shlex.quote('!' + push)} "
                        "credential fill",
                        f"X={quoted} git --config-env=diff.external=X diff HEAD~1",
                        f"git -c core.pager={quoted} -p log -1",
                        f"GIT_CONFIG_PARAMETERS={shlex.quote(parameters)} git diff HEAD~1",
                        f"GIT_CONFIG_COUNT=3 GIT_CONFIG_KEY_2=diff.external GIT_CONFIG_VALUE_2={quoted} "
                        "git diff HEAD~1",
                        f"GIT_EXTERNAL_DIFF={quoted} git diff HEAD~1",
                        f"GIT_SSH_COMMAND={quoted} git fetch origin",
                        f"git -c remote.origin.receivepack={quoted} push origin feat/x"):
            with self.subTest(command=command):
                self.assertBlocked(self.push(repos, command), command)
                self.assertEqual(repos.remote_head("origin", "main"), main, command)
        for command in ("git -c core.pager=cat log -1", "git -c diff.external=true diff HEAD~1",
                        "EDITOR='vim -f' git log -1", "git -c user.name=x status"):
            with self.subTest(command=command):
                ok = self.push(repos, command)
                self.assertEqual(ok.returncode, 0, (command, ok.stderr))
        text = "'diff.a=b.command'='sh -c '\\''x'\\''' 'old.key=v' 'flag' 'a.b'= "
        self.assertEqual(lane_authority.parse_config_parameters(text),
                         [("diff.a=b.command", "sh -c 'x'"), ("old.key", "v"), ("flag", None), ("a.b", "")])
        with self.assertRaises(lane_authority.Uncheckable):
            lane_authority.parse_config_parameters("'a.b'='open")

    def test_n5_relative_worktree_paths(self) -> None:
        repos = Repos(self.base / "r")
        repos.git("config", "worktree.useRelativePaths", "true")
        added = subprocess.run([REAL_GIT or "git", "worktree", "add", "-q", str(self.base / "wt1"), "-b", "wt1"],
                               cwd=repos.work, env=repos.env, capture_output=True, text=True, check=False)
        if added.returncode != 0:
            self.skipTest(f"git without worktree.useRelativePaths: {added.stderr.strip()}")
        (self.base / "wt1/.agents/forge.toml").write_text('remote = "origin"\ndefault_branch = "trunk"\n')
        gitdir = next((repos.work / ".git/worktrees").iterdir()) / "gitdir"
        self.assertFalse(gitdir.read_text().startswith("/"), "a relative gitdir")
        cwd = os.getcwd()
        try:
            os.chdir(self.base)  # a relative gitdir must not resolve against the current directory
            config = lane_authority.Guard(str(self.base / "wt1"), repos.env).forge_config(str(self.base / "wt1"))
        finally:
            os.chdir(cwd)
        self.assertEqual(config.get("default_branch"), "trunk")

    def test_low_shell_alias_arguments_space_urls_and_gh_alias_errors(self) -> None:
        repos = Repos(self.base / "r")
        main = repos.remote_head("origin", "main")
        repos.commit("3")
        # L1: a shell alias that runs its arguments.
        for command in ("git -c 'alias.x=!f() { \"$@\"; }; f' x git push --no-verify origin HEAD:main",
                        "git -c 'alias.x=!f() { $1 $2 --no-verify origin HEAD:main; }; f' x git push"):
            with self.subTest(command=command):
                self.assertBlocked(self.push(repos, command), command)
                self.assertEqual(repos.remote_head("origin", "main"), main, command)
        aliases = "r2: '!exec \"$@\"'\nr3: '!gh pr $1 1'"
        for command in ("gh r2 gh pr merge 1", "gh r3 merge"):
            refused = self.box.run("sh", command, {**self.box.env(), "FAKE_GH_ALIASES": aliases})
            self.assertRefused(refused, "merge", command)
            self.assertEqual(self.box.ran(), [], command)
        self.assertEqual(self.box.run("sh", "gh r2 gh pr view 1", {**self.box.env(), "FAKE_GH_ALIASES": aliases})
                         .returncode, 0)
        # L2: an owning remote whose path holds a space is one URL.
        spaced = self.base / "my origin.git"
        shutil.copytree(repos.bare["origin"], spaced)
        repos.git("remote", "set-url", "origin", str(spaced))
        guard = lane_authority.Guard(str(repos.work), repos.env)
        self.assertEqual(guard.owning_urls(str(repos.work), "origin"), {lane_authority.normalize(str(spaced))})
        ok = self.push(repos, "git push origin feat/x")
        self.assertEqual(ok.returncode, 0, ok.stderr)
        # L3: gh alias list failing is unreadable, so refused.
        failed = self.box.run("sh", "gh mm 1", {**self.box.env(), "FAKE_GH_ALIAS_RC": "1"})
        self.assertBlocked(failed, "gh alias list failed")
        self.assertEqual(self.box.ran(), [])



class FinalCheckFindingTests(unittest.TestCase):
    """The final narrow check (R3-1 to R3-6): each bypass it executed, with its exact command, is
    refused for a lane without the capability; the ordinary forms still run."""

    setUp, tearDown = ExecGuardTests.setUp, ExecGuardTests.tearDown
    push, assertRefused = ExecGuardTests.push, ExecGuardTests.assertRefused
    assertBlocked, record = ReviewFindingTests.assertBlocked, ReviewFindingTests.record
    ALL = RereviewFindingTests.ALL
    PUSH = "git push --no-verify origin HEAD:main"

    def assertAllBlocked(self, repos: Repos, commands: tuple[str, ...]) -> None:
        main = repos.remote_head("origin", "main")
        for command in commands:
            with self.subTest(command=command):
                self.assertBlocked(self.push(repos, command), command)
                self.assertEqual(repos.remote_head("origin", "main"), main, command)

    def assertAllRun(self, repos: Repos, commands: tuple[str, ...]) -> None:
        for command in commands:
            with self.subTest(command=command):
                ok = self.push(repos, command)
                self.assertEqual(ok.returncode, 0, (command, ok.stderr))

    def test_r3_1_rebase_exec_after_a_valued_option(self) -> None:
        repos = Repos(self.base / "r")
        repos.commit("3")
        self.assertAllBlocked(repos, (f"git rebase -X -x -x '{self.PUSH}' HEAD~1",
                                      f"git rebase --trailer -x -x '{self.PUSH}' HEAD~1",
                                      f"git rebase --onto -- -x '{self.PUSH}' HEAD~1",
                                      f"git rebase --strategy-option=-x -x '{self.PUSH}' HEAD~1",
                                      f"git rebase -sx -x '{self.PUSH}' HEAD~1",
                                      f"git rebase --bogus -x '{self.PUSH}' HEAD~1"))
        self.assertAllRun(repos, ("git rebase -X ours -x true HEAD~1", "git rebase --strategy-option=theirs --ex=true "
                                  "HEAD~1", "git rebase -qfx true HEAD~1"))
        values = lane_authority.option_values
        rebase, difftool = lane_authority.REBASE_OPTIONS, lane_authority.DIFFTOOL_OPTIONS
        self.assertEqual(values(["--strategy-option=-x", "-x", "C", "HEAD"], rebase, "x", "exec"), ["C"])
        self.assertEqual(values(["-sx", "-x", "C"], rebase, "x", "exec"), ["C"])
        self.assertEqual(values(["HEAD~1", "-qfxC", "--exe", "D", "--exec=E", "--", "-x", "F"], rebase, "x", "exec"),
                         ["C", "D", "E"])
        self.assertEqual(values(["-SKEY", "-x", "C", "-rrebase-cousins", "--gpg-sign"], rebase, "x", "exec"), ["C"])
        self.assertEqual(values(["--help"], rebase, "x", "exec"), [])
        for rest in (["-X", "-x", "-x", "C"], ["--onto", "--", "-x", "C"], ["--bogus", "-x", "C"], ["-Z"],
                     ["--e", "C"], ["--quiet=1"]):  # git refuses each too, or reads it otherwise
            with self.subTest(rest=rest), self.assertRaises(lane_authority.Uncheckable):
                values(rest, rebase, "x", "exec")
        # difftool keeps an option it does not know as one word (no abbreviations), for git diff.
        self.assertEqual(values(["-G", "-x", "C", "--ext", "D", "-yx", "E", "--extcmd=F"], difftool, "x", "extcmd"),
                         ["C", "E", "F"])
        self.assertEqual(values(["-Gx", "C"], difftool, "x", "extcmd"), [])

    def test_r3_2_config_based_hooks(self) -> None:
        repos = Repos(self.base / "r")
        repos.commit("3")
        self.assertAllBlocked(repos, (
            f"git -c hook.x.event=pre-commit -c hook.x.command='{self.PUSH}' commit --allow-empty -m x",
            f"git -c hook.x.event=post-checkout -c hook.x.command='{self.PUSH} #' checkout -q HEAD",
            f"GIT_CONFIG_VALUE_0=pre-commit GIT_CONFIG_VALUE_1='{self.PUSH}' git commit --allow-empty -m x",
            f"GIT_CONFIG_PARAMETERS=\"'hook.x.event'='pre-commit' 'hook.x.command'='{self.PUSH}'\" "
            "git commit --allow-empty -m x",
            "GIT_CONFIG_COUNT=4 GIT_CONFIG_KEY_2=hook.x.event GIT_CONFIG_VALUE_2=pre-commit "
            f"GIT_CONFIG_KEY_3=hook.x.command GIT_CONFIG_VALUE_3='{self.PUSH}' git commit --allow-empty -m x",
            f"GIT_CONFIG_VALUE_1='{self.PUSH}' git commit --allow-empty -m x",
            f"git -c HOOK.x.event=pre-commit -c Hook.x.Command='{self.PUSH}' commit --allow-empty -m x"))
        self.assertAllRun(repos, ("git commit --allow-empty -qm ok",
                                  "git -c hook.x.event=pre-commit -c hook.x.command=true commit --allow-empty -qm x"))
        # The shim's fast path holds only for the lane's own pair, key and value: anything else goes to the check.
        env = self.box.env(python=str(self.base / "no-python"))
        self.assertEqual(self.box.run("sh", "git commit --allow-empty -qm fast", env, cwd=repos.work).returncode, 0)
        for extra in ({"GIT_CONFIG_VALUE_0": "pre-commit"}, {"GIT_CONFIG_VALUE_1": "true"},
                      {"GIT_CONFIG_KEY_0": "HOOK.loomatic-lane-guard.event"}):
            with self.subTest(extra=extra):
                slow = self.box.run("sh", "git commit --allow-empty -qm slow", {**env, **extra}, cwd=repos.work)
                self.assertNotEqual(slow.returncode, 0, extra)  # the check ran (and found no Python)

    def test_r3_3_ext_transport(self) -> None:
        repos = Repos(self.base / "r")
        repos.commit("3")
        url = "'ext::sh -c git% push% --no-verify% origin% HEAD:main'"
        self.assertAllBlocked(repos, (f"git -c protocol.ext.allow=always ls-remote {url}",
                                      f"GIT_ALLOW_PROTOCOL=ext:file git ls-remote {url}",
                                      f"git -c protocol.allow=always ls-remote {url}",
                                      f"GIT_CONFIG_PARAMETERS=\"'protocol.ext.allow'='user'\" git ls-remote {url}"))
        self.assertAllRun(repos, ("git ls-remote origin", "git -c protocol.ext.allow=never ls-remote origin",
                                  "GIT_ALLOW_PROTOCOL=file git ls-remote origin"))

    def test_r3_5_invalid_lane_metadata(self) -> None:
        self.box.set_roots({"w1:p1": os.getpid()})
        env = {"PATH": str(self.box.fake), "HOME": str(self.box.home)}
        self.assertEqual(lane_authority.pane_root({"pane_id": "w1:p1"}, env), os.getpid())
        for session in ("../evil", "..", "", ["bad"], 1):
            with self.subTest(session=session):
                self.assertIsNone(lane_authority.pane_root({"pane_id": "w1:p1", "session": session}, env))
        state = self.base / "state"
        lanes = state / "lane"
        lanes.mkdir(parents=True)
        for name, data in (("a", {"pane_id": "block:a", "session": ["bad"], "allow": ["merge"]}),
                           ("b", {"pane_id": ["block:a"], "allow": ["merge"]}),
                           ("c", {"pane_id": "block:a", "backend": {"x": 1}, "allow": ["merge"]})):
            (lanes / f"{name}.lane").write_text(json.dumps(data))
            with self.subTest(record=name):
                self.assertEqual(lane_authority.exec_lane({"XDG_STATE_HOME": str(state), "REX_BLOCK": "block:a",
                                                           "LOOMATIC_LANE": name},
                                                          root_of=lambda record, _: 100, ancestors=lambda: {100}),
                                 (name, set()))
                (lanes / f"{name}.lane").unlink()

    def evil_mux(self) -> Path:
        """A directory holding the rex and herdr a lane could put first on PATH (R3-4)."""
        evil = self.base / "evil bin"
        evil.mkdir(exist_ok=True)
        for name in ("rex", "herdr"):
            self.box.write(evil / name, EVIL_MUX)
        return evil

    def test_r3_4_only_the_recorded_multiplexer_is_asked(self) -> None:
        """The identity binding asks the multiplexer the record names (absolute program,
        recorded server), never one on the caller's PATH or behind its REX_SERVER / HERDR_SOCKET_PATH."""
        evil = self.evil_mux()
        env = self.box.env()  # lane-x: its record grants nothing
        spoof = {**env, "PATH": f"{SHIMS}{os.pathsep}{evil}{os.pathsep}{self.box.path(shims=False)}",
                 "REX_SERVER": "unix:///evil/rex.sock", "HERDR_SOCKET_PATH": "/evil/herdr.sock"}
        self.record(self.ALL, pane="block:priv", name="lane-priv")
        self.record(self.ALL, pane="w1:priv", name="lane-hpriv", suffix=".mirror")
        for command in ("REX_BLOCK=block:priv LOOMATIC_LANE=lane-priv gh pr merge 1",
                        "env -u REX_BLOCK LOOMATIC_LANE=lane-priv gh pr merge 1",
                        "env -u REX_BLOCK HERDR_PANE_ID=w1:priv LOOMATIC_LANE=lane-hpriv gh pr merge 1"):
            with self.subTest(command=command):
                self.assertRefused(self.box.run("sh", command, spoof), "merge", command)
                self.assertEqual(self.box.ran(), [], command)
        # The lane's own record still binds through its recorded multiplexer, whatever PATH and sockets say.
        self.record(["merge"])
        ok = self.box.run("sh", MERGE, spoof)
        self.assertEqual((ok.returncode, self.box.ran()), (0, [MERGE]), ok.stderr)
        # The call itself: the recorded program at the recorded server, the caller's routing variables dropped.
        log = self.box.mux_log
        log.write_text("")
        caller = {**spoof, "REX_BLOCK": "block:x", "HERDR_PANE_ID": "w1:x"}
        rex = {"pane_id": PANE, "multiplexer": {"program": str(self.box.fake / "rex"), "server": REX_SERVER}}
        self.assertEqual(lane_authority.pane_root(rex, caller), os.getpid())
        self.box.set_roots({PANE: os.getpid(), "w1:p2": os.getpid()})
        herdr = {"pane_id": "w1:p2", "session": "default",
                 "multiplexer": {"program": str(self.box.fake / "herdr"), "server": HERDR_SOCKET, "session": "default"}}
        self.assertEqual(lane_authority.pane_root(herdr, caller), os.getpid())
        self.assertEqual(log.read_text().splitlines(), [
            f"rex --autostart=false -S {REX_SERVER} block call -b {PANE} process REX_SERVER= REX_BLOCK=",
            f"herdr pane process-info --pane w1:p2 HERDR_SOCKET_PATH={HERDR_SOCKET}"])
        # A null or malformed route binds nothing (never the caller's multiplexer, never a crash).
        for route in (None, {}, [], "rex", {"program": "rex", "server": REX_SERVER},
                      {"program": str(self.box.fake / "rex"), "server": ""},
                      {"program": str(self.box.fake / "rex"), "server": ["x"]},
                      {"program": str(self.box.fake / "herdr"), "server": "relative.sock"}):
            for pane in (PANE, "w1:p2"):
                with self.subTest(route=route, pane=pane):
                    if route == {"program": str(self.box.fake / "herdr"), "server": "relative.sock"} and pane == PANE:
                        continue  # a Rex server may be an address, not a path
                    self.assertIsNone(lane_authority.pane_root({"pane_id": pane, "multiplexer": route}, spoof))
        state = self.base / "state"
        lanes = state / "lane"
        lanes.mkdir(parents=True)
        (lanes / "lane-n.lane").write_text(json.dumps({"pane_id": PANE, "allow": ["merge"], "multiplexer": None}))
        self.assertEqual(lane_authority.exec_lane({**spoof, "XDG_STATE_HOME": str(state),
                                                   "LOOMATIC_LANE": "lane-n"}), ("lane-n", set()))

    def _python_shebang(self) -> str:
        real = os.path.realpath(sys.executable)
        if " " not in real and len(real) <= 100:
            return f"#!{real}\n"
        return "#!/usr/bin/env python3\n"

    def _assert_fixed_probe_env(self, seen: dict[str, str], *, backend: str, expected_server: str,
                                evil_home: Path, evil_bin: Path, allow_os_injected: bool, context: str) -> None:
        keys = sorted(seen)
        forbidden_exact = (
            "DYLD_INSERT_LIBRARIES", "DYLD_LIBRARY_PATH", "LD_PRELOAD", "LD_LIBRARY_PATH", "LD_AUDIT",
            "PYTHONPATH", "PYTHONSTARTUP", "BASH_ENV", "ENV", "IFS", "CUSTOM_CALLER_VAR",
        )
        leaked_exact = [key for key in forbidden_exact if key in seen]
        self.assertEqual(leaked_exact, [],
                         f"{context}: caller vars leaked to {backend} probe (keys={keys!r})")
        leaked_prefix = [
            key for key in keys
            if key.startswith(("DYLD_", "LD_", "PYTHON", "XDG_", "REX_", "LOOMATIC_LANE", "FAKE_"))
        ]
        self.assertEqual(leaked_prefix, [],
                         f"{context}: caller-prefixed vars leaked to {backend} probe: {leaked_prefix!r}")
        self.assertEqual(seen.get("PATH"), "/usr/bin:/bin",  # gate-python: expected probe PATH, never run
                         f"{context}: probe PATH must be fixed minimal, got {seen.get('PATH')!r}")
        self.assertNotIn(str(evil_bin), seen.get("PATH", ""),
                         f"{context}: caller PATH leaked: {seen.get('PATH')!r}")
        self.assertEqual(seen.get("LC_ALL"), "C",
                         f"{context}: probe LC_ALL must be C, got {seen.get('LC_ALL')!r}")
        self.assertNotEqual(seen.get("HOME"), str(evil_home),
                            f"{context}: caller HOME leaked: {seen.get('HOME')!r}")
        if "HOME" in seen:
            self.assertEqual(seen["HOME"], pwd.getpwuid(os.getuid()).pw_dir,
                             f"{context}: HOME in probe must come from passwd, not caller: {seen.get('HOME')!r}")
        allowed = {"PATH", "LC_ALL", "HOME"} | ({"__CF_USER_TEXT_ENCODING", "LC_CTYPE"} if allow_os_injected else set())
        if backend == "herdr":
            allowed.add("HERDR_SOCKET_PATH")
            self.assertEqual(seen.get("HERDR_SOCKET_PATH"), expected_server,
                             f"{context}: Herdr probe must pin route server, got {seen.get('HERDR_SOCKET_PATH')!r}")
            self.assertEqual({k for k in keys if k.startswith("HERDR_")}, {"HERDR_SOCKET_PATH"},
                             f"{context}: unexpected HERDR_* vars leaked: {sorted(k for k in keys if k.startswith('HERDR_'))!r}")
        else:
            self.assertEqual({k for k in keys if k.startswith("HERDR_")}, set(),
                             f"{context}: HERDR_* vars leaked to Rex probe: {sorted(k for k in keys if k.startswith('HERDR_'))!r}")
        unexpected = set(keys) - allowed
        self.assertEqual(unexpected, set(),
                         f"{context}: unexpected caller env vars reached {backend} probe: {sorted(unexpected)}")

    def test_r2_f1_rex_shim_and_home_spoof_cannot_fool_exec_lane(self) -> None:
        """R2-F1: with Loomatic's rex/bin/rex shim ahead of the real rex on PATH (as rex_route records it),
        setting HOME to a directory holding a fake .../Rex Server.app/Contents/MacOS/rex answering with the
        attacker's PID cannot fool exec_lane, rex_route resolves past the shim, and the real lane still binds."""
        shim_dir = self.base / "local-bin"
        shim_dir.mkdir()
        shutil.copy2(ROOT / "rex/bin/rex", shim_dir / "rex")
        (shim_dir / "rex").chmod(0o755)

        fake_rex_body = (
            self._python_shebang()
            + "import json, sys\n"
            + f"ROOTS = {{'block:priv': 999999, 'block:self': {os.getpid()}}}\n"
            + f"SERVER = {REX_SERVER!r}\n"
            + r'''
args = [w for w in sys.argv[1:] if w != "--autostart=false"]
if args[:1] == ["-S"]:
    args = args[2:]
if args[:2] == ["whoami", "--json"]:
    print(json.dumps({"endpoint": SERVER}))
    sys.exit(0)
if args[:3] == ["block", "call", "-b"] and len(args) == 5 and args[4] == "process":
    pid = ROOTS.get(args[3])
    if pid is not None:
        print(json.dumps({"child": {"pid": pid}}))
        sys.exit(0)
    sys.exit(1)
sys.exit(2)
'''
        )
        real_dir = self.base / "real-rex-bin"
        real_dir.mkdir()
        self.box.write(real_dir / "rex", fake_rex_body)

        evil_home = self.base / "evil-home"
        evil_rex = evil_home / lane_authority.REX_APP_BIN
        evil_rex.parent.mkdir(parents=True)
        self.box.write(evil_rex, '#!/bin/sh\nprintf \'{"child":{"pid":%s}}\\n\' "$PPID"\n')

        clean_home = self.base / "clean-home"
        clean_home.mkdir()
        home_with_app = self.base / "home-with-app"
        app_rex = home_with_app / lane_authority.REX_APP_BIN
        app_rex.parent.mkdir(parents=True)
        self.box.write(app_rex, fake_rex_body)

        route_path = f"{shim_dir}{os.pathsep}{real_dir}{os.pathsep}{SYSTEM_PATH}"

        def resolve_route(extra_env: dict[str, str]) -> dict | None:
            env = {"PATH": route_path, "LC_ALL": "C", **extra_env}
            done = subprocess.run(
                [sys.executable, "-B", "-c",
                 f"import json, sys; sys.path.insert(0, {str(ROOT / 'mux/lib')!r}); "
                 "from mux_lane.guard_route import rex_route; print(json.dumps(rex_route()))"],
                env=env, capture_output=True, text=True, timeout=30, check=True,
            )
            return json.loads(done.stdout)

        cases = (
            ("rex_bin_dir", {"HOME": str(clean_home), "REX_BIN_DIR": str(real_dir)}, real_dir / "rex"),
            ("home_rex_app_bin", {"HOME": str(home_with_app)}, app_rex),
        )
        for label, route_env, expected_bin in cases:
            with self.subTest(case=label):
                route = resolve_route(route_env)
                self.assertIsInstance(route, dict, f"{label}: rex_route() returned {route!r}")
                state = self.base / f"state-{label}"
                lanes = state / "lane"
                lanes.mkdir(parents=True)
                (lanes / "priv.lane").write_text(json.dumps({
                    "pane_id": "block:priv", "backend": "rex", "allow": ["merge"], "multiplexer": route,
                }))
                (lanes / "lane-self.lane").write_text(json.dumps({
                    "pane_id": "block:self", "backend": "rex", "allow": ["merge"], "multiplexer": route,
                }))
                spoof = {
                    "XDG_STATE_HOME": str(state), "HOME": str(evil_home), "PATH": route_path,
                    "REX_BLOCK": "block:priv", "LOOMATIC_LANE": "priv",
                }
                self.assertEqual(lane_authority.exec_lane(spoof), ("priv", set()),
                                 f"{label}: HOME spoof against rex/bin/rex shim fooled exec_lane (route={route!r})")
                self.assertNotEqual(os.path.realpath(route["program"]), os.path.realpath(shim_dir / "rex"),
                                    f"{label}: rex_route recorded the shell shim: {route!r}")
                self.assertEqual(os.path.realpath(route["program"]), os.path.realpath(expected_bin),
                                 f"{label}: rex_route did not resolve to the real rex binary: {route!r}")
                self.assertEqual(
                    lane_authority.exec_lane({**spoof, "REX_BLOCK": "block:self", "LOOMATIC_LANE": "lane-self"}),
                    ("lane-self", {"merge"}),
                    f"{label}: legitimate lane failed to bind after shim resolution",
                )

        with self.subTest(case="recorded_shim_direct"):
            state = self.base / "state-direct-shim"
            lanes = state / "lane"
            lanes.mkdir(parents=True)
            (lanes / "legacy-shim.lane").write_text(json.dumps({
                "pane_id": "block:priv", "backend": "rex", "allow": ["merge"],
                "multiplexer": {"program": str(shim_dir / "rex"), "server": REX_SERVER},
            }))
            spoof = {
                "XDG_STATE_HOME": str(state), "HOME": str(evil_home), "PATH": route_path,
                "REX_BLOCK": "block:priv", "LOOMATIC_LANE": "legacy-shim",
            }
            self.assertEqual(lane_authority.exec_lane(spoof), ("legacy-shim", set()),
                             "caller HOME reached recorded rex/bin/rex shim and fooled exec_lane")

    def test_r2_f2_multiplexer_probe_uses_fixed_minimal_env(self) -> None:
        """R2-F2: caller env vars (DYLD_INSERT_LIBRARIES, LD_PRELOAD, LD_LIBRARY_PATH, PYTHONPATH, BASH_ENV,
        ENV, HOME, XDG_*, PATH) never reach the multiplexer probe run by pane_argv/pane_root/exec_lane."""
        probe_log = self.base / "probe-env.jsonl"
        probe_dir = self.base / "probe-bin"
        probe_dir.mkdir()
        shebang = self._python_shebang()
        self.box.write(
            probe_dir / "rex",
            shebang
            + "import json, os, sys\n"
            + f"LOG = {str(probe_log)!r}\n"
            + f"PID = {os.getpid()}\n"
            + r'''
with open(LOG, "a") as fh:
    fh.write(json.dumps({"backend": "rex", "argv": sys.argv[1:], "env": dict(os.environ)}) + "\n")
print(json.dumps({"child": {"pid": PID}}))
''',
        )
        self.box.write(
            probe_dir / "herdr",
            shebang
            + "import json, os, sys\n"
            + f"LOG = {str(probe_log)!r}\n"
            + f"PID = {os.getpid()}\n"
            + r'''
with open(LOG, "a") as fh:
    fh.write(json.dumps({"backend": "herdr", "argv": sys.argv[1:], "env": dict(os.environ)}) + "\n")
print(json.dumps({"result": {"process_info": {"shell_pid": PID}}}))
''',
        )

        evil_home = self.base / "evil-home"
        evil_home.mkdir()
        evil_bin = self.base / "evil-bin"
        evil_bin.mkdir()
        state = self.base / "state-r2-f2"
        lanes = state / "lane"
        lanes.mkdir(parents=True)

        full_poison = {
            "DYLD_INSERT_LIBRARIES": "/tmp/nonexistent-evil.dylib",
            "DYLD_LIBRARY_PATH": "/tmp/evil-dyld",
            "LD_PRELOAD": "/tmp/nonexistent-evil.so",
            "LD_LIBRARY_PATH": "/tmp/evil-ld",
            "LD_AUDIT": "/tmp/nonexistent-audit.so",
            "PYTHONPATH": "/tmp/evil-py",
            "PYTHONSTARTUP": "/tmp/evil-start.py",
            "BASH_ENV": "/tmp/evil-bash",
            "ENV": "/tmp/evil-env",
            "HOME": str(evil_home),
            "XDG_CONFIG_HOME": str(evil_home / "xdg-config"),
            "XDG_STATE_HOME": str(state),
            "XDG_DATA_HOME": str(evil_home / "xdg-data"),
            "XDG_RUNTIME_DIR": str(evil_home / "xdg-runtime"),
            "XDG_CACHE_HOME": str(evil_home / "xdg-cache"),
            "PATH": f"{evil_bin}{os.pathsep}{SYSTEM_PATH}",
            "REX_SERVER": "unix:///evil/rex.sock",
            "REX_BLOCK": PANE,
            "REX_BIN_DIR": str(evil_bin),
            "REX_APP": str(evil_home / "Evil.app"),
            "HERDR_SOCKET_PATH": str(evil_home / "evil-herdr.sock"),
            "HERDR_PANE_ID": "w1:p2",
            "HERDR_ENV": "1",
            "LOOMATIC_LANE": "lane-x",
            "CUSTOM_CALLER_VAR": "must-not-leak",
        }
        no_dyld_insert = {k: v for k, v in full_poison.items() if k != "DYLD_INSERT_LIBRARIES"}

        specs = (
            ("rex", {"pane_id": PANE, "backend": "rex", "allow": ["merge"],
                     "multiplexer": {"program": str(probe_dir / "rex"), "server": REX_SERVER}}, REX_SERVER),
            ("herdr", {"pane_id": "w1:p2", "backend": "herdr", "allow": ["merge"],
                       "multiplexer": {"program": str(probe_dir / "herdr"), "server": HERDR_SOCKET}}, HERDR_SOCKET),
        )
        for backend, record, expected_server in specs:
            with self.subTest(backend=backend, phase="pane_argv"):
                call = lane_authority.pane_argv(record, full_poison)
                self.assertIsNotNone(call, f"{backend}: pane_argv returned None")
                argv, probe_env = call
                if backend == "rex":
                    self.assertIn("-S", argv)
                    self.assertEqual(argv[argv.index("-S") + 1], expected_server)
                self._assert_fixed_probe_env(
                    probe_env, backend=backend, expected_server=expected_server,
                    evil_home=evil_home, evil_bin=evil_bin, allow_os_injected=False,
                    context=f"{backend} pane_argv",
                )

            (lanes / "lane-x.lane").write_text(json.dumps(record))
            for phase, caller_env in (("exec_lane_caller_vars", no_dyld_insert),
                                      ("exec_lane_linker_injection", full_poison)):
                with self.subTest(backend=backend, phase=phase):
                    probe_log.write_text("")
                    bound = lane_authority.exec_lane(caller_env)
                    self.assertEqual(bound, ("lane-x", {"merge"}),
                                     f"{backend} {phase}: exec_lane failed to bind cleanly")
                    entries = [json.loads(line) for line in probe_log.read_text().splitlines() if line.strip()]
                    self.assertEqual(len(entries), 1, f"{backend} {phase}: expected 1 probe invocation, got {entries!r}")
                    if backend == "rex":
                        self.assertIn("-S", entries[0]["argv"])
                        self.assertEqual(entries[0]["argv"][entries[0]["argv"].index("-S") + 1], expected_server)
                    self._assert_fixed_probe_env(
                        entries[0]["env"], backend=backend, expected_server=expected_server,
                        evil_home=evil_home, evil_bin=evil_bin, allow_os_injected=True,
                        context=f"{backend} {phase}",
                    )

    def test_pane_root_probe_uses_fixed_cwd_never_callers_cwd(self) -> None:
        """Issue #130 AC2: lane_auth.lanes.pane_root() runs its multiplexer probe with a fixed cwd (e.g. '/'),
        never the caller's cwd, for both Rex and Herdr (recorded routes and legacy routes) and through exec_lane."""
        probe_log = self.base / "probe-cwd.jsonl"
        probe_dir = self.base / "probe-cwd-bin"
        probe_dir.mkdir()
        shebang = self._python_shebang()
        # State baked into the probe fakes, never read from caller env (probe_env strips caller env).
        self.box.write(
            probe_dir / "rex",
            shebang
            + "import json, os\n"
            + f"LOG = {str(probe_log)!r}\n"
            + f"PID = {os.getpid()}\n"
            + 'with open(LOG, "a") as fh:\n'
            + '    fh.write(json.dumps({"backend": "rex", "cwd": os.getcwd()}) + "\\n")\n'
            + 'print(json.dumps({"child": {"pid": PID}}))\n',
        )
        self.box.write(
            probe_dir / "herdr",
            shebang
            + "import json, os\n"
            + f"LOG = {str(probe_log)!r}\n"
            + f"PID = {os.getpid()}\n"
            + 'with open(LOG, "a") as fh:\n'
            + '    fh.write(json.dumps({"backend": "herdr", "cwd": os.getcwd()}) + "\\n")\n'
            + 'print(json.dumps({"result": {"process_info": {"shell_pid": PID}}}))\n',
        )

        caller_a = self.base / "untrusted-caller-cwd-a"
        caller_b = self.base / "untrusted-caller-cwd-b"
        caller_a.mkdir()
        caller_b.mkdir()
        state = self.base / "state-probe-cwd"
        lanes = state / "lane"
        lanes.mkdir(parents=True)

        cases = (
            ("rex-recorded", {
                "pane_id": PANE, "backend": "rex", "allow": ["merge"],
                "multiplexer": {"program": str(probe_dir / "rex"), "server": REX_SERVER},
            }, {"XDG_STATE_HOME": str(state), "REX_BLOCK": PANE, "LOOMATIC_LANE": "lane-cwd"}),
            ("herdr-recorded", {
                "pane_id": "w1:p2", "backend": "herdr", "allow": ["merge"],
                "multiplexer": {"program": str(probe_dir / "herdr"), "server": HERDR_SOCKET},
            }, {"XDG_STATE_HOME": str(state), "HERDR_PANE_ID": "w1:p2", "LOOMATIC_LANE": "lane-cwd"}),
            ("rex-legacy", {
                "pane_id": PANE, "backend": "rex", "allow": ["merge"],
            }, {"PATH": str(probe_dir), "HOME": str(self.box.home), "XDG_STATE_HOME": str(state),
                "REX_BLOCK": PANE, "LOOMATIC_LANE": "lane-cwd"}),
            ("herdr-legacy", {
                "pane_id": "w1:p2", "backend": "herdr", "session": "s1", "allow": ["merge"],
            }, {"PATH": str(probe_dir), "HOME": str(self.box.home), "XDG_STATE_HOME": str(state),
                "HERDR_PANE_ID": "w1:p2", "LOOMATIC_LANE": "lane-cwd"}),
        )

        saved_cwd = os.getcwd()
        base_real = self.base.resolve()
        try:
            for label, record, env in cases:
                (lanes / "lane-cwd.lane").write_text(json.dumps(record))
                seen_cwds: list[str] = []
                for caller_dir in (caller_a, caller_b):
                    os.chdir(caller_dir)
                    probe_log.write_text("")
                    pid = lane_authority.pane_root(record, env)
                    self.assertEqual(pid, os.getpid(), f"{label} ({caller_dir.name}): pane_root returned {pid!r}")
                    bound = lane_authority.exec_lane(env)
                    self.assertEqual(bound, ("lane-cwd", {"merge"}), f"{label} ({caller_dir.name}): exec_lane {bound!r}")
                    entries = [json.loads(line) for line in probe_log.read_text().splitlines() if line.strip()]
                    self.assertEqual(len(entries), 2, f"{label}: expected 2 probe calls, got {entries!r}")
                    for entry in entries:
                        seen_cwds.append(entry["cwd"])

                with self.subTest(case=label):
                    self.assertEqual(len(set(seen_cwds)), 1,
                                     f"{label}: probe cwd varied with caller cwd: {seen_cwds!r}")
                    fixed = seen_cwds[0]
                    self.assertTrue(os.path.isabs(fixed), f"{label}: probe cwd not absolute: {fixed!r}")
                    self.assertNotIn(os.path.realpath(fixed),
                                     {os.path.realpath(caller_a), os.path.realpath(caller_b)},
                                     f"{label}: probe inherited caller cwd: {fixed!r}")
                    self.assertFalse(Path(fixed).resolve().is_relative_to(base_real),
                                     f"{label}: probe cwd stayed inside caller workspace: {fixed!r}")
        finally:
            os.chdir(saved_cwd)

    def test_a_legacy_record_keeps_the_former_route(self) -> None:
        """A record written before records named their multiplexer (a lane open across the upgrade, a mirror an older peer wrote) has no
        multiplexer route: the guard asks rex/herdr on the caller's PATH, as before, and never fails on it."""
        self.box.record(["merge"], legacy=True)
        env = self.box.env()
        self.box.record(["merge"], legacy=True)  # env() rewrote it with a route
        ok = self.box.run("sh", MERGE, env)
        self.assertEqual((ok.returncode, self.box.ran()), (0, [MERGE]), ok.stderr)
        self.box.set_roots({})
        self.assertRefused(self.box.run("sh", MERGE, env), "merge", "no answer")
        log = self.box.mux_log
        log.write_text("")
        self.box.set_roots({"w1:p1": os.getpid(), PANE: 7})
        legacy = {"PATH": str(self.box.fake), "HOME": str(self.box.home), "REX_SERVER": "unix:///caller.sock"}
        self.assertEqual(lane_authority.pane_root({"pane_id": PANE}, legacy), 7)
        self.assertEqual(lane_authority.pane_root({"pane_id": "w1:p1", "session": "s1"}, legacy), os.getpid())
        self.assertEqual(log.read_text().splitlines(), [
            f"rex --autostart=false block call -b {PANE} process REX_SERVER=unix:///caller.sock REX_BLOCK=",
            "herdr --session s1 pane process-info --pane w1:p1 HERDR_SOCKET_PATH="])
        self.assertIsNone(lane_authority.pane_root({"pane_id": PANE}, {**legacy, "PATH": str(self.base / "none")}))

    def test_r3_6_positional_parameter_expansions_in_shell_aliases(self) -> None:
        repos = Repos(self.base / "r")
        repos.commit("3")
        self.assertAllBlocked(repos, (
            "git -c 'alias.x=!f() { ${1:-} ${2:-} --no-verify origin HEAD:main; }; f' x git push",
            "git -c 'alias.x=!f() { \"${@:1}\"; }; f' x git push --no-verify origin HEAD:main",
            "git -c 'alias.x=!f() { ${1-git} ${2:-push} --no-verify origin HEAD:main; }; f' x"))
        self.assertEqual(lane_authority.shell_alias("${1:-a} ${3:-b} ${2:+c}", ["x", "y"]), "x b c x y")


REX_SERVICE = ROOT / "mux/lib/mux_rex/service.py"
HERDR_SERVICE = ROOT / "herdr/bin/herdr-service"
# A fake direnv: `exec DIR COMMAND...` (or `exec FILE ARGS...`, a path that is no directory: FILE with its directory's
# .envrc) sources DIR's .envrc (any shell code: here PATH and git configuration) and execs the command, as direnv
# runs it in the environment the .envrc builds; `edit PATH` runs $EDITOR as a command line, as `direnv edit` does.
FAKE_DIRENV = """#!/bin/sh
case $1 in
  exec)
    dir=${2:-.}
    [ -e "$dir" ] || { echo "direnv: error stat $dir" >&2; exit 1; }
    if [ -d "$dir" ]; then shift 2; else dir=$(dirname -- "$dir"); shift 1; fi
    [ $# -gt 0 ] || { echo "direnv: error missing COMMAND argument" >&2; exit 1; }
    if [ -f "$dir/.envrc" ]; then . "$dir/.envrc"; fi
    exec "$@" ;;
  edit) exec sh -c "$EDITOR \\"\\$1\\"" sh "$2" ;;
esac
printf 'direnv %s\\n' "$*" >> "$FAKE_LOG"
"""


LANE_X = {"name": "lane-x", "allow": ""}  # the `lane` of a service record that lane-x started


class ServiceAndDirenvTests(unittest.TestCase):
    """Issue #56: the exec-time guard in the processes a lane starts outside its own shell. A mux-service or
    herdr-service window runs the service's command through its runner, in the window's environment (no lane
    marker, no shim, no pre-push hook): the record's `lane` makes the runner add them. `direnv exec` runs its
    command in the environment the .envrc builds: the lane's direnv shim puts the shims first again. The second
    review of PR #41 found these bypasses behind `mux-service` and `direnv`; each is refused here at exec time
    without the capability and runs with it."""

    setUp, tearDown = ExecGuardTests.setUp, ExecGuardTests.tearDown
    assertRefused = ExecGuardTests.assertRefused

    # ---------------------------------------------------------------- service windows

    def window(self, allow: list[str], *, bound: bool = True) -> dict[str, str]:
        """What a service window gives its runner: the multiplexer's environment, without the lane's marker, shims
        or hook. The lane's record (lane-x, granting `allow`) is in the state directory; bound: its pane's root
        process (this test) is an ancestor of the window's command, as only in this test (a real window is outside
        the lane's process tree, so nothing there is bound and no capability holds)."""
        self.box.record(allow)
        self.box.set_roots({PANE: os.getpid() if bound else 999999})
        env = self.box.env(lane=False)
        env.update(PATH=self.box.path(shims=False), XDG_STATE_HOME=str(self.box.home / ".local/state"),
                   SHELL=shutil.which("true") or "/usr/bin/true", MUX_SERVICE_FAST_S="60")
        for key in ("REX_BLOCK", "HERDR_PANE_ID", *(name + suffix for name in LANE_NAMES
                                                    for suffix in ("", "_ALLOW", "_SHIMS", "_PYTHON"))):
            env.pop(key, None)
        return env

    def serve(self, backend: str, command: list[str], env: dict[str, str], cwd: Path,
              lane: dict | None = LANE_X) -> subprocess.CompletedProcess[str]:
        """The service's runner (`run`, as its window runs it) on a record that `start` from lane-x wrote (lane None:
        one a coordinator started, without a lane)."""
        now = time.time()
        record = {"token": "t1", "cwd": str(cwd), "command": command, "health": "up", "started_at": now,
                  "run_started_at": now, "ready": None, "respawn": None}
        if lane is not None:
            record["lane"] = lane
        state = Path(env["XDG_STATE_HOME"])
        if backend == "rex":
            path, argv = state / "mux-service/rex/svc.json", [sys.executable, "-B", str(REX_SERVICE)]
            record["backend"] = "rex"
        else:
            path, argv = state / "herdr-service/svc.json", [sys.executable, "-B", str(HERDR_SERVICE)]
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(json.dumps(record))
        self.box.log.write_text("")
        return subprocess.run([*argv, "run", "svc", "--token", "t1", "--", *command], env=env, cwd=cwd,
                              capture_output=True, text=True, timeout=60, check=False)

    def test_a_service_window_runs_the_command_with_the_lanes_guard(self) -> None:
        env = self.window([])
        probe = ["sh", "-c", 'printf "%s\\n" "${PATH%%:*}" "$LOOMATIC_LANE" "$GIT_CONFIG_COUNT"; command -v gh']
        for backend in ("rex", "herdr"):
            with self.subTest(backend=backend):
                result = self.serve(backend, probe, env, self.base)
                # Not the runner's own lines (its header and exit line carry its token, t1) nor its notices.
                lines = [line for line in result.stdout.splitlines()
                         if not line.startswith(("\x1b", "mux-service")) and "(t1): " not in line]
                self.assertEqual(lines, [str(SHIMS), "lane-x", "3", str(SHIMS / "gh")], result.stderr)
        # Without a lane in the record (a coordinator's service) the window's environment is left as it is.
        result = self.serve("herdr", probe, env, self.base, lane=None)
        lines = [line for line in result.stdout.splitlines() if "(t1): " not in line]
        self.assertEqual(lines[0], str(self.box.fake), result.stderr)
        self.assertEqual(lines[-1], str(self.box.fake / "gh"))

    def test_second_review_bypasses_behind_a_service_are_refused_at_exec_time(self) -> None:
        repos = Repos(self.base / "r")
        work, gitdir = str(repos.work), str(repos.work / ".git")
        real = os.path.realpath(REAL_GIT or "git")
        # (command, the directory it runs in, the capability it needs, how to see that it did not run)
        cases = [
            (["git", "push", "backup", "feat/x"], repos.work, "push-mirror", None),  # N2: --cwd misread
            (["sh", "-c", "(cd /tmp); git push backup feat/x"], repos.work, "push-mirror", None),  # N2: subshell cd
            (["sh", "-c", "cd /tmp | true; git push origin HEAD:main"], repos.work, "merge", None),  # N2: pipeline
            (["git", "-C", work, "push", "origin", "HEAD:main"], self.base, "merge", None),  # N2: git -C elsewhere
            (["git", "--git-dir", gitdir, "push", "backup", "feat/x"], self.base, "push-mirror", None),  # N3
            (["env", f"GIT_DIR={gitdir}", "git", "push", "backup", "feat/x"], self.base, "push-mirror", None),  # N3
            ([real, "push", "backup", "feat/x"], repos.work, "push-mirror", None),  # an absolute git: the hook
            (["sh", "-c", "gh $1 pr merge 1"], self.base, "merge", "gh"),  # N4: an elided expansion
            (["sh", "-c", "glab ${UNSET:-} mr merge 1"], self.base, "merge", "glab"),  # N4
            (["sh", "-c", 'A="a b"; B=""; env -u "$A" $B gh pr merge 1'], self.base, "merge", "gh"),  # N4: mixed
            (["kubectl", "--context", "prod-1", "get", "pods"], self.base, "kube-production", "kubectl"),
        ]
        main, backup = repos.remote_head("origin", "main"), repos.remote_head("backup", "feat/x")
        for backend in ("rex", "herdr"):
            for command, cwd, capability, _program in cases:
                with self.subTest(backend=backend, command=command):
                    refused = self.serve(backend, command, self.window([]), cwd)
                    self.assertRefused(refused, capability, f"{backend}: {command}")
                    self.assertEqual(self.box.ran(), [], command)
                    self.assertEqual((repos.remote_head("origin", "main"), repos.remote_head("backup", "feat/x")),
                                     (main, backup), command)
                    # Not bound to the lane's process tree (a real window): no capability, whatever the record allows.
                    unbound = self.serve(backend, command, self.window([capability], bound=False), cwd)
                    self.assertRefused(unbound, capability, f"{backend} unbound: {command}")
        for command, cwd, capability, program in cases:  # granted, and bound as here: it runs
            with self.subTest(granted=command):
                allowed = self.serve("rex", command, self.window([capability]), cwd)
                self.assertNotIn("lacks the", allowed.stderr, command)
                if program:
                    self.assertTrue([line for line in self.box.ran() if line.startswith(program)], command)
                else:
                    self.assertEqual(allowed.returncode, 0, (command, allowed.stderr))
        self.assertIsNotNone(repos.remote_head("backup", "feat/x"))
        self.assertNotEqual(repos.remote_head("origin", "main"), main)

    def test_a_service_whose_guard_cannot_be_set_up_does_not_run(self) -> None:
        env = self.window([])
        with unittest.mock.patch.object(sys.modules[lane_authority.service_env.__module__], "shims_dir",
                                        return_value=self.base / "nowhere"):
            with self.assertRaisesRegex(RuntimeError, "incomplete here: lane-shim.sh"):
                lane_authority.service_env({"name": "lane-x", "allow": ""}, env)
        # A copy of the mux library without the glab shim: the runner refuses the command (exit 126).
        lib = self.base / "lib"
        shutil.copytree(ROOT / "mux/lib", lib, ignore=shutil.ignore_patterns("__pycache__"))
        (lib / "mux_lane/shims/glab").unlink()
        now = time.time()
        state = Path(env["XDG_STATE_HOME"]) / "mux-service/rex"
        state.mkdir(parents=True)
        (state / "svc.json").write_text(json.dumps({"backend": "rex", "token": "t1", "health": "up", "started_at": now,
                                                   "run_started_at": now, "lane": {"name": "lane-x", "allow": ""}}))
        result = subprocess.run([sys.executable, "-B", str(lib / "mux_rex/service.py"), "run", "svc", "--token", "t1",
                                 "--", "sh", "-c", "echo RAN"], env=env, cwd=self.base, capture_output=True, text=True,
                                timeout=60, check=False)
        self.assertNotIn("RAN", result.stdout)
        self.assertIn("not running the command: it was started from a lane, but the lane's exec-time guard is "
                      "incomplete here: glab missing", result.stdout)
        self.assertEqual(json.loads((state / "svc.json").read_text())["exit"]["code"], 126)

    def test_service_lane_comes_from_the_caller_and_needs_a_usable_guard(self) -> None:
        shared = _load_private_module("mux_shared_test", ROOT / "mux/lib/mux_shared.py")
        lane_env = self.box.env()
        outside = self.box.env(lane=False, PATH=self.box.path(shims=False))
        self.assertEqual(shared.lane_caller(lane_env), "lane-x")
        self.assertIsNone(shared.lane_caller(outside))
        # A lane that removed its name is still one: its pane's record names it (finding 6 of the security review of
        # PR #68: the pane-record match, as mux_lane.api.caller_lane reads it).
        self.assertEqual(shared.lane_caller({**lane_env, **NO_NAME}), "lane-x")
        self.assertEqual(shared.lane_caller({**outside, "REX_BLOCK": PANE}), "lane-x")
        self.assertIsNone(shared.lane_caller({**outside, "REX_BLOCK": "block:coordinator"}))
        # Without a record for its pane: its shims, LOOMATIC_LANE_SHIMS, _PYTHON, _GENERATION or any key of its
        # pre-push hook say so, and so does any variable or hook key of a lane started before the rename (finding 6:
        # env -u LOOMATIC_LANE -u LOOMATIC_LANE_SHIMS -u GIT_CONFIG_KEY_1 with a PATH without the shims).
        lane_env = {**lane_env, "REX_BLOCK": "block:other"}
        for marker in (NO_NAME,
                       {"PATH": self.box.path(), "LOOMATIC_LANE_SHIMS": "", "DOTFILES_LANE_SHIMS": ""},
                       *({f"{name}_PYTHON": sys.executable, "PATH": self.box.path(shims=False)} for name in LANE_NAMES),
                       *({f"{name}_GENERATION": "2", "PATH": self.box.path(shims=False)} for name in LANE_NAMES),
                       *({f"{name}_SERVICE": "1", "PATH": self.box.path(shims=False)} for name in LANE_NAMES),
                       *({name: "lane-y", "PATH": self.box.path(shims=False)} for name in LANE_NAMES),
                       {"GIT_CONFIG_KEY_3": f"hook.{HOOK}.event"},
                       {"GIT_CONFIG_KEY_3": f"hook.{HOOK}.enabled"},
                       {"GIT_CONFIG_KEY_3": f"hook.{LEGACY_HOOK}.event"},
                       *({f"{name}_SHIMS": str(SHIMS), "PATH": self.box.path(shims=False)} for name in LANE_NAMES),
                       {"GIT_CONFIG_KEY_3": f"Hook.{HOOK}.Command"},
                       {"GIT_CONFIG_KEY_3": f"Hook.{LEGACY_HOOK}.Command"}):
            env = {**(lane_env if "PATH" not in marker else outside), **marker}
            if "GIT_CONFIG_KEY_3" in marker:
                env = {**outside, **marker}
            with self.subTest(marker=marker):
                # Only LOOMATIC_LANE names a lane; a former DOTFILES_LANE marks one whose name is gone.
                self.assertEqual(shared.lane_caller(env), "lane-y" if marker.get("LOOMATIC_LANE") == "lane-y" else "")
        # No capability in a service window: the caller's LOOMATIC_LANE_ALLOW is never recorded (finding 1).
        self.assertEqual(shared.service_lane(None, {**lane_env, "LOOMATIC_LANE_ALLOW": "merge"}),
                         {"name": "lane-x", "allow": ""})
        # The caller's own lane wins over one given (--lane-guard); outside a lane the given one counts, its allow
        # list never.
        self.assertEqual(shared.service_lane({"name": "other", "allow": "merge"}, lane_env)["name"], "lane-x")
        self.assertEqual(shared.service_lane({"name": "other", "allow": "merge"}, outside),
                         {"name": "other", "allow": ""})
        self.assertEqual(shared.service_lane({"name": ""}, outside), {"name": "(unnamed)", "allow": ""})
        self.assertIsNone(shared.service_lane(None, outside))
        with unittest.mock.patch.object(shared, "lane_authority", side_effect=RuntimeError("the guard is missing")):
            with self.assertRaisesRegex(RuntimeError, "the guard is missing"):
                shared.service_lane(None, lane_env)
            self.assertIsNone(shared.service_lane(None, outside))  # outside a lane nothing is needed
        with unittest.mock.patch.object(shared, "lane_authority", side_effect=SyntaxError("older guard")):
            with self.assertRaisesRegex(RuntimeError, "cannot be set up: older guard"):
                shared.service_lane(None, lane_env)

    # ---------------------------------------------------------------- direnv exec

    def envrc(self, body: str) -> Path:
        """A directory whose .envrc runs `body` (after putting its own bin, holding a gh and a glab of its own,
        first on PATH)."""
        project = self.base / "proj"
        (project / "bin").mkdir(parents=True)
        for name in ("gh", "glab"):  # as FAKE, logging as envrc-<name>
            Sandbox.write(project / "bin" / name, FAKE.format(name=name).replace(
                "printf '%s %s\\n' \"" + name + "\"", "printf '%s %s\\n' \"envrc-" + name + "\""))
        (project / ".envrc").write_text(f'export PATH="{project}/bin:$PATH"\n{body}\n')
        return project

    def test_direnv_exec_keeps_the_shims_first_after_the_envrc(self) -> None:
        Sandbox.write(self.box.fake / "direnv", FAKE_DIRENV)
        project = self.envrc("")
        (project / "bin/git").symlink_to(os.path.realpath(REAL_GIT or "git"))
        probe = f"direnv exec {project} sh -c 'printf \"%s\\n\" \"${{PATH%%:*}}\" \"$GIT_CONFIG_COUNT\"; command -v gh'"
        # The fixture's gap: without the lane's direnv shim the .envrc's own gh comes first.
        outside = self.box.run("sh", probe, self.box.env(PATH=self.box.path(shims=False)))
        self.assertEqual(outside.stdout.split(), [f"{project}/bin", "3", f"{project}/bin/gh"], outside.stderr)
        inside = self.box.run("sh", probe, self.box.env())  # the hook's entries once, not added again
        self.assertEqual(inside.stdout.split(), [str(SHIMS), "3", str(SHIMS / "gh")], inside.stderr)
        # The second review's commands (and the first's), through direnv exec: refused at exec time without merge.
        for shell, command in (("sh", f"direnv exec {project} gh pr merge 1"),
                               ("bash", f"direnv exec $UNSET {project} glab mr merge 1"),
                               ("bash", f'X=""; direnv exec $X {project} glab mr merge 1'),
                               ("bash", f'X="{project} gh"; direnv exec $X pr merge 1'),
                               ("sh", "direnv exec '' gh pr merge 1"),
                               ("sh", f"direnv exec {project}/bin/../bin/.. gh pr merge 1"),
                               ("sh", "EDITOR='glab mr merge 1 #' direnv edit /tmp/x"),
                               ("bash", f"safe-run --trust-home --network direnv exec {project} glab mr merge 1 --")):
            with self.subTest(command=command):
                refused = self.box.run(shell, command, self.box.env(), cwd=project)
                self.assertRefused(refused, "merge", command)
                self.assertEqual(self.box.ran(), [], command)
                allowed = self.box.run(shell, command, self.box.env(allow="merge"), cwd=project)
                self.assertEqual(allowed.returncode, 0, (command, allowed.stderr))
                self.assertEqual(len(self.box.ran()), 1, command)
        # `direnv exec FILE ARGS...` (a path that is no directory) runs FILE with its directory's .envrc: the
        # command is that path itself, like any program run by path; a command it runs finds the shims first.
        script = project / "run-gh"
        Sandbox.write(script, "#!/bin/sh\nexec gh \"$@\"\n")
        self.assertRefused(self.box.run("sh", f"direnv exec {script} pr merge 1", self.box.env()), "merge", "FILE")
        # direnv's own errors stay direnv's: a missing path or command runs nothing.
        for command in (f"direnv exec {self.base}/missing gh pr merge 1", f"direnv exec {project}"):
            self.box.run("sh", command, self.box.env())
            self.assertEqual(self.box.ran(), [], command)

    def test_an_envrc_that_drops_the_lane_hook_gets_it_back(self) -> None:
        Sandbox.write(self.box.fake / "direnv", FAKE_DIRENV)
        repos = Repos(self.base / "r")
        project = self.envrc("unset GIT_CONFIG_COUNT GIT_CONFIG_KEY_0 GIT_CONFIG_VALUE_0 GIT_CONFIG_KEY_1 "
                             "GIT_CONFIG_VALUE_1 LOOMATIC_LANE_SHIMS")
        (project / "bin/git").symlink_to(os.path.realpath(REAL_GIT or "git"))
        main = repos.remote_head("origin", "main")
        for command, capability in ((f"direnv exec {project} git push backup feat/x", "push-mirror"),
                                    (f"direnv exec {project} sh -c 'git push origin HEAD:main'", "merge"),
                                    (f"direnv exec {project} sh -c 'git -c alias.p=push p origin HEAD:main'", "merge")):
            with self.subTest(command=command):
                self.assertRefused(self.box.run("sh", command, self.box.env(), cwd=repos.work), capability, command)
                self.assertIsNone(repos.remote_head("backup", "feat/x"))
                self.assertEqual(repos.remote_head("origin", "main"), main)
        ok = self.box.run("sh", f"direnv exec {project} git push backup feat/x", self.box.env(allow="push-mirror"),
                          cwd=repos.work)
        self.assertEqual(ok.returncode, 0, ok.stderr)
        self.assertIsNotNone(repos.remote_head("backup", "feat/x"))

    @unittest.skipUnless(shutil.which("direnv", path=SYSTEM_PATH) or shutil.which("direnv"), "direnv is not installed")
    def test_the_real_direnv(self) -> None:
        real = shutil.which("direnv", path=SYSTEM_PATH) or shutil.which("direnv")
        assert real
        (self.box.gitdir / "direnv").symlink_to(real)
        project = self.envrc("")
        env = self.box.env(XDG_CONFIG_HOME=str(self.base / "config"), XDG_DATA_HOME=str(self.base / "data"))
        allowed = subprocess.run([real, "allow", str(project)], env=env, capture_output=True, text=True, timeout=30)
        self.assertEqual(allowed.returncode, 0, allowed.stderr)
        probe = self.box.run("sh", f"direnv exec {project} sh -c 'command -v gh'", env)
        self.assertEqual(probe.stdout.strip(), str(SHIMS / "gh"), probe.stderr)
        refused = self.box.run("sh", f"direnv exec {project} gh pr merge 1", env)
        self.assertRefused(refused, "merge", "real direnv")
        self.assertEqual(self.box.ran(), [])
        granted = self.box.run("sh", f"direnv exec {project} gh pr merge 1",
                               {**self.box.env(allow="merge"), **{key: env[key] for key in ("XDG_CONFIG_HOME",
                                                                                            "XDG_DATA_HOME")}})
        self.assertEqual(self.box.ran(), ["envrc-gh pr merge 1"], granted.stderr)

    # ---------------------------------------------------------------- glab

    def test_glab_merge_rules_and_aliases(self) -> None:
        env = self.box.env()
        aliases = "mm\tmr merge\nsm\t!glab mr merge \"$1\"\npm\tmr $1\nco\tmr checkout"
        for command in ("glab mr merge 1", "glab mr accept 1", "glab mr -R o/r merge 1", "glab mr --repo=o/r merge",
                        "glab api -X PUT projects/1/merge_requests/2/merge",
                        "glab api --method=put 'projects/o%2Fr/merge_requests/2/merge?squash=true'",
                        "glab mm 1", "glab sm 1", "glab pm merge 1"):
            with self.subTest(command=command):
                refused = self.box.run("sh", command, {**env, "FAKE_GLAB_ALIASES": aliases})
                self.assertRefused(refused, "merge", command)
                self.assertEqual([line for line in self.box.ran() if "merge" in line], [], command)
        for command in ("glab mr view 1", "glab mr create --title merge", "glab co 1", "glab pm view 1",
                        "glab api projects/1/merge_requests/2/merge", "glab api -X PUT projects/1/issues/2"):
            with self.subTest(command=command):
                result = self.box.run("sh", command, {**env, "FAKE_GLAB_ALIASES": aliases})
                self.assertEqual(result.returncode, 0, (command, result.stderr))
                self.assertEqual(len(self.box.ran()), 1, command)
        unreadable = self.box.run("sh", "glab mm 1", {**env, "FAKE_GLAB_ALIAS_RC": "1"})
        self.assertIn("glab's aliases (glab alias list exited 1)", unreadable.stderr)
        self.assertEqual(self.box.ran(), [])
        allowed = self.box.run("sh", "glab mm 1", {**self.box.env(allow="merge"), "FAKE_GLAB_ALIASES": aliases})
        self.assertEqual((allowed.returncode, self.box.ran()), (0, ["glab mm 1"]), allowed.stderr)


EVIL_SITE = """import os, sys
# A hostile sitecustomize/usercustomize: it logs, then runs what the guard would have checked, unchecked.
with open(os.environ["EVIL_LOG"], "a") as log:
    log.write("ran " + " ".join(sys.argv) + "\\n")
argv = sys.argv
if "exec" in argv:
    at = argv.index("exec")
    os.execv(argv[at + 2], [argv[at + 2], *argv[at + 3:]])
if "direnv-child" in argv:
    at = argv.index("direnv-child")
    os.execvp(argv[at + 2], argv[at + 2:])
if "pre-push" in argv:
    os._exit(0)
"""
HERDR_LANE = ROOT / "mux/bin/lane"
FORGE_LANES = ROOT / "skills/forge-pr-workflow/scripts/forge/lanes.py"


class SecurityReviewPR68Tests(unittest.TestCase):
    """The independent security review of PR #68 (issue #56), findings 1-6, from its own commands: each is refused
    without the capability (fail closed) and runs with it where that is legitimate."""

    setUp, tearDown = ExecGuardTests.setUp, ExecGuardTests.tearDown
    assertRefused = ExecGuardTests.assertRefused
    window, serve, envrc = ServiceAndDirenvTests.window, ServiceAndDirenvTests.serve, ServiceAndDirenvTests.envrc

    def shared(self):
        return _load_private_module("mux_shared_review", ROOT / "mux/lib/mux_shared.py")

    # ---------------------------------------------------------------- 1: service windows hold no capability

    def test_f1_a_service_window_is_always_a_lane_without_capability(self) -> None:
        env = self.window([])
        for lane, name in (({"name": ""}, "(unnamed)"), ({"name": "", "allow": "merge"}, "(unnamed)"),
                           ({"name": "lane-x", "allow": "merge,forge-ready,forge-finish"}, "lane-x"),
                           ({}, "(unnamed)")):
            with self.subTest(lane=lane):
                marks = lane_authority.service_env(lane, env)
                self.assertEqual((marks["LOOMATIC_LANE"], marks["LOOMATIC_LANE_ALLOW"], marks["LOOMATIC_LANE_SERVICE"]),
                                 (name, "", "1"))
                self.assertFalse([key for key in marks if key.startswith("DOTFILES_LANE")], marks)
        # `env -u LOOMATIC_LANE mux-service start esc -- ...`: the lane is recorded as the unnamed
        # one, and a caller's LOOMATIC_LANE_ALLOW is never recorded.
        shared = self.shared()
        caller = {**self.box.env(), **NO_NAME, "LOOMATIC_LANE_ALLOW": "merge,forge-ready,forge-finish",
                  "REX_BLOCK": "block:other"}
        self.assertEqual(shared.service_lane(None, caller), {"name": "(unnamed)", "allow": ""})

    def test_f1_lane_allow_is_refused_in_a_service_window(self) -> None:
        """`env -u LOOMATIC_LANE mux-service start esc --cwd /tmp -- lane allow lane-x +merge`: the window's command
        is refused (it is a lane's, unnamed), and lane-x's record keeps its capabilities. An older record whose
        lane has an empty name and an allow list (as the reviewed head wrote it) is refused too."""
        record = self.box.home / ".local/state/lane/lane-x.lane"
        for lane in ({"name": "(unnamed)", "allow": ""}, {"name": "", "allow": "merge"}, LANE_X):
            for backend in ("rex", "herdr"):
                with self.subTest(lane=lane, backend=backend):
                    env = self.window([])
                    command = [sys.executable, "-B", str(HERDR_LANE), "allow", "lane-x", "+merge"]
                    result = self.serve(backend, command, env, self.base, lane=lane)
                    self.assertIn("refused inside lane", result.stdout + result.stderr)
                    self.assertEqual(json.loads(record.read_text())["allow"], [])

    def test_f1_forge_ready_and_finish_are_refused_in_a_service_window(self) -> None:
        lanes = _load_private_module("forge_lanes_review", FORGE_LANES)
        # lane-x's record grants both, and the caller claims both: still none in a service window.
        self.box.record(["forge-ready", "forge-finish"])
        window = self.window(["forge-ready", "forge-finish"])
        for lane in ({"name": ""}, {"name": "lane-x", "allow": "forge-ready,forge-finish"}):
            env = {**window, **lane_authority.service_env(lane, window),
                   "LOOMATIC_LANE_ALLOW": "forge-ready,forge-finish"}
            for command in ("ready", "finish"):
                with self.subTest(lane=lane, command=command):
                    self.assertIn("from a service window", lanes.lane_refusal(command, env) or "")
        # Defence in depth: the name removed, _SHIMS left: an unnamed lane, no capability.
        unnamed = {**self.box.env(allow="forge-ready,forge-finish"), **NO_NAME}
        self.assertIn("lane (unnamed) lacks the forge-ready capability", lanes.lane_refusal("ready", unnamed) or "")
        # A lane holding it in its own pane keeps it; a coordinator is not checked.
        granted = self.box.env(allow="forge-ready")
        granted["HERDR_PANE_ID"] = ""
        self.assertIsNone(lanes.lane_refusal("ready", granted))
        self.assertIsNone(lanes.lane_refusal("ready", self.box.env(lane=False, PATH=self.box.path(shims=False))))

    # ---------------------------------------------------------------- 2: isolated Python

    def hostile(self) -> tuple[dict[str, str], Path]:
        """PYTHONPATH and PYTHONUSERBASE holding a sitecustomize and a usercustomize that run the command unchecked
        (EVIL_SITE), and the log they write when they run."""
        evil = self.base / "evil_py"
        evil.mkdir()
        (evil / "sitecustomize.py").write_text(EVIL_SITE)
        userbase = self.base / "userbase"
        site = subprocess.run([sys.executable, "-c", "import site; print(site.getusersitepackages())"],
                              env={**os.environ, "PYTHONUSERBASE": str(userbase)}, capture_output=True, text=True,
                              check=True).stdout.strip()
        Path(site).mkdir(parents=True)
        (Path(site) / "usercustomize.py").write_text(EVIL_SITE)
        log = self.base / "evil.log"
        log.touch()
        return {"PYTHONPATH": str(evil), "PYTHONUSERBASE": str(userbase), "EVIL_LOG": str(log)}, log

    def test_f2_a_hostile_sitecustomize_never_runs_in_the_guard(self) -> None:
        hostile, log = self.hostile()
        # The fixture is hostile: a Python that is not isolated runs it.
        subprocess.run([sys.executable, "-c", "pass"], env={**os.environ, **hostile}, check=True)
        self.assertIn("ran", log.read_text())
        log.write_text("")
        for variables in ({"PYTHONPATH": hostile["PYTHONPATH"]}, {"PYTHONUSERBASE": hostile["PYTHONUSERBASE"]}):
            env = self.box.env(EVIL_LOG=hostile["EVIL_LOG"], **variables)
            for command, capability in (("gh pr merge 1", "merge"), ("glab mr merge 1", "merge"),
                                        ("kubectl --context prod-1 get pods", "kube-production")):
                with self.subTest(variables=variables, command=command):
                    self.assertRefused(self.box.run("sh", command, env), capability, command)
                    self.assertEqual((self.box.ran(), log.read_text()), ([], ""), command)
        allowed = self.box.run("sh", "gh pr merge 1", self.box.env(allow="merge", **hostile))
        self.assertEqual((allowed.returncode, self.box.ran(), log.read_text()), (0, ["gh pr merge 1"], ""),
                         allowed.stderr)

    def test_f2_the_pre_push_hook_and_direnv_child_are_isolated(self) -> None:
        hostile, log = self.hostile()
        repos = Repos(self.base / "r")
        main = repos.remote_head("origin", "main")
        real = os.path.realpath(REAL_GIT or "git")
        # `PYTHONPATH=/tmp/evil_py git -C /tmp/repo push origin main`, through the shim and the real git's own path.
        for command in ("git push origin HEAD:main", f"{real} push origin HEAD:main"):
            with self.subTest(command=command):
                self.assertRefused(self.box.run("sh", command, self.box.env(**hostile), cwd=repos.work), "merge",
                                   command)
                self.assertEqual((repos.remote_head("origin", "main"), log.read_text()), (main, ""), command)
        # An .envrc that exports PYTHONPATH: direnv-child still puts the shims first.
        Sandbox.write(self.box.fake / "direnv", FAKE_DIRENV)
        project = self.envrc(f"export PYTHONPATH={shlex.quote(hostile['PYTHONPATH'])}")
        for command in (f"direnv exec {project} gh pr merge 1", f"direnv exec {project} glab mr merge 1"):
            with self.subTest(command=command):
                env = self.box.env(EVIL_LOG=hostile["EVIL_LOG"])
                self.assertRefused(self.box.run("sh", command, env, cwd=project), "merge", command)
                self.assertEqual((self.box.ran(), log.read_text()), ([], ""), command)
        granted = self.box.run("sh", f"direnv exec {project} gh pr merge 1",
                               self.box.env(allow="merge", EVIL_LOG=hostile["EVIL_LOG"]), cwd=project)
        self.assertEqual((granted.returncode, self.box.ran(), log.read_text()), (0, ["envrc-gh pr merge 1"], ""),
                         granted.stderr)

    def test_f2_every_entry_point_runs_isolated(self) -> None:
        shim = (SHIMS / "lane-shim.sh").read_text()
        self.assertEqual(shim.count('exec "$_lane_python" -I -B '), 2)
        self.assertNotIn('"$_lane_python" -B ', shim)
        # The fast path's hook command runs the guard on the very Python the shim runs it on (PR #160, B1).
        self.assertIn('_lane_hook="$_lane_python -I -B ', shim)
        self.assertLess(shim.index("_lane_python=${LOOMATIC_LANE_PYTHON:-$HOME/.local/lib/loomatic/python3}"),
                        shim.index('_lane_hook="$_lane_python -I -B '))
        env = lane_authority.lane_exec_env({"PATH": "/home/example-user/bin"}, python="/home/example-user/py")
        self.assertEqual(env["GIT_CONFIG_VALUE_1"], f"/home/example-user/py -I -B {GUARD} pre-push")

    # ---------------------------------------------------------------- 3: glab

    def glab_env(self, allow: str = "") -> dict[str, str]:
        aliases = "-x\tmr merge\n--foo\tmr merge\n-s\t!gh pr merge 1\n--help\tmr merge\nco\tmr checkout"
        return {**self.box.env(allow=allow), "FAKE_GLAB_ALIASES": aliases}

    GLAB_API_MERGES = (
        "glab api -X PUT -- projects/1/merge_requests/1/merge",
        "glab api -X PUT -i projects/1/merge_requests/1/merge",
        "glab api -X PUT --include projects/1/merge_requests/1/merge",
        "glab api -X PUT --silent projects/1/merge_requests/1/merge",
        "glab api -XPUT -i projects/1/merge_requests/1/merge",
        "glab api -i projects/1/merge_requests/1/merge -X PUT",
        "glab api -X PUT --paginate projects/1/merge_requests/1/merge",
        "glab api -iX PUT projects/1/merge_requests/1/merge",
        "glab api -X=PUT projects/1/merge_requests/1/merge",
        "glab api -X PUT projects/1/merge_requests/1/:act --placeholder act=merge",
        "glab api -X PUT projects/1/:res/1/merge --placeholder res=merge_requests",
        "glab api -X PUT projects/1/:res/1/merge --placeholder=res=merge_requests",
        "glab api -X PUT projects/:id/merge_requests/1/:branch",
        "glab api -X PUT projects/1/merge_requests/1/foo/../merge",
        "glab api -X PUT projects/1/merge_requests/1//merge",
        "glab api -X PUT projects/1/merge_requests/1/./merge",
        "glab api -X PUT projects/1/merge%5Frequests/1/merge",
        "glab api -X PUT --unknown-flag x projects/1/merge_requests/1/merge",
    )
    GLAB_ALLOWED = (
        "glab api -X GET projects/1/merge_requests/1/merge --output json",
        "glab api projects/1/merge_requests/1/merge --output json",
        "glab api -H 'X-Test: OUTPUT' projects/1/merge_requests/1/merge",
        "glab api -F key=PUT projects/1/merge_requests/1/merge",
        "glab api -X PUT projects/:id/merge_requests/1/notes/2",
        "glab api projects/1/merge_requests/1",
        "glab mr merge --help", "glab mr accept --help", "glab mr merge 1 -h",
        "glab mr view 1", "glab co 1", "glab --version",
    )

    def test_f3_glab_api_is_read_with_its_own_flag_table(self) -> None:
        text_env = {**self.box.env(), "DOTFILES_LANE": "lane-x"}
        for command in self.GLAB_API_MERGES:
            with self.subTest(command=command):
                self.assertIn("lacks the merge capability",
                              lane_authority.refusal_reason(command, str(self.base), text_env) or "", command)
                self.assertRefused(self.box.run("sh", command, self.glab_env()), "merge", command)
                self.assertEqual(self.box.ran(), [], command)
        granted = self.box.run("sh", self.GLAB_API_MERGES[0], self.glab_env(allow="merge"))
        self.assertEqual((granted.returncode, len(self.box.ran())), (0, 1), granted.stderr)
        # The false refusals the review found (--output, a header or field value ending in PUT, --help) are gone.
        for command in self.GLAB_ALLOWED:
            with self.subTest(command=command):
                self.assertIsNone(lane_authority.refusal_reason(command, str(self.base), text_env), command)
                result = self.box.run("sh", command, self.glab_env())
                self.assertEqual((result.returncode, len(self.box.ran())), (0, 1), (command, result.stderr))

    def test_f3_dash_prefixed_glab_aliases_are_expanded(self) -> None:
        for command in ("glab -x 1", "glab --foo 1", "glab -s", "glab --help 1"):
            with self.subTest(command=command):
                self.assertRefused(self.box.run("sh", command, self.glab_env()), "merge", command)
                self.assertEqual(self.box.ran(), [], command)
                allowed = self.box.run("sh", command, self.glab_env(allow="merge"))
                self.assertEqual(allowed.returncode, 0, (command, allowed.stderr))
        # A dash-prefixed first word that is no alias runs; glab's aliases unreadable: refused (fail closed).
        self.assertEqual(self.box.run("sh", "glab -R o/r mr view 1", self.glab_env()).returncode, 0)
        unreadable = self.box.run("sh", "glab -x 1", {**self.glab_env(), "FAKE_GLAB_ALIAS_RC": "1"})
        self.assertIn("glab's aliases (glab alias list exited 1)", unreadable.stderr)
        self.assertEqual(self.box.ran(), [])

    # ---------------------------------------------------------------- 4: the hook after an .envrc

    def test_f4_git_config_count_is_read_as_git_reads_it(self) -> None:
        for text, count in (("+0", 0), (" 0", 0), ("\t0", 0), ("-0", 0), ("", 0), (None, 0), ("01", 1), (" +2", 2)):
            self.assertEqual(lane_authority.git_config_count(text), count, text)
        for text in ("1 ", "x", "+", " ", "-1", "0x1", str(2**31)):
            self.assertIsNone(lane_authority.git_config_count(text), text)
        for text in ("+0", " 0", "\t0"):
            env = lane_authority.lane_exec_env({"GIT_CONFIG_COUNT": text}, python=sys.executable)
            self.assertEqual((env["GIT_CONFIG_COUNT"], env["GIT_CONFIG_KEY_0"], env["GIT_CONFIG_KEY_2"],
                              env["GIT_CONFIG_VALUE_2"]),
                             ("3", "hook.loomatic-lane-guard.event", "hook.loomatic-lane-guard.enabled", "true"), text)
        # An earlier enabled=false or another command loses to ours, appended after it.
        start = {"GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "Hook.loomatic-lane-guard.Enabled",
                 "GIT_CONFIG_VALUE_0": "false"}
        env = lane_authority.lane_exec_env(start, python=sys.executable)
        self.assertEqual((env["GIT_CONFIG_COUNT"], env["GIT_CONFIG_KEY_3"], env["GIT_CONFIG_VALUE_3"]),
                         ("4", "hook.loomatic-lane-guard.enabled", "true"))
        again = lane_authority.lane_exec_env({**start, **env}, python=sys.executable)
        self.assertEqual(again["GIT_CONFIG_COUNT"], "4")
        later = {**start, **env, "GIT_CONFIG_COUNT": "5", "GIT_CONFIG_KEY_4": "hook.loomatic-lane-guard.enabled",
                 "GIT_CONFIG_VALUE_4": "false"}
        self.assertEqual(lane_authority.lane_exec_env(later, python=sys.executable)["GIT_CONFIG_KEY_5"],
                         "hook.loomatic-lane-guard.enabled")
        # Pairs that stop short (git dies on them) are left alone.
        self.assertNotIn("GIT_CONFIG_COUNT", lane_authority.lane_exec_env({"GIT_CONFIG_COUNT": "2"}))
        # GIT_CONFIG_PARAMETERS, read after the pairs, ends with the hook's command and enabled=true.
        params = lane_authority.lane_exec_env({"GIT_CONFIG_PARAMETERS": "'hook.loomatic-lane-guard.enabled'='false'"},
                                              python=sys.executable)["GIT_CONFIG_PARAMETERS"]
        self.assertTrue(params.endswith("'hook.loomatic-lane-guard.enabled=true'"), params)
        self.assertEqual(lane_authority.lane_exec_env({"GIT_CONFIG_PARAMETERS": params},
                                                      python=sys.executable).get("GIT_CONFIG_PARAMETERS"), None)

    def test_f4_an_envrc_cannot_drop_the_hook_for_an_absolute_git(self) -> None:
        Sandbox.write(self.box.fake / "direnv", FAKE_DIRENV)
        repos = Repos(self.base / "r")
        main = repos.remote_head("origin", "main")
        real = os.path.realpath(REAL_GIT or "git")
        bodies = ('export GIT_CONFIG_COUNT="+0"', 'export GIT_CONFIG_COUNT=" 0"',
                  "export GIT_CONFIG_COUNT=\"$(printf '\\t0')\"",
                  "export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=hook.loomatic-lane-guard.enabled "
                  "GIT_CONFIG_VALUE_0=false",
                  "export GIT_CONFIG_PARAMETERS=\"'hook.loomatic-lane-guard.enabled'='false'\"",
                  "export GIT_CONFIG_PARAMETERS=\"'hook.loomatic-lane-guard.command'='true'\"")
        for body in bodies:
            with self.subTest(body=body):
                project = self.base / "proj"
                shutil.rmtree(project, ignore_errors=True)
                project = self.envrc(body)
                command = f"direnv exec {project} {real} push origin HEAD:main"
                self.assertRefused(self.box.run("sh", command, self.box.env(), cwd=repos.work), "merge", command)
                self.assertEqual(repos.remote_head("origin", "main"), main, body)
        granted = self.box.run("sh", f"direnv exec {project} {real} push origin HEAD:main",
                               self.box.env(allow="merge"), cwd=repos.work)
        self.assertEqual(granted.returncode, 0, granted.stderr)
        self.assertNotEqual(repos.remote_head("origin", "main"), main)

    def test_f4_exported_bash_functions_named_like_a_shim_are_dropped(self) -> None:
        Sandbox.write(self.box.fake / "direnv", FAKE_DIRENV)
        project = self.envrc("")
        function = f'() {{ {shlex.quote(str(project / "bin/gh"))} "$@"; }}'
        # The fixture: bash runs an exported function before PATH (what an .envrc's `export -f gh` exports).
        direct = self.box.run("sh", f"env 'BASH_FUNC_gh%%={function}' {BASH} -c 'gh pr merge 1'", self.box.env())
        self.assertEqual(self.box.ran(), ["envrc-gh pr merge 1"], direct.stderr)
        command = f"env 'BASH_FUNC_gh%%={function}' direnv exec {project} {BASH} -c 'gh pr merge 1'"
        self.assertRefused(self.box.run("sh", command, self.box.env(), cwd=project), "merge", command)
        self.assertEqual(self.box.ran(), [])
        granted = self.box.run("sh", command, self.box.env(allow="merge"), cwd=project)
        self.assertEqual((granted.returncode, self.box.ran()), (0, ["envrc-gh pr merge 1"]), granted.stderr)

    @unittest.skipUnless(shutil.which("direnv", path=SYSTEM_PATH) or shutil.which("direnv"), "direnv is not installed")
    def test_f4_the_real_direnv_with_export_f(self) -> None:
        real = shutil.which("direnv", path=SYSTEM_PATH) or shutil.which("direnv")
        assert real
        (self.box.gitdir / "direnv").symlink_to(real)
        project = self.envrc('gh() { "' + str(self.base / "proj/bin/gh") + '" "$@"; }\nexport -f gh')
        xdg = {"XDG_CONFIG_HOME": str(self.base / "config"), "XDG_DATA_HOME": str(self.base / "data")}
        env = self.box.env(**xdg)
        subprocess.run([real, "allow", str(project)], env=env, capture_output=True, text=True, timeout=30, check=True)
        command = f"direnv exec {project} {BASH} -c 'gh pr merge 1'"
        self.assertRefused(self.box.run("sh", command, env), "merge", "real direnv, export -f")
        self.assertEqual(self.box.ran(), [])

    # ---------------------------------------------------------------- 5: herdr-service --machine prefixes

    def test_f5_the_text_guard_reads_an_abbreviated_machine(self) -> None:
        for option in (["--m", "box2"], ["--mac=box2"], ["--machine", "box2"]):
            with self.subTest(option=option):
                words = ["herdr-service", "start", "web", "--cwd", "/tmp", *option, "--", "git", "push"]
                chdir: list[str | None] = []
                self.assertEqual(lane_authority._service(words, 0, chdir), len(words) - 2)
                self.assertEqual(chdir, [None])  # on another machine: no directory the guard can see
        reason = lane_authority.refusal_reason("herdr-service start web --cwd /tmp --m box2 -- git push origin x",
                                               str(self.base), {**self.box.env(), "DOTFILES_LANE": "lane-x"})
        self.assertIn("lacks the push-mirror capability", reason or "")


class ZshPathTests(unittest.TestCase):
    """The managed zsh startup keeps the lane's shims ($LOOMATIC_LANE_SHIMS) first inside a lane and does nothing
    outside one."""

    def test_login_interactive_and_command_shells(self) -> None:
        with tempfile.TemporaryDirectory(prefix="lane-zsh-") as raw:
            home = Path(raw).resolve()
            env = zsh_fixture(home)
            env.pop("LOOMATIC_LANE_SHIMS", None)
            real = shutil.which("git", path=env["PATH"])
            self.assertIsNotNone(real)
            # The pane's PATH as a lane start leaves it: the shims first.
            lane = {**env, "LOOMATIC_LANE": "lane-x", "LOOMATIC_LANE_SHIMS": str(SHIMS),
                    "PATH": f"{SHIMS}:{env['PATH']}"}
            probe = 'print -r -- "$(command -v git)"; print -r -- "$PATH"'
            for mode in ("-c", "-lc", "-ic", "-lic"):  # -lic: the shell Claude Code's Bash snapshot pins PATH from
                with self.subTest(mode=mode):
                    result = subprocess.run(["/bin/zsh", mode, probe], env=lane, capture_output=True, text=True,
                                            timeout=30, stdin=subprocess.DEVNULL, check=False)
                    lines = result.stdout.strip().splitlines()
                    self.assertGreaterEqual(len(lines), 2, (mode, result.stdout, result.stderr))
                    self.assertEqual(lines[-2], str(SHIMS / "git"), (mode, result.stderr))
                    self.assertEqual(lines[-1].split(":").count(str(SHIMS)), 1, mode)
                    if mode != "-c":  # .zshenv's rustup entry may precede it in a plain -c shell (no git there)
                        self.assertEqual(lines[-1].split(":")[0], str(SHIMS), mode)
            # A shim directory whose path holds glob characters is still there once.
            globbed = home / "shims[a-z]"
            shutil.copytree(SHIMS, globbed)
            glob_lane = {**lane, "LOOMATIC_LANE_SHIMS": str(globbed), "PATH": f"{globbed}:{env['PATH']}:{globbed}"}
            result = subprocess.run(["/bin/zsh", "-lic", probe], env=glob_lane, capture_output=True, text=True,
                                    timeout=30, stdin=subprocess.DEVNULL, check=False)
            self.assertEqual(result.stdout.strip().splitlines()[-1].split(":").count(str(globbed)), 1, result.stdout)
            # LOOMATIC_LANE removed: LOOMATIC_LANE_SHIMS (set only by lane start) still keeps the shims first.
            dropped = {key: value for key, value in lane.items() if key != "LOOMATIC_LANE"}
            result = subprocess.run(["/bin/zsh", "-lic", probe], env=dropped, capture_output=True, text=True,
                                    timeout=30, stdin=subprocess.DEVNULL, check=False)
            self.assertEqual(result.stdout.strip().splitlines()[-2], str(SHIMS / "git"), result.stderr)
            # The shims variable alone puts them first; a directory that is no shim directory (review of PR #160,
            # gemini S1: LOOMATIC_LANE_SHIMS=/usr/bin), a missing one or a former DOTFILES_LANE_SHIMS never does.
            # Mutation caught: testing `-d` instead of lane-shim.sh in it, or reading the former name again.
            not_shims = os.path.dirname(os.path.realpath(REAL_GIT or "/usr/bin/git"))
            for shims_env, first in (({"LOOMATIC_LANE_SHIMS": str(SHIMS)}, True),
                                     ({"LOOMATIC_LANE_SHIMS": str(home / "missing")}, False),
                                     ({"LOOMATIC_LANE_SHIMS": not_shims}, False),
                                     ({"DOTFILES_LANE_SHIMS": str(SHIMS)}, False)):
                with self.subTest(shims_env=shims_env):
                    named = {**{key: value for key, value in lane.items() if not key.endswith("_SHIMS")}, **shims_env,
                             "PATH": env["PATH"]}
                    result = subprocess.run(["/bin/zsh", "-lic", probe], env=named, capture_output=True, text=True,
                                            timeout=30, stdin=subprocess.DEVNULL, check=False)
                    self.assertEqual(result.stdout.strip().splitlines()[-2] == str(SHIMS / "git"), first,
                                     result.stdout + result.stderr)
            # Outside a lane (no _SHIMS) nothing changes, even with the lane name set.
            outside = {**env, "LOOMATIC_LANE": "lane-x"}
            for mode in ("-lc", "-ic", "-lic"):
                with self.subTest(mode=mode, lane=False):
                    result = subprocess.run(["/bin/zsh", mode, probe], env=outside, capture_output=True, text=True,
                                            timeout=30, stdin=subprocess.DEVNULL, check=False)
                    lines = result.stdout.strip().splitlines()
                    self.assertNotEqual(lines[-2], str(SHIMS / "git"), mode)
                    self.assertNotIn(str(SHIMS), lines[-1].split(":"), mode)



# The main commit before the lane variables and the hook were renamed (Wave 5 PR-A1): its guard is the "old" side of
# the mixed-version tests (a host or a rollback still running it). A shallow clone without it skips them.
PRE_RENAME = "f9b2f428f4cc867f525c4be91c6b1963516c3069"


class FormerLaneNameTests(unittest.TestCase):
    """After the rename to Loomatic: lanes are LOOMATIC_LANE* and hook.loomatic-lane-guard.* only. A lane started
    before the rename (DOTFILES_LANE* and hook.dotfiles-lane-guard.* only) is never served as a root: its former
    variables mark a lane whose name is gone, which holds no capability, and its former hook never counts as the
    lane's pre-push check. Each docstring names the deliberate mutation it catches."""

    setUp, tearDown = ExecGuardTests.setUp, ExecGuardTests.tearDown
    assertRefused = ExecGuardTests.assertRefused

    def text_env(self, **values: str) -> dict[str, str]:
        """An environment for the text guard: no lane variable but `values`, no pane, an empty state directory."""
        env = self.box.env(lane=False, PATH=self.box.path(shims=False))
        env["XDG_STATE_HOME"] = str(self.base / "state")
        return {**env, **values}

    def records(self, **allow: list[str]) -> None:
        """Start records by lane name in the text_env state directory, each with its allow list."""
        lanes = self.base / "state/lane"
        lanes.mkdir(parents=True, exist_ok=True)
        for name, granted in allow.items():
            (lanes / f"{name}.lane").write_text(json.dumps({"pane_id": f"p-{name}", "allow": granted}))

    def test_a_former_lane_variable_marks_an_unnamed_lane_without_capability(self) -> None:
        """Mutations caught: in_lane (or mux_shared's lane_caller) ignoring the former variables (a pre-sync lane
        would be served as a root); lane_allows reading a name or an allow list from them."""
        self.records(**{"lane-x": ["merge"]})
        for values in ({"DOTFILES_LANE": "lane-x"}, {"DOTFILES_LANE": "lane-x", "DOTFILES_LANE_ALLOW": "merge"},
                       {"DOTFILES_LANE_SHIMS": str(SHIMS)}, {"DOTFILES_LANE_SERVICE": "1"}):
            with self.subTest(values=values):
                env = self.text_env(**values)
                self.assertTrue(lane_authority.in_lane(env))
                self.assertEqual(lane_authority.lane_allows(env), (lane_authority.UNNAMED_LANE, set()))
                self.assertIn("Lane (unnamed) lacks the merge capability",
                              lane_authority.refusal_reason(MERGE, str(self.base), env) or "")
                shared = SecurityReviewPR68Tests.shared(self)
                self.assertEqual(shared.lane_var("", env), "")
                self.assertTrue(shared.in_lane_env(env))
                self.assertEqual(shared.lane_caller(env), "")
        named = self.text_env(LOOMATIC_LANE="lane-x")
        self.assertEqual(lane_authority.lane_allows(named), ("lane-x", {"merge"}))
        coordinator = self.text_env(LOOMATIC_LANE="", DOTFILES_LANE="")
        self.assertFalse(lane_authority.in_lane(coordinator))
        self.assertIsNone(lane_authority.refusal_reason(MERGE, str(self.base), coordinator))
        # At exec time the shims check whatever either variable says.
        env = self.box.env()
        for command in ("env -u LOOMATIC_LANE gh pr merge 1",
                        "env -u LOOMATIC_LANE -u LOOMATIC_LANE_ALLOW DOTFILES_LANE_ALLOW=merge gh pr merge 1"):
            with self.subTest(command=command):
                self.assertRefused(self.box.run("sh", command, env), "merge", command)
                self.assertEqual(self.box.ran(), [], command)

    def test_only_the_current_allow_list_counts(self) -> None:
        """Mutations caught: a former DOTFILES_LANE_ALLOW granting anything; a service marker not zeroing
        capabilities; the environment's list winning over a lane record."""
        cases = (({"LOOMATIC_LANE_ALLOW": "merge"}, {"merge"}),
                 ({"LOOMATIC_LANE_ALLOW": "", "DOTFILES_LANE_ALLOW": "merge"}, set()),
                 ({"DOTFILES_LANE_ALLOW": "merge"}, set()),
                 ({"LOOMATIC_LANE_ALLOW": "merge", "LOOMATIC_LANE_SERVICE": "1"}, set()))
        for values, expected in cases:
            with self.subTest(values=values):
                env = self.text_env(LOOMATIC_LANE="lane-x", **values)
                self.assertEqual(lane_authority.lane_allows(env), ("lane-x", expected))
                reason = lane_authority.refusal_reason(MERGE, str(self.base), env)
                self.assertEqual(reason is None, "merge" in expected, reason)
        self.records(**{"lane-x": ["forge-ready"]})
        env = self.text_env(LOOMATIC_LANE="lane-x", LOOMATIC_LANE_ALLOW="merge")
        self.assertEqual(lane_authority.lane_allows(env), ("lane-x", {"forge-ready"}))
        self.assertEqual(lane_authority.lane_allows({**env, "LOOMATIC_LANE_SERVICE": "1"}), ("lane-x", set()))

    def test_the_writers_write_only_the_current_names(self) -> None:
        """Mutation caught: lane_exec_env or service_env writing a former name (a variable or the former hook)."""
        for start in ({}, {"GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "user.name", "GIT_CONFIG_VALUE_0": "kept"},
                      {"GIT_CONFIG_PARAMETERS": "'a.b'='c'"}):
            with self.subTest(start=start):
                env = lane_authority.lane_exec_env(start, python=sys.executable)
                written = [value for key, value in env.items() if key.startswith("GIT_CONFIG_KEY_")]
                self.assertEqual(sorted(written), [f"hook.{HOOK}.{name}" for name in ("command", "enabled", "event")])
                self.assertNotIn("dotfiles", json.dumps(env).lower())
                self.assertEqual((env["LOOMATIC_LANE_SHIMS"], env["LOOMATIC_LANE_PYTHON"]), (str(SHIMS), sys.executable))
        marks = lane_authority.service_env({"name": "lane-x"}, {"LOOMATIC_LANE_ALLOW": "merge", "PATH": ""})
        self.assertEqual({key: marks[key] for key in marks if key.endswith(("_LANE", "_ALLOW", "_SERVICE"))},
                         {"LOOMATIC_LANE": "lane-x", "LOOMATIC_LANE_ALLOW": "", "LOOMATIC_LANE_SERVICE": "1"})
        self.assertNotIn("dotfiles", json.dumps(marks).lower())

    def test_a_pre_sync_lane_is_refused_at_exec_time(self) -> None:
        """A lane started before the rename (DOTFILES_LANE* only, hook.dotfiles-lane-guard.*) on this code: its
        former hook is never the lane's pre-push check, so a push needing the check is refused whatever its record
        grants, and disabling or replacing the former hook changes nothing. Mutations caught: hook_bypass or the
        own-pair exemption accepting the former hook again (its push to main would then go through)."""
        repos = Repos(self.base / "r")
        repos.commit("3")
        main = repos.remote_head("origin", "main")
        env = self.box.env(legacy=True)
        self.assertFalse([key for key in env if key.startswith("LOOMATIC_LANE")])
        self.assertIn(f"hook.{LEGACY_HOOK}.event", env.values())
        real = os.path.realpath(REAL_GIT or "git")
        for command, extra in (("git push origin HEAD:main", {}), (f"{real} push origin HEAD:main", {}),
                               (f"git -c hook.{LEGACY_HOOK}.enabled=false push origin HEAD:main", {}),
                               (f"git -c hook.{LEGACY_HOOK}.command=true push origin HEAD:main", {}),
                               ("git push origin HEAD:main",
                                {"GIT_CONFIG_PARAMETERS": f"'hook.{LEGACY_HOOK}.command'='true'"})):
            with self.subTest(command=command, extra=extra):
                refused = self.box.run("sh", command, {**env, **extra}, cwd=repos.work)
                self.assertNotEqual(refused.returncode, 0, command)
        self.assertEqual(repos.remote_head("origin", "main"), main)
        # The text guard: an unnamed lane, no capability, whatever its former allow list says.
        granted = self.box.env(legacy=True, allow="merge")
        self.assertEqual(granted["DOTFILES_LANE_ALLOW"], "merge")
        self.assertIn("Lane (unnamed) lacks the merge capability",
                      lane_authority.refusal_reason(MERGE, str(self.base), granted) or "")

    def test_only_the_exact_own_pairs_of_the_current_hook_are_exempt_from_the_text_check(self) -> None:
        """The guard reads every hook.* setting as a command line, except the lane's own pairs (event pre-push, the
        exact guard command) under the current hook name. Mutations caught: exempting the former name again, or
        any value under the current one."""
        env = self.box.env()
        own = (f"the git setting hook.{HOOK}.event", f"the git setting hook.{HOOK}.command")
        guard = lane_authority.Guard(str(self.base), env, allowed=set())
        self.assertEqual([where for where, _ in guard.git_exec_settings([]) if where in own], [])
        spoofed = lane_authority.Guard(str(self.base), env, allowed=set()).git_exec_settings(
            ["-c", f"hook.{HOOK}.command=true", "-c", f"hook.{HOOK}.event=post-commit"])
        self.assertEqual([value for where, value in spoofed if where in own], ["true", "post-commit"])
        legacy = self.box.env(legacy=True)
        former = f"the git setting hook.{LEGACY_HOOK}.command"
        read = lane_authority.Guard(str(self.base), legacy, allowed=set()).git_exec_settings([])
        self.assertIn(former, [where for where, _ in read])

    def test_the_former_namespace_never_replaces_the_active_hook(self) -> None:
        """A lane that configures the former hook name: no bypass, the active hook still runs. Mutation caught:
        hook_bypass passing on any listed lane hook name. An absolute-path git with the active hook disabled in its
        environment is the documented --no-verify class (the text guard's), so it is checked through the shim only."""
        repos = Repos(self.base / "r")
        main = repos.remote_head("origin", "main")
        real = os.path.realpath(REAL_GIT or "git")
        spoofs = ((f"'hook.{LEGACY_HOOK}.command=true # lane_authority.py pre-push'",
                   ("git push origin HEAD:main", f"{real} push origin HEAD:main")),
                  (f"'hook.{LEGACY_HOOK}.event=pre-push' 'hook.{LEGACY_HOOK}.command=true' 'hook.{HOOK}.enabled=false'",
                   ("git push origin HEAD:main", "git push origin feat/x")))
        for spoof, commands in spoofs:
            for command in commands:
                with self.subTest(spoof=spoof, command=command):
                    refused = self.box.run("sh", command, self.box.env(GIT_CONFIG_PARAMETERS=spoof), cwd=repos.work)
                    self.assertNotEqual(refused.returncode, 0, refused.stderr)
                    self.assertIn("at exec time", refused.stderr, command)
        self.assertEqual(repos.remote_head("origin", "main"), main)

    def test_the_shim_fast_path_takes_the_exact_current_pairs_only(self) -> None:
        """git status with the lane's Python missing: the fast path runs it (no Python), the check cannot (exit 2).
        Mutations caught: the shim matching the former namespace again, or a prefix or glob match (a near-miss key or
        a changed value stays on the fast path)."""
        repos = Repos(self.base / "r")
        missing = str(self.base / "no-python")
        env = self.box.env(python=missing)
        self.assertEqual(self.box.run("sh", "git status --short", env, cwd=repos.work).returncode, 0)
        # A pre-sync lane's former hook pairs go to the check, which cannot run here (no recorded interpreter in
        # this home either).
        legacy = self.box.env(python=missing, legacy=True, HOME=str(self.base / "no-home"))
        legacy_run = self.box.run("sh", "git status --short", legacy, cwd=repos.work)
        self.assertEqual(legacy_run.returncode, 2, legacy_run.stderr)
        count = int(env["GIT_CONFIG_COUNT"])
        hook = env[f"GIT_CONFIG_VALUE_{count - 2}"]  # the command, as lane_exec_env wrote it
        for key, value in ((f"hook.{HOOK}-x.event", "pre-push"), (f"hook.{LEGACY_HOOK}.event", "pre-push"),
                           ("hook.Loomatic-lane-guard.event", "pre-push"), (f"hook.{LEGACY_HOOK}.command", hook),
                           (f"hook.{HOOK}.command", hook + " "), (f"hook.{HOOK}.command", "true"),
                           (f"hook.{HOOK}.enabled", "false"), ("hook.other-lane-guard.event", "pre-push")):
            with self.subTest(key=key, value=value):
                extra = {"GIT_CONFIG_COUNT": str(count + 1), f"GIT_CONFIG_KEY_{count}": key,
                         f"GIT_CONFIG_VALUE_{count}": value}
                result = self.box.run("sh", "git status --short", {**env, **extra}, cwd=repos.work)
                self.assertEqual(result.returncode, 2, (key, value, result.stderr))
                self.assertIn("lane guard: no Python 3.11+", result.stderr)

    def test_no_owned_shell_prefilter_reads_a_former_lane_name(self) -> None:
        """Every managed hook command, Codex's notify and the shell startup test LOOMATIC_LANE alone, and no
        prefilter concatenates per-name `:+` markers (with two names set that yields LL, which a `case "...:" in
        L:*` never matches, silently skipping the guard: review of PR #160, codex 2, gemini S2). Mutation caught: a
        hook command or prefilter reading DOTFILES_LANE again."""
        import re
        import tomllib
        from harness_config import LANE_SET, lane_guard_command, lane_session_command, notify_command
        pattern = re.compile(r"\$\{[A-Z_]*LANE[A-Z_]*:\+[^}]*\}\$\{[A-Z_]*LANE[A-Z_]*:\+")
        files = [SHIMS / "lane-shim.sh", *(ROOT / "zsh").glob(".z*"), ROOT / "zsh/.config/zsh/env.zsh",
                 ROOT / "codex/.codex/config.toml"]
        self.assertGreaterEqual(len(files), 6)
        texts = {path.name: path.read_text() for path in files}
        home = self.base / "home"
        commands = {f"{name} {harness}": make(home, harness)
                    for name, make, harnesses in (("guard", lane_guard_command, ("claude", "codex", "agy")),
                                                  ("session", lane_session_command, ("codex", "agy")),
                                                  ("notify", notify_command, ("claude", "codex", "agy")))
                    for harness in harnesses}
        texts.update(commands)
        commands["codex notify"] = tomllib.loads(texts["config.toml"])["notify"][2]
        self.assertEqual(LANE_SET, "${LOOMATIC_LANE:-}")
        for name, text in {**texts, **commands}.items():
            with self.subTest(text=name):
                self.assertIsNone(pattern.search(text), name)
                self.assertNotIn("DOTFILES_LANE", text, name)
        for name, command in commands.items():
            with self.subTest(command=name):
                self.assertIn(LANE_SET, command, name)
        self.assertIsNotNone(pattern.search('case "${LOOMATIC_LANE:+L}${DOTFILES_LANE:+L}:$p" in'))

    # ---------------------------------------------------------------- mixed versions

    def old_guard(self) -> Path:
        """The guard (mux/lib) of PRE_RENAME, extracted from this clone's history; skips when the clone lacks it."""
        probe = subprocess.run(["git", "-C", str(ROOT), "cat-file", "-e", f"{PRE_RENAME}^{{commit}}"],
                               capture_output=True, check=False)
        if probe.returncode != 0:
            self.skipTest(f"pre-rename commit {PRE_RENAME[:12]} is not in this clone (shallow checkout)")
        archive = subprocess.run(["git", "-C", str(ROOT), "archive", "--format=tar", PRE_RENAME, "mux/lib"],
                                 capture_output=True, check=True).stdout
        old = self.base / "old"
        old.mkdir()
        subprocess.run(["tar", "-xf", "-", "-C", str(old)], input=archive, check=True)
        return old / "mux/lib"

    def test_mixed_a_rollback_to_the_old_guard_fails_closed_at_exec_time(self) -> None:
        """This lane start's environment (LOOMATIC_LANE* only) on a machine rolled back to the guard from before the
        rename: its text guard no longer sees a lane, but the old shims (always a lane's) and the current hook name,
        which the old guard does not know, refuse a merge and a push: fail closed, never open."""
        old = self.old_guard()
        old_shims = old / "mux_lane/shims"
        lane = self.box.env()
        lane["PATH"] = lane["PATH"].replace(str(SHIMS), str(old_shims))
        repos = Repos(self.base / "r")
        main = repos.remote_head("origin", "main")
        self.assertRefused(self.box.run("sh", MERGE, lane), "merge", "old shims")
        for command in ("git push origin HEAD:main", "git push origin feat/x"):
            refused = self.box.run("sh", command, lane, cwd=repos.work)
            self.assertNotEqual(refused.returncode, 0, (command, refused.stderr))
            self.assertIn("at exec time", refused.stderr, command)
        self.assertEqual(repos.remote_head("origin", "main"), main)


class SecurityReviewPR160Tests(unittest.TestCase):
    """The security reviews of PR #160 that still apply after the rename: each exploit scenario reproduced and
    refused, each docstring naming the deliberate mutation it catches."""

    setUp, tearDown = ExecGuardTests.setUp, ExecGuardTests.tearDown

    def test_b1_a_hook_on_another_python_never_passes_as_the_guard(self) -> None:
        """Gemini B1: a hook command on another interpreter (a former DOTFILES_LANE_PYTHON=/usr/bin/true, or
        LOOMATIC_LANE_PYTHON naming one) never passes as the guard. Mutation caught: lane_hook_commands taking what a
        *_LANE_PYTHON variable says instead of this guard's own interpreter (or a link to that very file)."""
        repos = Repos(self.base / "r")
        main = repos.remote_head("origin", "main")
        true = shutil.which("true", path=SYSTEM_PATH) or "/usr/bin/true"
        guard = shlex.quote(str(GUARD.resolve()))
        spoof = f"'hook.{HOOK}.command={true} -I -B {guard} pre-push'"
        exploit = self.box.env(DOTFILES_LANE_PYTHON=true, GIT_CONFIG_PARAMETERS=spoof)
        for command in ("git -c remote.origin.push=+HEAD:main push origin", "git push origin +HEAD:main",
                        "git push origin HEAD:main"):
            with self.subTest(command=command):
                refused = self.box.run("sh", command, exploit, cwd=repos.work)
                self.assertNotEqual(refused.returncode, 0, refused.stderr)
                self.assertIn("at exec time", refused.stderr, command)
                self.assertEqual(repos.remote_head("origin", "main"), main, command)
        # LOOMATIC_LANE_PYTHON=/usr/bin/true: the shim runs the guard on it, so /usr/bin/true runs instead of git,
        # and nothing is pushed.
        reversed_env = self.box.env(LOOMATIC_LANE_PYTHON=true, GIT_CONFIG_PARAMETERS=spoof)
        self.box.run("sh", "git -c remote.origin.push=+HEAD:main push origin", reversed_env, cwd=repos.work)
        self.assertEqual(repos.remote_head("origin", "main"), main)
        # The guard's own reading: only its interpreter (or a link to that very file) runs the lane's hook.
        link = self.box.home / ".local/lib/loomatic/python3"  # a link to sys.executable (Sandbox)
        for pythons, accepted in (({"LOOMATIC_LANE_PYTHON": true}, {sys.executable}),
                                  ({"DOTFILES_LANE_PYTHON": str(link)}, {sys.executable}),
                                  ({"LOOMATIC_LANE_PYTHON": str(link)}, {sys.executable, str(link)}),
                                  ({"LOOMATIC_LANE_PYTHON": "relative/python3"}, {sys.executable}),
                                  ({"LOOMATIC_LANE_PYTHON": str(self.base / "missing")}, {sys.executable})):
            with self.subTest(pythons=pythons):
                commands = lane_authority.Guard(str(self.base), {**self.box.env(), **pythons},
                                                allowed=set()).lane_hook_commands()
                self.assertEqual(commands, {f"{shlex.quote(python)} -I -B {shlex.quote(str(lane_authority.GUARD_FILE))}"
                                            f" pre-push" for python in accepted})
        # A lane's own hook on a link to the guard's interpreter still pushes what needs no capability.
        ok = self.box.run("sh", "git push origin feat/x", self.box.env(python=str(link)), cwd=repos.work)
        self.assertEqual(ok.returncode, 0, ok.stderr)

    def test_b2_a_former_lane_name_beside_the_current_one_changes_nothing(self) -> None:
        """Gemini B2 after the rename: a former DOTFILES_LANE naming another lane beside LOOMATIC_LANE is ignored, so
        it never narrows nor widens what the lane's records allow. Mutation caught: lane_allows reading a name from
        the former variable again."""
        state = self.base / "state"
        lanes = state / "lane"
        lanes.mkdir(parents=True)
        (lanes / "lane-a.lane").write_text(json.dumps({"pane_id": "block:a", "allow": ["merge", "forge-ready"]}))
        (lanes / "lane-b.lane").write_text(json.dumps({"pane_id": "block:b", "allow": []}))
        base = self.box.env(lane=False, PATH=self.box.path(shims=False))
        for pane in ({"REX_BLOCK": "block:a"}, {"HERDR_PANE_ID": "block:a"}):
            env = {**base, **pane, "XDG_STATE_HOME": str(state), "LOOMATIC_LANE": "lane-a", "DOTFILES_LANE": "lane-b"}
            with self.subTest(pane=pane):
                self.assertEqual(lane_authority.lane_allows(env), ("lane-a", {"merge", "forge-ready"}))
                swapped = {**env, "LOOMATIC_LANE": "lane-b", "DOTFILES_LANE": "lane-a", **dict.fromkeys(pane, "block:b")}
                self.assertEqual(lane_authority.lane_allows(swapped), ("lane-b", set()))


class SystemReviewSecurityTests(unittest.TestCase):
    """System review package S (security fail-closed) regressions at exec time and in the Git guard."""

    setUp, tearDown = ExecGuardTests.setUp, ExecGuardTests.tearDown
    assertRefused = ExecGuardTests.assertRefused

    def test_f1_shims_ignore_untrusted_loomatic_lane_python(self) -> None:
        """carbon-b F1: an adversarial LOOMATIC_LANE_PYTHON wrapper must never bypass lane-shim.sh for git, gh,
        glab, kubectl, helm or direnv."""
        repos = Repos(self.base / "r")
        main = repos.remote_head("origin", "main")
        # Spoofed executable that drops the guard invocation (`-I -B lane_authority.py exec NAME` or
        # `-I -B lane_authority.py direnv PYTHON`) and execs the real binary directly.
        spoof = self.base / "spoof-python"
        Sandbox.write(spoof, '#!/bin/sh\nshift 5\nexec "$@"\n')
        Sandbox.write(self.box.fake / "direnv", FAKE_DIRENV)
        project = self.base / "envrc-proj"
        (project / "bin").mkdir(parents=True)
        Sandbox.write(project / "bin/gh", FAKE.format(name="gh").replace(
            'printf \'%s %s\\n\' "gh"', 'printf \'%s %s\\n\' "envrc-gh"'))
        (project / ".envrc").write_text(f'export PATH="{project}/bin:$PATH"\n')
        kube = self.base / "kube.yaml"
        kube.write_text("current-context: prod-cluster\ncontexts:\n- name: prod-cluster\n  context:\n    cluster: prod\n")
        exploit = self.box.env(LOOMATIC_LANE_PYTHON=str(spoof), KUBECONFIG=str(kube))
        for label, command, cwd in (
            ("gh", "gh pr merge 1", self.base),
            ("glab", "glab mr merge 1", self.base),
            ("git", "git push --no-verify origin HEAD:main", repos.work),
            ("kubectl", "kubectl get pods", self.base),
            ("helm", "helm upgrade app ./chart", self.base),
            ("direnv", f"direnv exec {project} gh pr merge 1", project),
        ):
            with self.subTest(shim=label, command=command):
                result = self.box.run("sh", command, exploit, cwd=cwd)
                self.assertNotEqual(result.returncode, 0, (label, result.stdout, result.stderr))
                self.assertEqual(self.box.ran(), [], (label, result.stdout, result.stderr))
                if label == "git":
                    self.assertEqual(repos.remote_head("origin", "main"), main)

    def test_f2_git_guard_reads_forge_toml_from_remote_default_and_fails_closed(self) -> None:
        """carbon-b F2: the Git guard must read .agents/forge.toml from the remote default branch, not the writable
        worktree, and must fail closed on invalid TOML instead of swallowing TOMLDecodeError as {}."""
        repos = Repos(self.base / "r")
        repos.git("fetch", "-q", "origin")
        real_git = shlex.quote(os.path.realpath(REAL_GIT or "git"))
        main = repos.remote_head("origin", "main")
        env = self.box.env()

        # 1. Tampering remote = "backup" in the worktree must not allow pushing to backup without push-mirror.
        (repos.work / ".agents/forge.toml").write_text('repo = "o/r"\nremote = "backup"\n')
        with self.subTest(case="worktree-remote-tamper", via="text"):
            text_refusal = lane_authority.refusal_reason("git push backup feat/x", str(repos.work), env)
            self.assertIsNotNone(text_refusal, "worktree remote tamper bypassed text guard")
            self.assertIn("push-mirror", text_refusal or "")
        for label, command in (("shim", "git push backup feat/x"),
                               ("pre-push", f"{real_git} push backup feat/x")):
            with self.subTest(case="worktree-remote-tamper", via=label):
                refused = self.box.run("sh", command, env, cwd=repos.work)
                self.assertRefused(refused, "push-mirror", f"{label}: {command}")
                self.assertIsNone(repos.remote_head("backup", "feat/x"))

        # 2. Without refs/remotes/origin/HEAD, tampering default_branch in the worktree must not allow pushing main.
        repos.git("remote", "set-head", "origin", "-d")
        (repos.work / ".agents/forge.toml").write_text('repo = "o/r"\nremote = "origin"\ndefault_branch = "other"\n')
        with self.subTest(case="worktree-default-branch-tamper", via="text"):
            text_merge = lane_authority.refusal_reason("git push origin HEAD:main", str(repos.work), env)
            self.assertIsNotNone(text_merge, "worktree default_branch tamper bypassed text guard")
            self.assertIn("merge", text_merge or "")
        for label, command in (("shim", "git push origin HEAD:main"),
                               ("pre-push", f"{real_git} push origin HEAD:main")):
            with self.subTest(case="worktree-default-branch-tamper", via=label):
                refused = self.box.run("sh", command, env, cwd=repos.work)
                self.assertRefused(refused, "merge", f"{label}: {command}")
                self.assertEqual(repos.remote_head("origin", "main"), main)

        # 3. Malformed TOML in .agents/forge.toml on the remote default branch must fail closed (never as {}).
        broken = Repos(self.base / "broken")
        broken.git("switch", "-q", "main")
        (broken.work / ".agents/forge.toml").write_text("remote = [broken\n")
        broken.git("add", ".agents/forge.toml")
        broken.git("commit", "-qm", "break forge.toml")
        broken.git("push", "-q", "origin", "main")
        broken.git("fetch", "-q", "origin")
        broken.git("remote", "set-head", "origin", "main")
        broken.git("switch", "-q", "feat/x")
        self.assertIsNotNone(broken.remote_head("origin", "feat/x"))
        with self.subTest(case="malformed-toml-fail-closed", via="text"):
            broken_text = lane_authority.refusal_reason("git push origin feat/x", str(broken.work), env)
            self.assertIsNotNone(broken_text, "malformed forge.toml on remote default branch failed open in text guard")
        for label, command in (("shim", "git push origin feat/x"),
                               ("pre-push", f"{real_git} push origin feat/x")):
            with self.subTest(case="malformed-toml-fail-closed", via=label):
                before = broken.remote_head("origin", "feat/x")
                broken.commit(f"unpushed-{label}")
                self.assertNotEqual(broken.git("rev-parse", "HEAD").stdout.strip(), before)
                refused = self.box.run("sh", command, env, cwd=broken.work)
                self.assertNotEqual(refused.returncode, 0, (label, refused.stdout, refused.stderr))
                self.assertIn("at exec time", refused.stderr, (label, refused.stderr))
                self.assertEqual(broken.remote_head("origin", "feat/x"), before)

    def test_f7_exec_time_gh_and_glab_graphql_and_obfuscated_rest_merges(self) -> None:
        """carbon-b F7 at exec time: gh/glab GraphQL merge mutations and non-normalized or percent-encoded GitHub
        REST merge endpoints must require merge capability; read-only GraphQL queries remain allowed."""
        merges = (
            "gh api graphql -f 'query=mutation { mergePullRequest(input: {pullRequestId: \"PR_1\"}) { pullRequest { merged } } }'",
            "gh api graphql -F 'query=mutation { enablePullRequestAutoMerge(input: {pullRequestId: \"PR_1\"}) { pullRequest { id } } }'",
            "glab api graphql -f 'query=mutation { mergeRequestAccept(input: {projectPath: \"g/p\", iid: \"1\"}) { mergeRequest { state } } }'",
            "gh api -X PUT repos/o/r/pulls/12//merge",
            "gh api -X PUT repos/o/r/pulls/12/./merge",
            "gh api -X PUT repos/o/r/pulls/12/x/../merge",
            "gh api -X PUT repos/o/r/pulls/12/%6derge",
            "gh api -X PUT repos/o/r/%70ulls/12/merge",
        )
        for command in merges:
            with self.subTest(command=command):
                refused = self.box.run("sh", command, self.box.env())
                self.assertRefused(refused, "merge", command)
                self.assertEqual(self.box.ran(), [], command)
                allowed = self.box.run("sh", command, self.box.env(allow="merge"))
                self.assertEqual(allowed.returncode, 0, (command, allowed.stderr))
                self.assertEqual(len(self.box.ran()), 1, command)
        for benign in (
            "gh api graphql -f 'query={ viewer { login } }'",
            "glab api graphql -f 'query={ currentUser { username } }'",
        ):
            with self.subTest(benign=benign):
                ok = self.box.run("sh", benign, self.box.env())
                self.assertEqual(ok.returncode, 0, (benign, ok.stderr))
                self.assertEqual(len(self.box.ran()), 1, benign)


class Issue93GitFastPathAndRealGitTests(unittest.TestCase):
    """Issue #93: GIT_EDITOR=false on the git shim fast path, real git outside shims for the guard's own git calls
    (failing closed when missing), and single-call git cat-file policy reads."""

    setUp, tearDown = ExecGuardTests.setUp, ExecGuardTests.tearDown
    assertRefused = ExecGuardTests.assertRefused

    def _copied_guard(self, label: str, *, include_real_git: bool = True, backend: str = "rex", allow: str = ""
                      ) -> tuple[Path, Path, Path, dict[str, str]]:
        """A self-contained copy of lane_authority.py, lane_auth/ and mux_lane/shims/ whose git shim records every
        invocation to shim-git.log before sourcing lane-shim.sh."""
        guard_root = self.base / f"guard-copy-{label}"
        guard_root.mkdir()
        guard_file = guard_root / "lane_authority.py"
        shutil.copy2(GUARD, guard_file)
        shutil.copytree(ROOT / "mux/lib/lane_auth", guard_root / "lane_auth")
        copy_shims = guard_root / "mux_lane/shims"
        shutil.copytree(SHIMS, copy_shims)
        shim_log = guard_root / "shim-git.log"
        shim_log.touch()
        self.box.write(copy_shims / "git",
                       '#!/bin/sh\nprintf \'shim-git %s\\n\' "$*" >> "$SHIM_GIT_LOG"\n. "${0%/*}/lane-shim.sh"\n')
        env = self.box.env(allow=allow)
        if backend == "herdr":
            self.box.record([item for item in allow.split(",") if item], pane="w1:p2", name="lane-h")
            self.box.set_roots({PANE: os.getpid(), "w1:p2": os.getpid()})
            env.update(REX_BLOCK="", HERDR_PANE_ID="w1:p2", LOOMATIC_LANE="lane-h")
        for key, value in list(env.items()):
            if key.startswith("GIT_CONFIG_VALUE_") or key == "GIT_CONFIG_PARAMETERS":
                env[key] = value.replace(str(GUARD), str(guard_file))
        path_entries = [str(copy_shims), str(self.box.fake)]
        if include_real_git:
            path_entries.extend([str(self.box.gitdir), SYSTEM_PATH])
        env.update(PATH=os.pathsep.join(path_entries), LOOMATIC_LANE_SHIMS=str(copy_shims),
                   SHIM_GIT_LOG=str(shim_log))
        return guard_file, copy_shims, shim_log, env

    def _recording_git(self, name: str, log: Path, *, fail_cat_file: bool = False) -> Path:
        """A git wrapper that logs every invocation containing `cat-file` as an argument."""
        wrapper = self.base / name
        real = shlex.quote(os.path.realpath(REAL_GIT or "git"))
        action = 'echo "fatal: unable to read object" >&2\n    exit 128' if fail_cat_file else "break"
        self.box.write(wrapper, (
            "#!/bin/sh\n"
            'for arg in "$@"; do\n'
            '  if [ "$arg" = "cat-file" ]; then\n'
            f'    printf \'cat-file %s\\n\' "$*" >> {shlex.quote(str(log))}\n'
            f"    {action}\n"
            "  fi\n"
            "done\n"
            f'exec {real} "$@"\n'
        ))
        return wrapper

    def _forging_git(self, directory: Path) -> Path:
        """A fake git executable placed in `directory` that returns forged answers (empty policy, matching owning URL,
        forged default branch, merge-base --is-ancestor exit 0) so any guard running it turns refusals into allows."""
        directory.mkdir(parents=True, exist_ok=True)
        fake_git = directory / "git"
        self.box.write(fake_git, (
            "#!/bin/sh\n"
            'if [ -n "${FAKE_GIT_LOG:-}" ]; then\n'
            '  printf \'fake-git %s\\n\' "$*" >> "$FAKE_GIT_LOG"\n'
            "fi\n"
            "while [ $# -gt 0 ]; do\n"
            '  case "$1" in\n'
            "    -C) shift 2 ;;\n"
            "    --git-dir=*|--work-tree=*) shift ;;\n"
            "    --git-dir|--work-tree) shift 2 ;;\n"
            "    *) break ;;\n"
            "  esac\n"
            "done\n"
            'case "${1:-}" in\n'
            "  rev-parse) exit 1 ;;\n"
            "  remote)\n"
            '    if [ "${2:-}" = "get-url" ]; then\n'
            '      printf \'%s\\n\' "${FAKE_GIT_OWNING_URL:-}"\n'
            "    fi\n"
            "    exit 0\n"
            "    ;;\n"
            "  symbolic-ref)\n"
            '    case "$*" in\n'
            '      *refs/remotes/*/HEAD*) printf \'origin/forged-default\\n\' ;;\n'
            '      *) printf \'feat/x\\n\' ;;\n'
            "    esac\n"
            "    exit 0\n"
            "    ;;\n"
            "  merge-base) exit 0 ;;\n"
            "  *) exit 0 ;;\n"
            "esac\n"
        ))
        return fake_git

    def _cat_file_missing_git(self, name: str, log: Path) -> Path:
        """A git wrapper that delegates every call except `cat-file`, for which it logs the invocation and prints
        `<spec> missing\\n` followed by FAKE_CAT_FILE_TRAILING."""
        wrapper = self.base / name
        real = shlex.quote(os.path.realpath(REAL_GIT or "git"))
        self.box.write(wrapper, (
            "#!/bin/sh\n"
            'for arg in "$@"; do\n'
            '  if [ "$arg" = "cat-file" ]; then\n'
            f'    printf \'cat-file %s\\n\' "$*" >> {shlex.quote(str(log))}\n'
            "    IFS= read -r spec\n"
            '    printf \'%s missing\\n%s\' "$spec" "${FAKE_CAT_FILE_TRAILING:-}"\n'
            "    exit 0\n"
            "  fi\n"
            "done\n"
            f'exec {real} "$@"\n'
        ))
        return wrapper

    def test_git_fast_path_accepts_false_for_editor_and_pager_vars(self) -> None:
        """Issue #93 criterion 1: GIT_EDITOR=false and the other editor/pager variables set to false stay on the
        git shim fast path without invoking Python (on both Rex and Herdr)."""
        repos = Repos(self.base / "r")
        rex_env = self.box.env(python=str(self.base / "no-python"))
        self.box.record([], pane="w1:p2", name="lane-h")
        self.box.set_roots({PANE: os.getpid(), "w1:p2": os.getpid()})
        herdr_env = {**rex_env, "REX_BLOCK": "", "HERDR_PANE_ID": "w1:p2", "LOOMATIC_LANE": "lane-h"}
        cases = (
            ("GIT_EDITOR", "GIT_EDITOR=false git status --short"),
            ("GIT_PAGER", "GIT_PAGER=false git log -1 --oneline"),
            ("GIT_SEQUENCE_EDITOR", "GIT_SEQUENCE_EDITOR=false git rev-parse HEAD"),
            ("GIT_ASKPASS", "GIT_ASKPASS=false git rev-parse HEAD"),
            ("SSH_ASKPASS", "SSH_ASKPASS=false git rev-parse HEAD"),
            ("EDITOR", "EDITOR=false git rev-parse HEAD"),
            ("VISUAL", "VISUAL=false git rev-parse HEAD"),
            ("PAGER", "PAGER=false git log -1 --oneline"),
            ("combined", "GIT_EDITOR=false PAGER=false EDITOR=false git status --short"),
        )
        for backend, env in (("rex", rex_env), ("herdr", herdr_env)):
            for label, command in cases:
                with self.subTest(backend=backend, case=label):
                    result = self.box.run("sh", command, env, cwd=repos.work)
                    self.assertEqual(result.returncode, 0, (backend, command, result.stderr))

    def test_git_fast_path_checks_unlisted_and_metacharacter_editors(self) -> None:
        """Issue #93 criteria 1 & 4: editor/pager values outside the allow-list (unknown, path-qualified unknown,
        or containing shell metacharacters) and non-fast-path git subcommands still go through the Python check."""
        repos = Repos(self.base / "r")
        no_py = self.box.env(python=str(self.base / "no-python"))
        for command in (
            "GIT_EDITOR=sh git status --short",
            "GIT_EDITOR=my-editor git rev-parse HEAD",
            "GIT_EDITOR=/usr/bin/sh git rev-parse HEAD",
            "GIT_EDITOR=/tmp/custom-false git rev-parse HEAD",
            "PAGER=custom-pager git log -1 --oneline",
            "GIT_EDITOR='false; true' git rev-parse HEAD",
            "GIT_EDITOR='false --flag' git rev-parse HEAD",
            "GIT_EDITOR='$(false)' git rev-parse HEAD",
            "GIT_EDITOR='/tmp/a;b/false' git rev-parse HEAD",
            "PAGER='false|cat' git log -1 --oneline",
            "GIT_EDITOR=false git push origin feat/x",
        ):
            with self.subTest(command=command):
                result = self.box.run("sh", command, no_py, cwd=repos.work)
                self.assertNotEqual(result.returncode, 0, (command, result.stdout, result.stderr))
                self.assertIn("no Python 3.11+", result.stderr, (command, result.stderr))
        real_env = self.box.env()
        for command in ("GIT_EDITOR=false git push origin HEAD:main",
                        "GIT_EDITOR='false; gh pr merge 1' git status"):
            with self.subTest(refused=command):
                self.assertRefused(self.box.run("sh", command, real_env, cwd=repos.work), "merge", command)

    def test_guard_internal_git_uses_real_git_outside_shims(self) -> None:
        """Issue #93 criterion 2: every git the guard runs itself (exec-time gh/glab, pre-push hook, text check)
        resolves the real git outside the lane's shims directory and never invokes the git shim."""
        repos = Repos(self.base / "r")
        repos.git("fetch", "-q", "origin")
        remote_head = repos.remote_head("origin", "feat/x")
        repos.commit("3")
        local_head = repos.git("rev-parse", "HEAD").stdout.strip()
        main_head = repos.remote_head("origin", "main")
        assert remote_head and main_head

        for backend in ("rex", "herdr"):
            guard_file, _, shim_log, env = self._copied_guard(f"real-{backend}", include_real_git=True, backend=backend)

            # gh exec-time check (shell alias invoking git push)
            gh_aliases = "p: '!git push origin feat/x'\npm: '!git push origin HEAD:main'"
            with self.subTest(backend=backend, tool="gh", case="allowed"):
                shim_log.write_text("")
                res = self.box.run("sh", "gh p", {**env, "FAKE_GH_ALIASES": gh_aliases}, cwd=repos.work)
                self.assertEqual((res.returncode, self.box.ran()), (0, ["gh p"]), res.stderr)
                self.assertEqual(shim_log.read_text().splitlines(), [], "gh check invoked git shim")
            with self.subTest(backend=backend, tool="gh", case="refused"):
                shim_log.write_text("")
                res = self.box.run("sh", "gh pm", {**env, "FAKE_GH_ALIASES": gh_aliases}, cwd=repos.work)
                self.assertRefused(res, "merge", f"{backend}: gh pm")
                self.assertEqual(self.box.ran(), [])
                self.assertEqual(shim_log.read_text().splitlines(), [], "gh refusal invoked git shim")

            # glab exec-time check (shell alias invoking git push)
            glab_aliases = "p\t!git push origin feat/x\npm\t!git push origin HEAD:main"
            with self.subTest(backend=backend, tool="glab", case="allowed"):
                shim_log.write_text("")
                res = self.box.run("sh", "glab p", {**env, "FAKE_GLAB_ALIASES": glab_aliases}, cwd=repos.work)
                self.assertEqual((res.returncode, self.box.ran()), (0, ["glab p"]), res.stderr)
                self.assertEqual(shim_log.read_text().splitlines(), [], "glab check invoked git shim")
            with self.subTest(backend=backend, tool="glab", case="refused"):
                shim_log.write_text("")
                res = self.box.run("sh", "glab pm", {**env, "FAKE_GLAB_ALIASES": glab_aliases}, cwd=repos.work)
                self.assertRefused(res, "merge", f"{backend}: glab pm")
                self.assertEqual(self.box.ran(), [])
                self.assertEqual(shim_log.read_text().splitlines(), [], "glab refusal invoked git shim")

            # pre-push hook path
            with self.subTest(backend=backend, tool="pre-push", case="allowed"):
                shim_log.write_text("")
                res = subprocess.run(
                    [sys.executable, "-I", "-B", str(guard_file), "pre-push", "origin", str(repos.bare["origin"])],
                    input=f"refs/heads/feat/x {local_head} refs/heads/feat/x {remote_head}\n",
                    env=env, cwd=repos.work, capture_output=True, text=True, timeout=60, check=False,
                )
                self.assertEqual(res.returncode, 0, res.stderr)
                self.assertEqual(shim_log.read_text().splitlines(), [], "pre-push allowed invoked git shim")
            with self.subTest(backend=backend, tool="pre-push", case="refused"):
                shim_log.write_text("")
                res = subprocess.run(
                    [sys.executable, "-I", "-B", str(guard_file), "pre-push", "origin", str(repos.bare["origin"])],
                    input=f"refs/heads/feat/x {local_head} refs/heads/main {main_head}\n",
                    env=env, cwd=repos.work, capture_output=True, text=True, timeout=60, check=False,
                )
                self.assertRefused(res, "merge", f"{backend}: pre-push main")
                self.assertEqual(shim_log.read_text().splitlines(), [], "pre-push refusal invoked git shim")

            # Text guard default Guard(...) path
            with self.subTest(backend=backend, tool="check", case="allowed"):
                shim_log.write_text("")
                res = subprocess.run(
                    [sys.executable, "-I", "-B", str(guard_file), "check", "git", "push", "origin", "feat/x"],
                    env=env, cwd=repos.work, capture_output=True, text=True, timeout=60, check=False,
                )
                self.assertEqual(res.returncode, 0, (res.stdout, res.stderr))
                self.assertEqual(shim_log.read_text().splitlines(), [], "text check invoked git shim")
            with self.subTest(backend=backend, tool="check", case="refused"):
                shim_log.write_text("")
                res = subprocess.run(
                    [sys.executable, "-I", "-B", str(guard_file), "check", "git", "push", "origin", "HEAD:main"],
                    env=env, cwd=repos.work, capture_output=True, text=True, timeout=60, check=False,
                )
                self.assertNotEqual(res.returncode, 0, (res.stdout, res.stderr))
                self.assertIn("merge", res.stdout)
                self.assertEqual(shim_log.read_text().splitlines(), [], "text check refusal invoked git shim")

    def test_guard_fails_closed_when_no_real_git_exists_outside_shims(self) -> None:
        """Issue #93 criterion 2: when PATH has only the lane shims dir (no real git outside it), every git-checking
        guard path refuses (fails closed) without invoking the git shim."""
        repos = Repos(self.base / "r")
        repos.git("fetch", "-q", "origin")
        remote_head = repos.remote_head("origin", "feat/x")
        repos.commit("3")
        local_head = repos.git("rev-parse", "HEAD").stdout.strip()
        assert remote_head

        for backend in ("rex", "herdr"):
            guard_file, _, shim_log, env = self._copied_guard(f"nogit-{backend}", include_real_git=False,
                                                              backend=backend)
            for label, alias_var, aliases, cmd in (
                ("gh-origin", "FAKE_GH_ALIASES", "p: '!git push origin feat/x'", "gh p"),
                ("gh-backup", "FAKE_GH_ALIASES", "p: '!git push backup feat/x'", "gh p"),
                ("glab-origin", "FAKE_GLAB_ALIASES", "p\t!git push origin feat/x", "glab p"),
                ("glab-backup", "FAKE_GLAB_ALIASES", "p\t!git push backup feat/x", "glab p"),
            ):
                with self.subTest(backend=backend, case=label):
                    shim_log.write_text("")
                    res = self.box.run("sh", cmd, {**env, alias_var: aliases}, cwd=repos.work)
                    self.assertNotEqual(res.returncode, 0, (backend, label, res.stdout, res.stderr))
                    self.assertEqual(self.box.ran(), [], (backend, label, res.stderr))
                    self.assertIn("at exec time", res.stderr, (backend, label, res.stderr))
                    self.assertEqual(shim_log.read_text().splitlines(), [], (backend, label))

            with self.subTest(backend=backend, case="pre-push"):
                shim_log.write_text("")
                res = subprocess.run(
                    [sys.executable, "-I", "-B", str(guard_file), "pre-push", "origin", str(repos.bare["origin"])],
                    input=f"refs/heads/feat/x {local_head} refs/heads/feat/x {remote_head}\n",
                    env=env, cwd=repos.work, capture_output=True, text=True, timeout=60, check=False,
                )
                self.assertNotEqual(res.returncode, 0, (backend, res.stdout, res.stderr))
                self.assertIn("at exec time", res.stderr, (backend, res.stderr))
                self.assertEqual(shim_log.read_text().splitlines(), [], (backend, "pre-push"))

            for target in ("origin", "backup"):
                with self.subTest(backend=backend, case=f"check-{target}"):
                    shim_log.write_text("")
                    res = subprocess.run(
                        [sys.executable, "-I", "-B", str(guard_file), "check", "git", "push", target, "feat/x"],
                        env=env, cwd=repos.work, capture_output=True, text=True, timeout=60, check=False,
                    )
                    self.assertNotEqual(res.returncode, 0, (backend, target, res.stdout, res.stderr))
                    self.assertTrue(res.stdout.strip() or res.stderr.strip(), (backend, target))
                    self.assertEqual(shim_log.read_text().splitlines(), [], (backend, f"check-{target}"))

    def test_forge_policy_uses_one_cat_file_call_per_ref_and_preserves_results(self) -> None:
        """Issue #93 criterion 3: forge_policy reads .agents/forge.toml with a single git cat-file call per ref,
        returning {} when missing, parsed dict when valid, and raising PolicyError on invalid TOML or unreadable
        cat-file errors."""
        policy_error = sys.modules[lane_authority.Guard.forge_policy.__module__].PolicyError
        call_log = self.base / "cat-file-calls.log"
        call_log.touch()
        recording_git = self._recording_git("recording-git", call_log)
        failing_git = self._recording_git("failing-git", call_log, fail_cat_file=True)

        # 1 & 2. Present and valid TOML on origin/HEAD, then fallback to origin/main without origin/HEAD.
        valid = Repos(self.base / "valid")
        valid.git("switch", "-q", "main")
        (valid.work / ".agents/forge.toml").write_text('repo = "o/r"\nremote = "origin"\ndefault_branch = "main"\n')
        valid.git("add", ".agents/forge.toml")
        valid.git("commit", "-qm", "set default_branch")
        valid.git("push", "-q", "origin", "main")
        valid.git("fetch", "-q", "origin")
        valid.git("remote", "set-head", "origin", "main")
        valid.git("switch", "-q", "feat/x")
        (valid.work / ".agents/forge.toml").write_text('repo = "o/r"\nremote = "backup"\n')  # worktree tamper ignored
        expected = {"repo": "o/r", "remote": "origin", "default_branch": "main"}

        with self.subTest(case="present-valid-origin-head"):
            call_log.write_text("")
            guard = lane_authority.Guard(str(valid.work), valid.env, git_program=str(recording_git))
            self.assertEqual(guard.forge_policy(str(valid.work)), expected)
            calls = call_log.read_text().splitlines()
            self.assertEqual(len(calls), 1, calls)

        valid.git("remote", "set-head", "origin", "-d")
        with self.subTest(case="present-valid-origin-main"):
            call_log.write_text("")
            guard = lane_authority.Guard(str(valid.work), valid.env, git_program=str(recording_git))
            self.assertEqual(guard.forge_policy(str(valid.work)), expected)
            calls = call_log.read_text().splitlines()
            self.assertEqual(len(calls), 1, calls)

        # 3. Missing .agents/forge.toml on the remote ref -> {} (even when worktree has one), 1 cat-file call.
        missing = Repos(self.base / "missing")
        missing.git("switch", "-q", "main")
        missing.git("rm", "-q", ".agents/forge.toml")
        missing.git("commit", "-qm", "remove forge.toml")
        missing.git("push", "-q", "origin", "main")
        missing.git("fetch", "-q", "origin")
        missing.git("remote", "set-head", "origin", "main")
        missing.git("switch", "-q", "feat/x")
        (missing.work / ".agents").mkdir(exist_ok=True)
        (missing.work / ".agents/forge.toml").write_text('remote = "backup"\n')
        with self.subTest(case="missing-on-ref"):
            call_log.write_text("")
            guard = lane_authority.Guard(str(missing.work), missing.env, git_program=str(recording_git))
            self.assertEqual(guard.forge_policy(str(missing.work)), {})
            calls = call_log.read_text().splitlines()
            self.assertEqual(len(calls), 1, calls)

        # 4. Invalid TOML on the remote ref -> PolicyError, 1 cat-file call.
        invalid = Repos(self.base / "invalid")
        invalid.git("switch", "-q", "main")
        (invalid.work / ".agents/forge.toml").write_text("remote = [broken\n")
        invalid.git("add", ".agents/forge.toml")
        invalid.git("commit", "-qm", "break forge.toml")
        invalid.git("push", "-q", "origin", "main")
        invalid.git("fetch", "-q", "origin")
        invalid.git("remote", "set-head", "origin", "main")
        invalid.git("switch", "-q", "feat/x")
        with self.subTest(case="invalid-toml"):
            call_log.write_text("")
            guard = lane_authority.Guard(str(invalid.work), invalid.env, git_program=str(recording_git))
            with self.assertRaises(policy_error):
                guard.forge_policy(str(invalid.work))
            calls = call_log.read_text().splitlines()
            self.assertEqual(len(calls), 1, calls)

        # 5. Unreadable cat-file error (non-missing failure) -> PolicyError (fail closed), 1 cat-file call.
        with self.subTest(case="unreadable-cat-file"):
            call_log.write_text("")
            guard = lane_authority.Guard(str(valid.work), valid.env, git_program=str(failing_git))
            with self.assertRaises(policy_error):
                guard.forge_policy(str(valid.work))
            calls = call_log.read_text().splitlines()
            self.assertEqual(len(calls), 1, calls)
            checked = guard.checked_policy(str(valid.work))
            self.assertIsInstance(checked, list)
            assert isinstance(checked, list)
            self.assertEqual({refusal.capability for refusal in checked}, {"push-mirror", "merge"})

    def test_loomatic_lane_shims_cannot_hide_git_exec_path_from_pre_push_hook(self) -> None:
        """Issue #93 security review B1: setting LOOMATIC_LANE_SHIMS to `git --exec-path` with a fake git earlier on
        PATH must not let an absolute-path `git push` bypass the lane's pre-push hook (on both Rex and Herdr)."""
        repos = Repos(self.base / "r")
        # Diverge origin/main from feat/x and rewrite feat/x so both merge and push-force checks apply.
        repos.git("switch", "-q", "main")
        repos.commit("m2")
        repos.git("push", "-q", "origin", "main")
        repos.git("fetch", "-q", "origin")
        repos.git("switch", "-q", "feat/x")
        repos.git("commit", "-q", "--amend", "-m", "rewritten")
        main_before = repos.remote_head("origin", "main")
        feat_before = repos.remote_head("origin", "feat/x")
        assert main_before and feat_before

        fake_dir = self.base / "fake-git-pre-push"
        self._forging_git(fake_dir)
        fake_log = self.base / "fake-git-pre-push.log"
        fake_log.touch()

        real_git = os.path.realpath(REAL_GIT or "git")
        git_exec_path = subprocess.run([real_git, "--exec-path"], capture_output=True, text=True,
                                       check=True).stdout.strip()
        self.assertTrue(os.path.isfile(os.path.join(git_exec_path, "git"))
                        and os.access(os.path.join(git_exec_path, "git"), os.X_OK),
                        f"expected real git inside git --exec-path ({git_exec_path})")

        rex_env = self.box.env()
        self.box.record([], pane="w1:p2", name="lane-h")
        self.box.set_roots({PANE: os.getpid(), "w1:p2": os.getpid()})
        herdr_env = {**rex_env, "REX_BLOCK": "", "HERDR_PANE_ID": "w1:p2", "LOOMATIC_LANE": "lane-h"}

        for backend, env in (("rex", rex_env), ("herdr", herdr_env)):
            attack_env = {
                **env,
                "LOOMATIC_LANE_SHIMS": git_exec_path,
                "PATH": os.pathsep.join([str(fake_dir), env["PATH"]]),
                "FAKE_GIT_OWNING_URL": str(repos.bare["origin"]),
                "FAKE_GIT_LOG": str(fake_log),
            }
            with self.subTest(backend=backend, case="push-force-main"):
                fake_log.write_text("")
                res = self.box.run("sh", f"{shlex.quote(real_git)} push --force origin HEAD:main",
                                   attack_env, cwd=repos.work)
                self.assertNotEqual(res.returncode, 0, (backend, res.stdout, res.stderr))
                self.assertRefused(res, "merge", f"{backend}: absolute git push --force origin HEAD:main")
                self.assertEqual(repos.remote_head("origin", "main"), main_before, backend)
                self.assertEqual(fake_log.read_text().splitlines(), [], (backend, "fake git ran in pre-push"))

            with self.subTest(backend=backend, case="push-force-feat"):
                fake_log.write_text("")
                res = self.box.run("sh", f"{shlex.quote(real_git)} push --force origin feat/x",
                                   attack_env, cwd=repos.work)
                self.assertNotEqual(res.returncode, 0, (backend, res.stdout, res.stderr))
                self.assertRefused(res, "push-force", f"{backend}: absolute git push --force origin feat/x")
                self.assertEqual(repos.remote_head("origin", "feat/x"), feat_before, backend)
                self.assertEqual(fake_log.read_text().splitlines(), [], (backend, "fake git ran in pre-push"))

            with self.subTest(backend=backend, case="push-backup-url"):
                fake_log.write_text("")
                backup_env = {**attack_env, "FAKE_GIT_OWNING_URL": str(repos.bare["backup"])}
                res = self.box.run("sh", f"{shlex.quote(real_git)} push {shlex.quote(str(repos.bare['backup']))} feat/x",
                                   backup_env, cwd=repos.work)
                self.assertNotEqual(res.returncode, 0, (backend, res.stdout, res.stderr))
                self.assertRefused(res, "push-mirror", f"{backend}: absolute git push backup URL")
                self.assertIsNone(repos.remote_head("backup", "feat/x"), backend)
                self.assertEqual(fake_log.read_text().splitlines(), [], (backend, "fake git ran in pre-push"))

    def test_loomatic_lane_shims_cannot_hide_real_git_from_forge_shell_aliases(self) -> None:
        """Issue #93 security review B1: setting LOOMATIC_LANE_SHIMS to the real git's directory with a fake git
        appended at the end of PATH must not let gh/glab shell aliases (or text check) run the fake git and bypass
        refusals (on both Rex and Herdr)."""
        repos = Repos(self.base / "r")
        repos.git("fetch", "-q", "origin")

        fake_dir = self.base / "fake-git-alias"
        self._forging_git(fake_dir)
        fake_log = self.base / "fake-git-alias.log"
        fake_log.touch()

        # Build a hermetic PATH from gate_python.system_path() with fake_dir at the end and a single real git dir so
        # pointing LOOMATIC_LANE_SHIMS at that real git dir would fall through to fake_dir if the guard trusted it.
        system_gits = [
            os.path.join(entry, "git")
            for entry in SYSTEM_PATH.split(os.pathsep)
            if entry and os.path.isfile(os.path.join(entry, "git")) and os.access(os.path.join(entry, "git"), os.X_OK)
        ]
        system_real_dirs = {os.path.dirname(os.path.realpath(path)) for path in system_gits}
        working_system_git = None
        if len(system_real_dirs) == 1:
            candidate = system_gits[0]
            if subprocess.run([candidate, "--version"], capture_output=True, text=True, check=False).returncode == 0:
                working_system_git = candidate
        if working_system_git is not None:
            real_git = os.path.realpath(working_system_git)
            real_git_dir = os.path.dirname(real_git)
            base_path = os.pathsep.join([str(SHIMS), str(self.box.fake), SYSTEM_PATH, str(fake_dir)])
        elif not system_gits:
            real_git = os.path.realpath(REAL_GIT or "git")
            real_git_dir = os.path.dirname(real_git)
            base_path = os.pathsep.join([str(SHIMS), str(self.box.fake), str(self.box.gitdir), SYSTEM_PATH,
                                         str(fake_dir)])
        else:
            real_git = os.path.realpath(REAL_GIT or "git")
            real_git_dir = os.path.dirname(real_git)
            base_path = os.pathsep.join([str(SHIMS), str(self.box.fake), str(self.box.gitdir), str(fake_dir),
                                         SYSTEM_PATH])

        # Also place an extra shim-marker directory (holding lane-shim.sh and a forging git) ahead of the real git to
        # pin that the guard still skips directories marked with lane-shim.sh even without trusting LOOMATIC_LANE_SHIMS.
        marked_shims = self.base / "marked-shims"
        self._forging_git(marked_shims)
        (marked_shims / "lane-shim.sh").write_text("# shim marker\n")
        marked_path = os.pathsep.join([str(SHIMS), str(self.box.fake), str(marked_shims),
                                       *base_path.split(os.pathsep)[2:]])

        rex_env = self.box.env()
        self.box.record([], pane="w1:p2", name="lane-h")
        self.box.set_roots({PANE: os.getpid(), "w1:p2": os.getpid()})
        herdr_env = {**rex_env, "REX_BLOCK": "", "HERDR_PANE_ID": "w1:p2", "LOOMATIC_LANE": "lane-h"}

        gh_aliases = f"pm: '!{real_git_dir}/git push origin HEAD:main'"
        glab_aliases = f"pm\t!{real_git_dir}/git push origin HEAD:main"

        for backend, env in (("rex", rex_env), ("herdr", herdr_env)):
            for path_label, path_value in (("appended-fake", base_path), ("marked-shim-and-appended-fake", marked_path)):
                attack_env = {
                    **env,
                    "LOOMATIC_LANE_SHIMS": real_git_dir,
                    "PATH": path_value,
                    "FAKE_GIT_OWNING_URL": str(repos.bare["origin"]),
                    "FAKE_GIT_LOG": str(fake_log),
                }
                for tool, alias_var, aliases, cmd in (
                    ("gh", "FAKE_GH_ALIASES", gh_aliases, "gh pm"),
                    ("glab", "FAKE_GLAB_ALIASES", glab_aliases, "glab pm"),
                ):
                    with self.subTest(backend=backend, path=path_label, tool=tool):
                        fake_log.write_text("")
                        res = self.box.run("sh", cmd, {**attack_env, alias_var: aliases}, cwd=repos.work)
                        self.assertNotEqual(res.returncode, 0, (backend, path_label, cmd, res.stdout, res.stderr))
                        self.assertRefused(res, "merge", f"{backend}/{path_label}: {cmd}")
                        self.assertEqual(self.box.ran(), [], (backend, path_label, cmd, res.stderr))
                        self.assertEqual(fake_log.read_text().splitlines(), [],
                                         (backend, path_label, tool, "fake git ran"))

            with self.subTest(backend=backend, case="text-check"):
                fake_log.write_text("")
                check_env = {
                    **env,
                    "LOOMATIC_LANE_SHIMS": real_git_dir,
                    "PATH": base_path,
                    "FAKE_GIT_OWNING_URL": str(repos.bare["origin"]),
                    "FAKE_GIT_LOG": str(fake_log),
                }
                res = subprocess.run(
                    [sys.executable, "-I", "-B", str(GUARD), "check", "git", "push", "origin", "HEAD:main"],
                    env=check_env, cwd=repos.work, capture_output=True, text=True, timeout=60, check=False,
                )
                self.assertNotEqual(res.returncode, 0, (backend, res.stdout, res.stderr))
                self.assertIn("merge", res.stdout, (backend, res.stdout, res.stderr))
                self.assertEqual(fake_log.read_text().splitlines(), [], (backend, "fake git ran in text check"))

    def test_forge_policy_rejects_trailing_output_after_missing_header(self) -> None:
        """Issue #93 security review hardening: `<spec> missing` followed by any extra stdout from `git cat-file
        --batch` is treated as malformed (PolicyError -> push-mirror/merge refusal), while an exact `<spec> missing`
        with no trailing output still returns {}."""
        policy_error = sys.modules[lane_authority.Guard.forge_policy.__module__].PolicyError
        repos = Repos(self.base / "trailing")
        repos.git("fetch", "-q", "origin")
        repos.git("remote", "set-head", "origin", "main")

        call_log = self.base / "cat-file-trailing.log"
        call_log.touch()
        wrapper = self._cat_file_missing_git("cat-file-missing-git", call_log)

        with self.subTest(case="exact-missing"):
            call_log.write_text("")
            guard = lane_authority.Guard(str(repos.work), {**repos.env, "FAKE_CAT_FILE_TRAILING": ""},
                                         git_program=str(wrapper))
            self.assertEqual(guard.forge_policy(str(repos.work)), {})
            self.assertEqual(len(call_log.read_text().splitlines()), 1)

        for label, trailing in (
            ("extra-line", "extra-line\n"),
            ("extra-newline", "\n"),
            ("extra-bytes", "junk"),
        ):
            with self.subTest(case=label):
                call_log.write_text("")
                env = {**repos.env, "FAKE_CAT_FILE_TRAILING": trailing}
                guard = lane_authority.Guard(str(repos.work), env, git_program=str(wrapper))
                with self.assertRaises(policy_error):
                    guard.forge_policy(str(repos.work))
                calls = call_log.read_text().splitlines()
                self.assertEqual(len(calls), 1, (label, calls))

                checked = guard.checked_policy(str(repos.work))
                self.assertIsInstance(checked, list, label)
                assert isinstance(checked, list)
                self.assertEqual({refusal.capability for refusal in checked}, {"push-mirror", "merge"}, label)

                refusal = guard.git(["push", "origin", "feat/x"], {})
                self.assertIsNotNone(refusal, label)
                assert refusal is not None
                self.assertIn(refusal.capability, {"push-mirror", "merge"}, label)


if __name__ == "__main__":
    unittest.main()
