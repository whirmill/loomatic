#!/usr/bin/env python3
"""Interpreter hygiene of the managed hooks: the link to the interpreter they run on.

Every install records it (~/.local/lib/loomatic/python3, harness_config.HOOK_PYTHON; never the link earlier syncs
kept at the former path, FORMER_HOOK_PYTHON) before any component, names a problem at it before anything is written,
and a sync replaces the hook commands every earlier form wrote with exactly one managed group per event. Hermetic:
temporary homes, on a fixture repository (fixture_tree.py, #228). The checkout's own launchers, Herdr plugins and
shell launchers: tests/repo/test_python_hygiene.py.
"""
from __future__ import annotations

import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

sys.dont_write_bytecode = True
from fixture_tree import fixture_repo  # noqa: E402

ROOT = fixture_repo()  # never the checkout's trees (#228)

import engram_config  # noqa: E402
from harness_config import (  # noqa: E402
    HOOK_PYTHON, hook_python_problem, record_hook_python,
)

# The link's path before the project was renamed from dotfiles, frozen: never edit. No reader and no install uses it
# (since stage 8c, #171, no install removes it either: docs/cleanup.md).
FORMER_HOOK_PYTHON = ".local/lib/dotfiles/python3"

# A python3 that runs the script it is given as Python 3.9 would see itself (version_info and version), on the
# real interpreter: a launcher's version check takes it for macOS's /usr/bin/python3.
FAKE_OLD = """#!/bin/sh
exec '{real}' -c 'import runpy, sys
sys.version_info = (3, 9, 6, "final", 0)
sys.version = "3.9.6 (fake) [Clang]"
sys.argv = sys.argv[2:] if sys.argv[1:2] == ["-B"] else sys.argv[1:]
runpy.run_path(sys.argv[0], run_name="__main__")' "$@"
"""
# The interpreter an install records, as a separate file: a launcher re-running on it is seen to run anew.
RECORDED = "#!/bin/sh\nexec '{real}' \"$@\"\n"
def clean_env(**extra: str) -> dict[str, str]:
    """The environment without the lane variables of the session running the test (its own lane, if any), the Pi
    locations that would send a launcher to the real agent directory or memory home, CI runner flags, nor anything
    that chooses a multiplexer backend (the session's, MUX_BACKEND, a config home with the user's mux/config.toml)."""
    env = {key: value for key, value in os.environ.items()
           if not key.startswith(("LOOMATIC_LANE", "GIT_CONFIG_"))
           and key not in ("HERDR_PANE_ID", "HERDR_ENV", "REX_BLOCK", "REX_SESSION", "MUX_BACKEND", "XDG_CONFIG_HOME",
                           "PI_CODING_AGENT_DIR", "PI_ENGRAM_HOME", "CI", "GITHUB_ACTIONS")}
    for shims in {os.environ.get("LOOMATIC_LANE_SHIMS")} - {None, ""}:
        env["PATH"] = os.pathsep.join(entry for entry in env.get("PATH", "").split(os.pathsep)
                                      if os.path.realpath(entry) != os.path.realpath(shims))
    return {**env, "PYTHONDONTWRITEBYTECODE": "1", **extra}


class Base(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory(prefix="py-hygiene-")
        self.base = Path(self.tmp.name).resolve()
        self.home = self.base / "home"
        self.home.mkdir()
        self.bin = self.base / "old-bin"
        self.bin.mkdir()
        self.write(self.bin / "python3", FAKE_OLD.format(real=sys.executable))

    def tearDown(self) -> None:
        self.tmp.cleanup()

    @staticmethod
    def write(path: Path, text: str) -> Path:
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text)
        path.chmod(0o755)
        return path

    def record(self, target: str | Path | None = None, relative: str = HOOK_PYTHON) -> Path:
        """The link an install leaves (`relative`: HOOK_PYTHON, or the one earlier syncs kept at FORMER_HOOK_PYTHON);
        by default to a wrapper of the real interpreter (another file)."""
        if target is None:
            target = self.write(self.base / "recorded-python", RECORDED.format(real=sys.executable))
        link = self.home / relative
        link.parent.mkdir(parents=True, exist_ok=True)
        link.unlink(missing_ok=True)
        link.symlink_to(target)
        return link

    def old_env(self, **extra: str) -> dict[str, str]:
        """HOME the temporary home and the fake 3.9 python3 first on PATH."""
        env = clean_env(HOME=str(self.home), **extra)
        return {**env, "PATH": f"{self.bin}{os.pathsep}{env.get('PATH', '')}"}


