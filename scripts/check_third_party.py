#!/usr/bin/env python3
"""Validate that every piece of third-party material carries its licence and notice.

The shared skills adapted from upstream need their licence and NOTICE files and a
THIRD_PARTY_NOTICES.md row; every file modified from an Apache-2.0 upstream carries a change
notice in the file itself (section 4(b)).
"""
from __future__ import annotations

import argparse
import sys
from pathlib import Path

NOTICES = "THIRD_PARTY_NOTICES.md"
SHARED_NOTICES = {
    "skills/frontend-design": ("LICENSE.txt", "NOTICE"),
    "skills/modern-python": ("NOTICE",),
}
# Shared files modified from an Apache-2.0 upstream.
SHARED_APACHE_MODIFIED = ("skills/frontend-design/SKILL.md",)
CHANGE_NOTICE = "Modified by the Loomatic project (https://github.com/whirmill/loomatic)"
NOTICE_PREFIXES = ("<!--", "#")


def change_notice_problem(path: Path) -> str | None:
    """None when path opens with a prominent change notice, else what is wrong.

    The notice is the first non-empty line after any YAML frontmatter or shebang: an HTML
    comment in Markdown, a # comment elsewhere, naming CHANGE_NOTICE.
    """
    try:
        lines = path.read_text(encoding="utf-8").splitlines()
    except (OSError, UnicodeDecodeError) as error:
        return f"unreadable: {error}"
    index = 0
    if lines and lines[0] == "---":
        closing = next((number for number in range(1, len(lines)) if lines[number] == "---"), None)
        if closing is None:
            return "unterminated YAML frontmatter"
        index = closing + 1
    elif lines and lines[0].startswith("#!"):
        index = 1
    while index < len(lines) and not lines[index].strip():
        index += 1
    first = lines[index] if index < len(lines) else ""
    if not (first.startswith(NOTICE_PREFIXES) and CHANGE_NOTICE in first):
        return f"no '{CHANGE_NOTICE}' change notice at the top (Apache-2.0 section 4(b))"
    return None


def repo_root() -> Path:
    return Path(__file__).resolve().parents[1]


def problems(root: Path) -> list[str]:
    found: list[str] = []
    notices_path = root / NOTICES
    if not notices_path.is_file():
        return [f"{NOTICES} is missing"]
    notices = notices_path.read_text(encoding="utf-8")

    for directory, files in SHARED_NOTICES.items():
        for file_name in files:
            if not (root / directory / file_name).is_file():
                found.append(f"{directory}/{file_name} is missing")
        if f"`{directory}/" not in notices:
            found.append(f"{directory}: no row in {NOTICES}")
    for relative in SHARED_APACHE_MODIFIED:
        problem = change_notice_problem(root / relative)
        if problem:
            found.append(f"{relative}: {problem}")
    return found


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--repo-root", type=Path, default=repo_root())
    args = parser.parse_args()
    found = problems(args.repo_root.resolve())
    for problem in found:
        print(f"[check_third_party] {problem}", file=sys.stderr)
    if found:
        return 1
    print("[check_third_party] Third-party licences and notices are complete")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
