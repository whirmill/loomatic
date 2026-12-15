#!/usr/bin/env python3
"""The small portable Pi whitelist and non-destructive settings merge.

Sync also removes what the baseline no longer manages, listed in installer/legacy/pi/retired-settings.toml
(retired_settings): settings keys, models, skill exclusions, packages, web-search.json
keys and models.json models, each only while it holds exactly the formerly managed entry or value.
"""
from __future__ import annotations

import copy
import os
import shutil
import subprocess
from collections.abc import Iterable
from dataclasses import dataclass
from pathlib import Path
from typing import Any

from engram_config import APP_MODULES, CLI_SOURCE, SKILL_SOURCE
import skill_selection
from harness_config import RetiredKeys, drop_retired_entries, drop_retired_keys, load_retired, read_json, same_json

# The Pi packages' sources (#174); each installs into <agent>/packages/<its directory name>.
PACKAGES_SOURCE = "pi-packages"
GPU_KITS = ("colab", "vast", "azure")
# Package directory -> its installed files, from the package root: exact files, not whole package trees (never copy
# caches, node_modules or machine-local additions from a development checkout). ENGRAM_ASSEMBLY gives the sources of
# pi-engram-memory's assembled ones.
PACKAGE_FILES = {
    # The three GPU kits' extensions and gpu-job.ts, the mux-job runner they import by relative path (not an extension).
    "pi-gpu": ("package.json", "README.md", "gpu-job.ts", *(f"{kit}/{name}" for kit in GPU_KITS
                                                             for name in ("index.ts", "README.md"))),
    "pi-loomatic-core": ("package.json", "README.md", "index.ts", "blocked.ts", "root-notify.ts", "activity.ts",
                         "herdr-status.ts", "wake.ts", "background.ts", "sanitize-context.ts", "rex-status.ts"),
    # Its node_modules come from the lockfile (bootstrap runs npm ci there), never from this checkout.
    "pi-render": ("package.json", "package-lock.json", "README.md", "NOTICE", "index.ts",
                  *(f"src/{name}.ts" for name in ("chrome", "diff", "highlight", "renderers", "view"))),
    "pi-engram-memory": ("package.json", "README.md", *(f"cli/engram_app/{name}" for name in APP_MODULES),
                         "cli/engram_memory.py", "extensions/engram.ts", "skills/engram-memory/SKILL.md"),
}
# The GPU kits' one package. The baseline lists it inactive ({"source": GPU_PACKAGE, "extensions": []}); a kit's
# component enables its extension alone by adding the path below to that entry's `extensions` filter (Pi matches
# filter paths relative to the package root, without "./"), and a Pi sync keeps the entry as it finds it.
GPU_PACKAGE = "./packages/pi-gpu"
GPU_EXTENSIONS = {kit: f"{kit}/index.ts" for kit in GPU_KITS}
# Until #174 each kit was its own package (its plain source when enabled, {"source": ..., "extensions": []} inactive),
# and pi-loomatic-core and pi-engram-memory were loomatic-core and engram-memory: sync migrates their exact former
# entries (migrate_packages; installer/legacy/pi/retired-settings.toml lists them).
FORMER_GPU_PACKAGES = {kit: f"./packages/pi-{kit}" for kit in GPU_KITS}
RENAMED_PACKAGES = {"./packages/loomatic-core": "./packages/pi-loomatic-core",
                    "./packages/engram-memory": "./packages/pi-engram-memory"}

RETIRED_SETTINGS = Path(__file__).resolve().parents[3] / "installer/legacy/pi/retired-settings.toml"
# safe-run lives with the other helper commands (tools/helpers, #174); the Pi component installs it.
SAFE_RUN_SOURCE = "tools/helpers/bin/safe-run"
# pi-memory lives with the memory CLI (tools/engram, #174); the Pi component installs it.
PI_MEMORY_SOURCE = "tools/engram/bin/pi-memory"
# The engram-memory package's cli/ and skill, assembled from tools/engram/lib and skills/engram-memory (#174): the
# installed package's path -> its repository source.
ENGRAM_ASSEMBLY = {**{f"cli/engram_app/{name}": f"{CLI_SOURCE.rpartition('/')[0]}/engram_app/{name}"
                      for name in APP_MODULES},
                   "cli/engram_memory.py": CLI_SOURCE, "skills/engram-memory/SKILL.md": SKILL_SOURCE}


