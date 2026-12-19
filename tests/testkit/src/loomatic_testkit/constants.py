"""The test kit's seam for module constants: a tuning value that is not a documented setting is a module constant
(loomux's Go constants, formerly mux_shared.constant), and only a test changes one, through LOOMATIC_TEST_CONSTANTS:
a JSON object of
"<module>.<CONSTANT>" overrides, read only while the plugin's marker (plugin.TEST_HOME) is set. Never a setting:
no document names it (tests/repo/test_lane_settings_docs.py).
"""
from __future__ import annotations

import json
import os
from collections.abc import Mapping

TEST_CONSTANTS = "LOOMATIC_TEST_CONSTANTS"
TEST_MARKER = "LOOMATIC_TEST_HOME"  # plugin.TEST_HOME, without importing the plugin (it sets up the run on import)


def constants(overrides: Mapping[str, object], env: Mapping[str, str] | None = None) -> dict[str, str]:
    """The variables that set `overrides` ("<module>.<CONSTANT>": value) on top of those `env` already sets, to merge
    into a process's environment: TEST_CONSTANTS (their JSON) and the plugin's marker (TEST_MARKER, this run's), so an
    environment built from scratch gets them too."""
    merged = {**json.loads((env or {}).get(TEST_CONSTANTS) or "{}"), **overrides}
    marker = (env or {}).get(TEST_MARKER) or os.environ.get(TEST_MARKER) or ""
    return {TEST_CONSTANTS: json.dumps(merged, sort_keys=True), TEST_MARKER: marker}


def merged(env: Mapping[str, str], extra: Mapping[str, str]) -> dict[str, str]:
    """{**env, **extra}, except that the constants `extra` sets (TEST_CONSTANTS) go on top of those `env` sets; a
    marker `extra` sets (TEST_MARKER, even an empty one) wins over the one `env` or the run carries."""
    result = {**env, **extra}
    if extra.get(TEST_CONSTANTS):
        result[TEST_CONSTANTS] = constants(json.loads(extra[TEST_CONSTANTS]), env)[TEST_CONSTANTS]
        if TEST_MARKER not in extra:
            result[TEST_MARKER] = constants({}, env)[TEST_MARKER]
    return result
