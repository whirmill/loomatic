#!/usr/bin/env python3
"""Warn-only advice for a long or remote shell command run in the foreground (issue #66).

A Claude Code PreToolUse hook on Bash (scripts/harness_config.py foreground_advice_hooks) pipes the payload to
`foreground_advice.py claude`. When the command runs, at a command-word position, something whose duration is
unpredictable (Docker, another machine, an install, a test suite, a network fetch without a timeout), it prints
Claude Code's additionalContext telling the session to use `mux-job` (or `run_in_background`) instead. It never
prints a decision: the command always runs. Anything it cannot read, and any error, prints nothing (fail open).

    foreground_advice.py claude          the PreToolUse payload on stdin; one JSON line or nothing
    foreground_advice.py check WORDS...  the words joined into one command; the advice line or nothing

Categories: docker (docker, docker-compose, podman), remote (ssh, scp, rsync, mosh, rex -S/--server), install
(brew/npm/pnpm/yarn/uv/pip installs, bootstrap.py install), tests (pytest beyond one test file or with -n,
check_all.py), network (curl/wget without a timeout, git clone). Not advised: run_in_background, a command run
by mux-job, mux-service, herdr-service, lane or lane-heavy, words in argument or quoted positions.

The shell reading is a best effort (no aliases, functions or scripts) and runs on any Python 3.9+, the
interpreter of the hook command being the recorded one or, failing that, the python3 on PATH.
"""
from __future__ import annotations

import json
import os
import re
import sys

ADVICE = ("Foreground {category} command: its duration is unpredictable and a hang blocks the session. "
          "Run it as a mux-job (`mux-job run NAME -- COMMAND`, then `mux-job wait NAME --foreground` as a "
          "run_in_background command) or with run_in_background, unless it is a quick bounded read.")

ORCHESTRATED = {"mux-job", "mux-service", "herdr-service", "lane", "lane-heavy"}
SHELLS = {"bash", "sh", "zsh", "dash", "ksh"}
ASSIGNMENT = re.compile(r"^[A-Za-z_][A-Za-z0-9_]*(\[[^]]*\])?\+?=")
PYTHON = re.compile(r"^python(\d+(\.\d+)?)?$")
TEST_FILE = re.compile(r"\.py(::.*)?$")
PYTEST_VALUE_OPTIONS = {"-k", "-m", "-n", "-p", "-c", "-o", "-W", "--numprocesses", "--maxfail", "--deselect",
                        "--ignore", "--ignore-glob", "--rootdir", "--tb", "--durations", "--basetemp",
                        "--confcutdir", "--log-level", "--import-mode", "--junitxml", "--dist", "--color"}
UV_RUN_VALUE_OPTIONS = {"--with", "--with-requirements", "--python", "-p", "--project", "--directory", "--extra",
                        "--group", "--package", "--env-file", "--index", "--index-url"}
GIT_VALUE_OPTIONS = {"-C", "-c", "--git-dir", "--work-tree", "--namespace", "--exec-path", "--config-env"}
MAX_DEPTH = 8
OPERATORS = ("&&", "||", ";;", "|&", ";", "&", "|", "(", ")", "\n")


class Unreadable(Exception):
    """Text this reader cannot follow: no advice."""


def _matching(text: str, start: int, opener: str, closer: str) -> int:
    """Index of the `closer` that balances the `opener` just before `start`, skipping quotes."""
    depth, i = 1, start
    while i < len(text):
        char = text[i]
        if char == "\\":
            i += 2
            continue
        if char == "'":
            end = text.find("'", i + 1)
            if end < 0:
                raise Unreadable
            i = end + 1
            continue
        if char == '"':
            i = _double_quoted_end(text, i + 1)
            continue
        if char == opener:
            depth += 1
        elif char == closer:
            depth -= 1
            if depth == 0:
                return i
        i += 1
    raise Unreadable


def _double_quoted_end(text: str, start: int) -> int:
    """Index after the closing double quote of a string opened just before `start`."""
    i = start
    while i < len(text):
        char = text[i]
        if char == "\\":
            i += 2
            continue
        if char == '"':
            return i + 1
        if text.startswith("$(", i) and not text.startswith("$((", i):
            i = _matching(text, i + 2, "(", ")") + 1
            continue
        if char == "`":
            end = text.find("`", i + 1)
            if end < 0:
                raise Unreadable
            i = end + 1
            continue
        i += 1
    raise Unreadable


