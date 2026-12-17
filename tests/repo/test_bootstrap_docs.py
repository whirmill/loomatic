"""The package-sources document and installer name the same manual steps (stage 8f, #171): antidote's command (F5's antigen
until #256), which the installer prints when ~/.antidote is not antidote at its pinned commit, and the access-only
section the profile's manual steps point at. A repository-level test: the installer's own suites read no doc."""
from __future__ import annotations

import os
import re
import subprocess
import sys
import tomllib
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
PACKAGE_SOURCES_DOC = ROOT / "docs/package-sources.md"
LIB = ROOT / "installer/lib/loomatic_installer"


def antidote_command() -> str:
    code = "from bootstrap_app.local import antidote_command; print(antidote_command())"
    env = os.environ | {"PYTHONPATH": str(LIB), "PYTHONDONTWRITEBYTECODE": "1"}
    done = subprocess.run([sys.executable, "-B", "-c", code], env=env, capture_output=True, text=True, check=False,
                          timeout=60)
    assert done.returncode == 0, done.stderr
    return done.stdout.strip()


def documented_section(doc: Path, heading: str) -> str:
    text = doc.read_text(encoding="utf-8")
    match = re.search(rf"^(?P<hashes>#{{1,6}}) {re.escape(heading)}$", text, re.MULTILINE)
    assert match, f"{doc.relative_to(ROOT)} has no {heading!r} section"
    following = text[match.end():]
    end = re.search(rf"^#{{1,{len(match['hashes'])}}} ", following, re.MULTILINE)
    return following[:end.start()] if end else following


def test_the_antidote_section_documents_the_command_the_installer_names() -> None:
    text = PACKAGE_SOURCES_DOC.read_text(encoding="utf-8")
    section = documented_section(PACKAGE_SOURCES_DOC, "antidote")
    assert antidote_command() in section
    assert "### antigen\n" not in text


def test_each_profile_manual_step_names_a_section_and_step_of_the_doc() -> None:
    steps = [(path, step) for path in sorted((ROOT / "installer/profiles").glob("*.toml"))
             for step in tomllib.loads(path.read_text(encoding="utf-8")).get("manual", [])]
    assert steps, "no profile names a manual step"
    for path, step in steps:
        match = re.fullmatch(r'docs/([^"]+\.md), "([^"]+)", step (\d+)', step["step"])
        assert match, (path.name, step)
        doc = ROOT / "docs" / match[1]
        assert doc.is_file(), (path.name, doc)
        section = documented_section(doc, match[2])
        assert re.search(rf"^{match[3]}\. ", section, re.MULTILINE), (path.name, step)
