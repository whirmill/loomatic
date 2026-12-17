#!/usr/bin/env python3
"""Repository Markdown links stay valid without depending on a renderer or network."""
from __future__ import annotations

import re
from pathlib import Path
from urllib.parse import unquote, urlsplit


ROOT = Path(__file__).resolve().parents[2]
MARKDOWN_SOURCES = (
    *(ROOT / "docs").glob("*.md"),
    ROOT / "README.md",
    ROOT / "AGENTS.md",
    ROOT / "CONTRIBUTING.md",
    *(ROOT / "skills").glob("**/*.md"),
    *(ROOT / "tools").glob("*/README.md"),
    *(ROOT / "pi-packages").glob("*/README.md"),
)
# This package's README documents its installed location, where ../../../../../docs is meaningful.  It is frozen for
# stage 16, so do not turn those installed-path links into repository-relative links in this change (#139).
FROZEN_SOURCES = frozenset({ROOT / "pi-packages/pi-loomatic-core/README.md"})
FENCE_RE = re.compile(r"^\s*(`{3,}|~{3,})")
HEADING_RE = re.compile(r"^ {0,3}#{1,6}[ \t]+(.*?)[ \t]*#*[ \t]*$")
EXPLICIT_ANCHOR_RE = re.compile(r"<a\b[^>]*\b(?:id|name)\s*=\s*([\"'])(.*?)\1", re.IGNORECASE)


def markdown_sources() -> list[Path]:
    """Return the checked Markdown, excluding stage-16-frozen installed-location documentation."""
    return sorted(path for path in MARKDOWN_SOURCES if path.is_file() and path not in FROZEN_SOURCES)


def without_fenced_code(text: str) -> str:
    """Remove fenced blocks; their Markdown syntax is not rendered as prose."""
    kept: list[str] = []
    fence: str | None = None
    for line in text.splitlines():
        match = FENCE_RE.match(line)
        if fence is not None:
            if match and match.group(1)[0] == fence[0] and len(match.group(1)) >= len(fence):
                fence = None
            continue
        if match:
            fence = match.group(1)
            continue
        kept.append(line)
    return "\n".join(kept)


def without_inline_code(line: str) -> str:
    """Remove inline code spans before looking for rendered Markdown links."""
    return re.sub(r"(`+).*?\1", "", line)


def github_slug(heading: str) -> str:
    """Apply GitHub's heading-id rule used by this repository's links."""
    plain = re.sub(r"<[^>]+>", "", heading)
    plain = re.sub(r"[\[\]`*_~]", "", plain).lower()
    plain = re.sub(r"[^\w\s-]", "", plain)
    return re.sub(r"\s+", "-", plain.strip())


def anchors(path: Path) -> set[str]:
    """Return GitHub heading IDs and explicit HTML anchors in one Markdown file."""
    found: set[str] = set()
    counts: dict[str, int] = {}
    for line in without_fenced_code(path.read_text(encoding="utf-8")).splitlines():
        heading = HEADING_RE.match(re.sub(r"(`+)(.*?)\1", r"\2", line))
        if heading:
            slug = github_slug(heading.group(1))
            if slug:
                duplicate = counts.get(slug, 0)
                found.add(f"{slug}-{duplicate}" if duplicate else slug)
                counts[slug] = duplicate + 1
        found.update(unquote(value) for _, value in EXPLICIT_ANCHOR_RE.findall(line))
    return found


def inline_links(line: str) -> list[str]:
    """Return destinations in Markdown inline links, including images and nested URL parentheses."""
    links: list[str] = []
    index = 0
    while index < len(line):
        start = line.find("](", index)
        if start < 0:
            break
        cursor = start + 2
        depth = 1
        while cursor < len(line) and depth:
            if line[cursor] == "(":
                depth += 1
            elif line[cursor] == ")":
                depth -= 1
            cursor += 1
        if depth == 0:
            destination = line[start + 2 : cursor - 1].strip()
            if destination.startswith("<") and ">" in destination:
                destination = destination[1 : destination.index(">")]
            else:
                destination = destination.split(maxsplit=1)[0]
            links.append(destination)
            index = cursor
        else:
            index = start + 2
    return links


def link_errors(source: Path) -> list[str]:
    """Return source:line -> target diagnostics for broken relative links and anchors."""
    errors: list[str] = []
    relative = source.relative_to(ROOT).as_posix()
    for lineno, line in enumerate(without_fenced_code(source.read_text(encoding="utf-8")).splitlines(), start=1):
        for destination in inline_links(without_inline_code(line)):
            parsed = urlsplit(destination)
            if parsed.scheme in {"http", "https", "mailto"} or destination.startswith("//"):
                continue
            target_name = unquote(parsed.path)
            if target_name.startswith("/"):
                continue
            target = (source.parent / target_name).resolve() if target_name else source
            target_label = destination or "#self"
            if not target.exists():
                errors.append(f"{relative}:{lineno} -> {target_label}: target does not exist")
                continue
            if parsed.fragment and unquote(parsed.fragment) not in anchors(target):
                errors.append(f"{relative}:{lineno} -> {target_label}: anchor does not exist")
    return errors


def test_every_relative_markdown_link_and_anchor_resolves() -> None:
    errors = [error for source in markdown_sources() for error in link_errors(source)]
    assert not errors, "\n".join(errors)
