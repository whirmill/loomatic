"""The command model: assignments, declarations and the two readings of a word's unquoted expansions
(as bash splits or drops them, as zsh keeps them whole), and the words whose value the guard cannot know.
"""
from __future__ import annotations

import re
from collections.abc import Iterator

from .lexer import _matching


ASSIGNMENT = re.compile(r"^([A-Za-z_][A-Za-z0-9_]*)=(.*)$", re.S)
APPEND = re.compile(r"^([A-Za-z_][A-Za-z0-9_]*)\+=(.*)$", re.S)
ASSIGNMENT_NAME = re.compile(r"^[A-Za-z_][A-Za-z0-9_]*\+?=")
NAME = re.compile(r"^[A-Za-z_][A-Za-z0-9_]*$")
# Builtins whose NAME=VALUE arguments assign (bash, zsh, ksh), unsplit.
DECLARATIONS = frozenset(("export", "declare", "typeset", "local", "readonly", "integer", "float"))
PYTHONS = re.compile(r"^python(\d+(\.\d+)?)?$")


class Expanded(str):
    """A word that held a shell expansion ($VAR, ${...}, $(...), backticks): its value may not be what it reads."""


class Arithmetic(str):
    """An arithmetic command `((...))`: no program (its substitutions are lexed as commands of their own)."""


# A variable whose value the guard cannot know (assigned by read, printf -v, declare -n, ... or differently by the
# two readings of a line): it reads as an expansion it cannot resolve.
UNKNOWN_VALUE = "$(unknown)"
SIMPLE_VARIABLE = re.compile(r"^\$(?:\{([A-Za-z_][A-Za-z0-9_]*)\}|([A-Za-z_][A-Za-z0-9_]*))$")
DEFAULT_VARIABLE = re.compile(r"^\$\{([A-Za-z_][A-Za-z0-9_]*)(:?)([-=+])([^$`'\"\\{}]*)\}$")
# Expansions that the shell splits into words even inside double quotes: "$@", "${@...}", "${a[@]}" (and the
# joined $* forms, read the same way: friction, not a parser).
SPLITTING_VARIABLE = re.compile(r"^\$(?:[@*]|\{[#!]?(?:[@*]|[A-Za-z_][A-Za-z0-9_]*\[[@*]\])[^}]*\})$")
TOKEN_SHORT = re.compile(r"\$(?:[A-Za-z_][A-Za-z0-9_]*|[0-9@*#?$!-])")


def _tokens(text: str) -> Iterator[tuple[bool, str]]:
    """(is an expansion, text) pieces of unquoted or double-quoted text: $NAME, $1, $@, ${...}, $(...), $((...)) and
    backticks are expansions; anything else (a `$` alone too) is literal."""
    index = start = 0
    while index < len(text):
        char = text[index]
        end: int | None = None
        if char == "$" and text.startswith(("${", "$("), index):
            end = _matching(text, index + 1, text[index + 1], "}" if text[index + 1] == "{" else ")")
        elif char == "$" and (match := TOKEN_SHORT.match(text, index)):
            end = match.end() - 1
        elif char == "`":
            found = text.find("`", index + 1)
            end = len(text) - 1 if found < 0 else found
        if end is None:
            index += 1
            continue
        if index > start:
            yield False, text[start:index]
        yield True, text[index:end + 1]
        index = start = end + 1
    if start < len(text):
        yield False, text[start:]


class _Fields:
    """The words one shell word expands to, built part by part."""

    def __init__(self) -> None:
        self.fields: list[str] = []
        self.current: list[str] = []
        self.content = False  # the current word holds quoted or literal text (kept even when empty)

    def text(self, value: str, content: bool = True) -> None:
        self.current.append(value)
        self.content = self.content or content

    def split(self, value: str) -> None:
        pieces = re.split(r"[ \t\n]+", value)
        self.current.append(pieces[0])
        for piece in pieces[1:]:
            self.end()
            self.current.append(piece)

    def end(self) -> list[str]:
        value = "".join(self.current)
        if value or self.content:
            self.fields.append(value)
        self.current, self.content = [], False
        return self.fields


