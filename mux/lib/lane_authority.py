#!/usr/bin/env python3
"""Lane authority guard: refuse lane commands that need a capability the brief did not grant.

lane start sets LOOMATIC_LANE=<name> and LOOMATIC_LANE_ALLOW=<cap,...> in a
delegated lane's pane (a lane started before the rename to Loomatic, which only its former
DOTFILES_LANE* variables mark, counts as a lane whose name is gone: no capability). Inside a lane
a shell command is refused unless the lane holds the capability it needs: the `allow` list of the lane's record on
this machine (a start record <lane>.lane or a mirror <lane>.mirror, in
${XDG_STATE_HOME:-~/.local/state}/lane; the ones whose pane_id is HERDR_PANE_ID or
REX_BLOCK, else the lane's own by name), as lane start wrote it or `lane allow
<lane> +CAP|-CAP` changed it; LOOMATIC_LANE_ALLOW only without such a record:

  merge            gh pr merge, glab mr merge, gh api PUT .../pulls/N/merge, a GraphQL merge
                   through gh api or glab api, and git push to the owning remote's
                   default branch (<owning>/HEAD, else forge.toml `default_branch`,
                   else main; forge.toml as origin's default branch holds it)
  forge-ready      forge-task ready (forge_task.py ready)
  forge-finish     forge-task finish (forge_task.py finish)
  push-mirror      git push to a remote other than the owning one (.agents/forge.toml
                   `remote`, else origin)
  push-force       a force push or a remote branch deletion, to any remote, the lane's own
                   branch included: git push --force/-f, --force-with-lease, --force-if-includes,
                   --mirror, --prune, --delete/-d, a +refspec or a :ref deletion
  kube-production  kubectl or helm against a context or cluster whose name contains
                   "prod" (--context, --kube-context, --cluster, --kubeconfig,
                   KUBECONFIG, HELM_KUBECONTEXT or the kubeconfig's current-context)

Backgrounding `&`: in every session, a lane or a coordinator (no lane name set), a shell
command that uses the backgrounding `&`
operator — at the top level (`cmd &`, `cmd & other`, `(cmd &)`, `{ cmd & }`,
`nohup cmd &`) or nested (`sh -c 'cmd &'`, `bash -lc "sleep 1 &"`, `eval`, `$(cmd &)`,
backticks, process substitutions) — is unconditionally refused with per-harness guidance
pointing to `mux-job` (long one-shot jobs), `mux-service` (persistent services) and the
harness's own wait mechanism. The lexer distinguishes backgrounding `&` from `&&`, `|&`,
`&>`, `&>>`, `>&N`, `<&N`, `>&-`, `<&-`, `;&`, `;;&`, quotes, escapes, comments,
heredoc bodies, `${...}` parameter expansions, `$'...'` ANSI-C strings and
`$((...))`/`((...))` arithmetic.

A push that would skip the lane's pre-push check (git push --no-verify or an abbreviation of it,
-c hook.*/include.*/includeIf.* or --config-env of one on a push, GIT_CONFIG_PARAMETERS/COUNT/
KEY_n/VALUE_n/GLOBAL/SYSTEM before a push, git send-pack or http-push) needs every push capability
(push-mirror, merge, push-force) and is refused naming the first one the lane lacks. git push's long
options are read as git reads them (any unique prefix, a positional repository over --repo); one it
does not know is unreadable. A push with -c remote.*.url/pushurl or url.*.insteadOf/pushInsteadOf
needs push-mirror.

Outside a lane (a coordinator) only the backgrounding `&` rule applies (coordinator_reason, Guard
background_only): no capability is checked, and text the guard cannot read, or an error while reading
it, is allowed, not refused. This is friction against mistakes, not a security
boundary: the parse is a best effort over shell text, and anything that hides the
command (a script file, an alias, another interpreter) passes the text reading.

Exec time: the same rules, from this module, also run where the commands execute.
Inside a lane the git, gh, glab, kubectl and helm shims (mux_lane/shims, first on PATH: lane_exec_env,
`lane-env`, and the managed zsh startup) run `exec`, which checks the real argv (git, gh and glab
aliases expanded, the command lines of rebase --exec, difftool --extcmd (read with their own option
tables), submodule foreach, bisect run and of command-running git settings, config-based hooks and
variables read, the ext:: transport refused)
and execs the real program; and git runs `pre-push`, the lane's config-based pre-push hook
(GIT_CONFIG_COUNT/KEY_n/VALUE_n), on git's own remote, resolved URL and ref updates (another
remote or URL, the owning default branch, a deletion or an update that is no fast-forward).
Both run the guard isolated (GUARD_FLAGS: python -I -B, so no PYTHONPATH or PYTHONUSERBASE sitecustomize runs
first), and only where a lane put them, so they always check, with the lane's own record as the only
authority (exec_lane: a record whose pane's root process is an ancestor of the caller, as the
multiplexer the record names reports it; none bound, no capability): removing LOOMATIC_LANE,
rewriting LOOMATIC_LANE_ALLOW, hiding the state directory or naming a sibling lane's pane changes nothing.
What they cannot read they refuse. The text guard stays the fast first filter. Its known gaps
and their cover:
  eval -- 'gh pr merge 1', builtin eval --                    read by the text guard
  safe-run --trust-home bash -c 'gh pr merge 1' -- foo         read by the text guard (safe-run's options end
                                                              at its first other word)
  time ! / time { } / time -p { } / time while / time repeat  covered at exec time by the gh shim
  coproc foo { gh pr merge 1; }                               covered at exec time by the gh shim
  double-quote desyncs ("${x:-"'"} $(...)", nested escaped backticks)
                                                              covered at exec time by the gh shim
  $(case x in x) ...) (the substitution ends at the pattern)  refused (a case left open)
  unquoted heredoc bodies ($(...) and backticks expanded)    covered at exec time by the gh shim
  outer $VAR of a nested -c script (bash -c 'X=$PATH gh ...')  read by the text guard (single quotes expand nothing)
  emulate sh -c CMD, X=pu; git ${X}sh, xargs, find -exec      covered at exec time by the shims
  git aliases, shell aliases, an absolute-path git push       covered at exec time by the pre-push hook
                                                              (not with --no-verify: docs/orchestration-authority.md)
  an absolute-path gh, kubectl or helm, a replaced PATH      not covered at exec time (the text guard
                                                              reads a literal one; credentials remain)
  uv --directory, sudo -D/--chdir                             read by the text guard (the command runs there);
                                                              uv covered at exec time by the shims, sudo not
  sudo's secure_path, env -P ALTPATH                          not covered at exec time (another PATH)
  mux-service/herdr-service start|run ... -- CMD              read by the text guard (its argparse grammar; a
                                                              push in a --cwd it cannot resolve, or on --machine,
                                                              where no cd, git -C, env -C, --git-dir or GIT_DIR
                                                              resolves, needs push-mirror and merge); covered at
                                                              exec time: a start from a lane records it and the
                                                              runner gives CMD the lane's shims and pre-push hook
                                                              (service_env; --machine, abbreviated or not,
                                                              forwards the lane's name, or the start is refused),
                                                              LOOMATIC_LANE never empty ("(unnamed)") and no
                                                              capability there (LOOMATIC_LANE_ALLOW empty, none
                                                              of the caller's trusted; lane allow and forge-task
                                                              ready/finish refuse: LOOMATIC_LANE_SERVICE)
  git --git-dir/--work-tree, GIT_DIR/GIT_WORK_TREE            read by the text guard: one that is no existing
                                                              directory (a .git file for the git dir) where git
                                                              runs leaves the push unresolved (push-mirror and
                                                              merge); also when the line exports or unsets them
  mux-service/herdr-service restart NAME                      not read: reruns the command its start recorded,
                                                              with the recorded lane's guard (or the caller's)
  direnv exec DIR CMD, direnv exec FILE ARGS                  read by the text guard (both readings, or only the
                                                              first for an existing literal directory not under
                                                              ~ when the line is that one command and no wrapper
                                                              changes directory: Guard.direnv); covered at
                                                              exec time: the direnv shim runs CMD through
                                                              direnv-child, which puts the shims and the hook
                                                              back first after the .envrc (enabled=true last, a
                                                              count read as git reads it, GIT_CONFIG_PARAMETERS
                                                              ended with it too) and drops exported bash
                                                              functions named like a shim; the .envrc and
                                                              direnv.toml are files, not read
  direnv edit (EDITOR), DIRENV_BASH                           read by the text guard ($EDITOR as a bash command
                                                              line; a DIRENV_BASH that is not a bash is refused)
  direnv exec ./helm helm template x ./chart in a longer line  false refusal (the FILE reading is helm): write
                                                              the directory as ./helm/
  quoting and expansions                                      read with each part's quote state: quoted text
                                                              is one word; an unquoted expansion is read as zsh
                                                              leaves it (whole) and as bash does (split, dropped
                                                              when empty; a word made only of expansions it
                                                              cannot resolve, $1, ${X:-}, "$@", $(...), dropped);
                                                              as a program word an unresolved one, an empty
                                                              word or a glob is refused; $'...' is decoded (a
                                                              NUL is refused); single quotes expand nothing
  export, declare, typeset, local, readonly, unset            read by the text guard (NAME=VALUE, NAME+=VALUE);
                                                              a value it cannot know (read, printf -v, mapfile,
                                                              getopts, declare -n/-l/-u/-i/-a, two readings that
                                                              disagree) is an unresolved expansion
  case ... in PATTERN) ...;; esac, (( arithmetic ))           read by the text guard (patterns are no commands;
                                                              an operator among them or an extglob is refused;
                                                              dash runs ((cmd)) as subshells: a gated command
                                                              there is refused, an unreadable body is not)
  $(...) in an argument (git $(echo push) backup)             not read (its output is unknown); covered at exec
                                                              time by the shims where the command runs with them
  an unquoted $(...) as an option value (--cwd $(pwd))        false refusal where its grammar needs the value
                                                              (bash may drop it): quote it, "$(pwd)"
Not read by the text guard, covered at exec time by the shims and the pre-push hook wherever the lane's commands
run (the lane, its service windows, direnv exec children; issue #56):
  cd scope: a cd in a subshell, $(...), a pipeline, a function body or a branch that may not run
  ((cd /tmp); ..., X=$(cd /tmp), false && cd /tmp, f() { cd /tmp; }) moves the directory the guard reads as if it
  ran; pushd and popd are not read; CDPATH is not applied to a relative cd; zsh's two-word `cd old new`
  an unresolved unquoted expansion that splits into several words (unknown $1 or $(...) holding `mr merge`),
  ${X:-word} whose word is not literal, and the other parameter operators (${X/a/b}, ${X#p}, ${X:0:2}, ${X^^}:
  X=mxr; glab ${X/x/} merge 1); arrays, namerefs and variables a sourced file sets
  an unreadable ((...)) body for dash (two subshells); extglob case patterns (refused)
The false refusals of the same desyncs (echo "${MSG:-"don't merge"}") stay.

Two-tier prefilter (keywords and the backgrounding `&`): the Claude Code, Codex,
Antigravity (`scripts/harness_config.py`) and Pi (`lane-authority.ts`) hooks apply a
two-tier prefilter before spawning `python3` for this guard:
  1. Inside a lane only, a literal keyword fast path
     (`*push*|*send-pack*|*merge*|*accept*|*forge*task*|*kubectl*|*helm*`, plus JSON-escaped
     `*\\\\u0026*` in the Claude Code and Codex hooks) spawns `python3` directly.
  2. In a lane and a coordinator alike, when the payload contains `&` (`*\\&*`, or `\\u0026` in
     Antigravity's Go `encoding/json` payloads, decoded with `sed` along with `\\u003c`/`\\u003e`
     first), a fast regex prefilter (`(^|[^&><|;])&([^&>]|$)`, via `grep -qE` in sh hooks or JS
     RegExp in Pi) filters out harmless `&&`, `2>&1`, `>&`, `<&`, `&>`, `&>>`, `|&` and `;&`
     without spawning `python3`, invoking this script only on backgrounding `&` candidates (such
     as `cmd &` or quoted `&` URLs, which the lexer then allows).
A coordinator thus spawns `python3` only for a backgrounding `&` candidate.
Every capability above must stay covered by those patterns. Accepted gap: shell syntax
that splits, quotes, escapes or indirects a keyword or operator (for example
`X=pu; git ${X}sh`, `git "pu""sh"`, `git pu\\sh`, or `eval "$(printf '\\x26')"`) does not
match the literal prefilter and passes without invoking this script; this is accepted
under the friction-not-a-security-boundary design.

Hook adapters (argument 1): `claude` and `codex` read a PreToolUse payload
({tool_input: {command}, cwd}) and print a deny decision; `agy` reads an Antigravity
PreToolUse payload and always prints a decision, `deny` or `ask` (since agy 1.5.25 a user hook that exits
non-zero, times out or answers no valid decision fails open, and `ask` defers to its own permissions); `pi` reads
{command, cwd} and prints exactly {block, reason}. With `--framed` as argument 2 (the hook commands) an adapter
ends that one line with GUARD_DECIDED (an allow of Claude Code or Codex is the token alone), so a hook refuses a
guard that exited 0 without deciding; `check` takes the command as the remaining arguments, prints
the refusal and exits 1 (for tests and manual use). Fail closed: inside a lane, a
command the guard cannot read with certainty (unbalanced quotes, nesting past its depth or
budget, a wrapper option or shell it does not know), an error while reading it, a hook payload that is
not JSON or names no command, or a check that does not finish within GUARD_DEADLINE_S (12 s, below the
hooks' 15 s timeout) is refused, never allowed; outside a lane it refuses only a backgrounding `&` it
reads, and a payload that names no command is allowed. The hook commands and Pi's bridge fail closed inside a lane too when
this guard is not installed, its recorded interpreter is unusable, or it crashes, exits non-zero or
answers anything but its framed decision (a deny parsed and printed again by the recorded interpreter) or, for Pi,
exactly {block, reason} (scripts/harness_config.py lane_guard_command, lane-authority.ts);
each answers neutrally in a coordinator. Hooks and extensions never exit 69. They run the guard isolated (python -I:
no inherited PYTHONPATH, PYTHONPYCACHEPREFIX or user site), and the guard reads its package's sources and pyc files
only when they are regular files (_RegularFileLoader: a planted FIFO is refused, never waited on), never through a
symbolic link or from a cache directory elsewhere: an entry point run without -I clears sys.pycache_prefix first.

Layout: this file is the guard's entry point (the hooks, the shims and the lane's pre-push hook run it) and its
Python API: it loads the lane_auth package beside it by path (an isolated python -I puts no script directory on
sys.path) and re-exports every name of it; lane_auth/__init__.py lists its modules. The mux component installs both
in ~/.local/lib/mux.
"""
from __future__ import annotations