def load_secrets(home: Path, names: tuple[str, ...], label: str = "Pi API keys") -> dict[str, str]:
    """Read only NAMES from the environment and ~/.config/zsh/secrets.zsh; never log shell output or values.

    The secrets file, when present, is sourced in an isolated zsh (it may override the environment);
    empty values and the template's "replace-me" placeholders are dropped."""
    if any(not name.isidentifier() or not name.isupper() for name in names):
        raise ValueError("Secret names must be UPPER_CASE identifiers")
    values = [os.environ.get(name, "") for name in names]
    secrets = home / ".config/zsh/secrets.zsh"
    if secrets.exists():
        shell = shutil.which("zsh")
        if shell is None:
            raise ValueError(f"zsh is required to load {label} from local secrets")
        # A parent shell may carry the guard without recently added keys.
        script = ('unset ZSH_SECRETS_CONFIG_LOADED; source "$1" >/dev/null 2>&1 || exit 1; printf "'
                  + "%s\\0" * len(names) + '" ' + " ".join(f'"${{{name}:-}}"' for name in names))
        try:
            result = subprocess.run([shell, "-fc", script, "pi-bootstrap", str(secrets)],
                                    capture_output=True, timeout=10, check=False)
        except (OSError, subprocess.TimeoutExpired):
            raise ValueError(f"Could not load {label} from local secrets; output suppressed") from None
        if result.returncode != 0:
            raise ValueError(f"Could not load {label} from local secrets; output suppressed")
        try:
            parts = result.stdout.decode().split("\0")
        except UnicodeError:
            raise ValueError(f"Invalid {label} reader output; output suppressed") from None
        if len(parts) != len(names) + 1 or parts[-1]:
            raise ValueError(f"Invalid {label} reader output; output suppressed")
        values = parts[:len(names)]
    return {name: value.strip() for name, value in zip(names, values)
            if value.strip() and value.strip() != "replace-me"}


def load_api_keys(home: Path) -> dict[str, str]:
    """Read only the supported Pi API keys, by Pi provider. A machine-local provider the baseline does not ship
    gets its key from its own models.json entry (an "apiKey" such as "$NAME"), never from this sync."""
    providers = {"OPENROUTER_API_KEY": "openrouter", "ANTHROPIC_API_KEY": "anthropic", "ZAI_API_KEY": "zai"}
    return {providers[name]: value for name, value in load_secrets(home, tuple(providers)).items()}


def merge_api_keys(current: dict[str, Any], keys: dict[str, str]) -> dict[str, Any]:
    """Update supplied API credentials, preserving unrelated provider state."""
    result = copy.deepcopy(current)
    for provider, key in keys.items():
        previous = result.get(provider, {})
        metadata = previous if isinstance(previous, dict) and previous.get("type") == "api_key" else {}
        result[provider] = {**metadata, "type": "api_key", "key": key}
    return result


def source_roots(repo: Path, home: Path, optional: Iterable[str] | None = None) -> list[tuple[Path, Path, bool]]:
    """Return source, target and directory flags; never sync the agent root. The shared skills are the exact files
    of skills/selection.toml; optional: the enabled optional skills (None: the ones this home has installed)."""
    source = repo / "dotfiles/pi/.pi/agent"
    target = home / ".pi/agent"
    roots = [(source / name, target / name, False)
             for name in ("AGENTS.md", "prompts/review.md", "prompts/plan.md", "prompts/handoff.md", "themes/claude-dark-teal.json")]
    roots.extend((repo / ENGRAM_ASSEMBLY[name] if package == "pi-engram-memory" and name in ENGRAM_ASSEMBLY
                  else repo / PACKAGES_SOURCE / package / name, target / "packages" / package / name, False)
                 for package, files in PACKAGE_FILES.items() for name in files)
    roots.extend((origin, target / "skills" / name / relative, False)
                 for name, relative, origin in skill_selection.whitelist(repo, home, optional))
    roots.extend((repo / source, home / ".local/bin" / Path(source).name, False)
                 for source in (SAFE_RUN_SOURCE, PI_MEMORY_SOURCE))
    return roots


def source_of(item: Any) -> str | None:
    """A settings package entry's source: the string itself, or an object's string "source"; None otherwise."""
    source = item if isinstance(item, str) else item.get("source") if isinstance(item, dict) else None
    return source if isinstance(source, str) else None


