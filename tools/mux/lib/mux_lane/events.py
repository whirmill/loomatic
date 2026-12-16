"""The optional Herdr event bus (herdr_events): EVENTS is None when its module is missing or broken.

EventsUnavailable is what every backend's event stream raises when it cannot be used (Herdr's own
class when herdr_events loads), so a follower falls back to polling the same way on both backends: a provider's stream
raises its error factory's exception with code mux_provider.EVENTS_UNAVAILABLE, which provider_error, the lane
engine's factory, makes an EventsUnavailable.
Waker is the self-pipe that wakes a follower blocked on a stream that supports it (RexStream.wake_on,
HerdrStream.wake_on).
"""
from __future__ import annotations

import contextlib
import os
import select
import threading

from mux_provider import EVENTS_UNAVAILABLE, coded

from .errors import LaneError

try:
    import herdr_events as EVENTS
except Exception:  # a broken copy must not break the wait: fall back to polling
    EVENTS = None


class _EventsUnavailable(Exception):
    """No event stream: no module, socket or method, or a dropped connection."""


EventsUnavailable = EVENTS.EventsUnavailable if EVENTS is not None else _EventsUnavailable


def provider_error(message: str, code: str | None) -> Exception:
    """The lane engine's error factory for a provider (mux_provider.ErrorFactory): an event stream's failure
    (EVENTS_UNAVAILABLE) is EventsUnavailable, every other failure a LaneError (exit 1: a LaneError's `code` is its
    exit status); either way the multiplexer's code is readable by mux_provider.code_of (its `mux_code`)."""
    return coded(EventsUnavailable(message) if code == EVENTS_UNAVAILABLE else LaneError(message), code)


class Waker:
    """An os.pipe() a thread writes to wake the main thread blocked on an event stream: a watch's
    remote worker posts its rows, then sets it; the stream's next() returns None at once (no event, the
    follower looks at what woke it). Both ends are non-blocking: a full pipe is already set."""

    def __init__(self) -> None:
        self.read_fd, self.write_fd = os.pipe()
        os.set_blocking(self.read_fd, False)
        os.set_blocking(self.write_fd, False)
        # A thread may set it after close (a worker outliving its watch): never write to a closed descriptor,
        # whose number another file may have taken by then.
        self._lock = threading.Lock()
        self._closed = False

    def fileno(self) -> int:
        return self.read_fd

    def set(self) -> None:
        with self._lock:
            if self._closed:
                return
            with contextlib.suppress(OSError):  # full: already set
                os.write(self.write_fd, b"!")

    def clear(self) -> None:
        with contextlib.suppress(OSError):
            while os.read(self.read_fd, 4096):
                pass

    def wait(self, timeout: float) -> bool:
        """Until set or `timeout` seconds pass: whether it was set (cleared again)."""
        ready = select.select([self.read_fd], [], [], max(0.0, timeout))[0]
        if ready:
            self.clear()
        return bool(ready)

    def close(self) -> None:
        with self._lock:
            if self._closed:
                return
            self._closed = True
            for fd in (self.read_fd, self.write_fd):
                with contextlib.suppress(OSError):
                    os.close(fd)
