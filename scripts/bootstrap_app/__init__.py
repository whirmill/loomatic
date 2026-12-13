"""The bootstrap application: BootstrapApp, assembled from one mixin per concern."""
from __future__ import annotations

from .bytecode import BytecodeMixin
from .codex import CodexMixin
from .components import ComponentsMixin
from .dependencies import DependenciesMixin
from .downloads import DownloadsMixin
from .files import FilesMixin
from .install import InstallMixin
from .local import LocalMixin
from .npm import NpmMixin
from .overlay import OverlayMixin
from .pi import PiMixin
from .probes import ProbesMixin
from .python_pin import PythonPinMixin
from .selection import SelectionMixin


class BootstrapApp(SelectionMixin, ProbesMixin, FilesMixin, LocalMixin, CodexMixin, ComponentsMixin, PiMixin,
                   DownloadsMixin, NpmMixin, DependenciesMixin, OverlayMixin, BytecodeMixin, PythonPinMixin,
                   InstallMixin):
    """One install, doctor or listing run for a home."""
