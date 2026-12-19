#!/usr/bin/env python3
"""Every managed skill stays under one shared size tripwire, and each harness under a description budget."""
from __future__ import annotations

import json
import re
import sys
import tempfile
import unittest
from collections.abc import Iterable
from pathlib import Path

from loomatic_testkit import go_installer
import skill_sources as skill_selection

ROOT = Path(__file__).resolve().parents[2]
# A coarse tripwire with headroom, not a per-skill squeeze: tight caps forced
# cuts of the wording that disambiguates. Content is protected by
# each skill's marker tests; past the limit, move mechanics into a script's
# help or a references/ file before raising it.
LIMIT = 10 * 1024
# The orchestration skill's own, tighter bound: the procedure only, the rules in docs/orchestration.md.
ORCHESTRATION_LIMIT = 8 * 1024
SKILLS = ("skills/*/SKILL.md", ".agents/skills/*/SKILL.md")
# Every session of a harness loads the frontmatter description of each skill it
# installs. Budgets are UTF-8 bytes of the description values, 15%
# over the sum measured on 2026-12-04: 2622 B for the same 15 skills in every
# harness (finish-pr counted although disable-model-invocation hides it from the
# model where supported). `--report` prints the current sums. Shorten a
# description before raising a budget.
DESCRIPTION_BUDGETS = {"claude": 3015, "codex": 3015, "pi": 3015, "antigravity": 3015}
# Native skill roots each harness reads in every session; ~/.agents/skills is
# discovered natively by Pi, Codex and Antigravity (agy 1.5.28). Repository-scoped
# skills (.agents/skills in a checkout) load only inside that repository and are left out.
SKILL_ROOTS = {
    "claude": (".claude/skills",),
    "codex": (".codex/skills", ".agents/skills"),
    "pi": (".pi/agent/skills", ".pi/agent/packages", ".agents/skills"),
    "antigravity": (".gemini/config/skills", ".agents/skills"),
}
DESCRIPTION = re.compile(r"^description:[ \t]*(.*)$", re.MULTILINE)


def installed_skills(repo: Path, home: Path, optional: Iterable[str] | None = None) -> dict[str, dict[Path, Path]]:
    """Per harness, the installed SKILL.md targets with their sources, from the installer's own plans (`installer/sync
    __tables --home`, #311).

    optional: the enabled optional skills, the same in every harness (None: the ones the home has installed, so a
    home with no component installed counts the default selection only)."""
    assert repo == go_installer.ROOT, "the installer lists the checkout's own plans"
    tables = go_installer.tables(home, None if optional is None else sorted(optional))
    if optional is None:  # the home's: what its sync installs into Codex
        inventory = json.loads(go_installer.run("codex-source-inventory", "--home", str(home)).stdout)
        optional = set(inventory["runtime_skills"]) & set(skill_selection.load(repo).optional)
    enabled = set(optional)
    pairs: list[tuple[Path, Path]] = [(Path(source), Path(target)) for source, target in tables["harness_source_files"]]
    for source, target, directory in tables["pi_source_roots"]:
        source, target = Path(source), Path(target)
        pairs.append((source / "SKILL.md", target / "SKILL.md") if directory else (source, target))
    codex = skill_selection.selected_skill_dirs(repo, enabled)
    pairs.extend((path / "SKILL.md", home / ".codex/skills" / path.name / "SKILL.md") for path in codex)
    for module in ("engram", "orchestration"):
        pairs.extend((repo / source, home / target) for source, target, _ in tables[module]["files"])
    result: dict[str, dict[Path, Path]] = {}
    for harness, roots in SKILL_ROOTS.items():
        result[harness] = {target: source for source, target in pairs
                           if target.name == "SKILL.md"
                           and any(target.is_relative_to(home / root) for root in roots)}
    return result


def description(skill: Path) -> str:
    """The single-line frontmatter description; a folded or multi-line value fails loudly."""
    text = skill.read_text()
    if not text.startswith("---\n") or (end := text.find("\n---\n", 4)) < 0:
        raise ValueError(f"{skill}: missing frontmatter")
    match = DESCRIPTION.search(text[4:end])
    if match is None or not match.group(1).strip() or match.group(1).strip() in {">", "|", ">-", "|-"}:
        raise ValueError(f"{skill}: description must be one non-empty line")
    return match.group(1).strip().strip("\"'")


def description_sizes(skills: dict[Path, Path]) -> dict[str, int]:
    """Description bytes per skill name (the target's directory)."""
    return {target.parent.name: len(description(source).encode()) for target, source in skills.items()}


def budget_failure(harness: str, sizes: dict[str, int], budget: int) -> str | None:
    total = sum(sizes.values())
    if total <= budget:
        return None
    largest = ", ".join(f"{name} {size} B" for name, size in sorted(sizes.items(), key=lambda item: (-item[1], item[0]))[:5])
    return (f"{harness} skill descriptions total {total} B over the {budget} B budget; "
            f"largest: {largest}. Shorten a description before raising the budget.")


