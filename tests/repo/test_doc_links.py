#!/usr/bin/env python3
"""Repository Markdown links stay valid without depending on a renderer or network.

The checker reads the Markdown sources of ``SOURCE_GLOBS`` and checks every inline link or image (``[text](dest)``,
``![alt](dest)``) and every reference definition (``[label]: dest``) whose destination is relative: the target must exist
inside the repository, and a fragment must name an anchor of the target.

- Anchors of a Markdown target (``.md``, ``.markdown``): ATX headings slugged as github-slugger does (the rendered text,
  lower-cased, every character other than a word character, ``-`` or a space dropped, each space turned into ``-``, a
  repeated slug suffixed ``-1``, ``-2``... skipping a suffix another heading already took) and ``<a id|name="...">``.
- A fragment on any other file: ``#L<n>`` or ``#L<n>-L<m>`` (GitHub's line anchors) is accepted when the lines exist in the
  file; any other fragment there, and any fragment on a directory, is an error.
- Errors: an empty destination, a target outside the repository, a missing target, a missing anchor.
- Not checked: ``http``, ``https`` and ``mailto`` URLs, scheme-relative ``//`` URLs, absolute ``/`` paths.

Known limits (CommonMark constructs the repository does not use; extend the checker if it starts to):
- Fences open at any indentation (so fences inside list items are code) and close on a fence of the same character, at
  least as long, with nothing after it; a backtick fence whose info string has a backtick is no fence. Indented (four
  space) code blocks and raw HTML blocks are read as prose.
- Code spans and links are matched within a paragraph (consecutive non-blank lines), so a stray backtick in one list
  item can pair with one in the next item when no blank line separates them.
- ``[text](dest)`` is a link wherever an unescaped ``[`` balances the ``]``, as CommonMark says: ``arr[0](arg)`` is a
  link to ``arg``. Reference uses (``[text][label]``) are not checked against the definitions; the definitions are.
- Links in raw HTML (``<a href>``, ``<img src>``) and anchors of setext headings (``Title`` over ``===``) are not read.
- Heading text: inline links, images, HTML tags, entities, backslash escapes and emphasis markers reduce to their text;
  an ``_`` inside a word stays, one at a word's edge is read as emphasis. Python's ``\\w`` stands for JavaScript's
  ``\\p{Word}``; they differ only on rare Unicode marks and connector punctuation.
"""
from __future__ import annotations

import html
import os
import re
from pathlib import Path
from urllib.parse import unquote, urlsplit

import pytest


ROOT = Path(__file__).resolve().parents[2]
SOURCE_GLOBS = (
    "docs/**/*.md",
    "README.md",
    "AGENTS.md",
    "CONTRIBUTING.md",
    "skills/**/*.md",
    "tools/**/README.md",
    "pi-packages/*/README.md",
)
# Excluded only while the stage 13 canary freezes this package (#139): its two links to ../../../../../docs/mux.md#mux-job
# and ../../../../../docs/notify.md are stale, written for its location before the move to pi-packages (#174, 7d37c4cf).
# Fix needed once the package is editable: ../../docs/mux.md#mux-job and ../../docs/notify.md, then drop this exclusion.
FROZEN_SOURCES = frozenset({"pi-packages/pi-loomatic-core/README.md"})
SKIPPED_DIRECTORIES = frozenset({"node_modules"})
MARKDOWN_SUFFIXES = frozenset({".md", ".markdown"})
EXTERNAL_SCHEMES = frozenset({"http", "https", "mailto"})
FENCE_RE = re.compile(r"^[ \t]*(`{3,}|~{3,})(.*)$")
HEADING_RE = re.compile(r"^ {0,3}(#{1,6})(?:[ \t]+(.*?))?(?:[ \t]+#+)?[ \t]*$")
EXPLICIT_ANCHOR_RE = re.compile(r"<a\b[^>]*\b(?:id|name)\s*=\s*([\"'])(.*?)\1", re.IGNORECASE)
REFERENCE_DEFINITION_RE = re.compile(r"^ {0,3}\[((?:[^\]\\]|\\.)+)\]:(.*)$")
LINE_FRAGMENT_RE = re.compile(r"L(\d+)(?:-L(\d+))?")
ESCAPED_RE = re.compile(r"\\([!-/:-@\[-`{-~])")
ESCAPED_UNDERSCORE = "\ue000"


