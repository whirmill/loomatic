"""Shells and wrappers: the shell family of a program, the scripts a shell runs (-c, eval), and the program a
wrapper (env, nice, sudo, uv, mux-service, ...) runs, read through the option grammars the guard knows.
"""
from __future__ import annotations

import os
import re
import shlex
from collections.abc import Iterator
from dataclasses import dataclass

from .base import Uncheckable
from .lexer import _lex
from .words import ASSIGNMENT, unresolved


# Shell families by basename, matched by pattern so versioned and packaged names count: zsh-5.9.2,
# zsh-static, bash5, bash-5.3, rbash, ksh93, ksh2020, pwsh7, sh.distrib. The suffix is only a version and/or a
# packaging word, so tools and scripts named after a shell (bashunit, bashbug, es-check, rc-service,
# fish_indent, zsh_helper.py, rc_check.py) are not shells. A program path is also resolved (./mysh -> /bin/zsh,
# a PATH entry that links to a shell) and the most cautious reading wins: other, then word, then the name.
_SUFFIX = (r"(?:[-.]?\d+(?:\.\d+)*[a-z]?\+?)?"
           r"(?:[-.](?:static|minimal|full|tiny|posix|preview|distrib|bin))?(?:\.exe)?")
SHELL_FAMILIES = (
    # Shells whose syntax is not the POSIX family's: never read, refused when given any argument.
    ("other", re.compile(rf"^(?:t?csh|fish|pwsh|powershell|nu|elvish|xonsh|rc|es){_SUFFIX}$")),
    # zsh, ksh and other POSIX-family shells whose option grammar is not modelled (see below).
    ("word", re.compile(rf"^(?:r?zsh|r?ksh|[mlo]ksh|pdksh|ash|yash|posh|hush|osh|ysh){_SUFFIX}$")),
    ("bash", re.compile(rf"^r?bash{_SUFFIX}$")),
    ("dash", re.compile(rf"^dash{_SUFFIX}$")),
    ("sh", re.compile(rf"^sh{_SUFFIX}$")),
)
MACOS_SH_TARGET = "/private/var/select/sh"  # the shell macOS /bin/sh runs


def shell_kind(name: str) -> str | None:
    """The family of a program basename: "sh", "bash", "dash", "word", "other", or None for a non-shell."""
    for kind, pattern in SHELL_FAMILIES:
        if pattern.match(name):
            return kind
    return None


# Wrapper option grammars: a wrapper is unwrapped only through options it knows; any other option
# word is refused (Uncheckable), never read as the program. Short letters cluster (`-iu NAME`, `-fk 5`); a
# valued letter takes the rest of its word, else the next word; long options take `--x=V` or `--x V`.
@dataclass(frozen=True)
class Options:
    flags: str = ""
    valued: str = ""
    long_flags: frozenset[str] = frozenset()
    long_valued: frozenset[str] = frozenset()
    long_optional: frozenset[str] = frozenset()  # only `--x` or `--x=V`
    inspect: str = ""  # short letters after which nothing runs (command -v)
    numeric: bool = False  # nice's legacy -N / --N adjustment


def _opts(flags: str = "", valued: str = "", long_flags: str = "", long_valued: str = "", long_optional: str = "",
          inspect: str = "", numeric: bool = False) -> Options:
    return Options(flags, valued, frozenset(long_flags.split()), frozenset(long_valued.split()),
                   frozenset(long_optional.split()), inspect, numeric)