import importlib
import importlib.machinery
import importlib.util
import os
import stat
import sys
from pathlib import Path


class _RegularFileLoader(importlib.machinery.SourceFileLoader):
    """The lane_auth package's loader: it reads a source or a pyc only when it is a regular file. A FIFO, device or
    directory planted at either (lane_auth/x.py, lane_auth/__pycache__/x.<tag>.pyc) would block open() or fail later;
    it is opened without blocking and refused (OSError) before any read: a refused pyc is skipped for its source, as
    the import system skips an unreadable one, and a refused source fails the load, which the hooks refuse (issue
    #118). Read through the descriptor it checked, so the file cannot be swapped in between. Only the source itself
    and a pyc of it in __pycache__ beside it are read, none of them through a symbolic link
    (O_NOFOLLOW, path_stats by lstat): a pyc elsewhere (a cache prefix) is refused for the source, a linked source
    fails the load (issue #130)."""

    def path_stats(self, path: str) -> dict[str, float]:
        # The source's own entry, never a link's target: a linked source fails its stat, so no pyc is checked
        # against it and its read below fails the load.
        status = os.lstat(path)
        if not stat.S_ISREG(status.st_mode):
            raise OSError(f"the lane authority guard reads regular files only, not {path}")
        return {"mtime": status.st_mtime, "size": status.st_size}

    def get_data(self, path: str) -> bytes:
        folder, name = os.path.split(self.path)
        parent, cached = os.path.split(path)
        if path == self.path:
            steps = [name]
        elif (os.path.split(parent) == (folder, "__pycache__") and cached.startswith(name.rpartition(".")[0] + ".")
              and cached.endswith(".pyc")):
            steps = ["__pycache__", cached]
        else:  # a pyc elsewhere (a cache prefix) or any other file: never read
            raise OSError(f"the lane authority guard reads its own tree only, not {path}")
        cloexec = getattr(os, "O_CLOEXEC", 0)
        directory = os.open(folder, os.O_RDONLY | os.O_NOFOLLOW | getattr(os, "O_DIRECTORY", 0) | cloexec)
        try:
            for step in steps[:-1]:
                inner = os.open(step, os.O_RDONLY | os.O_NOFOLLOW | getattr(os, "O_DIRECTORY", 0) | cloexec,
                                dir_fd=directory)
                os.close(directory)
                directory = inner
            descriptor = os.open(steps[-1], os.O_RDONLY | os.O_NONBLOCK | os.O_NOFOLLOW | cloexec, dir_fd=directory)
        finally:
            os.close(directory)
        try:
            if not stat.S_ISREG(os.fstat(descriptor).st_mode):
                raise OSError(f"the lane authority guard reads regular files only, not {path}")
            chunks = []
            while chunk := os.read(descriptor, 1 << 20):
                chunks.append(chunk)
            return b"".join(chunks)
        finally:
            os.close(descriptor)


