"""git's arguments and settings: push options and refspecs, GIT_CONFIG_PARAMETERS, the command-running settings
and environment, shell aliases, and the command lines rebase/difftool/submodule/bisect run.
"""
from __future__ import annotations

import re
import shlex
from dataclasses import dataclass

from .base import Uncheckable


ZERO_OID = re.compile(r"^0+$")
LANE_HOOK = "loomatic-lane-guard"  # the lane's config-based pre-push hook (lane_exec_env writes it)
# Environment that sets git configuration for one command (what `-c` and the lane's own hook use) or replaces its
# files: on a push it can disable or replace the lane's pre-push check.
GIT_CONFIG_ENV = ("GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT", "GIT_CONFIG_GLOBAL", "GIT_CONFIG_SYSTEM")
GIT_CONFIG_ENV_PAIRS = ("GIT_CONFIG_KEY_", "GIT_CONFIG_VALUE_")
SHIMMED = ("git", "gh", "glab", "kubectl", "helm")  # the programs whose argv `exec` checks (mux_lane/shims)
# Every name in mux_lane/shims: the checked programs and direnv, whose `exec` the shim runs through `direnv-child`
# (the shims put first again after the .envrc), with no argv check of its own.
SHIM_NAMES = (*SHIMMED, "direnv")
# git configuration whose value is a command line git runs (through a shell, with git-core first on PATH, so its own
# git skips the lane's shims): set for one command (-c, --config-env, GIT_CONFIG_PARAMETERS, GIT_CONFIG_COUNT), its
# value goes through the text guard. Keys are case-insensitive; matched lowercased.
GIT_EXEC_CONFIG = re.compile(
    r"(core\.(fsmonitor|sshcommand|pager|editor|askpass|gitproxy|alternaterefscommand)|sequence\.editor|diff\.external"
    r"|gpg\.program|gpg\..+\.program|credential\.helper|credential\..+\.helper|interactive\.difffilter"
    r"|uploadpack\.packobjectshook|pager\..+|diff\..+\.(command|textconv)|merge\..+\.driver"
    r"|filter\..+\.(clean|smudge|process)|(diff|merge)tool\..+\.cmd|remote\..+\.(uploadpack|receivepack)"
    r"|sendemail\.(.+\.)?(sendmailcmd|tocmd|cccmd|headercmd)"
    r"|hook\..+)")  # git's config-based hooks: hook.<name>.command runs on each hook.<name>.event (final check R3-2)
# git's transport policy: ext:: URLs run their command line (with git-core first on PATH), so a lane may not allow
# them for one command (final check R3-3).
EXT_PROTOCOL_CONFIG = ("protocol.ext.allow", "protocol.allow")
# The environment whose value is a command line git runs the same way (git's own, then the generic fallbacks).
GIT_EXEC_ENV = ("GIT_EXTERNAL_DIFF", "GIT_SSH_COMMAND", "GIT_SSH", "GIT_PROXY_COMMAND", "GIT_PAGER", "GIT_EDITOR",
                "GIT_SEQUENCE_EDITOR", "GIT_ASKPASS", "SSH_ASKPASS", "EDITOR", "VISUAL", "PAGER")
GIT_CONFIG_COUNT_MAX = 1000


# git push's long options (git 2.56 `git push --git-completion-helper-all`): git accepts any unique prefix of one
# (`--no-veri`, `--del`, `--force-w`) and `--no-` before a negatable one, so a word is read as every option it may
# abbreviate (git refuses an ambiguous one anyway). Value: "required" (the next word unless `=`), "optional" (only
# with `=`) or None. A long option git push does not know cannot be read with certainty.
PUSH_OPTIONS: dict[str, str | None] = {
    "verbose": None, "quiet": None, "repo": "required", "all": None, "branches": None, "mirror": None, "delete": None,
    "tags": None, "dry-run": None, "porcelain": None, "force": None, "force-with-lease": "optional",
    "force-if-includes": None, "recurse-submodules": "required", "thin": None, "receive-pack": "required",
    "exec": "required", "set-upstream": None, "progress": None, "prune": None, "no-verify": None,
    "follow-tags": None, "signed": "optional", "atomic": None, "push-option": "required", "ipv4": None, "ipv6": None,
    "verify": None,
}
PUSH_NO_NEGATION = {"no-verify", "verify", "ipv4", "ipv6"}
PUSH_SHORT = {"v": "verbose", "q": "quiet", "d": "delete", "n": "dry-run", "f": "force", "u": "set-upstream",
              "o": "push-option", "4": "ipv4", "6": "ipv6"}
