"""docs/bootstrap.md and the installer name the same manual steps (stage 8f, #171): antigen's command (F5), which the
installer prints when ~/.antigen/antigen.zsh is not antigen, and the access-only section the profile's manual steps
point at. A repository-level test: the installer's own suites read no doc."""
from __future__ import annotations

import os
import re
import subprocess
import sys
import tomllib
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
DOC = ROOT / "docs/bootstrap.md"
LIB = ROOT / "installer/lib/loomatic_installer"


def antigen_command(platform: str) -> str:
    code = "from bootstrap_app.local import antigen_command; import sys; print(antigen_command(sys.argv[1]))"
    env = os.environ | {"PYTHONPATH": str(LIB), "PYTHONDONTWRITEBYTECODE": "1"}
    done = subprocess.run([sys.executable, "-B", "-c", code, platform], env=env, capture_output=True, text=True,
                          check=False, timeout=60)
    assert done.returncode == 0, done.stderr
    return done.stdout.strip()


def test_the_antigen_section_documents_the_command_the_installer_names() -> None:
    text = DOC.read_text(encoding="utf-8")
    section = text[text.index("#### antigen\n"):]
    section = section[:section.index("\n#### ", 1)]
    assert antigen_command("darwin") in section
    # Linux: the same command with sha256sum, as the bootstrap order says.
    assert antigen_command("linux") == antigen_command("darwin").replace("shasum -a 256 -c -", "sha256sum -c -")
    assert "on Linux use `sha256sum -c -`" in text


def test_each_profile_manual_step_names_a_section_and_step_of_the_doc() -> None:
    text = DOC.read_text(encoding="utf-8")
    steps = [(path, step) for path in sorted((ROOT / "installer/profiles").glob("*.toml"))
             for step in tomllib.loads(path.read_text(encoding="utf-8")).get("manual", [])]
    assert steps, "no profile names a manual step"
    for path, step in steps:
        match = re.fullmatch(r'docs/bootstrap\.md, "([^"]+)", step (\d+)', step["step"])
        assert match, (path.name, step)
        heading = f"#### {match[1]}\n"
        assert heading in text, (path.name, heading)
        section = text[text.index(heading):]
        section = section[:section.index("\n#### ", 1)]
        assert re.search(rf"^{match[2]}\. ", section, re.MULTILINE), (path.name, step)