def _load_package(name: str = "lane_auth") -> dict[str, object]:
    """The lane_auth package beside this file (resolved: a linked lane_authority.py loads its target's), loaded by
    its path, as the entry points run the guard isolated (python -I: no script directory on sys.path), and read as
    regular files only (_RegularFileLoader). A
    lane_auth loaded from another directory (another copy of the guard in this process) is replaced; the copy
    already loaded keeps the modules it holds. Returns any evicted sys.modules entries so the caller can restore
    them if loading fails."""
    root = Path(__file__).resolve().parent / name
    # The package directory's own entry, never a link's target: a linked lane_auth (out of the installed tree or
    # not) fails the load before anything is read from it (issue #130).
    try:
        linked = not stat.S_ISDIR(os.lstat(root).st_mode)
    except FileNotFoundError:
        linked = False  # missing: refused below
    if linked:
        raise OSError(f"the lane authority guard's package is not a directory of its own tree ({root}): "
                      "sync the mux component")
    loaded = sys.modules.get(name)
    if loaded is not None and list(getattr(loaded, "__path__", ())) == [str(root)]:
        return {}
    init = root / "__init__.py"
    spec = importlib.util.spec_from_file_location(name, init, loader=_RegularFileLoader(name, str(init)),
                                                  submodule_search_locations=[str(root)])
    if spec is None or spec.loader is None or not init.is_file():
        raise ImportError(f"the lane authority guard's package is missing ({root}): sync the mux component")
    # Its modules too: their finder (sys.path_importer_cache, which the import system asks first for the package's
    # one path) loads Python sources alone, each through _RegularFileLoader.
    sys.path_importer_cache[str(root)] = importlib.machinery.FileFinder(
        str(root), (_RegularFileLoader, importlib.machinery.SOURCE_SUFFIXES))
    previous = {key: sys.modules.pop(key) for key in list(sys.modules) if key == name or key.startswith(f"{name}.")}
    package = importlib.util.module_from_spec(spec)
    sys.modules[name] = package
    try:
        spec.loader.exec_module(package)
        # Every module now, so an unreadable pyc of any of them fails here, where the caller can load from source.
        for module in sorted(root.glob("*.py")):
            if module.stem != "__init__":
                importlib.import_module(f"{name}.{module.stem}")
    except BaseException:
        for key in list(sys.modules):
            if key == name or key.startswith(f"{name}."):
                sys.modules.pop(key, None)
        sys.modules.update(previous)
        raise
    return previous


