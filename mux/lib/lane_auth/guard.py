"""The Guard: one reading of shell text (Guard.check) and of a real argv at exec time, with the capability each
command needs. Its git push rules are in guard_git, its exec-time readings in guard_exec.
"""
from __future__ import annotations

import os
import shlex
import shutil

from .base import BACKGROUND, MAX_DEPTH, NoRealGit, Refusal, TOO_COMPLEX, Uncheckable
from .lexer import RESERVED, _lex, _plain
from .words import (
    APPEND, ASSIGNMENT, ASSIGNMENT_NAME, Arithmetic, DECLARATIONS, Expanded, NAME, PYTHONS, UNKNOWN_VALUE, readings,
    unresolved,
)
from .wrappers import (
    MACOS_SH_TARGET, SHELL_CANDIDATE_BUDGET, UV_OPTIONS, _shell_scripts, _skip, _skip_options, shell_kind, unwrap,
)
from .kubeconfig import read_kubeconfigs
from .forges import (
    api_repository, flag_values, gh_api_merge, gh_api_ref_write, gh_words, glab_api_graphql_merge, glab_api_merge,
    glab_api_ref_write, glab_words,
)
from .guard_git import GitRules
from .guard_exec import ExecReadings
from .scope import GH_TARGET_VARS, GLAB_TARGET_VARS, GrantScope
from .exec_env import real_program


