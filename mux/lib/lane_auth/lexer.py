"""Shell lexing: shell text split into simple commands (lists of words), with the backgrounding `&` found and
nested command lines (substitutions, process substitutions, backticks) lexed as commands of their own.
"""
from __future__ import annotations

import re
from dataclasses import dataclass, field

from .base import MAX_DEPTH, TOO_COMPLEX, UNBALANCED, Uncheckable


@dataclass
class Simple:
    """One simple command: its words, its leading assignments and its working directory."""
    words: list[str]
    env: dict[str, str] = field(default_factory=dict)


def _matching(text: str, start: int, open_char: str, close_char: str) -> int:
    """Index of the close_char balancing text[start] (an open_char), respecting quotes; len(text) if none.

    Heredoc bodies and comments are skipped, so `$(cat <<'EOF'\ndon't\nEOF\n)` closes where the shell closes it.
    """
    depth, index = 0, start
    heredocs: list[tuple[str, bool]] = []
    while index < len(text):
        char = text[index]
        if char == "\\":
            index += 2
            continue
        if char == "\n" and heredocs:
            index += 1
            for delimiter, strip_tabs in heredocs:
                while index < len(text):
                    end = text.find("\n", index)
                    end = len(text) if end < 0 else end
                    line = text[index:end]
                    index = end + 1
                    if (line.lstrip("\t") if strip_tabs else line) == delimiter:
                        break
            heredocs = []
            continue
        if text.startswith("<<", index) and not text.startswith("<<<", index):
            index += 2
            strip_tabs = text.startswith("-", index)
            index += 1 if strip_tabs else 0
            while index < len(text) and text[index] in " \t":
                index += 1
            begin = index
            while index < len(text) and text[index] not in " \t\n;&|()<>":
                index += 1
            heredocs.append((re.sub(r"[\"'\\]", "", text[begin:index]), strip_tabs))
            continue
        if char == "#" and index > start and text[index - 1] in " \t\n;&|(":
            end = text.find("\n", index)
            index = len(text) if end < 0 else end
            continue
        if text.startswith("$'", index):
            index += 2
            while index < len(text) and text[index] != "'":
                index += 2 if text[index] == "\\" else 1
            index += 1
            continue
        if char == "'":
            end = text.find("'", index + 1)
            index = len(text) if end < 0 else end + 1
            continue
        if char == '"':
            index += 1
            while index < len(text) and text[index] != '"':
                index += 2 if text[index] == "\\" else 1
            index += 1
            continue
        if char == open_char:
            depth += 1
        elif char == close_char:
            depth -= 1
            if depth == 0:
                return index
        index += 1
    return len(text)


def _arith_end(text: str, open_index: int) -> int | None:
    """Index of the final `)` of an arithmetic `((...))` whose `((` starts at text[open_index], else None.

    `((...))` (and the `((` of `$((`) is arithmetic only when the inner `(` balances right
    before the final `)`; otherwise, as in `$((cmd &); other)` or `((cmd &) && other)`, it is
    a subshell inside a command substitution or a nested subshell.
    """
    end = _matching(text, open_index + 1, "(", ")")
    if end + 1 < len(text) and text[end + 1] == ")":
        return end + 1
    return None


def _substitutions(text: str, start: int, stop: int) -> list[str]:
    """Bodies of the `$(...)` and backtick substitutions in text[start:stop] (a `${...}` or `$((...))` body).

    Single quotes, `$'...'` and backslash escapes hide substitutions; double quotes do not.
    Bare `&` and other operators are ignored: only the substitution bodies run commands.
    """
    bodies: list[str] = []
    index, in_double = start, False
    while index < stop:
        char = text[index]
        if char == "\\":
            index += 2
        elif not in_double and text.startswith("$'", index):
            index += 2
            while index < stop and text[index] != "'":
                index += 2 if text[index] == "\\" else 1
            index += 1
        elif not in_double and char == "'":
            end = text.find("'", index + 1, stop)
            index = stop if end < 0 else end + 1
        elif char == '"':
            in_double = not in_double
            index += 1
        elif text.startswith("$((", index) and _arith_end(text, index + 1) is not None:
            index += 3  # arithmetic: keep scanning its body for substitutions
        elif text.startswith("$(", index):
            end = _matching(text, index + 1, "(", ")")
            if end >= stop:
                raise Uncheckable(UNBALANCED)
            bodies.append(text[index + 2:end])
            index = end + 1
        elif char == "`":
            end = text.find("`", index + 1, stop)
            if end < 0:
                raise Uncheckable(UNBALANCED)
            bodies.append(text[index + 1:end])
            index = end + 1
        else:
            index += 1
    return bodies


