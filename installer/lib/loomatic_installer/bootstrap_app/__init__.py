"""The bootstrap application: BootstrapApp, assembled from one mixin per concern."""
from __future__ import annotations

from .codex import CodexMixin
from .components import ComponentsMixin
from .files import FilesMixin
from .gobuild import GoBuildMixin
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
                   NpmMixin, PackagesMixin, GoBuildMixin, OverlayMixin, PythonPinMixin,
                   InstallMixin):
    """One install, doctor or listing run for a home."""
