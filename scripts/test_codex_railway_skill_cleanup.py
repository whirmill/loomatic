#!/usr/bin/env python3
"""Regression: ambient Railway copies are disabled without vendor deletion."""
from __future__ import annotations

import tempfile
import unittest
from pathlib import Path

from render_codex_config import restrict_project_skills


class CodexRailwaySkillCleanupTests(unittest.TestCase):
    def test_railway_copies_are_disabled_without_vendor_deletion(self) -> None:
        with tempfile.TemporaryDirectory(prefix="codex-railway-scope-") as raw:
            home = Path(raw).resolve()
            vendor = home / 'vendor/railway'
            vendor.mkdir(parents=True)
            source = vendor / 'SKILL.md'
            source.write_text('vendor fixture\n')
            canonical = home / '.agents/skills/use-railway'
            canonical.parent.mkdir(parents=True)
            canonical.symlink_to(vendor, target_is_directory=True)
            duplicate = home / '.codex/skills/use-railway'
            duplicate.mkdir(parents=True)
            (duplicate / 'SKILL.md').write_text('modified legacy vendor\n')
            config = {'skills': {'config': [{'path': '/custom/SKILL.md', 'enabled': True}]}}
            assert restrict_project_skills(config, home)
            assert not restrict_project_skills(config, home), 'Repeated suppression changed entries'
            entries = {item['path']: item['enabled'] for item in config['skills']['config']}
            assert entries[str(source)] is False, 'Canonical vendor path stayed enabled'
            assert entries[str(canonical / 'SKILL.md')] is False
            assert entries[str(duplicate / 'SKILL.md')] is False
            assert entries['/custom/SKILL.md'] is True
            assert source.read_text() == 'vendor fixture\n'
            assert (duplicate / 'SKILL.md').read_text() == 'modified legacy vendor\n'
            assert canonical.is_symlink()


if __name__ == "__main__":
    unittest.main()