FORCE_OPTIONS = {"force", "force-with-lease", "force-if-includes", "mirror", "prune", "delete"}


def push_option(word: str) -> list[tuple[str, bool]]:
    """Every git push option a `--word` (no `=value`) may name, as (option, negated); raises Uncheckable when it
    names none."""
    name = word[2:]
    if name in PUSH_OPTIONS:
        return [(name, False)]
    if name.startswith("no-") and name[3:] in PUSH_OPTIONS and name[3:] not in PUSH_NO_NEGATION:
        return [(name[3:], True)]
    found = [(option, False) for option in PUSH_OPTIONS if name and option.startswith(name)]
    if name.startswith("no-"):
        found += [(option, True) for option in PUSH_OPTIONS
                  if option.startswith(name[3:]) and option not in PUSH_NO_NEGATION]
    if not found:
        raise Uncheckable(f"git push {word} (an option git push does not know)")
    return found


@dataclass
class Push:
    """A `git push` command line: its repository (None: the default push remote), refspecs and options (the
    canonical `--name` of each), the word that makes it a force push or deletion (None: none) and whether it
    skips pre-push hooks."""
    repository: str | None
    refspecs: list[str]
    flags: set[str]
    force: str | None
    no_verify: bool


def parse_push(rest: list[str]) -> Push:
    """The words after `git push`, read as git reads them: a positional repository wins over --repo."""
    push = Push(None, [], set(), None, False)
    positionals: list[str] = []
    repo_option: str | None = None
    position = 0
    while position < len(rest):
        word = rest[position]
        position += 1
        if word == "--":
            positionals.extend(rest[position:])
            break
        if word.startswith("--"):
            name, has_value, value = word.partition("=")
            meanings = push_option(name)
            takes = {PUSH_OPTIONS[option] for option, negated in meanings if not negated}
            if not has_value and "required" in takes and position < len(rest):
                value, has_value = rest[position], True
                position += 1
            for option, negated in meanings:
                if negated:
                    push.flags.discard(f"--{option}")
                    if option == "repo":
                        repo_option = None
                    continue
                push.flags.add(f"--{option}")
                if option in FORCE_OPTIONS:
                    push.force = push.force or word
                elif option == "repo" and has_value:
                    repo_option = value
            if any(option == "no-verify" or (option == "verify" and negated) for option, negated in meanings):
                push.no_verify = True
            elif meanings == [("verify", False)]:
                push.no_verify = False
        elif word.startswith("-") and len(word) > 1:  # short options, clustered or not: -f, -d, -u, -o VALUE
            for offset, letter in enumerate(word[1:]):
                option = PUSH_SHORT.get(letter)
                if option is None:
                    raise Uncheckable(f"git push {word} (an option git push does not know)")
                push.flags.add(f"--{option}")
                if option == "push-option":  # the rest of the word, else the next one, is its value
                    position += 1 if offset == len(word) - 2 else 0
                    break
                if option in FORCE_OPTIONS:
                    push.force = push.force or word
        else:
            positionals.append(word)
    if positionals:
        push.repository, push.refspecs = positionals[0], positionals[1:]
    else:
        push.repository = repo_option
    for spec in push.refspecs:  # +src:dst forces, :dst deletes
        if spec.startswith(("+", ":")):
            push.force = push.force or spec
    return push


def config_parameter_entries(text: str) -> list[tuple[int, int, str, str | None]]:
    """GIT_CONFIG_PARAMETERS as git reads it, each entry with its span in `text`: (start, end, key, value).
    Whitespace-separated single-quoted entries, `'key'='value'` (a key with no value is a boolean) or the older
    `'key=value'`; `'\\''` and `'\\!'` inside one are a quote and a `!`. Text it cannot read raises Uncheckable."""
    def quoted(position: int) -> tuple[str, int]:
        if position >= len(text) or text[position] != "'":
            raise Uncheckable("GIT_CONFIG_PARAMETERS (not single-quoted)")
        parts: list[str] = []
        position += 1
        while True:
            end = text.find("'", position)
            if end < 0:
                raise Uncheckable("GIT_CONFIG_PARAMETERS (an unclosed quote)")
            parts.append(text[position:end])
            position = end + 1
            if text[position:position + 1] == "\\" and text[position + 2:position + 3] == "'":
                parts.append(text[position + 1])
                position += 3
                continue
            return "".join(parts), position

    entries: list[tuple[int, int, str, str | None]] = []
    position = 0
    while True:
        while position < len(text) and text[position].isspace():
            position += 1
        if position >= len(text):
            return entries
        start = position
        key, position = quoted(position)
        if text[position:position + 1] == "=":
            value, position = quoted(position + 1) if text[position + 1:position + 2] == "'" else ("", position + 1)
            entries.append((start, position, key, value))
        elif "=" in key:
            name, _, value = key.partition("=")
            entries.append((start, position, name, value))
        else:
            entries.append((start, position, key, None))