class Guard(GitRules, ExecReadings, GrantScope):
    """One reading of shell text (check) or of a real argv at exec time (exec_git, exec_gh, exec_glab) for a
    lane holding `allowed`, narrowed by `scope` (the repository of each delegated grant on its records, "*" for any;
    None without one: lane_auth/scope.py); background_only: a coordinator's reading (only backgrounding `&`
    refuses)."""

    def __init__(self, cwd: str | None, environ: dict[str, str] | None = None,
                 allowed: set[str] | None = None, *, git_program: str | None = None,
                 background_only: bool = False, scope: tuple[str, ...] | None = None) -> None:
        # A coordinator's reading (no lane): only backgrounding `&` refuses, anywhere the guard can read it; no
        # capability is looked up (no git, gh or kubeconfig reads) and text it cannot read is skipped, not refused.
        self.background_only = background_only
        # The git the guard runs itself: the caller's (the git shim's real git), else resolved on first use outside
        # the lane's shims (real_program), never a shim; none there refuses (NoRealGit, fail closed).
        self._git_program = git_program
        self.gh_program: str | None = None  # the real gh, for its aliases (exec time only)
        self.glab_program: str | None = None  # the real glab, for its aliases (exec time only)
        self.environ = dict(os.environ if environ is None else environ)
        self.variables = dict(self.environ)
        self.cwd = cwd if cwd and os.path.isdir(cwd) else os.getcwd()
        # The directory word the guard could not resolve since self.cwd (None: self.cwd is where the command runs).
        self.unresolved: str | None = None
        self.remote = False  # the command runs on another machine (herdr-service --machine): no directory resolves
        self.moved = 0  # wrappers that run the command being read in another directory (--cwd, env -C, uv --directory)
        self.single = False  # the top-level line is one simple command (Guard.direnv)
        self.in_direnv = 0  # direnv exec readings being checked (Guard.direnv)
        self.allowed = set(allowed) if allowed else set()
        self.scope = scope
        self.budget = SHELL_CANDIDATE_BUDGET
        self.shells: dict[tuple[str, str, str | None], str | None] = {}
        self.repo_options: list[str] = []  # --git-dir/--work-tree of the git command being read
        self.git_env: dict[str, str] = {}  # its GIT_DIR/GIT_WORK_TREE prefix assignments

    @property
    def git_program(self) -> str:
        """The real git for the guard's own git calls (see __init__); raises NoRealGit when there is none."""
        if self._git_program is None:
            found = real_program("git", self.environ)
            if found is None:
                raise NoRealGit("no real git outside the lane's shims on PATH, so the guard cannot read the "
                                "repository")
            self._git_program = found
        return self._git_program

    @git_program.setter
    def git_program(self, value: str | None) -> None:
        self._git_program = value

    # ---------------------------------------------------------------- entry

    def check(self, text: str, depth: int = 0) -> Refusal | None:
        """The first refusal of the shell text; raises Uncheckable for text it cannot read with certainty."""
        commands, has_bg = _lex(text, depth)
        if has_bg:
            return Refusal(None, BACKGROUND)
        if depth == 0:
            self.single = len(commands) == 1
        for raw in commands:
            if not self.background_only:
                if refusal := self.check_simple(raw, depth):
                    return refusal
                continue
            try:  # a coordinator: one command the guard cannot read does not hide a later one's `&`
                refusal = self.check_simple(raw, depth)
            except Uncheckable:
                continue
            if refusal:
                return refusal
        return None

    def stops(self, refusal: Refusal | None) -> bool:
        """Whether a refusal ends the check: one the lane does not hold, or not where the command runs (its scope), or
        (background_only) a backgrounding `&`."""
        if refusal is None:
            return False
        if self.background_only:
            return refusal.capability is None and refusal.what == BACKGROUND
        return refusal.capability is None or refusal.capability not in self.allowed or bool(refusal.scope)

    def check_simple(self, raw: list[str], depth: int) -> Refusal | None:
        """One lexed simple command, in both readings of its unquoted expansions (Guard.check)."""
        words, split = self.readings(raw)
        # As bash leaves an unquoted expansion (split, or dropped when empty or unresolved), first, from the same
        # state: `X=""; direnv exec $X . gh pr merge 1` runs `direnv exec . gh pr merge 1`. Then as zsh leaves it
        # (whole) with what the guard cannot resolve kept as one word.
        after: tuple[str, str | None, dict[str, str]] | None = None
        if split != words:
            state = self.cwd, self.unresolved, dict(self.variables)
            try:
                refusal = self.simple(split, depth)
                after = self.cwd, self.unresolved, self.variables
            finally:
                self.cwd, self.unresolved, self.variables = state
            if self.stops(refusal):
                return refusal
        refusal = self.simple(words, depth)
        if after is not None:
            self.reconcile(*after)
        if self.stops(refusal):
            return refusal
        return None

    def readings(self, raw: list[str]) -> tuple[list[str], list[str]]:
        """The (kept, elided) words of one lexed simple command (readings); prefix assignments and the assignment
        arguments of a declaration (export X=$V) are never split."""
        kept: list[str] = []
        elided: list[str] = []
        prefix, declaring = True, False
        for word in raw:
            parts = getattr(word, "parts", None)
            named = ASSIGNMENT_NAME.match(parts[0][0] if parts and parts[0][1] == "raw" else "" if parts else word)
            assignment = bool(named) and (prefix or declaring)
            if prefix and not assignment and not (_plain(word) and word in RESERVED):
                prefix, declaring = False, word in DECLARATIONS
            one, two = readings(word, self.variables, assignment)
            kept += one
            elided += two
        return kept, elided

    def reconcile(self, cwd: str, lost: str | None, variables: dict[str, str]) -> None:
        """After both readings of a command: where they left a different directory or variable, the guard cannot
        tell which the shell has (`$X cd /repo`, `export E=$1`)."""
        if (cwd, lost) != (self.cwd, self.unresolved):
            self.unresolved = "a directory that depends on how the shell splits or drops an expansion"
        for key in set(variables) | set(self.variables):
            if variables.get(key) != self.variables.get(key):
                self.variables[key] = UNKNOWN_VALUE

    def simple(self, words: list[str], depth: int) -> Refusal | None:
        """One simple command: reserved words, prefix assignments, then the command."""
        env: dict[str, str] = {}
        index = 0
        while index < len(words):  # reserved words before the command: `{ cmd; }`, `if x; then cmd; fi`
            if words[index] in RESERVED:
                index += 1
            elif words[index] in ("function", "repeat") and index + 1 < len(words):
                index += 2  # `function NAME { cmd; }` (the body is checked), zsh `repeat N cmd`
            else:
                break
        if index < len(words) and isinstance(words[index], Arithmetic):
            if index + 1 < len(words):
                raise Uncheckable("words after an arithmetic command")
            # (( n * 2 )): no program; its substitutions are commands of their own. dash (sh on Linux) has no
            # arithmetic command and runs `((cmd))` as two subshells: a gated command there is refused too (best
            # effort: what that reading cannot read, `$n > 0`, is arithmetic for bash and zsh, so it is not refused).
            state = self.cwd, self.unresolved, dict(self.variables), self.single
            try:
                refusal = self.check(words[index][2:-2], depth + 1) if depth + 1 < MAX_DEPTH else None
            except Uncheckable:
                refusal = None
            finally:
                self.cwd, self.unresolved, self.variables, self.single = state
            return refusal if refusal and refusal.capability else None
        while index < len(words) and (match := ASSIGNMENT.match(words[index]) or APPEND.match(words[index])):
            name, value = match.group(1), match.group(2)
            if match.re is APPEND:
                value = env.get(name, self.variables.get(name, "")) + value
            env[name] = value
            index += 1
        if index == len(words):
            self.variables.update(env)  # FT=...; python3 $FT finish
            return None
        return self.run(words[index:], env, depth)

    def declare(self, args: list[str]) -> None:
        """export, declare, typeset, local, readonly: each NAME=VALUE (or NAME+=VALUE) sets the variable. An option
        other than -x, -g or -r (-n a reference, -l/-u a case change, -i arithmetic, -a an array) makes the
        values unknown."""
        opaque = False
        for arg in args:
            if arg[:1] in ("-", "+") and not ASSIGNMENT_NAME.match(arg):
                opaque = opaque or any(letter not in "xgr" for letter in arg[1:]) or len(arg) == 1
                continue
            if match := ASSIGNMENT.match(arg) or APPEND.match(arg):
                name, value = match.group(1), match.group(2)
                if match.re is APPEND:
                    value = self.variables.get(name, "") + value
                self.variables[name] = UNKNOWN_VALUE if opaque else value
            elif opaque and NAME.match(arg):
                self.variables[arg] = UNKNOWN_VALUE

    # ---------------------------------------------------------------- directories

    def home(self, word: str, env: dict[str, str] | None = None) -> str | None:
        """word with a leading ~ expanded; None when its HOME is ambiguous. The shell expands ~ with its own HOME
        (this line's variables), a wrapper given the literal word (mux-service --cwd '~/r') with the command's
        (its prefix assignments): when they differ the guard cannot tell which."""
        if word != "~" and not word.startswith("~/"):
            return os.path.expanduser(word) if word.startswith("~") else word  # ~user: the password database
        homes = {self.variables.get("HOME"), self.environ.get("HOME"), *([env["HOME"]] if env and "HOME" in env else [])}
        if len(homes) != 1 or None in homes:
            return None
        return homes.pop() + word[1:]

    def directory(self, base: str | None, word: str, env: dict[str, str] | None = None, file_ok: bool = False
                  ) -> str | None:
        """The existing directory (or, file_ok, file: a .git file) word names from base (None: a base the guard
        could not resolve); None when the guard cannot resolve it (an unresolved expansion or glob, an ambiguous ~,
        a relative word from an unknown base, any word on another machine) or it is no directory now (a later word
        may create it, a link may point elsewhere by then)."""
        if self.remote or unresolved(word):
            return None
        path = self.home(word, env)
        if path is None or (base is None and not os.path.isabs(path)):
            return None
        path = os.path.normpath(os.path.join(base or "/", path))
        return path if os.path.isdir(path) or (file_ok and os.path.isfile(path)) else None

    def chdir(self, word: str | None, env: dict[str, str] | None = None) -> None:
        """Move the check to the directory word names (cd, env -C, --cwd, uv --directory), or mark it unresolved.
        On another machine (herdr-service --machine) nothing resolves for the rest of the wrapped command."""
        if word is None or self.remote:
            self.unresolved = "a directory on another machine (--machine)"
            return
        path = self.directory(None if self.unresolved else self.cwd, word, env)
        if path is None:
            self.unresolved = word
        else:
            self.cwd, self.unresolved = path, None

    def run(self, words: list[str], env: dict[str, str], depth: int) -> Refusal | None:
        """Check one command past its wrappers, in the directory the wrappers run it in."""
        chdir: list[str | None] = []
        program = unwrap(words, env, chdir)
        if not program:
            return None
        outer = self.cwd, self.unresolved, self.remote
        if chdir:
            self.moved += 1
        for directory in chdir:  # the wrapped command runs there: check it there (one it cannot resolve: unknown)
            self.remote = self.remote or directory is None
            self.chdir(directory, env)
        try:
            return self.command(program, env, depth)
        finally:
            if chdir:
                self.cwd, self.unresolved, self.remote = outer
                self.moved -= 1

    def direnv(self, args: list[str], env: dict[str, str], depth: int) -> Refusal | None:
        """direnv 2.38 (`direnv help SHOW_PRIVATE`; global options are refused) runs a command of the caller's in two
        commands, and its .envrc through bash in others (a file, not read):

        - `direnv exec DIR COMMAND [ARGS]` (cmd_exec.go) takes no options: the word after `exec` is always the path.
          When that path is a directory direnv loads its .envrc and execs COMMAND; otherwise (os.Stat when it runs)
          it execs the path itself with the words after it as arguments. The guard checks both readings, each from
          the same directory and variables, and returns the first refusal the lane does not hold; each spends the
          check budget (nested direnv exec multiplies them). It skips the second reading only when the path is an
          existing directory now, named literally, and nothing can replace it before direnv stats it: the line is
          this one simple command, at the top level, not behind another direnv exec or a wrapper that changes
          directory (--cwd, env -C, sudo -D, uv --directory), in a directory the guard resolved, and the path does
          not start with ~ (`direnv exec ./helm helm template x ./chart`). Elsewhere a path named after a tool, shell or
          wrapper reads as that program: a trailing slash (./helm/) avoids it.
        - `direnv edit [PATH]` (cmd_edit.go) runs `$EDITOR PATH` as a bash command line: $EDITOR (this command's or
          the line's) is checked as one.
        - DIRENV_BASH replaces the bash both run: one the guard does not read as bash is refused."""
        variables = {**self.variables, **env}
        if bash := variables.get("DIRENV_BASH"):
            if unresolved(bash) or self.shell(bash, env) != "bash":
                raise Uncheckable(f"direnv with DIRENV_BASH={bash} (a bash the guard does not read)")
        if args[:1] == ["edit"]:
            editor = variables.get("EDITOR")
            if not editor:
                return None  # direnv picks an editor from PATH
            target = shlex.quote(args[1]) if len(args) > 1 else ".envrc"
            return self.command([bash or "bash", "-c", f"{editor} {target}"], env, depth)
        if args[:1] != ["exec"]:
            return None
        readings = (args[2:], args[1:])  # DIR COMMAND..., then FILE ARGS...
        if (len(args) > 1 and args[1] and not isinstance(args[1], Expanded) and not args[1].startswith("~")
                and depth == 0 and self.single and not self.in_direnv and not self.moved and not self.remote
                and self.unresolved is None and self.directory(self.cwd, args[1], env)):
            readings = (args[2:],)
        cwd, lost, variables = self.cwd, self.unresolved, dict(self.variables)
        refusals: list[Refusal] = []
        self.in_direnv += 1
        try:
            for program in readings:
                if not program:
                    continue
                self.budget -= 1
                if self.budget < 0:
                    return Refusal(None, TOO_COMPLEX)
                self.cwd, self.unresolved, self.variables = cwd, lost, dict(variables)
                if refusal := self.run(program, dict(env), depth):
                    if self.stops(refusal):
                        return refusal
                    refusals.append(refusal)
        finally:
            self.in_direnv -= 1
            self.cwd, self.unresolved, self.variables = cwd, lost, variables
        return refusals[0] if refusals else None

    def shell(self, program: str, env: dict[str, str]) -> str | None:
        """The shell family of a program: by its name and by the file it resolves to; the most cautious wins."""
        search = env.get("PATH", self.variables.get("PATH"))
        key = (program, self.cwd, search)
        if key not in self.shells:
            self.shells[key] = self._shell(program, search)
        return self.shells[key]

    def _shell(self, program: str, search: str | None) -> str | None:
        names = [os.path.basename(program)]
        try:
            if "/" in program:
                path: str | None = os.path.join(self.cwd, os.path.expanduser(program))
            else:
                path = shutil.which(program, path=search) if search else None
            if path:
                names.append(os.path.basename(os.path.realpath(path)))
            if names[0] == "sh" and os.path.islink(MACOS_SH_TARGET):
                names.append(os.path.basename(os.path.realpath(MACOS_SH_TARGET)))
        except (OSError, ValueError):
            pass
        kinds = [kind for kind in map(shell_kind, names) if kind]
        for cautious in ("other", "word"):
            if cautious in kinds:
                return cautious
        return kinds[0] if kinds else None

    def command(self, words: list[str], env: dict[str, str], depth: int) -> Refusal | None:
        name, args = os.path.basename(words[0]), words[1:]
        if name == "cd":  # a target the guard cannot resolve (missing now, `cd -`, $UNSET) leaves the directory unknown
            self.chdir(args[-1] if args else "~", env)
            return None
        if name in DECLARATIONS:
            self.declare(args)
            return None
        if name == "unset":
            functions = False
            for arg in args:
                if arg.startswith("-"):
                    functions = functions or "f" in arg
                elif not functions:
                    self.variables.pop(arg, None)
            return None
        if name in ("read", "mapfile", "readarray", "getopts", "vared", "printf"):
            # Variables these assign from input or a format: unknown values (printf only with -v NAME).
            targets = args if name != "printf" else [
                args[at + 1] if arg == "-v" and at + 1 < len(args) else arg[2:] for at, arg in enumerate(args)
                if arg.startswith("-v")]
            for target in targets:
                if NAME.match(target):
                    self.variables[target] = UNKNOWN_VALUE
            return None
        if kind := self.shell(words[0], env):
            if kind == "other":
                if args:
                    raise Uncheckable(f"a {name} command line (a shell the guard does not read)")
                return None
            if depth + 1 >= MAX_DEPTH:
                return Refusal(None, TOO_COMPLEX)
            cwd, lost, variables = self.cwd, self.unresolved, dict(self.variables)
            try:  # a child shell changes neither cwd nor variables here; each reading starts from here
                for script in _shell_scripts(kind, args):
                    self.budget -= 1 + len(script) // 1000
                    if self.budget < 0:
                        return Refusal(None, TOO_COMPLEX)
                    # with its own prefix assignments
                    self.cwd, self.unresolved, self.variables = cwd, lost, {**variables, **env}
                    if refusal := self.check(script, depth + 1):
                        return refusal
            finally:
                self.cwd, self.unresolved, self.variables = cwd, lost, variables
            return None
        if name == "eval":
            if depth + 1 >= MAX_DEPTH:
                return Refusal(None, TOO_COMPLEX)
            line = " ".join(args[1:] if args[:1] == ["--"] else args)  # bash and zsh: `eval -- CMD` runs CMD
            self.budget -= 1 + len(line) // 1000
            if self.budget < 0:
                return Refusal(None, TOO_COMPLEX)
            self.variables.update(env)
            return self.check(line, depth + 1)
        if name == "trap":  # trap's action is a command line: `trap 'cmd' EXIT`, `trap -- 'cmd' EXIT`
            action = args[1:2] if args[:1] == ["--"] else args[:1]
            if action and action[0] != "-" and not (action[0].startswith("-") and args[:1] != ["--"]):
                return self.command(["eval", action[0]], env, depth)
            return None
        if name == "uv":
            found: list[tuple[str, str | None]] = []
            index = _skip(args, 0, UV_OPTIONS, "uv", found)
            if index is None or args[index:index + 1] != ["run"]:
                return None
            index = _skip(args, index + 1, UV_OPTIONS, "uv run", found)
            if index is None or index >= len(args):
                return None
            directories = [value for option, value in found if option == "--directory" and value is not None]
            if not directories:
                return self.run(args[index:], env, depth)
            outer = self.cwd, self.unresolved  # uv --directory runs the command there
            self.moved += 1
            if len(directories) > 1:
                self.unresolved = "uv with more than one --directory"
            else:
                self.chdir(directories[0], env)
            try:
                return self.run(args[index:], env, depth)
            finally:
                self.cwd, self.unresolved = outer
                self.moved -= 1
        if name == "direnv":
            return self.direnv(args, env, depth)
        if self.background_only:  # a coordinator: no capability is checked
            return None
        if name == "gh":
            return self.gh(args, env)
        if name == "glab":
            return self.glab(args, env)
        if name == "forge-task":
            return self.forge(args)
        if PYTHONS.match(name):
            index = _skip_options(args, 0, {"-X", "-W", "-c", "-m"})
            if index < len(args) and os.path.basename(args[index]) == "forge_task.py":
                return self.forge(args[index + 1:])
            return None
        if name == "git":
            return self.git(args, env)
        if name in ("kubectl", "helm"):
            return self.kube(name, args, env)
        return None

    # ---------------------------------------------------------------- merge and forge-task

    def gh(self, args: list[str], env: dict[str, str] | None = None) -> Refusal | None:
        """The capability a gh argv needs, as this lane meets it where it runs (scoped)."""
        positionals = [word for _, word in gh_words(args) if word is not None]
        refusal: Refusal | None = None
        target = self.named_target(flag_values(args, "-R", "--repo"), env, GH_TARGET_VARS)
        if positionals[:1] == ["api"]:
            named = api_repository(args, positionals, gitlab=False)
            target = target if named is None else named if target is None or target == named else ""
            if gh_api_ref_write(args, positionals):
                return Refusal("push-force", "a ref deletion or update through gh api (never judged merged: "
                                             "push-force)")
        if positionals[:2] == ["pr", "merge"] or [word for word in args if not word.startswith("-")][:2] == ["pr", "merge"]:
            refusal = Refusal("merge", "gh pr merge")
        elif positionals[:1] == ["api"] and gh_api_merge(args, positionals):
            refusal = Refusal("merge", "a merge through gh api")
        return self.scoped(refusal, self.here(), target)

    def glab(self, args: list[str], env: dict[str, str] | None = None) -> Refusal | None:
        """The capability a glab argv needs, as this lane meets it where it runs (scoped)."""
        words = glab_words(args)
        head = args[:args.index("--")] if "--" in args else args
        if "-h" in head or "--help" in head:
            return None  # cobra prints the command's help and runs nothing
        refusal: Refusal | None = None
        target = self.named_target(flag_values(args, "-R", "--repo"), env, GLAB_TARGET_VARS)
        if words[:1] == ["api"]:
            named = api_repository(args, words, gitlab=True)
            target = target if named is None else named if target is None or target == named else ""
            if glab_api_ref_write(args):
                return Refusal("push-force", "a branch or tag deletion through glab api (never judged merged: "
                                             "push-force)")
        if words[:1] == ["mr"] and words[1:2] in (["merge"], ["accept"]):
            refusal = Refusal("merge", "glab mr merge")
        elif words[:1] == ["api"] and (glab_api_merge(args) or glab_api_graphql_merge(args)):
            refusal = Refusal("merge", "a merge through glab api")
        return self.scoped(refusal, self.here(), target)

    def forge(self, args: list[str]) -> Refusal | None:
        index = 0
        while index < len(args) and args[index].startswith("-"):
            index += 2 if args[index] in ("-R", "--repo") else 1
        step = args[index] if index < len(args) else None
        if step in ("ready", "finish"):
            rest = args[index + 1:]
            head = rest[:rest.index("--")] if "--" in rest else rest
            if "-h" in head or "--help" in head:
                return None  # argparse prints the subcommand's help and runs nothing
            values = flag_values(args[:index], "-R", "--repo")
            return self.scoped(Refusal(f"forge-{step}", f"forge-task {step}"), self.here(),
                               (values[0] if len(set(values)) == 1 else "") if values else None)
        return None

    # ---------------------------------------------------------------- kubectl and helm

    KUBECTL_LOCAL = {"config", "completion", "help", "kustomize", "plugin", "options"}
    HELM_LOCAL = {"version", "env", "repo", "search", "plugin", "completion", "create", "lint", "package",
                  "template", "show", "inspect", "pull", "fetch", "dependency", "dep", "help", "verify", "registry"}
    # Global valued flags (kubectl 1.3x `kubectl options`, helm 3 `helm --help`) and the common subcommand ones.
    KUBE_VALUED = {"-n", "--namespace", "--context", "--kube-context", "--cluster", "--kubeconfig", "--user",
                   "-s", "--server", "--token", "--as", "--as-group", "--as-uid", "--request-timeout",
                   "--cache-dir", "-v", "--v", "--kube-apiserver", "--kube-token", "--kube-as-user",
                   "--kube-as-group", "--kube-ca-file", "--kube-tls-server-name", "--burst-limit", "--qps",
                   "--repository-config", "--repository-cache", "--registry-config", "--content-cache",
                   "--certificate-authority", "--client-certificate", "--client-key", "--username", "--password",
                   "--tls-server-name", "--profile", "--profile-output", "--log-file", "--log-dir", "--vmodule",
                   "--log-backtrace-at", "--log-file-max-size", "--stderrthreshold", "--log-flush-frequency",
                   "--kuberc", "--color", "--colour", "-o", "--output", "-l", "--selector", "-f", "--filename",
                   "-c", "--container"}
    KUBE_BOOLEAN = {"--insecure-skip-tls-verify", "--match-server-version", "--disable-compression",
                    "--warnings-as-errors", "--kube-insecure-skip-tls-verify", "--debug", "--add-dir-header",
                    "--alsologtostderr", "--logtostderr", "--one-output", "--skip-headers", "--skip-log-headers",
                    "-A", "--all-namespaces", "-w", "--watch", "--client", "-i", "-t", "--stdin", "--tty",
                    "--dry-run", "--wait", "--atomic", "--install", "--force", "--all"}

    def kube(self, name: str, args: list[str], env: dict[str, str]) -> Refusal | None:
        """kubectl and helm against a production context or cluster. Options end at `--`; -h/--help counts only as
        a flag of its own (not the value of a flag the guard does not know); a flag the guard does not know
        before the subcommand may take it as its value, so the subcommand is then not trusted to be local."""
        flags: dict[str, str] = {}
        positionals: list[str] = []
        unknown_before = False  # an unknown flag without `=` came before the subcommand
        previous_unknown = False
        wants_help = False
        index = 0
        while index < len(args):
            word = args[index]
            if word == "--":
                break
            if word.startswith("--") and "=" in word:
                key, value = word.split("=", 1)
                flags[key] = value
                previous_unknown = False
            elif word in self.KUBE_VALUED:
                if index + 1 < len(args):
                    flags[word] = args[index + 1]
                index += 2
                previous_unknown = False
                continue
            elif word in ("-h", "--help"):
                wants_help = wants_help or not previous_unknown
                previous_unknown = False
            elif word.startswith("-") and len(word) > 1:
                previous_unknown = word not in self.KUBE_BOOLEAN
                unknown_before = unknown_before or (previous_unknown and not positionals)
            else:
                positionals.append(word)
                previous_unknown = False
            index += 1
        if wants_help:
            return None
        first = positionals[0] if positionals else None
        local = self.KUBECTL_LOCAL if name == "kubectl" else self.HELM_LOCAL
        if first is None or (first in local and not unknown_before):
            return None
        if name == "kubectl" and first == "version" and "--client" in args and not unknown_before:
            return None
        variables = {**self.variables, **env}
        context = flags.get("--context" if name == "kubectl" else "--kube-context")
        if context is None and name == "helm":
            context = variables.get("HELM_KUBECONTEXT") or None
        paths = [flags["--kubeconfig"]] if "--kubeconfig" in flags else [
            item for item in (variables.get("KUBECONFIG") or "").split(os.pathsep) if item] or [
            os.path.join(variables.get("HOME") or os.path.expanduser("~"), ".kube/config")]
        current, clusters = read_kubeconfigs([os.path.expanduser(path) for path in paths])
        context = context or current
        cluster = flags.get("--cluster") or (clusters.get(context) if context else None)
        for label, value in (("context", context), ("cluster", cluster)):
            if value and "prod" in value.lower():
                return Refusal("kube-production", f"{name} against the production {label} {value}")
        return None