class SkillSizeTests(unittest.TestCase):
    def test_every_managed_skill_is_under_the_limit(self) -> None:
        skills = sorted(path for pattern in SKILLS for path in ROOT.glob(pattern))
        self.assertGreater(len(skills), 10)
        for skill in skills:
            with self.subTest(skill=str(skill.relative_to(ROOT))):
                self.assertLess(len(skill.read_bytes()), LIMIT)

    def test_the_orchestration_skill_stays_under_8_kib(self) -> None:
        # Every coordinator loads it whole; the mechanics live in docs/orchestration.md and `lane help` (#139).
        self.assertLess(len((ROOT / "skills/orchestration/SKILL.md").read_bytes()), ORCHESTRATION_LIMIT)

    def test_each_harness_description_sum_is_under_its_budget(self) -> None:
        skills = installed_skills(ROOT, Path("/nonexistent-home"))
        self.assertEqual(set(skills), set(DESCRIPTION_BUDGETS))
        for harness, budget in DESCRIPTION_BUDGETS.items():
            with self.subTest(harness=harness):
                names = {target.parent.name for target in skills[harness]}
                # The sets the bootstrap installs: a lost source would shrink the sum silently.
                self.assertTrue({"implementation", "orchestration", "engram-memory"} <= names, sorted(names))
                failure = budget_failure(harness, description_sizes(skills[harness]), budget)
                if failure:
                    self.fail(failure)

    def test_every_harness_installs_the_same_default_selection(self) -> None:
        # Codex counted every optional skill once (it mirrors whole directories): only the home's enabled ones count.
        skills = installed_skills(ROOT, Path("/nonexistent-home"))
        shared = set(skill_selection.load(ROOT).skills)
        for harness, targets in skills.items():
            with self.subTest(harness=harness):
                names = {target.parent.name for target in targets}
                self.assertTrue(shared <= names, sorted(shared - names))
                self.assertFalse(names & set(skill_selection.load(ROOT).optional), sorted(names))

    def test_every_optional_skill_installed_still_fits_each_budget(self) -> None:
        # The worst case: a home with every opt-in component that carries a skill.
        optional = set(skill_selection.load(ROOT).optional)
        skills = installed_skills(ROOT, Path("/nonexistent-home"), optional)
        for harness, budget in DESCRIPTION_BUDGETS.items():
            with self.subTest(harness=harness):
                self.assertTrue(optional <= {target.parent.name for target in skills[harness]})
                failure = budget_failure(harness, description_sizes(skills[harness]), budget)
                if failure:
                    self.fail(failure)

    def test_failure_names_the_largest_descriptions(self) -> None:
        message = budget_failure("claude", {"small": 10, "large": 90, "middle": 50}, 100)
        assert message is not None
        self.assertIn("150 B over the 100 B budget", message)
        self.assertIn("largest: large 90 B, middle 50 B, small 10 B", message)
        self.assertIsNone(budget_failure("claude", {"small": 10}, 100))

    def test_description_reads_one_line_and_rejects_block_scalars(self) -> None:
        with tempfile.TemporaryDirectory() as directory:
            skill = Path(directory) / "SKILL.md"
            skill.write_text("---\nname: x\ndescription: \"Quoted text.\"\n---\nbody\n")
            self.assertEqual(description(skill), "Quoted text.")
            skill.write_text("---\nname: x\ndescription: >\n  folded\n---\nbody\n")
            with self.assertRaises(ValueError):
                description(skill)

    def test_no_harness_installs_duplicate_skill_names_across_its_native_roots(self) -> None:
        """carbon-a #3: agy natively scans ~/.agents/skills, so antigravity's native roots must include
        .agents/skills and no harness may install the same skill name into two native roots (e.g. a redundant
        .gemini/config/skills/orchestration/SKILL.md shadowing .agents/skills/orchestration/SKILL.md)."""
        self.assertIn(".agents/skills", SKILL_ROOTS["antigravity"])
        skills = installed_skills(ROOT, Path("/nonexistent-home"), set(skill_selection.load(ROOT).optional))
        for harness, targets in skills.items():
            with self.subTest(harness=harness):
                seen: dict[str, list[Path]] = {}
                for target in targets:
                    seen.setdefault(target.parent.name, []).append(target)
                duplicates = {name: paths for name, paths in seen.items() if len(paths) > 1}
                self.assertEqual(duplicates, {}, f"{harness} installs duplicate skill names across native roots")


def report() -> None:
    """Print the current sums per harness: `python3 tests/repo/test_skill_sizes.py --report`."""
    optional = set(skill_selection.load(ROOT).optional)
    every = installed_skills(ROOT, Path("/nonexistent-home"), optional)
    for harness, skills in installed_skills(ROOT, Path("/nonexistent-home")).items():
        sizes = description_sizes(skills)
        print(f"{harness}: {len(sizes)} skills, {sum(sizes.values())} B (budget {DESCRIPTION_BUDGETS[harness]} B); "
              f"with every optional skill {sum(description_sizes(every[harness]).values())} B")
        for name, size in sorted(description_sizes(every[harness]).items(), key=lambda item: (-item[1], item[0])):
            print(f"  {size:5d} {name}{' (optional)' if name in optional else ''}")


if __name__ == "__main__":
    if sys.argv[1:] == ["--report"]:
        report()
    else:
        unittest.main()
