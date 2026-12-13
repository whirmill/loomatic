"""Guard's exec-time readings (ExecReadings): the real argv of git, gh and glab the lane's shims run, their
aliases expanded and the command lines they hand to a shell, and what would push past the lane's pre-push check.
"""
from __future__ import annotations

import os
import re
import shlex
import subprocess
import sys
from collections.abc import Iterator

from .base import GIT_TIMEOUT, MAX_DEPTH, Refusal, TOO_COMPLEX, Uncheckable
from .git_args import (
    EXT_PROTOCOL_CONFIG, GIT_CONFIG_COUNT_MAX, GIT_EXEC_CONFIG, GIT_EXEC_ENV, LANE_HOOK, git_exec_scripts,
    parse_config_parameters, shell_alias,
)
from .forges import GH_COMMANDS, GLAB_COMMANDS, gh_words, parse_gh_aliases, parse_glab_aliases
from .lanes import lane_python
from .exec_env import GUARD_FILE, GUARD_FLAGS


def same_executable(path: str, executable: str) -> bool:
    """Whether `path` is the file `executable` is (os.path.samefile, links followed); False when either is
    missing, relative or unreadable."""
    if not (path and executable and os.path.isabs(path)):
        return False
    try:
        return os.path.samefile(path, executable)
    except (OSError, ValueError):
        return False