def with_gpu_extensions(item: Any, extensions: Iterable[str]) -> Any:
    """The pi-gpu entry ITEM also loading EXTENSIONS: added to its `extensions` filter, in order, other options kept. An
    entry without a filter (the plain source, or an object without `extensions`) already loads every kit."""
    if not isinstance(item, dict) or not isinstance(item.get("extensions"), list):
        return item
    return {**item, "extensions": list(dict.fromkeys([*item["extensions"], *extensions]))}


def enable_gpu_kit(settings: dict[str, Any], kit: str) -> dict[str, Any]:
    """Settings with KIT's pi-gpu extension enabled, as the kit's component installs it.

    The pi-gpu entry keeps its place and other options and gains the kit's extension in its filter (later duplicates
    of the entry are dropped); an absent entry is appended loading that extension alone, so a home with one kit loads
    only its command. The kit's own former package entry, in its exact active or inactive form, goes."""
    packages = settings.get("packages", [])
    if not isinstance(packages, list):
        raise ValueError("Pi packages must be an array")
    former = FORMER_GPU_PACKAGES[kit]
    result, seen = [], False
    for item in packages:
        if same_json(item, former) or same_json(item, {"source": former, "extensions": []}):
            continue
        if source_of(item) == GPU_PACKAGE:
            if seen:
                continue
            item, seen = with_gpu_extensions(item, [GPU_EXTENSIONS[kit]]), True
        result.append(item)
    if not seen:
        result.append({"source": GPU_PACKAGE, "extensions": [GPU_EXTENSIONS[kit]]})
    return {**settings, "packages": result}


def migrate_packages(packages: list[Any]) -> list[Any]:
    """PACKAGES with the exact former entries of the packages #174 renamed in their new form, where they stood.

    "./packages/loomatic-core" and "./packages/engram-memory" take their new sources. A GPU kit's former entry maps to
    the pi-gpu entry's filter: the active form (the plain source) adds its kit's extension, the inactive one (the
    baseline's `"extensions": []`) adds none; the first of them becomes the pi-gpu entry when there is none yet, and
    an existing pi-gpu entry keeps its place and other options. Any other form of a former package is the user's and
    stays (installer/legacy/pi/retired-settings.toml retires only the exact entries)."""
    def former_kit(item: Any) -> str | None:
        return next((kit for kit, source in FORMER_GPU_PACKAGES.items()
                     if same_json(item, source) or same_json(item, {"source": source, "extensions": []})), None)
    kits = [former_kit(item) for item in packages]
    active = [GPU_EXTENSIONS[kit] for kit, item in zip(kits, packages) if kit and isinstance(item, str)]
    gpu = any(source_of(item) == GPU_PACKAGE for item in packages)
    result: list[Any] = []
    for item, kit in zip(packages, kits):
        if kit:
            if gpu:
                continue
            item, gpu = {"source": GPU_PACKAGE, "extensions": []}, True
        elif isinstance(item, str) and item in RENAMED_PACKAGES:
            item = RENAMED_PACKAGES[item]
        result.append(item)
    first = next((index for index, item in enumerate(result) if source_of(item) == GPU_PACKAGE), None)
    if active and first is not None:
        result[first] = with_gpu_extensions(result[first], active)
    return result


def package_identity(source: str) -> str:
    if not source.startswith("npm:"):
        return source
    name = source[4:]
    index = name.rfind("@")
    return "npm:" + (name[:index] if index > 0 else name)


@dataclass(frozen=True)
class RetiredSettings:
    """What the Pi baseline once managed (installer/legacy/pi/retired-settings.toml)."""
    keys: RetiredKeys = ()
    models: tuple[str, ...] = ()
    skills: tuple[str, ...] = ()
    packages: tuple[Any, ...] = ()
    web_search_keys: RetiredKeys = ()
    # models.json models: {"provider", "id", "values": every model table the baseline gave it}
    models_json: tuple[dict[str, Any], ...] = ()


def retired_settings(path: Path = RETIRED_SETTINGS) -> RetiredSettings:
    data = load_retired(path, ("keys", "web_search_keys"), ("models", "skills", "packages", "models_json"),
                        label="Pi")
    if any(not isinstance(item, str) for item in (*data["models"], *data["skills"])):
        raise ValueError("Retired Pi models and skills must be strings")
    if any(not isinstance(item, str) and not (isinstance(item, dict) and isinstance(item.get("source"), str))
           for item in data["packages"]):
        raise ValueError("Retired Pi packages must be sources or tables with a string source")
    for entry in data["models_json"]:
        values = entry.get("values") if isinstance(entry, dict) else None
        if (not isinstance(entry, dict) or set(entry) != {"provider", "id", "values"}
                or any(not isinstance(entry[key], str) or not entry[key] for key in ("provider", "id"))
                or not isinstance(values, list) or not values
                or any(not isinstance(value, dict) or value.get("id") != entry["id"] for value in values)):
            raise ValueError("Each retired Pi models_json entry needs a provider, an id and values: the model "
                             "tables the baseline gave it, each with that id")
    return RetiredSettings(**data)