HELP = "--help --version"
WRAPPER_OPTIONS = {
    # GNU coreutils env and BSD (macOS) env, the union; `-` alone is -i.
    "env": _opts("i0v", "CSuPaLU", f"--ignore-environment --null --debug --list-signal-handling {HELP}",
                 "--unset --chdir --split-string --argv0", "--block-signal --default-signal --ignore-signal"),
    # bash, zsh and ksh exec.
    "exec": _opts("cl", "a"),
    "command": _opts("p", inspect="vV"),
    "builtin": _opts(),
    "nohup": _opts(long_flags=HELP),
    # bash `time -p`, macOS /usr/bin/time and GNU time.
    "time": _opts("alhpqvV", "fo", f"--append --portability --verbose --quiet {HELP}", "--format --output"),
    "caffeinate": _opts("disum", "tw"),
    "unbuffer": _opts("p"),
    "nice": _opts(valued="n", long_flags=HELP, long_valued="--adjustment", numeric=True),
    "timeout": _opts("fpv", "ks", f"--foreground --preserve-status --verbose {HELP}", "--kill-after --signal"),
    "stdbuf": _opts(valued="ioe", long_flags=HELP, long_valued="--input --output --error"),
    "sudo": _opts("ABbEeHiKklNnPSsVv", "aCcDghpRrTtUu",
                  "--askpass --bell --background --edit --set-home --help --login --remove-timestamp "
                  "--reset-timestamp --list --no-update --non-interactive --preserve-groups --stdin --shell "
                  "--version --validate",
                  "--auth-type --close-from --login-class --chdir --group --host --prompt --chroot --role "
                  "--command-timeout --type --other-user --user", "--preserve-env"),
    "herdr-heavy": _opts("h", long_flags="--help", long_valued="--wait-min"),
    "safe-run": _opts("h", long_flags="--ro-home --temp-home --trust-home --no-network --network --dry-run --help",
                      long_valued="--rw"),
}
WRAPPER_OPTIONS["gtimeout"] = WRAPPER_OPTIONS["timeout"]
WRAPPER_OPTIONS["lane-heavy"] = WRAPPER_OPTIONS["herdr-heavy"]
# `mux-service`/`herdr-service ACTION ...` (herdr/bin/herdr-service and mux/lib/mux_rex/service.py, the same
# grammar): argv splits at its first `--`; argparse reads the words before it (one positional name, long options
# by any unique prefix, as `--x=V` or `--x V`, and -h; `start` also takes the hidden --lane-guard/--lane-allow that
# --machine forwards), and `start` and the hidden `run` (the runner the service window types) run the words after it
# as argv (subprocess.Popen, no shell), here or with herdr-service --machine
# on a saved machine (quoted through ssh). The other actions run no command of the caller's (restart runs the
# command its start recorded). Action names are exact (argparse does not abbreviate them).
SERVICE_RUNS = {
    "start": ("--cwd", "--ready", "--timeout-s", "--respawn", "--workspace", "--session", "--machine",
              "--lane-guard", "--lane-allow", "--help"),
    "run": ("--token", "--help"),
}
SERVICE_OTHERS = ("restart", "stop", "list", "exited", "closed")
# herdr-service's hidden `shell NAME --token T --lane L` (a lane service's pane shell once its command is over, exec'd
# by the service pane's own `always` block, never through a lane's wrappers) is not one of them: it runs a login shell
# whose commands come from its input, which no guard sees, under the lane its caller names. It stays outside the
# grammar (Uncheckable: fail closed), with its own reason.
SERVICE_SHELLS = ("shell",)
# `uv [options] run [options] COMMAND`, from `uv run --help` (uv 0.9).
UV_OPTIONS = _opts(
    "hmnqsUvV", "CfipPw",
    "--active --all-extras --all-groups --all-packages --compile-bytecode --exact --frozen --gui-script "
    "--isolated --locked --managed-python --no-binary --no-build --no-build-isolation --no-config "
    "--no-default-groups --no-dev --no-editable --no-env-file --no-index --no-managed-python --no-progress "
    "--no-project --no-python-downloads --no-require-build-hashes --no-sources --no-sync --offline --only-dev "
    "--refresh --reinstall --require-build-hashes --system-certs --module --no-cache --quiet --script --upgrade "
    "--verbose --native-tls --no-color --preview --no-preview --dev --help --version",
    "--allow-insecure-host --cache-dir --color --config-file --config-settings-package --default-index "
    "--directory --env-file --exclude-newer --exclude-newer-package --extra --extra-index-url --fork-strategy "
    "--group --index --index-strategy --keyring-provider --link-mode --no-binary-package "
    "--no-build-isolation-package --no-build-package --no-editable-package --no-extra --no-group "
    "--no-sources-package --only-group --package --prerelease --prerelease-package --project --python-platform "
    "--refresh-package --reinstall-package --resolution --upgrade-group --with-editable --with-requirements "
    "--config-setting --find-links --index-url --python --upgrade-package --with --python-preference")