# The guard leaves no bytecode beside it (a single-file guard never did): it reads the checked-hash pyc the bootstrap
# compiles (scripts/bootstrap_app/bytecode.py), else compiles its package in memory, as the exec-time entry points
# (python -B) run it anyway.
_bytecode, sys.dont_write_bytecode = sys.dont_write_bytecode, True
# No caller's cache directory (PYTHONPYCACHEPREFIX, -X pycache_prefix) for an entry point run without -I (lane-env,
# mux_shared, the Rex runner): only the pyc beside each source counts (issue #130).
_pycache_prefix, sys.pycache_prefix = sys.pycache_prefix, None
_previous_lane_auth: dict[str, object] = {}
try:
    try:
        _previous_lane_auth = _load_package()
    except (EOFError, ValueError, ImportError, TypeError):
        # An unreadable pyc (a truncated body raises EOFError from marshal, bad data ValueError, a non-code object
        # ImportError, an unhashable member of a marshalled set or dict TypeError): load once more from source, the decision a run without a cache makes. os.devnull is never a
        # directory, so no pyc is read from that prefix (none is written: -B above); a second failure is raised.
        sys.pycache_prefix = os.devnull
        _previous_lane_auth = _load_package()
    from lane_auth.base import (  # noqa: E402
        BACKGROUND, BACKGROUND_GUIDANCE, CAPABILITIES, DEFAULT_BACKGROUND_GUIDANCE, GIT_TIMEOUT, MAX_DEPTH,
        PUSH_CAPABILITIES, NoRealGit, Refusal, TOO_COMPLEX, UNBALANCED, Uncheckable,
    )
    from lane_auth.lexer import (  # noqa: E402
        ANSI_C_ESCAPES, CASE_SEPARATORS, RESERVED, Simple, Word, _ansi_c, _arith_end, _lex, _matching, _plain,
        _substitutions, _word, lex,
    )
    from lane_auth.words import (  # noqa: E402
        APPEND, ASSIGNMENT, ASSIGNMENT_NAME, Arithmetic, DECLARATIONS, DEFAULT_VARIABLE, Expanded, GLOB, NAME, PYTHONS,
        SIMPLE_VARIABLE, SPLITTING_VARIABLE, TOKEN_SHORT, UNKNOWN_VALUE, _Fields, _resolve, _tokens, readings,
        unresolved,
    )
    from lane_auth.wrappers import (  # noqa: E402
        BASH_LONG_OPTIONS, BASH_VALUED_LONG_OPTIONS, HELP, MACOS_SH_TARGET, Options, SERVICE_OTHERS, SERVICE_RUNS,
        SHELL_CANDIDATE_BUDGET, SHELL_FAMILIES, SHELL_LETTERS, SHELL_VALUED_LETTERS, UV_OPTIONS, WRAPPER_OPTIONS,
        _SUFFIX, _env_split, _option, _opts, _service, _shell_option, _shell_scripts, _skip, _skip_options, shell_kind,
        unwrap,
    )
    from lane_auth.git_args import (  # noqa: E402
        DIFFTOOL_OPTIONS, EXT_PROTOCOL_CONFIG, FORCE_OPTIONS, GIT_CONFIG_COUNT_MAX, GIT_CONFIG_ENV,
        GIT_CONFIG_ENV_PAIRS, GIT_EXEC_CONFIG, GIT_EXEC_ENV, LANE_HOOK, OptionTable, POSITIONAL, PUSH_NO_NEGATION,
        PUSH_OPTIONS, PUSH_SHORT, Push, REBASE_OPTIONS, SHIMMED, SHIM_NAMES, ZERO_OID, _EXPANSION, _long_table,
        git_exec_scripts, long_option, normalize, option_values, parse_config_parameters, parse_push, push_option,
        shell_alias,
    )
    from lane_auth.kubeconfig import (  # noqa: E402
        _flow, _flow_blank, _flow_contexts, _quoted, _scalar, read_kubeconfigs,
    )
    from lane_auth.forges import (  # noqa: E402
        GH_COMMANDS, GH_VALUED_LONG, GH_VALUED_SHORT, GLAB_API_BOOLEAN, GLAB_API_VALUED, GLAB_BOOLEAN_FLAGS,
        GLAB_COMMANDS, GLAB_PLACEHOLDER, GRAPHQL_MERGES, api_fields, gh_api_merge, gh_merge_endpoint, gh_method,
        gh_words, glab_api_graphql_merge, glab_api_merge, glab_merge_endpoint, glab_words, graphql_merge,
        parse_gh_aliases, parse_glab_aliases,
    )
    from lane_auth.lanes import (  # noqa: E402
        FORMER_LANE_VAR, LANE_VAR, MUX_ENV_PREFIXES, MUX_ROUTE_KEY, MUX_TIMEOUT, REX_APP_BIN, UNNAMED_LANE,
        env_allow, exec_lane, former_lane, in_lane, lane_allows, lane_name, lane_python, lane_records,
        lane_start_env, pane_argv, pane_root, process_ancestors, recorded_allow,
    )
    from lane_auth.exec_env import (  # noqa: E402
        GUARD_FILE, GUARD_FLAGS, SHIM_MARKER, exec_guard_problem, git_config_count, git_config_key, lane_exec_env,
        lane_exec_setup, real_program, service_env, shims_dir,
    )
    from lane_auth.guard_git import GitRules  # noqa: E402
    from lane_auth.guard_exec import ExecReadings, same_executable  # noqa: E402
    from lane_auth.guard import Guard  # noqa: E402
    from lane_auth.reasons import (  # noqa: E402
        COORDINATOR_LAYER, EXEC_LAYER, coordinator_reason, explain, guard_failure_reason, refusal_reason,
    )
    from lane_auth.cli import (  # noqa: E402
        GUARD_DEADLINE_S, GUARD_DECIDED, GUARD_FRAMED, LANE_ENV_FAILED, GuardDeadline, checked_reason,
        direnv_child_main, direnv_main, exec_check, exec_main, find_key, hook_answer, hook_command, lane_env_main, main,
        pre_push_main,
    )
except BaseException:
    if _previous_lane_auth:
        for _key in list(sys.modules):
            if _key == "lane_auth" or _key.startswith("lane_auth."):
                sys.modules.pop(_key, None)
        sys.modules.update(_previous_lane_auth)
    raise
finally:
    sys.dont_write_bytecode, sys.pycache_prefix = _bytecode, _pycache_prefix
del _bytecode, _pycache_prefix, _previous_lane_auth


if __name__ == "__main__":
    sys.exit(main())