class Word(str):
    """A word as the lexer read it, with how each part of it was quoted: `parts` holds (text, kind) pairs, kind
    "raw" (unquoted text: may hold $NAME, $1 or $@ and glob characters), "lit" (single-quoted, $'...' decoded,
    or escaped: literal), "dq" (double-quoted, escapes resolved: $NAME and the like expand, unsplit), "exp" (an
    unquoted ${...}, $(...) or backtick), "num" ($((...)): one number), "proc" (<(...)/>(...): one path) or
    "arith" (an arithmetic command ((...))). Guard.readings expands it as the shell would."""
    parts: tuple[tuple[str, str], ...] = ()


def _word(parts: list[tuple[str, str]]) -> Word:
    merged: list[tuple[str, str]] = []
    for text, kind in parts:
        if merged and merged[-1][1] == kind and kind in ("raw", "lit", "dq"):
            merged[-1] = (merged[-1][0] + text, kind)
        else:
            merged.append((text, kind))
    word = Word("".join(text for text, _ in merged))
    word.parts = tuple(merged)
    return word


def _plain(word: str) -> bool:
    """An unquoted literal word (a reserved word such as case, in or esac counts only so)."""
    parts = getattr(word, "parts", None)
    return parts is not None and all(kind == "raw" for _, kind in parts) and "$" not in word


ANSI_C_ESCAPES = {"a": "\a", "b": "\b", "e": "\x1b", "E": "\x1b", "f": "\f", "n": "\n", "r": "\r", "t": "\t",
                  "v": "\v", "\\": "\\", "'": "'", '"': '"', "?": "?"}


def _ansi_c(text: str, index: int) -> tuple[str, int]:
    """The value of the $'...' string whose body starts at text[index] (bash's escapes: \\n, \\t, \\xHH, \\uHHHH,
    \\NNN octal, \\cX, ...; another escape stays as written) and the index after its closing quote. A NUL byte
    (bash ends the string there, zsh keeps it) is Uncheckable."""
    out: list[str] = []
    size = len(text)
    while index < size and text[index] != "'":
        if text[index] != "\\" or index + 1 >= size:
            out.append(text[index])
            index += 1
            continue
        letter = text[index + 1]
        if letter in ANSI_C_ESCAPES:
            out.append(ANSI_C_ESCAPES[letter])
            index += 2
        elif letter in "01234567":
            digits = re.match(r"[0-7]{1,3}", text[index + 1:index + 4])
            assert digits is not None
            out.append(chr(int(digits.group(), 8) & 0xFF))
            index += 1 + len(digits.group())
        elif letter in "xuU":
            width = {"x": 2, "u": 4, "U": 8}[letter]
            digits = re.match(rf"[0-9a-fA-F]{{1,{width}}}", text[index + 2:index + 2 + width])
            if digits is None:
                out.append(text[index:index + 2])
                index += 2
                continue
            try:
                out.append(chr(int(digits.group(), 16)))
            except (ValueError, OverflowError):
                raise Uncheckable("a $'...' escape the guard cannot decode") from None
            index += 2 + len(digits.group())
        elif letter == "c" and index + 2 < size and text[index + 2] != "'":
            out.append(chr(ord(text[index + 2].upper()) ^ 0x40))
            index += 3
        else:
            out.append(text[index:index + 2])
            index += 2
    if index >= size:
        raise Uncheckable(UNBALANCED)
    value = "".join(out)
    if "\0" in value:
        raise Uncheckable("a $'...' string with a NUL byte")
    return value, index + 1


CASE_SEPARATORS = (";;", ";&", ";;&")