def _option(words: list[str], index: int, options: Options, what: str) -> tuple[int, list[tuple[str, str | None]]]:
    """Read the option word words[index]: (the index after it and its value, [(option, value)])."""
    word = words[index]
    following = words[index + 1] if index + 1 < len(words) else None
    if options.numeric and re.fullmatch(r"--?[+-]?\d+", word):
        return index + 1, [(word, None)]
    if word.startswith("--"):
        name, equals, value = word.partition("=")
        if name in options.long_valued:
            return (index + 1, [(name, value)]) if equals else (index + 2, [(name, following)])
        if name in options.long_optional:
            return index + 1, [(name, value if equals else None)]
        if name in options.long_flags and not equals:
            return index + 1, [(name, None)]
        raise Uncheckable(f"the {what} option {name}, which the guard does not know")
    found: list[tuple[str, str | None]] = []
    for at in range(1, len(word)):
        letter = word[at]
        if letter in options.valued:
            rest = word[at + 1:]
            return (index + 1, [*found, (f"-{letter}", rest)]) if rest else (index + 2, [*found, (f"-{letter}", following)])
        if letter not in options.flags and letter not in options.inspect:
            raise Uncheckable(f"the {what} option -{letter}, which the guard does not know")
        found.append((f"-{letter}", None))
    return index + 1, found


def _skip(words: list[str], index: int, options: Options, what: str,
          collected: list[tuple[str, str | None]] | None = None) -> int | None:
    """The index of the first word after the options from words[index] (past `--`); None for an inspect option.
    The options read, with their values, go to collected."""
    while index < len(words):
        word = words[index]
        if word == "--":
            return index + 1
        if word == "-" or not word.startswith("-"):
            return index
        index, found = _option(words, index, options, what)
        if collected is not None:
            collected.extend(found)
        if any(name[1:] in options.inspect for name, _ in found if len(name) == 2):
            return None
    return index


def _skip_options(words: list[str], index: int, valued: set[str]) -> int:
    while index < len(words) and words[index].startswith("-") and words[index] != "-":
        if words[index] == "--":
            return index + 1
        index += 2 if words[index] in valued else 1
    return index


# Shell option grammars. The guard is friction, but it must fail closed: a false refusal of an odd
# invocation is acceptable, a bypass is not.
#
# - bash, sh (bash on macOS, dash elsewhere: the union) and dash keep a precise grammar, probed against
#   /bin/sh and /bin/bash 3.2, Homebrew bash 5.3 and /bin/dash: a cluster's letters are separate options
#   and each valued one (-o, bash -O) takes the next unused word in order (`-oc pipefail CMD`, `-oo errexit
#   nounset`); `+` alone is an empty cluster; long options are bash's own list (only --rcfile and
#   --init-file take a value); options end at `--` or `-`. A word whose option syntax this grammar does not
#   cover is never read as "no script": every later word is then a candidate script.
# - zsh, ksh and the other word shells (SHELL_FAMILIES "word") are not modelled: their option grammars depend
#   on emulation, argv0 and optional or attached values (whether zsh `b` ends the options depends on
#   emulation, argv0 and option letters; ksh `+-` is a short cluster; ksh `-o` takes an optional value), and
#   ksh93 runs a first positional that is not a file as the command line `argv[i] + ' "$@"'` (`ksh 'true;' gh
#   pr merge 1`), closing an unterminated quote at the end. Every word after the shell name is a candidate
#   script, alone and followed by the words after it as ksh passes them (quoted); a word that leaves a quote
#   or substitution open in that concatenation is refused, since ksh then splits or swallows the later words.
# - Accepted false refusals, all only for commands the hook prefilter sends here (push, merge, forge task,
#   kubectl, helm, or `&`): a gated or `&` word shell argument that is not the script (`zsh -c 'echo ok' 'gh
#   pr merge 1'`, `zsh script.zsh 'a&b'`); a word shell argument with an unbalanced quote (`zsh script.zsh
#   "don't"`); a word shell with so many words that its readings exceed the budget below (about 500 words);
#   any command nesting more than MAX_DEPTH shell readings; a wrapper option the grammars do not list
#   (`nice --adj 5`, `env --unknown`); an `env -S` string with `\`, `$` or `#`; a csh, tcsh, fish or other
#   non-POSIX shell given arguments; shell text with unbalanced quotes or an unclosed substitution (a syntax
#   error anyway); a `<<` shift followed by a newline inside arithmetic within `$(...)` (read as a heredoc).
#   Not recognized: a copy or hard link of a shell under another name, and launchers that run their
#   arguments (xargs, find -exec, other interpreters), like a script file or an alias.
SHELL_LETTERS = {
    "bash": "abcefhiklmnprstuvxBCDEHIPT",
    "sh": "abcefhiklmnprstuvxBCDEHIPTV",
    "dash": "abcefilmnsuvxCEIV",
}
SHELL_VALUED_LETTERS = {"bash": "oO", "sh": "oO", "dash": "o"}
SHELL_LETTERS = {name: letters + SHELL_VALUED_LETTERS[name] for name, letters in SHELL_LETTERS.items()}
BASH_LONG_OPTIONS = {"--debug", "--debugger", "--dump-po-strings", "--dump-strings", "--help", "--login",
                     "--noediting", "--noprofile", "--norc", "--posix", "--pretty-print", "--protected",
                     "--restricted", "--verbose", "--version", "--wordexp"}
