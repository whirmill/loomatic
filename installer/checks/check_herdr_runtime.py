#!/usr/bin/env python3
"""The offline installed-runtime check of the herdr component (bare `installer/sync.py verify`'s herdr probe).

  check_herdr_runtime.py

It contacts no Herdr server: the pinned herdr's CLI help keeps what the helpers pass, `herdr config check` passes on
the managed config and the installed Herdr helpers match the repository (check_provider_smoke.herdr_offline, the
offline part of `check_provider_smoke.py --provider herdr`). The server's read-only calls and the --write smoke run only
under `verify --live` (check_provider_smoke.py, stage 15).
"""
from __future__ import annotations

import sys

sys.dont_write_bytecode = True  # it imports check_provider_smoke, which imports the repository's providers

from check_provider_smoke import herdr_offline  # noqa: E402  (beside this file)


def main() -> int:
    checked, warnings = herdr_offline()
    for warning in warnings:
        print(f"[check_herdr_runtime] warning: {warning}", file=sys.stderr)
    print(f"[check_herdr_runtime] {'; '.join(checked)} passed"
          + (f" with {len(warnings)} warning{'s' if len(warnings) != 1 else ''}" if warnings else ""))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