def merge_settings(current: dict[str, Any], baseline: dict[str, Any],
                   retired: RetiredSettings | None = None) -> dict[str, Any]:
    """Update owned keys, preserving unrelated entries and package options; drop retired ones (default:
    installer/legacy/pi/retired-settings.toml)."""
    retired = retired_settings() if retired is None else retired
    result = copy.deepcopy(current)
    if not isinstance(result.get("modelThinkingLevels", {}), dict):
        raise ValueError("Pi modelThinkingLevels must be an object")
    # A model that left the plan is not selectable: its entry and its level go, whatever the level.
    drop_retired_entries([], retired.models, [*baseline["enabledModels"], *baseline["modelThinkingLevels"]],
                         label="Pi models")
    levels = result.setdefault("modelThinkingLevels", {})
    for model in retired.models:
        levels.pop(model, None)
    levels.update(baseline["modelThinkingLevels"])
    for field in ("defaultProvider", "defaultModel", "defaultThinkingLevel", "showHardwareCursor"):
        result[field] = baseline[field]
    # Pi's own record that its one-time fullscreen Radius intro was shown: set, so an unattended lane never
    # meets it (it reports idle and takes the prompt's Enter as a sign-in); `/radius` still plays it.
    if "radiusIntroShown" in baseline:
        result["radiusIntroShown"] = baseline["radiusIntroShown"]
    # Optional: a baseline without a theme leaves the installed choice alone (docs/pi-harness.md).
    if "theme" in baseline:
        result["theme"] = baseline["theme"]
    enabled = result.get("enabledModels", [])
    if not isinstance(enabled, list) or any(not isinstance(item, str) for item in enabled):
        raise ValueError("Pi enabledModels must be a string array")
    result["enabledModels"] = [model for model in dict.fromkeys(baseline["enabledModels"] + enabled)
                               if model not in retired.models]
    skills = result.get("skills", [])
    if not isinstance(skills, list) or any(not isinstance(item, str) for item in skills):
        raise ValueError("Pi skills must be a string array")
    # Managed exclusions keep vendor-installed skills project-scoped; local entries stay.
    skills = drop_retired_entries(skills, retired.skills, baseline.get("skills", []), label="Pi skills")
    result["skills"] = list(dict.fromkeys(skills + baseline.get("skills", [])))
    packages = result.get("packages", [])
    if not isinstance(packages, list):
        raise ValueError("Pi packages must be an array")
    packages = migrate_packages(packages)
    replacements = {package_identity(source_of(item)): item for item in baseline["packages"]}
    updated: list[Any] = []
    seen: set[str] = set()
    for item in packages:
        source = item if isinstance(item, str) else item.get("source") if isinstance(item, dict) else None
        if not isinstance(source, str):
            raise ValueError("Pi package entries need a string source")
        replacement = replacements.get(package_identity(source))
        if replacement:
            identity = package_identity(source_of(replacement))
            if identity in seen:
                continue
            if source == GPU_PACKAGE:
                pass  # the GPU kits' activation: the entry stays as the kits' components and the user left it
            elif isinstance(replacement, dict):
                # Preserve package options except the explicitly managed resource filters.
                item = {**(item if isinstance(item, dict) else {}), **replacement}
            else:
                item = replacement if isinstance(item, str) else {**item, "source": replacement}
            seen.add(identity)
        updated.append(item)
    updated.extend(item for item in baseline["packages"] if package_identity(source_of(item)) not in seen)
    # A package that left the baseline is otherwise kept like a local one; retire only its exact last entry.
    if clash := [item for item in retired.packages if package_identity(source_of(item)) in replacements]:
        raise ValueError(f"Pi packages both managed and retired: {', '.join(map(source_of, clash))}")
    result["packages"] = drop_retired_entries(updated, retired.packages, baseline["packages"], label="Pi packages")
    drop_retired_keys(result, baseline, retired.keys, label="Pi")
    return result


