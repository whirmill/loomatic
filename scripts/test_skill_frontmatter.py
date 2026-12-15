#!/usr/bin/env python3
"""Every shipped SKILL.md has strict single-line YAML frontmatter that every harness parses identically."""
from __future__ import annotations

import re
import string
import unittest
from pathlib import Path

import skill_selection

ROOT = Path(__file__).resolve().parents[1]
SKILL_GLOBS = (
    "skills/*/SKILL.md",
    "mux/skills/*/SKILL.md",
    "pi/.pi/agent/packages/*/skills/*/SKILL.md",
)
FIELD_RE = re.compile(r"^([A-Za-z0-9_-]+):(?:[ \t]+(.*)|[ \t]*)$")
INLINE_COMMENT_RE = re.compile(r"[ \t]#")
# YAML 1.2 indicator characters that cannot begin an unquoted plain scalar (quotes and block scalars handled separately).
PLAIN_FORBIDDEN_LEADING = frozenset(",[]{}#&*!%@`")
STRING_ONLY_FORBIDDEN_LEADING = frozenset("?:-~")
YAML_NON_STRING_LITERALS = frozenset({"~", "null", "Null", "NULL", "true", "True", "TRUE", "false", "False", "FALSE"})
SIMPLE_ESCAPES = {
    "0": "\0",
    "a": "\a",
    "b": "\b",
    "t": "\t",
    "\t": "\t",
    "n": "\n",
    "v": "\v",
    "f": "\f",
    "r": "\r",
    "e": "\x1b",
    " ": " ",
    '"': '"',
    "/": "/",
    "\\": "\\",
    "N": "\x85",
    "_": "\xa0",
    "L": "\u2028",
    "P": "\u2029",
}
HEX_ESCAPES = {"x": 2, "u": 4, "U": 8}


def shipped_skills(repo: Path) -> list[Path]:
    """Every shipped SKILL.md across the shared, mux, Pi package and selection.toml trees."""
    found: set[Path] = {path for pattern in SKILL_GLOBS for path in repo.glob(pattern)}
    for name in skill_selection.load(repo).every():
        found.add(repo / "skills" / name / "SKILL.md")
    return sorted(found)


def _parse_double_quoted(raw: str, *, key: str, location: str) -> str:
    out: list[str] = []
    i = 1
    while i < len(raw):
        ch = raw[i]
        if ch == '"':
            rest = raw[i + 1 :].strip(" \t")
            if rest:
                raise ValueError(f"{location}: unexpected content after closing quote for {key!r}: {rest!r}")
            return "".join(out)
        if ch == "\\":
            i += 1
            if i >= len(raw):
                raise ValueError(f"{location}: trailing backslash in double-quoted value for {key!r}")
            esc = raw[i]
            if esc in SIMPLE_ESCAPES:
                out.append(SIMPLE_ESCAPES[esc])
            elif esc in HEX_ESCAPES:
                width = HEX_ESCAPES[esc]
                digits = raw[i + 1 : i + 1 + width]
                if len(digits) != width or any(c not in string.hexdigits for c in digits):
                    raise ValueError(f"{location}: invalid \\{esc} escape in double-quoted value for {key!r}")
                out.append(chr(int(digits, 16)))
                i += width
            else:
                raise ValueError(f"{location}: invalid escape '\\{esc}' in double-quoted value for {key!r}")
        else:
            out.append(ch)
        i += 1
    raise ValueError(f"{location}: unterminated double-quoted value for {key!r}")


def _parse_single_quoted(raw: str, *, key: str, location: str) -> str:
    out: list[str] = []
    i = 1
    while i < len(raw):
        ch = raw[i]
        if ch == "'":
            if i + 1 < len(raw) and raw[i + 1] == "'":
                out.append("'")
                i += 2
                continue
            rest = raw[i + 1 :].strip(" \t")
            if rest:
                raise ValueError(f"{location}: unexpected content after closing single quote for {key!r}: {rest!r}")
            return "".join(out)
        out.append(ch)
        i += 1
    raise ValueError(f"{location}: unterminated single-quoted value for {key!r}")