def markdown_sources() -> list[Path]:
    """Return the checked Markdown under ROOT, excluding the frozen sources and vendored or hidden directories."""
    found = {path for pattern in SOURCE_GLOBS for path in ROOT.glob(pattern) if path.is_file()}
    return sorted(
        path
        for path in found
        if path.relative_to(ROOT).as_posix() not in FROZEN_SOURCES
        and not any(part in SKIPPED_DIRECTORIES or part.startswith(".") for part in path.relative_to(ROOT).parts[:-1])
    )


def without_fenced_code(text: str) -> str:
    """Blank fenced blocks, keeping one (empty) line per original line so line numbers stay exact."""
    lines = text.splitlines()
    fence: str | None = None
    for index, line in enumerate(lines):
        match = FENCE_RE.match(line)
        if fence is None:
            if match and not (match.group(1)[0] == "`" and "`" in match.group(2)):
                fence = match.group(1)
                lines[index] = ""
            continue
        if match and match.group(1)[0] == fence[0] and len(match.group(1)) >= len(fence) and not match.group(2).strip():
            fence = None
        lines[index] = ""
    return "\n".join(lines)


def code_span_segments(text: str) -> list[tuple[bool, str]]:
    """Split text into (is_code, raw) segments; a backtick run opens a span only if a run of equal length closes it."""
    segments: list[tuple[bool, str]] = []
    plain_start = index = 0
    while index < len(text):
        if text[index] == "\\":
            index += 2
            continue
        if text[index] != "`":
            index += 1
            continue
        run_end = index
        while run_end < len(text) and text[run_end] == "`":
            run_end += 1
        closing = re.compile(rf"(?<!`){'`' * (run_end - index)}(?!`)").search(text, run_end)
        if closing is None:
            index = run_end
            continue
        segments.append((False, text[plain_start:index]))
        segments.append((True, text[index : closing.end()]))
        plain_start = index = closing.end()
    segments.append((False, text[plain_start:]))
    return [segment for segment in segments if segment[1]]


def mask_code_spans(text: str) -> str:
    """Replace code spans with spaces, keeping offsets and newlines."""
    return "".join(re.sub(r"[^\n]", " ", raw) if code else raw for code, raw in code_span_segments(text))


def heading_text(heading: str) -> str:
    """Return the rendered text of a heading's inline Markdown."""
    parts: list[str] = []
    for code, raw in code_span_segments(heading):
        if code:
            content = raw.strip("`")
            if len(content) > 1 and content[0] == content[-1] == " " and content.strip():
                content = content[1:-1]
            parts.append(content)
            continue
        plain = ESCAPED_RE.sub(lambda match: ESCAPED_UNDERSCORE if match.group(1) == "_" else match.group(1), raw)
        previous = None
        while previous != plain:
            previous = plain
            plain = re.sub(r"!?\[([^\[\]]*)\](?:\([^()]*\)|\[[^\[\]]*\])", r"\1", plain)
        plain = html.unescape(re.sub(r"<[^>]+>", "", plain))
        plain = re.sub(r"(?<![^\W_])_+|_+(?![^\W_])", "", plain)
        parts.append(plain.replace(ESCAPED_UNDERSCORE, "_"))
    return "".join(parts)


def github_slug(heading: str) -> str:
    """Apply github-slugger's rule to a heading's rendered text (before duplicate suffixes)."""
    return re.sub(r"[^\w\- ]", "", heading_text(heading).lower()).replace(" ", "-")


def anchors(path: Path) -> set[str]:
    """Return GitHub heading IDs and explicit HTML anchors in one Markdown file."""
    found: set[str] = set()
    occurrences: dict[str, int] = {}
    for line in without_fenced_code(path.read_text(encoding="utf-8")).splitlines():
        heading = HEADING_RE.match(line)
        if heading and (slug := github_slug(heading.group(2) or "")):
            unique = slug
            while unique in occurrences:
                occurrences[slug] += 1
                unique = f"{slug}-{occurrences[slug]}"
            occurrences[unique] = 0
            found.add(unique)
        found.update(unquote(value) for _, value in EXPLICIT_ANCHOR_RE.findall(mask_code_spans(line)))
    return found


def escaped(text: str, index: int) -> bool:
    """Whether text[index] follows an odd number of backslashes."""
    backslashes = 0
    while index - backslashes > 0 and text[index - backslashes - 1] == "\\":
        backslashes += 1
    return backslashes % 2 == 1