class ExecReadings:
    """Guard's exec-time readings (a mixin of Guard, whose __init__ sets the state they read)."""

    # ---------------------------------------------------------------- exec time

    def exec_git(self, args: list[str], depth: int = 0) -> Refusal | None:
        """The real argv of a git the lane's shim runs: the push rules above, then what would push past the
        lane's pre-push check (a disabled or replaced hook), then a git alias expanded as git expands it, and
        the commands `rebase --exec`, `submodule foreach` and `bisect run` hand to a shell (whose own git runs
        past PATH). What it cannot read it refuses."""
        if refusal := self.git(args, {}):
            return refusal
        cwd, _, index, _, _ = self.git_globals(args)
        if index >= len(args) or cwd is None or not os.path.isdir(cwd):
            return None
        options, subcommand, rest = args[:index], args[index], args[index + 1:]
        for where, script in self.git_exec_settings(options):
            if refusal := self.check_script(script, depth, where):
                return refusal
        if subcommand == "push":
            return self.hook_bypass(options)
        if subcommand in ("rebase", "difftool", "submodule", "bisect"):
            for script in git_exec_scripts(subcommand, rest):
                if refusal := self.check_script(script, depth, f"a git {subcommand} command"):
                    return refusal
            return None
        alias = self.git_output(options, "config", "--get", f"alias.{subcommand}")
        if alias is None or subcommand in (self.git_output(options, "--list-cmds=builtins") or "").split():
            return None  # no alias, or a builtin, which an alias never shadows
        if depth + 1 >= MAX_DEPTH:
            return Refusal(None, TOO_COMPLEX)
        if alias.startswith("!"):  # a shell alias: its own git runs past PATH (git-core first), the hook still sees a push
            return self.check_script(shell_alias(alias[1:], rest), depth, "a git shell alias")
        try:
            words = shlex.split(alias)
        except ValueError:
            return Refusal(None, f"the git alias {subcommand} (unbalanced quotes)")
        return self.exec_git([*options, *words, *rest], depth + 1)

    def git_exec_settings(self, options: list[str]) -> Iterator[tuple[str, str]]:
        """(where, command line) for each command git may run that this command line or its environment sets: a
        command-running key (GIT_EXEC_CONFIG) set by -c, --config-env, GIT_CONFIG_PARAMETERS or GIT_CONFIG_COUNT,
        and the GIT_EXEC_ENV variables. Settings it cannot read raise Uncheckable."""
        settings: list[tuple[str, str | None]] = []
        index = 0
        while index < len(options):
            word = options[index]
            name, has_value, value = word.partition("=")
            if word in ("-c", "--config-env") and index + 1 < len(options):
                index += 1
                key, has_setting, setting = options[index].partition("=")
                if word == "--config-env":
                    setting = self.environ.get(setting, "")
                settings.append((key, setting if has_setting else None))
            elif name == "--config-env" and has_value:
                key, _, variable = value.partition("=")
                settings.append((key, self.environ.get(variable, "")))
            index += 1
        settings += parse_config_parameters(self.environ.get("GIT_CONFIG_PARAMETERS") or "")
        count = self.environ.get("GIT_CONFIG_COUNT") or ""
        if count:
            if not (count.isascii() and count.isdigit()) or int(count) > GIT_CONFIG_COUNT_MAX:
                raise Uncheckable(f"GIT_CONFIG_COUNT={count}")
            settings += [(self.environ.get(f"GIT_CONFIG_KEY_{number}") or "",
                          self.environ.get(f"GIT_CONFIG_VALUE_{number}")) for number in range(int(count))]
        hook_commands: set[str] | None = None
        for key, setting in settings:
            lowered = key.lower()
            if lowered in EXT_PROTOCOL_CONFIG and (setting or "").lower() != "never":
                raise Uncheckable(f"the git setting {key}={setting} (the ext:: transport runs a command line)")
            if not setting or not GIT_EXEC_CONFIG.fullmatch(lowered):
                continue
            section, _, rest = key.partition(".")
            name, _, variable = rest.rpartition(".")
            if section.lower() == "hook" and name == LANE_HOOK:  # the lane's own pair, key and value, is exempt
                if hook_commands is None:
                    hook_commands = self.lane_hook_commands()
                if (variable.lower(), setting) == ("event", "pre-push") or (
                        variable.lower() == "command" and setting in hook_commands):
                    continue
            yield f"the git setting {key}", setting[1:] if setting.startswith("!") else setting
        if "ext" in (self.environ.get("GIT_ALLOW_PROTOCOL") or "").lower().split(":"):
            raise Uncheckable("GIT_ALLOW_PROTOCOL with ext (the ext:: transport runs a command line)")
        for variable in GIT_EXEC_ENV:
            if self.environ.get(variable):
                yield f"the command in {variable}", self.environ[variable]

    def check_script(self, script: str, depth: int, what: str) -> Refusal | None:
        """A command line an alias or a git command runs: the text guard's refusal, and what it cannot read is
        refused (fail closed)."""
        try:
            refusal = self.check(script, depth + 1)
        except Uncheckable as error:
            return Refusal(None, f"{what} ({error.what})")
        return refusal

    def git_output(self, options: list[str], *args: str) -> str | None:
        """stdout of the real git with the caller's own options (-C, -c, ...), in the caller's directory."""
        try:
            result = subprocess.run([self.git_program, *options, *args], capture_output=True, text=True,
                                    timeout=GIT_TIMEOUT, check=False, env=self.environ, cwd=self.cwd)
        except (OSError, subprocess.SubprocessError):
            return None
        return result.stdout.strip() if result.returncode == 0 else None

    def lane_hook_commands(self) -> set[str]:
        """The command lane_exec_env gives the lane's hook, run by this very guard's interpreter: sys.executable,
        or the lane's Python variable (LOOMATIC_LANE_PYTHON) naming that same executable file (a link to it). Never
        what the variable merely says: a hook on another interpreter (`LOOMATIC_LANE_PYTHON=/usr/bin/true`) would
        pass as the guard while running anything (security review of PR #160, B1)."""
        guard = shlex.quote(str(GUARD_FILE))
        pythons = {sys.executable, *(python for python in lane_python(self.environ)
                                     if same_executable(python, sys.executable))}
        return {f"{shlex.quote(python)} {' '.join(GUARD_FLAGS)} {guard} pre-push" for python in pythons}

    def hook_bypass(self, options: list[str]) -> Refusal | None:
        """A push from a lane that lacks a push capability must run the lane's pre-push check: git's own list
        of the pre-push hooks it would run (`git hook list`, with this command's options, environment and
        configuration) names it (LANE_HOOK), enabled, with exactly the command lane_exec_env gave it. A lane started
        before the rename carries only its former hook, which never counts: its pushes that need the check are
        refused (fail closed) until it is started again.
        Only a git that has no `git hook list` skips this; any other error, or a timeout, refuses."""
        if self.unchecked_push("") is None:
            return None
        missing = self.unchecked_push("a git push that would not run the lane's pre-push check (its hook "
                                      f"{LANE_HOOK} is disabled, replaced or missing)")
        try:
            listed = subprocess.run([self.git_program, *options, "hook", "list", "pre-push"], capture_output=True,
                                    text=True, timeout=GIT_TIMEOUT, check=False, cwd=self.cwd,
                                    env={**self.environ, "LC_ALL": "C", "LANGUAGE": ""})  # git's English text
        except (OSError, subprocess.SubprocessError):
            return missing
        if listed.returncode != 0 and "no hooks found" not in listed.stderr:
            older = ("is not a git command" in listed.stderr or "unknown subcommand" in listed.stderr
                     or (listed.returncode == 129 and "usage: git hook" in listed.stderr))
            return None if older else missing  # a git without `git hook list`: the command-line rules hold
        hooks = listed.stdout.splitlines()
        commands = self.lane_hook_commands()
        if LANE_HOOK in hooks and self.git_output(options, "config", "--get", f"hook.{LANE_HOOK}.command") in commands:
            return None  # listed and running exactly the guard
        return missing

    def exec_gh(self, args: list[str], depth: int = 0) -> Refusal | None:
        """The real argv of a gh the lane's shim runs, a gh alias expanded as gh expands it (after gh's own
        flags, one word or two: `gh -R o/r mm`, `gh pr m`). What it cannot read it refuses."""
        refusal = self.gh(args)
        if refusal and (refusal.capability not in self.allowed or refusal.scope):
            return refusal
        positions = [index for index, word in gh_words(args) if word is not None]
        aliases = self.gh_aliases() if positions else {}
        for count in (2, 1):
            words = [args[index] for index in positions[:count]]
            if len(words) < count or (count == 1 and words[0] in GH_COMMANDS):
                continue
            expansion = aliases.get(" ".join(words))
            if expansion is not None:
                break
        else:
            return None
        if depth + 1 >= MAX_DEPTH:
            return Refusal(None, TOO_COMPLEX)
        used_positions = set(positions[:count])
        rest = [word for index, word in enumerate(args) if index not in used_positions]
        if expansion.startswith("!"):  # gh runs it with sh -c, the arguments after it
            return self.check_script(shell_alias(expansion[1:], rest), depth, "a gh shell alias")
        try:
            words = shlex.split(expansion)
        except ValueError:
            return Refusal(None, "a gh alias (unbalanced quotes)")
        used = set()
        for position, word in enumerate(words):  # $1, $2, ... take the arguments; the others follow
            for number in map(int, re.findall(r"\$(\d+)", word)):
                if 0 < number <= len(rest):
                    used.add(number - 1)
                    words[position] = words[position].replace(f"${number}", rest[number - 1])
        return self.exec_gh([*words, *(word for index, word in enumerate(rest) if index not in used)], depth + 1)

    def exec_glab(self, args: list[str], depth: int = 0) -> Refusal | None:
        """The real argv of a glab the lane's shim runs, a glab alias (its first word, when that is no glab
        command, whatever it starts with: `glab alias set -- -x 'mr merge'` makes `glab -x` one) expanded as glab
        expands it. What it cannot read it refuses."""
        refusal = self.glab(args)
        if refusal and (refusal.capability not in self.allowed or refusal.scope):
            return refusal
        if not args or args[0] in GLAB_COMMANDS:
            return None  # glab expands an alias of any other first word, a dash-prefixed one included (-x, --help)
        expansion = self.glab_aliases().get(args[0])
        if expansion is None:
            return None
        if depth + 1 >= MAX_DEPTH:
            return Refusal(None, TOO_COMPLEX)
        rest = args[1:]
        if expansion.startswith("!"):  # glab runs it with sh -c, the arguments after it
            return self.check_script(shell_alias(expansion[1:], rest), depth, "a glab shell alias")
        try:
            words = shlex.split(expansion)
        except ValueError:
            return Refusal(None, "a glab alias (unbalanced quotes)")
        used = set()
        for position, word in enumerate(words):  # $1, $2, ... take the arguments; the others follow
            for number in map(int, re.findall(r"\$(\d+)", word)):
                if 0 < number <= len(rest):
                    used.add(number - 1)
                    words[position] = words[position].replace(f"${number}", rest[number - 1])
        return self.exec_glab([*words, *(word for index, word in enumerate(rest) if index not in used)], depth + 1)

    def glab_aliases(self) -> dict[str, str]:
        """glab's own aliases (`glab alias list`, run with the real glab); output it cannot read raises
        Uncheckable."""
        if not self.glab_program:
            return {}
        try:
            result = subprocess.run([self.glab_program, "alias", "list"], capture_output=True, text=True,
                                    timeout=GIT_TIMEOUT, check=False, env=self.environ, cwd=self.cwd)
        except (OSError, subprocess.SubprocessError):
            raise Uncheckable("glab's aliases (glab alias list did not answer)") from None
        if result.returncode != 0:
            raise Uncheckable(f"glab's aliases (glab alias list exited {result.returncode})")
        return parse_glab_aliases(result.stdout)

    def gh_aliases(self) -> dict[str, str]:
        """gh's own aliases (`gh alias list`, run with the real gh); output it cannot read raises Uncheckable."""
        if not self.gh_program:
            return {}
        try:
            result = subprocess.run([self.gh_program, "alias", "list"], capture_output=True, text=True,
                                    timeout=GIT_TIMEOUT, check=False, env=self.environ, cwd=self.cwd)
        except (OSError, subprocess.SubprocessError):
            raise Uncheckable("gh's aliases (gh alias list did not answer)") from None
        if result.returncode != 0:  # none listed is exit 0 with no output: anything else is an error
            raise Uncheckable(f"gh's aliases (gh alias list exited {result.returncode})")
        return parse_gh_aliases(result.stdout)