def parse_scalar(raw: str, *, key: str, location: str) -> str:
    """Parse one single-line YAML scalar (plain, single-quoted or double-quoted) strictly."""
    if not raw:
        raise ValueError(f"{location}: empty value for {key!r}")
    if raw[0] == '"':
        return _parse_double_quoted(raw, key=key, location=location)
    if raw[0] == "'":
        return _parse_single_quoted(raw, key=key, location=location)
    if raw[0] in ("|", ">"):
        raise ValueError(f"{location}: block scalar ({raw[0]!r}) is not allowed for {key!r}")
    if raw[0] in PLAIN_FORBIDDEN_LEADING:
        raise ValueError(f"{location}: unquoted {key!r} starts with YAML special character {raw[0]!r}")
    if raw[0] in ("?", ":", "-") and (len(raw) == 1 or raw[1] in (" ", "\t")):
        raise ValueError(f"{location}: unquoted {key!r} starts with YAML indicator {raw[:2]!r}")
    if key in ("name", "description"):
        if raw[0] in STRING_ONLY_FORBIDDEN_LEADING:
            raise ValueError(f"{location}: unquoted {key!r} starts with special character {raw[0]!r}")
        if raw in YAML_NON_STRING_LITERALS:
            raise ValueError(f"{location}: unquoted {key!r} parses as YAML non-string literal {raw!r}; quote or reword")
    if ": " in raw or ":\t" in raw or raw.endswith(":"):
        raise ValueError(
            f"{location}: unquoted {key!r} contains ': ' or trailing ':' (invalid plain YAML scalar; quote or reword)"
        )
    if INLINE_COMMENT_RE.search(raw):
        raise ValueError(
            f"{location}: unquoted {key!r} contains whitespace followed by '#' (starts a YAML comment and truncates it)"
        )
    return raw


def frontmatter_errors(text: str, *, expected_name: str, source: str) -> list[str]:
    """Return every frontmatter error found in a SKILL.md document (empty list when valid)."""
    lines = text.splitlines()
    if not lines or lines[0] != "---":
        return [f"{source}:1: missing opening '---' frontmatter delimiter"]
    try:
        end = lines.index("---", 1)
    except ValueError:
        return [f"{source}: missing closing '---' frontmatter delimiter"]

    errors: list[str] = []
    seen_keys: set[str] = set()
    fields: dict[str, str] = {}

    for lineno, line in enumerate(lines[1:end], start=2):
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        if line[0] in (" ", "\t"):
            errors.append(f"{source}:{lineno}: unexpected indented line in frontmatter (multi-line values are not allowed)")
            continue
        match = FIELD_RE.match(line)
        if match is None:
            errors.append(f"{source}:{lineno}: invalid frontmatter mapping line: {line!r}")
            continue
        key = match.group(1)
        raw = (match.group(2) or "").strip(" \t")
        if key in seen_keys:
            errors.append(f"{source}:{lineno}: duplicate frontmatter key {key!r}")
            continue
        seen_keys.add(key)
        try:
            fields[key] = parse_scalar(raw, key=key, location=f"{source}:{lineno}")
        except ValueError as exc:
            errors.append(str(exc))

    if "name" not in seen_keys:
        errors.append(f"{source}: missing required frontmatter key 'name'")
    elif "name" in fields:
        if not fields["name"].strip():
            errors.append(f"{source}: frontmatter 'name' must be non-empty")
        elif fields["name"] != expected_name:
            errors.append(f"{source}: frontmatter 'name' ({fields['name']!r}) must match directory name {expected_name!r}")

    if "description" not in seen_keys:
        errors.append(f"{source}: missing required frontmatter key 'description'")
    elif "description" in fields and not fields["description"].strip():
        errors.append(f"{source}: frontmatter 'description' must be non-empty")

    return errors