def has_link_text(text: str, close: int) -> bool:
    """Whether the ``]`` at close balances an unescaped ``[`` before it."""
    depth = 0
    for index in range(close, -1, -1):
        if text[index] in "[]" and not escaped(text, index):
            depth += 1 if text[index] == "]" else -1
            if depth == 0:
                return True
    return False


def skip_space(text: str, index: int) -> int:
    while index < len(text) and text[index] in " \t\n":
        index += 1
    return index


def link_destination(text: str, index: int) -> tuple[str, int] | None:
    """Parse ``dest "title")`` from index; return the destination and the offset after ``)``, or None."""
    index = skip_space(text, index)
    if index < len(text) and text[index] == "<":
        end = text.find(">", index + 1)
        if end < 0 or "\n" in text[index + 1 : end]:
            return None
        destination, index = text[index + 1 : end], end + 1
    else:
        start, depth = index, 0
        while index < len(text) and not text[index].isspace():
            if text[index] == "\\":
                index += 2
                continue
            if text[index] == "(":
                depth += 1
            elif text[index] == ")":
                if depth == 0:
                    break
                depth -= 1
            index += 1
        if depth:
            return None
        destination = text[start:index]
    index = skip_space(text, index)
    if index < len(text) and text[index] in "\"'(":
        closing = ")" if text[index] == "(" else text[index]
        index += 1
        while index < len(text) and text[index] != closing:
            index += 2 if text[index] == "\\" else 1
        if index >= len(text):
            return None
        index = skip_space(text, index + 1)
    if index < len(text) and text[index] == ")":
        return ESCAPED_RE.sub(r"\1", destination), index + 1
    return None


def inline_links(paragraph: str) -> list[tuple[int, str]]:
    """Return (offset, destination) of inline links and images in a paragraph whose code spans are masked."""
    links: list[tuple[int, str]] = []
    index = 0
    while (close := paragraph.find("](", index)) >= 0:
        index = close + 2
        if escaped(paragraph, close) or not has_link_text(paragraph, close):
            continue
        parsed = link_destination(paragraph, close + 2)
        if parsed is not None:
            links.append((close, parsed[0]))
            index = parsed[1]
    return links


def reference_destination(rest: str) -> str:
    if rest.startswith("<"):
        return ESCAPED_RE.sub(r"\1", rest[1:].split(">", 1)[0])
    return ESCAPED_RE.sub(r"\1", rest.split()[0])


def markdown_links(text: str) -> list[tuple[int, str]]:
    """Return (line number, destination) of every inline link, image and reference definition outside code."""
    lines = without_fenced_code(text).split("\n")
    links: list[tuple[int, str]] = []
    start = 0
    while start < len(lines):
        if not lines[start].strip():
            start += 1
            continue
        end = start
        while end < len(lines) and lines[end].strip():
            end += 1
        paragraph = mask_code_spans("\n".join(lines[start:end]))
        links.extend((start + 1 + paragraph.count("\n", 0, offset), dest) for offset, dest in inline_links(paragraph))
        paragraph_lines = paragraph.split("\n")
        for index, line in enumerate(paragraph_lines):
            definition = REFERENCE_DEFINITION_RE.match(line)
            if not definition or definition.group(1).startswith("^"):
                continue
            rest = definition.group(2).strip()
            if not rest and index + 1 < len(paragraph_lines):
                rest = paragraph_lines[index + 1].strip()
            if rest:
                links.append((start + 1 + index, reference_destination(rest)))
        start = end
    return sorted(links)


def destination_error(source: Path, destination: str) -> str | None:
    """Return why a link destination in source is broken, or None."""
    if not destination:
        return "empty link destination"
    parsed = urlsplit(destination)
    if parsed.scheme in EXTERNAL_SCHEMES or destination.startswith("//"):
        return None
    target_name = unquote(parsed.path)
    if target_name.startswith("/"):
        return None
    target = Path(os.path.normpath(source.parent / target_name)) if target_name else source
    if not target.is_relative_to(ROOT):
        return "target escapes the repository"
    if not target.exists():
        return "target does not exist"
    fragment = unquote(parsed.fragment)
    if not fragment:
        return None
    if target.is_dir():
        return "fragment on a directory"
    if target.suffix.lower() in MARKDOWN_SUFFIXES:
        return None if fragment in anchors(target) else "anchor does not exist"
    lines = LINE_FRAGMENT_RE.fullmatch(fragment)
    if lines is None:
        return "fragment on a non-Markdown target (only #L<n> or #L<n>-L<m>)"
    first, last = int(lines.group(1)), int(lines.group(2) or lines.group(1))
    if not 1 <= first <= last <= len(target.read_bytes().splitlines()):
        return "line anchor out of range"
    return None


