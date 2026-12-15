#!/usr/bin/env python3
"""Validate root-only Codex instructions, routing policy and baseline models."""
from __future__ import annotations

import argparse
import json
import shutil
import subprocess
import sys
from pathlib import Path

import tomllib

# Codex-specific invariants; shared ones are checked by test_root_contracts.py.
AGENTS_MARKERS = (
    "Root-only orchestration",
    "orchestration skill",
    "multi_agent and multi_agent_v2 are off",
    "One writer per worktree",
)

def repo_root() -> Path:
    return Path(__file__).resolve().parents[2]


def fail(message: str) -> None:
    print(f"[check_codex_agents] {message}", file=sys.stderr)
    raise SystemExit(1)


def log(message: str) -> None:
    print(f"[check_codex_agents] {message}")


def load_toml(path: Path) -> dict:
    with path.open("rb") as handle:
        return tomllib.load(handle)


def normalized(text: str) -> str:
    return " ".join(text.split())


def missing_markers(text: str, markers: tuple[str, ...]) -> list[str]:
    return [marker for marker in markers if marker not in normalized(text)]


def validate_runtime_model_catalog(codex_bin: str, baseline: dict) -> None:
    result = subprocess.run(
        [codex_bin, "debug", "models"],
        text=True,
        capture_output=True,
        check=False,
    )
    if result.returncode != 0:
        fail(f"codex debug models failed: {result.stderr.strip() or result.stdout.strip()}")
    try:
        payload = json.loads(result.stdout)
    except json.JSONDecodeError:
        fail("codex debug models returned invalid JSON")
    models = payload.get("models", []) if isinstance(payload, dict) else []
    supported: dict[str, set[str]] = {}
    for model in models:
        if not isinstance(model, dict) or not isinstance(model.get("slug"), str):
            continue
        supported[model["slug"]] = {
            item["effort"]
            for item in model.get("supported_reasoning_levels", [])
            if isinstance(item, dict) and isinstance(item.get("effort"), str)
        }
    baseline_model = baseline.get("model")
    baseline_effort = baseline.get("model_reasoning_effort")
    if not isinstance(baseline_model, str) or not isinstance(baseline_effort, str):
        fail("Portable baseline must define model and model_reasoning_effort")
    pairs = {
        "portable-baseline": (baseline_model, baseline_effort),
        "plan-mode": (baseline_model, baseline.get("plan_mode_reasoning_effort", "")),
    }
    validate_model_pairs(supported, pairs, baseline.get("review_model"))
    log(f"Validated {len(pairs)} model/effort pairs and review_model against codex debug models")


def validate_model_pairs(
    supported: dict[str, set[str]],
    pairs: dict[str, tuple[str, str]],
    review_model: object,
) -> None:
    if not isinstance(review_model, str) or review_model not in supported:
        fail(f"Portable baseline review_model {review_model!r} is absent from codex debug models")
    for name, (model, effort) in pairs.items():
        if model not in supported:
            fail(f"{name}: configured model {model!r} is absent from codex debug models")
        if effort not in supported[model]:
            fail(f"{name}: effort {effort!r} is unsupported by {model!r} in the runtime model catalog")


def parse_args() -> argparse.Namespace:
    parser = argparse.ArgumentParser(description="Validate root-only Codex instructions and routing policy.")
    parser.add_argument("--runtime-models", action="store_true", help="Also validate baseline model/effort pairs against the current Codex runtime catalog.")
    parser.add_argument("--codex-bin", default=shutil.which("codex") or "codex")
    return parser.parse_args()


def main() -> int:
    args = parse_args()
    root = repo_root()
    generated_root = root / "dotfiles/codex/.codex/generated"
    agents_md = root / "dotfiles/codex/.codex/AGENTS.md"
    if generated_root.exists():
        fail(f"Versioned generated Codex snapshots are no longer allowed: {generated_root}")
    if not agents_md.is_file():
        fail(f"Missing AGENTS.md: {agents_md}")

    raw_agents = agents_md.read_text(encoding="utf-8")
    agents_text = " ".join(raw_agents.split())
    if len(raw_agents.encode("utf-8")) >= 6400:
        fail("global AGENTS.md must remain below 6400 B")
    if missing := missing_markers(agents_text, AGENTS_MARKERS):
        fail(f"AGENTS.md missing orchestration markers: {', '.join(missing)}")

    if (root / "dotfiles/codex/.codex/agent-policies").exists():
        fail("agent-policies/ is retired: Codex instructions live in contracts/ (rendered AGENTS.md)")

    config = load_toml(root / "dotfiles/codex/.codex/config.toml")
    # The built-in personality section is dropped from the developer prompt; the root contract sets the tone.
    if config.get("personality") != "none":
        fail(f"Portable baseline must set personality = \"none\", got {config.get('personality')!r}")
    if args.runtime_models:
        validate_runtime_model_catalog(args.codex_bin, config)

    log("Validated root-only Codex instructions and routing policy")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