BASH_VALUED_LONG_OPTIONS = {"--rcfile", "--init-file"}
# Each check of a shell's candidate script (and each eval) spends one unit per started 1000 characters; past
# the budget the command is refused (a word shell's candidates grow quadratically with its words and nest
# exponentially: `zsh zsh zsh ...`), so the check stays well under a second and never times out into an allow.
SHELL_CANDIDATE_BUDGET = 2000


def _shell_option(name: str, args: list[str], index: int) -> tuple[int, bool] | None:
    """(words the option word uses, whether it turns -c on) for bash, sh and dash; None outside the grammar."""
    word = args[index]
    if word.startswith("--"):
        if name == "dash" or word not in BASH_LONG_OPTIONS | BASH_VALUED_LONG_OPTIONS:
            return None
        return 2 if word in BASH_VALUED_LONG_OPTIONS else 1, False
    used, command_mode = 1, False
    for letter in word[1:]:
        if letter not in SHELL_LETTERS[name]:
            return None
        if letter == "c":
            command_mode = True
        elif letter in SHELL_VALUED_LETTERS[name]:
            used += 1
    return used, command_mode


def _shell_scripts(name: str, args: list[str]) -> Iterator[str]:
    """The words `sh -c`/`bash -c`/`zsh`/`ksh`... may run as a command line, by the grammars above.

    name is a shell basename or family. For bash, sh and dash the -c script is the first positional word
    after the options, wherever `-c` (or `+c`) stands among them: `bash -o pipefail -c CMD`, `bash -euo
    pipefail -c CMD`, `bash -c -e CMD`, `sh -c -- CMD`; none for a script file or stdin (no -c). For a word
    shell, every word alone, then every word joined with the quoted words after it, once its raw ksh
    concatenation `word "$@"` is known to be balanced (else Uncheckable). Lazy, so the caller's budget also
    bounds the joining.
    """
    kind = name if name in ("sh", "bash", "dash", "word") else shell_kind(name)
    if kind == "word":
        yield from dict.fromkeys(args)
        seen: set[str] = set(args)
        for index, word in enumerate(args[:-1]):
            _lex(f'{word} "$@"')  # ksh93's own concatenation: an open quote there splits or swallows "$@"
            line = " ".join([word, *(shlex.quote(later) for later in args[index + 1:])])
            if line not in seen:
                seen.add(line)
                yield line
        return
    if kind not in SHELL_LETTERS:
        raise Uncheckable(f"the shell {name}, which the guard does not read")
    index, command_mode = 0, False
    while index < len(args):
        word = args[index]
        if word in ("-", "--"):
            index += 1
            break
        if word[:1] not in ("-", "+"):
            break
        if (step := _shell_option(kind, args, index)) is None:
            yield from dict.fromkeys(args[index:])  # not understood: every later word may be the script
            return
        used, sets_command = step
        index, command_mode = index + used, command_mode or sets_command
    if command_mode and index < len(args):
        yield args[index]


