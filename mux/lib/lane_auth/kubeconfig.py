"""The YAML the guard reads: quoted and plain scalars (gh's aliases) and kubeconfigs (current context and
clusters), with no YAML library.
"""
from __future__ import annotations

import json
from pathlib import Path

from .base import Uncheckable


def _quoted(text: str) -> tuple[str, str]:
    """A YAML quoted scalar at the start of text: (its value, the text after it)."""
    quote = text[0]
    index = 1
    value = []
    while index < len(text):
        char = text[index]
        if quote == "'" and char == "'":
            if text[index + 1:index + 2] == "'":  # '' is a quote
                value.append("'")
                index += 2
                continue
            return "".join(value), text[index + 1:]
        if quote == '"' and char == "\\" and index + 1 < len(text):
            escaped = text[index + 1]
            value.append({"n": "\n", "t": "\t", '"': '"', "\\": "\\", "/": "/"}.get(escaped, "\\" + escaped))
            index += 2
            continue
        if quote == '"' and char == '"':
            return "".join(value), text[index + 1:]
        value.append(char)
        index += 1
    raise Uncheckable("a YAML string without its closing quote")


def _scalar(value: str) -> str:
    value = value.strip()
    if value[:1] in ("'", '"'):
        try:
            return _quoted(value)[0]
        except Uncheckable:
            return value
    return value.split(" #", 1)[0].strip()


def _flow_blank(text: str, index: int) -> int:
    """Past the blanks, line breaks and comments at text[index:]."""
    while index < len(text):
        char = text[index]
        if char in " \t\r\n":
            index += 1
        elif char == "#" and (index == 0 or text[index - 1] in " \t\r\n"):
            end = text.find("\n", index)
            index = len(text) if end < 0 else end
        else:
            break
    return index


def _flow(text: str, index: int, depth: int = 0) -> tuple[object, int]:
    """One YAML flow node at text[index:]: a flow mapping or sequence (JSON
    included), a quoted or a one-line plain scalar; (its value, the index past it). What it does not read (an
    anchor, alias, tag, a complex key, a plain scalar over several lines) raises Uncheckable."""
    if depth > 64:
        raise Uncheckable("a YAML flow collection nested too deep")
    index = _flow_blank(text, index)
    if index >= len(text):
        raise Uncheckable("a YAML flow collection without its end")
    char = text[index]
    if char in "{[":
        close = "}" if char == "{" else "]"
        mapping: dict[str, object] = {}
        sequence: list[object] = []
        index += 1
        while True:
            index = _flow_blank(text, index)
            if text[index:index + 1] == close:
                return (mapping if char == "{" else sequence), index + 1
            key, index = _flow(text, index, depth + 1)
            index = _flow_blank(text, index)
            value: object = None
            paired = text[index:index + 1] == ":"
            if paired:
                value, index = _flow(text, index + 1, depth + 1)
                index = _flow_blank(text, index)
            if char == "{" or paired:
                if not isinstance(key, str):
                    raise Uncheckable("a YAML mapping key that is not a string")
                if char == "{":
                    mapping.setdefault(key, value)
                else:
                    sequence.append({key: value})  # a single-pair mapping in a sequence
            else:
                sequence.append(key)
            if text[index:index + 1] == ",":
                index += 1
            elif text[index:index + 1] != close:
                raise Uncheckable("a YAML flow collection the guard does not read")
    if char in "'\"":
        value, rest = _quoted(text[index:])
        return value, len(text) - len(rest)
    if char in "&*!|>?%@`":
        raise Uncheckable("a YAML anchor, alias, tag or block scalar the guard does not read")
    start = index
    while index < len(text):
        char = text[index]
        if char in ",[]{}\r\n" or (char == ":" and text[index + 1:index + 2] in ("", " ", "\t", "\r", "\n", ",", "[",
                                                                             "]", "{", "}")):
            break
        if char == "#" and text[index - 1] in " \t":
            break
        index += 1
    return text[start:index].strip(), index