class RecordTests(Base):
    def test_record_points_the_link_at_an_absolute_interpreter_once(self) -> None:
        self.assertTrue(record_hook_python(self.home, sys.executable))
        link = self.home / HOOK_PYTHON
        self.assertEqual(os.readlink(link), sys.executable)
        self.assertFalse(record_hook_python(self.home, sys.executable), "an unchanged link is not rewritten")
        other = self.write(self.base / "other-python", RECORDED.format(real=sys.executable))
        self.assertTrue(record_hook_python(self.home, str(other)))
        self.assertEqual(os.readlink(link), str(other))
        self.assertEqual([path.name for path in link.parent.iterdir()], ["python3"], "no staged link is left")
        for bad in ("python3", str(self.base / "missing")):
            with self.assertRaises(ValueError):
                record_hook_python(self.home, bad)

    def test_record_writes_only_the_recorded_link(self) -> None:
        former = self.home / FORMER_HOOK_PYTHON
        former.parent.mkdir(parents=True)
        former.symlink_to(self.base / "an-older-python")  # a link an earlier sync left
        self.assertTrue(record_hook_python(self.home, sys.executable))
        self.assertEqual(os.readlink(self.home / HOOK_PYTHON), sys.executable)
        self.assertEqual(os.readlink(former), str(self.base / "an-older-python"), "the former link is not written")
        self.assertFalse(record_hook_python(self.home, sys.executable), "an unchanged link is not rewritten")

    def test_a_conflict_at_the_former_link_no_longer_stops_the_install(self) -> None:
        former = self.home / FORMER_HOOK_PYTHON
        former.mkdir(parents=True)
        self.assertIsNone(hook_python_problem(self.home, sys.executable))
        self.assertTrue(record_hook_python(self.home, sys.executable))
        self.assertTrue(former.is_dir(), "never touched")
        (self.home / HOOK_PYTHON).unlink()
        (self.home / HOOK_PYTHON).parent.rmdir()
        (self.home / HOOK_PYTHON).parent.symlink_to(self.base)  # a symlinked directory on the way
        self.assertIn("must be a real directory", hook_python_problem(self.home, sys.executable) or "")

    def test_record_refuses_a_symlinked_directory_on_the_way(self) -> None:
        elsewhere = self.base / "elsewhere"
        elsewhere.mkdir()
        (self.home / ".local").mkdir()
        (self.home / ".local/lib").symlink_to(elsewhere)
        with self.assertRaises(ValueError):
            record_hook_python(self.home, sys.executable)
        self.assertEqual(list(elsewhere.iterdir()), [])

    def test_a_problem_at_the_link_is_named_before_anything_is_written(self) -> None:
        self.assertIsNone(hook_python_problem(self.home, sys.executable))
        link = self.home / HOOK_PYTHON
        link.mkdir(parents=True)
        self.assertIn("is not a link", hook_python_problem(self.home, sys.executable) or "")
        link.rmdir()
        link.write_text("")
        self.assertIn("is not a link", hook_python_problem(self.home, sys.executable) or "")
        with self.assertRaises(ValueError):
            record_hook_python(self.home, sys.executable)
        link.unlink()
        self.assertIn("not an absolute executable", hook_python_problem(self.home, str(self.base)) or "")

    def test_the_recorded_python_prefers_the_path_name_of_the_same_file(self) -> None:
        # Homebrew's sys.executable (opt/python@3.X) goes with its formula; the python3 on PATH that
        # is the same file (/opt/homebrew/bin/python3) follows brew's current Python. Another file never wins.
        same = self.base / "same-bin"
        same.mkdir()
        (same / "python3").symlink_to(os.path.realpath(sys.executable))
        script = "import sys; sys.path.insert(0, sys.argv[1]); import harness_config; print(harness_config.bootstrap_python())"
        for path, expected in ((str(same), str(same / "python3")), (str(self.bin), sys.executable)):
            shown = subprocess.run([sys.executable, "-c", script, str(ROOT / "installer/lib/loomatic_installer")], capture_output=True,
                                   text=True, env=clean_env(PATH=path), timeout=30)
            if path == str(self.bin) and sys.prefix != sys.base_prefix:
                expected = sys._base_executable
            self.assertEqual(shown.stdout.strip(), expected, shown.stderr)

    def test_an_install_records_the_link_before_any_component_is_synced(self) -> None:
        # The hooks, shims and launchers a sync writes run on the link, so it exists first; a
        # conflict at the link stops the install at its preflight, before any write.
        import contextlib
        import io
        import tomllib
        from bootstrap import BootstrapApp
        from runner import BootstrapError
        manifest = tomllib.loads((ROOT / "installer/manifest.toml").read_text())
        app = BootstrapApp(repo_root=ROOT, home=self.home, manifest=manifest, dry_run=False)
        seen: list[tuple[str, bool]] = []
        original = app.sync_component

        def spy(component: str) -> None:
            seen.append((component, (self.home / HOOK_PYTHON).is_symlink()))
            original(component)

        app.sync_component = spy  # type: ignore[method-assign]
        with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
            app.apply_install(components=["git"], dependencies=[], skip_dependency_install=True, deps_only=False)
        self.assertEqual(seen, [("git", True)])
        self.assertEqual(os.path.realpath(self.home / HOOK_PYTHON), os.path.realpath(sys.executable))

        home = self.base / "conflict-home"
        (home / HOOK_PYTHON).mkdir(parents=True)
        app = BootstrapApp(repo_root=ROOT, home=home, manifest=manifest, dry_run=False)
        app.sync_component = spy  # type: ignore[method-assign]
        seen.clear()
        with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
            with self.assertRaises(BootstrapError) as raised:
                app.apply_install(components=["git"], dependencies=[], skip_dependency_install=True, deps_only=False)
        self.assertIn("is not a link", str(raised.exception))
        self.assertEqual(seen, [], "no component was synced")
        self.assertFalse((home / ".gitconfig").exists())

        # A component that fails still ran on the link, recorded first.
        home = self.base / "failing-home"
        home.mkdir()
        app = BootstrapApp(repo_root=ROOT, home=home, manifest=manifest, dry_run=False)

        def failing(component: str) -> None:
            seen.append((component, (home / HOOK_PYTHON).is_symlink()))
            raise OSError("injected failure")

        app.sync_component = failing  # type: ignore[method-assign]
        with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
            with self.assertRaises(OSError):
                app.apply_install(components=["git"], dependencies=[], skip_dependency_install=True, deps_only=False)
        self.assertEqual(seen, [("git", True)])

    def test_an_install_records_it_and_a_dry_run_does_not(self) -> None:
        env = clean_env(HOME=str(self.home), LOOMATIC_REX_AGENT_SETUP="0")
        base = [sys.executable, str(ROOT / "installer/sync.py"), "install", "--yes", "--packages", "git",
                "--skip-dependency-install", "--home", str(self.home)]
        dry = subprocess.run([*base, "--dry-run"], capture_output=True, text=True, env=env, timeout=300)
        self.assertEqual(dry.returncode, 0, dry.stdout + dry.stderr)
        self.assertFalse(os.path.lexists(self.home / HOOK_PYTHON))
        self.assertIn("Would record the hooks' Python", dry.stdout + dry.stderr)
        real = subprocess.run(base, capture_output=True, text=True, env=env, timeout=300)
        self.assertEqual(real.returncode, 0, real.stdout + real.stderr)
        self.assertEqual(os.path.realpath(self.home / HOOK_PYTHON), os.path.realpath(sys.executable))
        self.assertFalse(os.path.lexists(self.home / FORMER_HOOK_PYTHON), "the former link is never written")