def load_settings(path: Path) -> dict[str, Any]:
    """A Pi JSON file (settings, models, web-search, auth) as an object ({} when absent); errors never echo it."""
    return read_json(path, "Pi settings", shape="an object")


def merge_models(current: dict[str, Any], baseline: dict[str, Any],
                 retired: RetiredSettings | None = None) -> dict[str, Any]:
    """Seed selected metadata without replacing credentials or local providers; drop retired models (default:
    installer/legacy/pi/retired-settings.toml models_json) while the installed entry still equals a formerly managed table. A
    changed or extended model stays, silently, like any local one; providers are never removed."""
    retired = retired_settings() if retired is None else retired
    managed_ids = {(name, model.get("id")) for name, provider in baseline["providers"].items()
                   for model in provider.get("models", [])}
    if clash := [f"{entry['provider']}/{entry['id']}" for entry in retired.models_json
                 if (entry["provider"], entry["id"]) in managed_ids]:
        raise ValueError(f"Pi models.json models both managed and retired: {', '.join(clash)}")
    result = copy.deepcopy(current)
    providers = result.setdefault("providers", {})
    if not isinstance(providers, dict):
        raise ValueError("Pi model providers must be an object")
    for name, managed in baseline["providers"].items():
        provider = providers.setdefault(name, {})
        if not isinstance(provider, dict) or not isinstance(provider.get("models", []), list):
            raise ValueError(f"Invalid Pi model provider: {name}")
        for key, value in managed.items():
            if key != "models":
                provider.setdefault(key, value)
        existing = provider.get("models", [])
        if any(not isinstance(model, dict) or not isinstance(model.get("id"), str) for model in existing):
            raise ValueError(f"Invalid Pi model entries: {name}")
        by_id = {model["id"]: model for model in managed["models"]}
        merged = []
        for model in existing:
            merged.append({**model, **by_id.pop(model["id"], {})})
        merged.extend(by_id.values())
        provider["models"] = merged
    for entry in retired.models_json:
        provider = providers.get(entry["provider"])
        if isinstance(provider, dict) and isinstance(provider.get("models"), list):
            provider["models"] = [model for model in provider["models"]
                                  if not any(same_json(model, value) for value in entry["values"])]
    return result


# Search selection the managed default replaces; any other local key (API keys,
# proxy, fetch settings) is kept.
WEB_ACCESS_CONFLICTS = ("searchProvider", "searchRouting")


def merge_web_access(current: dict[str, Any], baseline: dict[str, Any],
                     retired: RetiredSettings | None = None) -> dict[str, Any]:
    """Apply managed pi-web-access defaults over a local web-search.json; drop retired keys (default:
    installer/legacy/pi/retired-settings.toml web_search_keys)."""
    retired = retired_settings() if retired is None else retired
    result = {key: copy.deepcopy(value) for key, value in current.items() if key not in WEB_ACCESS_CONFLICTS}
    deep_merge(result, baseline)
    drop_retired_keys(result, baseline, retired.web_search_keys, label="Pi web-search")
    return result


def deep_merge(local: dict[str, Any], managed: dict[str, Any]) -> None:
    """Merge `managed` into `local` in place: tables merge key by key at every depth (a managed
    tools.sourceCheck.enabled keeps a local tools.sourceCheck.x and tools.otherTool); any other managed value
    (a list, a scalar) replaces the local one whole."""
    for key, value in managed.items():
        mine = local.get(key)
        if isinstance(value, dict) and isinstance(mine, dict):
            deep_merge(mine, value)
        else:
            local[key] = copy.deepcopy(value)



# rpiv-ask-user-question's config (read through @juicesharp/rpiv-config): $XDG_CONFIG_HOME/<name>/config.json
# when that file exists, else ~/.config/<name>/config.json, which sync manages. Its `guidance` (description,
# promptSnippet, promptGuidelines) replaces the package's ~750-token default prompt text with a short one.
ASK_USER_SOURCE = "dotfiles/pi/.config/rpiv-ask-user-question/config.json"
ASK_USER_CONFIG = ".config/rpiv-ask-user-question/config.json"


def merge_ask_user_question(current: dict[str, Any], baseline: dict[str, Any]) -> dict[str, Any]:
    """Managed top-level keys (`guidance`) replace local ones whole; local keys (collapseKey, notesKey) stay."""
    return {**copy.deepcopy(current), **copy.deepcopy(baseline)}