def parse_config_parameters(text: str) -> list[tuple[str, str | None]]:
    """GIT_CONFIG_PARAMETERS as git reads it, (key, value) per entry (config_parameter_entries). Text it cannot read
    raises Uncheckable."""
    return [(key, value) for _, _, key, value in config_parameter_entries(text)]


# $1, ${1}, "$@" and the POSIX/bash expansions of one (${1:-word}, ${1-word}, ${1:+word}, ${1:=word}, ${1:?word},
# ${@:2}, ${*:1:2}) whose word holds no quote, brace or `$` (final check R3-6); quoted or not.
_EXPANSION = r'(:?[-=?+][^}"\'{$]*|:\d+(?::\d+)?)?'
POSITIONAL = re.compile(rf'"\$(\{{)?([@*1-9])(?(1){_EXPANSION}\}})"|\$(\{{)?([@*1-9])(?(4){_EXPANSION}\}})')


def shell_alias(body: str, rest: list[str]) -> str:
    """The command line a git or gh shell alias runs, as the text guard reads it: its body with $@, $*, $1..$9
    (quoted or not, braced or not, with a default, alternate or slice) replaced by the arguments it is given,
    then the arguments (git and gh hand them to `sh -c` after it). So `f() { "$@"; }; f git push ...` and
    `${1:-git} ${2:-push} ...` read as the push they run."""
    def value(match: re.Match[str]) -> str:
        quoted = match.group(2) is not None
        name, expansion = (match.group(2), match.group(3)) if quoted else (match.group(5), match.group(6))
        if name in "@*":
            return " ".join(shlex.quote(word) for word in rest)
        number = int(name)
        given = rest[number - 1] if number <= len(rest) else None
        operator = (expansion or "").lstrip(":")[:1]
        if operator in ("-", "=", "?", "+"):
            word = expansion.split(operator, 1)[1]
            word = shlex.quote(word) if quoted else word
            if operator == "+":
                return word if given is not None else "''"
            if given is None or (given == "" and expansion.startswith(":")):
                return word if operator != "?" else "''"
        return shlex.quote(given) if given is not None else "''"
    return POSITIONAL.sub(value, body) + "".join(f" {shlex.quote(word)}" for word in rest)


@dataclass(frozen=True)
class OptionTable:
    """One git subcommand's parse-options table: each short letter and long name (the `no-` forms listed too)
    with its value, "required" (the rest of a short cluster or the next word; `=` or the next word), "optional"
    (attached only) or None. keep_unknown: git keeps an option it does not know as one word (for another
    command) and matches long names exactly; otherwise it refuses one and takes any unambiguous prefix."""
    command: str
    short: dict[str, str | None]
    long: dict[str, str | None]
    keep_unknown: bool = False


def _long_table(required: str, optional: str, flags: str) -> dict[str, str | None]:
    return {**dict.fromkeys(flags.split()), **dict.fromkeys(optional.split(), "optional"),
            **dict.fromkeys(required.split(), "required")}


# git 2.56 `git rebase -h` (short letters, hidden ones probed) and `git rebase --git-completion-helper-all`.
REBASE_OPTIONS = OptionTable("rebase", {**dict.fromkeys("fhikmnpqv"), "S": "optional", "r": "optional",
                                        **dict.fromkeys("CsXx", "required")}, _long_table(
    "onto trailer whitespace empty exec strategy strategy-option", "gpg-sign rebase-merges",
    "keep-base no-verify quiet verbose no-stat signoff committer-date-is-author-date reset-author-date ignore-date "
    "ignore-whitespace force-rebase no-ff continue skip abort quit edit-todo show-current-patch apply merge "
    "interactive preserve-merges rerere-autoupdate keep-empty autosquash update-refs autostash "
    "allow-empty-message fork-point root reschedule-failed-exec reapply-cherry-picks verify stat ff help help-all "
    "no-onto no-keep-base no-quiet no-verbose no-trailer no-signoff no-committer-date-is-author-date "
    "no-reset-author-date no-ignore-date no-ignore-whitespace no-whitespace no-force-rebase no-preserve-merges "
    "no-rerere-autoupdate no-keep-empty no-autosquash no-update-refs no-gpg-sign no-autostash no-exec "
    "no-allow-empty-message no-rebase-merges no-fork-point no-strategy no-strategy-option no-root "
    "no-reschedule-failed-exec no-reapply-cherry-picks"))