# Hook commands exactly as a sync before the hooks' interpreter moved (commit 2a169b9) wrote them, frozen here as
# literals for a home at /HOME (@MISSING@: its missing-interpreter line; @HARNESS@: claude or codex), never derived
# from the production helpers or hook_fixtures: the templates of the pre-rename forms below (pre_rename). Their
# own form, on the former link, left the managed entries rule in stage 8c (#171).
PRE_MOVE_GUARD = (
    "[ -f '/HOME/.local/lib/mux/lane_authority.py' ] || exit 0; p=$(cat); "
    'case "${DOTFILES_LANE:+L}:$p" in '
    "L:*push*|L:*send-pack*|L:*merge*|L:*forge*task*|L:*kubectl*|L:*helm*|L:*\\\\u0026*) "
    "[ -f '/HOME/.local/lib/dotfiles/python3' ] && [ -x '/HOME/.local/lib/dotfiles/python3' ] || "
    """{ [ -n "${DOTFILES_LANE:-}" ] || exit 0; printf '%s\\n' '@MISSING@' >&2; exit 2; }; """
    """printf '%s' "$p" | '/HOME/.local/lib/dotfiles/python3' '/HOME/.local/lib/mux/lane_authority.py' @HARNESS@;; """
    """*\\&*) printf '%s\\n' "$p" | grep -qE '(^|[^&><|;])&([^&>]|$)' || exit 0; """
    "[ -f '/HOME/.local/lib/dotfiles/python3' ] && [ -x '/HOME/.local/lib/dotfiles/python3' ] || "
    """{ [ -n "${DOTFILES_LANE:-}" ] || exit 0; printf '%s\\n' '@MISSING@' >&2; exit 2; }; """
    """printf '%s' "$p" | '/HOME/.local/lib/dotfiles/python3' '/HOME/.local/lib/mux/lane_authority.py' @HARNESS@;; """
    "esac")