def _env_split(value: str | None) -> list[str]:
    """The words of an `env -S` string; Uncheckable for escapes, variables or comments the guard does not split."""
    if value is None:
        return []
    if any(char in value for char in "\\$#"):
        raise Uncheckable("an env -S string with escapes, variables or comments")
    try:
        return shlex.split(value)
    except ValueError:
        raise Uncheckable("an env -S string with unbalanced quotes") from None


def _service(words: list[str], index: int, chdir: list[str | None] | None) -> int | None:
    """The index of the command the `mux-service`/`herdr-service` call at words[index] runs (SERVICE_RUNS); None
    when it runs none. Words before its `--` outside that grammar raise Uncheckable (argparse refuses them too).
    Its --cwd goes to chdir; with --machine the command runs on another machine, in a directory the guard cannot
    see (None)."""
    what = os.path.basename(words[index])
    rest = words[index + 1:]
    split = rest.index("--") if "--" in rest else len(rest)
    head = rest[:split]
    if not head or head[0] in SERVICE_OTHERS or head[0] == "-h" or (len(head[0]) > 2 and "--help".startswith(head[0])):
        return None  # no action (an argparse error), another action, or the help
    if head[0] in SERVICE_SHELLS:
        raise Uncheckable(f"{what} {head[0]} (a login shell whose commands the guard cannot see)")
    if head[0] not in SERVICE_RUNS:
        raise Uncheckable(f"{what} {head[0]} (an action the guard does not know)")
    options = SERVICE_RUNS[head[0]]
    cwd: str | None = None
    machine = helped = False
    names = 0
    at = 1
    while at < len(head):
        word = head[at]
        if word == "-h":
            helped = True
            at += 1
            continue
        if not word.startswith("-"):
            names += 1
            at += 1
            continue
        option, equals, value = word.partition("=")
        matches = [known for known in options if known.startswith(option)] if word.startswith("--") else []
        if option not in options and len(matches) != 1:
            raise Uncheckable(f"the {what} {head[0]} option {option}, which the guard does not know")
        option = option if option in options else matches[0]
        if option == "--help":
            if equals:
                raise Uncheckable(f"{what} {head[0]} {word} (a value for an option that takes none)")
            helped = True
            at += 1
            continue
        if not equals:
            if at + 1 >= len(head):
                raise Uncheckable(f"{what} {head[0]} {option} without its value")
            value = head[at + 1]
        at += 1 if equals else 2
        if option == "--cwd":
            cwd = value  # argparse keeps the last one
        machine = machine or option == "--machine"
    if helped and split + 1 >= len(rest):
        return None  # `start --help` prints the help and exits (argparse, before it requires a name or --cwd)
    if names != 1:
        raise Uncheckable(f"{what} {head[0]} with {names} names (it takes one)")
    if split + 1 >= len(rest):
        return None  # no command after `--`: it refuses to start
    if chdir is not None and (cwd is not None or machine):
        chdir.append(None if machine else cwd)
    return index + 1 + split + 1