def tokenize(text: str, nested: list[str]) -> list[tuple[str, str]]:
    """Shell tokens as ("op", operator) or ("word", unquoted text); command substitutions go to `nested`."""
    tokens: list[tuple[str, str]] = []
    word: list[str] = []
    in_word = False
    i = 0

    def flush() -> None:
        nonlocal word, in_word
        if in_word:
            tokens.append(("word", "".join(word)))
        word, in_word = [], False

    while i < len(text):
        char = text[i]
        if char in " \t\r":
            flush()
            i += 1
            continue
        if char == "#" and not in_word:
            end = text.find("\n", i)
            i = len(text) if end < 0 else end
            continue
        if char == "\\":
            if i + 1 < len(text) and text[i + 1] == "\n":
                i += 2
                continue
            word.append(text[i + 1:i + 2])
            in_word = True
            i += 2
            continue
        if char == "'":
            end = text.find("'", i + 1)
            if end < 0:
                raise Unreadable
            word.append(text[i + 1:end])
            in_word = True
            i = end + 1
            continue
        if text.startswith("$'", i):
            end = i + 2
            while end < len(text) and text[end] != "'":
                end += 2 if text[end] == "\\" else 1
            if end >= len(text):
                raise Unreadable
            word.append(text[i + 2:end])
            in_word = True
            i = end + 1
            continue
        if char == '"':
            end = _double_quoted_end(text, i + 1)
            inner = text[i + 1:end - 1]
            _collect_substitutions(inner, nested)
            word.append(inner)
            in_word = True
            i = end
            continue
        if text.startswith("$((", i):
            end = _matching(text, i + 3, "(", ")")
            word.append(text[i:end + 1])
            in_word = True
            i = end + 1
            continue
        if text.startswith("$(", i) or (char in "<>" and text.startswith("(", i + 1)):
            end = _matching(text, i + 2, "(", ")")
            nested.append(text[i + 2:end])
            word.append("$(...)")
            in_word = True
            i = end + 1
            continue
        if text.startswith("${", i):
            end = _matching(text, i + 2, "{", "}")
            word.append(text[i:end + 1])
            in_word = True
            i = end + 1
            continue
        if char == "`":
            end = text.find("`", i + 1)
            if end < 0:
                raise Unreadable
            nested.append(text[i + 1:end])
            word.append("`...`")
            in_word = True
            i = end + 1
            continue
        if char in "<>":
            flush()
            i += 1
            while i < len(text) and text[i] in "<>&|-":
                i += 1
            continue
        operator = next((op for op in OPERATORS if text.startswith(op, i)), None)
        if operator is not None:
            if operator == "&" and in_word and word and word[-1].endswith(("<", ">")):
                word.append(operator)
                i += 1
                continue
            flush()
            tokens.append(("op", operator))
            i += len(operator)
            continue
        word.append(char)
        in_word = True
        i += 1
    flush()
    return tokens


def _collect_substitutions(inner: str, nested: list[str]) -> None:
    """Command substitutions inside a double-quoted string run too."""
    i = 0
    while i < len(inner):
        if inner[i] == "\\":
            i += 2
            continue
        if inner.startswith("$((", i):
            i = _matching(inner, i + 3, "(", ")") + 1
            continue
        if inner.startswith("$(", i):
            end = _matching(inner, i + 2, "(", ")")
            nested.append(inner[i + 2:end])
            i = end + 1
            continue
        if inner[i] == "`":
            end = inner.find("`", i + 1)
            if end < 0:
                raise Unreadable
            nested.append(inner[i + 1:end])
            i = end + 1
            continue
        i += 1


def simple_commands(text: str, depth: int = 0) -> list[list[str]]:
    """Every simple command's words, in order, nested ones (substitutions, `sh -c` strings) included."""
    if depth > MAX_DEPTH:
        raise Unreadable
    nested: list[str] = []
    commands: list[list[str]] = []
    current: list[str] = []
    for kind, value in tokenize(text, nested):
        if kind == "op":
            if current:
                commands.append(current)
            current = []
        elif not current and value in ("{", "}", "!", "then", "do", "else", "elif", "if", "while", "until",
                                       "fi", "done", "esac"):
            continue
        else:
            current.append(value)
    if current:
        commands.append(current)
    found: list[list[str]] = []
    for words in commands:
        found.append(words)
        script = _shell_script(words)
        if script is not None:
            found.extend(simple_commands(script, depth + 1))
    for inner in nested:
        found.extend(simple_commands(inner, depth + 1))
    return found


def _strip_wrappers(words: list[str]) -> list[str]:
    """The words from the real command word on: assignments and sudo/env/time/nice/nohup/command/timeout skipped."""
    i = 0
    while i < len(words):
        word = words[i]
        if ASSIGNMENT.match(word):
            i += 1
            continue
        name = os.path.basename(word)
        if name in ("sudo", "env", "time", "nice", "nohup", "command", "exec"):
            i += 1
            while i < len(words) and (words[i].startswith("-") or (name == "env" and ASSIGNMENT.match(words[i]))):
                i += 1
            continue
        if name == "timeout":
            i += 1
            while i < len(words) and words[i].startswith("-"):
                i += 1
            i += 1  # the duration
            continue
        break
    return words[i:]


