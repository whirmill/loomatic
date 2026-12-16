"""The bootstrap application: BootstrapApp, assembled from one mixin per concern."""
from __future__ import annotations

import sys
from pathlib import Path

# The GPU kits' one planner (gpu_install, over the install spec kits.toml), which the mixins import, lives with the
# kits in tools/gpu/install.
sys.path.insert(0, str(Path(__file__).resolve().parents[4] / "tools/gpu/install"))

from .codex import CodexMixin
from .components import ComponentsMixin
from .dependencies import DependenciesMixin
from .files import FilesMixin
from .install import InstallMixin
from .local import LocalMixin
from .npm import NpmMixin
from .overlay import OverlayMixin
from .packages import PackagesMixin
from .pi import PiMixin
from .probes import ProbesMixin
from .python_pin import PythonPinMixin
from .selection import SelectionMixin


class BootstrapApp(SelectionMixin, ProbesMixin, FilesMixin, LocalMixin, CodexMixin, ComponentsMixin, PiMixin,
                   NpmMixin, DependenciesMixin, PackagesMixin, OverlayMixin, PythonPinMixin,
                   InstallMixin):
    """One install, doctor or listing run for a home."""