PRE_MOVE_SESSION = (
    """[ -n "${DOTFILES_LANE:-}" ] && [ -f '/HOME/.local/lib/mux/lane_session.py' ] && """
    "[ -f '/HOME/.local/lib/dotfiles/python3' ] && [ -x '/HOME/.local/lib/dotfiles/python3' ] || exit 0; "
    "'/HOME/.local/lib/dotfiles/python3' '/HOME/.local/lib/mux/lane_session.py' codex >/dev/null 2>&1; exit 0")


# The commands a sync after the interpreter moved but before the lane's rename (main before PR #160) wrote: the
# PRE_MOVE_* commands on HOOK_PYTHON with its missing-interpreter line, their lane marker still DOTFILES_LANE alone;
# and the root notifier's commands, which never named an interpreter. Frozen literals too, never derived from
# harness_config.
PRE_RENAME_MISSING = (
    "Loomatic: no Python 3.11+ recorded at /HOME/.local/lib/loomatic/python3 (the interpreter of the managed hooks): "
    "rerun python3 scripts/bootstrap.py install --yes --skip-dependency-install from the Loomatic checkout with "
    "Python 3.11+ to record it, or restore the link alone: mkdir -p /HOME/.local/lib/loomatic && ln -sfn "
    "<absolute path of a Python 3.11+> /HOME/.local/lib/loomatic/python3")
PRE_RENAME_NOTIFY = (
    """[ -z "${DOTFILES_LANE:-}" ] && [ -f '/HOME/.local/lib/mux/mux_notify.py' ] && """
    "grep -qE '^[[:space:]]*enabled[[:space:]]*=[[:space:]]*true' "
    """"${XDG_CONFIG_HOME:-$HOME/.config}/mux/notify.toml" 2>/dev/null || exit 0; """
    "python3 '/HOME/.local/lib/mux/mux_notify.py' hook @HARNESS@ >/dev/null 2>&1; exit 0")


def pre_rename(template: str, home: Path, harness: str = "") -> str:
    """A PRE_MOVE_* (or PRE_RENAME_NOTIFY) command as a sync before the lane's rename wrote it for `home`."""
    return (template.replace("@MISSING@", PRE_RENAME_MISSING).replace("@HARNESS@", harness)
            .replace("/HOME/.local/lib/dotfiles/python3", "/HOME/.local/lib/loomatic/python3")
            .replace("/HOME", str(home)))