def unwrap(words: list[str], env: dict[str, str], chdir: list[str | None] | None = None) -> list[str] | None:
    """The words from the real program on, past wrappers such as env, sudo, herdr-heavy (lane-heavy), mux-job run
    or mux-service start.

    None when the command only inspects (command -v, herdr-heavy status, mux-job wait, mux-service list). The
    directories the wrappers run it in (env -C, sudo -D, mux-job run --cwd, mux-service start --cwd), in order, are appended
    to chdir (None: one on another machine). A wrapper option outside its grammar (WRAPPER_OPTIONS, SERVICE_RUNS)
    raises Uncheckable, and so does a program or wrapper word the guard cannot resolve (unresolved): behind
    mux-service or direnv exec nothing else may check what it runs.
    """
    words = list(words)
    index = 0
    while index < len(words):
        if index:  # assignments after a wrapper (zsh `nocorrect X=1 cmd`, `time X=1 cmd`) are not the program
            while index < len(words) and (match := ASSIGNMENT.match(words[index])):
                env[match.group(1)] = match.group(2)
                index += 1
            if index == len(words):
                break
        if not words[index]:
            raise Uncheckable("an empty program word (an expansion the shell may drop or keep)")
        if unresolved(words[index]):
            raise Uncheckable(f"the program {words[index]} (an expansion or glob the guard cannot resolve)")
        name = os.path.basename(words[index])
        if name == "env":
            index += 1
            while index < len(words):  # options, then assignments, then the program
                word = words[index]
                if word == "--":
                    index += 1
                    break
                if word == "-":
                    index += 1
                    continue
                if not word.startswith("-"):
                    break
                after, found = _option(words, index, WRAPPER_OPTIONS["env"], "env")
                split: list[str] | None = None
                for option, value in found:
                    if option in ("-C", "--chdir") and chdir is not None and value is not None:
                        chdir.append(value)
                    elif option in ("-S", "--split-string"):
                        split = _env_split(value)
                if split is not None:  # env -S splits its string into words in place, options included
                    words[index:after] = split
                else:
                    index = after
            while index < len(words) and (match := ASSIGNMENT.match(words[index])):
                env[match.group(1)] = match.group(2)
                index += 1
        elif name in ("noglob", "nocorrect", "-"):  # zsh precommand modifiers (`-`: argv0 with a dash)
            index += 1
        elif name in ("timeout", "gtimeout"):
            after = _skip(words, index + 1, WRAPPER_OPTIONS[name], name)
            index = len(words) if after is None else after + 1  # the duration, then the command
        elif name in WRAPPER_OPTIONS and name not in ("herdr-heavy", "lane-heavy", "safe-run"):
            found: list[tuple[str, str | None]] = []
            after = _skip(words, index + 1, WRAPPER_OPTIONS[name], name, found)
            if after is None:
                return None
            index = after
            if name == "sudo" and chdir is not None:  # sudo -D/--chdir runs the command there
                chdir.extend(value for option, value in found if option in ("-D", "--chdir") and value is not None)
            if name == "sudo":
                while index < len(words) and (match := ASSIGNMENT.match(words[index])):
                    env[match.group(1)] = match.group(2)
                    index += 1
        elif name == "busybox":  # busybox APPLET ARGS
            index += 1
        elif name in ("herdr-heavy", "lane-heavy"):
            if index + 1 < len(words) and words[index + 1] in ("status", "doctor"):
                return None
            after = _skip(words, index + 1, WRAPPER_OPTIONS[name], name)
            if after is None:
                return None
            index = after
        elif name in ("mux-job", "herdr-job"):
            # `mux-job run <name> [options] -- <command>` (herdr-job: its Herdr backend) runs the command in a job
            # window or tab: check it here.
            rest = words[index + 1:]
            if rest[:1] != ["run"] or "--" not in rest:
                return None
            options = rest[:rest.index("--")]
            for at, word in enumerate(options):
                if chdir is not None and word == "--cwd" and at + 1 < len(options):
                    chdir.append(options[at + 1])
                elif chdir is not None and word.startswith("--cwd="):
                    chdir.append(word.split("=", 1)[1])
            index = index + 1 + rest.index("--") + 1
        elif name in ("mux-service", "herdr-service"):
            # `mux-service start <name> [options] -- <command>` runs the command in a service window, with the lane's
            # exec-time guard there (service_env) but no capability: check it here too.
            after = _service(words, index, chdir)
            if after is None:
                return None
            index = after
        elif name == "safe-run":
            # pi/bin/safe-run reads its options up to its own `--` or its first other word, the command: a `--`
            # later in the line is the command's own (safe-run --network mux-service start x -- git push).
            after = _skip(words, index + 1, WRAPPER_OPTIONS[name], name)
            if after is None:
                return None
            index = after
        else:
            return words[index:]
    return None