def readings(word: str, variables: dict[str, str], assignment: bool = False) -> tuple[list[str], list[str]]:
    """The words a shell word stands for, read two ways: (kept, elided).

    Quoted and literal text is itself; an unquoted expansion (and "$@", "${a[@]}") the guard can resolve is its
    value, which `kept` leaves whole (zsh) and `elided` splits on whitespace (bash, sh), dropping it when empty. One
    it cannot resolve stays as written in `kept` (a word whose value is unknown: as a program it is refused), and
    in `elided` an unset $NAME is empty and a word made only of such expansions ($1, ${X:-}, "$@", $(...)) is
    dropped, so it cannot shift the words after it. ${NAME:-word} (and :=, :+) with a literal word resolves. An assignment
    word is never split or dropped. Fields of a word that held `$` or a backtick are Expanded."""
    parts = getattr(word, "parts", None)
    if parts is None:
        parts = ((word, "lit"),)
    if len(parts) == 1 and parts[0][1] == "arith":
        return [Arithmetic(word)], [Arithmetic(word)]
    pieces: list[tuple[str, str]] = []  # (kind, text): "text", "quoted", "var", "opaque" (unquoted or splitting)
    for text, kind in parts:
        if kind in ("lit", "num", "proc", "arith"):
            pieces.append(("text", text))
        elif kind == "exp":
            pieces.append(("var", text))
        else:
            tokens = list(_tokens(text))
            if kind == "dq" and not tokens:
                pieces.append(("quoted", ""))  # "" is a word of its own
            for expansion, piece in tokens:
                if not expansion:
                    pieces.append(("text" if kind == "raw" else "quoted", piece))
                elif kind == "dq" and not SPLITTING_VARIABLE.match(piece):
                    pieces.append(("quoted-var", piece))
                else:
                    pieces.append(("var", piece))
    pure = all(kind == "var" for kind, _ in pieces)
    kept, elided = _Fields(), _Fields()
    for kind, text in pieces:
        if kind in ("text", "quoted"):
            kept.text(text)
            elided.text(text)
            continue
        value = _resolve(text, variables)
        if kind == "quoted-var" or assignment:
            known = value if value is not None else text
            kept.text(known)
            elided.text(known if value is not None or not SIMPLE_VARIABLE.match(text) else "")
        elif value is not None and "$" not in value and "`" not in value:
            kept.text(value, content=False)
            elided.split(value)
        else:
            shown = text if value is None else value
            kept.text(shown)
            if not pure and not (value is None and SIMPLE_VARIABLE.match(text)):
                elided.text(shown)  # inside a longer word: the word stays one the guard cannot resolve
    marked = "$" in word or "`" in word
    wrap = (lambda field: Expanded(field)) if marked else (lambda field: field)
    return [wrap(field) for field in kept.end()], [wrap(field) for field in elided.end()]


def _resolve(token: str, variables: dict[str, str]) -> str | None:
    """The value of an expansion token the guard can resolve ($NAME, ${NAME}, ${NAME:-word}, ${NAME:=word} and
    ${NAME:+word} with a literal word, with or without the colon); None for any other."""
    if match := SIMPLE_VARIABLE.match(token):
        return variables.get(match.group(1) or match.group(2))
    if match := DEFAULT_VARIABLE.match(token):
        name, colon, operator, word = match.groups()
        value = variables.get(name)
        if value is not None and "$" in value:
            return None  # a value the guard cannot know: whether it is set or empty is unknown too
        unset = value is None or (bool(colon) and value == "")
        if operator == "+":
            return "" if unset else word
        return word if unset else value
    return None


GLOB = re.compile(r"[*?]|\[(?!\[?$)")  # pathname expansion characters ([ and [[ alone are commands)


def unresolved(word: str) -> bool:
    """A command or path word whose value the guard cannot know: an expansion it could not resolve ($UNSET, $(...),
    backticks, ${X:-...}) or a glob."""
    return "$" in word or "`" in word or bool(GLOB.search(word))