# The guard and notifier commands a sync after the lane's rename but before the lane guard failed closed wrote (main
# before the fail-closed change): the pre-rename commands with the combined lane marker. Frozen literals too.
def pre_fail_closed(template: str, home: Path, harness: str = "") -> str:
    """A PRE_MOVE_GUARD or PRE_RENAME_NOTIFY command as a sync before the lane guard failed closed wrote it."""
    return (pre_rename(template, home, harness)
            .replace('p=$(cat); case "${DOTFILES_LANE:+L}:$p" in',
                     'p=$(cat); lane=${LOOMATIC_LANE:-${DOTFILES_LANE:-}}; case "${lane:+L}:$p" in')
            .replace('"${DOTFILES_LANE:-}"', '"${LOOMATIC_LANE:-${DOTFILES_LANE:-}}"'))


def dropped(home: Path, group: dict, script: str) -> bool:
    """Whether sync's managed entries rule (harness_config.drop_hook_matching) removes `group`, a matcher group a sync
    wrote running `script` (home-relative), whole."""
    from harness_config import drop_hook_matching
    return drop_hook_matching({"Event": [group]}, home / script, home=home) == {}


def in_form(group: dict, form) -> dict:
    """`group` with each hook command as `form` (a hook_fixtures earlier form) gives it."""
    return {**group, "hooks": [{**hook, "command": form(hook["command"])} for hook in group["hooks"]]}