def link_errors(source: Path) -> list[str]:
    """Return source:line -> target diagnostics for broken relative links and anchors."""
    relative = source.relative_to(ROOT).as_posix()
    return [
        f"{relative}:{lineno} -> {destination or '()'}: {problem}"
        for lineno, destination in markdown_links(source.read_text(encoding="utf-8"))
        if (problem := destination_error(source, destination))
    ]


def test_every_relative_markdown_link_and_anchor_resolves() -> None:
    errors = [error for source in markdown_sources() for error in link_errors(source)]
    assert not errors, "\n".join(errors)


# The checker's own rules, one case per input of the review of #139.


@pytest.fixture
def repo(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> Path:
    root = tmp_path / "repo"
    root.mkdir()
    monkeypatch.setitem(globals(), "ROOT", root)
    return root


def errors_in(root: Path, text: str, name: str = "a.md") -> list[str]:
    source = root / name
    source.parent.mkdir(parents=True, exist_ok=True)
    source.write_text(text, encoding="utf-8")
    return link_errors(source)


@pytest.mark.parametrize(
    ("heading", "anchor", "wrong"),
    [
        ("## `lane_wait`", "lane_wait", "lanewait"),
        ("### Orchestrator and lanes (`pi_aliases`)", "orchestrator-and-lanes-pi_aliases", "orchestrator-and-lanes-pialiases"),
        ("## Foo & Bar", "foo--bar", "foo-bar"),
        ("## Install / sync", "install--sync", "install-sync"),
        ("## Foo 🚀 Bar", "foo--bar", "foo-bar"),
        ("## 🚀 Launch", "-launch", "launch"),
        ("## See [docs](b.md)", "see-docs", "see-docsbmd"),
        ("## ![logo](b.md) Name", "logo-name", "logob.md-name"),
        ("## <span>Tagged</span> heading", "tagged-heading", "spantaggedspan-heading"),
        ("## _Note_ on **bold**", "note-on-bold", "_note_-on-bold"),
        ("## C# ##", "c", "c-"),
    ],
)
def test_heading_anchor_follows_github_slugs(repo: Path, heading: str, anchor: str, wrong: str) -> None:
    (repo / "b.md").write_text("", encoding="utf-8")
    text = f"{heading}\n\n[ok](#{anchor})\n[wrong](#{wrong})\n"
    assert errors_in(repo, text) == [f"a.md:4 -> #{wrong}: anchor does not exist"]


def test_line_numbers_survive_fenced_code(repo: Path) -> None:
    text = "```sh\necho 1\necho 2\necho 3\n```\n[broken](missing.md)\n"
    assert errors_in(repo, text) == ["a.md:6 -> missing.md: target does not exist"]


def test_empty_destination_is_reported(repo: Path) -> None:
    assert errors_in(repo, "[empty]() and [angle](<>)\n") == [
        "a.md:1 -> (): empty link destination",
        "a.md:1 -> (): empty link destination",
    ]


def test_fragment_on_directory_is_reported(repo: Path) -> None:
    (repo / "sub").mkdir()
    assert errors_in(repo, "[sub](sub/) [readme](sub/#readme)\n") == [
        "a.md:1 -> sub/#readme: fragment on a directory"
    ]


def test_fragment_on_binary_file_is_reported(repo: Path) -> None:
    (repo / "img.png").write_bytes(b"\x89PNG\r\n\x1a\n\xff\xfe")
    assert errors_in(repo, "![img](img.png) [top](img.png#top)\n") == [
        "a.md:1 -> img.png#top: fragment on a non-Markdown target (only #L<n> or #L<n>-L<m>)"
    ]


def test_line_anchors_on_non_markdown_files(repo: Path) -> None:
    (repo / "foo.py").write_text("# comment\nx = 1\n", encoding="utf-8")
    text = "[a](foo.py#L1) [b](foo.py#L1-L2)\n[c](foo.py#L3)\n[d](foo.py#comment)\n"
    assert errors_in(repo, text) == [
        "a.md:2 -> foo.py#L3: line anchor out of range",
        "a.md:3 -> foo.py#comment: fragment on a non-Markdown target (only #L<n> or #L<n>-L<m>)",
    ]


def test_reference_definitions_are_checked(repo: Path) -> None:
    (repo / "ok.md").write_text("# Top\n", encoding="utf-8")
    text = (
        "See [guide][g], [missing][] and [fine][f].[^1]\n\n"
        "[g]: missing.md\n[missing]: <nope.md> \"title\"\n[f]: ok.md#top\n[^1]: a footnote, not a link\n"
    )
    assert errors_in(repo, text) == [
        "a.md:3 -> missing.md: target does not exist",
        "a.md:4 -> nope.md: target does not exist",
    ]


def test_target_outside_the_repository_is_an_error(repo: Path) -> None:
    (repo.parent / "outside.md").write_text("# Outside\n", encoding="utf-8")
    assert errors_in(repo, "[out](../../outside.md)\n", "docs/a.md") == [
        "docs/a.md:1 -> ../../outside.md: target escapes the repository"
    ]


def test_nested_tool_readmes_and_docs_are_sources(repo: Path) -> None:
    for name in (
        "docs/a.md",
        "docs/sub/b.md",
        "tools/gpu/README.md",
        "tools/gpu/catalog/README.md",
        "tools/gpu/node_modules/x/README.md",
        "pi-packages/pi-loomatic-core/README.md",
    ):
        (repo / name).parent.mkdir(parents=True, exist_ok=True)
        (repo / name).write_text("", encoding="utf-8")
    assert [path.relative_to(repo).as_posix() for path in markdown_sources()] == [
        "docs/a.md",
        "docs/sub/b.md",
        "tools/gpu/README.md",
        "tools/gpu/catalog/README.md",
    ]


@pytest.mark.parametrize(
    ("text", "expected"),
    [
        ("```inline `code` ```\n\n[broken](missing.md)\n", ["a.md:3 -> missing.md: target does not exist"]),
        ("```markdown\n```sh\n# [example](not-real.md)\n```\n````\n", []),
        ("````markdown\n```sh\n# [example](not-real.md)\n```\n````\n", []),
        ("Run `foo\n[not-a-link](missing.md)` now.\n", []),
        ("Literal \\` [broken](missing.md) and \\` end.\n", ["a.md:1 -> missing.md: target does not exist"]),
    ],
)
def test_fences_and_code_spans(repo: Path, text: str, expected: list[str]) -> None:
    assert errors_in(repo, text) == expected


@pytest.mark.parametrize(
    ("text", "expected"),
    [
        ('[broken](missing.md "see (note")\n', ["a.md:1 -> missing.md: target does not exist"]),
        ("[broken](<missing).md>)\n", ["a.md:1 -> missing).md: target does not exist"]),
        ("[broken](\nmissing.md\n)\n", ["a.md:1 -> missing.md: target does not exist"]),
        ("[a\nb](missing.md)\n", ["a.md:2 -> missing.md: target does not exist"]),
        ("Prose ends a parenthesis](missing.md) without brackets.\n", []),
        ("Escaped \\[text](missing.md) is no link.\n", []),
        ("[ok](b.md 'title') [ok](b%20c.md?plain=1#top) ![ok](b.md) [ok](foo(1).md)\n", []),
    ],
)
def test_inline_link_destinations(repo: Path, text: str, expected: list[str]) -> None:
    (repo / "b.md").write_text("", encoding="utf-8")
    (repo / "b c.md").write_text("# Top\n", encoding="utf-8")
    (repo / "foo(1).md").write_text("", encoding="utf-8")
    assert errors_in(repo, text) == expected


@pytest.mark.parametrize(
    ("text", "anchor", "valid"),
    [
        ("`# fake heading`\n", "fake-heading", False),
        ('Use `<a id="fake"></a>` here.\n', "fake", False),
        ('<a id="real"></a>\n', "real", True),
        ("## Foo\n## Foo 1\n## Foo\n", "foo-2", True),
        ("```\n# Not a heading\n```\n", "not-a-heading", False),
    ],
)
def test_anchor_extraction(repo: Path, text: str, anchor: str, valid: bool) -> None:
    (repo / "b.md").write_text(text, encoding="utf-8")
    expected = [] if valid else [f"a.md:1 -> b.md#{anchor}: anchor does not exist"]
    assert errors_in(repo, f"[x](b.md#{anchor})\n") == expected