class SkillFrontmatterTests(unittest.TestCase):
    def test_every_shipped_skill_has_valid_frontmatter(self) -> None:
        skills = shipped_skills(ROOT)
        rels = {path.relative_to(ROOT).as_posix() for path in skills}
        expected_roots = {
            "skills/security-audit/SKILL.md",
            "mux/skills/orchestration/SKILL.md",
            "skills/engram-memory/SKILL.md",  # the Pi package installs it from here (#174)
            *(f"skills/{name}/SKILL.md" for name in skill_selection.load(ROOT).every()),
        }
        self.assertTrue(expected_roots <= rels, sorted(expected_roots - rels))

        for skill in skills:
            rel = skill.relative_to(ROOT).as_posix()
            with self.subTest(skill=rel):
                self.assertTrue(skill.is_file(), f"Missing shipped skill file: {rel}")
                errors = frontmatter_errors(
                    skill.read_text(encoding="utf-8"),
                    expected_name=skill.parent.name,
                    source=rel,
                )
                self.assertEqual(errors, [], "\n".join(errors))

    def test_rejects_unquoted_colon_space_trailing_colon_and_inline_comment(self) -> None:
        bad_cases = (
            "---\nname: demo\ndescription: Threat modeling: auth/session\n---\nbody\n",
            "---\nname: demo\ndescription: Threat modeling:\tauth/session\n---\nbody\n",
            "---\nname: demo\ndescription: Ends with a colon:\n---\nbody\n",
            "---\nname: demo\ndescription: Fixes #39 in parser\n---\nbody\n",
            "---\nname: demo: extra\ndescription: Valid.\n---\nbody\n",
            "---\nname: demo\ndescription: Valid.\ncompatibility: Note: requires foo\n---\nbody\n",
        )
        for text in bad_cases:
            with self.subTest(text=text):
                errors = frontmatter_errors(text, expected_name="demo", source="skills/demo/SKILL.md")
                self.assertTrue(errors, f"Expected frontmatter error for {text!r}")

        valid = (
            "---\nname: demo\n"
            "description: Uses https://example.com, v1:2, C# and user's repo.\n"
            "disable-model-invocation: true\n---\nbody\n"
        )
        self.assertEqual(frontmatter_errors(valid, expected_name="demo", source="skills/demo/SKILL.md"), [])

    def test_rejects_leading_special_characters_block_scalars_and_non_strings(self) -> None:
        bad_descriptions = (
            "[bracketed]",
            "{mapped: yes}",
            ",comma",
            "#comment",
            "&anchor text",
            "*alias",
            "!tag text",
            "| literal",
            "> folded",
            "%directive",
            "@reserved",
            "`backtick",
            "- bullet",
            "-hyphen",
            "? question",
            ":colon",
            "~",
            "~tilde",
            "null",
            "true",
            "false",
        )
        for value in bad_descriptions:
            with self.subTest(value=value):
                text = f"---\nname: demo\ndescription: {value}\n---\nbody\n"
                errors = frontmatter_errors(text, expected_name="demo", source="skills/demo/SKILL.md")
                self.assertTrue(errors, f"Expected rejection for description: {value!r}")

        for bad_name in ("*demo", "@demo", "[demo]", "-demo", "null"):
            with self.subTest(bad_name=bad_name):
                text = f"---\nname: {bad_name}\ndescription: Valid description.\n---\nbody\n"
                errors = frontmatter_errors(text, expected_name=bad_name, source="skills/demo/SKILL.md")
                self.assertTrue(errors, f"Expected rejection for name: {bad_name!r}")

        indented = "---\nname: demo\ndescription: First line\n  continuation\n---\nbody\n"
        self.assertTrue(frontmatter_errors(indented, expected_name="demo", source="skills/demo/SKILL.md"))

    def test_accepts_quoted_scalars_and_rejects_malformed_quotes(self) -> None:
        good_cases = (
            '---\nname: "demo"\ndescription: "Threat modeling: auth/session #1 (\\"strict\\")"\n---\nbody\n',
            "---\nname: 'demo'\ndescription: 'Threat modeling: user''s auth/session #1'\n---\nbody\n",
        )
        for text in good_cases:
            with self.subTest(text=text):
                self.assertEqual(frontmatter_errors(text, expected_name="demo", source="skills/demo/SKILL.md"), [])

        bad_cases = (
            '---\nname: demo\ndescription: "unterminated\n---\nbody\n',
            "---\nname: demo\ndescription: 'unterminated\n---\nbody\n",
            '---\nname: demo\ndescription: "closed" trailing\n---\nbody\n',
            "---\nname: demo\ndescription: 'user's skill'\n---\nbody\n",
            '---\nname: demo\ndescription: "bad \\q escape"\n---\nbody\n',
            '---\nname: demo\ndescription: "   "\n---\nbody\n',
        )
        for text in bad_cases:
            with self.subTest(text=text):
                self.assertTrue(frontmatter_errors(text, expected_name="demo", source="skills/demo/SKILL.md"))

    def test_requires_matching_name_non_empty_description_and_valid_framing(self) -> None:
        bad_cases = (
            "name: demo\ndescription: Missing opening fence.\n---\n",
            "---\nname: demo\ndescription: Missing closing fence.\n",
            "---\nname: other\ndescription: Mismatched name.\n---\n",
            "---\ndescription: Missing name.\n---\n",
            "---\nname: demo\n---\n",
            "---\nname: demo\ndescription:\n---\n",
            "---\nname:demo\ndescription: Missing space after colon.\n---\n",
            "---\nname: demo\ndescription: First.\ndescription: Duplicate.\n---\n",
        )
        for text in bad_cases:
            with self.subTest(text=text):
                self.assertTrue(frontmatter_errors(text, expected_name="demo", source="skills/demo/SKILL.md"))


if __name__ == "__main__":
    unittest.main()