class UpgradeTests(Base):
    def test_engram_sync_replaces_the_bare_python3_hook_with_exactly_one(self) -> None:
        settings = self.home / ".claude/settings.json"
        codex = self.home / ".codex/hooks.json"
        local = {"hooks": [{"type": "command", "command": "local-hook"}]}
        old = {name: {"hooks": [{"type": "command", "command": engram_config.former_hook_command(self.home, name),
                                 "timeout": 30}]} for name in ("claude", "codex")}
        settings.parent.mkdir(parents=True)
        settings.write_text(json.dumps({"hooks": {"SessionStart": [local, old["claude"]], "PostCompact": [old["claude"]]}}))
        codex.parent.mkdir(parents=True)
        codex.write_text(json.dumps({"hooks": {"SessionStart": [old["codex"]]}}))
        for write in engram_config.plan(ROOT, self.home):
            write.path.parent.mkdir(parents=True, exist_ok=True)
            write.path.write_bytes(write.content)
            write.path.chmod(write.mode)
        claude_hooks = json.loads(settings.read_text())["hooks"]
        commands = [hook["command"] for groups in claude_hooks.values() for group in groups for hook in group["hooks"]]
        self.assertEqual(commands, ["local-hook", engram_config.hook_command(self.home, "claude"),
                                    engram_config.hook_command(self.home, "claude")])
        codex_hooks = json.loads(codex.read_text())["hooks"]
        self.assertEqual([hook["command"] for group in codex_hooks["SessionStart"] for hook in group["hooks"]],
                         [engram_config.hook_command(self.home, "codex")])
        self.assertEqual(engram_config.plan(ROOT, self.home), [], "a second sync changes nothing")

    def test_a_home_synced_before_the_lane_rename_ends_with_one_managed_group_per_event(self) -> None:
        """Review of PR #160 (codex 2, gemini S2; PR-A2 folded in): the lane session and root notifier groups a sync
        before the rename wrote (lane marker DOTFILES_LANE alone, PRE_RENAME_*) are replaced by the current ones,
        never doubled, beside local groups; Engram's are untouched; a second sync changes nothing. The guard's
        (retired, #167) is still a managed invocation under the rule, though no sync drops it any more (stage 8c).
        Mutations caught: claude_config not dropping the notify groups."""
        import contextlib
        import io
        import tomllib
        from bootstrap import BootstrapApp
        from harness_config import LANE_SESSION, NOTIFIER, lane_session_hooks, notify_hooks
        from hook_fixtures import LANE_GUARD
        home = self.home

        def group(command: str, timeout: int, matcher: str | None = None, **extra: str) -> dict:
            hooks = [{"type": "command", "command": command, "timeout": timeout, **extra}]
            return {"matcher": matcher, "hooks": hooks} if matcher else {"hooks": hooks}
        old = {"claude_guard": group(pre_rename(PRE_MOVE_GUARD, home, "claude"), 15, "^Bash$"),
               "codex_guard": group(pre_rename(PRE_MOVE_GUARD, home, "codex"), 15, "^Bash$", onFailure="block"),
               "codex_session": group(pre_rename(PRE_MOVE_SESSION, home), 10),
               "claude_ask": group(pre_rename(PRE_RENAME_NOTIFY, home, "claude"), 10, "^AskUserQuestion$"),
               "claude_permission": group(pre_rename(PRE_RENAME_NOTIFY, home, "claude"), 10, "permission_prompt")}
        # Exactly what that sync wrote is a managed invocation sync drops (the managed entries rule).
        for name, script in (("claude_guard", LANE_GUARD), ("codex_guard", LANE_GUARD), ("codex_session", LANE_SESSION),
                             ("claude_ask", NOTIFIER), ("claude_permission", NOTIFIER)):
            self.assertTrue(dropped(home, old[name], script), name)
        engram = engram_config.hook_command(home, "claude")
        engram_group = {"matcher": "^(startup|resume|clear|compact)$",
                        "hooks": [{"type": "command", "command": engram, "timeout": 30}]}
        local = {"hooks": [{"type": "command", "command": "local-hook"}]}
        settings = home / ".claude/settings.json"
        settings.parent.mkdir(parents=True)
        settings.write_text(json.dumps({"hooks": {
            "PreToolUse": [{"matcher": "^Bash$", **local}, old["claude_ask"]],
            "Notification": [old["claude_permission"]], "SessionStart": [engram_group, local]}}))
        codex = home / ".codex/hooks.json"
        codex.parent.mkdir(parents=True)
        codex.write_text(json.dumps({"hooks": {"PreToolUse": [local],
                                               "SessionStart": [old["codex_session"]]}}))
        manifest = tomllib.loads((ROOT / "installer/manifest.toml").read_text())
        app = BootstrapApp(repo_root=ROOT, home=home, manifest=manifest, dry_run=False)
        for _ in range(2):  # the second sync changes nothing
            with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
                app.apply_install(components=["claude", "orchestration", "engram-memory"], dependencies=[],
                                  skip_dependency_install=True, deps_only=False)

        def commands(path: Path) -> dict[str, list[str]]:
            hooks = json.loads(path.read_text())["hooks"]
            return {event: [hook["command"] for group in groups for hook in group["hooks"]]
                    for event, groups in hooks.items()}
        notify = notify_hooks(home)
        self.assertEqual(commands(settings), {
            "PreToolUse": ["local-hook", notify["PreToolUse"]["hooks"][0]["command"]],
            "Notification": [notify["Notification"]["hooks"][0]["command"]],
            "SessionStart": [engram, "local-hook"], "PostCompact": [engram_config.hook_command(home, "claude")]})
        self.assertEqual(commands(codex), {
            "PreToolUse": ["local-hook"],
            "SessionStart": [lane_session_hooks(home)["SessionStart"]["hooks"][0]["command"],
                             engram_config.hook_command(home, "codex")]})
        for path in (settings, codex):
            self.assertNotIn('"${DOTFILES_LANE:-}"', path.read_text(), path)
            self.assertNotIn("${DOTFILES_LANE:+L}", path.read_text(), path)

    def test_a_home_synced_before_the_guard_failed_closed_ends_with_one_managed_group_per_event(self) -> None:
        """The notifier groups a sync before the lane guard failed closed wrote (the notifier on a bare python3:
        pre_fail_closed) are the newest earlier form, replaced by sync, never doubled, beside local groups; a second
        sync changes nothing. The guard's form of that sync (a missing guard exits 0) is still a managed invocation
        under the rule, though no sync drops the retired guard's group any more (stage 8c)."""
        import contextlib
        import io
        import tomllib
        from bootstrap import BootstrapApp
        from harness_config import NOTIFIER, notify_hooks
        from hook_fixtures import LANE_GUARD
        home = self.home

        def group(command: str, timeout: int, matcher: str, **extra: str) -> dict:
            return {"matcher": matcher, "hooks": [{"type": "command", "command": command, "timeout": timeout, **extra}]}
        old = {"claude_guard": group(pre_fail_closed(PRE_MOVE_GUARD, home, "claude"), 15, "^Bash$"),
               "codex_guard": group(pre_fail_closed(PRE_MOVE_GUARD, home, "codex"), 15, "^Bash$", onFailure="block"),
               "claude_ask": group(pre_fail_closed(PRE_RENAME_NOTIFY, home, "claude"), 10, "^AskUserQuestion$"),
               "claude_permission": group(pre_fail_closed(PRE_RENAME_NOTIFY, home, "claude"), 10,
                                          "permission_prompt")}
        self.assertIn(f"[ -f '{home}/.local/lib/mux/lane_authority.py' ] || exit 0;", old["claude_guard"]["hooks"][0]["command"])
        for name, script in (("claude_guard", LANE_GUARD), ("codex_guard", LANE_GUARD), ("claude_ask", NOTIFIER),
                             ("claude_permission", NOTIFIER)):
            self.assertTrue(dropped(home, old[name], script), name)
        local = {"hooks": [{"type": "command", "command": "local-hook"}]}
        settings = home / ".claude/settings.json"
        settings.parent.mkdir(parents=True)
        settings.write_text(json.dumps({"hooks": {
            "PreToolUse": [{"matcher": "^Bash$", **local}, old["claude_ask"]],
            "Notification": [old["claude_permission"]]}}))
        codex = home / ".codex/hooks.json"
        codex.parent.mkdir(parents=True)
        codex.write_text(json.dumps({"hooks": {"PreToolUse": [local]}}))
        manifest = tomllib.loads((ROOT / "installer/manifest.toml").read_text())
        app = BootstrapApp(repo_root=ROOT, home=home, manifest=manifest, dry_run=False)
        for _ in range(2):  # the second sync changes nothing
            with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
                app.apply_install(components=["claude", "orchestration"], dependencies=[],
                                  skip_dependency_install=True, deps_only=False)
        notify = notify_hooks(home)
        claude_hooks = json.loads(settings.read_text())["hooks"]
        self.assertEqual([hook["command"] for group in claude_hooks["PreToolUse"] for hook in group["hooks"]],
                         ["local-hook", notify["PreToolUse"]["hooks"][0]["command"]])
        self.assertEqual([hook["command"] for group in claude_hooks["Notification"] for hook in group["hooks"]],
                         [notify["Notification"]["hooks"][0]["command"]])
        codex_hooks = json.loads(codex.read_text())["hooks"]
        self.assertEqual([hook["command"] for group in codex_hooks["PreToolUse"] for hook in group["hooks"]],
                         ["local-hook"])


    # SHA-256 of each hook command a sync during the lane's rename wrote (main d94198f, either lane name), for a home
    # at /HOME: frozen literals, never derived, so hook_fixtures.dual_lane_command cannot drift from what every
    # machine synced before this change has installed.
    DURING_RENAME = {
        ("guard", "claude"): "2939d36576fc64382aa81b81ff214a1dbf49f3e1b9767a762d490b244b4256a6",
        ("guard", "codex"): "8f99dedadf0677869c932a0826dbec5fb35534f7922b9d3f5b9fd017df515190",
        ("guard", "agy"): "5476c40859a8c312abc974464e85d41bd068efb55134d97e2d61255b5a4a0f3f",
        ("notify", "claude"): "0f278e210b3b16a45e6c62626b6509efe7badcf68c8357affeec021aa3dcec18",
        ("notify", "codex"): "281b92401338ae25ee2453b0877b2651112effeefa2297f7daf69eeb9b4b4b0d",
        ("notify", "agy"): "a4ba6e2e2d56962c7d01b7d37f932052b241faf7fe9d0d9699816e3e131188f7",
        ("session", "codex"): "c0b72c696315f96d5d9f4b33cd0fc461600cc09c1a73ea209398019db2ef4c92",
        ("session", "agy"): "d31652e545ecc6fd6399893f47c5c5e3d9dd12ac79c83adb5391a7f68af562b1",
    }

    def test_a_home_synced_during_the_lane_rename_ends_with_one_managed_group_per_event(self) -> None:
        """The lane session and root notifier groups a sync during the rename wrote (either lane name: the form
        every machine has before this change) are the newest earlier form, replaced by the current ones
        (LOOMATIC_LANE alone), never doubled, beside local groups; a second sync changes nothing. The dual form is
        pinned byte for byte to what that sync wrote (the retired guard's too, a fixture of the rule's tests)."""
        import contextlib
        import hashlib
        import io
        import tomllib
        import hook_fixtures
        from bootstrap import BootstrapApp
        from harness_config import lane_session_hooks, notify_hooks
        from hook_fixtures import (before_loomux, dual_lane_command, lane_guard_command, lane_guard_hooks,
                                   pre_loomux_lane_session_command, pre_loomux_notify_command)
        # The notifier and the lane session hook as they were then: before the loomux switchover (#310).
        makers = {"guard": lane_guard_command, "notify": pre_loomux_notify_command,
                  "session": pre_loomux_lane_session_command}
        for (kind, harness), digest in self.DURING_RENAME.items():
            with self.subTest(kind=kind, harness=harness):
                written = dual_lane_command(makers[kind](Path("/HOME"), harness))
                self.assertEqual(hashlib.sha256(written.encode()).hexdigest(), digest)
                self.assertIn(hook_fixtures.DUAL_LANE_SET, written)
                self.assertNotIn("DOTFILES_LANE", makers[kind](Path("/HOME"), harness))
        home = self.home
        loomux = before_loomux(home)

        def during(command: str) -> str:
            return dual_lane_command(loomux(command))
        old = {"claude_guard": in_form(lane_guard_hooks(home, "claude")["PreToolUse"], dual_lane_command),
               "codex_guard": in_form(lane_guard_hooks(home, "codex")["PreToolUse"], dual_lane_command),
               "codex_session": in_form(lane_session_hooks(home)["SessionStart"], during),
               **{f"claude_{event}": in_form(group, during) for event, group in notify_hooks(home).items()}}
        for group in old.values():
            self.assertIn(hook_fixtures.DUAL_LANE_SET, group["hooks"][0]["command"])
        local = {"hooks": [{"type": "command", "command": "local-hook"}]}
        settings = home / ".claude/settings.json"
        settings.parent.mkdir(parents=True)
        settings.write_text(json.dumps({"hooks": {
            "PreToolUse": [{"matcher": "^Bash$", **local}, old["claude_PreToolUse"]],
            "Notification": [old["claude_Notification"]]}}))
        codex = home / ".codex/hooks.json"
        codex.parent.mkdir(parents=True)
        codex.write_text(json.dumps({"hooks": {"PreToolUse": [local],
                                               "SessionStart": [old["codex_session"]]}}))
        manifest = tomllib.loads((ROOT / "installer/manifest.toml").read_text())
        app = BootstrapApp(repo_root=ROOT, home=home, manifest=manifest, dry_run=False)
        for _ in range(2):  # the second sync changes nothing
            with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
                app.apply_install(components=["claude", "orchestration"], dependencies=[],
                                  skip_dependency_install=True, deps_only=False)
        notify = notify_hooks(home)
        claude_hooks = json.loads(settings.read_text())["hooks"]
        self.assertEqual([hook["command"] for group in claude_hooks["PreToolUse"] for hook in group["hooks"]],
                         ["local-hook", notify["PreToolUse"]["hooks"][0]["command"]])
        self.assertEqual([hook["command"] for group in claude_hooks["Notification"] for hook in group["hooks"]],
                         [notify["Notification"]["hooks"][0]["command"]])
        codex_hooks = json.loads(codex.read_text())["hooks"]
        self.assertEqual([hook["command"] for group in codex_hooks["PreToolUse"] for hook in group["hooks"]],
                         ["local-hook"])
        self.assertEqual([hook["command"] for group in codex_hooks["SessionStart"] for hook in group["hooks"]],
                         [lane_session_hooks(home)["SessionStart"]["hooks"][0]["command"]])
        for path in (settings, codex):
            self.assertNotIn("DOTFILES_LANE", path.read_text(), path)

