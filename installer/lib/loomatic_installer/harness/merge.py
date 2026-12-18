"""The settings merger's shared primitives (#239, stage 15): the one deep merge, string-array union and top-level-leaf
merge every harness installer composes its settings with.

Only the mechanics are here. Each harness's own rules stay in its module, beside the merge they guard: Claude's
apiKeyHelper refusal and root-only reassertion after the billing override (claude_config), Pi's package identity and
GPU activation (pi_config), Codex's app state and root-only values (render_codex_config, billing_config.CODEX_ROOT_ONLY).
Standard library only, no import of another installer module. Errors name a key or a label, never a value: a value may
come from a machine-local secret setting.
"""
from __future__ import annotations

import copy
from typing import Any


def deep_merge(local: dict[str, Any], managed: dict[str, Any], *, strict: str | None = None) -> None:
    """Merge `managed` into `local` in place: objects merge key by key at every depth (a managed a.b keeps a local a.c);
    any other managed value (an array, a scalar) replaces the local one whole, as a copy. A managed object meeting a
    local non-object replaces it, or, with `strict` (a label), is refused: ValueError "<strict> managed setting <key>
    must be an object"."""
    for key, value in managed.items():
        mine = local.get(key)
        if isinstance(value, dict) and isinstance(mine, dict):
            deep_merge(mine, value, strict=strict)
        elif isinstance(value, dict) and strict is not None and key in local:
            raise ValueError(f"{strict} managed setting {key} must be an object")
        else:
            local[key] = copy.deepcopy(value)


def merged(base: dict[str, Any], overlay: dict[str, Any]) -> dict[str, Any]:
    """A copy of `base` with `overlay` deep-merged over it (deep_merge); neither argument changes."""
    result = copy.deepcopy(base)
    deep_merge(result, overlay)
    return result


def string_array(value: Any, label: str) -> list[str]:
    """`value` when it is an array of strings, else ValueError "<label> must be a string array"."""
    if not isinstance(value, list) or any(not isinstance(item, str) for item in value):
        raise ValueError(f"{label} must be a string array")
    return value


def union_strings(*arrays: list[str]) -> list[str]:
    """The strings of `arrays` in order, each once: the first array's order wins (local first keeps the user's)."""
    return list(dict.fromkeys(item for array in arrays for item in array))


def merge_leaves(current: dict[str, Any], managed: dict[str, Any]) -> dict[str, Any]:
    """A copy of `current` whose top-level keys `managed` has are replaced whole by its values; the rest stays."""
    return {**copy.deepcopy(current), **copy.deepcopy(managed)}
