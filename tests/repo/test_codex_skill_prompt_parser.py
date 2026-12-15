#!/usr/bin/env python3
from __future__ import annotations

import tempfile
import unittest
from pathlib import Path

from codex_prompt_skills import available_skill_entry_lines, available_skill_names, available_skills_block, implicit_invocation_allowed
from check_codex_plugins import available_skill_names as plugin_skill_names


class CodexSkillPromptParserTests(unittest.TestCase):
    def test_available_skills_parser(self) -> None:
        payload: list[dict[str, object]] = [
            {
                "role": "developer",
                "content": [
                    {
                        "type": "text",
                        "text": """## Skills
### Skill roots
- `r0` = `/Users/example/.codex/skills`
- `r1` = `/Users/example/.agents/skills`
### Available skills
- alpha: Alpha skill description. (file: r0/alpha/SKILL.md)
- beta: Beta skill description. (file: r1/beta/SKILL.md)
### How to use skills
- This bullet is instructional text, not a skill.
""",
                    }
                ],
            }
        ]
        block = available_skills_block(payload)
        if "Skill roots" in block or "`r0` =" in block:
            raise AssertionError(f"skill roots leaked into available-skills block: {block!r}")
        if available_skill_entry_lines(payload) != [
            "- alpha: Alpha skill description. (file: r0/alpha/SKILL.md)",
            "- beta: Beta skill description. (file: r1/beta/SKILL.md)",
        ]:
            raise AssertionError("available-skill entry extraction drifted")
        if available_skill_names(payload) != {"alpha", "beta"}:
            raise AssertionError("available-skill name extraction drifted")
        if plugin_skill_names(payload) != {"alpha", "beta"}:
            raise AssertionError("plugin checker uses a different parser")
        payload[0]["content"][0]["text"] = """### Skill roots
- `r0` = `/tmp/root`
### Available skills
- plugin:entry: Valid. (file: r0/entry/SKILL.md)
- malformed entry without a separator
## Other heading
- stray: Must be ignored.
"""
        if available_skill_names(payload) != {"plugin:entry"}:
            raise AssertionError("namespaced skill or heading boundary parsed incorrectly")
        payload[0]["content"][0]["text"] = "### Available skills\n- invalid:\n"
        if available_skill_names(payload):
            raise AssertionError("malformed skill entry was accepted")
        with tempfile.TemporaryDirectory() as raw:
            skill = Path(raw)
            if not implicit_invocation_allowed(skill):
                raise AssertionError("a skill without openai.yaml must be implicit")
            (skill / "agents").mkdir()
            metadata = skill / "agents/openai.yaml"
            metadata.write_text('interface:\n  display_name: "X"\npolicy:\n  allow_implicit_invocation: false\n')
            if implicit_invocation_allowed(skill):
                raise AssertionError("allow_implicit_invocation: false was ignored")
            metadata.write_text('interface:\n  allow_implicit_invocation: false\npolicy:\n  allow_implicit_invocation: true\n')
            if not implicit_invocation_allowed(skill):
                raise AssertionError("only the policy block decides implicit invocation")
        repo = Path(__file__).resolve().parents[1]
        if implicit_invocation_allowed(repo / "skills/finish-pr"):
            raise AssertionError("finish-pr must stay explicit-only in Codex")


if __name__ == "__main__":
    unittest.main()