def _lex(text: str, depth: int = 0) -> tuple[list[list[str]], bool]:
    """Split shell text into simple commands (lists of words) and whether backgrounding `&` occurs.

    Operators (; & | && || |& ;& ;;& newline parentheses) end a command; quotes and
    escapes are resolved (each word is a Word that keeps how its parts were quoted, $'...' decoded); redirections
    (&>, &>>, >&N, <&N, >&-, <&-, etc.) and their targets are dropped without counting as backgrounding `&`;
    heredoc bodies are skipped; $(...), backtick and <(...)/ >(...) bodies are lexed too (propagating any
    nested backgrounding `&`) and added as commands of their own, including those inside
    ${...} and arithmetic $((...))/((...)) (whose own bare `&` is not backgrounding);
    `$((cmd &); other)` is a command substitution, not arithmetic. The patterns of a `case` (`a|b)`, `*)`) are
    no commands: dropped (their substitutions still lexed); an operator or redirection among them, or a case left
    open, is Uncheckable. Not a full shell
    parser: enough to find the program, its words and backgrounding `&`. Fails closed: an
    unterminated quote, backtick or substitution, or nesting past MAX_DEPTH, raises Uncheckable.
    """
    commands: list[list[str]] = []
    words: list[str] = []
    word: list[tuple[str, str]] | None = None
    heredocs: list[tuple[str, bool]] = []
    skip_target = False
    has_bg = False
    # Open case commands, innermost last: [state, words]: "head" (`case WORD in`, words read), "pattern" (pattern
    # words read since `in` or a `;;`) or "body".
    cases: list[list] = []
    index, size = 0, len(text)

    def nested(body: str) -> None:
        nonlocal has_bg
        if depth + 1 >= MAX_DEPTH:
            raise Uncheckable(TOO_COMPLEX)
        sub_commands, sub_bg = _lex(body, depth + 1)
        commands.extend(sub_commands)
        if sub_bg:
            has_bg = True

    def at_start() -> bool:
        return all(_plain(earlier) and earlier in RESERVED for earlier in words)

    def end_word() -> None:
        nonlocal word, skip_target
        if word is None:
            return
        done, word = _word(word), None
        if skip_target:
            skip_target = False
            return
        case = cases[-1] if cases else None
        if case and case[0] == "pattern":
            if any(kind == "arith" for _, kind in done.parts):
                raise Uncheckable("a case pattern the guard does not read")
            if case[1] == 0 and _plain(done) and done == "esac":
                cases.pop()
                words.append(done)  # a reserved word: skipped, and anything after it is still read
            else:
                case[1] += 1  # a pattern: no command
            return
        if case and case[0] == "head":
            case[1] += 1
            if case[1] == 2:
                if not (_plain(done) and done == "in"):
                    raise Uncheckable("a case command the guard does not read")
                case[0], case[1] = "pattern", 0
            words.append(done)
            return
        if _plain(done) and at_start():
            if done == "case":
                cases.append(["head", 0])
            elif done == "esac" and case:
                cases.pop()
        words.append(done)

    def end_command() -> None:
        nonlocal words
        end_word()
        if words:
            commands.append(words)
        words = []

    def case_operator(operator: str) -> bool:
        """Whether a case consumes the operator (a pattern separator); raises for one no case allows there."""
        if not cases:
            return False
        end_word()  # a pattern `esac` closes the case
        if not cases:
            return False
        case = cases[-1]
        if case[0] == "pattern":
            if operator == "|" or (operator in ("(", "\n") and case[1] == 0):
                return True
            if operator == ")" and case[1]:
                case[0], case[1] = "body", 0
                return False
            raise Uncheckable("a case pattern the guard does not read")
        if case[0] == "head":
            if operator == "\n":
                return True
            raise Uncheckable("a case command the guard does not read")
        if operator in CASE_SEPARATORS:
            case[0], case[1] = "pattern", 0
        return False

    def add(chars: str, kind: str = "raw") -> None:
        nonlocal word
        if word is None:
            word = []
        word.append((chars, kind))

    while index < size:
        char = text[index]
        if char == "\\":
            if index + 1 < size and text[index + 1] == "\n":
                index += 2
                continue
            add(text[index + 1:index + 2], "lit")
            index += 2
        elif char == "'":
            end = text.find("'", index + 1)
            if end < 0:
                raise Uncheckable(UNBALANCED)
            add(text[index + 1:end], "lit")
            index = end + 1
        elif char == '"':
            index += 1
            add("", "dq")  # "" is a word of its own, even when empty
            while index < size and text[index] != '"':
                if text[index] == "\\" and index + 1 < size and text[index + 1] in '$`"\\\n':
                    if text[index + 1] != "\n":
                        add(text[index + 1], "lit")
                    index += 2
                elif text.startswith("$(", index) and _arith_end(text, index + 1) is None:
                    end = _matching(text, index + 1, "(", ")")
                    if end >= size:
                        raise Uncheckable(UNBALANCED)
                    nested(text[index + 2:end])
                    add(text[index:end + 1], "dq")
                    index = end + 1
                elif text[index] == "`":
                    end = text.find("`", index + 1)
                    if end < 0:
                        raise Uncheckable(UNBALANCED)
                    nested(text[index + 1:end])
                    add(text[index:end + 1], "dq")
                    index = end + 1
                else:
                    add(text[index], "dq")
                    index += 1
            if index >= size:
                raise Uncheckable(UNBALANCED)
            index += 1
        elif text.startswith("$'", index):
            value, index = _ansi_c(text, index + 2)
            add(value, "lit")
        elif text.startswith("${", index):
            end = _matching(text, index + 1, "{", "}")
            if end >= size:
                raise Uncheckable(UNBALANCED)
            for body in _substitutions(text, index + 2, end):
                nested(body)
            add(text[index:end + 1], "exp")
            index = end + 1
        elif text.startswith("$((", index) and (end := _arith_end(text, index + 1)) is not None:
            for body in _substitutions(text, index + 3, end - 1):
                nested(body)
            add(text[index:end + 1], "num")
            index = end + 1
        elif text.startswith("$(", index):
            end = _matching(text, index + 1, "(", ")")
            if end >= size:
                raise Uncheckable(UNBALANCED)
            nested(text[index + 2:end])
            add(text[index:end + 1], "exp")
            index = end + 1
        elif word is None and text.startswith("((", index):
            end = _arith_end(text, index)
            if end is not None:
                for body in _substitutions(text, index + 2, end - 1):
                    nested(body)
                add(text[index:end + 1], "arith")
                index = end + 1
            else:
                if not case_operator("("):
                    end_command()
                index += 1
        elif char == "`":
            end = text.find("`", index + 1)
            if end < 0:
                raise Uncheckable(UNBALANCED)
            nested(text[index + 1:end])
            add(text[index:end + 1], "exp")
            index = end + 1
        elif text.startswith(("<(", ">("), index):
            end = _matching(text, index + 1, "(", ")")
            if end >= size:
                raise Uncheckable(UNBALANCED)
            nested(text[index + 2:end])
            add(text[index:end + 1], "proc")
            index = end + 1
        elif char == "#" and word is None:
            end = text.find("\n", index)
            index = size if end < 0 else end
        elif char in " \t":
            end_word()
            index += 1
        elif char == "\n":
            if case_operator("\n"):
                index += 1
                continue
            end_command()
            index += 1
            for delimiter, strip_tabs in heredocs:
                while index < size:
                    end = text.find("\n", index)
                    end = size if end < 0 else end
                    line = text[index:end]
                    index = end + 1
                    if (line.lstrip("\t") if strip_tabs else line) == delimiter:
                        break
            heredocs = []
        elif text.startswith("&>", index):
            case_operator("&>")
            end_word()
            index += 3 if text.startswith("&>>", index) else 2
            skip_target = True
        elif text.startswith("&&", index):
            case_operator("&&")
            end_command()
            index += 2
        elif text.startswith(("||", "|&", ";;&", ";&", ";;"), index):
            operator = next(op for op in (";;&", "||", "|&", ";&", ";;") if text.startswith(op, index))
            case_operator(operator)
            end_command()
            index += len(operator)
        elif char == "&":
            case_operator("&")
            end_command()
            has_bg = True
            index += 1
        elif char in ";|()":
            if not case_operator(char):
                end_command()
            index += 1
        elif char in "<>":
            if word is not None and "".join(chars for chars, _ in word).isdigit():
                word = None  # a file descriptor number such as the 2 of 2>&1
            case_operator(char)
            end_word()
            if text.startswith("<<<", index):
                index += 3
                skip_target = True
                continue
            if text.startswith("<<", index):
                index += 2
                strip_tabs = text.startswith("-", index)
                index += 1 if strip_tabs else 0
                while index < size and text[index] in " \t":
                    index += 1
                start = index
                while index < size and text[index] not in " \t\n;&|()<>":
                    index += 1
                heredocs.append((re.sub(r"[\"'\\]", "", text[start:index]), strip_tabs))
                continue
            if text.startswith((">&", "<&"), index):
                index += 2
                if index < size and (text[index].isdigit() or text[index] == "-"):
                    while index < size and (text[index].isdigit() or text[index] == "-"):
                        index += 1
                    continue  # >&2, <&-: the target is a descriptor, already consumed
                skip_target = True
                continue
            if text.startswith((">>", ">|", "<>"), index):
                index += 2
                skip_target = True
                continue
            index += 1
            skip_target = True
        else:
            add(char)
            index += 1
    end_command()
    if cases:
        raise Uncheckable(UNBALANCED)
    return commands, has_bg


def lex(text: str, depth: int = 0) -> list[list[str]]:
    """Split shell text into simple commands (lists of words)."""
    return _lex(text, depth)[0]


# Reserved words that may stand before a command in the same simple command as the lexer splits it.
RESERVED = {"{", "}", "!", "if", "then", "else", "elif", "fi", "do", "done", "while", "until", "esac", "coproc",
            "always", "select"}