def _shell_script(words: list[str]) -> str | None:
    """The script string of `bash -c '...'` (any option cluster holding c), else None."""
    words = _strip_wrappers(words)
    if not words or os.path.basename(words[0]) not in SHELLS:
        return None
    for index, word in enumerate(words[1:], start=1):
        if not word.startswith("-") or word.startswith("--"):
            return None
        if "c" in word[1:] and index + 1 < len(words):
            return words[index + 1]
    return None


def _positionals(args: list[str], value_options: set[str]) -> list[str]:
    result: list[str] = []
    skip = False
    for arg in args:
        if skip:
            skip = False
            continue
        if arg.startswith("-") and arg != "-":
            if arg in value_options:
                skip = True
            continue
        result.append(arg)
    return result


def _pytest(args: list[str]) -> str | None:
    parallel = any(arg in ("-n", "--numprocesses") or arg.startswith("--numprocesses=") or re.match(r"^-n\w", arg)
                   for arg in args)
    files = _positionals(args, PYTEST_VALUE_OPTIONS)
    if not parallel and len(files) == 1 and TEST_FILE.search(files[0]):
        return None
    return "tests"


def _python(args: list[str]) -> str | None:
    i = 0
    while i < len(args) and args[i].startswith("-") and args[i] != "-m":
        i += 2 if args[i] in ("-W", "-X", "-c") else 1
    if i >= len(args):
        return None
    if args[i] == "-m":
        module, rest = (args[i + 1] if i + 1 < len(args) else ""), args[i + 2:]
        if module == "pytest":
            return _pytest(rest)
        if module == "pip" and _first_positional(rest) == "install":
            return "install"
        return None
    script, rest = os.path.basename(args[i]), args[i + 1:]
    if script == "check_all.py":
        return "tests"
    if script == "bootstrap.py" and _first_positional(rest) == "install":
        return "install"
    return None


def _first_positional(args: list[str]) -> str:
    return next((arg for arg in args if not arg.startswith("-")), "")


def classify(words: list[str]) -> str | None:
    """The category of one simple command, or None."""
    words = _strip_wrappers(words)
    if not words:
        return None
    name, args = os.path.basename(words[0]), words[1:]
    if name in ORCHESTRATED:
        return None
    if name in ("docker", "docker-compose", "podman"):
        return "docker"
    if name in ("ssh", "scp", "rsync", "mosh"):
        return "remote"
    if name == "rex":
        return "remote" if any(arg in ("-S", "--server") or arg.startswith("--server=") for arg in args) else None
    sub = _first_positional(args)
    if ((name == "brew" and sub in ("install", "upgrade", "reinstall", "update"))
            or (name == "npm" and sub in ("install", "i", "ci"))
            or (name == "pnpm" and sub in ("install", "i", "add"))
            or (name == "yarn" and sub in ("install", "add"))
            or (name in ("pip", "pip3") and sub == "install")):
        return "install"
    if name == "uv":
        if sub == "sync" or (sub == "tool" and _first_positional(args[args.index("tool") + 1:]) == "install"):
            return "install"
        if sub == "run":
            rest = args[args.index("run") + 1:]
            i = 0
            while i < len(rest) and rest[i].startswith("-"):
                i += 2 if rest[i] in UV_RUN_VALUE_OPTIONS else 1
            return classify(rest[i:])
        return None
    if name in ("pytest", "py.test"):
        return _pytest(args)
    if PYTHON.match(name):
        return _python(args)
    if name == "curl":
        timed = any(arg == "-m" or arg.startswith("--max-time") or re.match(r"^-m\d", arg) for arg in args)
        return None if timed else "network"
    if name == "wget":
        timed = any(arg == "-T" or arg.startswith("--timeout") or re.match(r"^-T\d", arg) for arg in args)
        return None if timed else "network"
    if name == "git":
        return "network" if _positionals(args, GIT_VALUE_OPTIONS)[:1] == ["clone"] else None
    return None


def advise(command: str) -> str | None:
    """The advice line for a shell command, or None."""
    if not command.strip():
        return None
    for words in simple_commands(command):
        category = classify(words)
        if category:
            return ADVICE.format(category=category)
    return None


def claude(stdin: str) -> str | None:
    payload = json.loads(stdin)
    if not isinstance(payload, dict) or payload.get("tool_name") != "Bash":
        return None
    tool_input = payload.get("tool_input")
    if not isinstance(tool_input, dict) or tool_input.get("run_in_background") is True:
        return None
    command = tool_input.get("command")
    if not isinstance(command, str):
        return None
    advice = advise(command)
    if advice is None:
        return None
    return json.dumps({"hookSpecificOutput": {"hookEventName": "PreToolUse", "additionalContext": advice}})


def main(argv: list[str]) -> int:
    try:
        if argv[:1] == ["check"]:
            line = advise(" ".join(argv[1:]))
        elif argv == ["claude"]:
            line = claude(sys.stdin.read())
        else:
            line = None
        if line:
            print(line)
    except Exception:  # noqa: BLE001 - warn-only: anything unexpected means no advice
        pass
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
