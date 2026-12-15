"""Extract the advertised skill catalog from a Codex prompt input."""
from __future__ import annotations

import re
from pathlib import Path


def available_skills_block(prompt_input_payload: list[dict[str, object]]) -> str:
    for message in prompt_input_payload:
        if message.get("role") != "developer":
            continue
        content_items = message.get("content", [])
        if not isinstance(content_items, list):
            continue
        for content in content_items:
            if not isinstance(content, dict) or not isinstance(content.get("text"), str):
                continue
            lines = content["text"].splitlines()
            for index, line in enumerate(lines):
                if line.strip() != "### Available skills":
                    continue
                entries: list[str] = []
                for candidate in lines[index + 1 :]:
                    if re.match(r"^#{1,3}\s", candidate):
                        break
                    entries.append(candidate)
                return "\n".join(entries)
    return ""


def available_skill_entry_lines(prompt_input_payload: list[dict[str, object]]) -> list[str]:
    return [
        line for line in available_skills_block(prompt_input_payload).splitlines()
        if line.startswith("- ")
    ]


def available_skill_names(prompt_input_payload: list[dict[str, object]]) -> set[str]:
    names: set[str] = set()
    for line in available_skill_entry_lines(prompt_input_payload):
        match = re.match(r"^- ([A-Za-z0-9_.-]+(?::[A-Za-z0-9_.-]+)*):\s+\S", line)
        if match:
            names.add(match.group(1))
    return names


def implicit_invocation_allowed(skill_dir: Path) -> bool:
    """False when agents/openai.yaml keeps the skill out of the model prompt."""
    metadata = skill_dir / "agents/openai.yaml"
    if not metadata.is_file():
        return True
    return not re.search(r"(?m)^policy:[ \t]*\n(?:[ \t]+.*\n)*?[ \t]+allow_implicit_invocation:[ \t]*false\b",
                         metadata.read_text() + "\n")