def _flow_contexts(entries: object, clusters: dict[str, str]) -> None:
    """context name -> cluster from a kubeconfig's `contexts` list (first wins)."""
    for entry in entries if isinstance(entries, list) else []:
        context = entry.get("context") if isinstance(entry, dict) else None
        if isinstance(context, dict) and isinstance(entry.get("name"), str) and isinstance(context.get("cluster"), str):
            clusters.setdefault(entry["name"], context["cluster"])


def read_kubeconfigs(paths: list[str]) -> tuple[str | None, dict[str, str]]:
    """current-context and context -> cluster, merged as kubectl does (first file wins).

    A small reader for kubectl's own block-style YAML, JSON and flow-style YAML (a whole flow document, a flow
    `contexts` value, `- {...}` items, a flow `context: {...}`): names only, never credentials. A flow value
    it cannot read in the contexts, or a whole document it reads neither as JSON nor as flow YAML, is Uncheckable
    (the command is refused as unreadable, never run against an unread context)."""
    current: str | None = None
    clusters: dict[str, str] = {}
    for path in paths:
        try:
            text = Path(path).read_text()
        except (OSError, UnicodeError):
            continue
        if text.lstrip().startswith("{"):  # JSON, or a flow-style YAML document (kubectl reads YAML 1.2)
            try:
                data: object = json.loads(text)
            except ValueError:
                data, end = _flow(text, 0)
                if _flow_blank(text, end) != len(text):
                    raise Uncheckable("a kubeconfig with text after its flow mapping") from None
            if isinstance(data, dict):
                if current is None and isinstance(data.get("current-context"), str) and data["current-context"]:
                    current = data["current-context"]
                _flow_contexts(data.get("contexts"), clusters)
            continue
        lines = text.splitlines(keepends=True)
        starts = [0]
        for line in lines:
            starts.append(starts[-1] + len(line))
        section = None
        item: dict[str, str] = {}

        def flush() -> None:
            if item.get("name") and item.get("cluster"):
                clusters.setdefault(item["name"], item["cluster"])

        def flow_at(number: int, column: int) -> tuple[object, int]:
            """The flow node starting on line `number` at `column`, and the line after the one it ends on."""
            node, end = _flow(text, starts[number] + column)
            last = next(index for index in range(number, len(lines)) if starts[index + 1] >= end
                        or index == len(lines) - 1)
            if _flow_blank(text[:starts[last + 1]], end) != starts[last + 1]:
                raise Uncheckable("a kubeconfig line with text after its flow value")
            return node, last + 1

        number = 0
        while number < len(lines):
            line = lines[number].rstrip("\r\n")
            if not line.strip() or line.lstrip().startswith("#"):
                number += 1
                continue
            if not line[0].isspace() and not line.startswith("-"):
                if section == "contexts":
                    flush()
                    item = {}
                key, _, value = line.partition(":")
                section = key.strip()
                if section == "current-context" and current is None and _scalar(value):
                    current = _scalar(value)
                if value.strip()[:1] in ("{", "["):
                    column = len(key) + 1 + len(value) - len(value.lstrip())
                    try:
                        node, number = flow_at(number, column)
                    except Uncheckable:
                        if section == "contexts":
                            raise
                        number += 1  # another section's value: not the guard's to read
                        continue
                    if section == "contexts":
                        _flow_contexts(node, clusters)
                    continue
                number += 1
                continue
            if section != "contexts":
                number += 1
                continue
            stripped = line.strip()
            column = len(line) - len(line.lstrip())
            if stripped.startswith("- "):
                flush()
                item = {}
                column += 2 + len(stripped[2:]) - len(stripped[2:].lstrip())
                stripped = stripped[2:].strip()
                if stripped.startswith("{"):
                    node, number = flow_at(number, column)
                    _flow_contexts([node], clusters)
                    continue
            key, _, value = stripped.partition(":")
            if value.strip()[:1] in ("{", "["):
                node, number = flow_at(number, column + len(key) + 1 + len(value) - len(value.lstrip()))
                if key == "context" and isinstance(node, dict) and isinstance(node.get("cluster"), str):
                    item.setdefault("cluster", node["cluster"])
                continue
            if key in ("name", "cluster") and _scalar(value):
                item.setdefault(key, _scalar(value))
            number += 1
        if section == "contexts":
            flush()
    return current, clusters
