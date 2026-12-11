"""Loomatic's home paths, file names and operator knobs, shared by the bootstrap, its checks and the machine report.

State lives in ~/.local/state/loomatic (STATE): the install record, the opt-in markers (<component>.installed), the
backup runs and the install lock. Ownership receipts are named RECEIPT_NAME and the Pi lock stamp LOCK_STAMP_NAME.
A managed CLI shim (~/.local/bin/pi, ~/.local/bin/playwright-cli) starts with shim_header. Operator knobs are
LOOMATIC_<NAME> environment variables (knob).
"""
from __future__ import annotations

import os
import re
from collections.abc import Mapping

STATE = ".local/state/loomatic"  # relative to the home
INSTALL_RECORD = f"{STATE}/installed.json"
BACKUPS = "backups"
INSTALL_LOCK_NAME = "install.lock"
MARKER_SUFFIX = ".installed"
# A backup run directory name (bootstrap_backups.RUN_NAME): a timestamp, an optional label, a clash counter.
RUN_NAME = re.compile(r"^[0-9]{8}-[0-9]{6}(?:-[A-Za-z0-9._-]+)?$")
KNOB_PREFIX = "LOOMATIC_"
RECEIPT_NAME = ".loomatic-managed.json"
LOCK_STAMP_NAME = ".loomatic-lock-sha256"
_MANAGED_SHIM = re.compile(r"#!/usr/bin/env bash\n# Managed ([A-Za-z ]+) CLI shim by loomatic bootstrap\.\n")


def shim_header(kind: str) -> str:
    """The first two lines a managed CLI shim is written with (kind: "Pi", "browser")."""
    return f"#!/usr/bin/env bash\n# Managed {kind} CLI shim by loomatic bootstrap.\n"


def is_managed_shim(text: str, kind: str | None = None) -> bool:
    """Whether text starts with a managed CLI shim header (of that kind)."""
    match = _MANAGED_SHIM.match(text)
    return match is not None and (kind is None or match.group(1) == kind)


def knob_name(name: str) -> str:
    """LOOMATIC_<name>: the environment variable of an operator knob."""
    return KNOB_PREFIX + name


def knob(name: str, environ: Mapping[str, str] | None = None) -> tuple[str, str] | None:
    """(variable, value) of knob_name(name) when it is set to a non-empty value, else None."""
    variable = knob_name(name)
    value = (os.environ if environ is None else environ).get(variable)
    return (variable, value) if value else None


def knob_value(name: str, environ: Mapping[str, str] | None = None) -> str | None:
    found = knob(name, environ)
    return found[1] if found else None