# git 2.56 `git difftool -h` and `--git-completion-helper-all`; what it does not know goes to git diff.
DIFFTOOL_OPTIONS = OptionTable("difftool", {**dict.fromkeys("dgyh"), "t": "required", "x": "required"}, _long_table(
    "tool extcmd", "", "gui dir-diff no-prompt prompt symlinks tool-help trust-exit-code no-index index help "
    "no-gui no-dir-diff no-symlinks no-tool no-tool-help no-trust-exit-code no-extcmd"), keep_unknown=True)


def long_option(table: OptionTable, name: str) -> str | None:
    """The long option a `--name` is, as parse-options resolves it; None for one git keeps unknown. An option
    git would refuse (unknown, ambiguous) raises Uncheckable: git refuses it too."""
    if name in table.long:
        return name
    if table.keep_unknown:
        return None
    matches = [option for option in table.long if option.startswith(name)]
    bases = {option[3:] if option.startswith("no-") and option[3:] in table.long else option for option in matches}
    if len(bases) != 1 or len({table.long[option] for option in matches}) != 1:
        state = "an ambiguous abbreviation" if matches else "an option the guard does not know"
        raise Uncheckable(f"git {table.command} --{name} ({state})")
    return matches[0]


def option_values(rest: list[str], table: OptionTable, short: str, long: str) -> list[str]:
    """Every value of one command-running option (`-x CMD`, `-xCMD`, `-qx CMD`, `--exec CMD`, `--exec=CMD`, an
    abbreviation git accepts) of a git subcommand, read with its option table as git's parse-options reads it:
    the values of other options are skipped, anywhere up to `--` or `--end-of-options`. What git would read
    another way or refuse raises Uncheckable (fail closed): an unknown or ambiguous option, a value given to an
    option that takes none, a separate value that reads as an option (`-X -x`, `--onto --`)."""
    values: list[str] = []
    index = 0

    def separate(option: str) -> str | None:
        nonlocal index
        if index + 1 >= len(rest):
            return None  # git refuses a missing value
        index += 1
        value = rest[index]
        if value.startswith("-") and value != "-":
            raise Uncheckable(f"git {table.command} {option} {value} (a value that reads as an option)")
        return value

    while index < len(rest):
        word = rest[index]
        if word in ("--", "--end-of-options"):
            break
        if word.startswith("--"):
            name, has_value, attached = word[2:].partition("=")
            option = long_option(table, name)
            if option is not None:
                kind = table.long[option]
                if kind is None and has_value:
                    raise Uncheckable(f"git {table.command} {word} (a value for an option that takes none)")
                value = attached if has_value else separate(word) if kind == "required" else None
                if option == long and value is not None:
                    values.append(value)
        elif word.startswith("-") and word != "-":
            for position, letter in enumerate(word[1:], 1):
                if letter not in table.short:
                    if table.keep_unknown:
                        break  # git keeps the rest of the cluster as one option it does not know
                    raise Uncheckable(f"git {table.command} -{letter} (an option the guard does not know)")
                kind = table.short[letter]
                if kind is None:
                    continue
                attached = word[position + 1:]
                value = attached or (separate(f"-{letter}") if kind == "required" else None)
                if letter == short and value is not None:
                    values.append(value)
                break
        index += 1
    return values


def git_exec_scripts(subcommand: str, rest: list[str]) -> list[str]:
    """The shell command lines a git subcommand runs: `rebase --exec/-x CMD` (any unique prefix of --exec, a
    cluster such as -qx), `difftool --extcmd/-x CMD`, `submodule foreach CMD`, `bisect run CMD...`; an option
    line git would read another way raises Uncheckable (option_values)."""
    scripts: list[str] = []
    if subcommand == "rebase":
        scripts += option_values(rest, REBASE_OPTIONS, "x", "exec")
    elif subcommand == "difftool":
        scripts += option_values(rest, DIFFTOOL_OPTIONS, "x", "extcmd")
    elif subcommand == "submodule":
        words = [word for word in rest if word not in ("--quiet", "-q")]
        if "foreach" in words:
            command = [word for word in words[words.index("foreach") + 1:] if word != "--recursive"]
            scripts.append(" ".join(command))
    elif subcommand == "bisect" and rest[:1] == ["run"]:
        scripts.append(shlex.join(rest[1:]))
    return scripts


def normalize(url: str) -> str:
    return url.rstrip("/").removesuffix(".git").lower()
